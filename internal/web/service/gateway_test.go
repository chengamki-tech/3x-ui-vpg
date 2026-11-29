package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service/gateway"

	"gorm.io/gorm"
)

// fakeBridge records the panel's calls; its state is what reconcile reads
// back.
type fakeBridge struct {
	mu       sync.Mutex
	gateways map[string]*gateway.BridgeGateway
	// failCreate, when non-zero, makes POST /gateways answer with that status.
	failCreate int
	deleted    []string
	disabled   []string
	swapped    []string
}

func newFakeBridge(t *testing.T) (*fakeBridge, *httptest.Server, string) {
	t.Helper()
	fb := &fakeBridge{gateways: map[string]*gateway.BridgeGateway{}}
	srv := httptest.NewServer(http.HandlerFunc(fb.handle))
	t.Cleanup(srv.Close)
	tokenPath := filepath.Join(t.TempDir(), "gateway-api.token")
	if err := os.WriteFile(tokenPath, []byte("test-token"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	return fb, srv, tokenPath
}

func (fb *fakeBridge) service(t *testing.T, srv *httptest.Server, tokenPath string) *GatewayService {
	t.Helper()
	return NewGatewayServiceWithBridge(gateway.NewClientWith(srv.URL, tokenPath, 0))
}

func (fb *fakeBridge) handle(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer test-token" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	fb.mu.Lock()
	defer fb.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/health":
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodGet && r.URL.Path == "/gateways":
		list := make([]gateway.BridgeGateway, 0, len(fb.gateways))
		for _, g := range fb.gateways {
			list = append(list, *g)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"gateways": list})
	case r.Method == http.MethodPost && r.URL.Path == "/gateways":
		if fb.failCreate != 0 {
			w.WriteHeader(fb.failCreate)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "no_qualified_exit"})
			return
		}
		var req gateway.CreateGatewayRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		gw := &gateway.BridgeGateway{Country: req.Country, Sources: req.Sources}
		for i := 0; i < req.Count; i++ {
			gw.Exits = append(gw.Exits, gateway.BridgeExit{
				ExitId: fmt.Sprintf("%s-exit-%02d", strings.ToLower(req.Country), i+1),
				Kind:   "socks5", Label: fmt.Sprintf("%s-EXIT-%02d", req.Country, i+1),
				Country: req.Country, Region: "TX", City: "Houston",
				ExitIP: "1.2.3.4", VlessPort: 10000 + i, Hy2Port: 20000 + i,
				Status: "active", LatencyMs: 42, SpeedBps: 1 << 20,
			})
		}
		fb.gateways[req.Country] = gw
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(gw)
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "gateways":
		gw, ok := fb.gateways[parts[1]]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
			return
		}
		_ = json.NewEncoder(w).Encode(gw)
	case r.Method == http.MethodDelete && len(parts) == 2 && parts[0] == "gateways":
		delete(fb.gateways, parts[1])
		fb.deleted = append(fb.deleted, parts[1])
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && len(parts) == 5 && parts[0] == "gateways" && parts[2] == "exits" && parts[4] == "swap":
		gw, ok := fb.gateways[parts[1]]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fb.swapped = append(fb.swapped, parts[3])
		replacement := gateway.BridgeExit{
			ExitId: parts[3] + "-replacement", Kind: "socks5",
			Label: "REPLACEMENT", Country: parts[1], Region: "TX", City: "Dallas",
			ExitIP: "5.6.7.8", VlessPort: 10099, Hy2Port: 20099, Status: "active", LatencyMs: 30,
		}
		for i := range gw.Exits {
			if gw.Exits[i].ExitId == parts[3] {
				gw.Exits[i] = replacement
			}
		}
		_ = json.NewEncoder(w).Encode(replacement)
	case r.Method == http.MethodPost && len(parts) == 5 && parts[0] == "gateways" && parts[2] == "exits" && parts[4] == "enable":
		gw, ok := fb.gateways[parts[1]]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req gateway.ExitEnableRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		status := "active"
		if !req.Enable {
			status = "disabled"
			fb.disabled = append(fb.disabled, parts[3])
		}
		for i := range gw.Exits {
			if gw.Exits[i].ExitId == parts[3] {
				gw.Exits[i].Status = status
				_ = json.NewEncoder(w).Encode(gw.Exits[i])
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func setupGatewayTest(t *testing.T) (*GatewayService, *fakeBridge) {
	t.Helper()
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	fb, srv, tokenPath := newFakeBridge(t)
	return fb.service(t, srv, tokenPath), fb
}

func mustCreateGateway(t *testing.T, svc *GatewayService, country string) *model.Gateway {
	t.Helper()
	g := &model.Gateway{Country: country, Label: country + " gateway", Sources: "both", TargetExits: 2}
	if err := svc.Create(context.Background(), g); err != nil {
		t.Fatalf("Create %s: %v", country, err)
	}
	return g
}

func TestGatewayCreateValidation(t *testing.T) {
	cases := []struct {
		name        string
		gateway     model.Gateway
		wantErrPart string
	}{
		{"three-letter country", model.Gateway{Country: "USA"}, "two-letter"},
		{"one-letter country", model.Gateway{Country: "U"}, "two-letter"},
		{"digit in country", model.Gateway{Country: "U1"}, "two-letter"},
		{"empty country", model.Gateway{Country: ""}, "two-letter"},
		{"bad sources", model.Gateway{Country: "US", Sources: "tor"}, "sources"},
		{"target above cap", model.Gateway{Country: "US", TargetExits: 11}, "1-10"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := setupGatewayTest(t)
			g := tc.gateway
			if err := svc.Create(context.Background(), &g); err == nil {
				t.Fatal("Create: got nil error")
			} else if !strings.Contains(err.Error(), tc.wantErrPart) {
				t.Errorf("err = %v, want it to mention %q", err, tc.wantErrPart)
			}
		})
	}
}

func TestGatewayCreateNormalizesCountryAndDefaults(t *testing.T) {
	svc, _ := setupGatewayTest(t)
	g := &model.Gateway{Country: " us ", Sources: ""}
	if err := svc.Create(context.Background(), g); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if g.Country != "US" {
		t.Errorf("Country = %q, want US", g.Country)
	}
	if g.Sources != "both" {
		t.Errorf("Sources = %q, want both", g.Sources)
	}
	if g.TargetExits != DefaultTargetExits {
		t.Errorf("TargetExits = %d, want %d", g.TargetExits, DefaultTargetExits)
	}
	if g.Status != GatewayStatusCreating {
		t.Errorf("Status = %q, want creating", g.Status)
	}
	exits, err := svc.ListExits(g.Id)
	if err != nil {
		t.Fatalf("ListExits: %v", err)
	}
	if len(exits) != DefaultTargetExits {
		t.Errorf("exits = %d, want %d from the bridge report", len(exits), DefaultTargetExits)
	}
	if exits[0].ExitId != "us-exit-01" || exits[0].Status != "active" {
		t.Errorf("first exit = %+v, want us-exit-01 active", exits[0])
	}
}

func TestGatewayCreateDuplicateCountry(t *testing.T) {
	svc, _ := setupGatewayTest(t)
	mustCreateGateway(t, svc, "US")
	dup := &model.Gateway{Country: "US", Sources: "both", TargetExits: 2}
	if err := svc.Create(context.Background(), dup); err == nil {
		t.Fatal("second Create for US: got nil error, want the unique Country constraint to reject it")
	}
	var count int64
	if err := database.GetDB().Model(&model.Gateway{}).Where("country = ?", "US").Count(&count).Error; err != nil {
		t.Fatalf("count gateways: %v", err)
	}
	if count != 1 {
		t.Errorf("US gateways = %d, want 1", count)
	}
}

func TestGatewayCreateBridgeConflictLeavesNoRow(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	fb.failCreate = http.StatusConflict
	g := &model.Gateway{Country: "JP", Sources: "both", TargetExits: 4}
	err := svc.Create(context.Background(), g)
	if err == nil {
		t.Fatal("Create with 409 bridge: got nil error")
	}
	if !errors.Is(err, gateway.ErrNoQualifiedExit) {
		t.Errorf("err = %v, want it to wrap ErrNoQualifiedExit", err)
	}
	var count int64
	if err := database.GetDB().Model(&model.Gateway{}).Count(&count).Error; err != nil {
		t.Fatalf("count gateways: %v", err)
	}
	if count != 0 {
		t.Errorf("gateways = %d, want 0: a bridge refusal must leave no panel row", count)
	}
}

func TestGatewaySwapExit(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	g := mustCreateGateway(t, svc, "US")
	swapped, err := svc.SwapExit(context.Background(), g.Id, "us-exit-01")
	if err != nil {
		t.Fatalf("SwapExit: %v", err)
	}
	if swapped.ExitId != "us-exit-01-replacement" {
		t.Errorf("swapped ExitId = %q, want us-exit-01-replacement", swapped.ExitId)
	}
	if len(fb.swapped) != 1 || fb.swapped[0] != "us-exit-01" {
		t.Errorf("bridge swaps = %v, want [us-exit-01]", fb.swapped)
	}
	exits, err := svc.ListExits(g.Id)
	if err != nil {
		t.Fatalf("ListExits: %v", err)
	}
	if len(exits) != 2 {
		t.Fatalf("exits = %d, want 2 (swap replaces, not adds)", len(exits))
	}
	for _, e := range exits {
		if e.ExitId == "us-exit-01" {
			t.Errorf("old exit us-exit-01 is still recorded after swap")
		}
	}
}

func TestGatewaySetExitEnable(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	g := mustCreateGateway(t, svc, "US")
	disabled, err := svc.SetExitEnable(context.Background(), g.Id, "us-exit-01", false)
	if err != nil {
		t.Fatalf("SetExitEnable: %v", err)
	}
	if disabled.Status != "disabled" {
		t.Errorf("status = %q, want disabled", disabled.Status)
	}
	if len(fb.disabled) != 1 {
		t.Errorf("bridge disables = %v, want one call", fb.disabled)
	}
}

func TestGatewayTestExit(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	g := mustCreateGateway(t, svc, "US")
	result, err := svc.TestExit(context.Background(), g.Id, "us-exit-01")
	if err != nil {
		t.Fatalf("TestExit: %v", err)
	}
	if !result.Success || result.LatencyMs != 42 || result.ExitIP != "1.2.3.4" {
		t.Errorf("result = %+v, want success with latency 42 and exit IP 1.2.3.4", result)
	}
	fb.mu.Lock()
	fb.gateways["US"].Exits[0].Status = "failed"
	fb.mu.Unlock()
	result, err = svc.TestExit(context.Background(), g.Id, "us-exit-01")
	if err != nil {
		t.Fatalf("TestExit on failed exit: %v", err)
	}
	if result.Success {
		t.Errorf("result = %+v, want Success=false for a failed exit", result)
	}
	if _, err := svc.TestExit(context.Background(), g.Id, "us-exit-99"); err == nil {
		t.Fatal("TestExit on unknown exit: got nil error")
	}
}

func TestGatewayReconcile(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	g := mustCreateGateway(t, svc, "US")

	t.Run("bridge adds an exit the panel lacks", func(t *testing.T) {
		fb.mu.Lock()
		fb.gateways["US"].Exits = append(fb.gateways["US"].Exits, gateway.BridgeExit{
			ExitId: "us-exit-03", Kind: "socks5", Country: "US", Status: "active", LatencyMs: 55,
		})
		fb.mu.Unlock()
		if _, err := svc.ReconcileAll(context.Background()); err != nil {
			t.Fatalf("ReconcileAll: %v", err)
		}
		exits, err := svc.ListExits(g.Id)
		if err != nil {
			t.Fatalf("ListExits: %v", err)
		}
		if len(exits) != 3 {
			t.Fatalf("exits = %d, want 3 after the bridge added one", len(exits))
		}
		found := false
		for _, e := range exits {
			if e.ExitId == "us-exit-03" && e.LatencyMs == 55 {
				found = true
			}
		}
		if !found {
			t.Errorf("us-exit-03 was not inserted from the bridge report")
		}
	})

	t.Run("one miss keeps the exit, two misses mark it failed", func(t *testing.T) {
		fb.mu.Lock()
		kept := fb.gateways["US"].Exits[:0]
		for _, e := range fb.gateways["US"].Exits {
			if e.ExitId != "us-exit-02" {
				kept = append(kept, e)
			}
		}
		fb.gateways["US"].Exits = kept
		fb.mu.Unlock()
		if _, err := svc.ReconcileAll(context.Background()); err != nil {
			t.Fatalf("ReconcileAll: %v", err)
		}
		exits, _ := svc.ListExits(g.Id)
		var missing *model.Exit
		for _, e := range exits {
			if e.ExitId == "us-exit-02" {
				missing = e
			}
		}
		if missing == nil {
			t.Fatal("us-exit-02 vanished after one miss; one miss must be tolerated")
		}
		if missing.Status != "active" || missing.MissStreak != 1 {
			t.Errorf("after one miss: status=%q missStreak=%d, want active/1", missing.Status, missing.MissStreak)
		}
		if _, err := svc.ReconcileAll(context.Background()); err != nil {
			t.Fatalf("ReconcileAll: %v", err)
		}
		exits, _ = svc.ListExits(g.Id)
		for _, e := range exits {
			if e.ExitId == "us-exit-02" && e.Status != "failed" {
				t.Errorf("after two misses: status=%q, want failed", e.Status)
			}
		}
	})

	t.Run("gateway status follows its exits", func(t *testing.T) {
		// us-exit-02 is failed, the others active: gateway must be degraded.
		got, err := svc.GetById(g.Id)
		if err != nil {
			t.Fatalf("GetById: %v", err)
		}
		if got.Status != GatewayStatusDegraded {
			t.Errorf("gateway status = %q, want degraded", got.Status)
		}
		// Bridge drops the whole gateway: remaining exits miss again and the
		// gateway goes down once the last active exit fails.
		fb.mu.Lock()
		delete(fb.gateways, "US")
		fb.mu.Unlock()
		if _, err := svc.ReconcileAll(context.Background()); err != nil {
			t.Fatalf("ReconcileAll: %v", err)
		}
		if _, err := svc.ReconcileAll(context.Background()); err != nil {
			t.Fatalf("ReconcileAll: %v", err)
		}
		got, _ = svc.GetById(g.Id)
		if got.Status != GatewayStatusDown {
			t.Errorf("gateway status = %q, want down after all exits failed", got.Status)
		}
	})
}

func TestGatewayReconcileReturnsTransitions(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	g := mustCreateGateway(t, svc, "US")
	fb.mu.Lock()
	for i := range fb.gateways["US"].Exits {
		fb.gateways["US"].Exits[i].Status = "failed"
	}
	fb.mu.Unlock()
	transitions, err := svc.ReconcileAll(context.Background())
	if err != nil {
		t.Fatalf("ReconcileAll: %v", err)
	}
	if len(transitions) != 1 {
		t.Fatalf("transitions = %+v, want one creating->down transition", transitions)
	}
	tr := transitions[0]
	if tr.GatewayId != g.Id || tr.Country != "US" || tr.From != GatewayStatusCreating || tr.To != GatewayStatusDown {
		t.Errorf("transition = %+v, want {US creating->down}", tr)
	}
}

func TestGatewayDeleteExit(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	g := mustCreateGateway(t, svc, "US")
	if err := svc.DeleteExit(context.Background(), g.Id, "us-exit-01"); err != nil {
		t.Fatalf("DeleteExit: %v", err)
	}
	if len(fb.disabled) != 1 || fb.disabled[0] != "us-exit-01" {
		t.Errorf("bridge disables = %v, want the exit taken offline first", fb.disabled)
	}
	exits, _ := svc.ListExits(g.Id)
	if len(exits) != 1 {
		t.Errorf("exits = %d, want 1 after delete", len(exits))
	}
	// Reconcile must not resurrect the deleted exit: the bridge still lists
	// it, but as disabled.
	if _, err := svc.ReconcileAll(context.Background()); err != nil {
		t.Fatalf("ReconcileAll: %v", err)
	}
	exits, _ = svc.ListExits(g.Id)
	if len(exits) != 1 {
		t.Errorf("exits = %d after reconcile, want 1 (no resurrection)", len(exits))
	}
}

func TestGatewayDelete(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	g := mustCreateGateway(t, svc, "US")
	if err := svc.Delete(context.Background(), g.Id); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if len(fb.deleted) != 1 || fb.deleted[0] != "US" {
		t.Errorf("bridge deletes = %v, want [US]", fb.deleted)
	}
	if _, err := svc.GetById(g.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("GetById after delete: err = %v, want ErrRecordNotFound", err)
	}
	exits, _ := svc.ListExits(g.Id)
	if len(exits) != 0 {
		t.Errorf("exits = %d after gateway delete, want 0", len(exits))
	}
}

func TestGatewaySetEnable(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	g := mustCreateGateway(t, svc, "US")
	if err := svc.SetEnable(context.Background(), g.Id, false); err != nil {
		t.Fatalf("SetEnable(false): %v", err)
	}
	if len(fb.deleted) != 1 {
		t.Errorf("bridge deletes = %v, want the gateway taken down", fb.deleted)
	}
	got, _ := svc.GetById(g.Id)
	if got.Enable || got.Status != GatewayStatusDown {
		t.Errorf("after disable: enable=%v status=%q, want false/down", got.Enable, got.Status)
	}
	if err := svc.SetEnable(context.Background(), g.Id, true); err != nil {
		t.Fatalf("SetEnable(true): %v", err)
	}
	got, _ = svc.GetById(g.Id)
	if !got.Enable {
		t.Errorf("after re-enable: enable=%v, want true", got.Enable)
	}
	exits, _ := svc.ListExits(g.Id)
	if len(exits) != 2 {
		t.Errorf("exits = %d after re-enable, want the bridge rebuild recorded", len(exits))
	}
}

func TestExitUniqueExitId(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	first := &model.Exit{GatewayId: 1, ExitId: "us-exit-01", Status: "active"}
	if err := db.Create(first).Error; err != nil {
		t.Fatalf("create first exit: %v", err)
	}
	dup := &model.Exit{GatewayId: 1, ExitId: "us-exit-01", Status: "active"}
	if err := db.Create(dup).Error; err == nil {
		t.Fatal("second Exit with the same ExitId: got nil error, want the unique constraint to reject it")
	}
}

// A panel with no enabled gateway must not dial the bridge: most installs run
// no bridge, and the 30s sync job would log a failure on every tick.
func TestGatewayReconcileAllSkipsBridgeWithoutEnabledGateways(t *testing.T) {
	svc, _ := setupGatewayTest(t)
	g := mustCreateGateway(t, svc, "US")
	if err := svc.SetEnable(context.Background(), g.Id, false); err != nil {
		t.Fatalf("SetEnable false: %v", err)
	}
	absent := NewGatewayServiceWithBridge(gateway.NewClientWith("http://127.0.0.1:1", filepath.Join(t.TempDir(), "missing.token"), 0))
	transitions, err := absent.ReconcileAll(context.Background())
	if err != nil || len(transitions) != 0 {
		t.Fatalf("ReconcileAll = %v, %v; want no transitions and no error", transitions, err)
	}
}
