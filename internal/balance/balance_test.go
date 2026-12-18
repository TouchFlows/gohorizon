package balance

import (
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

func policy() Policy {
	return Policy{
		Auto: true, Min: 2, Max: 8, MaxShift: 1,
		TimeToClear: 60 * time.Second, Cooldown: 30 * time.Second, DefaultRuntime: time.Second,
	}
}

func TestDecideGrowsOneShiftAtATimeOnABacklog(t *testing.T) {
	// 600 jobs of 1 s need 10 workers to clear in a minute: the pool grows by max_shift, not to the cap at once.
	d := Decide(policy(), State{}, 2, []Queue{{Name: "galera", Pending: 600}}, t0)
	if !d.Changed || d.Target != 3 {
		t.Fatalf("target = %d changed = %v, want 3 (one shift up)", d.Target, d.Changed)
	}
	if !strings.Contains(d.Reason, "capped at max 8") {
		t.Errorf("reason %q should name the cap", d.Reason)
	}
	if d.State.LastChange != t0 {
		t.Errorf("last change = %v, want the decision time", d.State.LastChange)
	}

	p := policy()
	p.MaxShift = 4
	if d := Decide(p, State{}, 2, []Queue{{Name: "galera", Pending: 600}}, t0); d.Target != 6 {
		t.Errorf("with max_shift 4, target = %d, want 6", d.Target)
	}
}

func TestDecideUsesTheQueueRuntimeOverTheDefault(t *testing.T) {
	// 60 jobs of 4 s are 240 s of work: four workers clear them in a minute. With the 1 s default it would be one.
	p := policy()
	p.MaxShift = 8
	d := Decide(p, State{}, 2, []Queue{{Name: "galera", Pending: 60, Runtime: 4 * time.Second}}, t0)
	if d.Target != 4 {
		t.Fatalf("target = %d, want 4", d.Target)
	}
}

func TestDecideNeverDropsBelowTheRunningJobs(t *testing.T) {
	p := policy()
	p.MaxShift = 8
	d := Decide(p, State{WantedFewer: true}, 6, []Queue{{Name: "galera", Reserved: 5}}, t0)
	if d.Target != 5 {
		t.Fatalf("target = %d, want 5: five jobs are running", d.Target)
	}
}

func TestDecideShrinksOnlyOnTheSecondQuietSample(t *testing.T) {
	quiet := []Queue{{Name: "galera"}}

	first := Decide(policy(), State{}, 5, quiet, t0)
	if first.Changed || !first.State.WantedFewer {
		t.Fatalf("first quiet sample: changed = %v wantedFewer = %v, want a hold that remembers it", first.Changed, first.State.WantedFewer)
	}

	second := Decide(policy(), first.State, 5, quiet, t0.Add(15*time.Second))
	if !second.Changed || second.Target != 4 {
		t.Fatalf("second quiet sample: target = %d, want 4", second.Target)
	}

	// A busy sample in between resets the count.
	busy := Decide(policy(), first.State, 5, []Queue{{Name: "galera", Pending: 300}}, t0.Add(15*time.Second))
	if busy.State.WantedFewer {
		t.Errorf("a sample that does not ask for fewer workers must reset the count")
	}
}

func TestDecideHoldsDuringTheCooldown(t *testing.T) {
	state := State{LastChange: t0}
	d := Decide(policy(), state, 3, []Queue{{Name: "galera", Pending: 600}}, t0.Add(10*time.Second))
	if d.Changed || !strings.HasPrefix(d.Reason, "cooldown") {
		t.Fatalf("within the cooldown: target = %d reason %q, want a hold", d.Target, d.Reason)
	}
	d = Decide(policy(), state, 3, []Queue{{Name: "galera", Pending: 600}}, t0.Add(31*time.Second))
	if d.Target != 4 {
		t.Fatalf("after the cooldown: target = %d, want 4", d.Target)
	}
}

func TestDecideCorrectsAPoolOutsideItsBoundsAtOnce(t *testing.T) {
	// A reload lowered max to 8 while 11 workers run; the cooldown does not apply to configuration.
	d := Decide(policy(), State{LastChange: t0}, 11, []Queue{{Name: "galera", Pending: 900}}, t0.Add(time.Second))
	if d.Target != 8 {
		t.Fatalf("target = %d, want 8", d.Target)
	}
	if d := Decide(policy(), State{}, 0, nil, t0); d.Target != 2 {
		t.Fatalf("empty pool: target = %d, want min 2", d.Target)
	}
}

func TestDecideStaysAtMinWhenIdleAndOneJobGetsAWorker(t *testing.T) {
	p := policy()
	p.Min = 1
	if d := Decide(p, State{}, 1, []Queue{{Name: "galera"}}, t0); d.Changed {
		t.Fatalf("idle pool at min changed to %d", d.Target)
	}
	if d := Decide(p, State{}, 1, []Queue{{Name: "galera", Pending: 1}}, t0); d.Target != 1 {
		t.Fatalf("one pending job: target = %d, want 1", d.Target)
	}
}

func TestDecideWeightsOnlyUnderAuto(t *testing.T) {
	queues := []Queue{{Name: "galera", Pending: 10, Runtime: 2 * time.Second}, {Name: "default", Reserved: 1}}
	d := Decide(policy(), State{}, 2, queues, t0)
	if d.Weights["galera"] != float64(20*time.Second) || d.Weights["default"] != float64(time.Second) {
		t.Errorf("weights = %v, want galera 20s and default 1s (its running job)", d.Weights)
	}
	p := policy()
	p.Auto = false
	if d := Decide(p, State{}, 2, queues, t0); d.Weights != nil {
		t.Errorf("simple must leave allocation to the round robin, got weights %v", d.Weights)
	}
}

func TestHoldKeepsTheSizeAndForgetsAPendingShrink(t *testing.T) {
	d := Hold(4, State{LastChange: t0, WantedFewer: true}, "a worker is crash looping")
	if d.Changed || d.Target != 4 || d.State.WantedFewer || d.State.LastChange != t0 {
		t.Fatalf("hold = %+v", d)
	}
	if !strings.Contains(d.Reason, "crash looping") {
		t.Errorf("reason %q", d.Reason)
	}
}
