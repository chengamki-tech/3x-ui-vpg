package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/chengamki-tech/gateroute/v3/internal/database"
	"github.com/chengamki-tech/gateroute/v3/internal/database/model"
	"github.com/chengamki-tech/gateroute/v3/internal/logger"
	"github.com/chengamki-tech/gateroute/v3/internal/util/common"
	"github.com/chengamki-tech/gateroute/v3/internal/web/entity"
	"github.com/chengamki-tech/gateroute/v3/internal/web/service/gateway"

	"gorm.io/gorm"
)

// Gateway status values, derived from the exits the bridge reports.
const (
	GatewayStatusActive   = "active"
	GatewayStatusDegraded = "degraded"
	GatewayStatusDown     = "down"
	GatewayStatusCreating = "creating"
	// GatewayStatusFailed is a "creating" gateway whose bridge job failed or
	// vanished; reconcile leaves it alone until it is re-enabled.
	GatewayStatusFailed = "failed"
)

// Exit status values, mirroring what the bridge reports.
const (
	ExitStatusActive   = "active"
	ExitStatusProbing  = "probing"
	ExitStatusFailed   = "failed"
	ExitStatusDisabled = "disabled"
)

const (
	// DefaultTargetExits is used when TargetExits is omitted or non-positive.
	DefaultTargetExits = 4
	// reconcileMissLimit is how many consecutive bridge reports may omit an
	// exit before the panel marks it failed; one miss is treated as jitter.
	reconcileMissLimit = 2
	// jobStaleAfterMillis is how long a "creating" gateway may sit with no
	// bridge job at all before it is declared failed (the bridge tracks jobs
	// for an hour, so a missing job means the bridge lost it, e.g. restart).
	jobStaleAfterMillis = 5 * 60 * 1000
	// Exit job kinds the panel tracks, and the reasons it adds when the bridge
	// gave none or no longer knows the job.
	exitJobSwap     = "swap"
	exitJobEnable   = "enable"
	jobErrorLost    = "job_lost"
	jobErrorUnknown = "unknown"
)

// BridgeClient is the slice of the bridge management API the panel uses.
// gateway.Client implements it; tests substitute a fake bridge server.
type BridgeClient interface {
	Health(ctx context.Context) error
	ListGateways(ctx context.Context) ([]gateway.BridgeGateway, error)
	CreateGatewayJob(ctx context.Context, req gateway.CreateGatewayRequest) (*gateway.BridgeJob, error)
	GetGateway(ctx context.Context, country string) (*gateway.BridgeGateway, error)
	DeleteGateway(ctx context.Context, country string) error
	SwapExitJob(ctx context.Context, country, exitID string) (*gateway.BridgeJob, error)
	DisableExit(ctx context.Context, country, exitID string) (*gateway.BridgeExit, error)
	EnableExitJob(ctx context.Context, country, exitID string) (*gateway.BridgeJob, error)
	GetJob(ctx context.Context, jobID string) (*gateway.BridgeJob, error)
	ListJobs(ctx context.Context) ([]gateway.BridgeJob, error)
	Subscription(ctx context.Context) (json.RawMessage, error)
	ListSocks5Exits(ctx context.Context) ([]entity.Socks5Exit, error)
	AddSocks5Exits(ctx context.Context, req entity.Socks5ImportRequest) (*entity.Socks5ImportResult, error)
	DeleteSocks5Exit(ctx context.Context, id string) error
}

// GatewayService validates intents, records them, and has the bridge execute
// them; it never touches Docker, dials an exit, or probes.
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

// syncGatewayInbound ensures the paired inbound for a gateway and restarts
// Xray when it changed. Failures are logged, never fatal: the reconcile
// pass heals them.
func (s *GatewayService) syncGatewayInbound(g *model.Gateway) {
	if changed, err := ensureGatewayInbound(g); err != nil {
		logger.Warning("gateway inbound ensure failed for", g.Country, ":", err)
	} else if changed {
		(&XrayService{}).SetToNeedRestart()
	}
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

// Create starts the bridge job, then records the gateway as "creating" with
// no exits yet; the sync job fills the exits in once the job completes and
// marks the gateway "failed" if the job fails. If the bridge already has a
// gateway for that country (e.g. started from CLI flags), Create adopts it.
// Any other bridge refusal (e.g. 409 no_qualified_exit) leaves no panel row.
func (s *GatewayService) Create(ctx context.Context, g *model.Gateway) error {
	defer noteGatewayOutboundsChange()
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
	if _, err := s.bridge.CreateGatewayJob(ctx, gateway.CreateGatewayRequest{
		Country: g.Country,
		Sources: bridgeSources(g.Sources),
		Count:   g.TargetExits,
	}); err != nil {
		if isBridgeGatewayExists(err) {
			return s.adoptGateway(ctx, g)
		}
		return err
	}
	if err := database.GetDB().Create(g).Error; err != nil {
		return err
	}
	s.syncGatewayInbound(g)
	return nil
}

func (s *GatewayService) adoptGateway(ctx context.Context, g *model.Gateway) error {
	bg, err := s.bridge.GetGateway(ctx, g.Country)
	if err != nil {
		return err
	}
	g.Status = deriveBridgeGatewayStatus(bg.Exits)
	if sources, target, ok := intentFromBridge(bg); ok {
		g.Sources, g.TargetExits = sources, target
	}
	if err := database.GetDB().Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(g).Error; err != nil {
			return err
		}
		return insertBridgeExits(tx, g.Id, bg.Exits)
	}); err != nil {
		return err
	}
	s.syncGatewayInbound(g)
	return nil
}

// Update rebuilds the gateway on the bridge when sources or count change
// (the bridge has no resize endpoint); a label change stays panel-side.
func (s *GatewayService) Update(ctx context.Context, id int, in *model.Gateway) error {
	defer noteGatewayOutboundsChange()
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
		if _, err := s.bridge.CreateGatewayJob(ctx, gateway.CreateGatewayRequest{
			Country: existing.Country,
			Sources: bridgeSources(in.Sources),
			Count:   in.TargetExits,
		}); err != nil {
			return err
		}
		if err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Model(existing).Updates(map[string]any{
				"label": in.Label, "sources": in.Sources, "target_exits": in.TargetExits,
				"status": GatewayStatusCreating,
			}).Error; err != nil {
				return err
			}
			return tx.Where("gateway_id = ?", id).Delete(&model.Exit{}).Error
		}); err != nil {
			return err
		}
		return nil
	}
	return db.Model(existing).Updates(map[string]any{
		"label": in.Label, "sources": in.Sources, "target_exits": in.TargetExits,
	}).Error
}

// Delete removes the bridge gateway first; only a 404 lets the panel rows go
// without it, so a live gateway is never orphaned.
func (s *GatewayService) Delete(ctx context.Context, id int) error {
	defer noteGatewayOutboundsChange()
	g, err := s.GetById(id)
	if err != nil {
		return err
	}
	if g.Enable {
		if err := s.bridge.DeleteGateway(ctx, g.Country); err != nil && !isBridgeNotFound(err) {
			return err
		}
	}
	if err := database.GetDB().Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("gateway_id = ?", id).Delete(&model.Exit{}).Error; err != nil {
			return err
		}
		return tx.Where("id = ?", id).Delete(&model.Gateway{}).Error
	}); err != nil {
		return err
	}
	if changed, err := deleteGatewayInbound(g.Country); err != nil {
		logger.Warning("gateway inbound delete failed for", g.Country, ":", err)
	} else if changed {
		(&XrayService{}).SetToNeedRestart()
	}
	return nil
}

// SetEnable disables a gateway (bridge takes it down, ports released) or
// re-enables it (bridge rebuilds it from the stored intent).
func (s *GatewayService) SetEnable(ctx context.Context, id int, enable bool) error {
	defer noteGatewayOutboundsChange()
	g, err := s.GetById(id)
	if err != nil {
		return err
	}
	if g.Enable == enable && (!enable || g.Status != GatewayStatusFailed) {
		return nil
	}
	db := database.GetDB()
	if !enable {
		if err := s.bridge.DeleteGateway(ctx, g.Country); err != nil && !isBridgeNotFound(err) {
			return err
		}
		if err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Model(g).Updates(map[string]any{"enable": false, "status": GatewayStatusDown}).Error; err != nil {
				return err
			}
			return tx.Model(&model.Exit{}).Where("gateway_id = ?", id).Update("status", ExitStatusDisabled).Error
		}); err != nil {
			return err
		}
		if changed, err := setGatewayInboundEnable(g.Country, false); err != nil {
			logger.Warning("gateway inbound disable failed for", g.Country, ":", err)
		} else if changed {
			(&XrayService{}).SetToNeedRestart()
		}
		return nil
	}
	if _, err := s.bridge.CreateGatewayJob(ctx, gateway.CreateGatewayRequest{
		Country: g.Country,
		Sources: bridgeSources(g.Sources),
		Count:   g.TargetExits,
	}); err != nil {
		if isBridgeGatewayExists(err) {
			bg, getErr := s.bridge.GetGateway(ctx, g.Country)
			if getErr != nil {
				return getErr
			}
			status := deriveBridgeGatewayStatus(bg.Exits)
			if err := db.Transaction(func(tx *gorm.DB) error {
				if err := tx.Model(g).Updates(map[string]any{"enable": true, "status": status, "job_error": ""}).Error; err != nil {
					return err
				}
				if err := tx.Where("gateway_id = ?", id).Delete(&model.Exit{}).Error; err != nil {
					return err
				}
				return insertBridgeExits(tx, id, bg.Exits)
			}); err != nil {
				return err
			}
			s.syncGatewayInbound(g)
			return nil
		}
		return err
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(g).Updates(map[string]any{"enable": true, "status": GatewayStatusCreating, "job_error": ""}).Error; err != nil {
			return err
		}
		return tx.Where("gateway_id = ?", id).Delete(&model.Exit{}).Error
	}); err != nil {
		return err
	}
	s.syncGatewayInbound(g)
	return nil
}

// SwapExit starts the bridge swap job and returns the exit as recorded;
// the replacement (same exit id, new exit IP) shows up in the next
// reconcile pass. A failed job leaves the old exit in place.
func (s *GatewayService) SwapExit(ctx context.Context, gatewayID int, exitID string) (*model.Exit, error) {
	g, err := s.GetById(gatewayID)
	if err != nil {
		return nil, err
	}
	existing := &model.Exit{}
	if err := database.GetDB().Where("gateway_id = ? AND exit_id = ?", gatewayID, exitID).First(existing).Error; err != nil {
		return nil, err
	}
	if err := refuseIfExitJobPending(existing); err != nil {
		return nil, err
	}
	job, err := s.bridge.SwapExitJob(ctx, g.Country, exitID)
	if err != nil {
		return nil, err
	}
	return existing, rememberExitJob(database.GetDB(), existing, exitJobSwap, job.JobID)
}

// SetExitEnable disables one exit through the bridge (synchronous) or
// starts a re-enable job (the bridge re-probes) and returns the exit as
// recorded; reconcile flips it to active once the job completes.
func (s *GatewayService) SetExitEnable(ctx context.Context, gatewayID int, exitID string, enable bool) (*model.Exit, error) {
	defer noteGatewayOutboundsChange()
	g, err := s.GetById(gatewayID)
	if err != nil {
		return nil, err
	}
	db := database.GetDB()
	existing := &model.Exit{}
	if err := db.Where("gateway_id = ? AND exit_id = ?", gatewayID, exitID).First(existing).Error; err != nil {
		return nil, err
	}
	if !enable {
		updated, err := s.bridge.DisableExit(ctx, g.Country, exitID)
		if err != nil {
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
	if err := refuseIfExitJobPending(existing); err != nil {
		return nil, err
	}
	job, err := s.bridge.EnableExitJob(ctx, g.Country, exitID)
	if err != nil {
		return nil, err
	}
	return existing, rememberExitJob(db, existing, exitJobEnable, job.JobID)
}

// DeleteExit disables the exit on the bridge and drops the panel row;
// reconcile never re-inserts a disabled bridge exit.
func (s *GatewayService) DeleteExit(ctx context.Context, gatewayID int, exitID string) error {
	defer noteGatewayOutboundsChange()
	g, err := s.GetById(gatewayID)
	if err != nil {
		return err
	}
	if _, err := s.bridge.DisableExit(ctx, g.Country, exitID); err != nil && !isBridgeNotFound(err) {
		return err
	}
	return database.GetDB().Where("gateway_id = ? AND exit_id = ?", gatewayID, exitID).Delete(&model.Exit{}).Error
}

// TestExit reports the bridge's last probe: Slice 1's bridge contract has
// no live re-probe endpoint.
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

// ListSocks5Exits, AddSocks5Exits and DeleteSocks5Exit manage the bridge's
// SOCKS5 pool, the standbys that swaps and new gateways draw from.
func (s *GatewayService) ListSocks5Exits(ctx context.Context) ([]entity.Socks5Exit, error) {
	return s.bridge.ListSocks5Exits(ctx)
}

func (s *GatewayService) AddSocks5Exits(ctx context.Context, req entity.Socks5ImportRequest) (*entity.Socks5ImportResult, error) {
	return s.bridge.AddSocks5Exits(ctx, req)
}

func (s *GatewayService) DeleteSocks5Exit(ctx context.Context, id string) error {
	return s.bridge.DeleteSocks5Exit(ctx, id)
}

// SyncGateway reconciles one gateway on demand; a bridge 404 counts as one
// miss for every exit, as in the periodic pass.
func (s *GatewayService) SyncGateway(ctx context.Context, id int) (*GatewayTransition, error) {
	defer noteGatewayOutboundsChange()
	g, err := s.GetById(id)
	if err != nil {
		return nil, err
	}
	if !g.Enable {
		return nil, common.NewError("gateway is disabled")
	}
	bg, err := s.bridge.GetGateway(ctx, g.Country)
	if err != nil && !isBridgeNotFound(err) {
		return nil, err
	}
	tr, err := s.reconcileGateway(g, bg)
	if err != nil {
		return nil, err
	}
	return tr, s.ReconcileExitJobs(ctx)
}

// GatewayTransition is one gateway's status change in a reconcile pass, for
// the sync job to turn into gateway.down / gateway.up events.
type GatewayTransition struct {
	GatewayId int
	Country   string
	From      string
	To        string
}

// ReconcileAll reconciles every enabled gateway; with none it skips the
// bridge, since most panels run without one.
func (s *GatewayService) ReconcileAll(ctx context.Context) ([]GatewayTransition, error) {
	defer noteGatewayOutboundsChange()
	var gateways []*model.Gateway
	if err := database.GetDB().Where("enable = ?", true).Find(&gateways).Error; err != nil {
		return nil, err
	}
	if len(gateways) == 0 {
		return nil, nil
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
		tr, err := s.reconcileGateway(g, byCountry[g.Country])
		if err != nil {
			return transitions, err
		}
		if tr != nil {
			transitions = append(transitions, *tr)
		}
	}
	if changed, err := reconcileGatewayInbounds(); err != nil {
		logger.Warning("gateway inbound reconcile failed:", err)
	} else if changed {
		(&XrayService{}).SetToNeedRestart()
	}
	return transitions, nil
}

func refuseIfExitJobPending(e *model.Exit) error {
	if e.JobId != "" {
		return common.NewError("a " + e.JobKind + " is already in progress for this exit")
	}
	return nil
}

// rememberExitJob records the bridge job behind a swap or re-enable so that
// reconcile can report how it ended; starting a new one clears the old error.
func rememberExitJob(db *gorm.DB, e *model.Exit, kind, jobID string) error {
	e.JobId, e.JobKind, e.JobError = jobID, kind, ""
	return db.Model(e).Updates(map[string]any{"job_id": jobID, "job_kind": kind, "job_error": ""}).Error
}

// ReconcileExitJobs settles the swap and re-enable jobs the panel started:
// a finished job just clears its marker (reconcile shows the new exit), a
// failed or vanished one keeps its kind and records the reason for the UI.
func (s *GatewayService) ReconcileExitJobs(ctx context.Context) error {
	db := database.GetDB()
	var exits []*model.Exit
	if err := db.Where("job_id <> ?", "").Find(&exits).Error; err != nil {
		return err
	}
	for _, e := range exits {
		job, err := s.bridge.GetJob(ctx, e.JobId)
		jobError, jobKind := "", ""
		switch {
		case isBridgeJobMissing(err):
			jobError, jobKind = jobErrorLost, e.JobKind
		case err != nil:
			return err
		case job.Status == "failed":
			jobError, jobKind = job.Error, e.JobKind
			if jobError == "" {
				jobError = jobErrorUnknown
			}
		case job.Status != "done":
			continue
		}
		if err := db.Model(e).Updates(map[string]any{"job_id": "", "job_kind": jobKind, "job_error": jobError}).Error; err != nil {
			return err
		}
	}
	return nil
}

// ReconcileJobs marks "creating" gateways "failed" when their bridge job
// failed or vanished. It runs after ReconcileAll in the sync job, so a
// gateway the bridge did build already has its exits and is no longer
// "creating" by the time this looks. A "failed" gateway is recovered only
// by re-enabling it, which starts a fresh job.
func (s *GatewayService) ReconcileJobs(ctx context.Context) error {
	var gateways []*model.Gateway
	if err := database.GetDB().Where("enable = ? AND status = ?", true, GatewayStatusCreating).Find(&gateways).Error; err != nil {
		return err
	}
	if len(gateways) == 0 {
		return nil
	}
	jobs, err := s.bridge.ListJobs(ctx)
	if err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	for _, g := range gateways {
		// ListJobs is sorted oldest-first; keep the latest create job so an
		// earlier failed attempt never masks a newer running/done re-enable.
		var job *gateway.BridgeJob
		for i := range jobs {
			if jobs[i].Kind == "create" && strings.EqualFold(jobs[i].Country, g.Country) {
				job = &jobs[i]
			}
		}
		reason := jobErrorLost
		if job != nil && job.Error != "" {
			reason = job.Error
		} else if job != nil {
			reason = jobErrorUnknown
		}
		if job == nil {
			// The bridge lost the job (e.g. it restarted) and the gateway
			// has been creating longer than any probe could take.
			if now-g.UpdatedAt <= jobStaleAfterMillis {
				continue
			}
		} else if job.Status != "failed" {
			continue
		}
		if err := database.GetDB().Model(g).Updates(map[string]any{"status": GatewayStatusFailed, "job_error": reason}).Error; err != nil {
			return err
		}
	}
	return nil
}

func (s *GatewayService) reconcileGateway(g *model.Gateway, bg *gateway.BridgeGateway) (*GatewayTransition, error) {
	// A failed gateway stays failed until it is re-enabled; deriving a
	// status from its (empty) exit list would drag it back to "creating".
	if g.Status == GatewayStatusFailed {
		return nil, nil
	}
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
		if err := adoptBridgeIntent(db, g, bg); err != nil {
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
			// An untracked disabled exit was deleted in the panel or disabled
			// out-of-band; re-adding it would resurrect deletes.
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
		RelayHost:   be.RelayHost,
		RelayPort:   be.RelayPort,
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
		"relay_host": be.RelayHost, "relay_port": be.RelayPort,
	}
}

// intentFromBridge is what the bridge actually runs; the panel shows that,
// not a form value it was never built with (e.g. an adopted CLI gateway).
func intentFromBridge(bg *gateway.BridgeGateway) (string, int, bool) {
	if len(bg.Sources) == 0 || bg.TargetCount <= 0 {
		return "", 0, false
	}
	sources := "both"
	if len(bg.Sources) == 1 && (bg.Sources[0] == "vpngate" || bg.Sources[0] == "socks5") {
		sources = bg.Sources[0]
	}
	return sources, bg.TargetCount, true
}

func adoptBridgeIntent(db *gorm.DB, g *model.Gateway, bg *gateway.BridgeGateway) error {
	sources, target, ok := intentFromBridge(bg)
	if !ok || (sources == g.Sources && target == g.TargetExits) {
		return nil
	}
	g.Sources, g.TargetExits = sources, target
	return db.Model(g).Updates(map[string]any{"sources": sources, "target_exits": target}).Error
}

func deriveBridgeGatewayStatus(exits []gateway.BridgeExit) string {
	models := make([]*model.Exit, len(exits))
	for i := range exits {
		models[i] = &model.Exit{Status: exits[i].Status}
	}
	return deriveGatewayStatus(models)
}

func isBridgeJobMissing(err error) bool {
	return isBridgeStatusError(err, http.StatusNotFound, "job_not_found")
}

func isBridgeNotFound(err error) bool {
	return isBridgeStatusError(err, http.StatusNotFound, "")
}

func isBridgeGatewayExists(err error) bool {
	return isBridgeStatusError(err, http.StatusConflict, "gateway_exists")
}

func isBridgeStatusError(err error, status int, msg string) bool {
	var be *gateway.BridgeError
	if !errors.As(err, &be) || be.StatusCode != status {
		return false
	}
	return msg == "" || be.Message == msg
}
