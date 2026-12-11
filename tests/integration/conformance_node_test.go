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

// TestTheNodePublisherIsAConformantProducer publishes through the Node.js SDK in sdk/node, the producer job-wire-contract.md
// §10 names as the second client, and checks what the Go runner does with what it writes. It covers the same four cases as
// the PHP publisher: a valid envelope is executed, the 200-byte key bound is accepted, a longer key is refused before it
// reaches the stream, and a failing handler is retried and dead-lettered at the attempt count the producer names. It needs
// node, the SDK's installed dependencies and GOHORIZON_E2E=1.
func TestTheNodePublisherIsAConformantProducer(t *testing.T) {
	if os.Getenv("GOHORIZON_E2E") != "1" {
		t.Skip("set GOHORIZON_E2E=1 to run the Node publisher conformance test")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	sdk, err := filepath.Abs(filepath.Join("..", "..", "sdk", "node"))
	if err != nil {
		t.Fatalf("resolve the SDK path: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sdk, "node_modules", "ioredis")); err != nil {
		t.Skipf("the Node SDK's dependencies are not installed (run npm ci in sdk/node): %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	app := "confnode" + strconv.FormatInt(time.Now().UnixNano(), 36)
	echo := &conformanceEchoHandler{}
	c := startConformanceRunner(t, ctx, app, echo)

	t.Run("a valid envelope from the SDK is executed and acknowledged", func(t *testing.T) {
		before := c.runner.Stats()
		out, err := publishWithNode(ctx, node, sdk, app, conformancePipeline, conformanceEcho, "node-valid", `{"n":1}`)
		if err != nil {
			t.Fatalf("node publish-job.mjs: %v\n%s", err, out)
		}
		awaitCounters(t, ctx, c, before, jobs.Stats{Handled: 1}, "the published envelope to be handled")
		got, ok := echo.last()
		if !ok || got.IdempotencyKey != "node-valid" || got.JobID != strings.TrimSpace(string(out)) {
			t.Errorf("the handler received %+v, want the envelope the publisher printed the id of: %s", got, out)
		}
	})

	t.Run("a 200-byte idempotency key from the SDK is accepted", func(t *testing.T) {
		before := c.runner.Stats()
		out, err := publishWithNode(ctx, node, sdk, app, conformancePipeline, conformanceEcho, strings.Repeat("k", 200), `{"n":2}`)
		if err != nil {
			t.Fatalf("node publish-job.mjs refused a 200-byte key: %v\n%s", err, out)
		}
		awaitCounters(t, ctx, c, before, jobs.Stats{Handled: 1}, "the 200-byte key to be handled")
	})

	t.Run("a 201-byte idempotency key is refused by the SDK and never reaches the stream", func(t *testing.T) {
		before, err := c.raw.XLen(ctx, c.stream).Result()
		if err != nil {
			t.Fatalf("XLEN before: %v", err)
		}
		out, err := publishWithNode(ctx, node, sdk, app, conformancePipeline, conformanceEcho, strings.Repeat("k", 201), `{"n":3}`)
		if err == nil {
			t.Fatalf("the SDK accepted a 201-byte key: %s", out)
		}
		if !strings.Contains(string(out), "idempotency key is 201 bytes, longer than the 200") {
			t.Errorf("the SDK refused the key for another reason: %s", out)
		}
		after, err := c.raw.XLen(ctx, c.stream).Result()
		if err != nil {
			t.Fatalf("XLEN after: %v", err)
		}
		if after != before {
			t.Errorf("the stream grew from %d to %d entries for a refused key", before, after)
		}
	})

	t.Run("a failing handler is retried, then dead-lettered at the attempts the SDK names", func(t *testing.T) {
		before := c.runner.Stats()
		out, err := publishWithNode(ctx, node, sdk, app, conformancePipeline, conformanceFail, "node-fails", `{"n":4}`, "2")
		if err != nil {
			t.Fatalf("node publish-job.mjs: %v\n%s", err, out)
		}
		awaitCounters(t, ctx, c, before, jobs.Stats{Failed: 2, DeadLettered: 1}, "the failing envelope to be retried and dead-lettered")
	})
}

// publishWithNode runs the SDK's fixture against the same Redis database and environment the Go runner reads.
func publishWithNode(ctx context.Context, node, sdk, app string, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, node, append([]string{filepath.Join(sdk, "test", "fixtures", "publish-job.mjs")}, args...)...)
	command.Dir = sdk
	command.Env = append(os.Environ(),
		"GOHORIZON_APPLICATION="+app,
		"GOHORIZON_ENVIRONMENT="+phpJobsEnvironment,
		"REDIS_HOST=127.0.0.1",
		"REDIS_PORT=6379",
		"REDIS_DB="+strconv.Itoa(phpJobsRedisDB),
	)
	return command.CombinedOutput()
}
