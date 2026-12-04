//go:build rehearsal

package rehearsal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// The application the real-binary rehearsals supervise. It is the repository's fixture app, the
// same one the acceptance suite runs, so the supervisor refuses nothing at launch and the workers
// are real PHP processes rather than stubs.
const (
	realApplication = "gohorizon-rehearsal"
	realEnvironment = "rehearsal"
	realQueue       = "gohorizon-rehearsal"
)

// repoRoot is the module root, for `go build` and for the fixture application's path.
func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not locate the rehearsal source")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// buildBinary compiles the real command, because these two gaps are about what the supervisor does
// under a failure — the fence, the write it starts, and the drain beside it — not about what a
// scripted target can be made to say.
func buildBinary(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "gohorizon")
	cmd := exec.Command("go", "build", "-o", binary, "./cmd/gohorizon")
	cmd.Dir = repoRoot(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/gohorizon: %v\n%s", err, out)
	}
	return binary
}

// writeSupervisorConfig writes a gohorizon.yaml that supervises the fixture application against
// this rehearsal's Redis, on listen, and returns its path.
func writeSupervisorConfig(t *testing.T, dir, redisAddr, listen string) string {
	t.Helper()
	root := repoRoot(t)
	fixture := filepath.Join(root, "tests", "fixtures", "laravel-app")
	if _, err := os.Stat(filepath.Join(fixture, "vendor", "autoload.php")); err != nil {
		t.Skipf("the fixture application's dependencies are not installed; run: cd %s && composer install", fixture)
	}
	php, err := exec.LookPath("php")
	if err != nil {
		t.Skipf("php is not on PATH: %v", err)
	}
	php, err = filepath.Abs(php)
	if err != nil {
		t.Fatalf("resolve php path: %v", err)
	}

	src := fmt.Sprintf(`version: 1

server:
  listen: %q
  metrics: true

storage:
  driver: sqlite
  path: %q

redis:
  address: %q
  password_env: GOHORIZON_REDIS_PASSWORD
  db: 15

applications:
  - id: %s
    name: GoHorizon rehearsal fixture
    path: %q
    php: %q
    artisan: artisan
    environment: %s
    redis_connection: redis
    supervisors:
      - id: rehearsal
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
        # The launch refuses a grace period that cannot outlast a worker's timeout and sleep, so this
        # is the smallest valid one: the rehearsal is about what happens to the loss write, not
        # about how long a worker may take to stop.
        shutdown_grace: 8
        restart_backoff: 1
`, listen, filepath.Join(dir, "metrics.db"), redisAddr, realApplication, fixture, php, realEnvironment, realQueue)

	path := filepath.Join(dir, "gohorizon.yaml")
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatalf("write the supervisor config: %v", err)
	}
	return path
}

// supervisorEnv is what the fixture application reads: its identity, the queue connection, and the
// Redis (through the rehearsal's proxy) this run supervises. The worker inherits the same
// environment, so a silent control plane is the same outage for both halves of the process.
func supervisorEnv(redisAddr string) []string {
	host, port, err := net.SplitHostPort(redisAddr)
	if err != nil {
		panic("the rehearsal's Redis address is not host:port: " + err.Error())
	}
	return append(os.Environ(),
		"APP_NAME="+realApplication,
		"APP_ENV="+realEnvironment,
		"APP_KEY=base64:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
		"QUEUE_CONNECTION=redis",
		"QUEUE_FAILED_DRIVER=null",
		"REDIS_CLIENT=predis",
		"REDIS_HOST="+host,
		"REDIS_PORT="+port,
		"REDIS_DB=15",
		"CACHE_STORE=file",
		"SESSION_DRIVER=file",
		"LOG_CHANNEL=errorlog",
		"GOHORIZON_APPLICATION="+realApplication,
		"GOHORIZON_ENVIRONMENT="+realEnvironment,
		"GOHORIZON_REDIS_CONNECTION=default",
		"GOHORIZON_TELEMETRY_BATCH=1",
		// Above worker.timeout, which the launch preflight enforces.
		"REDIS_QUEUE_RETRY_AFTER=10",
	)
}

// supervisor is one running copy of the real binary, with its own log so a rehearsal can wait for
// the fence line and read what the exit did or did not record.
type supervisor struct {
	cmd     *exec.Cmd
	logPath string
	done    chan struct{}
	waitErr error
}

func startSupervisor(t *testing.T, binary, configPath, redisAddr string) *supervisor {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "gohorizon.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("create the supervisor log: %v", err)
	}
	cmd := exec.Command(binary, "run", "-config", configPath)
	cmd.Dir = repoRoot(t)
	cmd.Env = supervisorEnv(redisAddr)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		t.Fatalf("start gohorizon: %v", err)
	}
	s := &supervisor{cmd: cmd, logPath: logPath, done: make(chan struct{})}
	go func() {
		s.waitErr = cmd.Wait()
		_ = logFile.Close()
		close(s.done)
	}()
	t.Cleanup(func() {
		select {
		case <-s.done:
		default:
			_ = cmd.Process.Kill()
			<-s.done
		}
	})
	return s
}

// wait returns the process's own exit result: a rehearsal asserts the signal, not only that the
// process is gone.
func (s *supervisor) wait(t *testing.T, within time.Duration) error {
	t.Helper()
	select {
	case <-s.done:
		return s.waitErr
	case <-time.After(within):
		t.Fatalf("the supervisor was still running after %s; %s says:\n%s", within, s.logPath, tail(t, s.logPath))
		return nil
	}
}

func (s *supervisor) kill(t *testing.T) {
	t.Helper()
	if err := s.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("kill the supervisor: %v", err)
	}
	_ = s.wait(t, 20*time.Second)
}

// waitLog waits for a line the rehearsal needs to have happened — the fence, in both scenarios —
// and fails with the log's tail when it never appears.
func (s *supervisor) waitLog(t *testing.T, line string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if strings.Contains(s.read(t), line) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the log never said %q within %s; %s says:\n%s", line, within, s.logPath, tail(t, s.logPath))
}

func (s *supervisor) read(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile(s.logPath)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read the supervisor log: %v", err)
	}
	return string(body)
}

// waitHealthy waits for the API the scrape comes from, so the first scrape is not a race with the
// listener.
func waitHealthy(t *testing.T, base string, supervisor *supervisor) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		response, err := http.Get(base + "/api/v1/health")
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s/api/v1/health never answered; %s says:\n%s", base, supervisor.logPath, tail(t, supervisor.logPath))
}

// lossRecorded reads the durable record straight from Redis, which is the only place a loss that
// nobody could scrape would survive (docs/adr/0004). It asks for the loss fields rather than the key:
// the launch count shares the hash, so a supervisor that started normally has already created it.
func (e *env) lossRecorded(t *testing.T) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := goredis.NewClient(&goredis.Options{Addr: e.redisAddr, DB: 15, DialTimeout: time.Second})
	defer func() { _ = client.Close() }()
	values, err := client.HMGet(ctx, "gohorizon:"+realApplication+":"+realEnvironment+":coord:lock:supervisor:loss",
		"count", "at").Result()
	if err != nil {
		t.Fatalf("read the loss record: %v", err)
	}
	if len(values) != 2 {
		return false
	}
	count, _ := values[0].(string)
	at, _ := values[1].(string)
	return count != "" || at != ""
}

// proxy is the control plane a rehearsal can make silent. It forwards to the rehearsal's Redis until
// it is told not to, and then it reads the client's bytes and drops them: the connection stays open,
// the command is never answered, and — unlike a frozen Redis, which applies whatever reached its
// socket buffer once it resumes — nothing the supervisor wrote can land later. That difference is
// what makes "no record was written" a fact the fixture asserts rather than a race it observes.
type proxy struct {
	upstream string
	listener net.Listener
	silent   atomic.Bool
}

func startProxy(t *testing.T, upstream string) *proxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("start the control-plane proxy: %v", err)
	}
	p := &proxy{upstream: upstream, listener: listener}
	t.Cleanup(func() { _ = listener.Close() })
	go p.serve()
	return p
}

func (p *proxy) addr() string { return p.listener.Addr().String() }

func (p *proxy) serve() {
	for {
		conn, err := p.listener.Accept()
		if err != nil {
			return
		}
		go p.handle(conn)
	}
}

func (p *proxy) handle(client net.Conn) {
	upstream, err := net.Dial("tcp", p.upstream)
	if err != nil {
		_ = client.Close()
		return
	}
	go func() {
		_, _ = io.Copy(client, upstream)
		_ = client.Close()
	}()
	buffer := make([]byte, 32*1024)
	for {
		read, err := client.Read(buffer)
		if read > 0 {
			// Silent: the bytes are the supervisor's attempt and they stop here.
			if p.silent.Load() {
				continue
			}
			if _, writeErr := upstream.Write(buffer[:read]); writeErr != nil {
				break
			}
		}
		if err != nil {
			break
		}
	}
	_ = upstream.Close()
	_ = client.Close()
}
