//go:build rehearsal

// Package rehearsal is the repo-owned rehearsal fixture: it replays the scrape-level shape of the
// lock-loss gaps against the shipped rules, through a real Prometheus and Alertmanager, so the
// numbers the ADR and the runbook quote can be reproduced by anyone rather than trusted from a
// commit message. It is behind a build tag because it starts three processes and runs for minutes;
// `go test ./...` does not touch it (README.md has the command).
package rehearsal

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeTarget is the supervisor this fixture observes: the scrape shape of one, with the numbers the
// real service would publish. The rehearsal controls when it answers and what it says, which is what
// makes a life shorter than the scrape interval reproducible.
type fakeTarget struct {
	mu          sync.Mutex
	up          bool
	startedAt   int64
	starts      int
	lossCount   int
	lastLoss    int64
	lockHeld    bool
	unconfirmed int

	// lastScrape is when Prometheus last asked, whether the answer was a scrape or a refusal. The
	// rehearsals time their lives against it rather than against the clock: a life placed in a known
	// gap cannot be caught by a scrape, while one placed by wall clock can.
	lastScrape time.Time
}

func (f *fakeTarget) setUp(up bool, starts int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.up = up
	f.starts = starts
	if up {
		f.startedAt = time.Now().Unix()
	}
}

func (f *fakeTarget) setLoss(count int, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lossCount = count
	f.lastLoss = at.Unix()
}

func (f *fakeTarget) setLock(held bool, unconfirmed int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lockHeld = held
	f.unconfirmed = unconfirmed
}

// ServeHTTP answers a scrape while the life is up and refuses it otherwise, which is exactly what a
// process that is not running does to a scrape. A refused scrape is `up 0`; it is not the absence of
// a target.
func (f *fakeTarget) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.lastScrape = time.Now()
	up, startedAt, starts := f.up, f.startedAt, f.starts
	lossCount, lastLoss := f.lossCount, f.lastLoss
	held, unconfirmed := f.lockHeld, f.unconfirmed
	f.mu.Unlock()
	if !up {
		http.Error(w, "not running", http.StatusServiceUnavailable)
		return
	}
	heldValue := 0
	if held {
		heldValue = 1
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	fmt.Fprintf(w, `# HELP gohorizon_up 1 while GoHorizon answers a scrape.
# TYPE gohorizon_up gauge
gohorizon_up 1
# HELP gohorizon_process_start_time_seconds Unix seconds when this process started, unchanged until it restarts.
# TYPE gohorizon_process_start_time_seconds gauge
gohorizon_process_start_time_seconds %d
# HELP gohorizon_supervisor_starts_total Supervisor launches recorded for this application, kept across restarts.
# TYPE gohorizon_supervisor_starts_total counter
gohorizon_supervisor_starts_total %d
# HELP gohorizon_lock_held 1 when this instance holds the supervisor lock.
# TYPE gohorizon_lock_held gauge
gohorizon_lock_held %d
# HELP gohorizon_lock_unconfirmed_renewals renewals that could not confirm ownership.
# TYPE gohorizon_lock_unconfirmed_renewals gauge
gohorizon_lock_unconfirmed_renewals %d
# HELP gohorizon_lock_losses_total Ownership losses recorded for this application, kept across restarts.
# TYPE gohorizon_lock_losses_total counter
gohorizon_lock_losses_total %d
# HELP gohorizon_lock_last_loss_timestamp_seconds Unix seconds of the last recorded ownership loss.
# TYPE gohorizon_lock_last_loss_timestamp_seconds gauge
gohorizon_lock_last_loss_timestamp_seconds %d
`, startedAt, starts, heldValue, unconfirmed, lossCount, lastLoss)
}

// waitScrape waits for the next scrape attempt and returns its instant, which is the edge a life has
// to fall after and the next one has to come after the life.
func (f *fakeTarget) waitScrape(t *testing.T, within time.Duration) time.Time {
	t.Helper()
	began := time.Now()
	deadline := began.Add(within)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		at := f.lastScrape
		f.mu.Unlock()
		if at.After(began) {
			return at
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("no scrape arrived within %s", within)
	return time.Time{}
}

// env is one rehearsal: a target, a throwaway Prometheus and Alertmanager, and the shipped rules.
type env struct {
	target   *fakeTarget
	promURL  string
	amURL    string
	delivers *atomic.Int64
}

// bin returns the value of an environment variable, or the default the rehearsals used.
func bin(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// freePort reserves a port for a process that is about to be started. The listener is closed first,
// which is a race no test on one machine has lost: nothing else binds it in between.
func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve a port: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

// startEnv starts the stack for one rehearsal. scrapeEvery is the interval the gap needs: a short
// one for a burst that lands between scrapes, a long one for lives shorter than a scrape.
func startEnv(t *testing.T, scrapeEvery time.Duration) *env {
	t.Helper()
	prometheus := bin("PROMETHEUS_BIN", "/tmp/prometheus-3.16.0.linux-amd64/prometheus")
	alertmanager := bin("ALERTMANAGER_BIN", "/tmp/alertmanager-0.28.1.linux-amd64/alertmanager")
	redisServer := bin("REDIS_SERVER_BIN", "redis-server")
	for _, path := range []string{prometheus, alertmanager} {
		if _, err := os.Stat(path); err != nil {
			t.Skipf("rehearsal binaries are not installed (%s); see tests/rehearsal/README.md", path)
		}
	}
	if _, err := exec.LookPath(redisServer); err != nil {
		t.Skipf("redis-server is not on PATH; see tests/rehearsal/README.md")
	}
	rules, err := filepath.Abs("../../deployments/prometheus/gohorizon.rules.yml")
	if err != nil {
		t.Fatalf("resolve the shipped rules: %v", err)
	}
	if _, err := os.Stat(rules); err != nil {
		t.Fatalf("shipped rules at %s: %v", rules, err)
	}

	dir := t.TempDir()
	target := &fakeTarget{lockHeld: true, starts: 1, startedAt: time.Now().Unix()}
	targetServer := httptest.NewServer(target)
	t.Cleanup(targetServer.Close)

	// The webhook sink is in-process, so a delivery is a counter rather than a file to parse.
	delivers := &atomic.Int64{}
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
		delivers.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(sink.Close)

	redisPort := freePort(t)
	redis := exec.Command(redisServer, "--port", fmt.Sprint(redisPort), "--dir", dir,
		"--save", "", "--appendonly", "no")
	redis.Stdout, redis.Stderr = io.Discard, io.Discard
	if err := redis.Start(); err != nil {
		t.Fatalf("start redis-server: %v", err)
	}
	t.Cleanup(func() { _ = redis.Process.Kill(); _, _ = redis.Process.Wait() })

	amPort, promPort := freePort(t), freePort(t)
	amConfig := filepath.Join(dir, "alertmanager.yml")
	writeFile(t, amConfig, fmt.Sprintf(`route:
  receiver: sink
  group_by: [alertname]
  group_wait: 0s
  group_interval: 5s
  repeat_interval: 1h
receivers:
  - name: sink
    webhook_configs:
      - url: %q
        send_resolved: true
`, sink.URL+"/hook"))

	amLog, err := os.Create(filepath.Join(dir, "alertmanager.log"))
	if err != nil {
		t.Fatalf("create the alertmanager log: %v", err)
	}
	t.Cleanup(func() { _ = amLog.Close() })
	am := exec.Command(alertmanager, "--config.file="+amConfig,
		"--storage.path="+filepath.Join(dir, "am"),
		"--web.listen-address=127.0.0.1:"+fmt.Sprint(amPort),
		"--cluster.listen-address=")
	am.Stdout, am.Stderr = amLog, amLog
	if err := am.Start(); err != nil {
		t.Fatalf("start alertmanager: %v", err)
	}
	t.Cleanup(func() { _ = am.Process.Kill(); _, _ = am.Process.Wait() })

	promConfig := filepath.Join(dir, "prometheus.yml")
	writeFile(t, promConfig, fmt.Sprintf(`global:
  scrape_interval: %s
  evaluation_interval: 2s
rule_files:
  - %q
alerting:
  alertmanagers:
    - static_configs:
        - targets: ["127.0.0.1:%d"]
scrape_configs:
  - job_name: gohorizon
    scrape_timeout: %s
    static_configs:
      - targets: ["%s"]
`, scrapeEvery, rules, amPort, timeoutFor(scrapeEvery), strings.TrimPrefix(targetServer.URL, "http://")))

	promLog, err := os.Create(filepath.Join(dir, "prometheus.log"))
	if err != nil {
		t.Fatalf("create the prometheus log: %v", err)
	}
	t.Cleanup(func() { _ = promLog.Close() })
	prom := exec.Command(prometheus, "--config.file="+promConfig,
		"--storage.tsdb.path="+filepath.Join(dir, "prom"),
		"--web.listen-address=127.0.0.1:"+fmt.Sprint(promPort),
		"--storage.tsdb.retention.time=1h")
	prom.Stdout, prom.Stderr = promLog, promLog
	if err := prom.Start(); err != nil {
		t.Fatalf("start prometheus: %v", err)
	}
	t.Cleanup(func() { _ = prom.Process.Kill(); _, _ = prom.Process.Wait() })

	e := &env{
		target:   target,
		promURL:  "http://127.0.0.1:" + fmt.Sprint(promPort),
		amURL:    "http://127.0.0.1:" + fmt.Sprint(amPort),
		delivers: delivers,
	}
	waitHTTP(t, e.promURL+"/-/ready", filepath.Join(dir, "prometheus.log"))
	waitHTTP(t, e.amURL+"/-/ready", filepath.Join(dir, "alertmanager.log"))
	return e
}

// timeoutFor is half the scrape interval in whole seconds: Prometheus's duration parser takes no
// fractional unit, so a 5s interval gets a 2s timeout rather than one it refuses to load.
func timeoutFor(scrapeEvery time.Duration) string {
	timeout := int(scrapeEvery / (2 * time.Second))
	if timeout < 1 {
		timeout = 1
	}
	return fmt.Sprintf("%ds", timeout)
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func waitHTTP(t *testing.T, url, logPath string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		response, err := http.Get(url)
		if err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("%s never became ready; %s says:\n%s", url, logPath, tail(t, logPath))
}

// tail is the end of a process log, so a startup failure names its own cause instead of a
// readiness timeout.
func tail(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		return "(no log: " + err.Error() + ")"
	}
	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	if len(lines) > 15 {
		lines = lines[len(lines)-15:]
	}
	return strings.Join(lines, "\n")
}

// query reads the one sample of a PromQL instant query, and fails when the query has none: a
// rehearsal that asserts nothing is worse than one that does not run.
func (e *env) query(t *testing.T, expr string) float64 {
	t.Helper()
	body := e.get(t, e.promURL+"/api/v1/query?query="+urlQueryEscape(expr))
	var answer struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Value []any `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode %s: %v", expr, err)
	}
	if len(answer.Data.Result) == 0 {
		t.Fatalf("query %s returned no samples", expr)
	}
	value, ok := answer.Data.Result[0].Value[1].(string)
	if !ok {
		t.Fatalf("query %s returned %v", expr, answer.Data.Result[0].Value)
	}
	var number float64
	if _, err := fmt.Sscan(value, &number); err != nil {
		t.Fatalf("query %s value %q: %v", expr, value, err)
	}
	return number
}

// queryMaybe reads a query that is allowed to have no sample: the residual of the launch counter is
// exactly that, a series with one sample and therefore no delta to return.
func (e *env) queryMaybe(t *testing.T, expr string) (float64, bool) {
	t.Helper()
	body := e.get(t, e.promURL+"/api/v1/query?query="+urlQueryEscape(expr))
	var answer struct {
		Data struct {
			Result []struct {
				Value []any `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode %s: %v", expr, err)
	}
	if len(answer.Data.Result) == 0 {
		return 0, false
	}
	value, ok := answer.Data.Result[0].Value[1].(string)
	if !ok {
		return 0, false
	}
	var number float64
	if _, err := fmt.Sscan(value, &number); err != nil {
		t.Fatalf("query %s value %q: %v", expr, value, err)
	}
	return number, true
}

// alertState is the state Prometheus reports for an alert, "" when it has none: pending and firing
// are different answers, and a rehearsal asserts the one its hold allows.
func (e *env) alertState(t *testing.T, name string) string {
	t.Helper()
	body := e.get(t, e.promURL+"/api/v1/alerts")
	var answer struct {
		Data struct {
			Alerts []struct {
				Labels map[string]string `json:"labels"`
				State  string            `json:"state"`
			} `json:"alerts"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode alerts: %v", err)
	}
	for _, alert := range answer.Data.Alerts {
		if alert.Labels["alertname"] == name {
			return alert.State
		}
	}
	return ""
}

func (e *env) get(t *testing.T, url string) []byte {
	t.Helper()
	response, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read %s: %v", url, err)
	}
	return body
}

func urlQueryEscape(value string) string {
	replacer := strings.NewReplacer(" ", "%20", "\"", "%22", "{", "%7B", "}", "%7D",
		"[", "%5B", "]", "%5D", "(", "%28", ")", "%29", ",", "%2C", "=", "%3D", ">", "%3E")
	return replacer.Replace(value)
}

// waitFor polls a condition and fails with what was measured when it never held.
func (e *env) waitFor(t *testing.T, within time.Duration, condition func() bool, describe string) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("never held within %s: %s", within, describe)
}
