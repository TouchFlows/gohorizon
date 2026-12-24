package adapter

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/gohorizon/gohorizon/internal/config"
	"github.com/gohorizon/gohorizon/internal/errtext"
)

// TestCapabilitiesHelperProcess stands in for `php artisan`: it prints
// GOHORIZON_TEST_CAPABILITIES and exits with GOHORIZON_TEST_CAPABILITIES_EXIT.
func TestCapabilitiesHelperProcess(t *testing.T) {
	payload, ok := os.LookupEnv("GOHORIZON_TEST_CAPABILITIES")
	if !ok {
		t.Skip("helper process only; launched by the capabilities tests")
	}
	os.Stdout.WriteString(payload)
	if os.Getenv("GOHORIZON_TEST_CAPABILITIES_EXIT") == "1" {
		os.Exit(1)
	}
	os.Exit(0)
}

func testProbe(t *testing.T) Probe {
	t.Helper()
	return Probe{
		PHP:     os.Args[0],
		Artisan: "-test.run=TestCapabilitiesHelperProcess",
		Dir:     t.TempDir(),
	}
}

// capabilitiesJSON is the documented payload, including fields GoHorizon ignores.
func capabilitiesJSON(retryAfter string, pcntl bool) string {
	return `{"schema":1,"package":"gohorizon/laravel","package_version":"0.1.0",` +
		`"laravel":"13.0.0","php":"8.4.28","application":"production","environment":"production",` +
		`"queue":{"default_connection":"redis","connections":{` +
		`"redis":{"driver":"redis","queue":"default","retry_after":` + retryAfter + `,"block_for":null,"after_commit":false,"has_password":false},` +
		`"sync":{"driver":"sync","queue":"default","retry_after":null,"block_for":null,"after_commit":false,"has_password":false}}},` +
		`"runtime":{"pcntl":` + map[bool]string{true: "true", false: "false"}[pcntl] + `,"posix":true,"sapi":"cli"},` +
		`"telemetry":{"enabled":true,"stream":"gohorizon:production:production:events","batch_size":100,"buffer_size":1000},` +
		`"events":["Illuminate\\Queue\\Events\\JobProcessed","Illuminate\\Queue\\Events\\JobFailed"]}`
}

func TestProbeDecodesCapabilities(t *testing.T) {
	tests := []struct{ name, payload string }{
		{"documented payload", capabilitiesJSON("90", true)},
		{"numeric string retry_after", capabilitiesJSON(`"90"`, true)},
		{"application output before the json line", "PHP Deprecated: something happened\n" + capabilitiesJSON("90", true)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOHORIZON_TEST_CAPABILITIES", tc.payload)

			caps, err := testProbe(t).Capabilities(context.Background())
			if err != nil {
				t.Fatalf("Capabilities: %v", err)
			}
			if caps.Schema != SchemaVersion {
				t.Errorf("schema = %d, want %d", caps.Schema, SchemaVersion)
			}
			if !caps.Runtime.PCNTL {
				t.Error("pcntl = false, want true")
			}
			if got := caps.Queue.Connections["redis"].RetryAfter; got != 90 {
				t.Errorf("redis retry_after = %d, want 90", got)
			}
			if got := caps.Queue.Connections["sync"].RetryAfter; got != 0 {
				t.Errorf("sync retry_after = %d, want 0 for null", got)
			}
			// The endpoint publishes these, so the probe has to keep what the application
			// said rather than only the two fields the preflight reads.
			if caps.Package != "gohorizon/laravel" || caps.PackageVersion != "0.1.0" {
				t.Errorf("package = %q %q, want the application's package and version", caps.Package, caps.PackageVersion)
			}
			if caps.Application != "production" || caps.Environment != "production" || caps.Laravel != "13.0.0" {
				t.Errorf("identifiers = %q %q laravel %q, want the application's own", caps.Application, caps.Environment, caps.Laravel)
			}
			if got := caps.Queue.Connections["redis"].Driver; got != "redis" {
				t.Errorf("redis driver = %q, want redis", got)
			}
			if len(caps.Events) != 2 {
				t.Errorf("events = %v, want the two the payload named", caps.Events)
			}
		})
	}
}

func TestSupportedRefusesAnUnknownSchema(t *testing.T) {
	if !decoded(t, capabilitiesJSON("90", true)).Supported() {
		t.Error("a schema 1 payload is not supported")
	}
	if decoded(t, `{"schema":2}`).Supported() {
		t.Error("a schema 2 payload is reported as supported")
	}
}

func TestProbeReportsAnUnavailableAdapter(t *testing.T) {
	t.Run("command fails", func(t *testing.T) {
		t.Setenv("GOHORIZON_TEST_CAPABILITIES", "Could not open input file: artisan\n")
		t.Setenv("GOHORIZON_TEST_CAPABILITIES_EXIT", "1")

		_, err := testProbe(t).Capabilities(context.Background())
		if !errors.Is(err, errUnavailable) {
			t.Fatalf("error = %v, want errUnavailable", err)
		}
		if !strings.Contains(err.Error(), "Could not open input file: artisan") {
			t.Errorf("error = %v, want the artisan output in the message", err)
		}
	})

	t.Run("not json", func(t *testing.T) {
		t.Setenv("GOHORIZON_TEST_CAPABILITIES", "there is no such command\n")

		_, err := testProbe(t).Capabilities(context.Background())
		if !errors.Is(err, errUnavailable) {
			t.Fatalf("error = %v, want errUnavailable", err)
		}
	})
}

// TestReasonClipsANoisyFailure is the bound on what an unusable answer publishes. The reason is
// reprinted by the endpoint, the health report and every refused action, so a command that
// failed noisily must not land whole there; a reason that fits is published untouched, because
// the bound is there for the pathological failure, not to change the ordinary one
// (docs/adr/0014).
func TestReasonClipsANoisyFailure(t *testing.T) {
	noisy := strings.Repeat("PHP Fatal error: something went wrong.\n", 40) + "the end of the trace"
	got := Capabilities{}.Reason(errors.New(noisy))

	if want := string([]rune(noisy)[:errtext.Limit]) + "…"; got != want {
		t.Errorf("reason = %q, want the first %d runes and an ellipsis", got, errtext.Limit)
	}
	if strings.Contains(got, "the end of the trace") {
		t.Errorf("reason = %q, want the tail of a long failure left out", got)
	}

	// The cut is at a character boundary: a reason that ends mid-rune is a broken payload for
	// every client that prints it.
	wide := strings.Repeat("é", errtext.Limit+10)
	clipped := Capabilities{}.Reason(errors.New(wide))
	if !utf8.ValidString(clipped) {
		t.Errorf("reason = %q, want valid UTF-8 after the cut", clipped)
	}
	if runes := []rune(clipped); len(runes) != errtext.Limit+1 || runes[errtext.Limit] != '…' {
		t.Errorf("clipped reason = %d runes, want %d and an ellipsis", len(runes), errtext.Limit+1)
	}

	// A short failure and a schema mismatch are published as they are: the bound must not
	// rewrite the sentence an operator acts on.
	short := "gohorizon/laravel adapter is unavailable: exit status 1: Could not open input file: artisan"
	if got := (Capabilities{}).Reason(errors.New(short)); got != short {
		t.Errorf("reason = %q, want the failure unchanged", got)
	}
	unsupported := Capabilities{Schema: SchemaVersion + 1}.Reason(nil)
	if !strings.Contains(unsupported, "schema 2") || !strings.HasSuffix(unsupported, "schema 1") {
		t.Errorf("reason = %q, want the two schema numbers unchanged", unsupported)
	}
}

func checkApp(timeout int) *config.Application {
	return &config.Application{
		ID:              "production",
		Environment:     "production",
		PHP:             "/usr/bin/php",
		RedisConnection: "redis",
		Supervisors: []config.Supervisor{{
			ID:     "default-supervisor",
			Queues: []string{"default"},
			Worker: config.Worker{Sleep: 3, Timeout: timeout},
		}},
	}
}

func decoded(t *testing.T, payload string) *Capabilities {
	t.Helper()
	caps, err := decodeCapabilities([]byte(payload))
	if err != nil {
		t.Fatalf("decodeCapabilities: %v", err)
	}
	return &caps
}

func TestCheckRefusesUnsafeTimeoutConfigurations(t *testing.T) {
	tests := []struct {
		name    string
		caps    string
		timeout int
		want    string
	}{
		{
			name:    "timeout equal to retry_after",
			caps:    capabilitiesJSON("60", true),
			timeout: 60,
			want:    "must be lower than the retry_after",
		},
		{
			name:    "timeout without pcntl",
			caps:    capabilitiesJSON("90", false),
			timeout: 60,
			want:    "pcntl extension is missing",
		},
		{
			name:    "connection not defined",
			caps:    `{"schema":1,"queue":{"connections":{"sqs":{"retry_after":90}}},"runtime":{"pcntl":true}}`,
			timeout: 60,
			want:    `queue connection "redis" is not defined`,
		},
		{
			name:    "unknown schema",
			caps:    `{"schema":2,"queue":{"connections":{}},"runtime":{"pcntl":true}}`,
			timeout: 60,
			want:    "schema 2",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := Check(decoded(t, tc.caps), checkApp(tc.timeout)); err == nil {
				t.Fatalf("Check accepted timeout %d with the fixture's retry_after/pcntl", tc.timeout)
			} else if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestCheckAcceptsACompatibleLaunch(t *testing.T) {
	if err := Check(decoded(t, capabilitiesJSON("90", true)), checkApp(60)); err != nil {
		t.Fatalf("Check: %v", err)
	}
}

func TestCheckAcceptsAMissingRetryAfter(t *testing.T) {
	// A connection without a reservation window (sync/database) has nothing to
	// compare against; that is not a failure.
	app := checkApp(60)
	app.RedisConnection = "sync"
	if err := Check(decoded(t, capabilitiesJSON("90", true)), app); err != nil {
		t.Fatalf("Check: %v", err)
	}
}

// A stream consumer never reserves a job on the Laravel connection, so its timeout must not keep the
// queue workers beside it from starting; those are still checked.
func TestCheckIgnoresTheTimeoutOfAStreamConsumer(t *testing.T) {
	stream := config.Supervisor{ID: "talkwalker-consumer", Stream: "talkwalker", SystemdUnit: "consumer.service", Worker: config.Worker{Timeout: 300}}

	app := checkApp(60)
	app.Supervisors = append(app.Supervisors, stream)
	if err := Check(decoded(t, capabilitiesJSON("90", true)), app); err != nil {
		t.Errorf("a stream consumer's timeout refused the launch: %v", err)
	}

	app = checkApp(120)
	app.Supervisors = append(app.Supervisors, stream)
	err := Check(decoded(t, capabilitiesJSON("90", true)), app)
	if err == nil || !strings.Contains(err.Error(), "default-supervisor") || strings.Contains(err.Error(), stream.ID) {
		t.Errorf("error = %v, want it to name the queue supervisor only", err)
	}

	app = checkApp(60)
	app.Supervisors = []config.Supervisor{stream}
	if err := Check(decoded(t, capabilitiesJSON("90", false)), app); err != nil {
		t.Errorf("a stream consumer needed pcntl: %v", err)
	}
}
