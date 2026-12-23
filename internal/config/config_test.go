package config

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

const minimal = `
version: 1
server:
  listen: "127.0.0.1:8090"
  metrics: true
storage:
  driver: sqlite
  path: /var/lib/gohorizon/gohorizon.db
redis:
  address: "127.0.0.1:6379"
  password_env: GOHORIZON_REDIS_PASSWORD
  db: 0
applications:
  - id: production
    name: My Laravel Application
    path: /var/www/application
    php: /usr/bin/php
    artisan: artisan
    environment: production
    redis_connection: default
    supervisors:
      - id: default-supervisor
        queues: [default, emails]
        balance:
          strategy: fixed
        workers:
          min: 2
          max: 2
        worker:
          sleep: 3
          tries: 3
          timeout: 60
          memory: 256
          max_jobs: 1000
          max_time: 3600
        shutdown_grace: 120
        restart_backoff: 5
`

func TestParseMinimalConfig(t *testing.T) {
	cfg, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	app := cfg.Application()
	if app == nil || app.ID != "production" {
		t.Fatalf("unexpected application: %+v", app)
	}
	sup := app.Supervisors[0]
	if sup.Worker.Memory != Memory("256") {
		t.Errorf("memory = %q, want 256", sup.Worker.Memory)
	}
	if got := sup.ShutdownGraceDuration(); got != 120*time.Second {
		t.Errorf("shutdown grace = %v, want 2m", got)
	}
	if got := sup.RestartBackoffDuration(); got != 5*time.Second {
		t.Errorf("restart backoff = %v, want 5s", got)
	}
}

func TestParseAcceptsPercentageMemoryAndYAMLInteger(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want Memory
	}{
		{`memory: 60%`, Memory("60%")},
		{`memory: "60%"`, Memory("60%")},
		{`memory: 256`, Memory("256")},
	} {
		src := strings.Replace(minimal, "memory: 256", tc.src, 1)
		cfg, err := Parse([]byte(src))
		if err != nil {
			t.Fatalf("%s: Parse: %v", tc.src, err)
		}
		if got := cfg.Application().Supervisors[0].Worker.Memory; got != tc.want {
			t.Errorf("%s: memory = %q, want %q", tc.src, got, tc.want)
		}
	}
}

func TestParseAppliesQueueWorkDefaults(t *testing.T) {
	src := strings.NewReplacer(
		"          sleep: 3\n", "",
		"          tries: 3\n", "",
		"          timeout: 60\n", "",
		"          memory: 256\n", "",
		"        shutdown_grace: 120\n", "",
		"        restart_backoff: 5\n", "",
		"        balance:\n          strategy: fixed\n", "",
	).Replace(minimal)

	cfg, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	w := cfg.Application().Supervisors[0].Worker
	if w.Sleep != DefaultSleep || w.Timeout != DefaultTimeout || w.Memory != DefaultMemory {
		t.Errorf("defaults not applied: %+v", w)
	}
	if w.Tries != 0 {
		t.Errorf("tries = %d, want 0 (0 means retry indefinitely and is a valid explicit value)", w.Tries)
	}
	sup := cfg.Application().Supervisors[0]
	if sup.ShutdownGrace != DefaultShutdownGrace || sup.Balance.Strategy != "fixed" {
		t.Errorf("supervisor defaults not applied: %+v", sup)
	}
}

func TestParseAppliesDefaultRetention(t *testing.T) {
	cfg, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	retention := cfg.Storage.Retention
	if retention.RawHours != DefaultRawRetentionHours ||
		retention.MinuteDays != DefaultMinuteRetentionDays ||
		retention.HourlyDays != DefaultHourlyRetentionDays ||
		retention.DailyDays != DefaultDailyRetentionDays {
		t.Errorf("retention = %+v, want the handoff defaults", retention)
	}
}

func TestParseReadsExplicitRetention(t *testing.T) {
	src := strings.Replace(minimal,
		"storage:\n  driver: sqlite\n  path: /var/lib/gohorizon/gohorizon.db\n",
		"storage:\n  driver: sqlite\n  path: /var/lib/gohorizon/gohorizon.db\n"+
			"  retention:\n    raw_hours: 48\n    minute_days: 3\n    hourly_days: 10\n    daily_days: 90\n", 1)

	cfg, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	want := Retention{RawHours: 48, MinuteDays: 3, HourlyDays: 10, DailyDays: 90}
	if got := cfg.Storage.Retention; got != want {
		t.Errorf("retention = %+v, want %+v", got, want)
	}
}

func TestValidateRejectsRetentionShorterThanItsSource(t *testing.T) {
	cases := []struct {
		name      string
		retention string
		want      string
	}{
		{"raw past minutes", "  retention:\n    raw_hours: 100\n    minute_days: 1\n", "raw_hours"},
		{"minutes past hours", "  retention:\n    minute_days: 10\n    hourly_days: 5\n", "minute_days"},
		{"hours past days", "  retention:\n    hourly_days: 40\n    daily_days: 30\n", "hourly_days"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := strings.Replace(minimal,
				"storage:\n  driver: sqlite\n  path: /var/lib/gohorizon/gohorizon.db\n",
				"storage:\n  driver: sqlite\n  path: /var/lib/gohorizon/gohorizon.db\n"+tc.retention, 1)
			cfg, err := Parse([]byte(src))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			err = cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestExpandEnv(t *testing.T) {
	t.Setenv("GH_TEST_APP", "production")
	t.Setenv("GH_TEST_DB", "7")

	out, err := ExpandEnv([]byte("id: ${GH_TEST_APP}\ndb: ${GH_TEST_DB}\nfallback: ${GH_TEST_UNSET:-default}"))
	if err != nil {
		t.Fatalf("ExpandEnv: %v", err)
	}
	want := "id: production\ndb: 7\nfallback: default"
	if string(out) != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

func TestExpandEnvFailsOnUnsetVariable(t *testing.T) {
	os.Unsetenv("GH_TEST_MISSING")
	_, err := ExpandEnv([]byte("id: ${GH_TEST_MISSING}"))
	if err == nil || !strings.Contains(err.Error(), "GH_TEST_MISSING") {
		t.Fatalf("expected unset-variable error naming the variable, got %v", err)
	}
}

func TestPasswordComesFromEnvironmentOnly(t *testing.T) {
	r := Redis{PasswordEnv: "GH_TEST_REDIS_PASSWORD"}
	t.Setenv("GH_TEST_REDIS_PASSWORD", "s3cret")
	if got := r.Password(); got != "s3cret" {
		t.Errorf("Password() = %q", got)
	}
	os.Unsetenv("GH_TEST_REDIS_PASSWORD")
	if got := r.Password(); got != "" {
		t.Errorf("Password() with unset env = %q, want empty", got)
	}
}

func TestValidateRejectsEachDocumentedProblem(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(string) string
		want   string
	}{
		{"unsupported version", func(s string) string { return strings.Replace(s, "version: 1", "version: 2", 1) }, "version"},
		{"relative app path", func(s string) string {
			return strings.Replace(s, "path: /var/www/application", "path: ./application", 1)
		}, "must be absolute"},
		{"missing redis connection", func(s string) string {
			return strings.Replace(s, "redis_connection: default", "redis_connection: \"\"", 1)
		}, "redis_connection"},
		{"unsupported strategy", func(s string) string { return strings.Replace(s, "strategy: fixed", "strategy: auto", 1) }, "not implemented yet"},
		{"negative timeout", func(s string) string { return strings.Replace(s, "timeout: 60", "timeout: -5", 1) }, "worker.timeout"},
		{"bad memory", func(s string) string { return strings.Replace(s, "memory: 256", "memory: 120%", 1) }, "percentage"},
		{"grace too short", func(s string) string { return strings.Replace(s, "shutdown_grace: 120", "shutdown_grace: 30", 1) }, "shutdown_grace"},
		{"min above max", func(s string) string { return strings.Replace(s, "min: 2", "min: 9", 1) }, "must not exceed max"},
		{"fixed pool with a larger max", func(s string) string { return strings.Replace(s, "max: 2", "max: 5", 1) }, "must equal min"},
		{"bad queue name", func(s string) string {
			return strings.Replace(s, "queues: [default, emails]", "queues: [default, \"e mails\"]", 1)
		}, "not a valid queue name"},
		{"no password_env", func(s string) string { return strings.Replace(s, "  password_env: GOHORIZON_REDIS_PASSWORD\n", "", 1) }, "password_env"},
		{"trusted proxy that is not an address", func(s string) string {
			return strings.Replace(s, "  metrics: true\n", "  metrics: true\n  trusted_proxies:\n    - proxy.internal\n", 1)
		}, "trusted_proxies"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Parse([]byte(tc.mutate(minimal)))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			err = cfg.Validate()
			if err == nil {
				t.Fatalf("expected validation error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}

func TestParseReadsTrustedProxies(t *testing.T) {
	src := strings.Replace(minimal, "  metrics: true\n",
		"  metrics: true\n  trusted_proxies:\n    - 10.0.0.0/8\n    - 127.0.0.1\n    - \"::1\"\n", 1)
	cfg, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	// A bare address is a single host, so one proxy can be named without writing /32.
	prefixes, err := cfg.Server.ProxyPrefixes()
	if err != nil {
		t.Fatalf("ProxyPrefixes: %v", err)
	}
	var got []string
	for _, prefix := range prefixes {
		got = append(got, prefix.String())
	}
	want := []string{"10.0.0.0/8", "127.0.0.1/32", "::1/128"}
	if len(got) != len(want) {
		t.Fatalf("prefixes = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("prefixes = %v, want %v", got, want)
		}
	}
}

func TestValidateRejectsDuplicateSupervisorIDs(t *testing.T) {
	cfg, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	app := cfg.Application()
	app.Supervisors = append(app.Supervisors, app.Supervisors[0])
	app.Supervisors[1].Queues = []string{"other"}

	err = cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "duplicate supervisor id") {
		t.Fatalf("expected duplicate supervisor id error, got %v", err)
	}
}

func TestValidateReportsEveryProblemAtOnce(t *testing.T) {
	cfg, err := Parse([]byte(strings.NewReplacer(
		"timeout: 60", "timeout: -5",
		"min: 2", "min: 99",
		"memory: 256", "memory: nope",
	).Replace(minimal)))
	if err != nil {
		t.Fatal(err)
	}
	err = cfg.Validate()
	if err == nil {
		t.Fatal("expected validation failure")
	}
	vErr, ok := err.(*ValidationError)
	if !ok {
		t.Fatalf("expected *ValidationError, got %T", err)
	}
	if len(vErr.Problems) < 3 {
		t.Errorf("expected at least 3 problems, got %d: %v", len(vErr.Problems), vErr.Problems)
	}
}

func TestParseRejectsUnknownKeys(t *testing.T) {
	src := strings.Replace(minimal, "  metrics: true", "  metrics: true\n  jsut_a_typo: 1", 1)
	if _, err := Parse([]byte(src)); err == nil {
		t.Fatal("expected an error for an unknown key")
	}
}

func TestParseReadsNativePipelines(t *testing.T) {
	src := strings.Replace(minimal, "    redis_connection: default\n",
		"    redis_connection: default\n"+
			"    database:\n"+
			"      dsn_env: GOHORIZON_APPLICATION_DSN\n"+
			"    pipelines:\n"+
			"      - name: provider-ingestion\n"+
			"        handlers: [provider.fetch-and-store]\n"+
			"        table: provider_records\n"+
			"        concurrency: 4\n"+
			"        claim_idle_seconds: 90\n", 1)
	cfg, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	pipelines := cfg.Application().Pipelines
	if pipelines[0].ClaimIdleSeconds != 90 {
		t.Errorf("claim_idle_seconds = %d, want the configured 90", pipelines[0].ClaimIdleSeconds)
	}
	if len(pipelines) != 1 {
		t.Fatalf("pipelines = %+v, want one", pipelines)
	}
	if pipelines[0].Table != "provider_records" {
		t.Errorf("table = %q, want the configured table", pipelines[0].Table)
	}
	if pipelines[0].Name != "provider-ingestion" || pipelines[0].Concurrency != 4 {
		t.Errorf("pipeline = %+v, want the configured name and pool", pipelines[0])
	}
	if len(pipelines[0].Handlers) != 1 || pipelines[0].Handlers[0] != "provider.fetch-and-store" {
		t.Errorf("handlers = %v, want the configured handler", pipelines[0].Handlers)
	}
}

func TestValidateRefusesAPipelineWithoutADSNVariable(t *testing.T) {
	src := strings.Replace(minimal, "    redis_connection: default\n",
		"    redis_connection: default\n"+
			"    pipelines:\n"+
			"      - name: provider-ingestion\n"+
			"        handlers: [provider.fetch-and-store]\n"+
			"        table: provider_records\n", 1)
	cfg, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	err = cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "database: required when a pipeline is configured") {
		t.Fatalf("Validate = %v, want an error naming the database source a pipeline needs", err)
	}
}

func TestValidateRejectsBrokenPipelines(t *testing.T) {
	cases := []struct {
		name  string
		block string
		want  string
	}{
		{"a name that would escape its key", "      - name: Provider\n        handlers: [a]\n        table: records\n", "jobs:{name} key segment"},
		{"no handlers", "      - name: ingest\n        handlers: []\n        table: records\n", "at least one handler"},
		{"a handler listed twice", "      - name: ingest\n        handlers: [a, a]\n        table: records\n", "listed twice"},
		{"an impossible handler name", "      - name: ingest\n        handlers: [\"a b\"]\n        table: records\n", "not a valid handler name"},
		{"a pool past the ceiling", "      - name: ingest\n        handlers: [a]\n        table: records\n        concurrency: 65\n", "between 0 and 64"},
		{"the same pipeline twice", "      - name: ingest\n        handlers: [a]\n        table: records\n      - name: ingest\n        handlers: [b]\n        table: other\n", "listed twice"},
		{"no table", "      - name: ingest\n        handlers: [a]\n", "table"},
		{"a claim window past a day", "      - name: ingest\n        handlers: [a]\n        table: records\n        claim_idle_seconds: 86401\n", "claim_idle_seconds"},
		{"a table that is not an identifier", "      - name: ingest\n        handlers: [a]\n        table: \"records; DROP TABLE users\"\n", "bare table name"},
		{"an invalid handler name on an external pipeline", "      - name: ingest\n        external: true\n        handlers: [\"a b\"]\n", "not a valid handler name"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := strings.Replace(minimal, "    redis_connection: default\n",
				"    redis_connection: default\n    database:\n      dsn_env: GOHORIZON_APPLICATION_DSN\n    pipelines:\n"+tc.block, 1)
			cfg, err := Parse([]byte(src))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			err = cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate = %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

func TestValidateRejectsBadWorkerEnvNames(t *testing.T) {
	cfg, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Application().Supervisors[0].WorkerEnv = []string{"APP_ENV", "bad name", "9LIVES"}
	err = cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "worker_env") {
		t.Fatalf("expected worker_env error, got %v", err)
	}
}

func TestValidateRefusesWorkerEnvThatSetsTheAccountIdentity(t *testing.T) {
	cfg, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Application().Supervisors[0].WorkerEnv = []string{"HOME"}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "set by run_as") {
		t.Fatalf("HOME in worker_env accepted: %v", err)
	}
}
func TestValidateRefusesBadSystemdUnitUse(t *testing.T) {
	cases := map[string]func(*Supervisor){
		"instance name":       func(s *Supervisor) { s.SystemdUnit = "worker@1.service" },
		"own unit":            func(s *Supervisor) { s.SystemdUnit = "gohorizon.service" },
		"stop without a unit": func(s *Supervisor) { s.SystemdStopOnExit = true },
	}
	for name, set := range cases {
		cfg, err := Parse([]byte(minimal))
		if err != nil {
			t.Fatal(err)
		}
		set(&cfg.Application().Supervisors[0])
		if err := cfg.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestValidateRejectsOneUnitWatchedTwice(t *testing.T) {
	cfg, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	app := cfg.Application()
	app.Supervisors[0].SystemdUnit = "worker.service"
	app.Supervisors = append(app.Supervisors, app.Supervisors[0])
	app.Supervisors[1].ID = "second-supervisor"
	app.Supervisors[1].Queues = []string{"other"}

	err = cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "already watched") {
		t.Fatalf("expected duplicate unit error, got %v", err)
	}
}

func TestValidateAcceptsSystemdUnitAlone(t *testing.T) {
	cfg, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Application().Supervisors[0].SystemdUnit = "worker.service"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("systemd_unit alone refused: %v", err)
	}
}

func TestValidateRefusesRunAsAndWorkerEnvWithSystemdUnit(t *testing.T) {
	for name, set := range map[string]func(*Supervisor){
		"run_as":     func(s *Supervisor) { s.RunAs = "talkwalker" },
		"worker_env": func(s *Supervisor) { s.WorkerEnv = []string{"APP_ENV"} },
	} {
		cfg, err := Parse([]byte(minimal))
		if err != nil {
			t.Fatal(err)
		}
		sup := &cfg.Application().Supervisors[0]
		sup.SystemdUnit = "worker.service"
		set(sup)
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "cannot be combined with systemd_unit") {
			t.Errorf("%s with systemd_unit: got %v", name, err)
		}
	}
}

func TestValidateChecksSystemdRestartLimit(t *testing.T) {
	cases := []struct {
		name    string
		unit    string
		limit   int
		wantErr bool
	}{
		{"limit without a unit", "", 5, true},
		{"limit above the range", "worker.service", 5000, true},
		{"negative limit", "worker.service", -1, true},
		{"limit in range", "worker.service", 25, false},
		{"default when zero", "worker.service", 0, false},
	}
	for _, tc := range cases {
		cfg, err := Parse([]byte(minimal))
		if err != nil {
			t.Fatal(err)
		}
		sup := &cfg.Application().Supervisors[0]
		sup.SystemdUnit = tc.unit
		sup.SystemdRestartLimit = tc.limit
		err = cfg.Validate()
		if tc.wantErr && (err == nil || !strings.Contains(err.Error(), "systemd_restart_limit")) {
			t.Errorf("%s: got %v", tc.name, err)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("%s: refused: %v", tc.name, err)
		}
	}
}

func TestValidateChecksStream(t *testing.T) {
	cases := []struct {
		name string
		set  func(*Application, *Supervisor)
		want string
	}{
		{"stream in place of queues", func(_ *Application, _ *Supervisor) {}, ""},
		{"stream beside an external pipeline", func(a *Application, _ *Supervisor) {
			a.Pipelines = []Pipeline{{Name: "talkwalker", External: true, Handlers: []string{"fetch"}}}
		}, ""},
		{"without a unit", func(_ *Application, s *Supervisor) { s.SystemdUnit = "" }, "needs systemd_unit"},
		{"with queues", func(_ *Application, s *Supervisor) { s.Queues = []string{"default"} }, "not both"},
		{"a name that escapes the key", func(_ *Application, s *Supervisor) { s.Stream = "jobs:talkwalker" }, "must match"},
		{"a pipeline run here", func(a *Application, _ *Supervisor) {
			a.Pipelines = []Pipeline{{Name: "talkwalker", Table: "rows", Handlers: []string{"fetch"}}}
		}, "runs itself"},
		{"a route source", func(a *Application, _ *Supervisor) { a.Routes = []Route{{From: "talkwalker"}} }, "route source"},
	}
	for _, tc := range cases {
		cfg, err := Parse([]byte(minimal))
		if err != nil {
			t.Fatal(err)
		}
		app := cfg.Application()
		sup := &app.Supervisors[0]
		sup.Queues, sup.Stream, sup.SystemdUnit = nil, "talkwalker", "worker.service"
		tc.set(app, sup)
		err = cfg.Validate()
		if tc.want == "" && err != nil {
			t.Errorf("%s: refused: %v", tc.name, err)
		}
		if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: got %v, want an error with %q", tc.name, err, tc.want)
		}
	}
}

// The key has to survive the file, or an operator's stream: line is silently dropped.
func TestParseReadsStream(t *testing.T) {
	raw := regexp.MustCompile(`(?m)^(\s*)queues:.*\n(\s*- .*\n)*`).ReplaceAllString(minimal, "${1}stream: talkwalker\n${1}systemd_unit: worker.service\n")
	cfg, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Application().Supervisors[0].Stream; got != "talkwalker" {
		t.Fatalf("stream = %q", got)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("refused: %v", err)
	}
}
