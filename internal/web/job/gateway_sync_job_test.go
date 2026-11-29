package job

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/eventbus"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
)

// TestGatewaySyncJobEvents drives the job through a real reconcile: a
// gateway whose exits all fail must emit gateway.down, and recovery must
// emit gateway.up. A merely degraded gateway stays silent.
func TestGatewaySyncJobEvents(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))

	// A fake bridge is already available to the service tests in this
	// package's sibling; build the same scenario through the exported
	// service constructor with a bridge client pointed at a local server.
	// The bridge stub lives in gateway_sync_job_test_bridge.go.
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
