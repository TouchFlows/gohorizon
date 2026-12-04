//go:build rehearsal

package rehearsal

import (
	"testing"
	"time"
)

// TestShortLivesBetweenScrapes is the gap no start instant can see: lives that begin and end
// between two scrapes, with the loss record the only thing that pages. The scrape interval is long
// enough that the lives genuinely fall in the gap rather than racing a scrape.
//
// What it pins (docs/adr/0014):
//   - no start sample is recorded for any of the six lives, so `count()` of the start instant is 1;
//   - `increase()` of the launch count reads 0, because its first sample is already the total — the
//     residual the loss record exists for, not a claim the counter covers it;
//   - the restart-loop rule stays quiet;
//   - the recorded loss is pending within the minute, which is the page that carries the loop.
func TestShortLivesBetweenScrapes(t *testing.T) {
	e := startEnv(t, 20*time.Second)

	// The scrape that starts the gap: every life has to fall before the next one, which is the whole
	// premise. The target reports when it is asked, so the lives are placed in a known gap rather
	// than in a guessed one.
	e.target.waitScrape(t, 30*time.Second)
	gap := time.Now()

	for life := 1; life <= 6; life++ {
		e.target.setUp(true, life)
		time.Sleep(600 * time.Millisecond)
		e.target.setUp(false, life)
		time.Sleep(1200 * time.Millisecond)
	}
	if elapsed := time.Since(gap); elapsed > 18*time.Second {
		t.Fatalf("the lives took %s, reaching the next scrape; the gap is not being rehearsed", elapsed)
	}

	// The loop's own record, then a life long enough to be scraped: that scrape is what publishes
	// the record and the launch total.
	e.target.setLoss(6, time.Now())
	e.target.setUp(true, 6)
	e.target.waitScrape(t, 30*time.Second)
	time.Sleep(700 * time.Millisecond)

	if got := e.query(t, "count_over_time(gohorizon_supervisor_starts_total[15m])"); got != 1 {
		t.Errorf("launch-count samples = %v, want the single one the final life was scraped for", got)
	}
	// No second sample means no delta, so increase() returns nothing at all rather than a number:
	// the residual is that a burst nobody bracketed cannot be counted, not that it reads as zero.
	if got, ok := e.queryMaybe(t, "increase(gohorizon_supervisor_starts_total[15m])"); ok {
		t.Errorf("starts increase = %v, want no sample: one sample is the residual, not a zero delta", got)
	}
	if state := e.alertState(t, "GoHorizonSupervisorRestartLoop"); state != "" {
		t.Errorf("RestartLoop is %q, want none: six lives no scrape saw are invisible to the count", state)
	}
	// A wait rather than a read: the scrape publishes the record, the rule's next evaluation turns
	// it into an alert, and a loaded machine can be a second behind on either.
	e.waitFor(t, 30*time.Second, func() bool {
		state := e.alertState(t, "GoHorizonSupervisorLockLost")
		return state == "pending" || state == "firing"
	}, "the recorded loss never became pending: the record is the page that carries a loop no scrape saw")
	if got := e.query(t, "gohorizon_lock_losses_total"); got != 6 {
		t.Errorf("recorded losses = %v, want the six the lives recorded", got)
	}
}

// TestBurstBetweenScrapesIsCounted is the half the counter fixes: five launches that happened
// between two scrapes are one jump in the total, and the rule reads the delta. The same burst used
// to appear as a single change in the start instant (docs/adr/0014).
func TestBurstBetweenScrapesIsCounted(t *testing.T) {
	e := startEnv(t, 5*time.Second)
	e.target.setUp(true, 1)

	// One scrape of the first life, so there is a sample to subtract from.
	e.target.waitScrape(t, 20*time.Second)
	time.Sleep(700 * time.Millisecond)

	// Five launches inside the gap: the target is down for the scrape that brackets them.
	e.target.setUp(false, 6)
	e.target.waitScrape(t, 20*time.Second)
	e.target.setUp(true, 6)

	// The scrape after the burst is the one that publishes the new total.
	e.target.waitScrape(t, 20*time.Second)
	time.Sleep(700 * time.Millisecond)

	if got := e.query(t, "increase(gohorizon_supervisor_starts_total[15m])"); got < 4.5 || got > 7 {
		t.Errorf("starts increase = %v, want the five launches between the scrapes", got)
	}
	e.waitFor(t, 20*time.Second, func() bool {
		state := e.alertState(t, "GoHorizonSupervisorRestartLoop")
		return state == "pending" || state == "firing"
	}, "RestartLoop never saw the five launches the counter recorded")
}

// TestLossBetweenScrapesIsPaged is the first gap the record closed: the loss is over before the
// next scrape, so the rule reads the recorded instant rather than the held gauge, and it pages after
// its minute. The delivery count is asserted through the Alertmanager's own webhook (docs/adr/0004).
func TestLossBetweenScrapesIsPaged(t *testing.T) {
	e := startEnv(t, 5*time.Second)
	e.target.setUp(true, 1)
	e.target.setLock(true, 0)

	// The lock is confirmed for a while, so the loss is a change rather than a startup sample.
	time.Sleep(7 * time.Second)

	// The loss, and the restart that follows it: the gauge is back to held while the record says a
	// loss happened, which is exactly the state a gauge-written rule could not page on.
	e.target.setLoss(1, time.Now())
	e.target.setUp(true, 2)

	e.waitFor(t, 45*time.Second, func() bool {
		state := e.alertState(t, "GoHorizonSupervisorLockLost")
		return state == "pending" || state == "firing"
	}, "LockLost never became pending on the recorded loss")

	e.waitFor(t, 90*time.Second, func() bool {
		return e.alertState(t, "GoHorizonSupervisorLockLost") == "firing"
	}, "LockLost never fired: the recorded loss is older than its minute")
	e.waitFor(t, 30*time.Second, func() bool {
		return e.delivers.Load() > 0
	}, "Alertmanager delivered nothing for the firing loss")
}
