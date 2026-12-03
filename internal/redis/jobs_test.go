package redis

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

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
		// The stream holds the group with it, so one key is the whole fixture.
		_ = client.rdb.Del(cleanup, stream).Err()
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

	if err := client.AckJobs(ctx, "provider-ingestion", group, claimed[0].ID, claimed[1].ID); err != nil {
		t.Fatalf("AckJobs: %v", err)
	}
	time.Sleep(2 * time.Millisecond)
	after, err := client.ClaimJobsGroup(ctx, "provider-ingestion", group, "runner-c", time.Millisecond, 10)
	if err != nil {
		t.Fatalf("ClaimJobsGroup after the ack: %v", err)
	}
	if len(after) != 0 {
		t.Errorf("claimed %v after acknowledging everything, want nothing", after)
	}

	if err := client.AckJobs(ctx, "provider-ingestion", group); err != nil {
		t.Errorf("AckJobs with no ids: %v, want a no-op", err)
	}
	if err := client.AckJobs(ctx, "Unsafe:Pipeline", group, "1-1"); err == nil {
		t.Error("AckJobs accepted an unsafe pipeline")
	}
}

// TestTheDiscardedCountOutlivesTheClient is the record's half: a count written by one client
// is what the next one reads before it serves anything, which is the restart no in-memory count
// survives.
func TestTheDiscardedCountOutlivesTheClient(t *testing.T) {
	const address = "127.0.0.1:6379"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	keys, err := NewKeys("jobstest"+strconv.FormatInt(time.Now().UnixNano(), 36), "test")
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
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
		_ = first.rdb.Del(cleanup, discarded).Err()
		_ = first.Close()
	}()

	if got, err := first.DiscardedJobs(ctx, "provider-ingestion"); err != nil || got != 0 {
		t.Fatalf("DiscardedJobs before any discard = %d, %v; want a zero and no error", got, err)
	}
	for want := 1; want <= 2; want++ {
		count, err := first.RecordDiscardedJob(ctx, "provider-ingestion")
		if err != nil {
			t.Fatalf("RecordDiscardedJob: %v", err)
		}
		if count != want {
			t.Fatalf("RecordDiscardedJob returned %d, want %d", count, want)
		}
	}

	second, err := Open(ctx, Config{Address: address, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Fatalf("Open after the restart: %v", err)
	}
	defer second.Close()
	if got, err := second.DiscardedJobs(ctx, "provider-ingestion"); err != nil || got != 2 {
		t.Errorf("DiscardedJobs after the restart = %d, %v; want the recorded 2", got, err)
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
