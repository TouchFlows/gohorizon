package redis

import (
	"context"
	"strconv"
	"testing"
	"time"
)

// TestLockLossRecordOutlivesTheClient is the whole point of the record: the client that writes a
// loss is the instance that suffered it and is about to stop, so the next client -- the restarted
// instance -- is the one that reads it. A skipped test means no Redis is reachable, the same rule the
// supervisor's end-to-end tests follow (docs/adr/0004).
func TestLockLossRecordOutlivesTheClient(t *testing.T) {
	const address = "127.0.0.1:6379"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	keys, err := NewKeys("losstest"+strconv.FormatInt(time.Now().UnixNano(), 36), "test")
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	cfg := Config{Address: address, DialTimeout: time.Second}

	suffering, err := Open(ctx, cfg, keys)
	if err != nil {
		t.Skipf("redis at %s is unavailable: %v", address, err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = suffering.rdb.Del(cleanup, keys.SupervisorLockLoss()).Err()
		_ = suffering.Close()
	}()

	record, err := suffering.SupervisorLockLoss(ctx)
	if err != nil {
		t.Fatalf("SupervisorLockLoss before any loss: %v", err)
	}
	if record.Count != 0 || !record.LastAt.IsZero() {
		t.Fatalf("record = %+v, want an empty one before the first loss", record)
	}

	at := time.Unix(1763600000, 0)
	count, err := suffering.RecordSupervisorLockLoss(ctx, at, "the lock is now held by another instance")
	if err != nil {
		t.Fatalf("RecordSupervisorLockLoss: %v", err)
	}
	if count != 1 {
		t.Errorf("count = %d, want the first loss", count)
	}

	// The restart: a new client, like the new process, with nothing of the loss in memory.
	restarted, err := Open(ctx, cfg, keys)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer restarted.Close()

	read, err := restarted.SupervisorLockLoss(ctx)
	if err != nil {
		t.Fatalf("SupervisorLockLoss after the restart: %v", err)
	}
	if read.Count != 1 {
		t.Errorf("count = %d, want the recorded loss to survive the restart", read.Count)
	}
	if !read.LastAt.Equal(at) {
		t.Errorf("last_at = %v, want %v", read.LastAt, at)
	}
	if read.Reason != "the lock is now held by another instance" {
		t.Errorf("reason = %q, want the recorded one", read.Reason)
	}

	// A second loss continues the record rather than replacing it, so a loop is visible in the count.
	if _, err := restarted.RecordSupervisorLockLoss(ctx, at.Add(time.Minute), "renewal failed"); err != nil {
		t.Fatalf("second RecordSupervisorLockLoss: %v", err)
	}
	next, err := restarted.SupervisorLockLoss(ctx)
	if err != nil {
		t.Fatalf("SupervisorLockLoss after the second loss: %v", err)
	}
	if next.Count != 2 {
		t.Errorf("count = %d, want both losses counted", next.Count)
	}
	if !next.LastAt.Equal(at.Add(time.Minute)) {
		t.Errorf("last_at = %v, want the later loss's instant", next.LastAt)
	}
}

// TestStartCountSharesTheLossRecord is the launch count beside of the loss: written by the same
// client that is about to supervise, read by the instance that replaces it, and independent of the
// loss count so a restart that lost nothing still increments it (docs/adr/0014).
func TestStartCountSharesTheLossRecord(t *testing.T) {
	const address = "127.0.0.1:6379"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	keys, err := NewKeys("starttest"+strconv.FormatInt(time.Now().UnixNano(), 36), "test")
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
		_ = client.rdb.Del(cleanup, keys.SupervisorLockLoss()).Err()
		_ = client.Close()
	}()

	before, err := client.SupervisorLockLoss(ctx)
	if err != nil {
		t.Fatalf("SupervisorLockLoss before any launch: %v", err)
	}
	if before.Starts != 0 {
		t.Fatalf("starts = %d, want none recorded before the first launch", before.Starts)
	}

	for want := 1; want <= 3; want++ {
		got, err := client.RecordSupervisorStart(ctx)
		if err != nil {
			t.Fatalf("RecordSupervisorStart: %v", err)
		}
		if got != want {
			t.Errorf("starts = %d, want %d", got, want)
		}
	}

	// A restart: a new client reads the count back, and the loss count is still where it was.
	restarted, err := Open(ctx, Config{Address: address, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer restarted.Close()
	record, err := restarted.SupervisorLockLoss(ctx)
	if err != nil {
		t.Fatalf("SupervisorLockLoss after the restart: %v", err)
	}
	if record.Starts != 3 {
		t.Errorf("starts = %d, want the recorded 3", record.Starts)
	}
	if record.Count != 0 {
		t.Errorf("count = %d, want the launch count not to look like a loss", record.Count)
	}
}
