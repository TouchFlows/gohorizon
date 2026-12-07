package redis

import (
	"context"
	"testing"

	goredis "github.com/redis/go-redis/v9"
)

// TestDeadJobsListsNewestFirstAndPagesByCursor runs the listing against a real Redis: the entries are
// written as the dead-letter script writes them, and two pages must cover them once each, with no
// payload in what comes back (docs/adr/0017).
func TestDeadJobsListsNewestFirstAndPagesByCursor(t *testing.T) {
	client, pipeline, _ := openDeadTest(t)
	ctx := context.Background()
	_, dead, _ := mustDeadKeys(t, client.Keys(), pipeline)

	empty, err := client.DeadJobs(ctx, pipeline, "", 10)
	if err != nil || len(empty) != 0 {
		t.Fatalf("DeadJobs on a missing stream = %v, %v; want nothing", empty, err)
	}

	written := make([]string, 0, 3)
	for _, source := range []string{"1-0", "2-0", "3-0"} {
		id, err := client.rdb.XAdd(ctx, &goredis.XAddArgs{Stream: dead, Values: map[string]any{
			"payload":   `{"secret":"customer data"}`,
			"source_id": source,
			"attempts":  "3",
			"reason":    "handler failed for " + source,
			"category":  "timeout",
		}}).Result()
		if err != nil {
			t.Fatalf("XAdd: %v", err)
		}
		written = append(written, id)
	}

	first, err := client.DeadJobs(ctx, pipeline, "", 2)
	if err != nil {
		t.Fatalf("DeadJobs (first page): %v", err)
	}
	if len(first) != 2 || first[0].ID != written[2] || first[1].ID != written[1] {
		t.Fatalf("first page = %+v, want the two newest entries, newest first", first)
	}
	if first[0].SourceID != "3-0" || first[0].Attempts != 3 || first[0].Category != "timeout" {
		t.Errorf("first entry = %+v, want its source, attempts and category", first[0])
	}

	second, err := client.DeadJobs(ctx, pipeline, first[1].ID, 2)
	if err != nil {
		t.Fatalf("DeadJobs (second page): %v", err)
	}
	if len(second) != 1 || second[0].ID != written[0] {
		t.Fatalf("second page = %+v, want the oldest entry alone, after the cursor", second)
	}
}
