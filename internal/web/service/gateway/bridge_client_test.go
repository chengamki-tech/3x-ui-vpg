package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testTokenFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gateway-api.token")
	if err := os.WriteFile(path, []byte("test-token\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	return path
}

func testClient(t *testing.T, handler http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return NewClientWith(srv.URL, testTokenFile(t), 5*time.Second), srv
}

func requireAuth(t *testing.T, r *http.Request) {
	t.Helper()
	if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
		t.Errorf("Authorization = %q, want %q", got, "Bearer test-token")
	}
}

func writeJSON(t *testing.T, w http.ResponseWriter, status int, v any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Fatalf("encode response: %v", err)
	}
}

func TestClientHealth(t *testing.T) {
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		requireAuth(t, r)
		if r.URL.Path != "/health" {
			t.Errorf("path = %q, want /health", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	})
	if err := c.Health(context.Background()); err != nil {
		t.Fatalf("Health: %v", err)
	}
}

func TestClientCreateGatewayJob(t *testing.T) {
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		requireAuth(t, r)
		if r.Method != http.MethodPost || r.URL.Path != "/gateways" {
			t.Errorf("request = %s %s, want POST /gateways", r.Method, r.URL.Path)
		}
		var req CreateGatewayRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if req.Country != "US" || len(req.Sources) != 2 || req.Count != 4 {
			t.Errorf("request = %+v, want {US [vpngate socks5] 4}", req)
		}
		writeJSON(t, w, http.StatusAccepted, BridgeJob{
			JobID: "job-001", Kind: "create", Country: "US", Status: "pending",
		})
	})
	job, err := c.CreateGatewayJob(context.Background(), CreateGatewayRequest{
		Country: "US", Sources: []string{"vpngate", "socks5"}, Count: 4,
	})
	if err != nil {
		t.Fatalf("CreateGatewayJob: %v", err)
	}
	if job.JobID != "job-001" || job.Kind != "create" || job.Country != "US" || job.Status != "pending" {
		t.Errorf("job = %+v, want job-001 create/US pending", job)
	}
}

func TestClientCreateGatewayConflictMapsToErrNoQualifiedExit(t *testing.T) {
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, http.StatusConflict, map[string]string{"error": "no_qualified_exit"})
	})
	_, err := c.CreateGatewayJob(context.Background(), CreateGatewayRequest{
		Country: "JP", Sources: []string{"vpngate"}, Count: 4,
	})
	if err == nil {
		t.Fatal("CreateGatewayJob on 409: got nil error")
	}
	if !errors.Is(err, ErrNoQualifiedExit) {
		t.Errorf("err = %v, want it to wrap ErrNoQualifiedExit", err)
	}
	if !strings.Contains(err.Error(), "no_qualified_exit") {
		t.Errorf("err = %v, want the bridge reason in the message", err)
	}
}

func TestClientErrorMapping(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		wantStatus int
		wantMsg    string
	}{
		{"server error with reason", http.StatusInternalServerError, `{"error":"boom"}`, 500, "boom"},
		{"not found without body", http.StatusNotFound, ``, 404, ""},
		{"bad gateway", http.StatusBadGateway, `{"error":"downstream down"}`, 502, "downstream down"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			err := c.Health(context.Background())
			if err == nil {
				t.Fatal("Health: got nil error")
			}
			var be *BridgeError
			if !errors.As(err, &be) {
				t.Fatalf("err = %T %v, want *BridgeError", err, err)
			}
			if be.StatusCode != tc.wantStatus {
				t.Errorf("StatusCode = %d, want %d", be.StatusCode, tc.wantStatus)
			}
			if tc.wantMsg != "" && be.Message != tc.wantMsg {
				t.Errorf("Message = %q, want %q", be.Message, tc.wantMsg)
			}
			if tc.wantMsg != "" && !strings.Contains(err.Error(), tc.wantMsg) {
				t.Errorf("err = %v, want message to contain %q", err, tc.wantMsg)
			}
		})
	}
}

func TestClientMissingTokenFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	c := NewClientWith(srv.URL, filepath.Join(t.TempDir(), "no-such.token"), 5*time.Second)
	if err := c.Health(context.Background()); err == nil {
		t.Fatal("Health with missing token file: got nil error")
	} else if !strings.Contains(err.Error(), "token file") {
		t.Errorf("err = %v, want it to name the token file", err)
	}
}

func TestClientTimeout(t *testing.T) {
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	})
	slow := NewClientWith(c.baseURL, c.tokenFile, 50*time.Millisecond)
	if err := slow.Health(context.Background()); err == nil {
		t.Fatal("Health with slow bridge: got nil error")
	} else if !strings.Contains(err.Error(), "deadline exceeded") && !strings.Contains(err.Error(), "timeout") {
		t.Errorf("err = %v, want a timeout error", err)
	}
}

func TestClientExitEndpoints(t *testing.T) {
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		requireAuth(t, r)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/gateways":
			writeJSON(t, w, http.StatusOK, map[string][]BridgeGateway{"gateways": {{Country: "US", Exits: []BridgeExit{{ExitId: "us-tx-houston-01", Status: "active"}}}}})
		case r.Method == http.MethodGet && r.URL.Path == "/gateways/US":
			writeJSON(t, w, http.StatusOK, BridgeGateway{Country: "US", Exits: []BridgeExit{{ExitId: "us-tx-houston-01", Status: "active"}}})
		case r.Method == http.MethodDelete && r.URL.Path == "/gateways/US":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/swap"):
			writeJSON(t, w, http.StatusAccepted, BridgeJob{
				JobID: "job-swap-1", Kind: "swap", Country: "US",
				ExitID: "us-tx-houston-01", Status: "pending",
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/enable"):
			var req ExitEnableRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatalf("decode enable request: %v", err)
			}
			if !req.Enable {
				writeJSON(t, w, http.StatusOK, BridgeExit{ExitId: "us-tx-houston-01", Status: "disabled"})
				return
			}
			writeJSON(t, w, http.StatusAccepted, BridgeJob{
				JobID: "job-enable-1", Kind: "enable", Country: "US",
				ExitID: "us-tx-houston-01", Status: "pending",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/jobs/job-swap-1":
			writeJSON(t, w, http.StatusOK, BridgeJob{
				JobID: "job-swap-1", Kind: "swap", Country: "US",
				ExitID: "us-tx-houston-01", Status: "done",
				Result: json.RawMessage(`{"exitId": "us-tx-dallas-01", "status": "active"}`),
			})
		case r.Method == http.MethodGet && r.URL.Path == "/jobs":
			writeJSON(t, w, http.StatusOK, map[string][]BridgeJob{"jobs": {
				{JobID: "job-swap-1", Kind: "swap", Country: "US", Status: "done"},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/subscription":
			writeJSON(t, w, http.StatusOK, map[string]any{"links": []string{"vless://example"}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	ctx := context.Background()

	gateways, err := c.ListGateways(ctx)
	if err != nil {
		t.Fatalf("ListGateways: %v", err)
	}
	if len(gateways) != 1 || gateways[0].Country != "US" {
		t.Errorf("ListGateways = %+v, want one US gateway", gateways)
	}

	gw, err := c.GetGateway(ctx, "US")
	if err != nil {
		t.Fatalf("GetGateway: %v", err)
	}
	if gw.Exits[0].ExitId != "us-tx-houston-01" {
		t.Errorf("GetGateway exits = %+v", gw.Exits)
	}

	if err := c.DeleteGateway(ctx, "US"); err != nil {
		t.Fatalf("DeleteGateway: %v", err)
	}

	swapped, err := c.SwapExitJob(ctx, "US", "us-tx-houston-01")
	if err != nil {
		t.Fatalf("SwapExitJob: %v", err)
	}
	if swapped.JobID != "job-swap-1" || swapped.Kind != "swap" || swapped.Status != "pending" {
		t.Errorf("SwapExitJob = %+v, want job-swap-1 swap pending", swapped)
	}

	disabled, err := c.DisableExit(ctx, "US", "us-tx-houston-01")
	if err != nil {
		t.Fatalf("DisableExit: %v", err)
	}
	if disabled.Status != "disabled" {
		t.Errorf("DisableExit status = %q, want disabled", disabled.Status)
	}

	enabled, err := c.EnableExitJob(ctx, "US", "us-tx-houston-01")
	if err != nil {
		t.Fatalf("EnableExitJob: %v", err)
	}
	if enabled.JobID != "job-enable-1" || enabled.Kind != "enable" {
		t.Errorf("EnableExitJob = %+v, want job-enable-1 enable", enabled)
	}

	job, err := c.GetJob(ctx, "job-swap-1")
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	if job.Status != "done" || !strings.Contains(string(job.Result), "us-tx-dallas-01") {
		t.Errorf("GetJob = %+v, want the done swap job with the dallas result", job)
	}

	jobs, err := c.ListJobs(ctx)
	if err != nil {
		t.Fatalf("ListJobs: %v", err)
	}
	if len(jobs) != 1 || jobs[0].JobID != "job-swap-1" {
		t.Errorf("ListJobs = %+v, want one job-swap-1", jobs)
	}

	sub, err := c.Subscription(ctx)
	if err != nil {
		t.Fatalf("Subscription: %v", err)
	}
	if !strings.Contains(string(sub), "vless://example") {
		t.Errorf("Subscription = %s, want the bridge document verbatim", sub)
	}
}

func TestClientDefaultsFromEnv(t *testing.T) {
	t.Setenv("GATEWAY_BRIDGE_URL", "http://127.0.0.1:9999")
	t.Setenv("GATEWAY_BRIDGE_TOKEN_FILE", "/tmp/does-not-exist.token")
	c := NewClient()
	if c.baseURL != "http://127.0.0.1:9999" {
		t.Errorf("baseURL = %q, want the env override", c.baseURL)
	}
	if c.tokenFile != "/tmp/does-not-exist.token" {
		t.Errorf("tokenFile = %q, want the env override", c.tokenFile)
	}
}

// Bodies copied from vpngate_bridge/gateway_api.py (_exit_json, list_gateways):
// the panel must decode what the real bridge sends, not its own structs.
const bridgeWireExit = `{"exitId": "us-tx-houston-01", "kind": "socks5", "label": "US Houston",
 "country": "US", "region": "TX", "city": "Houston", "exitIp": "198.51.100.7",
 "vlessPort": 20001, "hy2Port": 20002, "status": "active",
 "latencyMs": 42.6, "speedBps": null, "hosting": null}`

func writeRaw(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func TestClientDecodesBridgeWireFormat(t *testing.T) {
	gatewayBody := `{"country": "US", "sources": ["socks5", "vpngate"], "targetCount": 4, "exits": [` + bridgeWireExit + `]}`
	// A job body copied from vpngate_bridge/gateway_api.py (_job_json):
	// result carries the mutation's old synchronous reply, nulls stay null.
	jobBody := `{"jobId": "a6c8e1f9a6c845cdb8b8e4a3f0b6e2d1", "kind": "swap", "country": "US", ` +
		`"exitId": "us-tx-houston-01", "status": "done", "result": ` + bridgeWireExit + `, "error": null, "statusCode": null}`
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/gateways":
			writeRaw(w, http.StatusOK, `{"gateways": [`+gatewayBody+`]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/gateways/US":
			writeRaw(w, http.StatusOK, gatewayBody)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/swap"):
			writeRaw(w, http.StatusAccepted, jobBody)
		default:
			writeRaw(w, http.StatusNotFound, `{"error": "not_found"}`)
		}
	})
	ctx := context.Background()

	list, err := c.ListGateways(ctx)
	if err != nil {
		t.Fatalf("ListGateways: %v", err)
	}
	if len(list) != 1 || list[0].Country != "US" || len(list[0].Exits) != 1 {
		t.Fatalf("ListGateways = %+v, want one US gateway with one exit", list)
	}
	if got := list[0].Exits[0].LatencyMs; got != 43 {
		t.Errorf("latencyMs 42.6 decoded as %d, want 43", got)
	}
	gw, err := c.GetGateway(ctx, "US")
	if err != nil {
		t.Fatalf("GetGateway: %v", err)
	}
	if gw.Exits[0].ExitIP != "198.51.100.7" || gw.Exits[0].VlessPort != 20001 {
		t.Errorf("GetGateway = %+v, want exit IP 198.51.100.7 on vless port 20001", gw)
	}
	job, err := c.SwapExitJob(ctx, "US", "us-tx-houston-01")
	if err != nil {
		t.Fatalf("SwapExitJob: %v", err)
	}
	if job.JobID != "a6c8e1f9a6c845cdb8b8e4a3f0b6e2d1" || job.Status != "done" || job.Error != "" || job.StatusCode != 0 {
		t.Errorf("job = %+v, want the done swap job with no error", job)
	}
	var exit BridgeExit
	if err := json.Unmarshal(job.Result, &exit); err != nil {
		t.Fatalf("decode job result: %v", err)
	}
	if exit.SpeedBps != 0 || exit.Hosting {
		t.Errorf("null speedBps/hosting decoded as %d/%v, want 0/false", exit.SpeedBps, exit.Hosting)
	}
}

func TestClientConflictOnlyNoQualifiedExitIsErrNoQualifiedExit(t *testing.T) {
	cases := []struct {
		reason string
		want   bool
	}{
		{"no_qualified_exit", true},
		{"gateway_exists", false},
		{"exit_limit_reached", false},
		{"no_standby", false},
	}
	for _, tc := range cases {
		t.Run(tc.reason, func(t *testing.T) {
			c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				writeRaw(w, http.StatusConflict, `{"error": "`+tc.reason+`", "country": "US"}`)
			})
			_, err := c.SwapExitJob(context.Background(), "US", "us-tx-houston-01")
			if got := errors.Is(err, ErrNoQualifiedExit); got != tc.want {
				t.Errorf("errors.Is(%v, ErrNoQualifiedExit) = %v, want %v", err, got, tc.want)
			}
			var be *BridgeError
			if !errors.As(err, &be) || be.StatusCode != http.StatusConflict || be.Message != tc.reason {
				t.Errorf("err = %v, want *BridgeError{409, %q}", err, tc.reason)
			}
		})
	}
}
