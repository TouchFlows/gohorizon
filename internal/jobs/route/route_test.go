package route

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gohorizon/gohorizon/internal/redis"
	"github.com/gohorizon/gohorizon/pkg/jobs"
)

type enqueued struct{ pipeline, payload string }

// fakeStreams records what the router did. enqueueErr makes every copy fail, so the entry must stay pending;
// ackErr makes every acknowledgement fail, so a copied entry stays pending for redelivery.
type fakeStreams struct {
	enqueued    []enqueued
	acked       []string
	deadLetters []string
	enqueueErr  error
	ackErr      error
}

func (f *fakeStreams) EnsureJobsGroup(context.Context, string, string) error { return nil }
func (f *fakeStreams) ReadJobsGroup(context.Context, string, string, string, string, int64, time.Duration) ([]redis.StreamMessage, error) {
	return nil, nil
}
func (f *fakeStreams) ClaimJobsGroup(context.Context, string, string, string, time.Duration, int64) ([]redis.StreamMessage, error) {
	return nil, nil
}
func (f *fakeStreams) AckJobs(_ context.Context, _, _ string, ids ...string) (int, error) {
	if f.ackErr != nil {
		return 0, f.ackErr
	}
	f.acked = append(f.acked, ids...)
	return len(ids), nil
}
func (f *fakeStreams) DeadLetterJob(_ context.Context, _, _, id string, maxAttempts int, reason, category, payload string) (bool, error) {
	if maxAttempts != 1 || category != unroutableCategory {
		return false, errors.New("router dead-lettered with the wrong attempt limit or category")
	}
	f.deadLetters = append(f.deadLetters, id)
	return true, nil
}
func (f *fakeStreams) EnqueueJob(_ context.Context, pipeline, payload string) (string, error) {
	if f.enqueueErr != nil {
		return "", f.enqueueErr
	}
	f.enqueued = append(f.enqueued, enqueued{pipeline, payload})
	return "1-0", nil
}

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func testSpec() Spec {
	return Spec{
		Application: "touchflows-connect",
		Source:      "ingest",
		Group:       "gohorizon-router",
		Consumer:    "router-test",
		Routes:      map[string]string{"talkwalker.messages": "talkwalker"},
		Logger:      quietLogger(),
	}
}

func envelopeJSON(t *testing.T, handler, application string) string {
	t.Helper()
	raw, err := json.Marshal(jobs.Envelope{
		ProtocolVersion: 1,
		JobID:           "job-1",
		Application:     application,
		Pipeline:        "ingest",
		Handler:         handler,
		IdempotencyKey:  "key-1",
		Payload:         json.RawMessage(`{"tenant":"acme"}`),
		Limits:          jobs.Limits{TimeoutSeconds: 30, MaxAttempts: 3},
	})
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return string(raw)
}

func TestRouteCopiesThenAcknowledges(t *testing.T) {
	streams := &fakeStreams{}
	router, err := New(streams, testSpec())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	payload := envelopeJSON(t, "talkwalker.messages", "touchflows-connect")

	router.route(context.Background(), redis.StreamMessage{ID: "5-0", Fields: map[string]string{"payload": payload}})

	if len(streams.enqueued) != 1 || streams.enqueued[0].pipeline != "talkwalker" || streams.enqueued[0].payload != payload {
		t.Fatalf("enqueued = %+v, want one copy to talkwalker with the same bytes", streams.enqueued)
	}
	if len(streams.acked) != 1 || streams.acked[0] != "5-0" {
		t.Fatalf("acked = %v, want 5-0", streams.acked)
	}
	if len(streams.deadLetters) != 0 {
		t.Fatalf("dead-lettered = %v, want none", streams.deadLetters)
	}
}

func TestRouteDeadLettersWhatItCannotRoute(t *testing.T) {
	cases := map[string]redis.StreamMessage{
		"no payload field":  {ID: "1-0", Fields: map[string]string{}},
		"not json":          {ID: "2-0", Fields: map[string]string{"payload": `{"job_id":`}},
		"unknown handler":   {ID: "3-0", Fields: map[string]string{"payload": envelopeJSON(t, "nobody.handles.this", "touchflows-connect")}},
		"other application": {ID: "4-0", Fields: map[string]string{"payload": envelopeJSON(t, "talkwalker.messages", "someone-else")}},
	}
	for name, message := range cases {
		t.Run(name, func(t *testing.T) {
			streams := &fakeStreams{}
			router, err := New(streams, testSpec())
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			router.route(context.Background(), message)
			if len(streams.enqueued) != 0 || len(streams.acked) != 0 {
				t.Fatalf("enqueued %v and acked %v, want neither", streams.enqueued, streams.acked)
			}
			if len(streams.deadLetters) != 1 || streams.deadLetters[0] != message.ID {
				t.Fatalf("dead-lettered = %v, want %s", streams.deadLetters, message.ID)
			}
		})
	}
}

func TestRouteLeavesAFailedCopyPending(t *testing.T) {
	streams := &fakeStreams{enqueueErr: errors.New("redis is down")}
	router, err := New(streams, testSpec())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	router.route(context.Background(), redis.StreamMessage{ID: "6-0", Fields: map[string]string{"payload": envelopeJSON(t, "talkwalker.messages", "touchflows-connect")}})

	if len(streams.acked) != 0 || len(streams.deadLetters) != 0 {
		t.Fatalf("acked %v and dead-lettered %v, want the entry left pending", streams.acked, streams.deadLetters)
	}
}

func TestRouteLeavesACopiedEntryPendingWhenTheAcknowledgementFails(t *testing.T) {
	streams := &fakeStreams{ackErr: errors.New("redis is down")}
	router, err := New(streams, testSpec())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	payload := envelopeJSON(t, "talkwalker.messages", "touchflows-connect")

	router.route(context.Background(), redis.StreamMessage{ID: "7-0", Fields: map[string]string{"payload": payload}})

	if len(streams.enqueued) != 1 || streams.enqueued[0].pipeline != "talkwalker" || streams.enqueued[0].payload != payload {
		t.Fatalf("enqueued = %+v, want one copy to talkwalker with the same bytes", streams.enqueued)
	}
	if len(streams.acked) != 0 {
		t.Fatalf("acked = %v, want none: the source entry stays pending", streams.acked)
	}
	if len(streams.deadLetters) != 0 {
		t.Fatalf("dead-lettered = %v, want none", streams.deadLetters)
	}
}

func TestNewRefusesABadSpec(t *testing.T) {
	cases := map[string]struct {
		mutate func(*Spec)
		want   string
	}{
		"no source":          {func(s *Spec) { s.Source = "" }, "source"},
		"no routes":          {func(s *Spec) { s.Routes = nil }, "route"},
		"route to itself":    {func(s *Spec) { s.Routes = map[string]string{"x": "ingest"} }, "loop"},
		"route without name": {func(s *Spec) { s.Routes = map[string]string{"": "talkwalker"} }, "route without"},
		"no application":     {func(s *Spec) { s.Application = "" }, "application"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			spec := testSpec()
			tc.mutate(&spec)
			_, err := New(&fakeStreams{}, spec)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("New error = %v, want one mentioning %q", err, tc.want)
			}
		})
	}
}

// TestRouterAgainstRealRedis needs a Redis or Valkey without a password. It runs only when GOHORIZON_ROUTER_TEST_REDIS
// names one. Each run uses its own environment name, so it never touches another run's streams.
func TestRouterAgainstRealRedis(t *testing.T) {
	address := os.Getenv("GOHORIZON_ROUTER_TEST_REDIS")
	if address == "" {
		t.Skip("set GOHORIZON_ROUTER_TEST_REDIS to a Redis address to run")
	}
	ctx := context.Background()
	keys, err := redis.NewKeys("touchflows-connect", "router-test-"+strings.ReplaceAll(time.Now().UTC().Format("150405.000000"), ".", ""))
	if err != nil {
		t.Fatalf("keys: %v", err)
	}
	client, err := redis.Open(ctx, redis.Config{Address: address, DialTimeout: 2 * time.Second}, keys)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer client.Close()

	payload := envelopeJSON(t, "talkwalker.messages", "touchflows-connect")
	if _, err := client.EnqueueJob(ctx, "ingest", payload); err != nil {
		t.Fatalf("enqueue source: %v", err)
	}

	router, err := New(client, testSpec())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	runCtx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()
	if err := router.Run(runCtx); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if err := client.EnsureJobsGroup(ctx, "talkwalker", "check"); err != nil {
		t.Fatalf("group on target: %v", err)
	}
	copied, err := client.ReadJobsGroup(ctx, "talkwalker", "check", "check-1", ">", 10, 200*time.Millisecond)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if len(copied) != 1 || copied[0].Fields["payload"] != payload {
		t.Fatalf("target holds %d entries, want one with the source bytes", len(copied))
	}
}
