package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/chengamki-tech/gateroute/v3/internal/web/entity"
)

// Wire contract: vpngate_bridge/gateway_api.py (design §3.3). The panel only
// sends intents to the bridge and records what it reports.
const (
	DefaultBridgeURL       = "http://127.0.0.1:8091"
	DefaultBridgeTokenFile = "/etc/vpngate-bridge/gateway-api.token"
	bridgeTimeout          = 10 * time.Second
)

const (
	envBridgeURL       = "GATEWAY_BRIDGE_URL"
	envBridgeTokenFile = "GATEWAY_BRIDGE_TOKEN_FILE"
)

// ErrNoQualifiedExit matches a 409 no_qualified_exit: no candidate passed probing.
var ErrNoQualifiedExit = errors.New("no qualified exit for this country")

// BridgeError is a non-2xx answer from the bridge, with its status code and
// the error string from the {"error": "..."} body when present.
type BridgeError struct {
	StatusCode int
	Message    string
}

// Is lets errors.Is match ErrNoQualifiedExit on only that 409 reason.
func (e *BridgeError) Is(target error) bool {
	return target == ErrNoQualifiedExit && e.StatusCode == http.StatusConflict && e.Message == "no_qualified_exit"
}

func (e *BridgeError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("bridge returned %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("bridge returned %d", e.StatusCode)
}

// BridgeExit is one exit as reported by the bridge.
type BridgeExit struct {
	ExitId      string `json:"exitId"`
	Kind        string `json:"kind"`
	Label       string `json:"label"`
	Country     string `json:"country"`
	Region      string `json:"region"`
	City        string `json:"city"`
	ExitIP      string `json:"exitIp"`
	VlessPort   int    `json:"vlessPort"`
	Hy2Port     int    `json:"hy2Port"`
	Status      string `json:"status"`
	LatencyMs   int    `json:"latencyMs"`
	SpeedBps    int64  `json:"speedBps"`
	Hosting     bool   `json:"hosting"`
	LastProbeAt int64  `json:"lastProbeAt"`
	RelayHost   string `json:"relayHost"`
	RelayPort   int    `json:"relayPort"`
}

// UnmarshalJSON rounds the bridge's fractional latencyMs (a probe average).
func (e *BridgeExit) UnmarshalJSON(raw []byte) error {
	type plain BridgeExit
	aux := struct {
		*plain
		LatencyMs *float64 `json:"latencyMs"`
	}{plain: (*plain)(e)}
	if err := json.Unmarshal(raw, &aux); err != nil {
		return err
	}
	if aux.LatencyMs != nil {
		e.LatencyMs = int(math.Round(*aux.LatencyMs))
	}
	return nil
}

// BridgeGateway is one gateway as reported by the bridge, with its exits.
type BridgeGateway struct {
	Country     string       `json:"country"`
	Sources     []string     `json:"sources"`
	TargetCount int          `json:"targetCount"`
	Exits       []BridgeExit `json:"exits"`
}

// BridgeJob is one slow bridge mutation (create/swap/enable): the bridge
// answers 202 at once and the job finishes in the background. Result holds
// the mutation's old synchronous reply (a gateway or an exit) once done;
// Error/StatusCode name the failure once failed. The bridge only tracks
// jobs for an hour, so a missing job means it is gone, not running.
type BridgeJob struct {
	JobID      string          `json:"jobId"`
	Kind       string          `json:"kind"`
	Country    string          `json:"country"`
	ExitID     string          `json:"exitId"`
	Status     string          `json:"status"`
	Result     json.RawMessage `json:"result"`
	Error      string          `json:"error"`
	StatusCode int             `json:"statusCode"`
}

// CreateGatewayRequest is the POST /gateways body.
type CreateGatewayRequest struct {
	Country string   `json:"country"`
	Sources []string `json:"sources"`
	Count   int      `json:"count"`
}

// ExitEnableRequest is the POST .../exits/{exitId}/enable body.
type ExitEnableRequest struct {
	Enable bool `json:"enable"`
}

// ExitTestResult is the {success, delay, error} shape the test button shows.
type ExitTestResult struct {
	Success   bool   `json:"success" example:"true"`
	Delay     int64  `json:"delay" example:"42"`
	Error     string `json:"error,omitempty"`
	ExitIP    string `json:"exitIp,omitempty" example:"1.2.3.4"`
	Country   string `json:"country,omitempty" example:"US"`
	LatencyMs int    `json:"latencyMs,omitempty" example:"42"`
}

// Client re-reads the 0600 token file per request so a rotated token needs
// no panel restart; the token is never logged.
type Client struct {
	baseURL   string
	tokenFile string
	http      *http.Client
}

// NewClient uses GATEWAY_BRIDGE_URL / GATEWAY_BRIDGE_TOKEN_FILE, else the
// loopback defaults.
func NewClient() *Client {
	return NewClientWith(
		envOr(envBridgeURL, DefaultBridgeURL),
		envOr(envBridgeTokenFile, DefaultBridgeTokenFile),
		bridgeTimeout,
	)
}

// NewClientWith builds a client with explicit settings (used by tests with
// an httptest bridge server and a temp token file).
func NewClientWith(baseURL, tokenFile string, timeout time.Duration) *Client {
	return &Client{
		baseURL:   strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		tokenFile: tokenFile,
		http:      &http.Client{Timeout: timeout},
	}
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func (c *Client) readToken() (string, error) {
	raw, err := os.ReadFile(c.tokenFile)
	if err != nil {
		return "", fmt.Errorf("read bridge token file: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", errors.New("bridge token file is empty")
	}
	return token, nil
}

func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	token, err := c.readToken()
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("bridge %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := ""
		var errBody struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errBody) == nil {
			msg = errBody.Error
		}
		return &BridgeError{StatusCode: resp.StatusCode, Message: msg}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode bridge %s %s response: %w", method, path, err)
	}
	return nil
}

// Health checks the bridge is reachable and answering.
func (c *Client) Health(ctx context.Context) error {
	return c.do(ctx, http.MethodGet, "/health", nil, nil)
}

// ListGateways returns every gateway the bridge runs, with its exits.
func (c *Client) ListGateways(ctx context.Context) ([]BridgeGateway, error) {
	var body struct {
		Gateways []BridgeGateway `json:"gateways"`
	}
	if err := c.do(ctx, http.MethodGet, "/gateways", nil, &body); err != nil {
		return nil, err
	}
	return body.Gateways, nil
}

// CreateGatewayJob asks the bridge to build a gateway for a country. The
// bridge answers 202 with the job at once (the probe runs behind it);
// validation and duplicate errors still surface here, synchronously.
func (c *Client) CreateGatewayJob(ctx context.Context, req CreateGatewayRequest) (*BridgeJob, error) {
	var job BridgeJob
	if err := c.do(ctx, http.MethodPost, "/gateways", req, &job); err != nil {
		return nil, err
	}
	return &job, nil
}

// GetGateway returns one country's gateway and its exits.
func (c *Client) GetGateway(ctx context.Context, country string) (*BridgeGateway, error) {
	var gw BridgeGateway
	if err := c.do(ctx, http.MethodGet, "/gateways/"+url.PathEscape(country), nil, &gw); err != nil {
		return nil, err
	}
	return &gw, nil
}

// DeleteGateway takes one country's gateway down on the bridge.
func (c *Client) DeleteGateway(ctx context.Context, country string) error {
	return c.do(ctx, http.MethodDelete, "/gateways/"+url.PathEscape(country), nil, nil)
}

// SwapExitJob asks the bridge to replace one exit with a same-country
// substitute. The bridge answers 202 with the job at once; the replacement
// shows up in the next reconcile pass.
func (c *Client) SwapExitJob(ctx context.Context, country, exitID string) (*BridgeJob, error) {
	var job BridgeJob
	path := "/gateways/" + url.PathEscape(country) + "/exits/" + url.PathEscape(exitID) + "/swap"
	if err := c.do(ctx, http.MethodPost, path, nil, &job); err != nil {
		return nil, err
	}
	return &job, nil
}

// DisableExit disables one exit on the bridge. Disabling never probes, so
// it stays synchronous and returns the exit.
func (c *Client) DisableExit(ctx context.Context, country, exitID string) (*BridgeExit, error) {
	var exit BridgeExit
	path := "/gateways/" + url.PathEscape(country) + "/exits/" + url.PathEscape(exitID) + "/enable"
	if err := c.do(ctx, http.MethodPost, path, ExitEnableRequest{Enable: false}, &exit); err != nil {
		return nil, err
	}
	return &exit, nil
}

// EnableExitJob re-enables one exit on the bridge. The bridge re-probes the
// exit, so it answers 202 with the job at once.
func (c *Client) EnableExitJob(ctx context.Context, country, exitID string) (*BridgeJob, error) {
	var job BridgeJob
	path := "/gateways/" + url.PathEscape(country) + "/exits/" + url.PathEscape(exitID) + "/enable"
	if err := c.do(ctx, http.MethodPost, path, ExitEnableRequest{Enable: true}, &job); err != nil {
		return nil, err
	}
	return &job, nil
}

// GetJob returns one job by id.
func (c *Client) GetJob(ctx context.Context, jobID string) (*BridgeJob, error) {
	var job BridgeJob
	if err := c.do(ctx, http.MethodGet, "/jobs/"+url.PathEscape(jobID), nil, &job); err != nil {
		return nil, err
	}
	return &job, nil
}

// ListJobs returns every job the bridge still tracks (the last hour).
func (c *Client) ListJobs(ctx context.Context) ([]BridgeJob, error) {
	var body struct {
		Jobs []BridgeJob `json:"jobs"`
	}
	if err := c.do(ctx, http.MethodGet, "/jobs", nil, &body); err != nil {
		return nil, err
	}
	return body.Jobs, nil
}

// Subscription returns the bridge's current subscription document verbatim;
// the panel only displays it in Slice 1 and never rewrites it.
func (c *Client) Subscription(ctx context.Context) (json.RawMessage, error) {
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, "/subscription", nil, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// ListSocks5Exits returns the bridge's SOCKS5 exit pool, credentials removed.
func (c *Client) ListSocks5Exits(ctx context.Context) ([]entity.Socks5Exit, error) {
	var body struct {
		Exits []entity.Socks5Exit `json:"exits"`
	}
	if err := c.do(ctx, http.MethodGet, "/socks5-exits", nil, &body); err != nil {
		return nil, err
	}
	return body.Exits, nil
}

// AddSocks5Exits adds links to the pool; the bridge validates each one and
// re-reads the pool on its next scan, so no restart is needed.
func (c *Client) AddSocks5Exits(ctx context.Context, req entity.Socks5ImportRequest) (*entity.Socks5ImportResult, error) {
	var result entity.Socks5ImportResult
	if err := c.do(ctx, http.MethodPost, "/socks5-exits", req, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// DeleteSocks5Exit removes an exit no gateway is using (409 exit_in_use otherwise).
func (c *Client) DeleteSocks5Exit(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/socks5-exits/"+url.PathEscape(id), nil, nil)
}

// ClientLinks returns each client's gateway share links (by client email),
// decoded from the bridge's per-client base64 subscription bodies.
func (c *Client) ClientLinks(ctx context.Context) (map[string][]string, error) {
	var body struct {
		Subscriptions map[string]string `json:"subscriptions"`
	}
	if err := c.do(ctx, http.MethodGet, "/subscription", nil, &body); err != nil {
		return nil, err
	}
	out := make(map[string][]string, len(body.Subscriptions))
	for email, encoded := range body.Subscriptions {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
		if err != nil {
			return nil, fmt.Errorf("decode bridge subscription for a client: %w", err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				out[email] = append(out[email], line)
			}
		}
	}
	return out, nil
}
