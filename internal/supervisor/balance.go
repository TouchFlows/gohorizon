package supervisor

import (
	"context"
	"fmt"
	"time"

	"github.com/gohorizon/gohorizon/internal/balance"
	"github.com/gohorizon/gohorizon/internal/config"
	"github.com/gohorizon/gohorizon/internal/health"
	"github.com/gohorizon/gohorizon/internal/metrics"
	"github.com/gohorizon/gohorizon/internal/process"
)

// runtimeWindow is how much metrics history a queue's average job duration is read from.
const runtimeWindow = 10 * time.Minute

// resizablePool is the part of a process manager balancing drives; an interface so a test can watch it.
type resizablePool interface {
	Snapshot() process.Stats
	Resize(n int, weights map[string]float64)
}

// balancer is one balanced supervisor's policy and what it remembers between samples (docs/adr/0021).
type balancer struct {
	id     string
	queues []string
	pool   resizablePool
	policy balance.Policy
	state  balance.State
}

func newBalancer(sup *config.Supervisor, pool resizablePool) *balancer {
	b := sup.Balance
	return &balancer{
		id:     sup.ID,
		queues: sup.Queues,
		pool:   pool,
		policy: balance.Policy{
			Auto:           b.Strategy == "auto",
			Min:            sup.Workers.Min,
			Max:            sup.Workers.Max,
			MaxShift:       b.MaxShift,
			TimeToClear:    time.Duration(b.TimeToClear) * time.Second,
			Cooldown:       time.Duration(b.Cooldown) * time.Second,
			DefaultRuntime: time.Duration(b.DefaultRuntimeMS) * time.Millisecond,
		},
	}
}

// balancePools decides each balanced supervisor's size from the queue sample just taken, and resizes the pools
// whose size changes. A change is logged with its reason; a hold or a steady pool is logged at debug only.
func (s *Service) balancePools(ctx context.Context, depths []health.QueueDepth) {
	if len(s.balancers) == 0 {
		return
	}
	byQueue := make(map[string]health.QueueDepth, len(depths))
	for _, depth := range depths {
		byQueue[depth.Queue] = depth
	}
	now := time.Now()
	for _, b := range s.balancers {
		stats := b.pool.Snapshot()
		current := stats.Desired

		var decision balance.Decision
		if reason := holdReason(stats, b.queues, byQueue); reason != "" {
			decision = balance.Hold(current, b.state, reason)
		} else {
			queues := make([]balance.Queue, 0, len(b.queues))
			for _, name := range b.queues {
				depth := byQueue[name]
				reserved := 0
				if depth.Reserved != nil {
					reserved = *depth.Reserved
				}
				queues = append(queues, balance.Queue{
					Name:     name,
					Pending:  *depth.Pending,
					Reserved: reserved,
					Runtime:  s.queueRuntime(ctx, name, now),
				})
			}
			decision = balance.Decide(b.policy, b.state, current, queues, now)
		}
		b.state = decision.State

		if !decision.Changed {
			s.log.Debug("scaling hold", "supervisor", b.id, "workers", current, "reason", decision.Reason)
			continue
		}
		b.pool.Resize(decision.Target, decision.Weights)
		s.log.Info("scaling decision", "supervisor", b.id, "from", current, "to", decision.Target, "reason", decision.Reason)
	}
}

// holdReason says why a sample must not move the pool, or "" when it may.
func holdReason(stats process.Stats, queues []string, byQueue map[string]health.QueueDepth) string {
	for _, worker := range stats.Workers {
		if worker.CrashLooping {
			return fmt.Sprintf("worker %s is crash looping", worker.UUID)
		}
	}
	for _, name := range queues {
		if depth, ok := byQueue[name]; !ok || depth.Pending == nil {
			return fmt.Sprintf("no pending count for queue %s", name)
		}
	}
	return ""
}

// queueRuntime is a queue's average job duration over the recent metrics history, or zero when there is none
// to read (history disabled, or no finished job in the window).
func (s *Service) queueRuntime(ctx context.Context, queue string, now time.Time) time.Duration {
	if s.store == nil {
		return 0
	}
	buckets, err := s.store.Buckets(ctx, metrics.ResolutionMinute, queue, now.Add(-runtimeWindow), now)
	if err != nil {
		s.log.Debug("queue runtime unavailable for balancing", "queue", queue, "error", err)
		return 0
	}
	var jobs, durationMS int64
	for _, bucket := range buckets {
		jobs += bucket.Processed + bucket.Released + bucket.Failed + bucket.TimedOut
		durationMS += bucket.DurationMS
	}
	if jobs == 0 {
		return 0
	}
	return time.Duration(durationMS/jobs) * time.Millisecond
}
