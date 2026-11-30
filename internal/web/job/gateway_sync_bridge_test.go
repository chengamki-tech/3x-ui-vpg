package job

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/chengamki-tech/gateroute/v3/internal/database/model"
	"github.com/chengamki-tech/gateroute/v3/internal/web/service"
	"github.com/chengamki-tech/gateroute/v3/internal/web/service/gateway"
)

// gatewaySyncTestBridge is an in-memory bridge: the test flips exit statuses
// and watches what the job publishes.
type gatewaySyncTestBridge struct {
	mu       sync.Mutex
	gateways map[string]*gateway.BridgeGateway
	jobs     map[string]*gateway.BridgeJob
	jobSeq   int
}

func newGatewaySyncTestBridge(t *testing.T) (*gatewaySyncTestBridge, *service.GatewayService) {
	t.Helper()
	b := &gatewaySyncTestBridge{gateways: map[string]*gateway.BridgeGateway{}, jobs: map[string]*gateway.BridgeJob{}}
	srv := httptest.NewServer(http.HandlerFunc(b.handle))
	t.Cleanup(srv.Close)
	tokenPath := filepath.Join(t.TempDir(), "gateway-api.token")
	if err := os.WriteFile(tokenPath, []byte("test-token"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	svc := service.NewGatewayServiceWithBridge(gateway.NewClientWith(srv.URL, tokenPath, 0))
	return b, svc
}

func (b *gatewaySyncTestBridge) handle(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer test-token" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/gateways":
		list := make([]gateway.BridgeGateway, 0, len(b.gateways))
		for _, g := range b.gateways {
			list = append(list, *g)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"gateways": list})
	case r.Method == http.MethodPost && r.URL.Path == "/gateways":
		var req gateway.CreateGatewayRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		gw := &gateway.BridgeGateway{Country: req.Country, Sources: req.Sources}
		for i := 0; i < req.Count; i++ {
			gw.Exits = append(gw.Exits, gateway.BridgeExit{
				ExitId: fmt.Sprintf("%s-exit-%02d", strings.ToLower(req.Country), i+1),
				Kind:   "socks5", Country: req.Country, Status: "active", LatencyMs: 42,
			})
		}
		b.gateways[req.Country] = gw
		b.jobSeq++
		raw, _ := json.Marshal(gw)
		job := &gateway.BridgeJob{
			JobID: fmt.Sprintf("job-%03d", b.jobSeq), Kind: "create",
			Country: req.Country, Status: "done", Result: raw,
		}
		b.jobs[job.JobID] = job
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(job)
	case r.Method == http.MethodGet && r.URL.Path == "/jobs":
		list := make([]gateway.BridgeJob, 0, len(b.jobs))
		for _, job := range b.jobs {
			list = append(list, *job)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jobs": list})
	case r.Method == http.MethodPost && len(parts) == 5 && parts[0] == "gateways" && parts[2] == "exits" && parts[4] == "swap":
		b.jobSeq++
		job := &gateway.BridgeJob{
			JobID: fmt.Sprintf("job-%03d", b.jobSeq), Kind: "swap", Country: parts[1], ExitID: parts[3],
			Status: "failed", Error: "no_standby", StatusCode: http.StatusConflict,
		}
		b.jobs[job.JobID] = job
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(job)
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "jobs":
		job, ok := b.jobs[parts[1]]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "job_not_found"})
			return
		}
		_ = json.NewEncoder(w).Encode(job)
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "gateways":
		gw, ok := b.gateways[parts[1]]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(gw)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (b *gatewaySyncTestBridge) createGateway(t *testing.T, svc *service.GatewayService, country string, count int) *model.Gateway {
	t.Helper()
	g := &model.Gateway{Country: country, Sources: "both", TargetExits: count}
	if err := svc.Create(context.Background(), g); err != nil {
		t.Fatalf("Create %s: %v", country, err)
	}
	return g
}

func (b *gatewaySyncTestBridge) setExitStatuses(t *testing.T, country, status string) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	gw, ok := b.gateways[country]
	if !ok {
		t.Fatalf("bridge has no gateway for %s", country)
	}
	for i := range gw.Exits {
		gw.Exits[i].Status = status
	}
}

func (b *gatewaySyncTestBridge) setOneExitStatus(t *testing.T, country string, idx int, status string) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	gw, ok := b.gateways[country]
	if !ok {
		t.Fatalf("bridge has no gateway for %s", country)
	}
	if idx < 0 || idx >= len(gw.Exits) {
		t.Fatalf("exit index %d out of range for %s", idx, country)
	}
	gw.Exits[idx].Status = status
}
