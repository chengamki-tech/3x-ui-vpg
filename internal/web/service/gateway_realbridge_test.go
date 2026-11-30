package service

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/database/dbtest"
	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/database/model"
	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/web/entity"
	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/web/service/gateway"
)

const realBridgeEnv = "VPNGATE_BRIDGE_DIR"

// startRealBridge runs the real vpngate-bridge management API (its Docker and
// probing layers faked) so the panel is tested against the bridge's actual HTTP.
func startRealBridge(t *testing.T, probeDelay time.Duration) *GatewayService {
	t.Helper()
	dir := os.Getenv(realBridgeEnv)
	if dir == "" {
		t.Skipf("%s not set: real-bridge contract test skipped", realBridgeEnv)
	}
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	cmd := exec.Command("python3", filepath.Join("testdata", "real_bridge.py"), dir, t.TempDir())
	cmd.Env = append(os.Environ(), fmt.Sprintf("FIXTURE_PROBE_DELAY=%g", probeDelay.Seconds()))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start real bridge: %v", err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Wait() })
	line, err := bufio.NewReader(stdout).ReadString('\n')
	f := strings.Fields(line)
	if err != nil || len(f) != 3 || f[0] != "READY" {
		t.Fatalf("real bridge did not start: %q (%v)", line, err)
	}
	port, _ := strconv.Atoi(f[1])
	client := gateway.NewClientWith(fmt.Sprintf("http://127.0.0.1:%d", port), f[2], 10*time.Second)
	return NewGatewayServiceWithBridge(client)
}

// settle runs the sync job's two passes until done() holds, as the 30s job would.
func settle(t *testing.T, svc *GatewayService, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(40 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := svc.ReconcileAll(context.Background()); err != nil {
			t.Fatalf("ReconcileAll: %v", err)
		}
		if err := svc.ReconcileJobs(context.Background()); err != nil {
			t.Fatalf("ReconcileJobs: %v", err)
		}
		if err := svc.ReconcileExitJobs(context.Background()); err != nil {
			t.Fatalf("ReconcileExitJobs: %v", err)
		}
		if done() {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", what)
}

func exitSummary(t *testing.T, svc *GatewayService, id int) map[string]string {
	t.Helper()
	exits, err := svc.ListExits(id)
	if err != nil {
		t.Fatalf("ListExits: %v", err)
	}
	out := map[string]string{}
	for _, e := range exits {
		out[e.ExitId] = fmt.Sprintf("%s/%s/%d/%d", e.Status, e.ExitIP, e.VlessPort, e.Hy2Port)
	}
	return out
}

// Create must not wait for the slow probe (the old 10s client timeout broke here),
// and the sync passes must then fill in the bridge's real exits.
func TestRealBridgeCreateSlowProbeThenReconcile(t *testing.T) {
	svc := startRealBridge(t, 3*time.Second)
	g := &model.Gateway{Country: "US", Sources: "socks5", TargetExits: 4}
	start := time.Now()
	if err := svc.Create(context.Background(), g); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("Create took %v, want an immediate answer while the bridge probes", took)
	}
	settle(t, svc, "US gateway active with 4 exits", func() bool {
		got, _ := svc.GetById(g.Id)
		return got.Status == GatewayStatusActive && len(exitSummary(t, svc, g.Id)) == 4
	})
	for id, v := range exitSummary(t, svc, g.Id) {
		if !strings.HasPrefix(v, "active/") || strings.Contains(v, "/0/0") {
			t.Errorf("exit %s recorded as %q, want active with real ports", id, v)
		}
	}
}

func TestRealBridgeFailedCreateIsMarkedFailed(t *testing.T) {
	svc := startRealBridge(t, 0)
	g := &model.Gateway{Country: "JP", Sources: "socks5", TargetExits: 4}
	if err := svc.Create(context.Background(), g); err != nil {
		t.Fatalf("Create: %v", err)
	}
	settle(t, svc, "JP gateway failed", func() bool {
		got, _ := svc.GetById(g.Id)
		return got.Status == GatewayStatusFailed
	})
	if got, _ := svc.GetById(g.Id); got.JobError != "no_qualified_exit" {
		t.Errorf("jobError = %q, want the bridge's no_qualified_exit", got.JobError)
	}
}

func TestRealBridgeAdoptsGatewayItAlreadyRuns(t *testing.T) {
	svc := startRealBridge(t, 0)
	pre := &model.Gateway{Country: "US", Sources: "socks5", TargetExits: 3}
	if err := svc.Create(context.Background(), pre); err != nil {
		t.Fatalf("first Create: %v", err)
	}
	settle(t, svc, "first create done", func() bool { return len(exitSummary(t, svc, pre.Id)) == 3 })
	// A second panel (fresh DB) meets the bridge's existing US gateway.
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui2.db"))
	g := &model.Gateway{Country: "US", Sources: "both", TargetExits: 4}
	if err := svc.Create(context.Background(), g); err != nil {
		t.Fatalf("Create over a bridge-owned gateway: %v", err)
	}
	if got := exitSummary(t, svc, g.Id); len(got) != 3 {
		t.Errorf("adopted exits = %v, want the bridge's 3", got)
	}
}

// Swap keeps the exit id and ports (subscription links unchanged) and brings in a new exit IP.
func TestRealBridgeSwapKeepsIdAndPorts(t *testing.T) {
	svc := startRealBridge(t, 0)
	g := &model.Gateway{Country: "US", Sources: "socks5", TargetExits: 4}
	if err := svc.Create(context.Background(), g); err != nil {
		t.Fatalf("Create: %v", err)
	}
	settle(t, svc, "4 exits", func() bool { return len(exitSummary(t, svc, g.Id)) == 4 })
	before := exitSummary(t, svc, g.Id)
	var target string
	for id := range before {
		target = id
		break
	}
	if _, err := svc.SwapExit(context.Background(), g.Id, target); err != nil {
		t.Fatalf("SwapExit: %v", err)
	}
	settle(t, svc, "swapped exit IP changes", func() bool { return exitSummary(t, svc, g.Id)[target] != before[target] })
	after := exitSummary(t, svc, g.Id)
	b, a := strings.Split(before[target], "/"), strings.Split(after[target], "/")
	if b[2] != a[2] || b[3] != a[3] || b[1] == a[1] {
		t.Errorf("swap %s: before %v after %v, want same ports and a different exit IP", target, b, a)
	}
	if len(after) != 4 {
		t.Errorf("exits after swap = %d, want 4", len(after))
	}
	if got := exitByID(t, svc, g.Id, target); got.JobKind != "" || got.JobError != "" {
		t.Errorf("after a finished swap: jobKind=%q jobError=%q, want both cleared", got.JobKind, got.JobError)
	}
}

// With every qualified exit already active the bridge has no standby and the
// job fails; the user must be told instead of seeing "swapped".
func TestRealBridgeSwapWithoutStandbyIsReported(t *testing.T) {
	svc := startRealBridge(t, 0)
	// The fixture's whole pool (testdata/real_bridge.py HINTS) is activated.
	g := &model.Gateway{Country: "US", Sources: "socks5", TargetExits: 13}
	if err := svc.Create(context.Background(), g); err != nil {
		t.Fatalf("Create: %v", err)
	}
	settle(t, svc, "all 13 exits", func() bool { return len(exitSummary(t, svc, g.Id)) == 13 })
	if _, err := svc.SwapExit(context.Background(), g.Id, "us-st-city1-01"); err != nil {
		t.Fatalf("SwapExit: %v", err)
	}
	settle(t, svc, "the failed swap is recorded", func() bool {
		return exitByID(t, svc, g.Id, "us-st-city1-01").JobError != ""
	})
	got := exitByID(t, svc, g.Id, "us-st-city1-01")
	if got.JobError != "no_standby" || got.JobKind != "swap" || !strings.HasPrefix(exitSummary(t, svc, g.Id)[got.ExitId], "active/8.8.4.4/") {
		t.Errorf("exit = jobKind %q jobError %q %s, want the failed swap as no_standby with the original exit still active",
			got.JobKind, got.JobError, exitSummary(t, svc, g.Id)[got.ExitId])
	}
}

// Disabling a gateway must leave no exit looking online in the panel.
func TestRealBridgeDisableTakesExitsOffline(t *testing.T) {
	svc := startRealBridge(t, 0)
	g := &model.Gateway{Country: "US", Sources: "socks5", TargetExits: 4}
	if err := svc.Create(context.Background(), g); err != nil {
		t.Fatalf("Create: %v", err)
	}
	settle(t, svc, "active", func() bool {
		got, _ := svc.GetById(g.Id)
		return got.Status == GatewayStatusActive
	})
	if err := svc.SetEnable(context.Background(), g.Id, false); err != nil {
		t.Fatalf("SetEnable false: %v", err)
	}
	got, _ := svc.GetById(g.Id)
	if got.Status != GatewayStatusDown || got.Enable {
		t.Errorf("gateway = %s enable=%v, want down/disabled", got.Status, got.Enable)
	}
	for id, v := range exitSummary(t, svc, g.Id) {
		if strings.HasPrefix(v, "active/") {
			t.Errorf("exit %s still %q after the gateway was disabled", id, v)
		}
	}
}

// Regression: editing a gateway while its create was still probing answered
// "context deadline exceeded" on DELETE /gateways/TW, as the scan held the lock.
func TestRealBridgeEditWhileCreatingAnswersPromptly(t *testing.T) {
	svc := startRealBridge(t, 12*time.Second)
	g := &model.Gateway{Country: "US", Sources: "socks5", TargetExits: 1}
	if err := svc.Create(context.Background(), g); err != nil {
		t.Fatalf("Create: %v", err)
	}
	time.Sleep(500 * time.Millisecond) // the create job is now scanning
	start := time.Now()
	edit := &model.Gateway{Country: "US", Sources: "socks5", TargetExits: 2}
	if err := svc.Update(context.Background(), g.Id, edit); err != nil {
		t.Fatalf("Update while creating: %v", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("Update took %v, want it answered while the old scan runs", took)
	}
	settle(t, svc, "US rebuilt with the edited 2 exits", func() bool {
		return len(exitSummary(t, svc, g.Id)) == 2
	})
}

func TestRealBridgeSocks5PoolImportListDelete(t *testing.T) {
	svc := startRealBridge(t, 0)
	ctx := context.Background()
	result, err := svc.AddSocks5Exits(ctx, entity.Socks5ImportRequest{Exits: []entity.Socks5ExitInput{
		{ProxyUrl: "socks5://tok:x@crisp.example.com:7159", Country: "US", Region: "CA", City: "San Diego"},
		{ProxyUrl: "https://tok-https:x@crisp.example.com:8443", Country: "US", Region: "WA", City: "Seattle"},
		{ProxyUrl: "socks5://tok2:x@crisp.example.com:7160", Country: "JP"},
	}})
	if err != nil {
		t.Fatalf("AddSocks5Exits: %v", err)
	}
	// A bridge started for one country still pools exits of any other.
	if fmt.Sprint(result.Added) != "[us-ca-san-diego-01 us-wa-seattle-01 jp-01]" || len(result.Rejected) != 0 {
		t.Fatalf("import result = %+v", result)
	}
	exits, err := svc.ListSocks5Exits(ctx)
	if err != nil || len(exits) != 3 {
		t.Fatalf("ListSocks5Exits = %+v, %v", exits, err)
	}
	wantSocks := entity.Socks5Exit{Id: "us-ca-san-diego-01", Country: "US", Region: "CA", City: "san-diego", Host: "crisp.example.com", Port: 7159}
	wantHttps := entity.Socks5Exit{Id: "us-wa-seattle-01", Country: "US", Region: "WA", City: "seattle", Host: "crisp.example.com", Port: 8443, Scheme: "https"}
	if exits[0] != wantSocks || exits[1] != wantHttps || exits[2].Id != "jp-01" || exits[2].Country != "JP" {
		t.Errorf("listed %+v, want [%+v, %+v]", exits, wantSocks, wantHttps)
	}
	for _, id := range []string{"us-ca-san-diego-01", "us-wa-seattle-01", "jp-01"} {
		if err := svc.DeleteSocks5Exit(ctx, id); err != nil {
			t.Fatalf("DeleteSocks5Exit(%s): %v", id, err)
		}
	}
	if exits, _ := svc.ListSocks5Exits(ctx); len(exits) != 0 {
		t.Errorf("after delete the pool still lists %+v", exits)
	}
}

// The panel subscription takes each client's exits from the bridge's real
// renderer: both protocols per active exit, on that exit's ports.
func TestRealBridgeClientLinksDecodeTheRealSubscription(t *testing.T) {
	svc := startRealBridge(t, 0)
	g := &model.Gateway{Country: "US", Sources: "socks5", TargetExits: 2}
	if err := svc.Create(context.Background(), g); err != nil {
		t.Fatalf("Create: %v", err)
	}
	settle(t, svc, "two US exits", func() bool { return len(exitSummary(t, svc, g.Id)) == 2 })
	links, err := svc.bridge.(*gateway.Client).ClientLinks(context.Background())
	if err != nil {
		t.Fatalf("ClientLinks: %v", err)
	}
	got := links["client@example.com"]
	exits, _ := svc.ListExits(g.Id)
	var want []string
	for _, e := range exits {
		want = append(want, fmt.Sprintf(":%d?", e.VlessPort), fmt.Sprintf(":%d/?", e.Hy2Port))
	}
	if len(got) != 4 {
		t.Fatalf("client links = %q, want VLESS + Hysteria2 for each of 2 exits", got)
	}
	joined := strings.Join(got, "\n")
	for _, port := range want {
		if !strings.Contains(joined, port) {
			t.Errorf("links %q lack an exit port %s", got, port)
		}
	}
	if !strings.HasPrefix(got[0], "vless://bf000d23-0752-40b4-affe-68f7707a9661@gw.example.com:") {
		t.Errorf("first link = %q, want the client's VLESS link", got[0])
	}
}

// More than ten exits in one gateway: every exit gets its own port pair and
// the client's subscription carries VLESS + Hysteria2 for each of them.
func TestRealBridgeTwelveExitsEndToEnd(t *testing.T) {
	svc := startRealBridge(t, 0)
	g := &model.Gateway{Country: "US", Sources: "socks5", TargetExits: 12}
	if err := svc.Create(context.Background(), g); err != nil {
		t.Fatalf("Create: %v", err)
	}
	settle(t, svc, "US gateway with 12 active exits", func() bool {
		got, _ := svc.GetById(g.Id)
		return got.Status == GatewayStatusActive && len(exitSummary(t, svc, g.Id)) == 12
	})
	exits, _ := svc.ListExits(g.Id)
	ports := map[int]string{}
	for _, e := range exits {
		for _, port := range []int{e.VlessPort, e.Hy2Port} {
			if port == 0 || ports[port] != "" {
				t.Fatalf("exit %s port %d is missing or shared with %s", e.ExitId, port, ports[port])
			}
			ports[port] = e.ExitId
		}
	}
	links, err := svc.bridge.(*gateway.Client).ClientLinks(context.Background())
	if err != nil || len(links["client@example.com"]) != 24 {
		t.Fatalf("client links = %d (%v), want 24 for 12 exits", len(links["client@example.com"]), err)
	}
}
