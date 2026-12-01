package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/chengamki-tech/gateroute/v3/internal/database"
	"github.com/chengamki-tech/gateroute/v3/internal/database/model"
	"github.com/chengamki-tech/gateroute/v3/internal/util/json_util"
	"github.com/chengamki-tech/gateroute/v3/internal/xray"
)

// Auto gateway inbounds: one VLESS inbound per enabled gateway, routing to
// that gateway's balancer. The bridge tolerates enabled inbounds only when
// their remark is gw-in-<cc>; any other enabled inbound still stops bridge
// accounting, so the panel must own these rows end to end.

func mustCreateManagementInbound(t *testing.T, clients []model.Client) *model.Inbound {
	t.Helper()
	ib := &model.Inbound{
		UserId:         1,
		Remark:         "vgb-management",
		Enable:         false,
		Port:           23456,
		Protocol:       model.VLESS,
		Settings:       clientsSettings(t, clients),
		StreamSettings: `{"network":"tcp","security":"none"}`,
	}
	if _, _, err := (&InboundService{}).AddInbound(ib); err != nil {
		t.Fatalf("AddInbound management: %v", err)
	}
	return ib
}

func gatewayInboundByRemark(t *testing.T, remark string) *model.Inbound {
	t.Helper()
	var ib model.Inbound
	if err := database.GetDB().Where("remark = ?", remark).First(&ib).Error; err != nil {
		t.Fatalf("load inbound %q: %v", remark, err)
	}
	return &ib
}

func gatewayInboundClientIDs(t *testing.T, inboundID int) []string {
	t.Helper()
	clients, err := (&InboundService{}).ListClientsForInbound(inboundID)
	if err != nil {
		t.Fatalf("ListClientsForInbound: %v", err)
	}
	ids := make([]string, 0, len(clients))
	for _, c := range clients {
		ids = append(ids, c.ID)
	}
	return ids
}

// drainXrayRestart consumes the global restart flag so one test's restart
// does not leak into the next test in the same process.
func drainXrayRestart(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { (&XrayService{}).IsNeedRestartAndSetFalse() })
}

func TestGatewayInbound_CreateEnsuresPairedInbound(t *testing.T) {
	drainXrayRestart(t)
	svc, _ := setupGatewayTest(t)
	alice := model.Client{ID: uuid.NewString(), Email: "alice@gw", SubID: "alice-sub-1234567", Enable: true}
	bob := model.Client{ID: uuid.NewString(), Email: "bob@gw", SubID: "bob-sub-123456789", Enable: true}
	mustCreateManagementInbound(t, []model.Client{alice, bob})

	g := mustCreateGateway(t, svc, "US")

	ib := gatewayInboundByRemark(t, "gw-in-us")
	if !ib.Enable {
		t.Fatal("gateway inbound is disabled, want enabled")
	}
	if ib.Protocol != model.VLESS {
		t.Fatalf("protocol = %v, want vless", ib.Protocol)
	}
	if ib.Port < 24000 || ib.Port > 65535 {
		t.Fatalf("port = %d, want >= 24000", ib.Port)
	}
	if ib.Tag == "" {
		t.Fatal("gateway inbound has no Xray tag")
	}
	if !strings.Contains(ib.Settings, alice.ID) || !strings.Contains(ib.Settings, bob.ID) {
		t.Fatalf("gateway inbound settings %q do not carry both client UUIDs", ib.Settings)
	}
	ids := gatewayInboundClientIDs(t, ib.Id)
	if len(ids) != 2 {
		t.Fatalf("gateway inbound clients = %v, want alice and bob", ids)
	}

	// Creating the same gateway again is a duplicate, not a second inbound.
	if err := svc.Create(context.Background(), &model.Gateway{Country: "US", Sources: "both", TargetExits: 2}); err == nil {
		t.Fatal("duplicate gateway create: got nil error")
	}
	var count int64
	if err := database.GetDB().Model(&model.Inbound{}).Where("remark = ?", "gw-in-us").Count(&count).Error; err != nil {
		t.Fatalf("count gw-in-us: %v", err)
	}
	if count != 1 {
		t.Fatalf("gw-in-us inbounds = %d, want 1", count)
	}
	_ = g
}

func TestGatewayInbound_EnsureIdempotent(t *testing.T) {
	drainXrayRestart(t)
	svc, _ := setupGatewayTest(t)
	alice := model.Client{ID: uuid.NewString(), Email: "alice@gw", SubID: "alice-sub-1234567", Enable: true}
	mustCreateManagementInbound(t, []model.Client{alice})
	g := mustCreateGateway(t, svc, "US")

	first := gatewayInboundByRemark(t, "gw-in-us")
	if changed, err := ensureGatewayInbound(g); err != nil {
		t.Fatalf("ensure again: %v", err)
	} else if changed {
		t.Fatal("second ensure reported a change, want idempotent no-op")
	}
	second := gatewayInboundByRemark(t, "gw-in-us")
	if first.Id != second.Id || first.Port != second.Port {
		t.Fatalf("ensure recreated the inbound: %+v -> %+v", first, second)
	}
}

func TestGatewayInbound_ClientSync(t *testing.T) {
	drainXrayRestart(t)
	svc, _ := setupGatewayTest(t)
	alice := model.Client{ID: uuid.NewString(), Email: "alice@gw", SubID: "alice-sub-1234567", Enable: true}
	mgmt := mustCreateManagementInbound(t, []model.Client{alice})
	g := mustCreateGateway(t, svc, "US")

	carol := model.Client{ID: uuid.NewString(), Email: "carol@gw", SubID: "carol-sub-1234567", Enable: true}
	if _, err := (&ClientService{}).AddInboundClient(&InboundService{}, &model.Inbound{Id: mgmt.Id, Protocol: model.VLESS, Settings: clientsSettings(t, []model.Client{alice, carol})}); err != nil {
		t.Fatalf("add carol to management inbound: %v", err)
	}
	if changed, err := ensureGatewayInbound(g); err != nil {
		t.Fatalf("ensure after client add: %v", err)
	} else if !changed {
		t.Fatal("ensure after a client add reported no change")
	}
	ib := gatewayInboundByRemark(t, "gw-in-us")
	ids := gatewayInboundClientIDs(t, ib.Id)
	if len(ids) != 2 {
		t.Fatalf("gateway inbound clients after sync = %v, want alice and carol", ids)
	}
}

func TestGatewayInbound_DisableEnable(t *testing.T) {
	drainXrayRestart(t)
	svc, _ := setupGatewayTest(t)
	alice := model.Client{ID: uuid.NewString(), Email: "alice@gw", SubID: "alice-sub-1234567", Enable: true}
	mustCreateManagementInbound(t, []model.Client{alice})
	g := mustCreateGateway(t, svc, "US")

	if err := svc.SetEnable(context.Background(), g.Id, false); err != nil {
		t.Fatalf("SetEnable(false): %v", err)
	}
	if ib := gatewayInboundByRemark(t, "gw-in-us"); ib.Enable {
		t.Fatal("gateway inbound still enabled after gateway disable")
	}
	if err := svc.SetEnable(context.Background(), g.Id, true); err != nil {
		t.Fatalf("SetEnable(true): %v", err)
	}
	if ib := gatewayInboundByRemark(t, "gw-in-us"); !ib.Enable {
		t.Fatal("gateway inbound still disabled after gateway re-enable")
	}
}

func TestGatewayInbound_DeleteRemovesInbound(t *testing.T) {
	drainXrayRestart(t)
	svc, _ := setupGatewayTest(t)
	alice := model.Client{ID: uuid.NewString(), Email: "alice@gw", SubID: "alice-sub-1234567", Enable: true}
	mustCreateManagementInbound(t, []model.Client{alice})
	g := mustCreateGateway(t, svc, "US")

	if err := svc.Delete(context.Background(), g.Id); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	var count int64
	if err := database.GetDB().Model(&model.Inbound{}).Where("remark = ?", "gw-in-us").Count(&count).Error; err != nil {
		t.Fatalf("count gw-in-us: %v", err)
	}
	if count != 0 {
		t.Fatal("gateway inbound still exists after gateway delete")
	}
}

func TestGatewayInbound_ReconcilePrunesOrphan(t *testing.T) {
	drainXrayRestart(t)
	svc, _ := setupGatewayTest(t)
	alice := model.Client{ID: uuid.NewString(), Email: "alice@gw", SubID: "alice-sub-1234567", Enable: true}
	mustCreateManagementInbound(t, []model.Client{alice})
	g := mustCreateGateway(t, svc, "US")

	// An orphan gateway inbound (no gateway row) is deleted by reconcile.
	orphan := &model.Inbound{
		Remark:   "gw-in-jp",
		Enable:   true,
		Port:     24001,
		Protocol: model.VLESS,
		Settings: clientsSettings(t, []model.Client{alice}),
	}
	if _, _, err := (&InboundService{}).AddInbound(orphan); err != nil {
		t.Fatalf("AddInbound orphan: %v", err)
	}
	// Deleting the US gateway row directly (not via svc.Delete) leaves its
	// inbound behind; reconcile must recreate it from the enabled gateway.
	if err := database.GetDB().Delete(&model.Inbound{}, gatewayInboundByRemark(t, "gw-in-us").Id).Error; err != nil {
		t.Fatalf("delete gw-in-us: %v", err)
	}
	if _, err := reconcileGatewayInbounds(); err != nil {
		t.Fatalf("reconcileGatewayInbounds: %v", err)
	}
	var count int64
	if err := database.GetDB().Model(&model.Inbound{}).Where("remark = ?", "gw-in-jp").Count(&count).Error; err != nil {
		t.Fatalf("count gw-in-jp: %v", err)
	}
	if count != 0 {
		t.Fatal("orphan gw-in-jp inbound survived reconcile")
	}
	if ib := gatewayInboundByRemark(t, "gw-in-us"); !ib.Enable {
		t.Fatal("reconcile did not recreate the US gateway inbound")
	}
	_ = g
}

func routingRules(t *testing.T, cfg *xray.Config) []map[string]any {
	t.Helper()
	var routing struct {
		Rules []map[string]any `json:"rules"`
	}
	if err := json.Unmarshal(cfg.RouterConfig, &routing); err != nil {
		t.Fatalf("unmarshal routing: %v", err)
	}
	return routing.Rules
}

func TestMergeGatewayRouting(t *testing.T) {
	drainXrayRestart(t)
	svc, _ := setupGatewayTest(t)
	alice := model.Client{ID: uuid.NewString(), Email: "alice@gw", SubID: "alice-sub-1234567", Enable: true}
	mustCreateManagementInbound(t, []model.Client{alice})
	_ = mustCreateGateway(t, svc, "US")

	// A country with no active exit has no balancer yet. Xray cannot start on a
	// rule naming an unknown balancer, and with no rule the inbound's traffic
	// would leave the server directly: it is dropped until an exit is active.
	noBalancer := &xray.Config{
		OutboundConfigs: json_util.RawMessage(`[{"protocol":"freedom","tag":"direct"},{"protocol":"blackhole","tag":"blocked"}]`),
		RouterConfig: json_util.RawMessage(`{
		"rules": [
			{"type": "field", "outboundTag": "direct"}
		]
	}`)}
	mergeGatewayRouting(noBalancer)
	dropRules := routingRules(t, noBalancer)
	if len(dropRules) != 2 {
		t.Fatalf("without a gw-lb-us balancer: rules = %d, want 2 (drop rule, catch-all)", len(dropRules))
	}
	if _, hasBalancer := dropRules[0]["balancerTag"]; hasBalancer {
		t.Fatalf("drop rule must not name a balancer, got %v", dropRules[0])
	}
	if tag, _ := dropRules[0]["outboundTag"].(string); tag != "blocked" {
		t.Fatalf("drop rule outboundTag = %q, want blocked (fail closed)", tag)
	}

	cfg := &xray.Config{RouterConfig: json_util.RawMessage(`{
		"balancers": [{"tag": "gw-lb-us", "selector": ["gw-us-"]}],
		"rules": [
			{"type": "field", "domain": ["geosite:category-ads-all"], "outboundTag": "blocked"},
			{"type": "field", "outboundTag": "direct"}
		]
	}`)}
	mergeGatewayRouting(cfg)
	rules := routingRules(t, cfg)
	if len(rules) != 3 {
		t.Fatalf("rules = %d, want 3 (blocked, gateway, catch-all)", len(rules))
	}
	if tag, _ := rules[0]["outboundTag"].(string); tag != "blocked" {
		t.Fatalf("rule 0 outboundTag = %q, want blocked", tag)
	}
	ib := gatewayInboundByRemark(t, "gw-in-us")
	gwRule := rules[1]
	if tag, _ := gwRule["balancerTag"].(string); tag != "gw-lb-us" {
		t.Fatalf("gateway rule balancerTag = %q, want gw-lb-us", tag)
	}
	if _, hasOut := gwRule["outboundTag"]; hasOut {
		t.Fatalf("gateway rule must not carry outboundTag (a balancer target needs balancerTag), got %v", gwRule["outboundTag"])
	}
	if inboundTags, _ := gwRule["inboundTag"].([]any); len(inboundTags) != 1 || inboundTags[0] != ib.Tag {
		t.Fatalf("gateway rule inboundTag = %v, want [%s]", inboundTags, ib.Tag)
	}
	if tag, _ := rules[2]["outboundTag"].(string); tag != "direct" {
		t.Fatalf("rule 2 outboundTag = %q, want direct", tag)
	}

	// A disabled gateway inbound keeps its rule: the rule has to be live before
	// the inbound is enabled (the core ignores a rule for an inbound it lacks).
	if _, err := setGatewayInboundEnable("US", false); err != nil {
		t.Fatalf("disable gateway inbound: %v", err)
	}
	disabled := &xray.Config{RouterConfig: json_util.RawMessage(`{
		"balancers": [{"tag": "gw-lb-us", "selector": ["gw-us-"]}],
		"rules": [{"type": "field", "outboundTag": "direct"}]
	}`)}
	mergeGatewayRouting(disabled)
	if rules := routingRules(t, disabled); len(rules) != 2 {
		t.Fatalf("disabled gateway inbound: rules = %d, want 2 (its balancer rule + catch-all)", len(rules))
	}
	if _, err := setGatewayInboundEnable("US", true); err != nil {
		t.Fatalf("enable gateway inbound: %v", err)
	}

	// Merging twice must not duplicate the rule.
	mergeGatewayRouting(cfg)
	if rules := routingRules(t, cfg); len(rules) != 3 {
		t.Fatalf("second merge: rules = %d, want 3", len(rules))
	}

	// Deleting the inbound removes its rule on the next merge.
	if _, err := deleteGatewayInbound("US"); err != nil {
		t.Fatalf("deleteGatewayInbound: %v", err)
	}
	mergeGatewayRouting(cfg)
	if rules := routingRules(t, cfg); len(rules) != 2 {
		t.Fatalf("after inbound delete: rules = %d, want 2", len(rules))
	}
}
