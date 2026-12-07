package jobs

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/gohorizon/gohorizon/internal/redis"
	"github.com/gohorizon/gohorizon/pkg/jobs"
)

// listingHandlers gives the runner a handler, which New requires; the listing never calls it.
func listingHandlers() map[string]jobs.Handler {
	return map[string]jobs.Handler{"example.handler": jobs.HandlerFunc(func(context.Context, jobs.Envelope) error { return nil })}
}

// deadEntries are three dead-lettered entries held newest first, the order the stream lists them in. Each
// id leads with the milliseconds it was written at, which is what DeadAt reads.
func deadEntries() []redis.DeadEntry {
	return []redis.DeadEntry{
		{ID: "1789462300000-0", SourceID: "9-0", Attempts: 3, Category: "timeout"},
		{ID: "1789462200000-0", SourceID: "8-0", Attempts: 3, Category: "unavailable"},
		{ID: "1789462100000-0", SourceID: "7-0", Attempts: 3, Category: "handler"},
	}
}

// TestListDeadJobsPagesNewestFirstAndSaysWhenAnotherPageFollows checks the cursor: a full page names the
// entry the next one continues after, and a last page names none, so a client never asks for an empty page.
func TestListDeadJobsPagesNewestFirstAndSaysWhenAnotherPageFollows(t *testing.T) {
	streams := &fakeStream{deadList: deadEntries()}
	runner := runnerFor(t, streams, listingHandlers())

	first, err := runner.ListDeadJobs(context.Background(), "", 2)
	if err != nil {
		t.Fatalf("ListDeadJobs (first page): %v", err)
	}
	if len(first.Jobs) != 2 || first.Jobs[0].Category != "timeout" || first.Jobs[1].Category != "unavailable" {
		t.Fatalf("first page = %+v, want the two newest entries", first.Jobs)
	}
	if first.NextBefore != "1789462200000-0" {
		t.Errorf("NextBefore = %q, want the last entry of the page", first.NextBefore)
	}
	if want := time.UnixMilli(1789462300000).UTC(); !first.Jobs[0].DeadAt.Equal(want) {
		t.Errorf("DeadAt = %v, want %v read from the stream id", first.Jobs[0].DeadAt, want)
	}

	second, err := runner.ListDeadJobs(context.Background(), first.NextBefore, 2)
	if err != nil {
		t.Fatalf("ListDeadJobs (second page): %v", err)
	}
	if len(second.Jobs) != 1 || second.Jobs[0].Category != "handler" {
		t.Fatalf("second page = %+v, want the oldest entry alone", second.Jobs)
	}
	if second.NextBefore != "" {
		t.Errorf("last page NextBefore = %q, want none", second.NextBefore)
	}
}

// A page that holds exactly the remaining entries is the last page, so it names no cursor.
func TestAFullLastPageNamesNoCursor(t *testing.T) {
	runner := runnerFor(t, &fakeStream{deadList: deadEntries()}, listingHandlers())
	page, err := runner.ListDeadJobs(context.Background(), "", 3)
	if err != nil {
		t.Fatalf("ListDeadJobs: %v", err)
	}
	if len(page.Jobs) != 3 || page.NextBefore != "" {
		t.Errorf("page = %d jobs, NextBefore %q; want all three and no cursor", len(page.Jobs), page.NextBefore)
	}
}

// The page size is bounded, so one request cannot read a whole dead-letter stream in one call.
func TestListDeadJobsRefusesAPageOutsideItsBounds(t *testing.T) {
	runner := runnerFor(t, &fakeStream{}, listingHandlers())
	for _, limit := range []int{0, MaxDeadJobsLimit + 1} {
		if _, err := runner.ListDeadJobs(context.Background(), "", limit); err == nil {
			t.Errorf("ListDeadJobs(limit %d) succeeded, want the page size refused", limit)
		}
	}
}

// Each category is the one the failure's cause names, so a timeout and a dependency that is down are not
// filed as a handler's own failure (docs/adr/0017).
func TestFailureCategoryNamesTheCauseOfTheFailure(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{name: "an attempt that ran out of time", err: fmt.Errorf("write rows: %w", context.DeadlineExceeded), want: FailureTimeout},
		{name: "a connection the database dropped", err: fmt.Errorf("insert: %w", driver.ErrBadConn), want: FailureUnavailable},
		{name: "a network failure", err: fmt.Errorf("dial: %w", &net.OpError{Op: "dial", Err: errors.New("refused")}), want: FailureUnavailable},
		{name: "the handler's own error", err: errors.New("payload has no record"), want: FailureHandler},
	}
	for _, tc := range cases {
		if got := FailureCategory(tc.err); got != tc.want {
			t.Errorf("%s: FailureCategory = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestRunnerFilesADeadEntryUnderTheCategoryOfItsFailure checks the category reaches the store with the
// entry: a handler that ran out of time is filed as a timeout, not as the handler's own failure.
func TestRunnerFilesADeadEntryUnderTheCategoryOfItsFailure(t *testing.T) {
	streams := &fakeStream{exhausted: true}
	envelope := envelopeWithAttempts(1)
	handler := jobs.HandlerFunc(func(context.Context, jobs.Envelope) error {
		return fmt.Errorf("write rows: %w", context.DeadlineExceeded)
	})
	runner := runnerFor(t, streams, map[string]jobs.Handler{"provider.fetch-and-store": handler})
	streams.batches = [][]redis.StreamMessage{{message(t, envelope)}}

	cancel, done := start(t, runner)
	waitFor(t, time.Second, func() bool { return runner.Stats().Failed == 1 }, "the handler to fail")
	stop(t, cancel, done)

	calls := streams.deadLettered()
	if len(calls) != 1 || calls[0].category != FailureTimeout {
		t.Fatalf("dead-letter calls = %+v, want one filed as %q", calls, FailureTimeout)
	}
}
