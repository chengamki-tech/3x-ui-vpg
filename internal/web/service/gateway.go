package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/util/common"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service/gateway"

	"gorm.io/gorm"
)

// Gateway status values, derived from the exits the bridge reports.
const (
	GatewayStatusActive   = "active"
	GatewayStatusDegraded = "degraded"
	GatewayStatusDown     = "down"
	GatewayStatusCreating = "creating"
)

// Exit status values, mirroring what the bridge reports.
const (
	ExitStatusActive   = "active"
	ExitStatusProbing  = "probing"
	ExitStatusFailed   = "failed"
	ExitStatusDisabled = "disabled"
)

const (
	// DefaultTargetExits is the per-country exit count when the user does not
	// set one; MaxTargetExits caps the intent so one country cannot drain
	// the whole candidate pool. It matches the frontend form's 1..10 range.
	DefaultTargetExits = 4
	MaxTargetExits     = 10
	// reconcileMissLimit is how many consecutive bridge reports may omit an
	// exit before the panel marks it failed; one miss is treated as jitter.
	reconcileMissLimit = 2
)

// BridgeClient is the slice of the bridge management API the panel uses.
// gateway.Client implements it; tests substitute a fake bridge server.
type BridgeClient interface {
	Health(ctx context.Context) error
	ListGateways(ctx context.Context) ([]gateway.BridgeGateway, error)
	CreateGateway(ctx context.Context, req gateway.CreateGatewayRequest) (*gateway.BridgeGateway, error)
	GetGateway(ctx context.Context, country string) (*gateway.BridgeGateway, error)
	DeleteGateway(ctx context.Context, country string) error
	SwapExit(ctx context.Context, country, exitID string) (*gateway.BridgeExit, error)
	SetExitEnable(ctx context.Context, country, exitID string, enable bool) (*gateway.BridgeExit, error)
	Subscription(ctx context.Context) (json.RawMessage, error)
}

// GatewayService owns the panel side of gateways: it validates the intent,
// writes the panel DB, and asks the bridge (the executor) to carry it out.
// It never touches Docker, never dials an exit, and never probes.
type GatewayService struct {
	bridge BridgeClient
}

// NewGatewayService builds a service talking to the configured bridge.
func NewGatewayService() *GatewayService {
	return &GatewayService{bridge: gateway.NewClient()}
}

// NewGatewayServiceWithBridge builds a service with an explicit bridge client.
func NewGatewayServiceWithBridge(b BridgeClient) *GatewayService {
	return &GatewayService{bridge: b}
}

func (s *GatewayService) normalize(g *model.Gateway) error {
	g.Country = strings.ToUpper(strings.TrimSpace(g.Country))
	if len(g.Country) != 2 || !isASCIILetters(g.Country) {
		return common.NewError("country must be a two-letter code, e.g. US")
	}
	g.Label = strings.TrimSpace(g.Label)
	switch g.Sources {
	case "", "both":
		g.Sources = "both"
	case "vpngate", "socks5":
	default:
		return common.NewError("sources must be vpngate, socks5 or both")
	}
	if g.TargetExits <= 0 {
		g.TargetExits = DefaultTargetExits
	}
	if g.TargetExits > MaxTargetExits {
		return common.NewError(fmt.Sprintf("targetExits must be 1-%d", MaxTargetExits))
	}
	return nil
}

func isASCIILetters(s string) bool {
	for _, r := range s {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return true
}

func bridgeSources(sources string) []string {
	switch sources {
	case "vpngate":
		return []string{"vpngate"}
	case "socks5":
		return []string{"socks5"}
	default:
		return []string{"vpngate", "socks5"}
	}
}

// List returns every gateway, newest first.
func (s *GatewayService) List() ([]*model.Gateway, error) {
	var gateways []*model.Gateway
	if err := database.GetDB().Order("id desc").Find(&gateways).Error; err != nil {
		return nil, err
	}
	return gateways, nil
}

// GetById returns one gateway by panel id.
func (s *GatewayService) GetById(id int) (*model.Gateway, error) {
	g := &model.Gateway{}
	if err := database.GetDB().Where("id = ?", id).First(g).Error; err != nil {
		return nil, err
	}
	return g, nil
}

// ListExits returns the recorded exits of one gateway, in stable exit order.
func (s *GatewayService) ListExits(gatewayID int) ([]*model.Exit, error) {
	var exits []*model.Exit
	if err := database.GetDB().Where("gateway_id = ?", gatewayID).Order("exit_id").Find(&exits).Error; err != nil {
		return nil, err
	}
	return exits, nil
}

// Create validates the intent, asks the bridge to build the gateway, then
// records the gateway and the exits the bridge reported. A bridge refusal
// (e.g. 409, no qualified exit) leaves no panel row behind.
func (s *GatewayService) Create(ctx context.Context, g *model.Gateway) error {
	if err := s.normalize(g); err != nil {
		return err
	}
	g.Enable = true
	g.Status = GatewayStatusCreating
	// Reject a duplicate country before calling the bridge: a DB failure
	// after the bridge built the gateway would orphan it on the bridge.
	var count int64
	if err := database.GetDB().Model(&model.Gateway{}).Where("country = ?", g.Country).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return common.NewError(fmt.Sprintf("a gateway for %s already exists", g.Country))
	}
	bg, err := s.bridge.CreateGateway(ctx, gateway.CreateGatewayRequest{
		Country: g.Country,
		Sources: bridgeSources(g.Sources),
		Count:   g.TargetExits,
	})
	if err != nil {
		return err
	}
	return database.GetDB().Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(g).Error; err != nil {
			return err
		}
		return insertBridgeExits(tx, g.Id, bg.Exits)
	})
}

// Update changes a gateway's label, sources, or target count. A change to
// sources or target count rebuilds the gateway on the bridge (the bridge has
// no resize endpoint); a label-only change stays panel-side.
func (s *GatewayService) Update(ctx context.Context, id int, in *model.Gateway) error {
	if err := s.normalize(in); err != nil {
		return err
	}
	db := database.GetDB()
	existing := &model.Gateway{}
	if err := db.Where("id = ?", id).First(existing).Error; err != nil {
		return err
	}
	rebuild := in.Sources != existing.Sources || in.TargetExits != existing.TargetExits
	if rebuild && existing.Enable {
		if err := s.bridge.DeleteGateway(ctx, existing.Country); err != nil && !isBridgeNotFound(err) {
			return err
		}
		bg, err := s.bridge.CreateGateway(ctx, gateway.CreateGatewayRequest{
			Country: existing.Country,
			Sources: bridgeSources(in.Sources),
			Count:   in.TargetExits,
		})
		if err != nil {
			return err
		}
		if err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Model(existing).Updates(map[string]any{
				"label": in.Label, "sources": in.Sources, "target_exits": in.TargetExits,
				"status": GatewayStatusCreating,
			}).Error; err != nil {
				return err
			}
			if err := tx.Where("gateway_id = ?", id).Delete(&model.Exit{}).Error; err != nil {
				return err
			}
			return insertBridgeExits(tx, id, bg.Exits)
		}); err != nil {
			return err
		}
		return nil
	}
	return db.Model(existing).Updates(map[string]any{
		"label": in.Label, "sources": in.Sources, "target_exits": in.TargetExits,
	}).Error
}

// Delete takes the gateway down on the bridge first, then removes the panel
// rows. A bridge that already lost the gateway (404) does not block the
// delete; any other bridge error keeps the panel rows so the live gateway
// is not orphaned.
func (s *GatewayService) Delete(ctx context.Context, id int) error {
	g, err := s.GetById(id)
	if err != nil {
		return err
	}
	if g.Enable {
		if err := s.bridge.DeleteGateway(ctx, g.Country); err != nil && !isBridgeNotFound(err) {
			return err
		}
	}
	return database.GetDB().Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("gateway_id = ?", id).Delete(&model.Exit{}).Error; err != nil {
			return err
		}
		return tx.Where("id = ?", id).Delete(&model.Gateway{}).Error
	})
}

// SetEnable disables a gateway (bridge takes it down, ports released) or
// re-enables it (bridge rebuilds it from the stored intent).
func (s *GatewayService) SetEnable(ctx context.Context, id int, enable bool) error {
	g, err := s.GetById(id)
	if err != nil {
		return err
	}
	if g.Enable == enable {
		return nil
	}
	db := database.GetDB()
	if !enable {
		if err := s.bridge.DeleteGateway(ctx, g.Country); err != nil && !isBridgeNotFound(err) {
			return err
		}
		return db.Model(g).Updates(map[string]any{"enable": false, "status": GatewayStatusDown}).Error
	}
	bg, err := s.bridge.CreateGateway(ctx, gateway.CreateGatewayRequest{
		Country: g.Country,
		Sources: bridgeSources(g.Sources),
		Count:   g.TargetExits,
	})
	if err != nil {
		return err
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(g).Updates(map[string]any{"enable": true, "status": GatewayStatusCreating}).Error; err != nil {
			return err
		}
		if err := tx.Where("gateway_id = ?", id).Delete(&model.Exit{}).Error; err != nil {
			return err
		}
		return insertBridgeExits(tx, id, bg.Exits)
	})
}

// SwapExit asks the bridge to replace one exit with a same-country
// substitute and swaps the panel row for the bridge's answer.
func (s *GatewayService) SwapExit(ctx context.Context, gatewayID int, exitID string) (*model.Exit, error) {
	g, err := s.GetById(gatewayID)
	if err != nil {
		return nil, err
	}
	replacement, err := s.bridge.SwapExit(ctx, g.Country, exitID)
	if err != nil {
		return nil, err
	}
	db := database.GetDB()
	var created *model.Exit
	if err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("gateway_id = ? AND exit_id = ?", gatewayID, exitID).Delete(&model.Exit{}).Error; err != nil {
			return err
		}
		created = bridgeExitToModel(gatewayID, *replacement)
		return tx.Create(created).Error
	}); err != nil {
		return nil, err
	}
	return created, nil
}

// SetExitEnable disables or re-enables one exit through the bridge and
// records the bridge's reported status.
func (s *GatewayService) SetExitEnable(ctx context.Context, gatewayID int, exitID string, enable bool) (*model.Exit, error) {
	g, err := s.GetById(gatewayID)
	if err != nil {
		return nil, err
	}
	updated, err := s.bridge.SetExitEnable(ctx, g.Country, exitID, enable)
	if err != nil {
		return nil, err
	}
	db := database.GetDB()
	existing := &model.Exit{}
	if err := db.Where("gateway_id = ? AND exit_id = ?", gatewayID, exitID).First(existing).Error; err != nil {
		return nil, err
	}
	if err := db.Model(existing).Updates(map[string]any{
		"status": updated.Status, "latency_ms": updated.LatencyMs,
		"speed_bps": updated.SpeedBps, "last_probe_at": updated.LastProbeAt,
	}).Error; err != nil {
		return nil, err
	}
	existing.Status = updated.Status
	existing.LatencyMs = updated.LatencyMs
	existing.SpeedBps = updated.SpeedBps
	existing.LastProbeAt = updated.LastProbeAt
	return existing, nil
}

// DeleteExit takes one exit offline on the bridge and drops the panel row.
// Reconcile never resurrects it: it only inserts bridge exits the panel
// lacks when they are not disabled.
func (s *GatewayService) DeleteExit(ctx context.Context, gatewayID int, exitID string) error {
	g, err := s.GetById(gatewayID)
	if err != nil {
		return err
	}
	if _, err := s.bridge.SetExitEnable(ctx, g.Country, exitID, false); err != nil && !isBridgeNotFound(err) {
		return err
	}
	return database.GetDB().Where("gateway_id = ? AND exit_id = ?", gatewayID, exitID).Delete(&model.Exit{}).Error
}

// TestExit reports the bridge's latest probe for one exit. Slice 1 has no
// live re-probe endpoint in the bridge contract, so the test surfaces the
// last measured delay and exit IP rather than dialing the exit itself.
func (s *GatewayService) TestExit(ctx context.Context, gatewayID int, exitID string) (*gateway.ExitTestResult, error) {
	g, err := s.GetById(gatewayID)
	if err != nil {
		return nil, err
	}
	bg, err := s.bridge.GetGateway(ctx, g.Country)
	if err != nil {
		return nil, err
	}
	for _, e := range bg.Exits {
		if e.ExitId != exitID {
			continue
		}
		if e.Status != ExitStatusActive {
			return &gateway.ExitTestResult{Success: false, Error: "exit is " + e.Status, ExitIP: e.ExitIP, Country: e.Country}, nil
		}
		return &gateway.ExitTestResult{Success: true, Delay: int64(e.LatencyMs), ExitIP: e.ExitIP, Country: e.Country, LatencyMs: e.LatencyMs}, nil
	}
	return nil, common.NewError("exit not found on bridge")
}

// GetSubscription returns the bridge's current subscription document
// verbatim; the panel displays it and never rewrites it in Slice 1.
func (s *GatewayService) GetSubscription(ctx context.Context) (json.RawMessage, error) {
	return s.bridge.Subscription(ctx)
}

// SyncGateway reconciles one gateway against the bridge on demand. A bridge
// that no longer reports the country is treated as "no such gateway", so its
// exits miss once like in the periodic pass.
func (s *GatewayService) SyncGateway(ctx context.Context, id int) (*GatewayTransition, error) {
	g, err := s.GetById(id)
	if err != nil {
		return nil, err
	}
	if !g.Enable {
		return nil, common.NewError("gateway is disabled")
	}
	bg, err := s.bridge.GetGateway(ctx, g.Country)
	if err != nil {
		if isBridgeNotFound(err) {
			return s.reconcileGateway(g, nil)
		}
		return nil, err
	}
	return s.reconcileGateway(g, bg)
}

// GatewayTransition is one gateway's status change in a reconcile pass, for
// the sync job to turn into gateway.down / gateway.up events.
type GatewayTransition struct {
	GatewayId int
	Country   string
	From      string
	To        string
}

// ReconcileAll pulls the bridge's exit state and reconciles every enabled
// panel gateway against it. Disabled gateways are skipped: they have no
// bridge state by design.
func (s *GatewayService) ReconcileAll(ctx context.Context) ([]GatewayTransition, error) {
	gateways, err := s.List()
	if err != nil {
		return nil, err
	}
	bridgeGateways, err := s.bridge.ListGateways(ctx)
	if err != nil {
		return nil, err
	}
	byCountry := make(map[string]*gateway.BridgeGateway, len(bridgeGateways))
	for i := range bridgeGateways {
		byCountry[strings.ToUpper(bridgeGateways[i].Country)] = &bridgeGateways[i]
	}
	var transitions []GatewayTransition
	for _, g := range gateways {
		if !g.Enable {
			continue
		}
		tr, err := s.reconcileGateway(g, byCountry[g.Country])
		if err != nil {
			return transitions, err
		}
		if tr != nil {
			transitions = append(transitions, *tr)
		}
	}
	return transitions, nil
}

func (s *GatewayService) reconcileGateway(g *model.Gateway, bg *gateway.BridgeGateway) (*GatewayTransition, error) {
	db := database.GetDB()
	exits, err := s.ListExits(g.Id)
	if err != nil {
		return nil, err
	}
	from := g.Status
	if bg == nil {
		// Bridge reports no such gateway: every recorded exit misses once.
		if err := missAllExits(db, exits); err != nil {
			return nil, err
		}
	} else {
		if err := s.reconcileExits(db, g, exits, bg); err != nil {
			return nil, err
		}
	}
	// Re-read: reconcile may have inserted exits the status derives from.
	fresh, err := s.ListExits(g.Id)
	if err != nil {
		return nil, err
	}
	return s.finishReconcile(g, fresh, from)
}

func (s *GatewayService) reconcileExits(db *gorm.DB, g *model.Gateway, exits []*model.Exit, bg *gateway.BridgeGateway) error {
	reported := make(map[string]*gateway.BridgeExit, len(bg.Exits))
	for i := range bg.Exits {
		reported[bg.Exits[i].ExitId] = &bg.Exits[i]
	}
	known := make(map[string]struct{}, len(exits))
	for _, e := range exits {
		known[e.ExitId] = struct{}{}
	}
	return db.Transaction(func(tx *gorm.DB) error {
		for _, e := range exits {
			be, ok := reported[e.ExitId]
			if !ok {
				e.MissStreak++
				status := e.Status
				if e.MissStreak >= reconcileMissLimit {
					status = ExitStatusFailed
				}
				if err := tx.Model(e).Updates(map[string]any{"miss_streak": e.MissStreak, "status": status}).Error; err != nil {
					return err
				}
				e.Status = status
				continue
			}
			if err := tx.Model(e).Updates(bridgeExitPatch(be)).Error; err != nil {
				return err
			}
			e.Status = be.Status
			e.MissStreak = 0
		}
		for _, be := range bg.Exits {
			if _, ok := known[be.ExitId]; ok {
				continue
			}
			// A bridge exit the panel never tracked that is already disabled
			// stays invisible: it is either deleted from the panel or was
			// disabled out-of-band, and re-adding it would resurrect deletes.
			if be.Status == ExitStatusDisabled {
				continue
			}
			if err := tx.Create(bridgeExitToModel(g.Id, be)).Error; err != nil {
				return err
			}
			known[be.ExitId] = struct{}{}
		}
		return nil
	})
}

// finishReconcile derives the gateway status from its exits and persists a
// change. A gateway with no exits stays "creating" until the bridge reports.
func (s *GatewayService) finishReconcile(g *model.Gateway, exits []*model.Exit, from string) (*GatewayTransition, error) {
	to := deriveGatewayStatus(exits)
	if to == from {
		return nil, nil
	}
	if err := database.GetDB().Model(g).Update("status", to).Error; err != nil {
		return nil, err
	}
	return &GatewayTransition{GatewayId: g.Id, Country: g.Country, From: from, To: to}, nil
}

func deriveGatewayStatus(exits []*model.Exit) string {
	if len(exits) == 0 {
		return GatewayStatusCreating
	}
	active := 0
	for _, e := range exits {
		if e.Status == ExitStatusActive {
			active++
		}
	}
	switch {
	case active == len(exits):
		return GatewayStatusActive
	case active > 0:
		return GatewayStatusDegraded
	default:
		return GatewayStatusDown
	}
}

func missAllExits(db *gorm.DB, exits []*model.Exit) error {
	for _, e := range exits {
		e.MissStreak++
		status := e.Status
		if e.MissStreak >= reconcileMissLimit {
			status = ExitStatusFailed
		}
		if err := db.Model(e).Updates(map[string]any{"miss_streak": e.MissStreak, "status": status}).Error; err != nil {
			return err
		}
		e.Status = status
	}
	return nil
}

func insertBridgeExits(tx *gorm.DB, gatewayID int, exits []gateway.BridgeExit) error {
	for i := range exits {
		if err := tx.Create(bridgeExitToModel(gatewayID, exits[i])).Error; err != nil {
			return err
		}
	}
	return nil
}

func bridgeExitToModel(gatewayID int, be gateway.BridgeExit) *model.Exit {
	return &model.Exit{
		GatewayId:   gatewayID,
		ExitId:      be.ExitId,
		Kind:        be.Kind,
		Label:       be.Label,
		Country:     be.Country,
		Region:      be.Region,
		City:        be.City,
		ExitIP:      be.ExitIP,
		VlessPort:   be.VlessPort,
		Hy2Port:     be.Hy2Port,
		Status:      be.Status,
		LatencyMs:   be.LatencyMs,
		SpeedBps:    be.SpeedBps,
		Hosting:     be.Hosting,
		LastProbeAt: be.LastProbeAt,
	}
}

func bridgeExitPatch(be *gateway.BridgeExit) map[string]any {
	return map[string]any{
		"kind": be.Kind, "label": be.Label, "country": be.Country,
		"region": be.Region, "city": be.City, "exit_ip": be.ExitIP,
		"vless_port": be.VlessPort, "hy2_port": be.Hy2Port,
		"status": be.Status, "latency_ms": be.LatencyMs,
		"speed_bps": be.SpeedBps, "hosting": be.Hosting,
		"last_probe_at": be.LastProbeAt, "miss_streak": 0,
	}
}

func isBridgeNotFound(err error) bool {
	var be *gateway.BridgeError
	if errors.As(err, &be) {
		return be.StatusCode == http.StatusNotFound
	}
	return false
}
