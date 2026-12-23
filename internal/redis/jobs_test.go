package redis

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// TestPipelineReaderCountReportsConsumersOfAJobStream checks the startup warning's reading of a
// route target: no stream and no consumer both count as zero readers, and a worker that has read
// the stream once counts as one.
func TestPipelineReaderCountReportsConsumersOfAJobStream(t *testing.T) {
	const address = "127.0.0.1:6379"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	keys, err := NewKeys("routerreaders"+strconv.FormatInt(time.Now().UnixNano(), 36), "test")
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	client, err := Open(ctx, Config{Address: address, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Skipf("redis at %s is unavailable: %v", address, err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		stream, _ := keys.Jobs("talkwalker")
		_ = client.rdb.Del(cleanup, stream).Err()
		_ = client.Close()
	}()

	readers, err := client.PipelineReaderCount(ctx, "talkwalker")
	if err != nil || readers != 0 {
		t.Fatalf("PipelineReaderCount on a missing stream = %d, %v; want 0, nil", readers, err)
	}
	if err := client.EnsureJobsGroup(ctx, "talkwalker", "check"); err != nil {
		t.Fatalf("EnsureJobsGroup: %v", err)
	}
	readers, err = client.PipelineReaderCount(ctx, "talkwalker")
	if err != nil || readers != 0 {
		t.Fatalf("PipelineReaderCount on a group with no consumer = %d, %v; want 0, nil", readers, err)
	}
	if _, err := client.EnqueueJob(ctx, "talkwalker", `{"job":"1"}`); err != nil {
		t.Fatalf("EnqueueJob: %v", err)
	}
	if _, err := client.ReadJobsGroup(ctx, "talkwalker", "check", "worker-a", ">", 10, -1); err != nil {
		t.Fatalf("ReadJobsGroup: %v", err)
	}
	readers, err = client.PipelineReaderCount(ctx, "talkwalker")
	if err != nil || readers != 1 {
		t.Fatalf("PipelineReaderCount after one consumer read = %d, %v; want 1, nil", readers, err)
	}
}

// TestJobsStreamClaimsWhatWasNeverAcknowledged is the delivery model in one test: a consumer
// reads an entry, never acknowledges it, and another consumer takes it over after the idle
// window — which is the only retry mechanism the transport has (docs/adr/0015). A skipped test
// means no Redis is reachable, the same rule the lock-loss record follows.
func TestJobsStreamClaimsWhatWasNeverAcknowledged(t *testing.T) {
	const address = "127.0.0.1:6379"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	keys, err := NewKeys("jobstest"+strconv.FormatInt(time.Now().UnixNano(), 36), "test")
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	stream, err := keys.Jobs("provider-ingestion")
	if err != nil {
		t.Fatalf("Jobs: %v", err)
	}
	group, err := keys.JobsGroup("provider-ingestion")
	if err != nil {
		t.Fatalf("JobsGroup: %v", err)
	}

	client, err := Open(ctx, Config{Address: address, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Skipf("redis at %s is unavailable: %v", address, err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		// The stream holds the group with it; the handled count is a key of its own, and a leftover
		// one is what every run of this test used to leave on the shared server.
		handled, _ := keys.JobsHandled("provider-ingestion")
		results, _ := keys.JobsResults("provider-ingestion")
		_ = client.rdb.Del(cleanup, stream, handled, results).Err()
		_ = client.Close()
	}()

	// The guard's read is part of the transport: it needs no CONFIG permission, only INFO.
	persistence, err := client.JobPersistence(ctx)
	if err != nil {
		t.Fatalf("JobPersistence: %v", err)
	}
	if persistence.MaxMemoryPolicy == "" {
		t.Error("INFO memory answered without maxmemory_policy")
	}

	if err := client.EnsureJobsGroup(ctx, "provider-ingestion", group); err != nil {
		t.Fatalf("EnsureJobsGroup: %v", err)
	}
	if err := client.EnsureJobsGroup(ctx, "provider-ingestion", group); err != nil {
		t.Fatalf("EnsureJobsGroup on an existing group: %v", err)
	}

	for _, payload := range []string{`{"record_id":"1"}`, `{"record_id":"2"}`} {
		if err := client.rdb.XAdd(ctx, &goredis.XAddArgs{
			Stream: stream,
			Values: map[string]any{"payload": payload},
		}).Err(); err != nil {
			t.Fatalf("XAdd: %v", err)
		}
	}

	read, err := client.ReadJobsGroup(ctx, "provider-ingestion", group, "runner-a", ">", 10, -1)
	if err != nil {
		t.Fatalf("ReadJobsGroup: %v", err)
	}
	if len(read) != 2 {
		t.Fatalf("read %d entries, want 2", len(read))
	}
	if got := read[0].Fields["payload"]; got != `{"record_id":"1"}` {
		t.Errorf("payload = %q, want the published one", got)
	}

	// Nothing was acknowledged, so the entries are pending for runner-a.
	pending, err := client.PendingJobs(ctx, "provider-ingestion", group)
	if err != nil {
		t.Fatalf("PendingJobs: %v", err)
	}
	if pending != 2 {
		t.Errorf("pending = %d, want the 2 unacknowledged entries", pending)
	}
	time.Sleep(2 * time.Millisecond)
	claimed, err := client.ClaimJobsGroup(ctx, "provider-ingestion", group, "runner-b", time.Millisecond, 10)
	if err != nil {
		t.Fatalf("ClaimJobsGroup: %v", err)
	}
	if len(claimed) != 2 {
		t.Fatalf("claimed %d entries, want the 2 never acknowledged", len(claimed))
	}
	if claimed[0].ID != read[0].ID || claimed[1].ID != read[1].ID {
		t.Errorf("claimed %v, want the entries runner-a left pending %v", claimed, read)
	}

	if _, err := client.AckJobs(ctx, "provider-ingestion", group, ResultHandled, JobResult{EntryID: claimed[0].ID}, JobResult{EntryID: claimed[1].ID}); err != nil {
		t.Fatalf("AckJobs: %v", err)
	}
	if pending, err := client.PendingJobs(ctx, "provider-ingestion", group); err != nil || pending != 0 {
		t.Errorf("PendingJobs after the ack = %d, %v; want 0, nil", pending, err)
	}
	time.Sleep(2 * time.Millisecond)
	after, err := client.ClaimJobsGroup(ctx, "provider-ingestion", group, "runner-c", time.Millisecond, 10)
	if err != nil {
		t.Fatalf("ClaimJobsGroup after the ack: %v", err)
	}
	if len(after) != 0 {
		t.Errorf("claimed %v after acknowledging everything, want nothing", after)
	}

	if _, err := client.AckJobs(ctx, "provider-ingestion", group, ResultHandled); err != nil {
		t.Errorf("AckJobs with no ids: %v, want a no-op", err)
	}
	if _, err := client.AckJobs(ctx, "Unsafe:Pipeline", group, ResultHandled, JobResult{EntryID: "1-1"}); err == nil {
		t.Error("AckJobs accepted an unsafe pipeline")
	}
}

// TestTheDiscardedCountOutlivesTheClient is the record's half: one step must acknowledge the
// entry, count it, and answer a repeat of the same entry without counting it again, because the
// next client reads what this one wrote and a crash between an ack and a count would otherwise
// lose the discard.
func TestTheDiscardedCountOutlivesTheClient(t *testing.T) {
	const address = "127.0.0.1:6379"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	keys, err := NewKeys("jobstest"+strconv.FormatInt(time.Now().UnixNano(), 36), "test")
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	stream, err := keys.Jobs("provider-ingestion")
	if err != nil {
		t.Fatalf("Jobs: %v", err)
	}
	group, err := keys.JobsGroup("provider-ingestion")
	if err != nil {
		t.Fatalf("JobsGroup: %v", err)
	}
	discarded, err := keys.JobsDiscarded("provider-ingestion")
	if err != nil {
		t.Fatalf("JobsDiscarded: %v", err)
	}

	first, err := Open(ctx, Config{Address: address, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Skipf("redis at %s is unavailable: %v", address, err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		results, _ := keys.JobsResults("provider-ingestion")
		_ = first.rdb.Del(cleanup, stream, discarded, results).Err()
		_ = first.Close()
	}()

	if err := first.EnsureJobsGroup(ctx, "provider-ingestion", group); err != nil {
		t.Fatalf("EnsureJobsGroup: %v", err)
	}
	if err := first.rdb.XAdd(ctx, &goredis.XAddArgs{
		Stream: stream,
		Values: map[string]any{"payload": `{"record_id":"1"}`},
	}).Err(); err != nil {
		t.Fatalf("XAdd: %v", err)
	}
	read, err := first.ReadJobsGroup(ctx, "provider-ingestion", group, "runner-a", ">", 10, -1)
	if err != nil {
		t.Fatalf("ReadJobsGroup: %v", err)
	}
	if len(read) != 1 {
		t.Fatalf("read %d entries, want the one published", len(read))
	}

	count, err := first.DiscardJobs(ctx, "provider-ingestion", group, JobResult{EntryID: read[0].ID}, "entry has no payload field")
	if err != nil {
		t.Fatalf("DiscardJobs: %v", err)
	}
	if count != 1 {
		t.Fatalf("DiscardJobs returned %d, want 1", count)
	}
	// The same entry again is the crash between the ack and the count, replayed: it counts once.
	count, err = first.DiscardJobs(ctx, "provider-ingestion", group, JobResult{EntryID: read[0].ID}, "entry has no payload field")
	if err != nil {
		t.Fatalf("DiscardJobs for the already acknowledged entry: %v", err)
	}
	if count != 1 {
		t.Errorf("DiscardJobs returned %d for an acknowledged entry, want the recorded 1", count)
	}
	more, err := first.ReadJobsGroup(ctx, "provider-ingestion", group, "runner-a", ">", 10, -1)
	if err != nil {
		t.Fatalf("ReadJobsGroup after the discard: %v", err)
	}
	if len(more) != 0 {
		t.Errorf("read %v after acknowledging the entry, want nothing", more)
	}

	second, err := Open(ctx, Config{Address: address, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Fatalf("Open after the restart: %v", err)
	}
	defer second.Close()
	if got, err := second.DiscardedJobs(ctx, "provider-ingestion"); err != nil || got != 1 {
		t.Errorf("DiscardedJobs after the restart = %d, %v; want the recorded 1", got, err)
	}
}

// TestTheHandledCountOutlivesTheClient is the handled count's record: one step acknowledges
// the entry and counts it, a repeat of the acknowledged entry reads the same total, and the
// next client reads what this one wrote, so a crash between the ack and a per-run increment
// cannot lose it.
func TestTheHandledCountOutlivesTheClient(t *testing.T) {
	const address = "127.0.0.1:6379"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	keys, err := NewKeys("jobstest"+strconv.FormatInt(time.Now().UnixNano(), 36), "test")
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	stream, err := keys.Jobs("provider-ingestion")
	if err != nil {
		t.Fatalf("Jobs: %v", err)
	}
	group, err := keys.JobsGroup("provider-ingestion")
	if err != nil {
		t.Fatalf("JobsGroup: %v", err)
	}
	handled, err := keys.JobsHandled("provider-ingestion")
	if err != nil {
		t.Fatalf("JobsHandled: %v", err)
	}

	first, err := Open(ctx, Config{Address: address, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Skipf("redis at %s is unavailable: %v", address, err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		results, _ := keys.JobsResults("provider-ingestion")
		_ = first.rdb.Del(cleanup, stream, handled, results).Err()
		_ = first.Close()
	}()

	if err := first.EnsureJobsGroup(ctx, "provider-ingestion", group); err != nil {
		t.Fatalf("EnsureJobsGroup: %v", err)
	}
	if err := first.rdb.XAdd(ctx, &goredis.XAddArgs{
		Stream: stream,
		Values: map[string]any{"payload": `{"record_id":"1"}`},
	}).Err(); err != nil {
		t.Fatalf("XAdd: %v", err)
	}
	read, err := first.ReadJobsGroup(ctx, "provider-ingestion", group, "runner-a", ">", 10, -1)
	if err != nil {
		t.Fatalf("ReadJobsGroup: %v", err)
	}
	if len(read) != 1 {
		t.Fatalf("read %d entries, want the one published", len(read))
	}

	count, err := first.AckJobs(ctx, "provider-ingestion", group, ResultHandled, JobResult{EntryID: read[0].ID})
	if err != nil {
		t.Fatalf("AckJobs: %v", err)
	}
	if count != 1 {
		t.Fatalf("AckJobs returned %d, want 1", count)
	}
	// The same entry again is the crash between the ack and the count, replayed: it counts once.
	count, err = first.AckJobs(ctx, "provider-ingestion", group, ResultHandled, JobResult{EntryID: read[0].ID})
	if err != nil {
		t.Fatalf("AckJobs for the already acknowledged entry: %v", err)
	}
	if count != 1 {
		t.Errorf("AckJobs returned %d for an acknowledged entry, want the recorded 1", count)
	}

	second, err := Open(ctx, Config{Address: address, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Fatalf("Open after the restart: %v", err)
	}
	defer second.Close()
	if got, err := second.HandledJobs(ctx, "provider-ingestion"); err != nil || got != 1 {
		t.Errorf("HandledJobs after the restart = %d, %v; want the recorded 1", got, err)
	}
}

// TestAWrongTypeCountDoesNotAcknowledgeTheEntry is the failure the one step must not leave
// half-done: a count key an operator overwrote with another type rejects the whole script,
// so the entry stays pending instead of being acknowledged uncounted.
func TestAWrongTypeCountDoesNotAcknowledgeTheEntry(t *testing.T) {
	const address = "127.0.0.1:6379"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	keys, err := NewKeys("jobstest"+strconv.FormatInt(time.Now().UnixNano(), 36), "test")
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	stream, err := keys.Jobs("provider-ingestion")
	if err != nil {
		t.Fatalf("Jobs: %v", err)
	}
	group, err := keys.JobsGroup("provider-ingestion")
	if err != nil {
		t.Fatalf("JobsGroup: %v", err)
	}
	discarded, err := keys.JobsDiscarded("provider-ingestion")
	if err != nil {
		t.Fatalf("JobsDiscarded: %v", err)
	}

	client, err := Open(ctx, Config{Address: address, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Skipf("redis at %s is unavailable: %v", address, err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = client.rdb.Del(cleanup, stream, discarded).Err()
		_ = client.Close()
	}()

	if err := client.EnsureJobsGroup(ctx, "provider-ingestion", group); err != nil {
		t.Fatalf("EnsureJobsGroup: %v", err)
	}
	if err := client.rdb.XAdd(ctx, &goredis.XAddArgs{
		Stream: stream,
		Values: map[string]any{"payload": `{"record_id":"1"}`},
	}).Err(); err != nil {
		t.Fatalf("XAdd: %v", err)
	}
	read, err := client.ReadJobsGroup(ctx, "provider-ingestion", group, "runner-a", ">", 10, -1)
	if err != nil {
		t.Fatalf("ReadJobsGroup: %v", err)
	}
	if len(read) != 1 {
		t.Fatalf("read %d entries, want the one published", len(read))
	}

	if err := client.rdb.HSet(ctx, discarded, "count", "1").Err(); err != nil {
		t.Fatalf("HSet: %v", err)
	}
	if _, err := client.DiscardJobs(ctx, "provider-ingestion", group, JobResult{EntryID: read[0].ID}, "entry has no payload field"); err == nil {
		t.Fatal("DiscardJobs accepted a count key of another type")
	}
	pending, err := client.ReadJobsGroup(ctx, "provider-ingestion", group, "runner-a", "0", 10, -1)
	if err != nil {
		t.Fatalf("ReadJobsGroup for the pending entry: %v", err)
	}
	if len(pending) != 1 || pending[0].ID != read[0].ID {
		t.Errorf("pending = %v, want the entry the failed step left unacknowledged", pending)
	}
}

func TestParsePersistenceReadsTheGuardFields(t *testing.T) {
	persistence := ParsePersistence(
		"# Persistence\r\nloading:0\r\nrdb_changes_since_last_save:12\r\n"+
			"aof_enabled:1\r\n"+
			"aof_last_write_status:ok\r\n"+
			"rdb_last_save_time:1764800000\r\n",
		"# Memory\r\nused_memory:1048576\r\nmaxmemory:0\r\nmaxmemory_policy:noeviction\r\n",
	)
	if !persistence.AOFEnabled {
		t.Error("aof_enabled:1 read as off")
	}
	if persistence.MaxMemoryPolicy != "noeviction" {
		t.Errorf("maxmemory_policy = %q, want noeviction", persistence.MaxMemoryPolicy)
	}

	// A server that answers without the field is refused rather than assumed durable.
	empty := ParsePersistence("", "")
	if empty.AOFEnabled {
		t.Error("an answer without aof_enabled read as AOF on")
	}
}

func TestPersistenceRequiresAOFAndANonEvictingPolicy(t *testing.T) {
	cases := []struct {
		name        string
		persistence Persistence
		want        string
	}{
		{"AOF on, no eviction", Persistence{AOFEnabled: true, MaxMemoryPolicy: "noeviction"}, ""},
		{"AOF off", Persistence{AOFEnabled: false, MaxMemoryPolicy: "noeviction"}, "aof_enabled:0"},
		{"allkeys eviction", Persistence{AOFEnabled: true, MaxMemoryPolicy: "allkeys-lru"}, "maxmemory_policy"},
		{"volatile eviction", Persistence{AOFEnabled: true, MaxMemoryPolicy: "volatile-lru"}, "maxmemory_policy"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.persistence.RequireForJobs()
			if tc.want == "" {
				if err != nil {
					t.Fatalf("RequireForJobs: %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("RequireForJobs = %v, want an error naming %q", err, tc.want)
			}
			if !strings.Contains(err.Error(), "docs/adr/0015") {
				t.Errorf("error %q does not point at the decision", err)
			}
		})
	}
}

// TestDeadLetterMovesOnlyAnEntryThatUsedItsAttempts is the store's half of the attempt limit: the
// attempt count is read where the copy is made, so an entry with attempts left stays pending, the
// one that has used them is copied with its payload and acknowledged in one script, and a repeat
// finds nothing to move. A skipped test means no Redis is reachable.
func TestDeadLetterMovesOnlyAnEntryThatUsedItsAttempts(t *testing.T) {
	const address = "127.0.0.1:6379"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	keys, err := NewKeys("deadletter"+strconv.FormatInt(time.Now().UnixNano(), 36), "test")
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	const pipeline = "provider-ingestion"
	stream, err := keys.Jobs(pipeline)
	if err != nil {
		t.Fatalf("Jobs: %v", err)
	}
	dead, err := keys.JobsDead(pipeline)
	if err != nil {
		t.Fatalf("JobsDead: %v", err)
	}
	group, err := keys.JobsGroup(pipeline)
	if err != nil {
		t.Fatalf("JobsGroup: %v", err)
	}

	client, err := Open(ctx, Config{Address: address, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Skipf("redis at %s is unavailable: %v", address, err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		results, _ := keys.JobsResults(pipeline)
		lettered, _ := keys.JobsDeadLettered(pipeline)
		_ = client.rdb.Del(cleanup, stream, dead, results, lettered).Err()
		_ = client.Close()
	}()

	if err := client.EnsureJobsGroup(ctx, pipeline, group); err != nil {
		t.Fatalf("EnsureJobsGroup: %v", err)
	}
	if n, err := client.DeadLetteredJobs(ctx, pipeline); err != nil || n != 0 {
		t.Fatalf("DeadLetteredJobs before any move = %d, %v; want 0 for a stream that does not exist", n, err)
	}
	const payload = `{"record_id":"7"}`
	added, err := client.rdb.XAdd(ctx, &goredis.XAddArgs{Stream: stream, Values: map[string]any{"payload": payload}}).Result()
	if err != nil {
		t.Fatalf("XAdd: %v", err)
	}

	read, err := client.ReadJobsGroup(ctx, pipeline, group, "runner-a", ">", 10, -1)
	if err != nil || len(read) != 1 || read[0].ID != added {
		t.Fatalf("ReadJobsGroup = %v, %v; want the one entry", read, err)
	}

	moved, err := client.DeadLetterJob(ctx, pipeline, group, JobResult{EntryID: added}, 2, "first attempt failed", "handler", payload)
	if err != nil {
		t.Fatalf("DeadLetterJob with an attempt left: %v", err)
	}
	if moved {
		t.Fatal("an entry delivered once was dead-lettered under a limit of 2")
	}
	if got := pendingCount(t, client, stream, group); got != 1 {
		t.Fatalf("pending after the first attempt = %d, want 1 (left for the next claim)", got)
	}

	time.Sleep(2 * time.Millisecond)
	if _, err := client.ClaimJobsGroup(ctx, pipeline, group, "runner-b", time.Millisecond, 10); err != nil {
		t.Fatalf("ClaimJobsGroup: %v", err)
	}
	moved, err = client.DeadLetterJob(ctx, pipeline, group, JobResult{EntryID: added}, 2, "second attempt failed", "handler", payload)
	if err != nil {
		t.Fatalf("DeadLetterJob after the limit: %v", err)
	}
	if !moved {
		t.Fatal("an entry delivered twice was not dead-lettered under a limit of 2")
	}
	if got := pendingCount(t, client, stream, group); got != 0 {
		t.Errorf("pending after dead-lettering = %d, want 0", got)
	}

	if n, err := client.DeadLetteredJobs(ctx, pipeline); err != nil || n != 1 {
		t.Errorf("DeadLetteredJobs after the move = %d, %v; want 1", n, err)
	}

	entries, err := client.rdb.XRange(ctx, dead, "-", "+").Result()
	if err != nil {
		t.Fatalf("XRange dead stream: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("dead-letter stream holds %d entries, want 1", len(entries))
	}
	fields := entries[0].Values
	if fields["payload"] != payload || fields["source_id"] != added || fields["attempts"] != "2" || fields["reason"] != "second attempt failed" {
		t.Errorf("dead-letter entry = %v, want the payload, the source id, attempts 2 and the reason", fields)
	}

	again, err := client.DeadLetterJob(ctx, pipeline, group, JobResult{EntryID: added}, 2, "again", "handler", payload)
	if err != nil {
		t.Fatalf("DeadLetterJob on a dead-lettered entry: %v", err)
	}
	if again {
		t.Error("a dead-lettered entry was copied twice")
	}
	if n, _ := client.rdb.XLen(ctx, dead).Result(); n != 1 {
		t.Errorf("dead-letter stream holds %d entries after a repeat, want 1", n)
	}

	if _, err := client.DeadLetterJob(ctx, pipeline, group, JobResult{EntryID: added}, 0, "no limit", "handler", payload); err == nil {
		t.Error("DeadLetterJob accepted a zero limit; a zero limit means no dead-lettering and must not reach the store")
	}
}

// TestDeadLetterRetryAfterALostReplyCopiesNothingTwice covers the runner losing the reply to a
// dead-letter that the script had already committed: the retry must find the entry acknowledged,
// copy nothing, and leave one copy and one count.
func TestDeadLetterRetryAfterALostReplyCopiesNothingTwice(t *testing.T) {
	const address = "127.0.0.1:6379"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	keys, err := NewKeys("lostreply"+strconv.FormatInt(time.Now().UnixNano(), 36), "test")
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	const pipeline = "provider-ingestion"
	stream, err := keys.Jobs(pipeline)
	if err != nil {
		t.Fatalf("Jobs: %v", err)
	}
	dead, err := keys.JobsDead(pipeline)
	if err != nil {
		t.Fatalf("JobsDead: %v", err)
	}
	group, err := keys.JobsGroup(pipeline)
	if err != nil {
		t.Fatalf("JobsGroup: %v", err)
	}

	client, err := Open(ctx, Config{Address: address, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Skipf("redis at %s is unavailable: %v", address, err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		results, _ := keys.JobsResults(pipeline)
		lettered, _ := keys.JobsDeadLettered(pipeline)
		_ = client.rdb.Del(cleanup, stream, dead, results, lettered).Err()
		_ = client.Close()
	}()

	if err := client.EnsureJobsGroup(ctx, pipeline, group); err != nil {
		t.Fatalf("EnsureJobsGroup: %v", err)
	}
	const payload = `{"record_id":"11"}`
	added, err := client.rdb.XAdd(ctx, &goredis.XAddArgs{Stream: stream, Values: map[string]any{"payload": payload}}).Result()
	if err != nil {
		t.Fatalf("XAdd: %v", err)
	}
	if _, err := client.ReadJobsGroup(ctx, pipeline, group, "runner-a", ">", 10, -1); err != nil {
		t.Fatalf("ReadJobsGroup: %v", err)
	}

	// The script commits the move; the reply is then treated as lost, so the caller retries.
	if moved, err := client.DeadLetterJob(ctx, pipeline, group, JobResult{EntryID: added}, 1, "attempts used", "handler", payload); err != nil || !moved {
		t.Fatalf("first DeadLetterJob = %v, %v; want the entry moved", moved, err)
	}
	moved, err := client.DeadLetterJob(ctx, pipeline, group, JobResult{EntryID: added}, 1, "attempts used", "handler", payload)
	if err != nil {
		t.Fatalf("retry after a lost reply: %v", err)
	}
	if moved {
		t.Error("the retry after a lost reply copied the entry a second time")
	}
	if n, _ := client.rdb.XLen(ctx, dead).Result(); n != 1 {
		t.Errorf("dead-letter stream holds %d entries after the retry, want 1", n)
	}
	if n, err := client.DeadLetteredJobs(ctx, pipeline); err != nil || n != 1 {
		t.Errorf("DeadLetteredJobs after the retry = %d, %v; want 1", n, err)
	}
	if got := pendingCount(t, client, stream, group); got != 0 {
		t.Errorf("pending after the retry = %d, want 0", got)
	}
	results, err := keys.JobsResults(pipeline)
	if err != nil {
		t.Fatalf("JobsResults: %v", err)
	}
	if n := client.rdb.XLen(ctx, results).Val(); n != 1 {
		t.Errorf("results stream holds %d entries after the retry, want 1", n)
	}
}

// pendingCount is how many entries the group still holds unacknowledged.
func pendingCount(t *testing.T, client *Client, stream, group string) int64 {
	t.Helper()
	summary, err := client.rdb.XPending(context.Background(), stream, group).Result()
	if err != nil {
		t.Fatalf("XPending: %v", err)
	}
	return summary.Count
}

// TestDeadLetteredCountSurvivesATrimOfTheStream is the reason the count is its own key: an
// operator who trims the dead-letter stream once its entries are dealt with must not lower the
// lifetime total, which Prometheus would read as a counter reset. The backlog is the stream's own
// length, and it does fall.
func TestDeadLetteredCountSurvivesATrimOfTheStream(t *testing.T) {
	const address = "127.0.0.1:6379"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	keys, err := NewKeys("deadcount"+strconv.FormatInt(time.Now().UnixNano(), 36), "test")
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	const pipeline = "provider-ingestion"
	group, err := keys.JobsGroup(pipeline)
	if err != nil {
		t.Fatalf("JobsGroup: %v", err)
	}
	stream, dead, lettered := mustDeadKeys(t, keys, pipeline)

	client, err := Open(ctx, Config{Address: address, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Skipf("redis at %s is unavailable: %v", address, err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		results, _ := keys.JobsResults(pipeline)
		_ = client.rdb.Del(cleanup, stream, dead, lettered, results).Err()
		_ = client.Close()
	}()
	if err := client.EnsureJobsGroup(ctx, pipeline, group); err != nil {
		t.Fatalf("EnsureJobsGroup: %v", err)
	}

	deadLetterOne(t, client, pipeline, group, "first")
	deadLetterOne(t, client, pipeline, group, "second")
	if got := mustCount(t, client, pipeline, "before the trim"); got != 2 {
		t.Fatalf("DeadLetteredJobs before the trim = %d, want 2", got)
	}

	if err := client.rdb.XTrimMaxLen(ctx, dead, 0).Err(); err != nil {
		t.Fatalf("XTrimMaxLen: %v", err)
	}
	if got := mustCount(t, client, pipeline, "after the trim"); got != 2 {
		t.Errorf("DeadLetteredJobs after the trim = %d, want 2: a trim must not lower the lifetime total", got)
	}
	if backlog, err := client.DeadLetterBacklog(ctx, pipeline); err != nil || backlog != 0 {
		t.Errorf("DeadLetterBacklog after the trim = %d, %v; want 0", backlog, err)
	}

	deadLetterOne(t, client, pipeline, group, "third")
	if got := mustCount(t, client, pipeline, "after a move past the trim"); got != 3 {
		t.Errorf("DeadLetteredJobs after a move past the trim = %d, want 3", got)
	}
	if backlog, err := client.DeadLetterBacklog(ctx, pipeline); err != nil || backlog != 1 {
		t.Errorf("DeadLetterBacklog after a move past the trim = %d, %v; want 1", backlog, err)
	}
}

// TestDeadLetteredCountIsSeededFromAStreamThatPredatesIt covers a deployment that dead-lettered
// before the count existed: its entries are in the stream alone. The first read or move takes the
// count from the stream, and an operator's wrong-typed key is refused rather than replaced.
func TestDeadLetteredCountIsSeededFromAStreamThatPredatesIt(t *testing.T) {
	const address = "127.0.0.1:6379"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	keys, err := NewKeys("deadseed"+strconv.FormatInt(time.Now().UnixNano(), 36), "test")
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	const pipeline = "provider-ingestion"
	group, err := keys.JobsGroup(pipeline)
	if err != nil {
		t.Fatalf("JobsGroup: %v", err)
	}
	stream, dead, lettered := mustDeadKeys(t, keys, pipeline)

	client, err := Open(ctx, Config{Address: address, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Skipf("redis at %s is unavailable: %v", address, err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		results, _ := keys.JobsResults(pipeline)
		_ = client.rdb.Del(cleanup, stream, dead, lettered, results).Err()
		_ = client.Close()
	}()
	if err := client.EnsureJobsGroup(ctx, pipeline, group); err != nil {
		t.Fatalf("EnsureJobsGroup: %v", err)
	}

	for i := 0; i < 3; i++ {
		if _, err := client.rdb.XAdd(ctx, &goredis.XAddArgs{Stream: dead, Values: map[string]any{"payload": "{}"}}).Result(); err != nil {
			t.Fatalf("XAdd to the dead-letter stream: %v", err)
		}
	}
	if got := mustCount(t, client, pipeline, "seeded from the stream"); got != 3 {
		t.Fatalf("DeadLetteredJobs over a pre-existing stream = %d, want 3 from its length", got)
	}

	deadLetterOne(t, client, pipeline, group, "fourth")
	if got := mustCount(t, client, pipeline, "after a move on a seeded count"); got != 4 {
		t.Errorf("DeadLetteredJobs after a move = %d, want 4", got)
	}

	if err := client.rdb.Del(ctx, lettered).Err(); err != nil {
		t.Fatalf("Del: %v", err)
	}
	if err := client.rdb.LPush(ctx, lettered, "x").Err(); err != nil {
		t.Fatalf("LPush: %v", err)
	}
	if _, err := client.DeadLetteredJobs(ctx, pipeline); err == nil {
		t.Error("DeadLetteredJobs read a count key that holds a list; it must refuse it, not replace it")
	}
}

// mustDeadKeys names the three keys the dead-letter tests create and clean up.
func mustDeadKeys(t *testing.T, keys Keys, pipeline string) (stream, dead, lettered string) {
	t.Helper()
	var err error
	if stream, err = keys.Jobs(pipeline); err != nil {
		t.Fatalf("Jobs: %v", err)
	}
	if dead, err = keys.JobsDead(pipeline); err != nil {
		t.Fatalf("JobsDead: %v", err)
	}
	if lettered, err = keys.JobsDeadLettered(pipeline); err != nil {
		t.Fatalf("JobsDeadLettered: %v", err)
	}
	return stream, dead, lettered
}

// deadLetterOne adds one entry, delivers it once and dead-letters it under a limit of one.
func deadLetterOne(t *testing.T, client *Client, pipeline, group, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stream, err := client.keys.Jobs(pipeline)
	if err != nil {
		t.Fatalf("Jobs: %v", err)
	}
	added, err := client.rdb.XAdd(ctx, &goredis.XAddArgs{Stream: stream, Values: map[string]any{"payload": name}}).Result()
	if err != nil {
		t.Fatalf("XAdd: %v", err)
	}
	if _, err := client.ReadJobsGroup(ctx, pipeline, group, "runner-"+name, ">", 10, -1); err != nil {
		t.Fatalf("ReadJobsGroup: %v", err)
	}
	moved, err := client.DeadLetterJob(ctx, pipeline, group, JobResult{EntryID: added}, 1, name, "handler", name)
	if err != nil || !moved {
		t.Fatalf("DeadLetterJob(%s) = %v, %v; want moved", name, moved, err)
	}
}

// mustCount reads the lifetime dead-letter count and fails the test on an error.
func mustCount(t *testing.T, client *Client, pipeline, when string) int {
	t.Helper()
	n, err := client.DeadLetteredJobs(context.Background(), pipeline)
	if err != nil {
		t.Fatalf("DeadLetteredJobs %s: %v", when, err)
	}
	return n
}

// TestAckedEntriesLeaveTheStream is the retention step: an entry leaves the job stream in the same
// step as its acknowledgement, whichever way it was acknowledged. The unacknowledged entry stays,
// a repeat acknowledgement counts nothing new, and the dead-letter copy keeps its payload.
func TestAckedEntriesLeaveTheStream(t *testing.T) {
	const address = "127.0.0.1:6379"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	keys, err := NewKeys("jobstest"+strconv.FormatInt(time.Now().UnixNano(), 36), "test")
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	const pipeline = "provider-ingestion"
	stream, dead, lettered := mustDeadKeys(t, keys, pipeline)
	group, err := keys.JobsGroup(pipeline)
	if err != nil {
		t.Fatalf("JobsGroup: %v", err)
	}
	handled, err := keys.JobsHandled(pipeline)
	if err != nil {
		t.Fatalf("JobsHandled: %v", err)
	}
	discarded, err := keys.JobsDiscarded(pipeline)
	if err != nil {
		t.Fatalf("JobsDiscarded: %v", err)
	}

	client, err := Open(ctx, Config{Address: address, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Skipf("redis at %s is unavailable: %v", address, err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		results, _ := keys.JobsResults(pipeline)
		_ = client.rdb.Del(cleanup, stream, dead, lettered, handled, discarded, results).Err()
		_ = client.Close()
	}()

	if err := client.EnsureJobsGroup(ctx, pipeline, group); err != nil {
		t.Fatalf("EnsureJobsGroup: %v", err)
	}
	ids := map[string]string{}
	for _, name := range []string{"handled", "discarded", "dead", "pending"} {
		id, err := client.rdb.XAdd(ctx, &goredis.XAddArgs{Stream: stream, Values: map[string]any{"payload": name}}).Result()
		if err != nil {
			t.Fatalf("XAdd %s: %v", name, err)
		}
		ids[name] = id
	}
	if _, err := client.ReadJobsGroup(ctx, pipeline, group, "runner-a", ">", 10, -1); err != nil {
		t.Fatalf("ReadJobsGroup: %v", err)
	}

	if n, err := client.AckJobs(ctx, pipeline, group, ResultHandled, JobResult{EntryID: ids["handled"]}); err != nil || n != 1 {
		t.Fatalf("AckJobs = %d, %v; want 1", n, err)
	}
	if n, err := client.DiscardJobs(ctx, pipeline, group, JobResult{EntryID: ids["discarded"]}, "entry has no payload field"); err != nil || n != 1 {
		t.Fatalf("DiscardJobs = %d, %v; want 1", n, err)
	}
	if moved, err := client.DeadLetterJob(ctx, pipeline, group, JobResult{EntryID: ids["dead"]}, 1, "dead", "handler", "dead"); err != nil || !moved {
		t.Fatalf("DeadLetterJob = %v, %v; want moved", moved, err)
	}

	if got := client.rdb.XLen(ctx, stream).Val(); got != 1 {
		t.Errorf("job stream holds %d entries, want only the pending one", got)
	}
	if got := pendingCount(t, client, stream, group); got != 1 {
		t.Errorf("pending = %d, want the unacknowledged entry", got)
	}
	if got := client.rdb.XLen(ctx, dead).Val(); got != 1 {
		t.Errorf("dead-letter stream holds %d entries, want the one copy", got)
	}
	copied, err := client.rdb.XRange(ctx, dead, "-", "+").Result()
	if err != nil || len(copied) != 1 || copied[0].Values["payload"] != "dead" {
		t.Errorf("dead-letter copy = %v, %v; want the payload kept", copied, err)
	}

	if n, err := client.AckJobs(ctx, pipeline, group, ResultHandled, JobResult{EntryID: ids["handled"]}); err != nil || n != 1 {
		t.Errorf("repeat AckJobs = %d, %v; want the recorded 1", n, err)
	}
	if got := client.rdb.XLen(ctx, stream).Val(); got != 1 {
		t.Errorf("job stream holds %d entries after a repeat ack, want 1", got)
	}
	results, err := keys.JobsResults(pipeline)
	if err != nil {
		t.Fatalf("JobsResults: %v", err)
	}
	if got := client.rdb.XLen(ctx, results).Val(); got != 3 {
		t.Errorf("results stream holds %d entries, want one for each completed entry", got)
	}
}

// TestCompletedEntriesAppendOneResultEach is the results stream's half of completion: an ack, a
// discard and a dead-letter each append one result in the same step, with the identifiers the
// producer joins on and the outcome the consumer decided. A repeat after a lost reply appends
// nothing, so a completed entry has exactly one result.
func TestCompletedEntriesAppendOneResultEach(t *testing.T) {
	client, pipeline, group := openDeadTest(t)
	ctx := context.Background()
	stream, _, _ := mustDeadKeys(t, client.keys, pipeline)
	results, err := client.keys.JobsResults(pipeline)
	if err != nil {
		t.Fatalf("JobsResults: %v", err)
	}
	ids := map[string]string{}
	for _, name := range []string{"handled", "discarded", "dead"} {
		id, err := client.rdb.XAdd(ctx, &goredis.XAddArgs{Stream: stream, Values: map[string]any{"payload": name}}).Result()
		if err != nil {
			t.Fatalf("XAdd %s: %v", name, err)
		}
		ids[name] = id
	}
	if _, err := client.ReadJobsGroup(ctx, pipeline, group, "runner-a", ">", 10, -1); err != nil {
		t.Fatalf("ReadJobsGroup: %v", err)
	}

	if n, err := client.AckJobs(ctx, pipeline, group, ResultHandled, JobResult{EntryID: ids["handled"], JobID: "job-h", IdempotencyKey: "key-h"}); err != nil || n != 1 {
		t.Fatalf("AckJobs = %d, %v; want 1", n, err)
	}
	if n, err := client.DiscardJobs(ctx, pipeline, group, JobResult{EntryID: ids["discarded"], JobID: "job-d", IdempotencyKey: "key-d"}, "payload refused: id missing"); err != nil || n != 1 {
		t.Fatalf("DiscardJobs = %d, %v; want 1", n, err)
	}
	if moved, err := client.DeadLetterJob(ctx, pipeline, group, JobResult{EntryID: ids["dead"], JobID: "job-l", IdempotencyKey: "key-l"}, 1, "handler boom", "handler", "dead"); err != nil || !moved {
		t.Fatalf("DeadLetterJob = %v, %v; want moved", moved, err)
	}

	entries, err := client.rdb.XRange(ctx, results, "-", "+").Result()
	if err != nil {
		t.Fatalf("XRange results: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("results stream holds %d entries, want 3", len(entries))
	}
	byJob := map[string]map[string]any{}
	for _, entry := range entries {
		byJob[fmt.Sprint(entry.Values["job_id"])] = entry.Values
	}
	want := map[string]map[string]string{
		"job-h": {"outcome": ResultHandled, "idempotency_key": "key-h", "attempts": "1", "reason": ""},
		"job-d": {"outcome": ResultDiscarded, "idempotency_key": "key-d", "attempts": "1", "reason": "payload refused: id missing"},
		"job-l": {"outcome": ResultDeadLettered, "idempotency_key": "key-l", "attempts": "1", "reason": "handler boom"},
	}
	for jobID, fields := range want {
		got, ok := byJob[jobID]
		if !ok {
			t.Errorf("no result for %s", jobID)
			continue
		}
		for name, value := range fields {
			if fmt.Sprint(got[name]) != value {
				t.Errorf("result %s field %s = %v, want %q", jobID, name, got[name], value)
			}
		}
		finished, err := strconv.ParseInt(fmt.Sprint(got["finished_at"]), 10, 64)
		if err != nil || finished <= 0 {
			t.Errorf("result %s finished_at = %v, want unix seconds", jobID, got["finished_at"])
		}
	}

	// A repeat after a lost reply finds the entry acknowledged or gone and appends nothing.
	if _, err := client.AckJobs(ctx, pipeline, group, ResultHandled, JobResult{EntryID: ids["handled"], JobID: "job-h", IdempotencyKey: "key-h"}); err != nil {
		t.Fatalf("repeat AckJobs: %v", err)
	}
	if moved, err := client.DeadLetterJob(ctx, pipeline, group, JobResult{EntryID: ids["dead"], JobID: "job-l", IdempotencyKey: "key-l"}, 1, "again", "handler", "dead"); err != nil || moved {
		t.Fatalf("repeat DeadLetterJob = %v, %v; want nothing moved", moved, err)
	}
	if n, err := client.rdb.XLen(ctx, results).Result(); err != nil || n != 3 {
		t.Errorf("results stream holds %d entries after repeats (err %v), want 3", n, err)
	}
}

// TestAWrongTypeResultsKeyDoesNotCompleteTheEntry keeps the promise the count key has: a results
// key an operator overwrote rejects the whole step, so neither the acknowledgement nor the
// dead-letter happens and the entry stays pending.
func TestAWrongTypeResultsKeyDoesNotCompleteTheEntry(t *testing.T) {
	client, pipeline, group := openDeadTest(t)
	ctx := context.Background()
	stream, dead, _ := mustDeadKeys(t, client.keys, pipeline)
	results, err := client.keys.JobsResults(pipeline)
	if err != nil {
		t.Fatalf("JobsResults: %v", err)
	}
	added, err := client.rdb.XAdd(ctx, &goredis.XAddArgs{Stream: stream, Values: map[string]any{"payload": "job"}}).Result()
	if err != nil {
		t.Fatalf("XAdd: %v", err)
	}
	if _, err := client.ReadJobsGroup(ctx, pipeline, group, "runner-a", ">", 10, -1); err != nil {
		t.Fatalf("ReadJobsGroup: %v", err)
	}
	if err := client.rdb.HSet(ctx, results, "k", "v").Err(); err != nil {
		t.Fatalf("HSet results: %v", err)
	}
	if _, err := client.AckJobs(ctx, pipeline, group, ResultHandled, JobResult{EntryID: added}); err == nil {
		t.Error("AckJobs accepted a results key of another type")
	}
	if moved, err := client.DeadLetterJob(ctx, pipeline, group, JobResult{EntryID: added}, 1, "dead", "handler", "job"); err == nil || moved {
		t.Errorf("DeadLetterJob with a wrong-typed results key = %v, %v; want an error and no move", moved, err)
	}
	pending, err := client.ReadJobsGroup(ctx, pipeline, group, "runner-a", "0", 10, -1)
	if err != nil || len(pending) != 1 || pending[0].ID != added {
		t.Errorf("pending = %v, %v; want the entry left unacknowledged", pending, err)
	}
	if n := client.rdb.XLen(ctx, dead).Val(); n != 0 {
		t.Errorf("dead-letter stream holds %d entries, want none", n)
	}
}

// openDeadTest opens a client on a fresh namespace for one pipeline, skipping when Redis is not
// there, and removes every key it wrote when the test ends.
func openDeadTest(t *testing.T) (*Client, string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	keys, err := NewKeys("deadtest"+strconv.FormatInt(time.Now().UnixNano(), 36), "test")
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	const pipeline = "provider-ingestion"
	group, err := keys.JobsGroup(pipeline)
	if err != nil {
		t.Fatalf("JobsGroup: %v", err)
	}
	client, err := Open(ctx, Config{Address: "127.0.0.1:6379", DialTimeout: time.Second}, keys)
	if err != nil {
		t.Skipf("redis at 127.0.0.1:6379 is unavailable: %v", err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		stream, dead, lettered := mustDeadKeys(t, keys, pipeline)
		handled, _ := keys.JobsHandled(pipeline)
		discarded, _ := keys.JobsDiscarded(pipeline)
		results, _ := keys.JobsResults(pipeline)
		_ = client.rdb.Del(cleanup, stream, dead, lettered, handled, discarded, results).Err()
		_ = client.Close()
	})
	if err := client.EnsureJobsGroup(ctx, pipeline, group); err != nil {
		t.Fatalf("EnsureJobsGroup: %v", err)
	}
	return client, pipeline, group
}

// onlyDeadID is the id of the one entry in the dead-letter stream, failing the test when there is not
// exactly one.
func onlyDeadID(t *testing.T, client *Client, dead string) string {
	t.Helper()
	entries, err := client.rdb.XRange(context.Background(), dead, "-", "+").Result()
	if err != nil || len(entries) != 1 {
		t.Fatalf("dead-letter stream holds %d entries (err %v), want exactly one", len(entries), err)
	}
	return entries[0].ID
}

// TestRequeueMovesTheStoredPayloadBackAndKeepsTheCount checks the requeue against Redis: the payload
// returns to the job stream as stored, the dead entry is gone, the lifetime count is unchanged, and a
// second requeue of the same entry moves nothing.
func TestRequeueMovesTheStoredPayloadBackAndKeepsTheCount(t *testing.T) {
	client, pipeline, group := openDeadTest(t)
	ctx := context.Background()
	stream, dead, _ := mustDeadKeys(t, client.keys, pipeline)
	deadLetterOne(t, client, pipeline, group, "job-a")
	id := onlyDeadID(t, client, dead)

	payload, source, found, err := client.DeadJobPayload(ctx, pipeline, id)
	if err != nil || !found || payload != "job-a" || source == "" {
		t.Fatalf("DeadJobPayload = %q, %q, %v, %v; want the stored payload and its source", payload, source, found, err)
	}
	newID, moved, err := client.RequeueDeadJob(ctx, pipeline, id, payload)
	if err != nil || !moved || newID == "" {
		t.Fatalf("RequeueDeadJob = %q, %v, %v; want the entry moved", newID, moved, err)
	}
	if got := client.rdb.XLen(ctx, dead).Val(); got != 0 {
		t.Errorf("dead-letter stream holds %d entries after the requeue, want 0", got)
	}
	back, err := client.rdb.XRange(ctx, stream, "-", "+").Result()
	if err != nil || len(back) != 1 || back[0].Values["payload"] != "job-a" {
		t.Errorf("job stream after the requeue = %v, %v; want the stored payload once", back, err)
	}
	if got := mustCount(t, client, pipeline, "after the requeue"); got != 1 {
		t.Errorf("DeadLetteredJobs = %d after a requeue, want the lifetime 1", got)
	}
	if _, moved, err := client.RequeueDeadJob(ctx, pipeline, id, payload); err != nil || moved {
		t.Errorf("a second RequeueDeadJob moved %v (err %v); want nothing", moved, err)
	}
}

// TestRequeueRefusesAPayloadThatChangedSinceItWasRead checks that the requeue moves only the entry
// the caller validated, never one that changed in its place.
func TestRequeueRefusesAPayloadThatChangedSinceItWasRead(t *testing.T) {
	client, pipeline, group := openDeadTest(t)
	ctx := context.Background()
	stream, dead, _ := mustDeadKeys(t, client.keys, pipeline)
	deadLetterOne(t, client, pipeline, group, "job-b")
	id := onlyDeadID(t, client, dead)

	if _, moved, err := client.RequeueDeadJob(ctx, pipeline, id, "something-else"); !errors.Is(err, ErrDeadJobChanged) || moved {
		t.Fatalf("RequeueDeadJob with a changed payload moved %v (err %v); want ErrDeadJobChanged and nothing moved", moved, err)
	}
	if got := client.rdb.XLen(ctx, dead).Val(); got != 1 {
		t.Errorf("dead-letter stream holds %d entries, want the refused one kept", got)
	}
	if got := client.rdb.XLen(ctx, stream).Val(); got != 0 {
		t.Errorf("job stream holds %d entries, want none", got)
	}
}

// TestPurgeRemovesOneEntryAndKeepsTheCount checks that a purge removes the named entry and nothing
// else, and that the lifetime count still reads what was dead-lettered.
func TestPurgeRemovesOneEntryAndKeepsTheCount(t *testing.T) {
	client, pipeline, group := openDeadTest(t)
	ctx := context.Background()
	_, dead, _ := mustDeadKeys(t, client.keys, pipeline)
	deadLetterOne(t, client, pipeline, group, "job-c")
	deadLetterOne(t, client, pipeline, group, "job-d")
	entries, err := client.rdb.XRange(ctx, dead, "-", "+").Result()
	if err != nil || len(entries) != 2 {
		t.Fatalf("dead-letter stream holds %d entries (err %v), want two", len(entries), err)
	}

	removed, err := client.PurgeDeadJob(ctx, pipeline, entries[0].ID)
	if err != nil || !removed {
		t.Fatalf("PurgeDeadJob = %v, %v; want the entry removed", removed, err)
	}
	if got := client.rdb.XLen(ctx, dead).Val(); got != 1 {
		t.Errorf("dead-letter stream holds %d entries after the purge, want the other one", got)
	}
	if got := mustCount(t, client, pipeline, "after the purge"); got != 2 {
		t.Errorf("DeadLetteredJobs = %d after a purge, want the lifetime 2", got)
	}
	if removed, err := client.PurgeDeadJob(ctx, pipeline, entries[0].ID); err != nil || removed {
		t.Errorf("a second PurgeDeadJob = %v, %v; want nothing removed", removed, err)
	}
}

// TestPurgeSeedsTheCountBeforeRemovingOnAStreamThatPredatesIt covers a deployment whose dead-letter
// entries were written before the durable count existed: the purge must count them first, or the
// total would fall by the entry it removes.
func TestPurgeSeedsTheCountBeforeRemovingOnAStreamThatPredatesIt(t *testing.T) {
	client, pipeline, group := openDeadTest(t)
	ctx := context.Background()
	_, dead, lettered := mustDeadKeys(t, client.keys, pipeline)
	deadLetterOne(t, client, pipeline, group, "job-e")
	deadLetterOne(t, client, pipeline, group, "job-f")
	if err := client.rdb.Del(ctx, lettered).Err(); err != nil {
		t.Fatalf("Del count: %v", err)
	}
	entries, err := client.rdb.XRange(ctx, dead, "-", "+").Result()
	if err != nil || len(entries) != 2 {
		t.Fatalf("dead-letter stream holds %d entries (err %v), want two", len(entries), err)
	}

	if removed, err := client.PurgeDeadJob(ctx, pipeline, entries[0].ID); err != nil || !removed {
		t.Fatalf("PurgeDeadJob = %v, %v; want the entry removed", removed, err)
	}
	if got := mustCount(t, client, pipeline, "after a purge on a predating stream"); got != 2 {
		t.Errorf("DeadLetteredJobs = %d, want the 2 that were dead-lettered before the purge", got)
	}
}

// TestDeadJobsListsNewestFirstAndTheLimit checks the listing against Redis: newest first, each entry
// with its source, and a limit that cuts the list rather than reading all of it.
func TestDeadJobsListsNewestFirstAndTheLimit(t *testing.T) {
	client, pipeline, group := openDeadTest(t)
	ctx := context.Background()
	_, dead, _ := mustDeadKeys(t, client.keys, pipeline)
	deadLetterOne(t, client, pipeline, group, "job-a")
	deadLetterOne(t, client, pipeline, group, "job-b")

	oldestFirst, err := client.rdb.XRange(ctx, dead, "-", "+").Result()
	if err != nil || len(oldestFirst) != 2 {
		t.Fatalf("dead-letter stream holds %d entries (err %v), want two", len(oldestFirst), err)
	}
	listed, err := client.DeadJobs(ctx, pipeline, "", 10)
	if err != nil {
		t.Fatalf("DeadJobs: %v", err)
	}
	if len(listed) != 2 || listed[0].ID != oldestFirst[1].ID || listed[1].ID != oldestFirst[0].ID {
		t.Fatalf("DeadJobs = %v, want the two entries newest first", listed)
	}
	for _, entry := range listed {
		if entry.SourceID == "" {
			t.Errorf("entry %s names no source", entry.ID)
		}
		if entry.Category != "handler" {
			t.Errorf("entry %s category = %q, want the category it was dead-lettered with", entry.ID, entry.Category)
		}
	}
	newest, err := client.DeadJobs(ctx, pipeline, "", 1)
	if err != nil || len(newest) != 1 || newest[0].ID != oldestFirst[1].ID {
		t.Fatalf("DeadJobs with limit 1 = %v (err %v), want only the newest", newest, err)
	}
}
