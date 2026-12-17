// Package balance decides how many workers a balanced supervisor should run (docs/adr/0021). The decision is a
// pure function of the policy, the previous decision and one queue sample, so it is tested without processes,
// Redis or a clock.
package balance

import (
	"fmt"
	"math"
	"time"
)

// Policy is a supervisor's balancing configuration.
type Policy struct {
	// Auto weights allocation by each queue's estimated work; simple keeps the round robin.
	Auto           bool
	Min, Max       int
	MaxShift       int
	TimeToClear    time.Duration
	Cooldown       time.Duration
	DefaultRuntime time.Duration
}

// Queue is one queue's part of a sample.
type Queue struct {
	Name     string
	Pending  int
	Reserved int
	// Runtime is the average job duration from metrics history; zero means none is known.
	Runtime time.Duration
}

// State is what a supervisor's balancer remembers between samples.
type State struct {
	// LastChange is when the pool size last changed; zero before the first change.
	LastChange time.Time
	// WantedFewer records that the previous sample asked for a smaller pool. A pool shrinks only when two
	// consecutive samples ask for it.
	WantedFewer bool
}

// Decision is the outcome of one sample.
type Decision struct {
	Target int
	// Changed is true when Target differs from the current size.
	Changed bool
	Reason  string
	// Weights is each queue's estimated work, for allocation under auto; nil under simple.
	Weights map[string]float64
	State   State
}

// Hold returns a decision that keeps the pool as it is, for a sample that cannot be trusted (a failed queue
// read, a crash-looping worker).
func Hold(current int, state State, reason string) Decision {
	state.WantedFewer = false
	return Decision{Target: current, Reason: "holding: " + reason, State: state}
}

// Decide computes the target size for a pool of current workers.
func Decide(p Policy, state State, current int, queues []Queue, now time.Time) Decision {
	weights := map[string]float64{}
	var work time.Duration
	pending, reserved := 0, 0
	for _, q := range queues {
		runtime := q.Runtime
		if runtime <= 0 {
			runtime = p.DefaultRuntime
		}
		queueWork := time.Duration(q.Pending) * runtime
		work += queueWork
		pending += q.Pending
		reserved += q.Reserved
		// A queue's weight counts its running jobs too, so a busy queue keeps its workers while its backlog is
		// momentarily empty.
		weights[q.Name] = float64(queueWork + time.Duration(q.Reserved)*runtime)
	}
	if !p.Auto {
		weights = nil
	}

	needed := 0
	if p.TimeToClear > 0 {
		needed = int(math.Ceil(float64(work) / float64(p.TimeToClear)))
	}
	want, why := needed, fmt.Sprintf("%d pending jobs need %d workers to clear in %s", pending, needed, p.TimeToClear)
	if reserved > want {
		want, why = reserved, fmt.Sprintf("%d jobs are running", reserved)
	}
	if pending > 0 && want < 1 {
		want, why = 1, fmt.Sprintf("%d pending jobs", pending)
	}
	if want < p.Min {
		want, why = p.Min, fmt.Sprintf("%s; held at min %d", why, p.Min)
	}
	if want > p.Max {
		want, why = p.Max, fmt.Sprintf("%s; capped at max %d", why, p.Max)
	}

	decide := func(target int, reason string, next State) Decision {
		if target != current {
			next.LastChange = now
			next.WantedFewer = false
		}
		return Decision{Target: target, Changed: target != current, Reason: reason, Weights: weights, State: next}
	}

	// A pool outside its bounds is corrected at once: the bounds are configuration, not load.
	if current < p.Min || current > p.Max {
		return decide(clamp(current, p.Min, p.Max), fmt.Sprintf("pool of %d is outside min %d and max %d", current, p.Min, p.Max), state)
	}
	if want == current {
		state.WantedFewer = false
		return decide(current, "steady: "+why, state)
	}
	if !state.LastChange.IsZero() && now.Sub(state.LastChange) < p.Cooldown {
		return decide(current, fmt.Sprintf("cooldown until %s: %s", state.LastChange.Add(p.Cooldown).Format(time.RFC3339), why), state)
	}
	if want < current && !state.WantedFewer {
		state.WantedFewer = true
		return decide(current, "waiting for a second sample before shrinking: "+why, state)
	}

	step := want - current
	if step > p.MaxShift {
		step = p.MaxShift
	}
	if step < -p.MaxShift {
		step = -p.MaxShift
	}
	return decide(current+step, why, state)
}

func clamp(n, lo, hi int) int {
	if n < lo {
		return lo
	}
	if n > hi {
		return hi
	}
	return n
}
