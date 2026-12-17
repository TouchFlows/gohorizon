package supervisor

import (
	"context"
	"testing"

	"github.com/gohorizon/gohorizon/internal/adapter"
	"github.com/gohorizon/gohorizon/internal/config"
	"github.com/gohorizon/gohorizon/internal/process"
)

// watchedPool is a pool that records the resizes balancing asks for.
type watchedPool struct {
	stats   process.Stats
	resizes []int
	weights map[string]float64
}

func (p *watchedPool) Snapshot() process.Stats { return p.stats }

func (p *watchedPool) Resize(n int, weights map[string]float64) {
	p.resizes = append(p.resizes, n)
	p.weights = weights
	p.stats.Desired = n
}

func balancedSupervisor(strategy string) *config.Supervisor {
	return &config.Supervisor{
		ID:      "galera-supervisor",
		Queues:  []string{"default"},
		Balance: config.Balance{Strategy: strategy, TimeToClear: 60, MaxShift: 2, Cooldown: 30, DefaultRuntimeMS: 1000},
		Workers: config.Workers{Min: 2, Max: 8},
	}
}

func intPtr(n int) *int { return &n }

func TestQueueSampleGrowsABalancedPoolOnABacklog(t *testing.T) {
	service := queueTestService(t, &stubInspector{inspection: adapter.Inspection{
		Connection: "redis",
		Queues:     []adapter.QueueDepth{{Queue: "default", Pending: intPtr(600), Reserved: intPtr(2)}},
	}})
	pool := &watchedPool{stats: process.Stats{Desired: 2}}
	service.balancers = []*balancer{newBalancer(balancedSupervisor("auto"), pool)}

	service.sampleQueues(context.Background())

	// 600 jobs of the default 1 s need 10 workers to clear in a minute; max_shift 2 moves the pool from 2 to 4.
	if len(pool.resizes) != 1 || pool.resizes[0] != 4 {
		t.Fatalf("resizes = %v, want one resize to 4", pool.resizes)
	}
	if pool.weights["default"] == 0 {
		t.Errorf("auto must pass the queue's work as its weight, got %v", pool.weights)
	}

	// The next sample falls inside the cooldown: the pool holds.
	service.sampleQueues(context.Background())
	if len(pool.resizes) != 1 {
		t.Fatalf("resizes = %v, want no second resize within the cooldown", pool.resizes)
	}
}

func TestQueueSampleHoldsABalancedPoolWithoutAPendingCount(t *testing.T) {
	service := queueTestService(t, &stubInspector{inspection: adapter.Inspection{
		Connection: "redis",
		Queues:     []adapter.QueueDepth{{Queue: "default", Reserved: intPtr(1)}},
	}})
	pool := &watchedPool{stats: process.Stats{Desired: 2}}
	service.balancers = []*balancer{newBalancer(balancedSupervisor("simple"), pool)}

	service.sampleQueues(context.Background())

	if len(pool.resizes) != 0 {
		t.Fatalf("resizes = %v, want none: a sample with no pending count is not a reason to move", pool.resizes)
	}
}

func TestQueueSampleHoldsABalancedPoolWithACrashLoopingWorker(t *testing.T) {
	service := queueTestService(t, &stubInspector{inspection: adapter.Inspection{
		Connection: "redis",
		Queues:     []adapter.QueueDepth{{Queue: "default", Pending: intPtr(600)}},
	}})
	pool := &watchedPool{stats: process.Stats{Desired: 2, Workers: []process.Record{{UUID: "aaaaaaaa", CrashLooping: true}}}}
	service.balancers = []*balancer{newBalancer(balancedSupervisor("auto"), pool)}

	service.sampleQueues(context.Background())

	if len(pool.resizes) != 0 {
		t.Fatalf("resizes = %v, want none: more copies of a crashing worker add no throughput", pool.resizes)
	}
}

func TestSimpleBalancingKeepsTheRoundRobin(t *testing.T) {
	service := queueTestService(t, &stubInspector{inspection: adapter.Inspection{
		Connection: "redis",
		Queues:     []adapter.QueueDepth{{Queue: "default", Pending: intPtr(600)}},
	}})
	pool := &watchedPool{stats: process.Stats{Desired: 2}}
	service.balancers = []*balancer{newBalancer(balancedSupervisor("simple"), pool)}

	service.sampleQueues(context.Background())

	if len(pool.resizes) != 1 || pool.weights != nil {
		t.Fatalf("resizes = %v weights = %v, want a resize with no weights", pool.resizes, pool.weights)
	}
}
