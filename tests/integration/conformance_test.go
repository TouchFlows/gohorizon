//go:build linux

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/gohorizon/gohorizon/internal/jobs"
	"github.com/gohorizon/gohorizon/internal/redis"
	jobsapi "github.com/gohorizon/gohorizon/pkg/jobs"
)

// The conformance suite is the language-neutral check of docs/architecture/job-wire-contract.md §10.
// It writes envelopes the way any producer does (a raw XADD of the JSON under `payload`) and runs the Go
// runner against live Redis. It needs no PHP and no application database, so any producer's suite can
// copy its shape. Lost-reply dead-letter recovery (§10 item 6) is tested by
// TestDeadLetterRetryAfterALostReplyCopiesNothingTwice in internal/redis, not here.

const (
	conformancePipeline = "conformance"
	conformanceEcho     = "conformance.echo"
	conformanceFail     = "conformance.fail"
	// A handler name at the 200-byte limit, registered so the boundary case can be accepted.
	conformanceLongHandler = "conformance.echo.200-bytes"
)

// conformanceEchoHandler records the envelopes it ran and succeeds.
type conformanceEchoHandler struct {
	mu   sync.Mutex
	jobs []jobsapi.Envelope
}

func (h *conformanceEchoHandler) Handle(_ context.Context, envelope jobsapi.Envelope) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.jobs = append(h.jobs, envelope)
	return nil
}

func (h *conformanceEchoHandler) last() (jobsapi.Envelope, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.jobs) == 0 {
		return jobsapi.Envelope{}, false
	}
	return h.jobs[len(h.jobs)-1], true
}

// conformanceFailHandler always fails, so the runner has to retry and then dead-letter.
type conformanceFailHandler struct{}

func (conformanceFailHandler) Handle(context.Context, jobsapi.Envelope) error {
	return errors.New("the conformance handler always fails")
}

// TestTheWireContractConformance proves each behaviour in §10 of the wire contract against a runner
// and a live Redis. Cases share one stream and one runner, so each one reads the change in the runner's
// counters over the case, not their totals.
func TestTheWireContractConformance(t *testing.T) {
	if os.Getenv("GOHORIZON_E2E") != "1" {
		t.Skip("set GOHORIZON_E2E=1 to run the wire-contract conformance suite")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	app := "conf" + strconv.FormatInt(time.Now().UnixNano(), 36)
	echo := &conformanceEchoHandler{}
	c := startConformanceRunner(t, ctx, app, echo)
	raw, stream, runner := c.raw, c.stream, c.runner

	// envelope is the wire format from §2 of the contract, built as a producer builds it.
	envelope := func(jobID, handler, idempotencyKey, payload string) map[string]any {
		return map[string]any{
			"protocol_version": 1,
			"job_id":           jobID,
			"application":      app,
			"pipeline":         conformancePipeline,
			"handler":          handler,
			"idempotency_key":  idempotencyKey,
			"payload":          json.RawMessage(payload),
			"limits":           map[string]any{"timeout_seconds": 30, "max_attempts": 0},
		}
	}

	publish := func(t *testing.T, value map[string]any) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode the envelope: %v", err)
		}
		if err := raw.XAdd(ctx, &goredis.XAddArgs{Stream: stream, Values: map[string]any{"payload": string(data)}}).Err(); err != nil {
			t.Fatalf("XADD: %v", err)
		}
	}

	// deliver publishes one envelope and waits for the counters to move by exactly want.
	deliver := func(t *testing.T, what string, value map[string]any, want jobs.Stats) {
		t.Helper()
		before := runner.Stats()
		publish(t, value)
		awaitCounters(t, ctx, c, before, want, what)
	}

	t.Run("a valid envelope is executed and acknowledged", func(t *testing.T) {
		deliver(t, "the valid envelope to be handled", envelope("job-valid", conformanceEcho, "key-valid", `{"n":1}`), jobs.Stats{Handled: 1})
		got, ok := echo.last()
		if !ok || got.JobID != "job-valid" || got.IdempotencyKey != "key-valid" {
			t.Errorf("the handler received %+v, want the envelope that was published", got)
		}
	})

	t.Run("unknown fields are ignored", func(t *testing.T) {
		value := envelope("job-unknown-field", conformanceEcho, "key-unknown-field", `{"n":2}`)
		value["field_from_a_later_version"] = true
		deliver(t, "an envelope with an unknown field to be handled", value, jobs.Stats{Handled: 1})
	})

	t.Run("a protocol version other than 1 is discarded and counted", func(t *testing.T) {
		value := envelope("job-version-2", conformanceEcho, "key-version-2", `{"n":3}`)
		value["protocol_version"] = 2
		deliver(t, "a version-2 envelope to be discarded", value, jobs.Stats{Discarded: 1})
	})

	t.Run("the job_id bound is 128 bytes", func(t *testing.T) {
		deliver(t, "a job_id of 128 bytes to be handled", envelope(strings.Repeat("j", 128), conformanceEcho, "key-job-128", `{"n":4}`), jobs.Stats{Handled: 1})
		deliver(t, "a job_id of 129 bytes to be discarded", envelope(strings.Repeat("j", 129), conformanceEcho, "key-job-129", `{"n":5}`), jobs.Stats{Discarded: 1})
	})

	t.Run("the handler bound is 200 bytes", func(t *testing.T) {
		deliver(t, "a 200-byte handler to be handled", envelope("job-handler-200", conformanceLongHandler, "key-handler-200", `{"n":6}`), jobs.Stats{Handled: 1})
		tooLong := conformanceEcho + strings.Repeat("x", 201-len(conformanceEcho))
		deliver(t, "a 201-byte handler to be discarded", envelope("job-handler-201", tooLong, "key-handler-201", `{"n":7}`), jobs.Stats{Discarded: 1})
	})

	t.Run("the idempotency_key bound is 200 bytes", func(t *testing.T) {
		deliver(t, "a 200-byte idempotency_key to be handled", envelope("job-key-200", conformanceEcho, strings.Repeat("k", 200), `{"n":8}`), jobs.Stats{Handled: 1})
		deliver(t, "a 201-byte idempotency_key to be discarded", envelope("job-key-201", conformanceEcho, strings.Repeat("k", 201), `{"n":9}`), jobs.Stats{Discarded: 1})
	})

	t.Run("the payload bound is 1 MiB", func(t *testing.T) {
		// `{"p":""}` is eight bytes around the padding, so the padded object is exactly the bound.
		const overhead = len(`{"p":""}`)
		atLimit := `{"p":"` + strings.Repeat("a", (1<<20)-overhead) + `"}`
		overLimit := `{"p":"` + strings.Repeat("a", (1<<20)-overhead+1) + `"}`
		deliver(t, "a 1 MiB payload to be handled", envelope("job-payload-limit", conformanceEcho, "key-payload-limit", atLimit), jobs.Stats{Handled: 1})
		deliver(t, "a payload one byte over 1 MiB to be discarded", envelope("job-payload-over", conformanceEcho, "key-payload-over", overLimit), jobs.Stats{Discarded: 1})
	})

	t.Run("an unregistered handler is discarded", func(t *testing.T) {
		deliver(t, "an unregistered handler to be discarded", envelope("job-unregistered", "conformance.missing", "key-unregistered", `{"n":10}`), jobs.Stats{Discarded: 1})
	})

	t.Run("a foreign application is discarded", func(t *testing.T) {
		value := envelope("job-foreign-app", conformanceEcho, "key-foreign-app", `{"n":11}`)
		value["application"] = app + "-other"
		deliver(t, "a foreign application to be discarded", value, jobs.Stats{Discarded: 1})
	})

	t.Run("a foreign pipeline is discarded", func(t *testing.T) {
		value := envelope("job-foreign-pipeline", conformanceEcho, "key-foreign-pipeline", `{"n":12}`)
		value["pipeline"] = "elsewhere"
		deliver(t, "a foreign pipeline to be discarded", value, jobs.Stats{Discarded: 1})
	})

	t.Run("a failing handler is retried, then dead-lettered at max_attempts", func(t *testing.T) {
		value := envelope("job-fails", conformanceFail, "key-fails", `{"n":13}`)
		value["limits"] = map[string]any{"timeout_seconds": 30, "max_attempts": 2}
		deliver(t, "a failing envelope to be retried and dead-lettered", value, jobs.Stats{Failed: 2, DeadLettered: 1})
	})

	t.Run("a completed entry appends one result to the results stream", func(t *testing.T) {
		deliver(t, "the handled envelope's result", envelope("job-result-handled", conformanceEcho, "key-result-handled", `{"n":14}`), jobs.Stats{Handled: 1})
		result := c.resultFor(t, "job-result-handled")
		if len(result) != 1 {
			t.Fatalf("results for job-result-handled = %v, want exactly one", result)
		}
		fields := result[0]
		if fields["outcome"] != redis.ResultHandled || fields["idempotency_key"] != "key-result-handled" || fields["attempts"] != "1" || fields["reason"] != "" {
			t.Errorf("handled result = %v, want outcome handled, the key and one attempt", fields)
		}
		if finished, err := strconv.ParseInt(fields["finished_at"], 10, 64); err != nil || finished <= 0 {
			t.Errorf("result finished_at = %q, want unix seconds", fields["finished_at"])
		}

		deadlet := envelope("job-result-dead", conformanceFail, "key-result-dead", `{"n":15}`)
		deadlet["limits"] = map[string]any{"timeout_seconds": 30, "max_attempts": 1}
		deliver(t, "the dead-lettered envelope's result", deadlet, jobs.Stats{Failed: 1, DeadLettered: 1})
		result = c.resultFor(t, "job-result-dead")
		if len(result) != 1 {
			t.Fatalf("results for job-result-dead = %v, want exactly one", result)
		}
		fields = result[0]
		if fields["outcome"] != redis.ResultDeadLettered || fields["idempotency_key"] != "key-result-dead" || fields["attempts"] != "1" || !strings.Contains(fields["reason"], "always fails") {
			t.Errorf("dead-lettered result = %v, want outcome dead_lettered, the key and the failure reason", fields)
		}
	})
}

// conformanceRunner is a runner on one application's conformance stream, and the raw client that writes to it.
type conformanceRunner struct {
	raw        *goredis.Client
	stream     string
	group      string
	resultsKey string
	runner     *jobs.Runner
}

// resultFor returns the result entries for one job id from the results stream.
func (c conformanceRunner) resultFor(t *testing.T, jobID string) []map[string]string {
	t.Helper()
	entries, err := c.raw.XRange(context.Background(), c.resultsKey, "-", "+").Result()
	if err != nil {
		t.Fatalf("read results stream: %v", err)
	}
	var found []map[string]string
	for _, entry := range entries {
		fields := map[string]string{}
		for name, value := range entry.Values {
			fields[name] = fmt.Sprint(value)
		}
		if fields["job_id"] == jobID {
			found = append(found, fields)
		}
	}
	return found
}

// startConformanceRunner starts a runner for app on the conformance pipeline, with the echo and failing handlers
// the suites use. The runner stops, and the stream and its counters are deleted, when the test ends. It skips when
// Redis is unavailable.
func startConformanceRunner(t *testing.T, ctx context.Context, app string, echo *conformanceEchoHandler) conformanceRunner {
	t.Helper()
	raw := goredis.NewClient(&goredis.Options{Addr: phpJobsRedisAddr, DB: phpJobsRedisDB})
	if err := raw.Ping(ctx).Err(); err != nil {
		_ = raw.Close()
		t.Skipf("redis at %s is unavailable: %v", phpJobsRedisAddr, err)
	}
	t.Cleanup(func() { _ = raw.Close() })

	keys, err := redis.NewKeys(app, phpJobsEnvironment)
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	stream, err := keys.Jobs(conformancePipeline)
	if err != nil {
		t.Fatalf("Jobs: %v", err)
	}
	group, err := keys.JobsGroup(conformancePipeline)
	if err != nil {
		t.Fatalf("JobsGroup: %v", err)
	}
	dead, err := keys.JobsDead(conformancePipeline)
	if err != nil {
		t.Fatalf("JobsDead: %v", err)
	}
	handledKey, err := keys.JobsHandled(conformancePipeline)
	if err != nil {
		t.Fatalf("JobsHandled: %v", err)
	}
	discardedKey, err := keys.JobsDiscarded(conformancePipeline)
	if err != nil {
		t.Fatalf("JobsDiscarded: %v", err)
	}
	deadLetteredKey, err := keys.JobsDeadLettered(conformancePipeline)
	if err != nil {
		t.Fatalf("JobsDeadLettered: %v", err)
	}
	resultsKey, err := keys.JobsResults(conformancePipeline)
	if err != nil {
		t.Fatalf("JobsResults: %v", err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = raw.Del(cleanup, stream, dead, handledKey, discardedKey, deadLetteredKey, resultsKey).Err()
	})

	client, err := redis.Open(ctx, redis.Config{Address: phpJobsRedisAddr, DB: phpJobsRedisDB, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { client.Close() })

	runner, err := jobs.New(client, jobs.Spec{
		Application: app,
		Pipeline:    conformancePipeline,
		Group:       group,
		Consumer:    "conformance",
		Handlers: map[string]jobsapi.Handler{
			conformanceEcho:        echo,
			conformanceLongHandler: echo,
			conformanceFail:        conformanceFailHandler{},
		},
		Concurrency:   1,
		Batch:         8,
		Block:         200 * time.Millisecond,
		ClaimIdle:     500 * time.Millisecond,
		ShutdownGrace: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("jobs.New: %v", err)
	}

	runCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		runner.Run(runCtx)
		close(done)
	}()
	t.Cleanup(func() {
		stop()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("the runner did not stop")
		}
	})
	return conformanceRunner{raw: raw, stream: stream, group: group, resultsKey: resultsKey, runner: runner}
}

// awaitCounters waits until the runner's counters have moved from before by exactly want, and nothing is left
// pending on the group. An outcome that is merely wrong fails here with the counters it produced.
func awaitCounters(t *testing.T, ctx context.Context, c conformanceRunner, before, want jobs.Stats, what string) {
	t.Helper()
	eventually(t, 15*time.Second, what, func() error {
		got := c.runner.Stats()
		delta := jobs.Stats{
			Handled:      got.Handled - before.Handled,
			Failed:       got.Failed - before.Failed,
			Discarded:    got.Discarded - before.Discarded,
			DeadLettered: got.DeadLettered - before.DeadLettered,
		}
		if delta != want {
			return fmt.Errorf("counters moved by %+v, want %+v", delta, want)
		}
		pending, err := c.raw.XPending(ctx, c.stream, c.group).Result()
		if err != nil {
			return err
		}
		if pending.Count != 0 {
			return fmt.Errorf("%d deliveries are still pending", pending.Count)
		}
		return nil
	})
}
