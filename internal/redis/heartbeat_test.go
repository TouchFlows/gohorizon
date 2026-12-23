package redis

import (
	"context"
	"strconv"
	"testing"
	"time"
)

// TestWorkerHeartbeatReadsWhatAWorkerWrites writes a heartbeat the way a worker does, with a plain SET of
// unix milliseconds, and reads it back through the client. A skipped test means no Redis is reachable, the
// same rule the other Redis tests follow.
func TestWorkerHeartbeatReadsWhatAWorkerWrites(t *testing.T) {
	const address = "127.0.0.1:6379"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	keys, err := NewKeys("hbtest"+strconv.FormatInt(time.Now().UnixNano(), 36), "test")
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	client, err := Open(ctx, Config{Address: address, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Skipf("redis at %s is unavailable: %v", address, err)
	}
	defer client.Close()

	if _, found, err := client.WorkerHeartbeat(ctx, "ingest-worker"); err != nil || found {
		t.Fatalf("before any write: found=%v err=%v, want no heartbeat and no error", found, err)
	}

	key, err := keys.Heartbeat("ingest-worker")
	if err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	at := time.UnixMilli(1763600000123)
	if err := client.rdb.Set(ctx, key, strconv.FormatInt(at.UnixMilli(), 10), time.Minute).Err(); err != nil {
		t.Fatalf("write heartbeat: %v", err)
	}
	defer client.rdb.Del(context.Background(), key)

	got, found, err := client.WorkerHeartbeat(ctx, "ingest-worker")
	if err != nil || !found {
		t.Fatalf("WorkerHeartbeat: found=%v err=%v", found, err)
	}
	if !got.Equal(at) {
		t.Errorf("heartbeat = %v, want %v", got, at)
	}
}

func TestHeartbeatKeyFollowsTheCoordinationLayout(t *testing.T) {
	keys, err := NewKeys("example-app", "production")
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	key, err := keys.Heartbeat("ingest-worker")
	if err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	if want := "gohorizon:example-app:production:coord:heartbeat:ingest-worker"; key != want {
		t.Errorf("key = %q, want %q", key, want)
	}
	if _, err := keys.Heartbeat("bad name"); err == nil {
		t.Error("a pipeline that does not match the segment rule was accepted")
	}
}
