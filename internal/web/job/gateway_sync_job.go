package job

import (
	"context"
	"sync"
	"time"

	"github.com/chengamki-tech/gateroute/v3/internal/eventbus"
	"github.com/chengamki-tech/gateroute/v3/internal/logger"
	"github.com/chengamki-tech/gateroute/v3/internal/web/service"
)

// GatewaySyncJob reconciles bridge exit state into the panel DB every 30s;
// only moving into or out of "down" emits gateway.down / gateway.up.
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
	// Jobs run after the exit pass, and a failure here must never swallow
	// the transitions above: a gateway the bridge did build already has
	// exits and is no longer "creating", so only a genuinely stuck gateway
	// is marked failed here.
	if err := j.gatewayService.ReconcileJobs(ctx); err != nil {
		logger.Warning("gateway sync: reconcile jobs failed:", err)
	}
	if err := j.gatewayService.ReconcileExitJobs(ctx); err != nil {
		logger.Warning("gateway sync: reconcile exit jobs failed:", err)
	}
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
