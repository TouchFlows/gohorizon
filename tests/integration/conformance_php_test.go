//go:build linux

package integration_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gohorizon/gohorizon/internal/jobs"
)

// TestThePHPPublisherIsAConformantProducer publishes through the fixture's JobPublisher, the producer the wire
// contract is written from, and checks what the Go runner does with what it writes. It covers the producer-side
// half of job-wire-contract.md §10: a valid envelope is executed, the 200-byte key bound is accepted, a longer key
// is refused before it reaches the stream, and a failing handler is retried and dead-lettered at the attempt count
// the producer names. It needs PHP, the installed fixture and GOHORIZON_E2E=1.
func TestThePHPPublisherIsAConformantProducer(t *testing.T) {
	if os.Getenv("GOHORIZON_E2E") != "1" {
		t.Skip("set GOHORIZON_E2E=1 after installing the fixture")
	}
	php, err := exec.LookPath("php")
	if err != nil {
		t.Skip("php is not installed")
	}
	root, err := filepath.Abs(filepath.Join("..", "fixtures", "laravel-app"))
	if err != nil {
		t.Fatalf("resolve the fixture path: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "vendor", "autoload.php")); err != nil {
		t.Skipf("the acceptance fixture is not installed: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	app := "confphp" + strconv.FormatInt(time.Now().UnixNano(), 36)
	echo := &conformanceEchoHandler{}
	c := startConformanceRunner(t, ctx, app, echo)

	t.Run("a valid envelope from the publisher is executed and acknowledged", func(t *testing.T) {
		before := c.runner.Stats()
		out, err := publishWithPHP(ctx, php, root, app, conformancePipeline, conformanceEcho, "php-valid", `{"n":1}`)
		if err != nil {
			t.Fatalf("php publish-job.php: %v\n%s", err, out)
		}
		awaitCounters(t, ctx, c, before, jobs.Stats{Handled: 1}, "the published envelope to be handled")
		got, ok := echo.last()
		if !ok || got.IdempotencyKey != "php-valid" || got.JobID != strings.TrimSpace(string(out)) {
			t.Errorf("the handler received %+v, want the envelope the publisher printed the id of: %s", got, out)
		}
	})

	t.Run("a 200-byte idempotency_key from the publisher is accepted", func(t *testing.T) {
		before := c.runner.Stats()
		out, err := publishWithPHP(ctx, php, root, app, conformancePipeline, conformanceEcho, strings.Repeat("k", 200), `{"n":2}`)
		if err != nil {
			t.Fatalf("php publish-job.php refused a 200-byte key: %v\n%s", err, out)
		}
		awaitCounters(t, ctx, c, before, jobs.Stats{Handled: 1}, "the 200-byte key to be handled")
	})

	t.Run("a 201-byte idempotency_key is refused by the publisher and never reaches the stream", func(t *testing.T) {
		before, err := c.raw.XLen(ctx, c.stream).Result()
		if err != nil {
			t.Fatalf("XLEN before: %v", err)
		}
		out, err := publishWithPHP(ctx, php, root, app, conformancePipeline, conformanceEcho, strings.Repeat("k", 201), `{"n":3}`)
		if err == nil {
			t.Fatalf("the publisher accepted a 201-byte key: %s", out)
		}
		if !strings.Contains(string(out), "idempotency key is 201 bytes, longer than the 200") {
			t.Errorf("the publisher refused the key for another reason: %s", out)
		}
		after, err := c.raw.XLen(ctx, c.stream).Result()
		if err != nil {
			t.Fatalf("XLEN after: %v", err)
		}
		if after != before {
			t.Errorf("the stream grew from %d to %d entries for a refused key", before, after)
		}
	})

	t.Run("a failing handler is retried, then dead-lettered at the attempts the publisher names", func(t *testing.T) {
		before := c.runner.Stats()
		out, err := publishWithPHP(ctx, php, root, app, conformancePipeline, conformanceFail, "php-fails", `{"n":4}`, "2")
		if err != nil {
			t.Fatalf("php publish-job.php: %v\n%s", err, out)
		}
		awaitCounters(t, ctx, c, before, jobs.Stats{Failed: 2, DeadLettered: 1}, "the failing envelope to be retried and dead-lettered")
	})
}
