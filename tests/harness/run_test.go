//go:build harness

// The end-to-end harness: it starts the real gohorizon binary against the local Redis and MariaDB,
// publishes the conformance cases with the Go producer, and checks what the service did through its
// health report and the application table. It is behind the harness build tag, and it needs
// GOHORIZON_HARNESS_OWNER_DSN (creates the table) and GOHORIZON_HARNESS_APP_DSN (what the service
// writes with). It skips when either is missing.
//
//	go test -tags harness ./tests/harness/ -run TestNativePipelineConformance -v
package harness

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	goredis "github.com/redis/go-redis/v9"

	"github.com/gohorizon/gohorizon/internal/auth"
	"github.com/gohorizon/gohorizon/internal/redis"
)

const (
	harnessTable = "harness_records"
	// The PHP worker the fixture starts listens on a queue nothing publishes to, so the supervisor is
	// satisfied and no PHP job competes with the native pipeline under test.
	harnessIdleQueue = "harness-idle"
	// claim_idle_seconds for the test pipeline. A short window makes a failed delivery come back in
	// seconds rather than the five-minute default, so the dead-letter case finishes in a test run.
	harnessClaimIdleSeconds = 2
)

type counter struct {
	Total int `json:"total"`
}

type pipelineCounts struct {
	Pipeline     string  `json:"pipeline"`
	Handled      counter `json:"handled"`
	Discarded    counter `json:"discarded"`
	DeadLettered counter `json:"dead_lettered"`
}

type healthReport struct {
	Jobs []pipelineCounts `json:"jobs"`
}

func TestNativePipelineConformance(t *testing.T) {
	ownerDSN := os.Getenv("GOHORIZON_HARNESS_OWNER_DSN")
	appDSN := os.Getenv("GOHORIZON_HARNESS_APP_DSN")
	if ownerDSN == "" || appDSN == "" {
		t.Skip("set GOHORIZON_HARNESS_OWNER_DSN and GOHORIZON_HARNESS_APP_DSN to run the harness against the local MariaDB")
	}
	fixture := fixtureApp(t)
	php := phpBinary(t)
	redisAddr := envOr("GOHORIZON_HARNESS_REDIS", "127.0.0.1:6379")
	redisDB, err := strconv.Atoi(envOr("GOHORIZON_HARNESS_REDIS_DB", "15"))
	if err != nil {
		t.Fatalf("GOHORIZON_HARNESS_REDIS_DB must be a number: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	owner := openDB(t, ownerDSN)
	app := openDB(t, appDSN)
	createTable(t, ctx, owner)
	t.Cleanup(func() { dropTable(owner) })

	rdb := goredis.NewClient(&goredis.Options{Addr: redisAddr, DB: redisDB})
	t.Cleanup(func() { _ = rdb.Close() })
	keys, err := redis.NewKeys(Application, Environment)
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	cleanRedis(t, ctx, rdb)
	t.Cleanup(func() { cleanRedis(t, context.Background(), rdb) })

	listen := freeAddr(t)
	dir := t.TempDir()
	config := writeConfig(t, dir, configInput{
		listen: listen, redisAddr: redisAddr, redisDB: redisDB, fixture: fixture, php: php,
	})
	binary := buildBinary(t)
	service := startService(t, binary, config, listen, redisAddr, redisDB)

	base := "http://" + listen
	cookies := signInHarness(t, base)
	waitForHealth(t, base, cookies)

	counts := func() pipelineCounts { return readCounts(t, base, cookies) }
	rowCount := func(key string) int { return countRows(t, ctx, app, key) }

	t.Run("a valid envelope is handled and stored", func(t *testing.T) {
		before := counts()
		publish(t, ctx, rdb, keys, Envelope("job-valid", "k-valid", Record("feed", "r-1", map[string]any{"n": 1})))
		waitFor(t, 30*time.Second, "the valid job to be handled", func() bool {
			return counts().Handled.Total == before.Handled.Total+1
		})
		if got := rowCount("k-valid"); got != 1 {
			t.Fatalf("rows for k-valid = %d, want 1", got)
		}
	})

	t.Run("a redelivery with the same key writes no second row", func(t *testing.T) {
		before := counts()
		publish(t, ctx, rdb, keys, Envelope("job-valid-again", "k-valid", Record("feed", "r-1", map[string]any{"n": 1})))
		waitFor(t, 30*time.Second, "the duplicate to be acknowledged", func() bool {
			return counts().Handled.Total == before.Handled.Total+1
		})
		if got := rowCount("k-valid"); got != 1 {
			t.Fatalf("rows for k-valid = %d after a duplicate, want 1", got)
		}
	})

	t.Run("an unknown protocol version is discarded", func(t *testing.T) {
		assertDiscarded(t, ctx, rdb, keys, counts, Envelope("job-v2", "k-v2", Record("feed", "r-2", nil)), map[string]any{"protocol_version": 2})
	})

	t.Run("a foreign application is discarded", func(t *testing.T) {
		assertDiscarded(t, ctx, rdb, keys, counts, Envelope("job-foreign", "k-foreign", Record("feed", "r-3", nil)), map[string]any{"application": "someone-else"})
	})

	t.Run("an unregistered handler is discarded", func(t *testing.T) {
		assertDiscarded(t, ctx, rdb, keys, counts, Envelope("job-handler", "k-handler", Record("feed", "r-4", nil)), map[string]any{"handler": "provider.not-registered"})
	})

	t.Run("a payload the sink cannot store is dead-lettered and writes nothing", func(t *testing.T) {
		before := counts()
		bad := Envelope("job-bad", "k-bad", SinkRefused("feed", "r-bad", "bad"))
		bad = With(bad, map[string]any{"limits": map[string]any{"timeout_seconds": 0, "max_attempts": 2}})
		publish(t, ctx, rdb, keys, bad)
		waitFor(t, 60*time.Second, "the bad payload to be dead-lettered", func() bool {
			return counts().DeadLettered.Total == before.DeadLettered.Total+1
		})
		if got := rowCount("k-bad"); got != 0 {
			t.Fatalf("rows for k-bad = %d, want none", got)
		}
	})

	t.Run("unknown envelope fields are ignored", func(t *testing.T) {
		before := counts()
		publish(t, ctx, rdb, keys, With(Envelope("job-extra", "k-extra", Record("feed", "r-5", nil)), map[string]any{"debug_note": "ignored"}))
		waitFor(t, 30*time.Second, "the job with an extra field to be handled", func() bool {
			return counts().Handled.Total == before.Handled.Total+1
		})
		if got := rowCount("k-extra"); got != 1 {
			t.Fatalf("rows for k-extra = %d, want 1", got)
		}
	})

	stopService(t, service)
}

// assertDiscarded publishes one envelope changed by the given fields and waits for the discard to be
// counted, which is the only outcome a permanent rejection has (§4).
func assertDiscarded(t *testing.T, ctx context.Context, rdb *goredis.Client, keys redis.Keys, counts func() pipelineCounts, envelope map[string]any, changes map[string]any) {
	t.Helper()
	before := counts()
	publish(t, ctx, rdb, keys, With(envelope, changes))
	waitFor(t, 30*time.Second, "the envelope to be discarded", func() bool {
		return counts().Discarded.Total == before.Discarded.Total+1
	})
}

// publish marshals one envelope and appends it to the harness pipeline's stream.
func publish(t *testing.T, ctx context.Context, rdb *goredis.Client, keys redis.Keys, envelope map[string]any) {
	t.Helper()
	body, err := Marshal(envelope)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if _, err := Publish(ctx, rdb, keys, Pipeline, body); err != nil {
		t.Fatalf("Publish: %v", err)
	}
}

func fixtureApp(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not locate the harness source")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	fixture := filepath.Join(root, "tests", "fixtures", "laravel-app")
	if _, err := os.Stat(filepath.Join(fixture, "vendor", "autoload.php")); err != nil {
		t.Skipf("the fixture application's dependencies are not installed; run: cd %s && composer install", fixture)
	}
	return fixture
}

func phpBinary(t *testing.T) string {
	t.Helper()
	php, err := exec.LookPath("php")
	if err != nil {
		t.Skipf("php is not on PATH: %v", err)
	}
	abs, err := filepath.Abs(php)
	if err != nil {
		t.Fatalf("resolve php: %v", err)
	}
	return abs
}

func buildBinary(t *testing.T) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	binary := filepath.Join(t.TempDir(), "gohorizon")
	cmd := exec.Command("go", "build", "-o", binary, "./cmd/gohorizon")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/gohorizon: %v\n%s", err, out)
	}
	return binary
}

type configInput struct {
	listen, redisAddr, fixture, php string
	redisDB                         int
	// dsnFile, when set, is the secret file the service reads the application's DSN from; otherwise the
	// config names the DSN's environment variable.
	dsnFile string
}

// The harness has one viewer account, so the listing route is mounted and a test can read it through a
// session. The key only signs this run's sessions; it is a fixed value because nothing outside the test reads it.
const (
	HarnessOperator      = "harness-viewer"
	HarnessSessionKeyEnv = "GOHORIZON_HARNESS_SESSION_KEY"
	harnessPassword      = "harness-viewer-password"
	harnessSessionKey    = "gohorizon-harness-session-key-0123456789abcdef"
)

func passwordHash(t *testing.T) string {
	t.Helper()
	hash, err := auth.HashPassword(harnessPassword)
	if err != nil {
		t.Fatalf("hash the harness password: %v", err)
	}
	return hash
}

// writeConfig writes the service's config: the harness application, its native pipeline writing the
// harness table through the service's own DSN, and an idle PHP supervisor the launch requires.
func writeConfig(t *testing.T, dir string, in configInput) string {
	t.Helper()
	src := fmt.Sprintf(`version: 1

server:
  listen: %q
  metrics: true
  auth:
    session_key_env: %s
    session_hours: 1
    users:
      - name: %s
        password_hash: %q
        role: %s

storage:
  driver: sqlite
  path: %q

redis:
  address: %q
  db: %d
  password_env: GOHORIZON_HARNESS_REDIS_PASSWORD

applications:
  - id: %s
    name: GoHorizon native harness
    path: %q
    php: %q
    artisan: artisan
    environment: %s
    redis_connection: redis
    database:
      %s
    pipelines:
      - name: %s
        handlers: [provider.fetch-and-store]
        table: %s
        concurrency: 2
        claim_idle_seconds: %d
    supervisors:
      - id: idle
        queues:
          - %s
        balance:
          strategy: fixed
        workers:
          min: 1
          max: 1
        worker:
          sleep: 1
          tries: 1
          timeout: 4
          memory: 128
        shutdown_grace: 8
        restart_backoff: 1
`, in.listen, HarnessSessionKeyEnv, HarnessOperator, passwordHash(t), auth.RoleViewer,
		filepath.Join(dir, "metrics.db"), in.redisAddr, in.redisDB,
		Application, in.fixture, in.php, Environment, databaseSource(in.dsnFile),
		Pipeline, harnessTable, harnessClaimIdleSeconds, harnessIdleQueue)

	path := filepath.Join(dir, "gohorizon.yaml")
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

// databaseSource is the config line that names where the service reads the application's DSN.
func databaseSource(dsnFile string) string {
	if dsnFile != "" {
		return fmt.Sprintf("dsn_file: %q", dsnFile)
	}
	return "dsn_env: GOHORIZON_HARNESS_APP_DSN"
}

// startService runs the built binary with the config, and returns the process so the test can stop
// it. Its output is kept and printed when the test fails.
func startService(t *testing.T, binary, config, listen, redisAddr string, redisDB int) *exec.Cmd {
	t.Helper()
	var output bytes.Buffer
	cmd := exec.Command(binary, "run", "-config", config)
	cmd.Stdout = &output
	cmd.Stderr = &output
	cmd.Env = append(os.Environ(), serviceEnv(redisAddr, redisDB)...)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start gohorizon: %v", err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("gohorizon output:\n%s", output.String())
		}
		if cmd.Process != nil && cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return cmd
}

func stopService(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal gohorizon: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("gohorizon did not stop within 30s of an interrupt")
	}
}

// serviceEnv is what the PHP worker of the idle supervisor reads. The service never reads these; the
// fixture's artisan does, so it boots against the same Redis.
func serviceEnv(redisAddr string, redisDB int) []string {
	host, port, _ := net.SplitHostPort(redisAddr)
	return []string{
		HarnessSessionKeyEnv + "=" + harnessSessionKey,
		"APP_NAME=" + Application,
		"APP_ENV=" + Environment,
		"APP_KEY=base64:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
		"QUEUE_CONNECTION=redis",
		"QUEUE_FAILED_DRIVER=null",
		"REDIS_CLIENT=predis",
		"REDIS_HOST=" + host,
		"REDIS_PORT=" + port,
		"REDIS_DB=" + strconv.Itoa(redisDB),
		"CACHE_STORE=file",
		"SESSION_DRIVER=file",
		"LOG_CHANNEL=errorlog",
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pick a port: %v", err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	return addr
}

func waitForHealth(t *testing.T, base string, cookies []*http.Cookie) {
	t.Helper()
	waitFor(t, 60*time.Second, "gohorizon to answer its health report", func() bool {
		resp, err := getWithCookies(base+"/api/v1/health", cookies)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
}

// readCounts returns the harness pipeline's lifetime counters from the health report.
func readCounts(t *testing.T, base string, cookies []*http.Cookie) pipelineCounts {
	t.Helper()
	resp, err := getWithCookies(base+"/api/v1/health", cookies)
	if err != nil {
		t.Fatalf("health: %v", err)
	}
	defer resp.Body.Close()
	var report healthReport
	if err := json.NewDecoder(resp.Body).Decode(&report); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	for _, pipeline := range report.Jobs {
		if pipeline.Pipeline == Pipeline {
			return pipeline
		}
	}
	return pipelineCounts{Pipeline: Pipeline}
}

// waitFor polls the condition until it holds, and fails the test when the timeout passes first.
func waitFor(t *testing.T, timeout time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", timeout, what)
}

func openDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// createTable makes the harness table with the columns and unique key the sink writes to (§7 and
// internal/jobs/provider/mysql_test.go). The owner creates it; the service's user has no DDL.
func createTable(t *testing.T, ctx context.Context, owner *sql.DB) {
	t.Helper()
	if _, err := owner.ExecContext(ctx, "DROP TABLE IF EXISTS `"+harnessTable+"`"); err != nil {
		t.Fatalf("drop the harness table: %v", err)
	}
	if _, err := owner.ExecContext(ctx, "CREATE TABLE `"+harnessTable+"` ("+
		"idempotency_key VARCHAR(200) NOT NULL PRIMARY KEY,"+
		"source VARCHAR(200) NOT NULL,"+
		"record_id VARCHAR(200) NOT NULL,"+
		"payload JSON NOT NULL,"+
		"observed_at DATETIME(6) NOT NULL"+
		")"); err != nil {
		t.Fatalf("create the harness table: %v", err)
	}
}

func dropTable(owner *sql.DB) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _ = owner.ExecContext(ctx, "DROP TABLE IF EXISTS `"+harnessTable+"`")
}

func countRows(t *testing.T, ctx context.Context, app *sql.DB, key string) int {
	t.Helper()
	var n int
	if err := app.QueryRowContext(ctx, "SELECT COUNT(*) FROM `"+harnessTable+"` WHERE idempotency_key = ?", key).Scan(&n); err != nil {
		t.Fatalf("count rows for %s: %v", key, err)
	}
	return n
}

// cleanRedis removes only the harness application's keys. It never flushes the database, because the
// Redis is shared with other services on this machine.
func cleanRedis(t *testing.T, ctx context.Context, rdb *goredis.Client) {
	t.Helper()
	prefix := "gohorizon:" + Application + ":" + Environment + ":"
	iter := rdb.Scan(ctx, 0, prefix+"*", 500).Iterator()
	var found []string
	for iter.Next(ctx) {
		found = append(found, iter.Val())
	}
	if err := iter.Err(); err != nil {
		t.Fatalf("scan harness keys: %v", err)
	}
	if len(found) > 0 {
		if err := rdb.Del(ctx, found...).Err(); err != nil {
			t.Fatalf("delete harness keys: %v", err)
		}
	}
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
