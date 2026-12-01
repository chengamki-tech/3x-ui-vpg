package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/chengamki-tech/gateroute/v3/internal/database"
	"github.com/chengamki-tech/gateroute/v3/internal/database/model"
	"github.com/chengamki-tech/gateroute/v3/internal/logger"

	"gorm.io/gorm"
)

// Auto gateway inbounds: one VLESS inbound per enabled gateway, routing to
// that gateway's balancer (gw-lb-<cc>). The bridge tolerates enabled
// inbounds only when their remark is gw-in-<cc> (bridge sync refuses any
// other enabled inbound, and its accounting folds the Xray-counted gateway
// traffic into the pushed totals), so the panel owns these rows end to end:
// create on gateway create, disable/delete with the gateway, and heal them
// on every reconcile pass. The routing rule is derived at Xray config build
// time (mergeGatewayRouting in gateway_xray.go), never stored, so it cannot
// drift from the inbounds that actually exist.

const (
	// GatewayInboundRemarkPrefix marks the panel-owned gateway inbounds.
	GatewayInboundRemarkPrefix = "gw-in-"
	// gatewayInboundPortStart is where auto-assigned gateway ports begin;
	// the bridge's public ports (20000-20199) live below it.
	gatewayInboundPortStart = 24000
)

var gatewayInboundReservedPorts = map[int]bool{
	2053:  true, // panel
	2096:  true, // subscription service
	62789: true, // Xray API
}

// managementInboundRemarks are the remarks the bridge's setup has used for
// the disabled inbound that holds the client records.
var managementInboundRemarks = []string{"vgb-management", "vpngate-bridge"}

func gatewayInboundRemark(country string) string {
	return GatewayInboundRemarkPrefix + strings.ToLower(strings.TrimSpace(country))
}

func gatewayCountryFromRemark(remark string) (string, bool) {
	if !strings.HasPrefix(remark, GatewayInboundRemarkPrefix) {
		return "", false
	}
	cc := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(remark, GatewayInboundRemarkPrefix)))
	if len(cc) != 2 {
		return "", false
	}
	return cc, true
}

// findManagementInbound returns the disabled VLESS inbound that holds the
// client records, or nil when there is none yet.
func findManagementInbound(db *gorm.DB) (*model.Inbound, error) {
	var inbounds []*model.Inbound
	if err := db.Where("protocol = ? AND enable = ?", model.VLESS, false).Find(&inbounds).Error; err != nil {
		return nil, err
	}
	for _, remark := range managementInboundRemarks {
		for _, ib := range inbounds {
			if ib.Remark == remark {
				return ib, nil
			}
		}
	}
	var best *model.Inbound
	bestClients := -1
	for _, ib := range inbounds {
		clients, err := (&InboundService{}).GetClients(ib)
		if err != nil {
			continue
		}
		if len(clients) > bestClients {
			best, bestClients = ib, len(clients)
		}
	}
	return best, nil
}

// gatewayInboundClients returns the clients a gateway inbound must serve:
// the management inbound's clients (the same UUIDs the bridge subscription
// uses), from the normalized tables Xray is built from, plus anything only
// present in the settings JSON.
func gatewayInboundClients(db *gorm.DB) ([]model.Client, error) {
	mgmt, err := findManagementInbound(db)
	if err != nil || mgmt == nil {
		return nil, err
	}
	svc := &InboundService{}
	merged := []model.Client{}
	seen := map[string]bool{}
	if listed, err := svc.ListClientsForInbound(mgmt.Id); err == nil {
		for _, c := range listed {
			if !seen[c.ID] {
				seen[c.ID] = true
				merged = append(merged, c)
			}
		}
	}
	if parsed, err := svc.GetClients(mgmt); err == nil {
		for _, c := range parsed {
			if !seen[c.ID] {
				seen[c.ID] = true
				merged = append(merged, c)
			}
		}
	}
	return merged, nil
}

func gatewayInboundSettings(clients []model.Client) (string, error) {
	if clients == nil {
		clients = []model.Client{}
	}
	raw, err := json.Marshal(map[string]any{"clients": clients, "decryption": "none"})
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func freeGatewayInboundPort(db *gorm.DB) (int, error) {
	var ports []int
	if err := db.Model(&model.Inbound{}).Pluck("port", &ports).Error; err != nil {
		return 0, err
	}
	used := make(map[int]bool, len(ports)+len(gatewayInboundReservedPorts))
	for _, p := range ports {
		used[p] = true
	}
	for p := range gatewayInboundReservedPorts {
		used[p] = true
	}
	for port := gatewayInboundPortStart; port <= 65535; port++ {
		if !used[port] {
			return port, nil
		}
	}
	return 0, fmt.Errorf("no free port for a gateway inbound")
}

func findGatewayInbound(db *gorm.DB, country string) (*model.Inbound, error) {
	var inbound model.Inbound
	if err := db.Where("remark = ?", gatewayInboundRemark(country)).First(&inbound).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &inbound, nil
}

func sameClientSet(a, b []model.Client) bool {
	if len(a) != len(b) {
		return false
	}
	ids := make(map[string]bool, len(a))
	for _, c := range a {
		ids[c.ID] = true
	}
	for _, c := range b {
		if !ids[c.ID] {
			return false
		}
	}
	return true
}

// syncGatewayInboundClients adds clients missing from the paired inbound and
// removes clients no longer on the management inbound, using the client
// endpoints (UpdateInbound deliberately keeps the stored clients: the form
// posts back the clients it loaded, so only the client endpoints may change
// them). It reports whether Xray must restart.
func syncGatewayInboundClients(inbound *model.Inbound, want []model.Client) (bool, error) {
	have, err := (&InboundService{}).ListClientsForInbound(inbound.Id)
	if err != nil {
		return false, err
	}
	if sameClientSet(have, want) {
		return false, nil
	}
	svc := &ClientService{}
	inboundSvc := &InboundService{}
	changed := false
	// Add the missing ones (AddInboundClient dedupes against the existing
	// set, so passing the full wanted list is safe).
	settings, err := gatewayInboundSettings(want)
	if err != nil {
		return false, err
	}
	if needRestart, err := svc.AddInboundClient(inboundSvc, &model.Inbound{Id: inbound.Id, Protocol: model.VLESS, Settings: settings}); err != nil {
		return changed, err
	} else if needRestart {
		changed = true
	}
	// Remove the ones that left the management inbound (detach from this
	// inbound only; keep the client record and its traffic stats).
	wantIDs := make(map[string]bool, len(want))
	for _, c := range want {
		wantIDs[c.ID] = true
	}
	for _, c := range have {
		if wantIDs[c.ID] || c.Email == "" {
			continue
		}
		if needRestart, err := svc.DelInboundClientByEmail(inboundSvc, inbound.Id, c.Email, true, false); err != nil {
			return changed, err
		} else if needRestart {
			changed = true
		}
	}
	return changed, nil
}

// ensureGatewayInbound creates the paired inbound for an enabled gateway
// (or enables it and syncs its clients), and reports whether Xray must
// restart. It is idempotent: a second call with nothing to do is a no-op.
func ensureGatewayInbound(g *model.Gateway) (bool, error) {
	db := database.GetDB()
	existing, err := findGatewayInbound(db, g.Country)
	if err != nil {
		return false, err
	}
	clients, err := gatewayInboundClients(db)
	if err != nil {
		return false, err
	}
	svc := &InboundService{}
	if existing == nil {
		port, err := freeGatewayInboundPort(db)
		if err != nil {
			return false, err
		}
		// Created disabled, so it is not added to the running core yet: its
		// routing rule must be live first, or its traffic would leave the
		// server directly until the next config sync.
		inbound := &model.Inbound{
			Remark:   gatewayInboundRemark(g.Country),
			Enable:   false,
			Port:     port,
			Protocol: model.VLESS,
		}
		if settings, err := gatewayInboundSettings(clients); err != nil {
			return false, err
		} else {
			inbound.Settings = settings
		}
		if mgmt, _ := findManagementInbound(db); mgmt != nil {
			inbound.UserId = mgmt.UserId
			inbound.Listen = mgmt.Listen
			inbound.StreamSettings = mgmt.StreamSettings
			inbound.Sniffing = mgmt.Sniffing
		}
		if inbound.StreamSettings == "" {
			inbound.StreamSettings = `{"network":"tcp","security":"none"}`
		}
		created, _, err := svc.AddInbound(inbound)
		if err != nil {
			return false, err
		}
		return enableGatewayInboundAfterRouting(svc, created.Id)
	}
	changed := false
	if !existing.Enable {
		if restart, err := enableGatewayInboundAfterRouting(svc, existing.Id); err != nil {
			return false, err
		} else if restart {
			changed = true
		}
		changed = true
	}
	if c, err := syncGatewayInboundClients(existing, clients); err != nil {
		return changed, err
	} else if c {
		changed = true
	}
	return changed, nil
}

// enableGatewayInboundAfterRouting applies the routing config (which carries
// the inbound's rule: balancer or drop) and only then enables the inbound,
// so it never listens without a rule. It reports whether Xray still needs a
// restart.
func enableGatewayInboundAfterRouting(svc *InboundService, id int) (bool, error) {
	// With no running core nothing can leak: it starts later with the rule in
	// its config. With one, the rule goes in first, and if that fails the
	// inbound stays disabled (the reconcile pass retries).
	if process := currentXrayProcess(); process != nil && process.IsRunning() {
		if err := (&XrayService{}).RestartXray(false); err != nil {
			return true, err
		}
	}
	return svc.SetInboundEnable(id, true)
}

// setGatewayInboundEnable enables or disables the paired inbound, and
// reports whether Xray must restart. Missing is a no-op.
func setGatewayInboundEnable(country string, enable bool) (bool, error) {
	db := database.GetDB()
	existing, err := findGatewayInbound(db, country)
	if err != nil || existing == nil || existing.Enable == enable {
		return false, err
	}
	changed, err := (&InboundService{}).SetInboundEnable(existing.Id, enable)
	return changed, err
}

// deleteGatewayInbound removes the paired inbound, and reports whether
// Xray must restart. Missing is a no-op.
func deleteGatewayInbound(country string) (bool, error) {
	db := database.GetDB()
	existing, err := findGatewayInbound(db, country)
	if err != nil || existing == nil {
		return false, err
	}
	return (&InboundService{}).DelInbound(existing.Id)
}

// reconcileGatewayInbounds heals the paired inbounds for every gateway row
// (enabled: create/enable/sync clients; disabled: disable) and deletes
// orphan gateway inbounds whose gateway row is gone. It reports whether
// Xray must restart. Failures are logged, never fatal: the next pass retries.
func reconcileGatewayInbounds() (bool, error) {
	db := database.GetDB()
	var gateways []*model.Gateway
	if err := db.Find(&gateways).Error; err != nil {
		return false, err
	}
	changed := false
	wanted := make(map[string]bool, len(gateways))
	for _, g := range gateways {
		wanted[gatewayInboundRemark(g.Country)] = true
		if !g.Enable {
			if c, err := setGatewayInboundEnable(g.Country, false); err != nil {
				logger.Warning("gateway inbound disable failed for", g.Country, ":", err)
			} else if c {
				changed = true
			}
			continue
		}
		if c, err := ensureGatewayInbound(g); err != nil {
			logger.Warning("gateway inbound ensure failed for", g.Country, ":", err)
		} else if c {
			changed = true
		}
	}
	var inbounds []*model.Inbound
	if err := db.Where("remark LIKE ?", GatewayInboundRemarkPrefix+"%").Find(&inbounds).Error; err != nil {
		return changed, err
	}
	for _, ib := range inbounds {
		if wanted[ib.Remark] {
			continue
		}
		if cc, ok := gatewayCountryFromRemark(ib.Remark); ok {
			if c, err := deleteGatewayInbound(cc); err != nil {
				logger.Warning("gateway inbound orphan delete failed for", cc, ":", err)
			} else if c {
				changed = true
			}
		}
	}
	return changed, nil
}
