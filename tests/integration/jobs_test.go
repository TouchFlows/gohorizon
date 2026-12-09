//go:build linux

package integration_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/gohorizon/gohorizon/internal/jobs"
	"github.com/gohorizon/gohorizon/internal/jobs/provider"
	"github.com/gohorizon/gohorizon/internal/redis"
	jobsapi "github.com/gohorizon/gohorizon/pkg/jobs"
)

// publishWithPHP runs the fixture's publish-job.php with args, against app's namespace, and returns what it
// printed and its error. The publisher is the application's code, so the producer under test is not a Go
// stand-in for it.
func publishWithPHP(ctx context.Context, php, root, app string, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, php, append([]string{filepath.Join(root, "publish-job.php")}, args...)...)
	command.Dir = root
	// APP_NAME supplies the prefix Laravel would add, and the publisher's raw XADD has to ignore
	// it; the Go runner reads the literal key (docs/adr/0003).
	command.Env = append(os.Environ(),
		"APP_NAME=laravel-fixture",
		"GOHORIZON_APPLICATION="+app,
		"GOHORIZON_ENVIRONMENT="+phpJobsEnvironment,
		"REDIS_CLIENT=predis",
		"REDIS_HOST=127.0.0.1",
		"REDIS_PORT=6379",
		"REDIS_DB=15",
	)
	return command.CombinedOutput()
}

// publishThroughPHP publishes one job for the provider pipeline and fails the test if the publisher refuses it.
func publishThroughPHP(t *testing.T, ctx context.Context, php, root, app, idempotencyKey, payload string) {
	t.Helper()
	if out, err := publishWithPHP(ctx, php, root, app, phpJobsPipeline, phpJobsHandler, idempotencyKey, payload); err != nil {
		t.Fatalf("php publish-job.php: %v\n%s", err, out)
	}
}

const (
	phpJobsEnvironment = "production"
	phpJobsPipeline    = "provider-ingestion"
	phpJobsHandler     = "provider.fetch-and-store"
	phpJobsRedisAddr   = "127.0.0.1:6379"
	phpJobsRedisDB     = 15
)

// phpPublishSink stands in for the application's database: what the shipped handler asks it to
// write, without a MySQL server behind it.
type phpPublishSink struct {
	mu      sync.Mutex
	records []provider.Record
}

func (s *phpPublishSink) Store(_ context.Context, record provider.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, record)
	return nil
}

func (s *phpPublishSink) snapshot() []provider.Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]provider.Record(nil), s.records...)
}

// TestAPhPPublishRunsOnTheGoRunner is the cross-language path the two contract tests cannot
// reach: the application's own publisher writes to Redis, and the Go runner reads, validates and
// executes that entry. The field names, the stream key and the raw (unprefixed) XADD are proved
// here by one process writing and another reading, not by two fixtures that mirror each other.
//
// It skips without PHP or the installed fixture, which the acceptance job never does.
func TestAPhPPublishRunsOnTheGoRunner(t *testing.T) {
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

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	raw := goredis.NewClient(&goredis.Options{Addr: phpJobsRedisAddr, DB: phpJobsRedisDB})
	if err := raw.Ping(ctx).Err(); err != nil {
		_ = raw.Close()
		t.Skipf("redis at %s is unavailable: %v", phpJobsRedisAddr, err)
	}
	defer raw.Close()

	// A namespace of its own, so a stray entry from another run cannot be mistaken for this one.
	app := "phpjobs" + strconv.FormatInt(time.Now().UnixNano(), 36)
	idempotencyKey := app + ":record:12345"
	payload := `{"source":"provider-a","record_id":"12345","data":{"total":420}}`

	publishThroughPHP(t, ctx, php, root, app, idempotencyKey, payload)

	keys, err := redis.NewKeys(app, phpJobsEnvironment)
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	stream, err := keys.Jobs(phpJobsPipeline)
	if err != nil {
		t.Fatalf("Jobs: %v", err)
	}
	group, err := keys.JobsGroup(phpJobsPipeline)
	if err != nil {
		t.Fatalf("JobsGroup: %v", err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		// The stream holds its consumer group, so one key is the whole fixture.
		_ = raw.Del(cleanup, stream).Err()
	}()

	client, err := redis.Open(ctx, redis.Config{Address: phpJobsRedisAddr, DB: phpJobsRedisDB, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer client.Close()

	sink := &phpPublishSink{}
	runner, err := jobs.New(client, jobs.Spec{
		Application:   app,
		Pipeline:      phpJobsPipeline,
		Group:         group,
		Consumer:      "php-e2e",
		Handlers:      map[string]jobsapi.Handler{provider.HandlerName: provider.FetchAndStore{Sink: sink}},
		Concurrency:   1,
		Batch:         8,
		Block:         time.Second,
		ClaimIdle:     time.Minute,
		ShutdownGrace: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("jobs.New: %v", err)
	}

	runCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		runner.Run(runCtx)
		close(done)
	}()
	defer func() {
		stop()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("the runner did not stop")
		}
	}()

	eventually(t, 10*time.Second, "the PHP publish to reach the Go handler", func() error {
		if len(sink.snapshot()) != 1 {
			return errors.New("no record stored yet")
		}
		return nil
	})
	eventually(t, 10*time.Second, "the delivery to be acknowledged", func() error {
		pending, err := raw.XPending(ctx, stream, group).Result()
		if err != nil {
			return err
		}
		if pending.Count != 0 {
			return fmt.Errorf("%d deliveries are still pending", pending.Count)
		}
		return nil
	})

	records := sink.snapshot()
	if records[0].IdempotencyKey != idempotencyKey {
		t.Errorf("idempotency key = %q, want the one PHP published", records[0].IdempotencyKey)
	}
	if records[0].Source != "provider-a" || records[0].RecordID != "12345" {
		t.Errorf("record = %+v, want the payload PHP published", records[0])
	}
	var data map[string]int
	if err := json.Unmarshal(records[0].Data, &data); err != nil {
		t.Fatalf("decode the stored data %s: %v", records[0].Data, err)
	}
	if data["total"] != 420 {
		t.Errorf("data = %s, want the payload PHP published", records[0].Data)
	}
}

// TestAPhPPublishLandsInTheApplicationTable is the whole plane with nothing faked: the
// application's publisher writes the envelope, the Go runner executes the shipped handler, and
// the handler's MySQL sink writes the row into the application's own schema. It needs
// GOHORIZON_TEST_APPLICATION_DSN, which CI sets against the MariaDB it starts; elsewhere it
// skips.
func TestAPhPPublishLandsInTheApplicationTable(t *testing.T) {
	if os.Getenv("GOHORIZON_E2E") != "1" {
		t.Skip("set GOHORIZON_E2E=1 after installing the fixture")
	}
	dsn := os.Getenv("GOHORIZON_TEST_APPLICATION_DSN")
	if dsn == "" {
		t.Skip("set GOHORIZON_TEST_APPLICATION_DSN to run the plane against a real database")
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

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	raw := goredis.NewClient(&goredis.Options{Addr: phpJobsRedisAddr, DB: phpJobsRedisDB})
	if err := raw.Ping(ctx).Err(); err != nil {
		_ = raw.Close()
		t.Skipf("redis at %s is unavailable: %v", phpJobsRedisAddr, err)
	}
	defer raw.Close()

	const table = "gohorizon_php_publish_test"
	fixture, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatalf("open the fixture connection: %v", err)
	}
	defer fixture.Close()
	// The table is the application's, not the sink's: this test stands in for its migration
	// (docs/adr/0015 item 1).
	if _, err := fixture.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS `"+table+"` ("+
		"idempotency_key VARCHAR(200) NOT NULL PRIMARY KEY,"+
		"source VARCHAR(200) NOT NULL,"+
		"record_id VARCHAR(200) NOT NULL,"+
		"payload JSON NOT NULL,"+
		"observed_at DATETIME(6) NOT NULL"+
		")"); err != nil {
		t.Fatalf("create the fixture table: %v", err)
	}

	app := "phpjobs" + strconv.FormatInt(time.Now().UnixNano(), 36)
	idempotencyKey := app + ":record:12345"
	payload := `{"source":"provider-a","record_id":"12345","data":{"total":420}}`

	sink, err := provider.OpenMySQL(ctx, dsn, table)
	if err != nil {
		t.Fatalf("OpenMySQL: %v", err)
	}
	defer sink.Close()
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		_, _ = fixture.ExecContext(cleanup, "DELETE FROM `"+table+"` WHERE idempotency_key = ?", idempotencyKey)
	}()

	keys, err := redis.NewKeys(app, phpJobsEnvironment)
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	stream, err := keys.Jobs(phpJobsPipeline)
	if err != nil {
		t.Fatalf("Jobs: %v", err)
	}
	group, err := keys.JobsGroup(phpJobsPipeline)
	if err != nil {
		t.Fatalf("JobsGroup: %v", err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = raw.Del(cleanup, stream).Err()
	}()

	client, err := redis.Open(ctx, redis.Config{Address: phpJobsRedisAddr, DB: phpJobsRedisDB, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer client.Close()

	runner, err := jobs.New(client, jobs.Spec{
		Application:   app,
		Pipeline:      phpJobsPipeline,
		Group:         group,
		Consumer:      "php-mysql-e2e",
		Handlers:      map[string]jobsapi.Handler{provider.HandlerName: provider.FetchAndStore{Sink: sink}},
		Concurrency:   1,
		Batch:         8,
		Block:         time.Second,
		ClaimIdle:     time.Minute,
		ShutdownGrace: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("jobs.New: %v", err)
	}
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		runner.Run(runCtx)
		close(done)
	}()
	defer func() {
		stop()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("the runner did not stop")
		}
	}()

	publishThroughPHP(t, ctx, php, root, app, idempotencyKey, payload)

	var (
		source, recordID string
		stored           []byte
	)
	eventually(t, 10*time.Second, "the PHP publish to become a row", func() error {
		return fixture.QueryRowContext(ctx,
			"SELECT source, record_id, payload FROM `"+table+"` WHERE idempotency_key = ?", idempotencyKey,
		).Scan(&source, &recordID, &stored)
	})
	eventually(t, 10*time.Second, "the delivery to be acknowledged", func() error {
		pending, err := raw.XPending(ctx, stream, group).Result()
		if err != nil {
			return err
		}
		if pending.Count != 0 {
			return fmt.Errorf("%d deliveries are still pending", pending.Count)
		}
		return nil
	})

	if source != "provider-a" || recordID != "12345" {
		t.Errorf("row = %s/%s, want provider-a/12345", source, recordID)
	}
	var data map[string]int
	if err := json.Unmarshal(stored, &data); err != nil {
		t.Fatalf("decode the stored payload %s: %v", stored, err)
	}
	if data["total"] != 420 {
		t.Errorf("payload = %s, want the payload PHP published", stored)
	}
}

// crashRecoveryTable is the application's table for the crash test, created here as its
// migration would be (docs/adr/0015 item 1).
const crashRecoveryTable = "gohorizon_crash_recovery_test"

// crashHelperEnv marks the child process that plays the crashed runner, and crashExitCode is
// how it dies: distinct from a test-framework failure, so a helper that could not start is not
// mistaken for the crash under test.
const (
	crashHelperEnv = "GOHORIZON_JOB_RUNNER_HELPER"
	crashExitCode  = 7
)

// TestTheCrashAfterACommittedWriteLeavesOneRow is handoff §5's window, and the only test that
// reproduces it honestly: the application publishes, a runner writes the row and dies before it
// can acknowledge, and the redelivery after the restart must leave that one row and no other.
// The dying runner is a child process, because a crash cannot be simulated inside the test that
// then has to inspect the result.
func TestTheCrashAfterACommittedWriteLeavesOneRow(t *testing.T) {
	if os.Getenv("GOHORIZON_E2E") != "1" {
		t.Skip("set GOHORIZON_E2E=1 after installing the fixture")
	}
	dsn := os.Getenv("GOHORIZON_TEST_APPLICATION_DSN")
	if dsn == "" {
		t.Skip("set GOHORIZON_TEST_APPLICATION_DSN to run the plane against a real database")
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

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	raw := goredis.NewClient(&goredis.Options{Addr: phpJobsRedisAddr, DB: phpJobsRedisDB})
	if err := raw.Ping(ctx).Err(); err != nil {
		_ = raw.Close()
		t.Skipf("redis at %s is unavailable: %v", phpJobsRedisAddr, err)
	}
	defer raw.Close()

	fixture, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatalf("open the fixture connection: %v", err)
	}
	defer fixture.Close()
	if _, err := fixture.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS `"+crashRecoveryTable+"` ("+
		"idempotency_key VARCHAR(200) NOT NULL PRIMARY KEY,"+
		"source VARCHAR(200) NOT NULL,"+
		"record_id VARCHAR(200) NOT NULL,"+
		"payload JSON NOT NULL,"+
		"observed_at DATETIME(6) NOT NULL"+
		")"); err != nil {
		t.Fatalf("create the fixture table: %v", err)
	}

	app := "phpjobs" + strconv.FormatInt(time.Now().UnixNano(), 36)
	idempotencyKey := app + ":record:12345"
	payload := `{"source":"provider-a","record_id":"12345","data":{"total":420}}`

	keys, err := redis.NewKeys(app, phpJobsEnvironment)
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	stream, err := keys.Jobs(phpJobsPipeline)
	if err != nil {
		t.Fatalf("Jobs: %v", err)
	}
	group, err := keys.JobsGroup(phpJobsPipeline)
	if err != nil {
		t.Fatalf("JobsGroup: %v", err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		_, _ = fixture.ExecContext(cleanup, "DELETE FROM `"+crashRecoveryTable+"` WHERE idempotency_key = ?", idempotencyKey)
		_ = raw.Del(cleanup, stream).Err()
	}()

	publishThroughPHP(t, ctx, php, root, app, idempotencyKey, payload)

	// The crash: the child runs the real runner with a sink that ends its process once the row
	// is committed, so the acknowledgement for that delivery never happens.
	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("locate this test binary: %v", err)
	}
	crash := exec.CommandContext(ctx, executable, "-test.run=^TestJobRunnerCrashHelperProcess$")
	crash.Env = append(os.Environ(), crashHelperEnv+"=1", "GOHORIZON_HELPER_APP="+app)
	crashed, err := crash.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != crashExitCode {
		t.Fatalf("the crashed runner should have exited with its own code, got %v:\n%s", err, crashed)
	}

	var (
		source, recordID string
		stored           []byte
	)
	if err := fixture.QueryRowContext(ctx,
		"SELECT source, record_id, payload FROM `"+crashRecoveryTable+"` WHERE idempotency_key = ?", idempotencyKey,
	).Scan(&source, &recordID, &stored); err != nil {
		t.Fatalf("the row the crashed runner committed is missing (%v):\n%s", err, crashed)
	}
	pending, err := raw.XPending(ctx, stream, group).Result()
	if err != nil {
		t.Fatalf("XPENDING: %v", err)
	}
	if pending.Count != 1 {
		t.Fatalf("pending deliveries = %d, want the one the crash left unacknowledged", pending.Count)
	}

	// The restart: a fresh runner with the real sink claims what was left pending and finishes it.
	client, err := redis.Open(ctx, redis.Config{Address: phpJobsRedisAddr, DB: phpJobsRedisDB, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer client.Close()
	sink, err := provider.OpenMySQL(ctx, dsn, crashRecoveryTable)
	if err != nil {
		t.Fatalf("OpenMySQL: %v", err)
	}
	defer sink.Close()

	runner, err := jobs.New(client, jobs.Spec{
		Application:   app,
		Pipeline:      phpJobsPipeline,
		Group:         group,
		Consumer:      "recovered",
		Handlers:      map[string]jobsapi.Handler{provider.HandlerName: provider.FetchAndStore{Sink: sink}},
		Concurrency:   1,
		Batch:         8,
		Block:         time.Second,
		ClaimIdle:     100 * time.Millisecond,
		ShutdownGrace: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("jobs.New: %v", err)
	}
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		runner.Run(runCtx)
		close(done)
	}()
	defer func() {
		stop()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("the recovery runner did not stop")
		}
	}()

	eventually(t, 10*time.Second, "the redelivery to be acknowledged", func() error {
		pending, err := raw.XPending(ctx, stream, group).Result()
		if err != nil {
			return err
		}
		if pending.Count != 0 {
			return fmt.Errorf("%d deliveries are still pending", pending.Count)
		}
		return nil
	})

	var count int
	if err := fixture.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM `"+crashRecoveryTable+"` WHERE idempotency_key = ?", idempotencyKey,
	).Scan(&count); err != nil {
		t.Fatalf("count the rows: %v", err)
	}
	if count != 1 {
		t.Fatalf("rows for the key after the redelivery = %d, want one", count)
	}
	if err := fixture.QueryRowContext(ctx,
		"SELECT source, record_id, payload FROM `"+crashRecoveryTable+"` WHERE idempotency_key = ?", idempotencyKey,
	).Scan(&source, &recordID, &stored); err != nil {
		t.Fatalf("read the row back: %v", err)
	}
	var data map[string]int
	if err := json.Unmarshal(stored, &data); err != nil {
		t.Fatalf("decode the stored payload %s: %v", stored, err)
	}
	if data["total"] != 420 {
		t.Errorf("payload = %s, want the crashed delivery's payload", stored)
	}
}

// TestJobRunnerCrashHelperProcess is the crashed runner: it runs the real runner and the real
// sink, and the sink ends the process as soon as the row is written. Run without the marker it
// does nothing, so the ordinary suite sees a test that passed rather than a skip.
func TestJobRunnerCrashHelperProcess(t *testing.T) {
	if os.Getenv(crashHelperEnv) != "1" {
		return
	}
	dsn := os.Getenv("GOHORIZON_TEST_APPLICATION_DSN")
	app := os.Getenv("GOHORIZON_HELPER_APP")
	if dsn == "" || app == "" {
		t.Fatalf("the crash helper needs GOHORIZON_TEST_APPLICATION_DSN and GOHORIZON_HELPER_APP")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	keys, err := redis.NewKeys(app, phpJobsEnvironment)
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	group, err := keys.JobsGroup(phpJobsPipeline)
	if err != nil {
		t.Fatalf("JobsGroup: %v", err)
	}
	client, err := redis.Open(ctx, redis.Config{Address: phpJobsRedisAddr, DB: phpJobsRedisDB, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer client.Close()
	sink, err := provider.OpenMySQL(ctx, dsn, crashRecoveryTable)
	if err != nil {
		t.Fatalf("OpenMySQL: %v", err)
	}
	defer sink.Close()

	runner, err := jobs.New(client, jobs.Spec{
		Application: app,
		Pipeline:    phpJobsPipeline,
		Group:       group,
		Consumer:    "crashed",
		Handlers:    map[string]jobsapi.Handler{provider.HandlerName: provider.FetchAndStore{Sink: crashAfterStore{sink}}},
		Concurrency: 1,
		Batch:       8,
		Block:       time.Second,
		ClaimIdle:   time.Minute,
	})
	if err != nil {
		t.Fatalf("jobs.New: %v", err)
	}
	runner.Run(ctx)
	t.Fatal("the runner stopped before the write committed")
}

// crashAfterStore commits the record and then dies without acknowledging it: the crash the
// application's unique key has to absorb (docs/adr/0015 item 2).
type crashAfterStore struct{ sink provider.Sink }

func (s crashAfterStore) Store(ctx context.Context, record provider.Record) error {
	if err := s.sink.Store(ctx, record); err != nil {
		return err
	}
	os.Exit(crashExitCode)
	return nil
}
