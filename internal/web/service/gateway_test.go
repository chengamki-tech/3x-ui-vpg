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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/database"
	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/database/dbtest"
	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/database/model"
	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/web/service/gateway"

	"gorm.io/gorm"
)

// fakeBridge records the panel's calls; its state is what reconcile reads
// back. Slow mutations answer 202 with an already-done job, like the real
// bridge would once its probe finishes; the panel only learns the outcome
// through reconcile, never from the 202.
type fakeBridge struct {
	mu       sync.Mutex
	gateways map[string]*gateway.BridgeGateway
	jobs     map[string]*gateway.BridgeJob
	jobOrder []string
	jobSeq   int
	// failCreate, when non-zero, makes POST /gateways answer with that status.
	failCreate int
	// failCreateJob makes POST /gateways answer 202 with a failed job and
	// creates nothing, like a probe that found no qualified exit.
	failCreateJob bool
	// dropJobs makes GET /jobs answer with no jobs, like a bridge that lost
	// them (e.g. it restarted).
	dropJobs bool
	// failSwapJob makes a swap answer 202 with a failed no_standby job and
	// change nothing, like a bridge with no spare qualified exit.
	failSwapJob bool
	deleted     []string
	disabled    []string
	swapped     []string
}

func (fb *fakeBridge) newJob(kind, country, exitID, status string, result any, errStr string, statusCode int) *gateway.BridgeJob {
	fb.jobSeq++
	raw, _ := json.Marshal(result)
	job := &gateway.BridgeJob{
		JobID: fmt.Sprintf("job-%03d", fb.jobSeq), Kind: kind, Country: country,
		ExitID: exitID, Status: status, Result: raw, Error: errStr, StatusCode: statusCode,
	}
	fb.jobs[job.JobID] = job
	fb.jobOrder = append(fb.jobOrder, job.JobID)
	return job
}

func newFakeBridge(t *testing.T) (*fakeBridge, *httptest.Server, string) {
	t.Helper()
	fb := &fakeBridge{gateways: map[string]*gateway.BridgeGateway{}, jobs: map[string]*gateway.BridgeJob{}}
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
		if fb.gateways[req.Country] != nil {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "gateway_exists"})
			return
		}
		if fb.failCreateJob {
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(fb.newJob("create", req.Country, "", "failed", nil, "no_qualified_exit", http.StatusConflict))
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
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(fb.newJob("create", req.Country, "", "done", gw, "", 0))
	case r.Method == http.MethodGet && r.URL.Path == "/jobs":
		list := make([]gateway.BridgeJob, 0, len(fb.jobOrder))
		if !fb.dropJobs {
			for _, id := range fb.jobOrder {
				list = append(list, *fb.jobs[id])
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jobs": list})
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "jobs":
		job, ok := fb.jobs[parts[1]]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "job_not_found"})
			return
		}
		_ = json.NewEncoder(w).Encode(job)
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
		if fb.failSwapJob {
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(fb.newJob("swap", parts[1], parts[3], "failed", nil, "no_standby", http.StatusConflict))
			return
		}
		// A swap keeps the exit id and ports (the same slot, re-pointed at
		// a fresh proxy); only the exit IP changes. The fake must model
		// the real bridge, not invent a new id or new ports.
		replacement := gateway.BridgeExit{
			ExitId: parts[3], Kind: "socks5",
			Label: "REPLACEMENT", Country: parts[1], Region: "TX", City: "Dallas",
			ExitIP: "5.6.7.8", Status: "active", LatencyMs: 30,
		}
		for i := range gw.Exits {
			if gw.Exits[i].ExitId == parts[3] {
				replacement.VlessPort = gw.Exits[i].VlessPort
				replacement.Hy2Port = gw.Exits[i].Hy2Port
				gw.Exits[i] = replacement
			}
		}
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(fb.newJob("swap", parts[1], parts[3], "done", replacement, "", 0))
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
				if !req.Enable {
					_ = json.NewEncoder(w).Encode(gw.Exits[i])
					return
				}
				w.WriteHeader(http.StatusAccepted)
				_ = json.NewEncoder(w).Encode(fb.newJob("enable", parts[1], parts[3], "done", gw.Exits[i], "", 0))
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

func TestGatewayCreateAllowsMoreThanTenExits(t *testing.T) {
	svc, bridge := setupGatewayTest(t)
	g := &model.Gateway{Country: "US", Sources: "both", TargetExits: 15}
	if err := svc.Create(context.Background(), g); err != nil {
		t.Fatalf("Create with TargetExits=15: %v", err)
	}
	if g.TargetExits != 15 {
		t.Errorf("TargetExits = %d, want 15", g.TargetExits)
	}
	if gw := bridge.gateways["US"]; gw == nil || len(gw.Exits) != 15 {
		t.Fatalf("bridge gateway US exits = %v, want 15", gw)
	}
	if err := svc.Update(context.Background(), g.Id, &model.Gateway{
		Country: "US", Sources: "both", TargetExits: 20,
	}); err != nil {
		t.Fatalf("Update with TargetExits=20: %v", err)
	}
	if gw := bridge.gateways["US"]; gw == nil || len(gw.Exits) != 20 {
		t.Fatalf("bridge gateway US exits after update = %v, want 20", gw)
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
	// Create only starts the job: no exits are recorded until reconcile
	// reads the bridge's report.
	exits, err := svc.ListExits(g.Id)
	if err != nil {
		t.Fatalf("ListExits: %v", err)
	}
	if len(exits) != 0 {
		t.Errorf("exits = %d right after Create, want 0 (the job has not been reconciled yet)", len(exits))
	}
	if _, err := svc.ReconcileAll(context.Background()); err != nil {
		t.Fatalf("ReconcileAll: %v", err)
	}
	exits, err = svc.ListExits(g.Id)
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
	if _, err := svc.ReconcileAll(context.Background()); err != nil {
		t.Fatalf("ReconcileAll: %v", err)
	}
	swapped, err := svc.SwapExit(context.Background(), g.Id, "us-exit-01")
	if err != nil {
		t.Fatalf("SwapExit: %v", err)
	}
	// Swap only starts the job: the row returned is the one being swapped.
	if swapped.ExitId != "us-exit-01" {
		t.Errorf("swapped ExitId = %q, want the recorded us-exit-01 until reconcile", swapped.ExitId)
	}
	if len(fb.swapped) != 1 || fb.swapped[0] != "us-exit-01" {
		t.Errorf("bridge swaps = %v, want [us-exit-01]", fb.swapped)
	}
	// The replacement (same exit id, new exit IP) shows up in reconcile.
	if _, err := svc.ReconcileAll(context.Background()); err != nil {
		t.Fatalf("ReconcileAll: %v", err)
	}
	exits, err := svc.ListExits(g.Id)
	if err != nil {
		t.Fatalf("ListExits: %v", err)
	}
	if len(exits) != 2 {
		t.Fatalf("exits = %d, want 2 (swap replaces, not adds)", len(exits))
	}
	for _, e := range exits {
		if e.ExitId == "us-exit-01" && e.ExitIP != "5.6.7.8" {
			t.Errorf("us-exit-01 exit IP = %q, want 5.6.7.8 after swap", e.ExitIP)
		}
	}
}

func TestGatewaySetExitEnable(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	g := mustCreateGateway(t, svc, "US")
	if _, err := svc.ReconcileAll(context.Background()); err != nil {
		t.Fatalf("ReconcileAll: %v", err)
	}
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
	// Re-enabling starts a job; the row stays disabled until reconcile
	// reads the bridge's report.
	reenabled, err := svc.SetExitEnable(context.Background(), g.Id, "us-exit-01", true)
	if err != nil {
		t.Fatalf("SetExitEnable(true): %v", err)
	}
	if reenabled.Status != "disabled" {
		t.Errorf("status = %q right after re-enable, want disabled until reconcile", reenabled.Status)
	}
	if _, err := svc.ReconcileAll(context.Background()); err != nil {
		t.Fatalf("ReconcileAll: %v", err)
	}
	exits, _ := svc.ListExits(g.Id)
	for _, e := range exits {
		if e.ExitId == "us-exit-01" && e.Status != "active" {
			t.Errorf("after reconcile: status=%q, want active", e.Status)
		}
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
	if _, err := svc.ReconcileAll(context.Background()); err != nil {
		t.Fatalf("ReconcileAll: %v", err)
	}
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
	// Re-enable only starts the job: the rebuild is recorded by reconcile.
	if _, err := svc.ReconcileAll(context.Background()); err != nil {
		t.Fatalf("ReconcileAll: %v", err)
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

// A create job that fails must mark the gateway failed, and reconcile must
// leave it there until it is re-enabled.
func TestGatewayCreateJobFailureMarksGatewayFailed(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	fb.failCreateJob = true
	g := &model.Gateway{Country: "JP", Sources: "both", TargetExits: 2}
	if err := svc.Create(context.Background(), g); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, _ := svc.GetById(g.Id)
	if got.Status != GatewayStatusCreating {
		t.Fatalf("status = %q, want creating", got.Status)
	}
	if _, err := svc.ReconcileAll(context.Background()); err != nil {
		t.Fatalf("ReconcileAll: %v", err)
	}
	if err := svc.ReconcileJobs(context.Background()); err != nil {
		t.Fatalf("ReconcileJobs: %v", err)
	}
	got, _ = svc.GetById(g.Id)
	if got.Status != GatewayStatusFailed || got.JobError != "no_qualified_exit" {
		t.Errorf("status=%q jobError=%q, want failed with the bridge's reason", got.Status, got.JobError)
	}
	// Reconcile must leave a failed gateway alone, not drag it back to
	// "creating" from its empty exit list.
	if _, err := svc.ReconcileAll(context.Background()); err != nil {
		t.Fatalf("ReconcileAll: %v", err)
	}
	got, _ = svc.GetById(g.Id)
	if got.Status != GatewayStatusFailed {
		t.Errorf("status = %q after reconcile, want failed to stick", got.Status)
	}
	// Re-enabling starts a fresh job and recovers the gateway, even though
	// it was never disabled.
	fb.failCreateJob = false
	if err := svc.SetEnable(context.Background(), g.Id, true); err != nil {
		t.Fatalf("SetEnable(true): %v", err)
	}
	got, _ = svc.GetById(g.Id)
	if got.Status != GatewayStatusCreating || got.JobError != "" {
		t.Errorf("status=%q jobError=%q after re-enable, want creating with the old reason cleared", got.Status, got.JobError)
	}
	if _, err := svc.ReconcileAll(context.Background()); err != nil {
		t.Fatalf("ReconcileAll: %v", err)
	}
	got, _ = svc.GetById(g.Id)
	if got.Status != GatewayStatusActive {
		t.Errorf("status = %q after the fresh job, want active", got.Status)
	}
}

// A "creating" gateway whose job vanished (bridge restarted) is failed only
// once it has sat creating longer than a probe could take; a fresh one is
// left alone.
func TestGatewayCreateLostJobMarksGatewayFailedWhenStale(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	fb.dropJobs = true
	g := mustCreateGateway(t, svc, "US")
	if err := svc.ReconcileJobs(context.Background()); err != nil {
		t.Fatalf("ReconcileJobs: %v", err)
	}
	got, _ := svc.GetById(g.Id)
	if got.Status != GatewayStatusCreating {
		t.Errorf("status = %q for a fresh gateway with no job, want creating", got.Status)
	}
	stale := time.Now().Add(-10 * time.Minute).UnixMilli()
	if err := database.GetDB().Model(g).UpdateColumn("updated_at", stale).Error; err != nil {
		t.Fatalf("age the gateway: %v", err)
	}
	if err := svc.ReconcileJobs(context.Background()); err != nil {
		t.Fatalf("ReconcileJobs: %v", err)
	}
	got, _ = svc.GetById(g.Id)
	if got.Status != GatewayStatusFailed || got.JobError != "job_lost" {
		t.Errorf("status=%q jobError=%q for a stale gateway with no job, want failed/job_lost", got.Status, got.JobError)
	}
}

func TestGatewayCreateAdoptsExistingBridgeGateway(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	fb.mu.Lock()
	fb.gateways["US"] = &gateway.BridgeGateway{
		Country: "US",
		Sources: []string{"socks5"},
		Exits: []gateway.BridgeExit{{
			ExitId: "us-ca-san-diego-01", Kind: "socks5", Label: "US-CA-San-Diego-01",
			Country: "US", Region: "CA", City: "San Diego", ExitIP: "198.51.100.7",
			VlessPort: 41000, Hy2Port: 41001, Status: "active", LatencyMs: 42,
		}},
	}
	fb.mu.Unlock()
	g := &model.Gateway{Country: "US", Sources: "both", TargetExits: 4}
	if err := svc.Create(context.Background(), g); err != nil {
		t.Fatalf("Create on existing bridge gateway: %v", err)
	}
	got, _ := svc.GetById(g.Id)
	if got.Status != GatewayStatusActive {
		t.Errorf("status = %q, want active after adopting", got.Status)
	}
	exits, err := svc.ListExits(g.Id)
	if err != nil || len(exits) != 1 || exits[0].ExitId != "us-ca-san-diego-01" {
		t.Errorf("exits = %+v, %v; want adopted us-ca-san-diego-01", exits, err)
	}
}

// Regression: the US gateway adopted from the bridge kept the form's "both / 4"
// while the bridge ran socks5 with 1 exit, so the card showed a wrong source and 1/4.
func TestGatewayReconcileTakesSourcesAndTargetFromTheBridge(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	fb.mu.Lock()
	fb.gateways["US"] = &gateway.BridgeGateway{
		Country: "US", Sources: []string{"socks5"}, TargetCount: 1,
		Exits: []gateway.BridgeExit{{ExitId: "us-id-boise-02", Kind: "socks5", Country: "US", Status: "active"}},
	}
	fb.mu.Unlock()
	g := &model.Gateway{Country: "US", Sources: "vpngate", TargetExits: 4}
	if err := svc.Create(context.Background(), g); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, _ := svc.GetById(g.Id)
	if got.Sources != "socks5" || got.TargetExits != 1 {
		t.Fatalf("adopted sources/target = %q/%d, want socks5/1", got.Sources, got.TargetExits)
	}
	fb.mu.Lock()
	fb.gateways["US"].Sources, fb.gateways["US"].TargetCount = []string{"socks5", "vpngate"}, 3
	fb.mu.Unlock()
	if _, err := svc.ReconcileAll(context.Background()); err != nil {
		t.Fatalf("ReconcileAll: %v", err)
	}
	got, _ = svc.GetById(g.Id)
	if got.Sources != "both" || got.TargetExits != 3 {
		t.Errorf("reconciled sources/target = %q/%d, want both/3", got.Sources, got.TargetExits)
	}
}

// Each active exit of an enabled gateway reaches the panel's own Xray as a SOCKS5
// outbound through the bridge's host-local relay; a disabled gateway adds none.
func TestGatewayExitsBecomeXraySocksOutbounds(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	fb.mu.Lock()
	fb.gateways["US"] = &gateway.BridgeGateway{
		Country: "US", Sources: []string{"socks5"}, TargetCount: 1,
		Exits: []gateway.BridgeExit{{
			ExitId: "us-ca-san-diego-01", Kind: "socks5", Country: "US", Status: "active",
			RelayHost: "172.18.0.1", RelayPort: 31080,
		}},
	}
	fb.mu.Unlock()
	wasPending := isNeedXrayReconcile.Swap(false)
	t.Cleanup(func() { isNeedXrayReconcile.Store(wasPending) })
	g := &model.Gateway{Country: "US", Sources: "socks5", TargetExits: 1}
	if err := svc.Create(context.Background(), g); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !isNeedXrayReconcile.Swap(false) {
		t.Error("a new gateway exit did not schedule an Xray reconcile")
	}
	if got := gatewayOutboundsInXray(t); got != "gw-us-ca-san-diego-01=172.18.0.1:31080" {
		t.Fatalf("gateway outbounds in the Xray config = %q, want the exit's relay", got)
	}
	obs, tags, err := GatewayOutboundsInfo()
	if err != nil || len(obs) != 1 || fmt.Sprint(tags) != "[gw-us-ca-san-diego-01]" {
		t.Fatalf("GatewayOutboundsInfo = %d obs, tags=%v, err=%v", len(obs), tags, err)
	}
	bals, balTags, err := GatewayBalancersInfo()
	if err != nil || len(bals) != 2 || fmt.Sprint(balTags) != "[gw-lb-all gw-lb-us]" {
		t.Fatalf("GatewayBalancersInfo = %d bals, tags=%v, err=%v", len(bals), balTags, err)
	}
	if got := gatewayBalancersInXray(t); got != "gw-lb-all=[gw-],gw-lb-us=[gw-us]" {
		t.Fatalf("gateway balancers in Xray config = %q, want gw-lb-all and gw-lb-us", got)
	}
	if err := svc.SetEnable(context.Background(), g.Id, false); err != nil {
		t.Fatalf("disable gateway: %v", err)
	}
	if !isNeedXrayReconcile.Swap(false) {
		t.Error("disabling the gateway did not schedule an Xray reconcile")
	}
	if _, err := svc.ReconcileAll(context.Background()); err != nil || isNeedXrayReconcile.Load() {
		t.Errorf("an unchanged reconcile pass (%v) scheduled another Xray reconcile", err)
	}
	if got := gatewayOutboundsInXray(t); got != "" {
		t.Errorf("gateway outbounds after disabling = %q, want none", got)
	}
	if got := gatewayBalancersInXray(t); got != "" {
		t.Errorf("gateway balancers after disabling = %q, want none", got)
	}
	if obs, tags, err := GatewayOutboundsInfo(); err != nil || len(obs) != 0 || len(tags) != 0 {
		t.Errorf("GatewayOutboundsInfo after disabling = %d obs, tags=%v, err=%v", len(obs), tags, err)
	}
}

func gatewayBalancersInXray(t *testing.T) string {
	t.Helper()
	cfg, err := (&XrayService{}).GetXrayConfig()
	if err != nil {
		t.Fatalf("GetXrayConfig: %v", err)
	}
	var router struct {
		Balancers []struct {
			Tag      string   `json:"tag"`
			Selector []string `json:"selector"`
		} `json:"balancers"`
	}
	if len(cfg.RouterConfig) > 0 {
		if err := json.Unmarshal(cfg.RouterConfig, &router); err != nil {
			t.Fatalf("router: %v", err)
		}
	}
	var found []string
	for _, b := range router.Balancers {
		if strings.HasPrefix(b.Tag, GatewayBalancerTagPrefix) {
			found = append(found, fmt.Sprintf("%s=%v", b.Tag, b.Selector))
		}
	}
	return strings.Join(found, ",")
}

func gatewayOutboundsInXray(t *testing.T) string {
	t.Helper()
	cfg, err := (&XrayService{}).GetXrayConfig()
	if err != nil {
		t.Fatalf("GetXrayConfig: %v", err)
	}
	var outbounds []struct {
		Tag      string `json:"tag"`
		Protocol string `json:"protocol"`
		Settings struct {
			Servers []struct {
				Address string `json:"address"`
				Port    int    `json:"port"`
			} `json:"servers"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(cfg.OutboundConfigs, &outbounds); err != nil {
		t.Fatalf("outbounds: %v", err)
	}
	var found []string
	for _, ob := range outbounds {
		if !strings.HasPrefix(ob.Tag, "gw-") {
			continue
		}
		if ob.Protocol != "socks" || len(ob.Settings.Servers) != 1 {
			t.Fatalf("gateway outbound %+v, want one socks server", ob)
		}
		found = append(found, fmt.Sprintf("%s=%s:%d", ob.Tag, ob.Settings.Servers[0].Address, ob.Settings.Servers[0].Port))
	}
	return strings.Join(found, ",")
}

// A country's first VPNGate slot is the bare upper-case code ("JP"); its outbound
// must still fall under the gw-lb-jp selector with the country's other exits.
func TestGatewayCountryBalancerSelectsTheFirstVPNGateSlot(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	fb.mu.Lock()
	fb.gateways["JP"] = &gateway.BridgeGateway{
		Country: "JP", Sources: []string{"vpngate"}, TargetCount: 2,
		Exits: []gateway.BridgeExit{
			{ExitId: "JP", Kind: "vpngate", Country: "JP", Status: "active", RelayHost: "172.18.0.1", RelayPort: 31080},
			{ExitId: "jp-vg-02", Kind: "vpngate", Country: "JP", Status: "active", RelayHost: "172.18.0.1", RelayPort: 31081},
		},
	}
	fb.mu.Unlock()
	if err := svc.Create(context.Background(), &model.Gateway{Country: "JP", Sources: "vpngate", TargetExits: 2}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	_, tags, err := GatewayOutboundsInfo()
	if err != nil || len(tags) != 2 {
		t.Fatalf("gateway outbound tags = %v, %v", tags, err)
	}
	balancers, _, _ := GatewayBalancersInfo()
	var selector []string
	for _, raw := range balancers {
		if b := raw.(map[string]any); b["tag"] == "gw-lb-jp" {
			selector = b["selector"].([]string)
		}
	}
	for _, tag := range tags {
		if !slices.ContainsFunc(selector, func(prefix string) bool { return strings.HasPrefix(tag, prefix) }) {
			t.Errorf("gw-lb-jp selector %q leaves out outbound %s", selector, tag)
		}
	}
}

func TestGatewayReconcileJobsUsesLatestJob(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	fb.failCreateJob = true
	g := &model.Gateway{Country: "JP", Sources: "both", TargetExits: 2}
	if err := svc.Create(context.Background(), g); err != nil {
		t.Fatalf("Create: %v", err)
	}
	fb.mu.Lock()
	fb.newJob("create", "JP", "", "running", nil, "", 0)
	fb.mu.Unlock()
	if err := svc.ReconcileJobs(context.Background()); err != nil {
		t.Fatalf("ReconcileJobs: %v", err)
	}
	got, _ := svc.GetById(g.Id)
	if got.Status != GatewayStatusCreating {
		t.Errorf("status = %q, want creating while a newer create job is running", got.Status)
	}
}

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

// The panel must not show an exit as online once its gateway is disabled and
// the bridge has torn it down; reconcile skips disabled gateways, so it never would.
func TestGatewayDisableTakesExitsOffline(t *testing.T) {
	svc, _ := setupGatewayTest(t)
	g := mustCreateGateway(t, svc, "US")
	if _, err := svc.ReconcileAll(context.Background()); err != nil {
		t.Fatalf("ReconcileAll: %v", err)
	}
	if err := svc.SetEnable(context.Background(), g.Id, false); err != nil {
		t.Fatalf("SetEnable(false): %v", err)
	}
	exits, err := svc.ListExits(g.Id)
	if err != nil || len(exits) != 2 {
		t.Fatalf("ListExits = %d exits, %v; want the 2 recorded exits kept", len(exits), err)
	}
	for _, e := range exits {
		if e.Status != ExitStatusDisabled {
			t.Errorf("exit %s status = %q after the gateway was disabled, want %q", e.ExitId, e.Status, ExitStatusDisabled)
		}
	}
}

// A swap is a background bridge job: the panel must remember it, and report
// a failure instead of leaving the user believing the exit was swapped.
func TestGatewaySwapFailureIsRecordedOnTheExit(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	g := mustCreateGateway(t, svc, "US")
	if _, err := svc.ReconcileAll(context.Background()); err != nil {
		t.Fatalf("ReconcileAll: %v", err)
	}
	fb.failSwapJob = true
	started, err := svc.SwapExit(context.Background(), g.Id, "us-exit-01")
	if err != nil {
		t.Fatalf("SwapExit: %v", err)
	}
	if started.JobKind != "swap" || started.JobError != "" {
		t.Errorf("right after the request: jobKind=%q jobError=%q, want a pending swap", started.JobKind, started.JobError)
	}
	if err := svc.ReconcileExitJobs(context.Background()); err != nil {
		t.Fatalf("ReconcileExitJobs: %v", err)
	}
	got := exitByID(t, svc, g.Id, "us-exit-01")
	if got.JobKind != "swap" || got.JobError != "no_standby" {
		t.Errorf("after the job failed: jobKind=%q jobError=%q, want the failed swap and no_standby recorded", got.JobKind, got.JobError)
	}
	other := exitByID(t, svc, g.Id, "us-exit-02")
	if other.JobKind != "" || other.JobError != "" {
		t.Errorf("an unrelated exit got jobKind=%q jobError=%q", other.JobKind, other.JobError)
	}
}

func TestGatewaySwapSuccessClearsThePendingMarker(t *testing.T) {
	svc, _ := setupGatewayTest(t)
	g := mustCreateGateway(t, svc, "US")
	if _, err := svc.ReconcileAll(context.Background()); err != nil {
		t.Fatalf("ReconcileAll: %v", err)
	}
	if _, err := svc.SwapExit(context.Background(), g.Id, "us-exit-01"); err != nil {
		t.Fatalf("SwapExit: %v", err)
	}
	if err := svc.ReconcileExitJobs(context.Background()); err != nil {
		t.Fatalf("ReconcileExitJobs: %v", err)
	}
	got := exitByID(t, svc, g.Id, "us-exit-01")
	if got.JobKind != "" || got.JobError != "" {
		t.Errorf("after a finished swap: jobKind=%q jobError=%q, want both cleared", got.JobKind, got.JobError)
	}
}

func TestGatewaySwapLostJobIsReportedNotLeftPending(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	g := mustCreateGateway(t, svc, "US")
	if _, err := svc.ReconcileAll(context.Background()); err != nil {
		t.Fatalf("ReconcileAll: %v", err)
	}
	if _, err := svc.SwapExit(context.Background(), g.Id, "us-exit-01"); err != nil {
		t.Fatalf("SwapExit: %v", err)
	}
	fb.jobs = map[string]*gateway.BridgeJob{} // the bridge restarted and forgot its jobs
	if err := svc.ReconcileExitJobs(context.Background()); err != nil {
		t.Fatalf("ReconcileExitJobs: %v", err)
	}
	got := exitByID(t, svc, g.Id, "us-exit-01")
	if got.JobKind != "swap" || got.JobError != "job_lost" {
		t.Errorf("lost job: jobKind=%q jobError=%q, want the swap reported as job_lost", got.JobKind, got.JobError)
	}
}

func TestGatewaySecondSwapWhileOnePendingIsRefusedAndRetryClearsTheError(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	g := mustCreateGateway(t, svc, "US")
	if _, err := svc.ReconcileAll(context.Background()); err != nil {
		t.Fatalf("ReconcileAll: %v", err)
	}
	fb.failSwapJob = true
	if _, err := svc.SwapExit(context.Background(), g.Id, "us-exit-01"); err != nil {
		t.Fatalf("first SwapExit: %v", err)
	}
	if _, err := svc.SwapExit(context.Background(), g.Id, "us-exit-01"); err == nil {
		t.Fatal("a second swap while the first is pending was accepted")
	}
	if err := svc.ReconcileExitJobs(context.Background()); err != nil {
		t.Fatalf("ReconcileExitJobs: %v", err)
	}
	fb.failSwapJob = false
	if _, err := svc.SwapExit(context.Background(), g.Id, "us-exit-01"); err != nil {
		t.Fatalf("retry after the failure: %v", err)
	}
	got := exitByID(t, svc, g.Id, "us-exit-01")
	if got.JobKind != "swap" || got.JobError != "" {
		t.Errorf("retry: jobKind=%q jobError=%q, want a fresh pending swap with the old error cleared", got.JobKind, got.JobError)
	}
}

func exitByID(t *testing.T, svc *GatewayService, gatewayID int, exitID string) *model.Exit {
	t.Helper()
	exits, err := svc.ListExits(gatewayID)
	if err != nil {
		t.Fatalf("ListExits: %v", err)
	}
	for _, e := range exits {
		if e.ExitId == exitID {
			return e
		}
	}
	t.Fatalf("exit %s not found among %d exits", exitID, len(exits))
	return nil
}

func TestGatewaySyncNowReportsAFailedSwap(t *testing.T) {
	svc, fb := setupGatewayTest(t)
	g := mustCreateGateway(t, svc, "US")
	if _, err := svc.ReconcileAll(context.Background()); err != nil {
		t.Fatalf("ReconcileAll: %v", err)
	}
	fb.failSwapJob = true
	if _, err := svc.SwapExit(context.Background(), g.Id, "us-exit-01"); err != nil {
		t.Fatalf("SwapExit: %v", err)
	}
	if _, err := svc.SyncGateway(context.Background(), g.Id); err != nil {
		t.Fatalf("SyncGateway: %v", err)
	}
	if got := exitByID(t, svc, g.Id, "us-exit-01"); got.JobError != "no_standby" || got.JobKind != "swap" {
		t.Errorf("after Sync now: jobKind=%q jobError=%q, want the failed swap reported", got.JobKind, got.JobError)
	}
}
