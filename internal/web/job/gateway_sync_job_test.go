package job

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/database/dbtest"
	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/eventbus"
	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/web/service"
)

// All exits failing must emit gateway.down and recovery gateway.up; a merely
// degraded gateway stays silent.
func TestGatewaySyncJobEvents(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))

	// Bridge stub: gateway_sync_bridge_test.go.
	bridge, svc := newGatewaySyncTestBridge(t)

	bus := eventbus.New(0)
	t.Cleanup(func() { bus.Stop() })
	var mu sync.Mutex
	var received []eventbus.Event
	bus.Subscribe("gateway-sync-test", func(e eventbus.Event) {
		mu.Lock()
		received = append(received, e)
		mu.Unlock()
	})
	prevBus := EventBus
	EventBus = bus
	t.Cleanup(func() { EventBus = prevBus })

	job := NewGatewaySyncJobWithService(svc)
	gw := bridge.createGateway(t, svc, "US", 2)

	waitForEvents := func(t *testing.T, want int) []eventbus.Event {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			got := len(received)
			mu.Unlock()
			if got >= want {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		out := make([]eventbus.Event, len(received))
		copy(out, received)
		return out
	}

	// All exits fail on the bridge: reconcile drives the gateway down and
	// the job must publish exactly one gateway.down.
	bridge.setExitStatuses(t, "US", "failed")
	job.Run()
	events := waitForEvents(t, 1)
	if len(events) != 1 {
		t.Fatalf("events after down = %d, want 1", len(events))
	}
	if events[0].Type != eventbus.EventGatewayDown {
		t.Errorf("event type = %q, want gateway.down", events[0].Type)
	}
	if events[0].Source != "US" {
		t.Errorf("event source = %q, want US", events[0].Source)
	}
	data, ok := events[0].Data.(*eventbus.GatewayHealthData)
	if !ok {
		t.Fatalf("event data = %T, want *GatewayHealthData", events[0].Data)
	}
	if data.GatewayId != gw.Id || data.Country != "US" || data.To != service.GatewayStatusDown {
		t.Errorf("event data = %+v, want gateway %d US -> down", data, gw.Id)
	}

	// A second tick while still down emits nothing new.
	job.Run()
	events = waitForEvents(t, 1)
	if len(events) != 1 {
		t.Errorf("events after a still-down tick = %d, want 1 (no repeat)", len(events))
	}

	// Recovery: exits active again, gateway recovers, one gateway.up.
	bridge.setExitStatuses(t, "US", "active")
	job.Run()
	events = waitForEvents(t, 2)
	if len(events) != 2 {
		t.Fatalf("events after recovery = %d, want 2", len(events))
	}
	if events[1].Type != eventbus.EventGatewayUp {
		t.Errorf("second event type = %q, want gateway.up", events[1].Type)
	}
}

func TestGatewaySyncJobSilentOnDegraded(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	bridge, svc := newGatewaySyncTestBridge(t)

	bus := eventbus.New(0)
	t.Cleanup(func() { bus.Stop() })
	var mu sync.Mutex
	count := 0
	bus.Subscribe("gateway-sync-degraded-test", func(e eventbus.Event) {
		mu.Lock()
		count++
		mu.Unlock()
	})
	prevBus := EventBus
	EventBus = bus
	t.Cleanup(func() { EventBus = prevBus })

	bridge.createGateway(t, svc, "US", 2)
	// Fail only the first exit: the gateway degrades, which is not an event.
	bridge.setOneExitStatus(t, "US", 0, "failed")
	NewGatewaySyncJobWithService(svc).Run()
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if count != 0 {
		t.Errorf("events = %d, want 0 for a degraded (not down) gateway", count)
	}
}

// The cron pass is how a failed swap reaches the UI when nobody presses Sync now.
func TestGatewaySyncJobReportsAFailedExitSwap(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	bridge, svc := newGatewaySyncTestBridge(t)
	job := NewGatewaySyncJobWithService(svc)
	gw := bridge.createGateway(t, svc, "US", 2)
	job.Run()
	exits, err := svc.ListExits(gw.Id)
	if err != nil || len(exits) == 0 {
		t.Fatalf("ListExits = %d exits, %v; want the bridge's exits recorded", len(exits), err)
	}
	if _, err := svc.SwapExit(context.Background(), gw.Id, exits[0].ExitId); err != nil {
		t.Fatalf("SwapExit: %v", err)
	}
	job.Run()
	after, _ := svc.ListExits(gw.Id)
	for _, e := range after {
		if e.ExitId == exits[0].ExitId && (e.JobError != "no_standby" || e.JobKind != "swap") {
			t.Errorf("after the sync pass: jobKind=%q jobError=%q, want the failed swap reported", e.JobKind, e.JobError)
		}
	}
}
