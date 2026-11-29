package job

import (
	"context"
	"sync"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/eventbus"
	"github.com/mhsanaei/3x-ui/v3/internal/logger"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
)

// GatewaySyncJob pulls the bridge's exit state every 30 seconds and
// reconciles it against the panel DB. Only a status transition emits an
// event: gateway.down when a gateway reaches "down", gateway.up when it
// recovers from "down".
type GatewaySyncJob struct {
	gatewayService *service.GatewayService
	running        sync.Mutex
}

func NewGatewaySyncJob() *GatewaySyncJob {
	return &GatewaySyncJob{gatewayService: service.NewGatewayService()}
}

// NewGatewaySyncJobWithService builds a job with an explicit service.
func NewGatewaySyncJobWithService(svc *service.GatewayService) *GatewaySyncJob {
	return &GatewaySyncJob{gatewayService: svc}
}

func (j *GatewaySyncJob) Run() {
	if !j.running.TryLock() {
		return
	}
	defer j.running.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	transitions, err := j.gatewayService.ReconcileAll(ctx)
	if err != nil {
		logger.Warning("gateway sync: reconcile failed:", err)
		return
	}
	j.publishTransitions(transitions)
}

func (j *GatewaySyncJob) publishTransitions(transitions []service.GatewayTransition) {
	if EventBus == nil {
		return
	}
	for _, tr := range transitions {
		eventType, ok := gatewayTransitionEvent(tr)
		if !ok {
			continue
		}
		EventBus.Publish(eventbus.Event{
			Type:   eventType,
			Source: tr.Country,
			Data: &eventbus.GatewayHealthData{
				GatewayId: tr.GatewayId,
				Country:   tr.Country,
				From:      tr.From,
				To:        tr.To,
			},
		})
	}
}

// gatewayTransitionEvent maps a status change to its event. Only moves into
// or out of "down" are newsworthy; degraded/creating churn stays silent.
func gatewayTransitionEvent(tr service.GatewayTransition) (eventbus.EventType, bool) {
	switch {
	case tr.To == service.GatewayStatusDown && tr.From != service.GatewayStatusDown:
		return eventbus.EventGatewayDown, true
	case tr.From == service.GatewayStatusDown && tr.To != service.GatewayStatusDown:
		return eventbus.EventGatewayUp, true
	default:
		return "", false
	}
}
