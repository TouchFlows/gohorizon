package redis

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// TestJobStreamDepthFollowsAJobThroughItsStates runs against a real server, because what is under test is
// what Redis answers after entries are read, acknowledged and deleted, which is where its own lag goes wrong.
func TestJobStreamDepthFollowsAJobThroughItsStates(t *testing.T) {
	const address, pipeline = "127.0.0.1:6379", "talkwalker"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	keys, err := NewKeys("streamdepth"+strconv.FormatInt(time.Now().UnixNano(), 36), "test")
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	client, err := Open(ctx, Config{Address: address, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Skipf("redis at %s is unavailable: %v", address, err)
	}
	stream, _ := keys.Jobs(pipeline)
	group, _ := keys.JobsGroup(pipeline)
	dead, _ := keys.JobsDead(pipeline)
	deadLettered, _ := keys.JobsDeadLettered(pipeline)
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = client.rdb.Del(cleanup, stream, dead, deadLettered).Err()
		_ = client.Close()
	}()
	measure := func(step string) JobStreamDepth {
		t.Helper()
		depth, err := client.JobStreamDepth(ctx, pipeline)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		return depth
	}
	add := func(id string) {
		t.Helper()
		if err := client.rdb.XAdd(ctx, &goredis.XAddArgs{Stream: stream, ID: id, Values: []string{"payload", "{}"}}).Err(); err != nil {
			t.Fatalf("add %s: %v", id, err)
		}
	}
	read := func(count int64) {
		t.Helper()
		if _, err := client.ReadJobsGroup(ctx, pipeline, group, "worker", ">", count, -1); err != nil {
			t.Fatalf("read: %v", err)
		}
	}

	if _, err := client.JobStreamDepth(ctx, pipeline); !errors.Is(err, ErrNoJobStream) {
		t.Fatalf("missing stream: %v, want ErrNoJobStream", err)
	}
	add("1000-0")
	if _, err := client.JobStreamDepth(ctx, pipeline); !errors.Is(err, ErrNoJobsGroup) {
		t.Fatalf("stream without its group: %v, want ErrNoJobsGroup", err)
	}
	if err := client.rdb.XGroupCreate(ctx, stream, group, "0").Err(); err != nil {
		t.Fatalf("create group: %v", err)
	}

	add("2000-0")
	add("3000-0")
	if got, want := measure("nothing read"), (JobStreamDepth{Unread: 3, OldestUnreadAt: time.UnixMilli(1000)}); got != want {
		t.Errorf("nothing read: %+v, want %+v", got, want)
	}
	read(2)
	if got, want := measure("two read"), (JobStreamDepth{Unread: 1, Pending: 2, OldestUnreadAt: time.UnixMilli(3000), OldestPendingAt: time.UnixMilli(1000)}); got != want {
		t.Errorf("two read: %+v, want %+v", got, want)
	}

	// The contract's acknowledgement: the entry leaves the group and the stream.
	client.rdb.XAck(ctx, stream, group, "1000-0")
	client.rdb.XDel(ctx, stream, "1000-0")
	if got, want := measure("first finished"), (JobStreamDepth{Unread: 1, Pending: 1, OldestUnreadAt: time.UnixMilli(3000), OldestPendingAt: time.UnixMilli(2000)}); got != want {
		t.Errorf("first finished: %+v, want %+v", got, want)
	}

	// A consumer that acknowledges without deleting leaves finished entries; they are not a backlog.
	read(1)
	client.rdb.XAck(ctx, stream, group, "2000-0", "3000-0")
	if got := measure("all finished, two left behind"); got != (JobStreamDepth{}) {
		t.Errorf("all finished: %+v, want nothing waiting", got)
	}

	// The lifetime count is absent until something seeds it, and measuring must not be what does.
	if err := client.rdb.XAdd(ctx, &goredis.XAddArgs{Stream: dead, Values: []string{"payload", "{}"}}).Err(); err != nil {
		t.Fatalf("add dead letter: %v", err)
	}
	if got := measure("one dead letter"); got.DeadLetters != 1 || got.DeadLettered != 1 {
		t.Errorf("dead letters = %d now, %d in total; want 1 and 1", got.DeadLetters, got.DeadLettered)
	}
	if exists := client.rdb.Exists(ctx, deadLettered).Val(); exists != 0 {
		t.Error("measuring wrote the lifetime count")
	}
	client.rdb.Set(ctx, deadLettered, 7, 0)
	if got := measure("trimmed dead letters"); got.DeadLettered != 7 {
		t.Errorf("lifetime dead letters = %d, want the recorded 7", got.DeadLettered)
	}
}
