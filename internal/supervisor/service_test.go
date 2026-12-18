package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gohorizon/gohorizon/internal/adapter"
	"github.com/gohorizon/gohorizon/internal/audit"
	"github.com/gohorizon/gohorizon/internal/config"
	"github.com/gohorizon/gohorizon/internal/errtext"
	"github.com/gohorizon/gohorizon/internal/health"
	"github.com/gohorizon/gohorizon/internal/jobs/provider"
	"github.com/gohorizon/gohorizon/internal/metrics"
	"github.com/gohorizon/gohorizon/internal/process"
	"github.com/gohorizon/gohorizon/internal/redis"
	"github.com/gohorizon/gohorizon/internal/telemetry"
	jobsapi "github.com/gohorizon/gohorizon/pkg/jobs"
	goredis "github.com/redis/go-redis/v9"
)

// TestCapabilitiesHelperProcess stands in for the application's `php artisan`. It
// answers the capabilities probe, and when it is asked for queue:work it records the
// spawn attempt (so a test can prove the preflight refused before any worker existed)
// or, when a worker exit trigger is configured, acts as the end-to-end test's worker.
func TestCapabilitiesHelperProcess(t *testing.T) {
	payload, ok := os.LookupEnv("GOHORIZON_TEST_CAPABILITIES")
	if !ok {
		t.Skip("helper process only; launched by the supervisor tests")
	}
	for _, arg := range os.Args[1:] {
		if arg != "queue:work" {
			continue
		}
		if path := os.Getenv("GOHORIZON_TEST_SPAWN_FILE"); path != "" {
			_ = os.WriteFile(path, []byte(strings.Join(os.Args, " ")), 0o600)
		}
		// The worker stays up until the test triggers its exit, so the stop reason can
		// arrive while this worker still owns the slot.
		if trigger := os.Getenv("GOHORIZON_TEST_WORKER_EXIT"); trigger != "" {
			deadline := time.Now().Add(30 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(trigger); err == nil {
					os.Exit(1) // the status Laravel uses for both a timeout and an error
				}
				time.Sleep(5 * time.Millisecond)
			}
			os.Exit(2)
		}
		os.Exit(0)
	}
	os.Stdout.WriteString(payload)
	os.Exit(0)
}

func preflightConfig(t *testing.T, timeout int) *config.Config {
	t.Helper()
	return &config.Config{
		Version: 1,
		Server:  config.Server{Listen: "127.0.0.1:8090"},
		Storage: config.Storage{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "gohorizon.db")},
		// An unreachable Redis keeps a passing preflight from opening a real
		// connection: New fails at the ping, which is the signal that the preflight
		// let it through.
		Redis: config.Redis{Address: "127.0.0.1:1", PasswordEnv: "GOHORIZON_TEST_REDIS_PASSWORD"},
		Applications: []config.Application{{
			ID:              "production",
			Name:            "Test Application",
			Path:            t.TempDir(),
			PHP:             os.Args[0],
			Artisan:         "-test.run=TestCapabilitiesHelperProcess",
			Environment:     "production",
			RedisConnection: "redis",
			Supervisors: []config.Supervisor{{
				ID:             "default-supervisor",
				Queues:         []string{"default"},
				Workers:        config.Workers{Min: 1, Max: 1},
				Worker:         config.Worker{Sleep: 3, Tries: 1, Timeout: timeout, Memory: "128"},
				ShutdownGrace:  120,
				RestartBackoff: 5,
			}},
		}},
	}
}

func capabilitiesPayload(retryAfter string) string {
	return `{"schema":1,"package":"gohorizon/laravel","queue":{"default_connection":"redis",` +
		`"connections":{"redis":{"driver":"redis","retry_after":` + retryAfter + `}}},` +
		`"runtime":{"pcntl":true,"posix":true}}`
}

func TestNewRefusesToSpawnWithAnUnsafeTimeout(t *testing.T) {
	spawned := filepath.Join(t.TempDir(), "spawned")
	t.Setenv("GOHORIZON_TEST_CAPABILITIES", capabilitiesPayload("60"))
	t.Setenv("GOHORIZON_TEST_SPAWN_FILE", spawned)

	// timeout: 60 against retry_after: 60 — the reservation would expire while the
	// job is still running.
	_, err := New(context.Background(), preflightConfig(t, 60), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil {
		t.Fatal("New accepted worker.timeout == retry_after")
	}
	if !strings.Contains(err.Error(), "retry_after") || !strings.Contains(err.Error(), "refusing to start") {
		t.Errorf("error = %q, want a startup refusal naming retry_after", err)
	}
	if _, statErr := os.Stat(spawned); statErr == nil {
		t.Fatal("a queue:work process was spawned despite the refused timeout configuration")
	}
}

// TestNewSkipsThePreflightForASchemaItDoesNotUnderstand pins the one degradation that is not
// a probe failure: the application answered, but with a schema this service cannot read. Its
// fields may mean something else, so the launch checks are skipped rather than guessed from,
// and the endpoint publishes the deployment as read-only (docs/adr/0014).
func TestNewSkipsThePreflightForASchemaItDoesNotUnderstand(t *testing.T) {
	t.Setenv("GOHORIZON_TEST_CAPABILITIES",
		strings.Replace(capabilitiesPayload("60"), `"schema":1`, `"schema":2`, 1))

	// The timeout that TestNewRefusesToSpawnWithAnUnsafeTimeout refuses: if the preflight ran
	// against an unknown schema, this would be a startup refusal.
	_, err := New(context.Background(), preflightConfig(t, 60), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil {
		t.Fatal("New succeeded without Redis; the test expects the redis ping to fail")
	}
	if strings.Contains(err.Error(), "refusing to start") {
		t.Fatalf("a schema this service does not understand refused supervision: %v", err)
	}
	if !strings.Contains(err.Error(), "connect to redis") {
		t.Fatalf("error = %q, want the redis connection failure", err)
	}
}

func TestNewPassesPreflightForACompatibleLaunch(t *testing.T) {
	t.Setenv("GOHORIZON_TEST_CAPABILITIES", capabilitiesPayload("90"))

	_, err := New(context.Background(), preflightConfig(t, 60), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil {
		t.Fatal("New succeeded without Redis; the test expects the redis ping to fail")
	}
	// It must get past the preflight and fail on Redis, not be refused as incompatible.
	if strings.Contains(err.Error(), "refusing to start") {
		t.Fatalf("compatible capabilities were refused: %v", err)
	}
	if !strings.Contains(err.Error(), "connect to redis") {
		t.Fatalf("error = %q, want the redis connection failure", err)
	}
}

// scriptedProbe answers the capabilities probe from a queue of answers, so a test can watch the
// published descriptor change without a PHP application behind it.
type scriptedProbe struct {
	mu      sync.Mutex
	answers []probeAnswer
	reads   int
}

type probeAnswer struct {
	caps adapter.Capabilities
	err  error
}

func (p *scriptedProbe) Capabilities(context.Context) (adapter.Capabilities, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	answer := probeAnswer{}
	if len(p.answers) > 0 {
		answer, p.answers = p.answers[0], p.answers[1:]
	}
	p.reads++
	return answer.caps, answer.err
}

// readCount is how many times the probe was asked, which is what a stop has to end.
func (p *scriptedProbe) readCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reads
}

// TestProbeOncePublishesTheApplicationsNewAnswer is the repair without a restart: a deployment
// whose package is installed, or removed, while the service runs is presented as it is now. The
// published pair is replaced as a whole, and each change is recorded once rather than every
// interval.
func TestProbeOncePublishesTheApplicationsNewAnswer(t *testing.T) {
	unreadable := adapter.Capabilities{Schema: adapter.SchemaVersion + 1}
	readable := adapter.Capabilities{Schema: adapter.SchemaVersion, Package: "gohorizon/laravel"}

	probe := &scriptedProbe{answers: []probeAnswer{
		{caps: readable},
		{caps: unreadable},
	}}
	logs := &bytes.Buffer{}
	service := &Service{
		log:    slog.New(slog.NewJSONHandler(logs, nil)),
		appID:  "app",
		probe:  probe,
		probed: unreadable,
	}

	// The package was installed: what the endpoint publishes is now the answer it gave.
	service.probeOnce(context.Background())
	caps, err := service.Capabilities()
	if err != nil || caps.Schema != adapter.SchemaVersion || caps.Package != "gohorizon/laravel" {
		t.Fatalf("descriptor = %+v, %v; want the repaired answer", caps, err)
	}
	if !strings.Contains(logs.String(), "capabilities re-read") {
		t.Errorf("log = %q, want the repair recorded", logs.String())
	}

	// The package was upgraded past this service: read-only again. The read succeeded, so the
	// error stays nil and the schema is what the endpoint reports on, exactly as at startup.
	service.probeOnce(context.Background())
	if caps, err := service.Capabilities(); err != nil || caps.Supported() || caps.Schema != adapter.SchemaVersion+1 {
		t.Errorf("descriptor = %+v, %v; want the unreadable schema published", caps, err)
	}
	if !strings.Contains(logs.String(), "schema not understood") {
		t.Errorf("log = %q, want the schema change recorded", logs.String())
	}
}

// TestProbeKeepsTheLastAnswerThroughOneFailure is the debounce: a single failed re-read does not
// withdraw a readable descriptor. PHP can fail to answer once because the machine is busy, and
// the deployment that answered a moment ago is still the one being supervised.
func TestProbeKeepsTheLastAnswerThroughOneFailure(t *testing.T) {
	readable := adapter.Capabilities{Schema: adapter.SchemaVersion, Package: "gohorizon/laravel"}
	probe := &scriptedProbe{answers: []probeAnswer{
		{caps: readable},
		{err: errors.New("php artisan gohorizon:capabilities: signal: killed")},
	}}
	logs := &bytes.Buffer{}
	service := &Service{
		log:    slog.New(slog.NewJSONHandler(logs, nil)),
		appID:  "app",
		probe:  probe,
		probed: adapter.Capabilities{Schema: adapter.SchemaVersion + 1},
	}

	service.probeOnce(context.Background()) // the repair
	service.probeOnce(context.Background()) // the blip

	caps, err := service.Capabilities()
	if err != nil || !caps.Supported() || caps.Package != "gohorizon/laravel" {
		t.Fatalf("descriptor = %+v, %v; want the last answer kept through one failure", caps, err)
	}
	if !strings.Contains(logs.String(), "keeping the last answer") {
		t.Errorf("log = %q, want the kept answer recorded", logs.String())
	}
	if strings.Contains(logs.String(), "presented as read-only") {
		t.Errorf("log = %q, want no read-only state for a single failure", logs.String())
	}
}

// TestProbePublishesConsecutiveFailures is the other half of the debounce: an application that
// stops answering is read-only, and two failures in a row is it failing rather than a blip.
func TestProbePublishesConsecutiveFailures(t *testing.T) {
	readable := adapter.Capabilities{Schema: adapter.SchemaVersion, Package: "gohorizon/laravel"}
	probe := &scriptedProbe{answers: []probeAnswer{
		{err: errors.New("first read failed")},
		{err: errors.New("second read: could not open input file: artisan")},
	}}
	logs := &bytes.Buffer{}
	service := &Service{
		log:    slog.New(slog.NewJSONHandler(logs, nil)),
		appID:  "app",
		probe:  probe,
		probed: readable,
	}

	service.probeOnce(context.Background())
	if caps, err := service.Capabilities(); err != nil || !caps.Supported() {
		t.Fatalf("descriptor = %+v, %v; want the first failure kept off the descriptor", caps, err)
	}

	service.probeOnce(context.Background())
	caps, err := service.Capabilities()
	if err == nil || !strings.Contains(err.Error(), "artisan") {
		t.Fatalf("descriptor = %+v, %v; want the consecutive failure published", caps, err)
	}
	if !strings.Contains(logs.String(), "presented as read-only") {
		t.Errorf("log = %q, want the read-only state recorded", logs.String())
	}
}

// TestProbeAuditsADescriptorTransition is the line an operator looks for after the fact: when the
// deployment went read-only and why, when it came back, and when the package changed under a
// readable one. Nothing is recorded for an answer that says the same thing, so the trail is
// transitions rather than one line per interval (docs/adr/0014).
func TestProbeAuditsADescriptorTransition(t *testing.T) {
	readable := adapter.Capabilities{
		Schema: adapter.SchemaVersion, Package: "gohorizon/laravel", PackageVersion: "0.1.0",
	}
	upgraded := readable
	upgraded.PackageVersion = "0.2.0"
	unreadable := adapter.Capabilities{Schema: adapter.SchemaVersion + 1, Package: "gohorizon/laravel", PackageVersion: "0.2.0"}

	probe := &scriptedProbe{answers: []probeAnswer{
		{caps: upgraded},   // the package was upgraded
		{caps: unreadable}, // and now reports a schema this service cannot read
		{caps: upgraded},   // repaired
		{caps: upgraded},   // unchanged: no new record
	}}
	records := &bytes.Buffer{}
	service := &Service{
		log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		appID:   "app",
		probe:   probe,
		probed:  readable,
		auditor: audit.New(slog.New(slog.NewJSONHandler(records, nil))),
	}

	for i := 0; i < 4; i++ {
		service.probeOnce(context.Background())
	}

	lines := auditRecords(t, records.Bytes())
	if len(lines) != 3 {
		t.Fatalf("records = %d, want one per transition (%s)", len(lines), records)
	}
	for _, line := range lines {
		if line.Action != audit.ActionCapabilityChange || line.Outcome != audit.OutcomeChanged {
			t.Errorf("record = %+v, want the capabilities action and the changed outcome", line)
		}
		if line.User != "" {
			t.Errorf("record = %+v, want no actor: the service noticed the change", line)
		}
	}
	if !strings.Contains(lines[0].Detail, "0.1.0 -> gohorizon/laravel 0.2.0") {
		t.Errorf("first detail = %q, want the package upgrade", lines[0].Detail)
	}
	for _, want := range []string{"read-only", "schema 2", "schema 1"} {
		if !strings.Contains(lines[1].Detail, want) {
			t.Errorf("second detail = %q, want it to name %q", lines[1].Detail, want)
		}
	}
	if !strings.Contains(lines[2].Detail, "readable again") {
		t.Errorf("third detail = %q, want the repair", lines[2].Detail)
	}
}

// auditRecord is one line the audit logger wrote, as an operator selecting on `msg=audit` reads
// it.
type auditRecord struct {
	Action  string `json:"action"`
	Outcome string `json:"outcome"`
	Detail  string `json:"detail"`
	User    string `json:"user"`
}

func auditRecords(t *testing.T, data []byte) []auditRecord {
	t.Helper()

	var records []auditRecord
	for _, line := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var record auditRecord
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatalf("decode audit line %s: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

// TestStartupReadOnlyIsRecordedAndStamped is the restart case: a service that starts against a
// deployment it cannot read has already transitioned, so the launch probe is what records it and
// stamps the instant health publishes. A readable launch is the normal state and records
// nothing, so the trail stays transitions rather than one line per restart (docs/adr/0014).
func TestStartupReadOnlyIsRecordedAndStamped(t *testing.T) {
	records := &bytes.Buffer{}
	auditor := audit.New(slog.New(slog.NewJSONHandler(records, nil)))
	now := time.Now()

	unknown := adapter.Capabilities{Schema: adapter.SchemaVersion + 1, Package: "gohorizon/laravel"}
	if since := recordStartupReadOnly(auditor, unknown, nil, now); !since.Equal(now) {
		t.Errorf("read-only since = %v, want the launch instant %v", since, now)
	}

	lines := auditRecords(t, records.Bytes())
	if len(lines) != 1 {
		t.Fatalf("records = %d, want one for the read-only launch (%s)", len(lines), records)
	}
	line := lines[0]
	if line.Action != audit.ActionCapabilityChange || line.Outcome != audit.OutcomeChanged {
		t.Errorf("record = %+v, want the capabilities action and the changed outcome", line)
	}
	if line.User != "" {
		t.Errorf("record = %+v, want no actor: the service found the deployment this way", line)
	}
	for _, want := range []string{"started read-only", "schema 2", "schema 1"} {
		if !strings.Contains(line.Detail, want) {
			t.Errorf("detail = %q, want it to name %q", line.Detail, want)
		}
	}

	// A deployment that answered is not a transition, and stamping it would date a state the
	// deployment is not in.
	records.Reset()
	readable := adapter.Capabilities{Schema: adapter.SchemaVersion, Package: "gohorizon/laravel"}
	if since := recordStartupReadOnly(auditor, readable, nil, now); !since.IsZero() {
		t.Errorf("read-only since = %v, want none for a readable launch", since)
	}
	if records.Len() != 0 {
		t.Errorf("records = %q, want none for a readable launch", records)
	}
}

// TestReportPublishesWhenTheDeploymentWentReadOnly is the age of the state rather than of the
// loop: the instant is stamped by the transition, kept across re-reads that change only the
// reason, and cleared by the repair. A debounced single failure is not a transition, so it moves
// nothing — otherwise a blip would make the deployment look newly read-only (docs/adr/0014).
func TestReportPublishesWhenTheDeploymentWentReadOnly(t *testing.T) {
	readable := adapter.Capabilities{Schema: adapter.SchemaVersion, Package: "gohorizon/laravel"}
	probe := &scriptedProbe{answers: []probeAnswer{
		{err: errors.New("exit status 1: could not open input file: artisan")}, // debounced
		{err: errors.New("exit status 1: could not open input file: artisan")}, // published
		{err: errors.New("exit status 28: the command timed out")},             // same state, new reason
		{caps: readable}, // repaired
	}}
	service := &Service{
		cfg:      preflightConfig(t, 60),
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		consumer: &telemetry.Consumer{},
		appID:    "app",
		probe:    probe,
		probed:   readable,
		started:  time.Now(),
	}
	service.lockHeld = true

	if got := service.Report().Capabilities.ReadOnlySince; got != 0 {
		t.Fatalf("read_only_since = %d, want 0 for a readable deployment", got)
	}

	service.probeOnce(context.Background())
	if got := service.Report().Capabilities.ReadOnlySince; got != 0 {
		t.Errorf("read_only_since = %d, want 0 while the only failure is debounced", got)
	}

	before := time.Now().Unix()
	service.probeOnce(context.Background())
	report := service.Report()
	if report.Capabilities.Available {
		t.Fatal("available = true, want the second consecutive failure published")
	}
	since := report.Capabilities.ReadOnlySince
	if since < before || since > time.Now().Unix() {
		t.Fatalf("read_only_since = %d, want the instant the transition was published", since)
	}

	// A different wording of the same failure is not a new read-only state.
	service.probeOnce(context.Background())
	if got := service.Report().Capabilities.ReadOnlySince; got != since {
		t.Errorf("read_only_since = %d, want it kept at %d across an unchanged state", got, since)
	}

	service.probeOnce(context.Background())
	if got := service.Report().Capabilities.ReadOnlySince; got != 0 {
		t.Errorf("read_only_since = %d, want 0 after the repair", got)
	}
}

// TestReportPublishesWhenTheLoopLastAnswered is the staleness field: every other capabilities
// value describes the last answer, so a loop that stopped looks healthy. The launch read counts
// as the first answer, a failed read leaves the timestamp alone, and a read that answers with a
// schema this service cannot read still counts as a read — that failure is `available`'s to
// report (docs/adr/0014).
func TestReportPublishesWhenTheLoopLastAnswered(t *testing.T) {
	readable := adapter.Capabilities{Schema: adapter.SchemaVersion, Package: "gohorizon/laravel"}
	probe := &scriptedProbe{answers: []probeAnswer{
		{err: errors.New("exit status 1: could not open input file: artisan")}, // debounced
		{caps: adapter.Capabilities{Schema: adapter.SchemaVersion + 1}},        // an answer
	}}
	service := &Service{
		cfg:      preflightConfig(t, 60),
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		consumer: &telemetry.Consumer{},
		appID:    "app",
		probe:    probe,
		probed:   readable,
		started:  time.Now(),
	}
	service.lockHeld = true

	if got := service.Report().Capabilities.LastReadAt; got != 0 {
		t.Fatalf("last_read_at = %d, want 0 before any re-read answered", got)
	}

	// A read that failed answered nothing: moving the timestamp would hide a stopped loop.
	service.probeOnce(context.Background())
	if got := service.Report().Capabilities.LastReadAt; got != 0 {
		t.Errorf("last_read_at = %d, want 0 while the only read failed", got)
	}

	before := time.Now().Unix()
	service.probeOnce(context.Background())
	report := service.Report()
	if report.Capabilities.Available {
		t.Error("available = true, want false for a schema this service cannot read")
	}
	if report.Capabilities.LastReadAt < before || report.Capabilities.LastReadAt > time.Now().Unix() {
		t.Errorf("last_read_at = %d, want the answered read's time", report.Capabilities.LastReadAt)
	}
}

// TestProbePublishesAContradictionTheLaunchWouldHaveRefused is the preflight's second life: it ran
// once, at launch, so an application that lowers a retry_after under a worker's timeout while the
// pool runs is the same contradiction found late. It is published for an operator and left
// alone — the workers are running, and un-launching them is not something a health read may do
// (docs/adr/0014).
func TestProbePublishesAContradictionTheLaunchWouldHaveRefused(t *testing.T) {
	healthy := adapter.Capabilities{Schema: adapter.SchemaVersion, Package: "gohorizon/laravel"}
	healthy.Runtime.PCNTL = true // the retry_after is the contradiction this test is about
	healthy.Queue.Connections = map[string]adapter.Connection{"redis": {Driver: "redis", RetryAfter: 90}}
	contradicting := healthy
	contradicting.Queue.Connections = map[string]adapter.Connection{"redis": {Driver: "redis", RetryAfter: 30}}

	probe := &scriptedProbe{answers: []probeAnswer{{caps: contradicting}, {caps: healthy}}}
	service := &Service{
		cfg:      preflightConfig(t, 60),
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		consumer: &telemetry.Consumer{},
		appID:    "app",
		probe:    probe,
		probed:   healthy,
		started:  time.Now(),
	}
	service.lockHeld = true

	service.probeOnce(context.Background())

	report := service.Report()
	if report.Status != "ok" {
		t.Errorf("status = %q, want ok: the pool is still supervised", report.Status)
	}
	if !report.Capabilities.Available {
		t.Error("available = false, want the readable answer with a contradiction beside it")
	}
	for _, want := range []string{"retry_after", "worker.timeout", "30"} {
		if !strings.Contains(report.Capabilities.Contradiction, want) {
			t.Errorf("contradiction = %q, want it to name %q", report.Capabilities.Contradiction, want)
		}
	}
	// The descriptor carries the same sentence, so a page gated on it does not have to poll health
	// to say what the launch would have refused (docs/adr/0014).
	if got := service.CapabilityRead().Contradiction; got != report.Capabilities.Contradiction {
		t.Errorf("descriptor contradiction = %q, want the report's %q", got, report.Capabilities.Contradiction)
	}

	// The window widened again: the contradiction clears without a restart.
	service.probeOnce(context.Background())
	if report := service.Report(); report.Capabilities.Contradiction != "" {
		t.Errorf("contradiction = %q, want it cleared by the next answer", report.Capabilities.Contradiction)
	}
	if got := service.CapabilityRead().Contradiction; got != "" {
		t.Errorf("descriptor contradiction = %q, want it cleared with the report's", got)
	}
}

// TestProbeFailureStreakNeedsConsecutiveReads pins "consecutive": an answer between two failures
// resets the count, so an application that fails once in a while never goes read-only.
func TestProbeFailureStreakNeedsConsecutiveReads(t *testing.T) {
	readable := adapter.Capabilities{Schema: adapter.SchemaVersion, Package: "gohorizon/laravel"}
	probe := &scriptedProbe{answers: []probeAnswer{
		{err: errors.New("blip")},
		{caps: readable},
		{err: errors.New("another blip")},
	}}
	service := &Service{
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		appID:  "app",
		probe:  probe,
		probed: readable,
	}

	service.probeOnce(context.Background())
	service.probeOnce(context.Background())
	service.probeOnce(context.Background())

	caps, err := service.Capabilities()
	if err != nil || !caps.Supported() {
		t.Fatalf("descriptor = %+v, %v; want the answer kept: the failures were not consecutive", caps, err)
	}
}

// TestProbeLoopKeepsTheDescriptorCurrentUntilStopped proves the loop is what refreshes the
// answer while the service runs, and that it stops with the service rather than reading PHP
// forever.
func TestProbeLoopKeepsTheDescriptorCurrentUntilStopped(t *testing.T) {
	probe := &scriptedProbe{answers: []probeAnswer{
		{caps: adapter.Capabilities{Schema: adapter.SchemaVersion + 1}},
		{caps: adapter.Capabilities{Schema: adapter.SchemaVersion, Package: "gohorizon/laravel"}},
	}}
	service := &Service{
		log:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		appID:         "app",
		probe:         probe,
		probeInterval: 5 * time.Millisecond,
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.probeLoop(ctx)
	}()

	deadline := time.Now().Add(10 * time.Second)
	for {
		if caps, err := service.Capabilities(); err == nil && caps.Supported() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the loop never published the repaired answer")
		}
		time.Sleep(2 * time.Millisecond)
	}

	cancel()
	<-done
	reads := probe.readCount()
	time.Sleep(50 * time.Millisecond)
	if got := probe.readCount(); got != reads {
		t.Errorf("the probe was read %d more times after the loop stopped", got-reads)
	}
}

// failingStream fails every read, so a running consumer reports a live failure.
type failingStream struct{}

func (failingStream) EnsureEventsGroup(context.Context, string) error { return nil }

func (failingStream) ReadEventsGroup(context.Context, string, string, string, int64, time.Duration) ([]redis.StreamMessage, error) {
	return nil, errors.New("redis is down")
}

func (failingStream) AckEvents(context.Context, string, ...string) error { return nil }

func TestReportSurfacesFailingTelemetryIngestion(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	consumer, err := telemetry.New(failingStream{}, telemetry.Spec{
		Application: "production",
		Environment: "production",
		MinBackoff:  time.Millisecond,
		MaxBackoff:  5 * time.Millisecond,
		Logger:      logger,
	})
	if err != nil {
		t.Fatalf("telemetry.New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		consumer.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !consumer.Stats().Failing {
		time.Sleep(5 * time.Millisecond)
	}

	service := &Service{
		cfg:      preflightConfig(t, 60),
		log:      logger,
		consumer: consumer,
		started:  time.Now(),
	}
	// Isolate the telemetry signal from the ownership-lock one.
	service.lockHeld = true

	report := service.Report()
	if !report.Telemetry.Failing || report.Telemetry.Errors == 0 || report.Telemetry.LastError == "" {
		t.Fatalf("telemetry = %+v, want the ingestion failure visible", report.Telemetry)
	}
	// Admitting the failure in the body is enough: a failing status here would let a
	// health check restart or kill a supervisor whose workers are healthy.
	if report.Status != "ok" {
		t.Errorf("status = %q, want ok while only ingestion is failing", report.Status)
	}

	// Lock loss is the one condition that still degrades the report.
	service.lockHeld = false
	if status := service.Report().Status; status != "degraded" {
		t.Errorf("status = %q, want degraded once the lock is lost", status)
	}
}

// TestReportPublishesTheCapabilitiesState pins what a monitor reads instead of the log: the
// deployment can be presented as read-only while the service is healthy, so the state is a
// field of the report and never a degraded status (docs/adr/0014).
func TestReportPublishesTheCapabilitiesState(t *testing.T) {
	service := &Service{
		cfg:      preflightConfig(t, 60),
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		consumer: &telemetry.Consumer{},
		started:  time.Now(),
		probed:   adapter.Capabilities{Schema: adapter.SchemaVersion, Package: "gohorizon/laravel"},
	}
	// The lock is the only condition that may degrade the status.
	service.lockHeld = true

	report := service.Report()
	if !report.Capabilities.Available || report.Capabilities.Error != "" || report.Capabilities.Schema != adapter.SchemaVersion {
		t.Fatalf("capabilities = %+v, want the readable descriptor", report.Capabilities)
	}

	// The descriptor dates its answer from the same state the report reads, so a client that only
	// follows the descriptor is told the same age as a monitor (docs/adr/0014).
	service.lastRead = time.Unix(1763600100, 0)
	report = service.Report()
	if got := service.CapabilityRead().LastReadAt; got != 1763600100 || got != report.Capabilities.LastReadAt {
		t.Errorf("descriptor last_read_at = %d, want 1763600100 and the report's %d", got, report.Capabilities.LastReadAt)
	}

	// A run of failed re-reads is visible while the last answer is still published, which is the
	// debounce the gauge is meant to show before the deployment goes read-only.
	service.probeFailures = 1
	report = service.Report()
	if !report.Capabilities.Available || report.Capabilities.FailedReads != 1 {
		t.Errorf("capabilities = %+v, want the streak visible with the answer kept", report.Capabilities)
	}

	// An unreadable schema is published as read-only, with both versions as the reason.
	service.probeFailures = 0
	service.probed = adapter.Capabilities{Schema: adapter.SchemaVersion + 1}
	report = service.Report()
	if report.Capabilities.Available || report.Capabilities.Schema != adapter.SchemaVersion+1 {
		t.Fatalf("capabilities = %+v, want the unreadable schema published", report.Capabilities)
	}
	for _, want := range []string{"schema 2", "schema 1"} {
		if !strings.Contains(report.Capabilities.Error, want) {
			t.Errorf("error = %q, want it to name %q", report.Capabilities.Error, want)
		}
	}
	if report.Status != "ok" {
		t.Errorf("status = %q, want ok: a read-only deployment still supervises its pool", report.Status)
	}

	// A probe that could not answer at all carries its own reason and no schema.
	service.probed = adapter.Capabilities{}
	service.probeErr = errors.New("php: could not open input file: artisan")
	report = service.Report()
	if report.Capabilities.Available || report.Capabilities.Schema != 0 ||
		!strings.Contains(report.Capabilities.Error, "artisan") {
		t.Errorf("capabilities = %+v, want the probe's own failure", report.Capabilities)
	}
}

// stubInspector answers the queue-depth probe without an application and counts how
// often it was asked.
type stubInspector struct {
	inspection adapter.Inspection
	err        error
	calls      atomic.Int32
}

func (s *stubInspector) Queues(context.Context, string, []string) (adapter.Inspection, error) {
	s.calls.Add(1)
	if s.err != nil {
		return adapter.Inspection{}, s.err
	}
	return s.inspection, nil
}

func queueTestService(t *testing.T, inspector queueInspector) *Service {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	service := &Service{
		cfg: preflightConfig(t, 60),
		log: logger,
		// Report reads the consumer; a zero-value consumer has zero counters.
		consumer:  &telemetry.Consumer{},
		inspector: inspector,
		queues:    []string{"default"},
		started:   time.Now(),
	}
	// Isolate the queue signal from the ownership-lock one.
	service.lockHeld = true
	return service
}

func TestHealthReportsQueueDepthFromTheAdapter(t *testing.T) {
	pending, reserved, delayed := 12, 1, 3
	oldest := int64(1763600000)
	oldestErr := "RedisException"
	service := queueTestService(t, &stubInspector{inspection: adapter.Inspection{
		Connection: "redis",
		Queues: []adapter.QueueDepth{
			{Queue: "default", Pending: &pending, Reserved: &reserved, Delayed: &delayed, OldestPendingAt: &oldest},
			{Queue: "stalled", OldestPendingError: &oldestErr},
		},
	}})

	service.sampleQueues(context.Background())

	report := service.Report()
	if report.Status != "ok" {
		t.Errorf("status = %q, want ok", report.Status)
	}
	if report.Queues.Connection != "redis" || report.Queues.Error != "" {
		t.Errorf("queues = %+v, want the adapter's connection and no error", report.Queues)
	}
	if len(report.Queues.Depths) != 2 {
		t.Fatalf("depths = %+v, want both queues", report.Queues.Depths)
	}
	depth := report.Queues.Depths[0]
	if depth.Queue != "default" || depth.Pending == nil || *depth.Pending != 12 ||
		depth.Reserved == nil || *depth.Reserved != 1 ||
		depth.Delayed == nil || *depth.Delayed != 3 {
		t.Errorf("depth = %+v, want the counts the adapter reported", depth)
	}
	if depth.OldestPendingAt == nil || *depth.OldestPendingAt != oldest || depth.OldestPendingError != "" {
		t.Errorf("depth = %+v, want the backlog age the adapter reported", depth)
	}
	// An age that could not be read reaches health as an error, not as a timestamp.
	stalled := report.Queues.Depths[1]
	if stalled.OldestPendingAt != nil || stalled.OldestPendingError != oldestErr {
		t.Errorf("stalled = %+v, want the failed age without a timestamp", stalled)
	}
}

// TestABlipKeepsTheQueueSampleAndAStreakReplacesIt is the queue report's freshness rule: one failed
// inspection is a blip, so the last depths and the instant they were taken survive it with the
// failure counted beside them; a second consecutive failure publishes the reason and drops the
// sample, and the next sample that answers clears both. Without the kept instant a stopped loop
// publishes its last observation as if it were current, and without the debounce one slow artisan
// call blanks every queue (docs/adr/0014).
func TestABlipKeepsTheQueueSampleAndAStreakReplacesIt(t *testing.T) {
	pending := 7
	inspector := &stubInspector{inspection: adapter.Inspection{
		Connection: "redis",
		Queues:     []adapter.QueueDepth{{Queue: "default", Pending: &pending}},
	}}
	service := queueTestService(t, inspector)

	service.sampleQueues(context.Background())

	first := service.Report().Queues
	if first.SampledAt == 0 || len(first.Depths) != 1 || first.Error != "" {
		t.Fatalf("queues = %+v, want the sample it just took", first)
	}
	if first.FailedSamples != 0 {
		t.Errorf("failed_samples = %d, want none on a sample that answered", first.FailedSamples)
	}

	// One failed sample keeps the last answer, dated as the last answer.
	inspector.err = errors.New("gohorizon:inspect timed out")
	service.sampleQueues(context.Background())

	blip := service.Report().Queues
	if blip.Error != "" {
		t.Errorf("queues.error = %q, want a single blip kept out of the body", blip.Error)
	}
	if blip.SampledAt != first.SampledAt {
		t.Errorf("sampled_at = %d, want the kept sample's instant %d", blip.SampledAt, first.SampledAt)
	}
	if blip.FailedSamples != 1 {
		t.Errorf("failed_samples = %d, want the streak against the kept sample", blip.FailedSamples)
	}
	if len(blip.Depths) != 1 || blip.Depths[0].Pending == nil || *blip.Depths[0].Pending != pending {
		t.Errorf("depths = %+v, want the kept counts", blip.Depths)
	}
	// The blip is body-only: the pool is still supervised, so the status is untouched.
	if status := service.Report().Status; status != "ok" {
		t.Errorf("status = %q, want ok while one sample is failing", status)
	}

	// A second consecutive failure is a deployment that cannot read its queues: the reason
	// replaces the counts and the sample carries no instant, since 0 is what says "nothing here
	// was read".
	service.sampleQueues(context.Background())

	failed := service.Report().Queues
	if failed.Error == "" || len(failed.Depths) != 0 || failed.SampledAt != 0 {
		t.Errorf("queues = %+v, want the reason without a sample", failed)
	}
	if failed.FailedSamples != 2 {
		t.Errorf("failed_samples = %d, want the confirmed streak", failed.FailedSamples)
	}

	// The next sample that answers clears the reason and the streak, and dates itself.
	inspector.err = nil
	service.sampleQueues(context.Background())

	recovered := service.Report().Queues
	if recovered.Error != "" || recovered.FailedSamples != 0 || len(recovered.Depths) != 1 {
		t.Errorf("queues = %+v, want the recovered sample", recovered)
	}
	if recovered.SampledAt == 0 || recovered.SampledAt < first.SampledAt {
		t.Errorf("sampled_at = %d, want the instant of the new sample", recovered.SampledAt)
	}
}

// TestQueueDepthBoundsTheOldestPendingError covers the third error string health publishes: the
// age a queue could not report comes straight from the application's inspect payload, so it is
// clipped where it is copied into the report instead of being forwarded unbounded.
func TestQueueDepthBoundsTheOldestPendingError(t *testing.T) {
	noisy := "RedisException: " + strings.Repeat("WRONGTYPE Operation against a key holding the wrong kind of value; ", 30) + "the end of the trace"
	short := "RedisException"
	service := queueTestService(t, &stubInspector{inspection: adapter.Inspection{
		Connection: "redis",
		Queues: []adapter.QueueDepth{
			{Queue: "noisy", OldestPendingError: &noisy},
			{Queue: "short", OldestPendingError: &short},
		},
	}})

	service.sampleQueues(context.Background())

	depths := service.Report().Queues.Depths
	if len(depths) != 2 {
		t.Fatalf("depths = %+v, want both queues", depths)
	}
	if runes := []rune(depths[0].OldestPendingError); len(runes) != errtext.Limit+1 || runes[errtext.Limit] != '…' {
		t.Errorf("oldest_pending_error = %d runes, want %d and an ellipsis", len(runes), errtext.Limit+1)
	}
	if strings.Contains(depths[0].OldestPendingError, "the end of the trace") {
		t.Errorf("oldest_pending_error = %q, want the tail of a long failure left out", depths[0].OldestPendingError)
	}
	// A short answer an operator acts on is published untouched.
	if depths[1].OldestPendingError != short {
		t.Errorf("oldest_pending_error = %q, want the short failure unchanged", depths[1].OldestPendingError)
	}
}

// TestWorkerExitReasonIsBounded covers the last error string health publishes: a worker's exit
// reason is a sentence from the runtime or from PHP's own output, so a record that kept a whole
// stack trace must not reprint it on every scrape. The record itself keeps the full reason for
// the log; only the published worker is clipped.
func TestWorkerExitReasonIsBounded(t *testing.T) {
	noisy := "PHP Fatal error: " + strings.Repeat("Allowed memory size exhausted while rendering; ", 20) + "the end of the trace"
	published := healthWorker(process.Record{
		UUID:           "worker-1",
		Queue:          "default",
		PID:            4242,
		State:          process.StateCrashed,
		RestartCount:   3,
		CrashLooping:   true,
		LastExitCode:   255,
		LastExitReason: noisy,
	})

	if runes := []rune(published.LastExitReason); len(runes) != errtext.Limit+1 || runes[errtext.Limit] != '…' {
		t.Errorf("last_exit_reason = %d runes, want %d and an ellipsis", len(runes), errtext.Limit+1)
	}
	if strings.Contains(published.LastExitReason, "the end of the trace") {
		t.Errorf("last_exit_reason = %q, want the tail of a long failure left out", published.LastExitReason)
	}
	// Everything beside the reason is still the record's own answer.
	if published.UUID != "worker-1" || published.PID != 4242 || published.Restarts != 3 ||
		published.LastExitCode != 255 || !published.CrashLooping {
		t.Errorf("worker = %+v, want the record's other fields unchanged", published)
	}

	// A reason an operator acts on -- the usual max_jobs or timeout -- is published untouched.
	short := "exited with status 0 (max_jobs reached)"
	if got := healthWorker(process.Record{LastExitReason: short}).LastExitReason; got != short {
		t.Errorf("last_exit_reason = %q, want a reason that fits unchanged", got)
	}
}

// TestLockPublishesItsConfirmationAgeAndStreak covers the two numbers an alert on a lock loss is
// written against. A lock loss is shorter than any hold a rule would use — the instance drains and
// exits, or fences at the allowance — so the age of the last confirmation and the streak of
// renewals since it are what is published; a single failed renewal must not move the instant,
// because its age is the window the fence allowance measures (docs/adr/0004).
func TestLockPublishesItsConfirmationAgeAndStreak(t *testing.T) {
	service := &Service{
		cfg:      preflightConfig(t, 60),
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		consumer: &telemetry.Consumer{},
		started:  time.Now(),
	}

	service.confirmLock()

	owned := service.Report().Lock
	if !owned.Held || owned.Degraded || owned.LastError != "" {
		t.Errorf("lock = %+v, want an owned lock with no error", owned)
	}
	if owned.LastConfirmedAt == 0 {
		t.Error("last_confirmed_at = 0, want the instant ownership was proven")
	}
	if owned.UnconfirmedRenewals != 0 {
		t.Errorf("unconfirmed_renewals = %d, want none while renewals confirm", owned.UnconfirmedRenewals)
	}

	service.noteUnconfirmedLock(errors.New("redis: i/o timeout"))

	blip := service.Report().Lock
	if blip.Held || blip.LastError != "redis: i/o timeout" {
		t.Errorf("lock = %+v, want the unconfirmed renewal published", blip)
	}
	if blip.UnconfirmedRenewals != 1 {
		t.Errorf("unconfirmed_renewals = %d, want one", blip.UnconfirmedRenewals)
	}
	// The instant is not re-stamped by a failure: its age is how long ago ownership was proven,
	// which is what says how much of the fence allowance is left.
	if blip.LastConfirmedAt != owned.LastConfirmedAt {
		t.Errorf("last_confirmed_at = %d, want the confirmation's %d kept through the failure", blip.LastConfirmedAt, owned.LastConfirmedAt)
	}

	service.noteUnconfirmedLock(errors.New("redis: i/o timeout"))
	if streak := service.Report().Lock.UnconfirmedRenewals; streak != 2 {
		t.Errorf("unconfirmed_renewals = %d, want the second failure counted", streak)
	}

	// One answer clears the streak and dates the proof again, so a repaired Redis needs no
	// restart to clear the alert.
	service.confirmLock()
	recovered := service.Report().Lock
	if !recovered.Held || recovered.UnconfirmedRenewals != 0 || recovered.LastError != "" {
		t.Errorf("lock = %+v, want the streak cleared by a confirmation", recovered)
	}
	if recovered.LastConfirmedAt < owned.LastConfirmedAt {
		t.Errorf("last_confirmed_at = %d, want it no older than %d", recovered.LastConfirmedAt, owned.LastConfirmedAt)
	}
}

// fakeLockLoss is the durable record across a restart: it outlives the Service value, which is what
// Redis does for the instance that lost the lock. err makes every write and read fail, which is the
// Redis that went silent.
type fakeLockLoss struct {
	mu     sync.Mutex
	count  int
	at     time.Time
	reason string
	starts int
	err    error
}

func (f *fakeLockLoss) RecordSupervisorLockLoss(_ context.Context, at time.Time, reason string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, f.err
	}
	f.count++
	f.at = at
	f.reason = reason
	return f.count, nil
}

func (f *fakeLockLoss) RecordSupervisorStart(context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, f.err
	}
	f.starts++
	return f.starts, nil
}

func (f *fakeLockLoss) SupervisorLockLoss(context.Context) (redis.LossRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return redis.LossRecord{}, f.err
	}
	return redis.LossRecord{Count: f.count, LastAt: f.at, Reason: f.reason, Starts: f.starts}, nil
}

// TestStartCountIsRecordedBesideTheLoss pins the count a restart loop is read from. A life that
// begins and ends between two scrapes never exposes a start instant, so the launch is counted in the
// same durable record as the loss, before the lock is attempted -- a launch that never owns the pool
// is exactly the fast exit a loop is made of (docs/adr/0014).
func TestStartCountIsRecordedBesideTheLoss(t *testing.T) {
	record := &fakeLockLoss{}
	first := &Service{
		cfg:      preflightConfig(t, 60),
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		consumer: &telemetry.Consumer{},
		started:  time.Now(),
		losses:   record,
	}
	first.recordStart(context.Background())
	if got := first.Report().Starts; got != 1 {
		t.Fatalf("starts = %d after one launch, want 1", got)
	}

	// The restart: nothing of the first launch survives in its memory, only the record.
	restarted := &Service{
		cfg:      preflightConfig(t, 60),
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		consumer: &telemetry.Consumer{},
		started:  time.Now(),
		losses:   record,
	}
	restarted.loadLockLoss(context.Background())
	if got := restarted.Report().Starts; got != 1 {
		t.Errorf("starts = %d before this launch records itself, want the recorded 1", got)
	}
	restarted.recordStart(context.Background())
	if got := restarted.Report().Starts; got != 2 {
		t.Errorf("starts = %d after the restart, want 2", got)
	}
}

// TestUnrecordableStartLeavesTheCountAtTheLastRecord is the limit of the count, and the reason the
// loss record is still the page for a burst nobody scraped: a launch that cannot write its count
// logs it and supervises anyway, because Redis that cannot answer also refuses the lock a moment
// later (docs/adr/0014).
func TestUnrecordableStartLeavesTheCountAtTheLastRecord(t *testing.T) {
	service := &Service{
		cfg:      preflightConfig(t, 60),
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		consumer: &telemetry.Consumer{},
		started:  time.Now(),
		losses:   &fakeLockLoss{err: errors.New("redis: i/o timeout")},
	}
	service.recordStart(context.Background())
	if got := service.Report().Starts; got != 0 {
		t.Errorf("starts = %d, want the count left where the record was", got)
	}
}

// TestLockLossSurvivesRestart is the point of recording a loss in Redis. A page written on the held
// gauge depended on a scrape landing inside the drain, so the same loss is now read back by the next
// instance from a record it cannot have forgotten, while a restarted instance that holds the lock is not
// presented as degraded (docs/adr/0004).
func TestLockLossSurvivesRestart(t *testing.T) {
	record := &fakeLockLoss{}
	first := &Service{
		cfg:      preflightConfig(t, 60),
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		consumer: &telemetry.Consumer{},
		started:  time.Now(),
		losses:   record,
	}

	lost := make(chan error, 1)
	first.fence(lost, errors.New("renewal has not confirmed ownership for 45s"))
	// The write runs beside the drain, so the record is complete once Run has joined it -- which is
	// what waiting here stands in for.
	first.lossWrites.Wait()

	if fenced := (<-lost).Error(); !strings.Contains(fenced, "renewal has not confirmed ownership") {
		t.Fatalf("fenced with %q, want the reason kept", fenced)
	}
	if record.count != 1 {
		t.Fatalf("recorded %d losses, want the loss recorded once", record.count)
	}
	if record.reason == "" {
		t.Fatal("recorded no reason, want the reason the fence fired for")
	}

	// The restart: a new Service with nothing of the loss in its own memory.
	restarted := &Service{
		cfg:      preflightConfig(t, 60),
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		consumer: &telemetry.Consumer{},
		started:  time.Now(),
		losses:   record,
	}
	restarted.loadLockLoss(context.Background())
	// The restart acquired the lock, so the loss is history rather than this instance's state.
	restarted.confirmLock()

	published := restarted.Report().Lock
	if published.LossCount != 1 {
		t.Errorf("loss_count = %d, want the loss recorded before the restart", published.LossCount)
	}
	if published.LastLossAt == 0 {
		t.Error("last_loss_at = 0, want the recorded instant")
	}
	if published.LastLossReason == "" {
		t.Error("last_loss_reason is empty, want the recorded reason")
	}
	// The record is history, not this instance's state: a restarted instance holds the lock and
	// has not degraded, so the lock alert above cannot fire on the restart itself.
	if !published.Held || published.Degraded {
		t.Errorf("lock = %+v, want a held lock with the loss only in the record", published)
	}
}

// TestLockLossRecordFailureOnlyLosesTheTrace is the limit of the record: Redis that never answers is
// one of the ways the lock is lost, so the record may not be written -- but the fence still fires with
// the same error, and the exit is unchanged. The loss is then visible as the target going down and as
// the restart loop, which is what the runbook names (docs/adr/0004).
func TestLockLossRecordFailureOnlyLosesTheTrace(t *testing.T) {
	record := &fakeLockLoss{err: errors.New("redis: i/o timeout")}
	service := &Service{
		cfg:      preflightConfig(t, 60),
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		consumer: &telemetry.Consumer{},
		started:  time.Now(),
		losses:   record,
	}

	lost := make(chan error, 1)
	service.fence(lost, errors.New("renewal has not confirmed ownership for 45s"))
	service.lossWrites.Wait()

	fenced := <-lost
	if !errors.Is(fenced, ErrLockLost) {
		t.Errorf("fence = %v, want ErrLockLost even when the record could not be written", fenced)
	}
	if !service.Report().Lock.Degraded {
		t.Error("lock is not degraded, want the exit unchanged by the failed record")
	}
	if service.Report().Lock.LossCount != 0 {
		t.Errorf("loss_count = %d, want nothing claimed that was not recorded", service.Report().Lock.LossCount)
	}
}

// blockingLockLoss holds the write open, so a test can look at what the fence does while a record is
// in flight: the drain must start at once, and only the exit may wait for the write.
type blockingLockLoss struct {
	started chan struct{}
	release chan struct{}
	// hold bounds the write when the test does not release it, so a fence that waited for the
	// write would overrun the bound and fail with a message instead of hanging the test binary.
	hold time.Duration
	once sync.Once

	mu     sync.Mutex
	count  int
	at     time.Time
	reason string
	starts int
}

func (b *blockingLockLoss) RecordSupervisorLockLoss(_ context.Context, at time.Time, reason string) (int, error) {
	b.once.Do(func() { close(b.started) })
	select {
	case <-b.release:
	case <-time.After(b.hold):
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.count++
	b.at, b.reason = at, reason
	return b.count, nil
}

// RecordSupervisorStart answers at once: it is written before the lock is attempted, so it must not
// hold a launch behind the loss write this fake blocks (docs/adr/0014).
func (b *blockingLockLoss) RecordSupervisorStart(context.Context) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.starts++
	return b.starts, nil
}

func (b *blockingLockLoss) SupervisorLockLoss(context.Context) (redis.LossRecord, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return redis.LossRecord{Count: b.count, LastAt: b.at, Reason: b.reason, Starts: b.starts}, nil
}

func (b *blockingLockLoss) snapshot() (int, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.count, b.reason
}

// TestFenceDoesNotWaitForTheLossRecord pins the order the fence needs: the workers start stopping
// before the record is written. The write retries for lockLossAttempts x lockLossTimeout, so waiting
// for it here would delay every handover by seconds exactly when Redis is the thing that failed. The
// fence starts it, Run joins it before the process returns, and neither the drain nor the lock state
// waits for it (docs/adr/0004).
func TestFenceDoesNotWaitForTheLossRecord(t *testing.T) {
	record := &blockingLockLoss{started: make(chan struct{}), release: make(chan struct{}), hold: 2 * time.Second}
	service := &Service{
		cfg:      preflightConfig(t, 60),
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		consumer: &telemetry.Consumer{},
		started:  time.Now(),
		losses:   record,
	}

	lot := make(chan error, 1)
	began := time.Now()
	service.fence(lot, errors.New("the lock is now held by another instance"))
	blockedFor := time.Since(began)
	if bound := lockLossAttempts * lockLossTimeout / 2; blockedFor >= bound {
		t.Fatalf("fence took %s, want it to return without waiting for the write (the bound is %s, and the retries are %s)",
			blockedFor, bound, lockLossAttempts*lockLossTimeout)
	}

	// The write is under way and still open, and Run has already been told to stop the workers. The
	// wait is for the goroutine to be scheduled, not for the write: it never completes until released.
	select {
	case <-record.started:
	case <-time.After(time.Second):
		t.Fatal("fence returned without starting the record write")
	}
	select {
	case err := <-lot:
		if !errors.Is(err, ErrLockLost) {
			t.Errorf("fence signalled %v, want ErrLockLost", err)
		}
	default:
		t.Fatal("fence did not signal the loss while the write was in flight, so the drain waited for it")
	}
	if !service.Report().Lock.Degraded {
		t.Error("lock is not degraded while the write is in flight, want the drain's reason published at once")
	}
	if count := service.Report().Lock.LossCount; count != 0 {
		t.Errorf("loss_count = %d while the write is still open, want nothing claimed before it lands", count)
	}

	// The exit is what waits: releasing the write lands it, and the published lock carries it.
	close(record.release)
	service.lossWrites.Wait()
	if count, reason := record.snapshot(); count != 1 || reason == "" {
		t.Errorf("recorded count=%d reason=%q, want one write with the reason it was fenced for", count, reason)
	}
	if published := service.Report().Lock; published.LossCount != 1 || published.LastLossAt == 0 {
		t.Errorf("lock = %+v, want the written loss published", published)
	}
}

func TestQueueInspectionFailureLeavesTheStatusAlone(t *testing.T) {
	inspector := &stubInspector{err: errors.New("gohorizon:inspect produced no output")}
	service := queueTestService(t, inspector)

	service.sampleQueues(context.Background())

	report := service.Report()
	// The package is missing or the command failed: the body says so, the status does
	// not, so a health check cannot restart supervisors whose workers are fine.
	if report.Status != "ok" {
		t.Errorf("status = %q, want ok while only inspection is failing", report.Status)
	}
	if report.Queues.Error == "" {
		t.Fatal("queues.error is empty, want the inspection failure in the body")
	}
	if len(report.Queues.Depths) != 0 {
		t.Errorf("depths = %+v, want none for a failed inspection", report.Queues.Depths)
	}

	// The next sample recovers without restarting anything.
	inspector.err = nil
	inspector.inspection = adapter.Inspection{
		Connection: "redis",
		Queues:     []adapter.QueueDepth{{Queue: "default"}},
	}
	service.sampleQueues(context.Background())

	report = service.Report()
	if report.Status != "ok" || report.Queues.Error != "" {
		t.Errorf("report = %+v, want the recovered inspection with no error", report.Queues)
	}
	if len(report.Queues.Depths) != 1 || report.Queues.Depths[0].Pending != nil {
		t.Errorf("depths = %+v, want the queue with its unreported counts left nil", report.Queues.Depths)
	}
}

// TestReportBoundsTheErrorsItPublishes is the health report's half of the bound the capabilities
// reason got: lock loss and a failed inspection are reported on the dashboard and read by a
// monitor, so a Redis or artisan failure that arrives with a whole command's output behind it is
// clipped where it is kept instead of reprinted whole (see errtext).
func TestReportBoundsTheErrorsItPublishes(t *testing.T) {
	noisy := "redis: " + strings.Repeat("WRONGTYPE Operation against a key holding the wrong kind of value; ", 30) + "the end of the trace"

	service := queueTestService(t, &stubInspector{err: errors.New(noisy)})
	service.sampleQueues(context.Background())
	service.setLock(false, noisy)

	report := service.Report()
	if !report.Lock.Degraded {
		t.Errorf("lock.degraded = false, want the lost lock still reported as degraded")
	}
	if runes := []rune(report.Lock.LastError); len(runes) != errtext.Limit+1 || runes[errtext.Limit] != '…' {
		t.Errorf("lock.last_error = %d runes, want %d and an ellipsis", len(runes), errtext.Limit+1)
	}
	if strings.Contains(report.Lock.LastError, "the end of the trace") {
		t.Errorf("lock.last_error = %q, want the tail of a long failure left out", report.Lock.LastError)
	}
	if runes := []rune(report.Queues.Error); len(runes) != errtext.Limit+1 || runes[errtext.Limit] != '…' {
		t.Errorf("queues.error = %d runes, want %d and an ellipsis", len(runes), errtext.Limit+1)
	}
	if strings.Contains(report.Queues.Error, "the end of the trace") {
		t.Errorf("queues.error = %q, want the tail of a long failure left out", report.Queues.Error)
	}

	// A reason that fits is published untouched: the bound is for the pathological failure, not
	// a rewrite of the sentence an operator acts on.
	short := queueTestService(t, &stubInspector{err: errors.New("gohorizon:inspect produced no output")})
	short.sampleQueues(context.Background())
	short.setLock(false, "renewal has not confirmed ownership for 45s")
	plain := short.Report()
	if plain.Lock.LastError != "renewal has not confirmed ownership for 45s" ||
		plain.Queues.Error != "gohorizon:inspect produced no output" {
		t.Errorf("report = %+v, want the short failures unchanged", plain)
	}
}

// TestQueueSamplingSkipsAnInspectPayloadItCannotRead is the other half of withholding the
// operation: the descriptor says the application's inspect command emits a schema this service
// cannot read, so the loop must not start it every interval to fail decoding. The reason the
// descriptor publishes is what health carries instead, and a repaired descriptor reads again
// without a restart (docs/adr/0014).
func TestQueueSamplingSkipsAnInspectPayloadItCannotRead(t *testing.T) {
	inspector := &stubInspector{inspection: adapter.Inspection{
		Connection: "redis",
		Queues:     []adapter.QueueDepth{{Queue: "default"}},
	}}
	service := queueTestService(t, inspector)
	service.probed = adapter.Capabilities{
		Schema:   adapter.SchemaVersion,
		Payloads: adapter.PayloadSchemas{Inspect: adapter.InspectionSchema + 1},
	}

	service.sampleQueues(context.Background())

	if calls := inspector.calls.Load(); calls != 0 {
		t.Errorf("inspect ran %d times, want none for a payload this service cannot read", calls)
	}
	report := service.Report()
	if report.Status != "ok" {
		t.Errorf("status = %q, want ok: the pool is still supervised", report.Status)
	}
	for _, want := range []string{"schema 2", "schema 1"} {
		if !strings.Contains(report.Queues.Error, want) {
			t.Errorf("queues.error = %q, want it to name %q", report.Queues.Error, want)
		}
	}
	if len(report.Queues.Depths) != 0 {
		t.Errorf("depths = %+v, want none for a refused read", report.Queues.Depths)
	}

	// A repaired descriptor resumes the loop: the skip is the current answer, not a latch.
	service.probed.Payloads.Inspect = adapter.InspectionSchema
	service.sampleQueues(context.Background())

	if calls := inspector.calls.Load(); calls != 1 {
		t.Errorf("inspect ran %d times after the repair, want 1", calls)
	}
	if report := service.Report(); report.Queues.Error != "" || len(report.Queues.Depths) != 1 {
		t.Errorf("queues = %+v, want the recovered read", report.Queues)
	}
}

func TestMetricsRetentionMapsTheConfiguredWindows(t *testing.T) {
	cfg := &config.Config{Storage: config.Storage{Retention: config.Retention{
		RawHours: 48, MinuteDays: 3, HourlyDays: 10, DailyDays: 90,
	}}}

	got := metricsRetention(cfg)
	want := metrics.Retention{
		Raw:    48 * time.Hour,
		Minute: 3 * 24 * time.Hour,
		Hourly: 10 * 24 * time.Hour,
		Daily:  90 * 24 * time.Hour,
	}
	if got != want {
		t.Errorf("metricsRetention = %+v, want %+v", got, want)
	}
}

func TestBucketsReadsPersistedHistory(t *testing.T) {
	store, err := metrics.Open(filepath.Join(t.TempDir(), "metrics.db"), metrics.DefaultRetention())
	if err != nil {
		t.Fatalf("open metrics store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	at := time.Now().Add(-2 * time.Minute)
	if err := store.RecordJob(context.Background(), job("event-1", "emails", "processed", 120, at)); err != nil {
		t.Fatalf("seed metric: %v", err)
	}

	service := &Service{store: store}
	buckets, err := service.Buckets(context.Background(), metrics.ResolutionMinute, "emails", at.Add(-time.Hour), time.Now())
	if err != nil {
		t.Fatalf("Buckets: %v", err)
	}
	if len(buckets) != 1 || buckets[0].Processed != 1 || buckets[0].DurationMS != 120 {
		t.Fatalf("buckets = %+v, want the recorded job", buckets)
	}

	// The resolution reaches the store: a closed hour is readable as hourly history.
	closed := at.Add(-time.Hour)
	if err := store.RecordJob(context.Background(), job("event-2", "emails", "failed", 80, closed)); err != nil {
		t.Fatalf("seed closed-hour metric: %v", err)
	}
	if err := store.Rollup(context.Background(), time.Now()); err != nil {
		t.Fatalf("Rollup: %v", err)
	}
	hours, err := service.Buckets(context.Background(), metrics.ResolutionHourly, "emails", closed.Add(-24*time.Hour), time.Now())
	if err != nil {
		t.Fatalf("hourly Buckets: %v", err)
	}
	// Exactly which hours exist depends on the wall clock: a run in the first two minutes
	// of an hour puts the processed job in the previous, now-closed hour as well. The
	// property is that the failed job is readable in its own closed hour.
	closedHour := closed.Truncate(time.Hour)
	var folded *metrics.Bucket
	for i := range hours {
		if hours[i].Start.Equal(closedHour) {
			folded = &hours[i]
		}
	}
	if folded == nil || folded.Failed != 1 || folded.DurationMS != 80 {
		t.Errorf("hours = %+v, want the closed-hour job in %s", hours, closedHour)
	}

	// A service whose store never opened says so instead of answering "no jobs".
	if _, err := (&Service{}).Buckets(context.Background(), metrics.ResolutionMinute, "emails", time.Now().Add(-time.Hour), time.Now()); !errors.Is(err, metrics.ErrDisabled) {
		t.Errorf("error = %v, want ErrDisabled", err)
	}
}

func TestQueueLoopSamplesOnItsInterval(t *testing.T) {
	inspector := &stubInspector{inspection: adapter.Inspection{
		Connection: "redis",
		Queues:     []adapter.QueueDepth{{Queue: "default"}},
	}}
	service := queueTestService(t, inspector)
	service.queueInterval = 10 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.queueLoop(ctx)
	}()

	waitUntil(t, 2*time.Second, func() bool { return inspector.calls.Load() >= 2 }, "the queue loop to sample twice")

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("queueLoop did not return after cancellation")
	}
}

func waitUntil(t *testing.T, timeout time.Duration, condition func() bool, description string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", timeout, description)
}

// runningService is the real service under test: one worker is up, the consumer runs and
// the metrics store is open.
type runningService struct {
	ctx         context.Context
	service     *Service
	raw         *goredis.Client
	stream      string
	application string
	exit        string
	manager     *process.Manager
	worker      process.Record

	// runDone closes when Run returns; runErr is only read after it closes.
	runDone chan struct{}
	runErr  error
}

// waitRun waits for Run to return and reports what it returned.
func (r *runningService) waitRun(t *testing.T, timeout time.Duration) error {
	t.Helper()
	select {
	case <-r.runDone:
		return r.runErr
	case <-time.After(timeout):
		t.Fatalf("the service was still running %s after the lock was taken", timeout)
		return nil
	}
}

// startService starts the service against Redis with its worker held up until the exit
// file is written. prepare runs before Run, so a test can seed state the service has to
// deal with on startup. It skips when Redis is unreachable.
func startService(t *testing.T, prepare func(*Service)) *runningService {
	t.Helper()
	const address = "127.0.0.1:6379"

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)

	raw := goredis.NewClient(&goredis.Options{Addr: address})
	if err := raw.Ping(ctx).Err(); err != nil {
		_ = raw.Close()
		t.Skipf("redis at %s is unavailable: %v", address, err)
	}

	exit := filepath.Join(t.TempDir(), "exit")
	t.Setenv("GOHORIZON_TEST_WORKER_EXIT", exit)
	t.Setenv("GOHORIZON_TEST_CAPABILITIES", capabilitiesPayload("90"))

	cfg := preflightConfig(t, 60)
	cfg.Redis.Address = address
	// A namespace of its own keeps the stream, consumer group and lock isolated.
	cfg.Applications[0].ID = "e2e" + strconv.FormatInt(time.Now().UnixNano(), 36)
	// The replacement must stay away long enough for a classification to be readable.
	cfg.Applications[0].Supervisors[0].RestartBackoff = 30

	service, err := New(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		_ = raw.Close()
		t.Fatalf("New: %v", err)
	}
	if service.store == nil {
		_ = raw.Close()
		t.Fatal("metrics history was not opened")
	}
	if prepare != nil {
		prepare(service)
	}

	running := &runningService{
		ctx:         ctx,
		service:     service,
		raw:         raw,
		stream:      service.client.Keys().Events(),
		application: cfg.Applications[0].ID,
		exit:        exit,
		manager:     service.managers[0],
		runDone:     make(chan struct{}),
	}

	runCtx, stop := context.WithCancel(ctx)
	go func() {
		running.runErr = service.Run(runCtx)
		close(running.runDone)
	}()
	t.Cleanup(func() {
		stop()
		select {
		case <-running.runDone:
		case <-time.After(15 * time.Second):
			t.Error("the service did not stop within 15s")
		}
		if err := service.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		cleanupCtx, cleanup := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanup()
		_ = raw.Del(cleanupCtx, service.client.Keys().Events(), service.client.Keys().SupervisorLock()).Err()
		_ = raw.Close()
	})

	waitUntil(t, 10*time.Second, func() bool {
		return running.manager.Snapshot().Running == 1
	}, "the worker to start")
	running.worker = running.manager.Snapshot().Workers[0]

	return running
}

// TestServiceConsumesTelemetryEndToEnd runs the real service: a worker is spawned, a
// worker.stopped entry classifies its exit by the reported reason, and a job.finished
// entry is persisted into the metrics history the service opened.
func TestServiceConsumesTelemetryEndToEnd(t *testing.T) {
	running := startService(t, nil)

	payload := fmt.Sprintf(
		`{"schema":1,"id":"%s","type":"worker.stopped","application":%q,"environment":"production",`+
			`"worker":%q,"at":%q,"worker_event":{"exit_code":1,"reason":"max_jobs"}}`,
		"e2e-"+strconv.FormatInt(time.Now().UnixNano(), 36),
		running.application, running.worker.Name, time.Now().UTC().Format(time.RFC3339Nano),
	)
	entryID, err := running.raw.XAdd(running.ctx, &goredis.XAddArgs{Stream: running.stream, Values: map[string]any{"payload": payload}}).Result()
	if err != nil {
		t.Fatalf("publish worker.stopped: %v", err)
	}

	// The consumer acknowledges only after it handled the entry, so an acked entry means
	// the reason reached the manager before this worker exits.
	waitUntil(t, 10*time.Second, func() bool {
		groups, err := running.raw.XInfoGroups(context.Background(), running.stream).Result()
		if err != nil {
			return false
		}
		for _, group := range groups {
			if group.Name == telemetry.DefaultGroup && group.LastDeliveredID == entryID && group.Pending == 0 {
				return true
			}
		}
		return false
	}, "the consumer to acknowledge the stop reason")

	if err := os.WriteFile(running.exit, []byte("exit"), 0o600); err != nil {
		t.Fatalf("trigger the worker exit: %v", err)
	}

	waitUntil(t, 10*time.Second, func() bool {
		workers := running.manager.Snapshot().Workers
		return len(workers) == 1 && workers[0].State == process.StateStopped
	}, "the manager to classify the exit")

	classified := running.manager.Snapshot().Workers[0]
	if classified.LastExitCode != 1 {
		t.Fatalf("last exit code = %d, want 1: without the reason this status means a crash", classified.LastExitCode)
	}
	if classified.RestartCount != 0 {
		t.Errorf("restart count = %d, want 0: max_jobs is a recycle, not a crash", classified.RestartCount)
	}
	if !strings.Contains(classified.LastExitReason, "max_jobs") {
		t.Errorf("last exit reason = %q, want the reason Laravel reported", classified.LastExitReason)
	}

	// The same consumer persists job metrics through the store New opened, so the
	// history exists without the dashboard (docs/adr/0007).
	jobID := "e2e-job-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	jobPayload := fmt.Sprintf(
		`{"schema":1,"id":"%s","type":"job.finished","application":%q,"environment":"production",`+
			`"worker":%q,"at":%q,"job":{"uuid":%q,"id":"1","class":"App\\Jobs\\Synthetic",`+
			`"connection":"redis","queue":"emails","attempts":1,"outcome":"processed","duration_ms":1500}}`,
		jobID, running.application, running.worker.Name, time.Now().UTC().Format(time.RFC3339Nano), jobID,
	)
	if _, err := running.raw.XAdd(running.ctx, &goredis.XAddArgs{Stream: running.stream, Values: map[string]any{"payload": jobPayload}}).Result(); err != nil {
		t.Fatalf("publish job.finished: %v", err)
	}

	waitUntil(t, 10*time.Second, func() bool {
		buckets, err := running.service.store.Buckets(context.Background(), metrics.ResolutionMinute, "emails",
			time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
		return err == nil && len(buckets) == 1 && buckets[0].Processed == 1
	}, "the job metric to be persisted")

	buckets, err := running.service.store.Buckets(running.ctx, metrics.ResolutionMinute, "emails",
		time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("read metrics history: %v", err)
	}
	if buckets[0].DurationMS != 1500 {
		t.Errorf("duration = %d, want the reported 1500ms", buckets[0].DurationMS)
	}
}

// TestServiceRestartWorkerReplacesTheWorkerInItsSlot proves the restart the administrative
// endpoint asks the service for: the named worker is stopped gracefully and the supervisor
// starts its replacement in the same slot, so the pool keeps its size and the job in flight
// finishes instead of being killed (docs/adr/0002). A stop the service asked for is a recycle,
// not a crash, so the replacement starts from a clean streak. An id no supervisor runs is an
// error, which is what lets the endpoint answer 404 rather than pretend something happened.
func TestServiceRestartWorkerReplacesTheWorkerInItsSlot(t *testing.T) {
	running := startService(t, nil)
	before := running.worker

	if err := running.service.RestartWorker(""); err == nil {
		t.Error("RestartWorker accepted an empty worker id")
	}
	if err := running.service.RestartWorker("no-such-worker"); err == nil {
		t.Error("RestartWorker accepted an id no supervisor runs")
	}

	if err := running.service.RestartWorker(before.UUID); err != nil {
		t.Fatalf("RestartWorker(%q): %v", before.UUID, err)
	}
	// The stop is graceful: the worker is signalled, not killed, and the manager classifies the
	// exit it was asked for as a stop rather than a crash.

	// The slot is refilled rather than left empty: one running worker again, with an identity
	// of its own rather than the one that was stopped.
	// The replacement arrives on the manager's own tick. A restart is a recycle: the slot keeps
	// its worker record, whose UUID names the slot's process, so the proof that a new process
	// took over is the pid rather than a new identity.
	deadline := time.Now().Add(20 * time.Second)
	var stats process.Stats
	for {
		stats = running.manager.Snapshot()
		recycled := stats.Running == 1 && stats.Workers[0].UUID == before.UUID &&
			stats.Workers[0].PID != before.PID
		if recycled {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("no replacement process for worker %s within 20s; pool is %+v", before.UUID, stats)
		}
		time.Sleep(10 * time.Millisecond)
	}

	replacement := stats.Workers[0]
	if replacement.Queue != before.Queue || replacement.Slot != before.Slot {
		t.Errorf("replacement = %+v, want the stopped worker's slot and queue", replacement)
	}
	if replacement.PID == 0 {
		t.Errorf("replacement pid = %d, want the process that took the slot", replacement.PID)
	}
	// A requested restart is a recycle. Classifying it as a crash would make the pool back off
	// and count a healthy restart towards the crash-loop threshold.
	if replacement.RestartCount != 0 {
		t.Errorf("restart count = %d, want 0 for a requested restart", replacement.RestartCount)
	}
	if _, err := process.Probe(before.PID); err == nil {
		t.Errorf("worker pid %d is still alive after its restart", before.PID)
	}
}

// TestServicePrunesMetricsOnStartup seeds history a previous run left behind and proves
// the startup pass removes it. The schedule is an hour away, so only the startup pass
// can be responsible.
func TestServicePrunesMetricsOnStartup(t *testing.T) {
	old := time.Now().Add(-8 * 24 * time.Hour)
	running := startService(t, func(service *Service) {
		service.pruneInterval = time.Hour
		// One bucket past the 7-day window, one inside it.
		if err := service.store.RecordJob(context.Background(), job("old-event", "emails", "processed", 10, old)); err != nil {
			t.Fatalf("seed old metric: %v", err)
		}
		if err := service.store.RecordJob(context.Background(), job("fresh-event", "emails", "processed", 10, time.Now().Add(-time.Hour))); err != nil {
			t.Fatalf("seed fresh metric: %v", err)
		}
	})

	from := old.Add(-time.Hour)
	waitUntil(t, 10*time.Second, func() bool {
		buckets, err := running.service.store.Buckets(context.Background(), metrics.ResolutionMinute, "emails", from, time.Now())
		return err == nil && len(buckets) == 1
	}, "the startup prune to remove the 8-day-old bucket")

	buckets, err := running.service.store.Buckets(running.ctx, metrics.ResolutionMinute, "emails", from, time.Now())
	if err != nil {
		t.Fatalf("read metrics history: %v", err)
	}
	if len(buckets) != 1 {
		t.Fatalf("buckets = %+v, want only the bucket inside the retention window", buckets)
	}
	if buckets[0].Start.Equal(old.Truncate(time.Minute)) {
		t.Fatal("the 8-day-old bucket survived the startup prune")
	}
	if buckets[0].Processed != 1 || buckets[0].DurationMS != 10 {
		t.Errorf("bucket = %+v, want the in-window job kept", buckets[0])
	}

	// The rollup runs before the prune, so the expired minute survives as its hour.
	hours, err := running.service.store.Buckets(running.ctx, metrics.ResolutionHourly, "emails", from, old.Add(time.Hour))
	if err != nil {
		t.Fatalf("read hourly history: %v", err)
	}
	if len(hours) != 1 || hours[0].Processed != 1 {
		t.Errorf("hours = %+v, want the expired minute preserved by the startup rollup", hours)
	}
}

// TestServicePrunesMetricsOnSchedule proves the periodic pass: the database is empty at
// startup, so the bucket written afterwards can only be removed by the schedule.
func TestServicePrunesMetricsOnSchedule(t *testing.T) {
	running := startService(t, func(service *Service) {
		service.pruneInterval = 50 * time.Millisecond
	})

	old := time.Now().Add(-9 * 24 * time.Hour)
	if err := running.service.store.RecordJob(running.ctx, job("loop-old", "emails", "processed", 10, old)); err != nil {
		t.Fatalf("seed metric for the scheduled pass: %v", err)
	}

	waitUntil(t, 5*time.Second, func() bool {
		buckets, err := running.service.store.Buckets(context.Background(), metrics.ResolutionMinute, "emails", old.Add(-time.Hour), old.Add(time.Hour))
		return err == nil && len(buckets) == 0
	}, "the scheduled prune to remove a bucket written after startup")
}

func TestNewDegradesWhenCapabilitiesAreUnavailable(t *testing.T) {
	// No GOHORIZON_TEST_CAPABILITIES: the helper refuses, standing in for an
	// application without the package. Supervision must not be blocked by it.
	_, err := New(context.Background(), preflightConfig(t, 60), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil {
		t.Fatal("New succeeded without Redis; the test expects the redis ping to fail")
	}
	if !strings.Contains(err.Error(), "connect to redis") {
		t.Fatalf("a missing adapter blocked startup: %v", err)
	}
}

// TestLockLossFencesTheService proves the in-process half of the single-owner rule: Redis
// answers that the key belongs to someone else, so the service stops its worker and
// returns ErrLockLost instead of continuing to supervise a pool it no longer owns.
func TestLockLossFencesTheService(t *testing.T) {
	running := startService(t, func(service *Service) {
		service.renewInterval = 50 * time.Millisecond
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	lock := running.service.client.Keys().SupervisorLock()
	if err := running.raw.Set(ctx, lock, "another-instance", 30*time.Second).Err(); err != nil {
		t.Fatalf("take over the lock: %v", err)
	}

	runErr := running.waitRun(t, 20*time.Second)
	if !errors.Is(runErr, ErrLockLost) {
		t.Fatalf("Run returned %v, want ErrLockLost", runErr)
	}
	if stats := running.manager.Snapshot(); stats.Running != 0 {
		t.Errorf("running=%d after the lock loss, want the worker released", stats.Running)
	}
	if _, err := process.Probe(running.worker.PID); err == nil {
		t.Errorf("worker pid %d is still alive after the lock loss", running.worker.PID)
	}

	holder, err := running.raw.Get(ctx, lock).Result()
	if err != nil {
		t.Fatalf("read the lock after the loser stopped: %v", err)
	}
	// Releasing compares the owner token; a blind DEL would delete the new owner's lock.
	if holder != "another-instance" {
		t.Errorf("lock holder = %q, want the new owner's token untouched", holder)
	}
}

// TestShouldFenceAtTheSilenceBoundary pins the fence threshold: silence is tolerated for one
// TTL, the moment any other instance could take the key, plus slack for a renewal that was in
// flight. Fencing earlier would stop workers whose lock is provably still theirs.
func TestShouldFenceAtTheSilenceBoundary(t *testing.T) {
	if lockSilenceAllowance <= lockTTL {
		t.Fatalf("lockSilenceAllowance = %s, must outlive lockTTL = %s", lockSilenceAllowance, lockTTL)
	}

	allowance := lockSilenceAllowance
	confirmed := time.Unix(1_700_000_000, 0)
	cases := []struct {
		name    string
		elapsed time.Duration
		want    bool
	}{
		{"just confirmed", 0, false},
		{"one TTL later", lockTTL, false},
		{"one millisecond before the allowance", allowance - time.Millisecond, false},
		{"exactly at the allowance", allowance, true},
		{"well past the allowance", allowance + 5*time.Second, true},
	}
	for _, tc := range cases {
		if got := shouldFence(confirmed, confirmed.Add(tc.elapsed), allowance); got != tc.want {
			t.Errorf("%s (%s): shouldFence = %v, want %v", tc.name, tc.elapsed, got, tc.want)
		}
	}
}

// TestShortPoolNamesTheQueuesItCannotServe pins the visibility rule for a pool shorter
// than its queue list: round-robin slots 0..min-1 leave the tail of the list unserved, so
// startup says which queues those are instead of leaving it to be discovered. An equal or
// larger pool is silent, because nothing is missing.
// job builds the record a consumer would hand the store for one finished attempt.
func job(id, queue, outcome string, durationMS int64, at time.Time) metrics.JobRecord {
	return metrics.JobRecord{
		EventID:    id,
		JobID:      "job-" + id,
		UUID:       "uuid-" + id,
		Class:      `App\Jobs\Synthetic`,
		Queue:      queue,
		Connection: "redis",
		Outcome:    outcome,
		Attempts:   1,
		DurationMS: durationMS,
		FinishedAt: at,
	}
}

func TestShortPoolNamesTheQueuesItCannotServe(t *testing.T) {
	tests := []struct {
		name    string
		queues  []string
		workers int
		want    []string
	}{
		{"one worker, three queues", []string{"default", "emails", "notifications"}, 1, []string{"emails", "notifications"}},
		{"one worker per queue", []string{"default", "emails", "notifications"}, 3, nil},
		{"more workers than queues", []string{"default", "emails"}, 5, nil},
		{"no workers at all", []string{"default", "emails"}, 0, []string{"default", "emails"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			sup := &config.Supervisor{
				ID:      "default-supervisor",
				Queues:  tc.queues,
				Workers: config.Workers{Min: tc.workers, Max: tc.workers},
			}
			logger := slog.New(slog.NewTextHandler(&logs, nil))

			if got := unservedQueues(tc.queues, tc.workers); strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("unserved = %v, want %v", got, tc.want)
			}
			warnIfShortPool(logger, sup)
			if tc.want == nil {
				if logs.Len() != 0 {
					t.Errorf("logged %q for a pool that serves every queue", logs.String())
				}
				return
			}
			line := logs.String()
			if !strings.Contains(line, "shorter than its queue list") {
				t.Errorf("log = %q, want one warning naming the short pool", line)
			}
			for _, queue := range tc.want {
				if !strings.Contains(line, queue) {
					t.Errorf("log = %q, want the unserved queue %q named", line, queue)
				}
			}
		})
	}
}

// TestLockSilenceFencesTheService proves the silent path end to end inside the process: a
// client that never confirms a renewal is treated as a lost lock once the allowance passes,
// so the worker is released instead of supervising a pool this instance cannot hold.
func TestLockSilenceFencesTheService(t *testing.T) {
	// The allowance has to outlive the first manager tick, otherwise the service fences
	// before a worker exists and this proves nothing about releasing one.
	running := startService(t, func(service *Service) {
		service.renewLock = func(context.Context, string, time.Duration) (bool, error) {
			return false, errors.New("redis is unreachable")
		}
		service.renewInterval = 20 * time.Millisecond
		service.fenceAfter = 3 * time.Second
	})

	runErr := running.waitRun(t, 20*time.Second)
	if !errors.Is(runErr, ErrLockLost) {
		t.Fatalf("Run returned %v, want ErrLockLost", runErr)
	}
	if !strings.Contains(runErr.Error(), "not confirmed ownership") {
		t.Errorf("error = %q, want the unconfirmed renewals named as the reason", runErr)
	}
	if stats := running.manager.Snapshot(); stats.Running != 0 {
		t.Errorf("running=%d after the lock was presumed gone, want the worker released", stats.Running)
	}
	if _, err := process.Probe(running.worker.PID); err == nil {
		t.Errorf("worker pid %d is still alive after the lock was presumed gone", running.worker.PID)
	}
}

// delayedLockLoss finishes the write only after hold, so a test can tell whether Run left before the
// record landed: with the write still sleeping, the record it is about to publish does not exist yet.
type delayedLockLoss struct {
	hold    time.Duration
	started chan struct{}
	once    sync.Once

	mu     sync.Mutex
	count  int
	reason string
	starts int
}

func (d *delayedLockLoss) RecordSupervisorStart(context.Context) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.starts++
	return d.starts, nil
}

func (d *delayedLockLoss) RecordSupervisorLockLoss(_ context.Context, _ time.Time, reason string) (int, error) {
	d.once.Do(func() { close(d.started) })
	time.Sleep(d.hold)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.count++
	d.reason = reason
	return d.count, nil
}

func (d *delayedLockLoss) SupervisorLockLoss(context.Context) (redis.LossRecord, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return redis.LossRecord{Count: d.count, Reason: d.reason}, nil
}

func (d *delayedLockLoss) recorded() (int, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.count, d.reason
}

// TestRunWaitsForTheLossRecordBeforeReturning pins the join the async write depends on. The fence
// starts the record and returns so the workers stop at once, which means nothing but Run's wait keeps
// the write alive past the drain; without it the process exits with the write half-done and the loss
// leaves no durable trace (docs/adr/0004). The fixture holds the write open long enough that a Run
// which returned early would be caught with nothing recorded.
func TestRunWaitsForTheLossRecordBeforeReturning(t *testing.T) {
	record := &delayedLockLoss{hold: 3 * time.Second, started: make(chan struct{})}
	running := startService(t, func(service *Service) {
		service.losses = record
		service.renewLock = func(context.Context, string, time.Duration) (bool, error) {
			return false, errors.New("redis is unreachable")
		}
		service.renewInterval = 20 * time.Millisecond
		service.fenceAfter = 3 * time.Second
	})

	// The fence has fired and the write is under way; from here the write is the slow part.
	select {
	case <-record.started:
	case <-time.After(20 * time.Second):
		t.Fatal("the fence never started the loss record write")
	}

	runErr := running.waitRun(t, 30*time.Second)
	if !errors.Is(runErr, ErrLockLost) {
		t.Fatalf("Run returned %v, want ErrLockLost", runErr)
	}

	if count, reason := record.recorded(); count != 1 || reason == "" {
		t.Fatalf("Run returned with %d recorded losses (reason %q), want the write joined before the return", count, reason)
	}
	// And the process's last report carries it, which is what the next instance will read anyway.
	if published := running.service.Report().Lock; published.LossCount != 1 || published.LastLossAt == 0 {
		t.Errorf("lock = %+v, want the recorded loss published before the exit", published)
	}
}

// stubFailer stands in for the application adapter on the retry path, so the service's own
// decision — ask the adapter, log what happened, pass the application's answer through — can
// be read without a Laravel application.
type stubFailer struct {
	ids         []string
	forgotten   []string
	err         error
	forgetErr   error
	failedPage  adapter.FailedJobsPage
	failedErr   error
	failedQuery adapter.FailedJobQuery
}

func (s *stubFailer) RetryFailedJob(_ context.Context, id string) error {
	s.ids = append(s.ids, id)
	return s.err
}

func (s *stubFailer) ForgetFailedJob(_ context.Context, id string) error {
	s.forgotten = append(s.forgotten, id)
	return s.forgetErr
}

func (s *stubFailer) FailedJobs(_ context.Context, query adapter.FailedJobQuery) (adapter.FailedJobsPage, error) {
	s.failedQuery = query
	return s.failedPage, s.failedErr
}

func TestServiceFailedJobsAsksTheApplication(t *testing.T) {
	// The store is the application's, so the service asks the adapter for the page it was
	// given and returns the application's answer unchanged (docs/adr/0013).
	failer := &stubFailer{failedPage: adapter.FailedJobsPage{
		FailedJobs: []adapter.FailedJob{{ID: "17", Queue: "default"}},
		NextBefore: "17",
	}}
	service := &Service{failer: failer}

	page, err := service.FailedJobs(context.Background(), adapter.FailedJobQuery{Limit: 2, Before: "9"})
	if err != nil {
		t.Fatalf("FailedJobs: %v", err)
	}
	if failer.failedQuery != (adapter.FailedJobQuery{Limit: 2, Before: "9"}) {
		t.Errorf("adapter was asked for %+v, want the page", failer.failedQuery)
	}
	if len(page.FailedJobs) != 1 || page.FailedJobs[0].ID != "17" || page.NextBefore != "17" {
		t.Errorf("page = %+v, want the adapter's answer", page)
	}
}

func TestServiceFailedJobsReportsAMissingAdapter(t *testing.T) {
	service := &Service{}

	if _, err := service.FailedJobs(context.Background(), adapter.FailedJobQuery{Limit: 10}); err == nil {
		t.Fatal("FailedJobs with no adapter = nil, want an error")
	}
}

func TestServiceRetryFailedJobAsksTheApplication(t *testing.T) {
	failer := &stubFailer{}
	logs := &bytes.Buffer{}
	service := &Service{log: slog.New(slog.NewJSONHandler(logs, nil)), failer: failer}

	if err := service.RetryFailedJob(context.Background(), "job-1"); err != nil {
		t.Fatalf("RetryFailedJob: %v", err)
	}
	if len(failer.ids) != 1 || failer.ids[0] != "job-1" {
		t.Fatalf("adapter was asked for %v, want [job-1]", failer.ids)
	}
	if !strings.Contains(logs.String(), "failed job retry requested") {
		t.Errorf("log = %q, want the retry to be recorded", logs.String())
	}
}

func TestServiceRetryFailedJobPassesAMissingRecordThrough(t *testing.T) {
	// The application says whether it still stores the job; the service does not decide that
	// itself, so the endpoint's 404 comes from the one place that knows.
	failer := &stubFailer{err: adapter.ErrFailedJobNotFound}
	service := &Service{log: slog.New(slog.NewTextHandler(io.Discard, nil)), failer: failer}

	if err := service.RetryFailedJob(context.Background(), "job-1"); !errors.Is(err, adapter.ErrFailedJobNotFound) {
		t.Fatalf("error = %v, want the adapter's not-found passed through", err)
	}
}

func TestServiceForgetFailedJobAsksTheApplication(t *testing.T) {
	failer := &stubFailer{}
	logs := &bytes.Buffer{}
	service := &Service{log: slog.New(slog.NewJSONHandler(logs, nil)), failer: failer}

	if err := service.ForgetFailedJob(context.Background(), "job-1"); err != nil {
		t.Fatalf("ForgetFailedJob: %v", err)
	}
	if len(failer.forgotten) != 1 || failer.forgotten[0] != "job-1" {
		t.Fatalf("adapter was asked to forget %v, want [job-1]", failer.forgotten)
	}
	if !strings.Contains(logs.String(), "failed job delete requested") {
		t.Errorf("log = %q, want the deletion to be recorded", logs.String())
	}
}

func TestServiceForgetFailedJobPassesAMissingRecordThrough(t *testing.T) {
	// A job the application already forgot is its answer to give, so the endpoint's 404 comes
	// from the adapter rather than from a decision made here.
	failer := &stubFailer{forgetErr: adapter.ErrFailedJobNotFound}
	service := &Service{log: slog.New(slog.NewTextHandler(io.Discard, nil)), failer: failer}

	if err := service.ForgetFailedJob(context.Background(), "job-1"); !errors.Is(err, adapter.ErrFailedJobNotFound) {
		t.Fatalf("error = %v, want the adapter's not-found passed through", err)
	}
}

// TestReprobeCapabilitiesPublishesTheAnswerItReadNow is the manual repair check end to end at the
// service boundary: an administrator asks for a re-read instead of waiting out the interval or
// restarting the service, and the answer that read produced is what the endpoint publishes — a
// failure included, because a caller waiting on the result has to be told the truth rather than
// shown the answer from before their repair (docs/adr/0014).
func TestReprobeCapabilitiesPublishesTheAnswerItReadNow(t *testing.T) {
	readable := adapter.Capabilities{Schema: adapter.SchemaVersion, Package: "gohorizon/laravel", PackageVersion: "0.1.0"}
	unreadable := adapter.Capabilities{Schema: adapter.SchemaVersion + 1}
	failure := errors.New("gohorizon:capabilities: exit status 1: could not open input file: artisan")

	probe := &scriptedProbe{answers: []probeAnswer{
		{caps: readable}, // the repair
		{err: failure},   // and a forced read that fails
	}}
	records := &bytes.Buffer{}
	service := &Service{
		log:     slog.New(slog.NewJSONHandler(io.Discard, nil)),
		appID:   "app",
		probe:   probe,
		probed:  unreadable,
		auditor: audit.New(slog.New(slog.NewJSONHandler(records, nil))),
	}

	// The repair: one call, no interval waited, and the descriptor is readable again. The read
	// carries the answer and the date it was taken, because a caller reading it is reading one
	// snapshot rather than asking twice.
	read := service.ReprobeCapabilities(context.Background())
	if read.Err != nil || !read.Capabilities.Supported() || read.Capabilities.Package != "gohorizon/laravel" {
		t.Fatalf("answer = %+v; want the repaired answer", read)
	}
	if read.LastReadAt == 0 {
		t.Error("last_read_at = 0, want the instant this read answered")
	}
	if published, publishedErr := service.Capabilities(); publishedErr != nil || !published.Supported() {
		t.Errorf("published = %+v, %v; want the answer the read produced", published, publishedErr)
	}
	if since := service.CapabilityRead().ReadOnlySince; since != 0 {
		t.Errorf("read_only_since = %d, want it cleared by the repair", since)
	}

	// A forced read that fails is published at once, where a scheduled one would have kept the
	// last answer: the caller asked what the deployment is now.
	read = service.ReprobeCapabilities(context.Background())
	if read.Err == nil || !strings.Contains(read.Err.Error(), "artisan") {
		t.Fatalf("answer = %+v; want the read's own failure", read)
	}
	if published, publishedErr := service.Capabilities(); publishedErr == nil || published.Supported() {
		t.Errorf("published = %+v, %v; want the forced read's failure", published, publishedErr)
	}
	if service.CapabilityRead().ReadOnlySince == 0 {
		t.Error("read_only_since = 0, want the instant the forced read found the deployment unreadable")
	}

	if probe.readCount() != 2 {
		t.Errorf("reads = %d, want one per call", probe.readCount())
	}
	lines := auditRecords(t, records.Bytes())
	if len(lines) != 2 {
		t.Fatalf("records = %d, want one per transition (%s)", len(lines), records)
	}
	if !strings.Contains(lines[0].Detail, "readable again") {
		t.Errorf("first detail = %q, want the repair", lines[0].Detail)
	}
	if !strings.Contains(lines[1].Detail, "read-only") {
		t.Errorf("second detail = %q, want the forced read's failure", lines[1].Detail)
	}
}

// fixtureJobsStream is the job transport without Redis: one queued batch, then blocking reads
// that end with the context, and every acknowledgement recorded.
type fixtureJobsStream struct {
	mu      sync.Mutex
	batches [][]redis.StreamMessage
	acks    []string
	// deadList is the dead-letter listing, newest first, as the stream orders it.
	deadList []redis.DeadEntry
	// handled and discarded are the records, per pipeline, that outlive a runner.
	handled   map[string]int
	discarded map[string]int
}

func (f *fixtureJobsStream) EnsureJobsGroup(context.Context, string, string) error { return nil }

func (f *fixtureJobsStream) ReadJobsGroup(ctx context.Context, _, _, _, id string, count int64, block time.Duration) ([]redis.StreamMessage, error) {
	f.mu.Lock()
	if id == "0" || len(f.batches) == 0 {
		f.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(block):
			return nil, nil
		}
	}
	batch := f.batches[0]
	f.batches = f.batches[1:]
	f.mu.Unlock()

	if int64(len(batch)) > count {
		batch = batch[:count]
	}
	return batch, nil
}

func (f *fixtureJobsStream) ClaimJobsGroup(context.Context, string, string, string, time.Duration, int64) ([]redis.StreamMessage, error) {
	return nil, nil
}

func (f *fixtureJobsStream) AckJobs(_ context.Context, pipeline, _ string, ids ...string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.handled == nil {
		f.handled = make(map[string]int)
	}
	f.acks = append(f.acks, ids...)
	f.handled[pipeline] += len(ids)
	return f.handled[pipeline], nil
}

func (f *fixtureJobsStream) HandledJobs(_ context.Context, pipeline string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.handled[pipeline], nil
}

func (f *fixtureJobsStream) DiscardedJobs(_ context.Context, pipeline string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.discarded[pipeline], nil
}

func (f *fixtureJobsStream) DiscardJobs(_ context.Context, pipeline, _, id string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.discarded == nil {
		f.discarded = make(map[string]int)
	}
	f.acks = append(f.acks, id)
	f.discarded[pipeline]++
	return f.discarded[pipeline], nil
}

// DeadLetteredJobs answers that no entry has been dead-lettered.
func (f *fixtureJobsStream) DeadLetteredJobs(context.Context, string) (int, error) {
	return 0, nil
}

// blockingBacklogStream answers the dead-letter backlog only when its context ends, as a Redis that
// has stopped answering does; every other read is the fixture's.
type blockingBacklogStream struct{ *fixtureJobsStream }

func (blockingBacklogStream) DeadLetterBacklog(ctx context.Context, _ string) (int, error) {
	<-ctx.Done()
	return 0, ctx.Err()
}

// DeadLetterBacklog answers that the dead-letter stream is empty.
func (f *fixtureJobsStream) DeadJobs(_ context.Context, _, before string, count int64) ([]redis.DeadEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return deadPage(f.deadList, before, count), nil
}

func (f *fixtureJobsStream) DeadLetterBacklog(context.Context, string) (int, error) {
	return 0, nil
}

// DeadLetterJob answers that no entry has used its attempts: the fixture's jobs are delivered
// once, so a supervisor test never reaches the dead-letter path through this fake.
func (f *fixtureJobsStream) DeadLetterJob(context.Context, string, string, string, int, string, string, string) (bool, error) {
	return false, nil
}

func (f *fixtureJobsStream) acked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.acks...)
}

// jobEnvelope is one published job for a configured pipeline.
func jobEnvelope(t *testing.T, app config.Application, pipeline, handler string) redis.StreamMessage {
	t.Helper()
	body, err := json.Marshal(jobsapi.Envelope{
		ProtocolVersion: jobsapi.Version,
		JobID:           "01J00000000000000000000aa",
		Application:     app.ID,
		Pipeline:        pipeline,
		Handler:         handler,
		IdempotencyKey:  "fixture:1",
		Payload:         json.RawMessage(`{"record_id":"1"}`),
	})
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return redis.StreamMessage{ID: "01J00000000000000000000aa", Fields: map[string]string{"payload": string(body)}}
}

// TestServicePipelinesRunBesideTheManagers is the wiring: a configured pipeline produces a
// runner, the service starts it, a published job reaches its handler, and cancelling the
// service's context stops the pipeline with the acknowledgement already written.
func TestServicePipelinesRunBesideTheManagers(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app := config.Application{
		ID:          "production",
		Environment: "production",
		Pipelines: []config.Pipeline{{
			Name:     "provider-ingestion",
			Handlers: []string{"provider.fetch-and-store"},
		}},
	}
	keys, err := redis.NewKeys(app.ID, app.Environment)
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}

	var handled atomic.Int32
	handlers := map[string]jobsapi.Handler{
		"provider.fetch-and-store": jobsapi.HandlerFunc(func(context.Context, jobsapi.Envelope) error {
			handled.Add(1)
			return nil
		}),
	}
	streams := &fixtureJobsStream{
		batches: [][]redis.StreamMessage{{jobEnvelope(t, app, "provider-ingestion", "provider.fetch-and-store")}},
	}

	runners, err := buildRunners(&app, keys, handlers, streams, "owner-jobs", logger)
	if err != nil {
		t.Fatalf("buildRunners: %v", err)
	}
	if len(runners) != 1 {
		t.Fatalf("built %d runners, want one per configured pipeline", len(runners))
	}

	service := &Service{log: logger, pipelines: runners}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	service.startPipelines(ctx, &wg)

	waitUntil(t, 5*time.Second, func() bool { return handled.Load() == 1 }, "the job to reach its handler")

	cancel()
	stopped := make(chan struct{})
	go func() {
		wg.Wait()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the pipeline did not stop with the service")
	}
	if got := streams.acked(); len(got) != 1 {
		t.Errorf("acks = %v, want the finished delivery acknowledged", got)
	}
}

// TestJobPipelineCountersReachTheReport is the report's half of the job plane: the runner's own
// counters — the delivery it handled, the one whose handler failed and the one it discarded
// because a retry cannot fix it — are published per pipeline, so /metrics can label them.
func TestJobPipelineCountersReachTheReport(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app := config.Application{
		ID:          "production",
		Environment: "production",
		Pipelines: []config.Pipeline{{
			Name:     "provider-ingestion",
			Handlers: []string{"provider.fetch-and-store", "provider.fails"},
		}},
	}
	keys, err := redis.NewKeys(app.ID, app.Environment)
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}

	handlers := map[string]jobsapi.Handler{
		"provider.fetch-and-store": jobsapi.HandlerFunc(func(context.Context, jobsapi.Envelope) error { return nil }),
		"provider.fails": jobsapi.HandlerFunc(func(context.Context, jobsapi.Envelope) error {
			return errors.New("the handler failed")
		}),
	}
	streams := &fixtureJobsStream{
		batches: [][]redis.StreamMessage{{
			jobEnvelope(t, app, "provider-ingestion", "provider.fetch-and-store"),
			jobEnvelope(t, app, "provider-ingestion", "provider.fails"),
			// Not an envelope at all: a redelivery would fail the same way, so a discard.
			{ID: "01J00000000000000000000bb", Fields: map[string]string{"payload": "not an envelope"}},
		}},
	}

	runners, err := buildRunners(&app, keys, handlers, streams, "owner-jobs", logger)
	if err != nil {
		t.Fatalf("buildRunners: %v", err)
	}
	service := &Service{log: logger, pipelines: runners}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	service.startPipelines(ctx, &wg)

	waitUntil(t, 5*time.Second, func() bool {
		stats := runners[0].Stats()
		return stats.Handled == 1 && stats.Failed == 1 && stats.Discarded == 1
	}, "the three deliveries to be handled, failed and discarded")
	cancel()
	wg.Wait()

	// The windows are the other half of the report: handled and discarded are live totals that
	// survive a restart, failed is this run's, and the payload says so rather than leaving a reader
	// to guess it.
	// The fixture never exhausts an entry, so its dead-letter count is a lifetime zero: the counter
	// is reported, and it reads zero rather than being left out of the row.
	want := health.JobPipeline{
		Application:  "production",
		Pipeline:     "provider-ingestion",
		Handled:      health.Lifetime(1),
		Failed:       health.SinceStart(1),
		Discarded:    health.Lifetime(1),
		DeadLettered: health.Lifetime(0),
	}
	got := jobPipelines(runners)
	if len(got) != 1 || got[0].DeadLetterBacklog == nil || *got[0].DeadLetterBacklog != health.Current(0) {
		t.Fatalf("jobs = %+v, want one row whose dead-letter backlog is read as zero", got)
	}
	got[0].DeadLetterBacklog = nil
	if got[0] != want {
		t.Errorf("jobs = %+v, want %+v", got[0], want)
	}
}

// TestServicePipelinesRefuseAHandlerThisBuildDoesNotImplement is the other half of the same
// wiring: a pipeline names code, and naming code that is not in this binary is a refusal rather
// than a runner that reads work it can never execute.
func TestServicePipelinesRefuseAHandlerThisBuildDoesNotImplement(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app := config.Application{
		ID:          "production",
		Environment: "production",
		Pipelines: []config.Pipeline{{
			Name:     "provider-ingestion",
			Handlers: []string{"provider.fetch-and-store"},
		}},
	}
	keys, err := redis.NewKeys(app.ID, app.Environment)
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}

	_, err = buildRunners(&app, keys, nil, &fixtureJobsStream{}, "owner-jobs", logger)
	if err == nil {
		t.Fatal("buildRunners accepted a pipeline whose handler this build does not implement")
	}
	for _, want := range []string{"provider-ingestion", "provider.fetch-and-store", "WithHandlers"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

// TestServiceWithoutPipelinesBuildsNoRunners pins the additive default: an application that
// configures no pipeline starts no job runtime.
func TestServiceWithoutPipelinesBuildsNoRunners(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app := &config.Application{ID: "production", Environment: "production"}
	keys, err := redis.NewKeys(app.ID, app.Environment)
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	runners, err := buildRunners(app, keys, nil, &fixtureJobsStream{}, "owner-jobs", logger)
	if err != nil {
		t.Fatalf("buildRunners: %v", err)
	}
	if len(runners) != 0 {
		t.Errorf("built %d runners for an application with no pipelines", len(runners))
	}
}

// TestNewAppliesTheAOFGuardToConfiguredPipelines runs the real startup path against the Redis on
// this machine: a config with a pipeline either starts, when that server can keep a job, or is
// refused with the guard's sentence, when it cannot. Either branch is the decision
// (docs/adr/0015 item 4); the test asserts whichever the server in front of it requires.
func TestNewAppliesTheAOFGuardToConfiguredPipelines(t *testing.T) {
	const address = "127.0.0.1:6379"
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	raw := goredis.NewClient(&goredis.Options{Addr: address})
	if err := raw.Ping(ctx).Err(); err != nil {
		_ = raw.Close()
		t.Skipf("redis at %s is unavailable: %v", address, err)
	}
	defer raw.Close()

	persistenceInfo, err := raw.Info(ctx, "persistence").Result()
	if err != nil {
		t.Fatalf("INFO persistence: %v", err)
	}
	memoryInfo, err := raw.Info(ctx, "memory").Result()
	if err != nil {
		t.Fatalf("INFO memory: %v", err)
	}
	persistence := redis.ParsePersistence(persistenceInfo, memoryInfo)

	t.Setenv("GOHORIZON_TEST_CAPABILITIES", capabilitiesPayload("90"))
	cfg := preflightConfig(t, 60)
	cfg.Redis.Address = address
	cfg.Applications[0].ID = "jobsguard" + strconv.FormatInt(time.Now().UnixNano(), 36)
	cfg.Applications[0].Pipelines = []config.Pipeline{{
		Name:     "provider-ingestion",
		Handlers: []string{"fixture.handler"},
	}}
	handlers := WithHandlers(map[string]jobsapi.Handler{
		"fixture.handler": jobsapi.HandlerFunc(func(context.Context, jobsapi.Envelope) error { return nil }),
	})

	service, err := New(ctx, cfg, logger, handlers)
	guard := persistence.RequireForJobs()
	switch {
	case guard != nil:
		if err == nil {
			_ = service.Close()
			t.Fatalf("New started the jobs runtime on a Redis that cannot keep a job (%v)", guard)
		}
		if !strings.Contains(err.Error(), "jobs runtime refuses to start") {
			t.Errorf("startup error = %q, want the guard's sentence", err)
		}
	case err != nil:
		t.Fatalf("New: %v", err)
	default:
		if len(service.pipelines) != 1 {
			t.Errorf("built %d pipelines, want the configured one", len(service.pipelines))
		}
		if err := service.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}
}

// recordingSink stands in for the application's database: what the shipped handler asks it to
// write, without a MySQL server on this machine.
type recordingSink struct {
	mu      sync.Mutex
	records []provider.Record
}

func (s *recordingSink) Store(_ context.Context, record provider.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, record)
	return nil
}

func (s *recordingSink) snapshot() []provider.Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]provider.Record(nil), s.records...)
}

// TestConfiguredPipelineRunsItsHandlerEndToEnd is the whole path with nothing faked but the
// database: a pipeline is configured with the shipped handler, an envelope is published to the
// real Redis stream, the runner reads it, the handler validates it and hands it to its sink, and
// the delivery is acknowledged. The AOF guard is the one thing this skips — the Redis on this
// machine has aof_enabled:0, so the service would refuse to start the same pipeline, which
// TestNewAppliesTheAOFGuardToConfiguredPipelines covers.
func TestConfiguredPipelineRunsItsHandlerEndToEnd(t *testing.T) {
	const address = "127.0.0.1:6379"
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	raw := goredis.NewClient(&goredis.Options{Addr: address})
	if err := raw.Ping(ctx).Err(); err != nil {
		_ = raw.Close()
		t.Skipf("redis at %s is unavailable: %v", address, err)
	}
	defer raw.Close()

	app := config.Application{
		ID:          "jobse2e" + strconv.FormatInt(time.Now().UnixNano(), 36),
		Environment: "production",
		Pipelines: []config.Pipeline{{
			Name:     "provider-ingestion",
			Handlers: []string{provider.HandlerName},
			Table:    "provider_records",
		}},
	}
	keys, err := redis.NewKeys(app.ID, app.Environment)
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	stream, err := keys.Jobs("provider-ingestion")
	if err != nil {
		t.Fatalf("Jobs: %v", err)
	}
	group, err := keys.JobsGroup("provider-ingestion")
	if err != nil {
		t.Fatalf("JobsGroup: %v", err)
	}
	client, err := redis.Open(ctx, redis.Config{Address: address, DialTimeout: time.Second}, keys)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = raw.Del(cleanup, stream).Err()
		_ = client.Close()
	}()

	// Published before the runner starts, so the group is created at 0 and reads it: the same
	// ordering a producer that got ahead of the service creates.
	body, err := json.Marshal(jobsapi.Envelope{
		ProtocolVersion: jobsapi.Version,
		JobID:           "01J00000000000000000000e2",
		Application:     app.ID,
		Pipeline:        "provider-ingestion",
		Handler:         provider.HandlerName,
		IdempotencyKey:  "provider-a:record:12345",
		Payload:         json.RawMessage(`{"source":"provider-a","record_id":"12345","data":{"total":420}}`),
	})
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	if err := raw.XAdd(ctx, &goredis.XAddArgs{
		Stream: stream,
		Values: map[string]any{"payload": string(body)},
	}).Err(); err != nil {
		t.Fatalf("XAdd: %v", err)
	}

	sink := &recordingSink{}
	runners, err := buildRunners(&app, keys, map[string]jobsapi.Handler{
		provider.HandlerName: provider.FetchAndStore{Sink: sink},
	}, client, "e2e-jobs", logger)
	if err != nil {
		t.Fatalf("buildRunners: %v", err)
	}

	service := &Service{log: logger, pipelines: runners}
	runCtx, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	service.startPipelines(runCtx, &wg)
	defer func() {
		stop()
		stopped := make(chan struct{})
		go func() {
			wg.Wait()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-time.After(15 * time.Second):
			t.Error("the pipeline did not stop")
		}
	}()

	waitUntil(t, 10*time.Second, func() bool { return len(sink.snapshot()) == 1 }, "the handler to store the record")
	waitUntil(t, 10*time.Second, func() bool {
		pending, err := raw.XPending(ctx, stream, group).Result()
		return err == nil && pending.Count == 0
	}, "the delivery to be acknowledged")

	records := sink.snapshot()
	if records[0].IdempotencyKey != "provider-a:record:12345" {
		t.Errorf("idempotency key = %q, want the envelope's", records[0].IdempotencyKey)
	}
	if records[0].Source != "provider-a" || records[0].RecordID != "12345" {
		t.Errorf("record = %+v, want the payload's identifiers", records[0])
	}
	if string(records[0].Data) != `{"total":420}` {
		t.Errorf("data = %s, want it unchanged", records[0].Data)
	}
}

// failingBacklogStream answers one pipeline's backlog with an error, as a store that refuses one read
// does, and every other pipeline's with the fixture's empty answer.
type failingBacklogStream struct {
	*fixtureJobsStream
	failing string
}

func (f failingBacklogStream) DeadLetterBacklog(_ context.Context, pipeline string) (int, error) {
	if pipeline == f.failing {
		return 0, errors.New("the store refused the read")
	}
	return 0, nil
}

// TestJobPipelinesLeaveOutOnlyTheBacklogThatFailedToRead: a refused read omits that pipeline's
// backlog and nothing else. Its counters and the other pipelines' backlogs are reported as usual, so
// one failed read does not hide the rest of the report.
func TestJobPipelinesLeaveOutOnlyTheBacklogThatFailedToRead(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app := config.Application{ID: "production", Environment: "production"}
	for _, name := range []string{"fine", "broken"} {
		app.Pipelines = append(app.Pipelines, config.Pipeline{Name: name, Handlers: []string{"provider.fetch-and-store"}})
	}
	keys, err := redis.NewKeys(app.ID, app.Environment)
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	handlers := map[string]jobsapi.Handler{
		"provider.fetch-and-store": jobsapi.HandlerFunc(func(context.Context, jobsapi.Envelope) error { return nil }),
	}
	streams := failingBacklogStream{fixtureJobsStream: &fixtureJobsStream{}, failing: "broken"}
	runners, err := buildRunners(&app, keys, handlers, streams, "owner-jobs", logger)
	if err != nil {
		t.Fatalf("buildRunners: %v", err)
	}

	rows := jobPipelines(runners)
	if len(rows) != 2 {
		t.Fatalf("jobPipelines returned %d rows, want 2", len(rows))
	}
	for _, row := range rows {
		switch row.Pipeline {
		case "fine":
			if row.DeadLetterBacklog == nil || *row.DeadLetterBacklog != health.Current(0) {
				t.Errorf("pipeline %q backlog = %v, want it reported as zero", row.Pipeline, row.DeadLetterBacklog)
			}
		case "broken":
			if row.DeadLetterBacklog != nil {
				t.Errorf("pipeline %q reports a backlog its read refused: %+v", row.Pipeline, *row.DeadLetterBacklog)
			}
		default:
			t.Errorf("unexpected pipeline %q", row.Pipeline)
		}
		if row.DeadLettered != health.Lifetime(0) {
			t.Errorf("pipeline %q lost its lifetime dead-letter count: %+v", row.Pipeline, row.DeadLettered)
		}
	}
}

// TestJobPipelinesBoundTheBacklogReadsOfAWholeReport: the backlog reads share one deadline, so a
// report waits for Redis once, not once per pipeline. With four pipelines that never answer, a
// deadline per pipeline would take four bounds; the report must come back within two.
func TestJobPipelinesBoundTheBacklogReadsOfAWholeReport(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app := config.Application{ID: "production", Environment: "production"}
	for _, name := range []string{"one", "two", "three", "four"} {
		app.Pipelines = append(app.Pipelines, config.Pipeline{Name: name, Handlers: []string{"provider.fetch-and-store"}})
	}
	keys, err := redis.NewKeys(app.ID, app.Environment)
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	handlers := map[string]jobsapi.Handler{
		"provider.fetch-and-store": jobsapi.HandlerFunc(func(context.Context, jobsapi.Envelope) error { return nil }),
	}
	runners, err := buildRunners(&app, keys, handlers, blockingBacklogStream{&fixtureJobsStream{}}, "owner-jobs", logger)
	if err != nil {
		t.Fatalf("buildRunners: %v", err)
	}

	started := time.Now()
	rows := jobPipelines(runners)
	if elapsed := time.Since(started); elapsed > 2*backlogReadTimeout {
		t.Errorf("jobPipelines took %v with Redis silent; the reads must share one %v bound", elapsed, backlogReadTimeout)
	}
	if len(rows) != len(app.Pipelines) {
		t.Fatalf("jobPipelines returned %d rows, want %d", len(rows), len(app.Pipelines))
	}
	for _, row := range rows {
		if row.DeadLetterBacklog != nil {
			t.Errorf("pipeline %q reports a backlog it could not read: %+v", row.Pipeline, *row.DeadLetterBacklog)
		}
	}
}

func (f *fixtureJobsStream) DeadJobPayload(context.Context, string, string) (string, string, bool, error) {
	return "", "", false, nil
}

func (f *fixtureJobsStream) RequeueDeadJob(context.Context, string, string, string) (string, bool, error) {
	return "", false, nil
}

func (f *fixtureJobsStream) PurgeDeadJob(context.Context, string, string) (bool, error) {
	return false, nil
}

// deadPage answers a DeadJobs read from entries held newest first, the way the stream orders them: the
// entries after before, up to count.
func deadPage(entries []redis.DeadEntry, before string, count int64) []redis.DeadEntry {
	start := 0
	if before != "" {
		start = len(entries)
		for i, entry := range entries {
			if entry.ID == before {
				start = i + 1
				break
			}
		}
	}
	end := start + int(count)
	if end > len(entries) {
		end = len(entries)
	}
	return entries[start:end]
}

func TestConfiguredQueuesLeavesOutStreamPipelines(t *testing.T) {
	// In production the galera pipeline and the galera Laravel queue share a name: the depth sampler must read the
	// queue for the queue supervisor and never treat the stream supervisor's pipeline as one.
	app := &config.Application{Supervisors: []config.Supervisor{
		{ID: "galera-supervisor", Kind: config.SupervisorKindQueue, Queues: []string{"galera"}},
		{ID: "galera-stream", Kind: config.SupervisorKindStream, Pipelines: []string{"galera", "ingest"}},
	}}
	if got := strings.Join(configuredQueues(app), ","); got != "galera" {
		t.Errorf("configuredQueues = %q, want only the Laravel queue galera", got)
	}
}
