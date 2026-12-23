// Package config loads and validates gohorizon.yaml.
//
// Loading rules (see docs/adr/0002-exit-classification.md and
// docs/adr/0003-redis-namespace.md):
//   - ${VAR} and ${VAR:-default} are expanded before parsing; an unset variable
//     without a default is an error, never silently empty.
//   - Secrets are referenced by environment variable name (redis.password_env) and
//     are never stored in the parsed configuration.
//   - Validation is pure (no filesystem or network access) so it can run in tests
//     and in `gohorizon validate` on a machine without the application deployed.
package config

import (
	"fmt"
	"net/netip"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gohorizon/gohorizon/internal/auth"

	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/rawbytes"
	"github.com/knadh/koanf/v2"
)

// Memory is a worker memory limit: megabytes ("256") or a percentage of PHP's
// memory_limit ("60%"). Laravel 13 accepts both forms for queue:work --memory.
type Memory string

// Config is the root of gohorizon.yaml.
type Config struct {
	Version      int           `yaml:"version"`
	Server       Server        `yaml:"server"`
	Storage      Storage       `yaml:"storage"`
	Redis        Redis         `yaml:"redis"`
	Applications []Application `yaml:"applications"`
}

type Server struct {
	Listen  string `yaml:"listen"`
	Metrics bool   `yaml:"metrics"`
	Auth    Auth   `yaml:"auth"`
	// TrustedProxies names the reverse proxies whose X-Forwarded-For is believed, as
	// addresses or CIDR ranges. Empty trusts none: the client is whoever connected, which is
	// right for a direct listener and wrong behind a proxy, where every request would
	// otherwise look like it came from the proxy itself.
	TrustedProxies []string `yaml:"trusted_proxies"`
}

// ProxyPrefixes parses server.trusted_proxies into the ranges the sign-in limiter trusts. A
// bare address is read as a single host (/32 or /128), so an operator can name one proxy.
func (s Server) ProxyPrefixes() ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(s.TrustedProxies))
	for _, entry := range s.TrustedProxies {
		text := strings.TrimSpace(entry)
		if text == "" {
			return nil, fmt.Errorf("server.trusted_proxies: an empty entry is not an address")
		}
		if !strings.Contains(text, "/") {
			addr, err := netip.ParseAddr(text)
			if err != nil {
				return nil, fmt.Errorf("server.trusted_proxies: %q is not an IP address or CIDR range", entry)
			}
			addr = addr.Unmap()
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
			continue
		}
		prefix, err := netip.ParsePrefix(text)
		if err != nil {
			return nil, fmt.Errorf("server.trusted_proxies: %q is not a CIDR range", entry)
		}
		prefixes = append(prefixes, prefix.Masked())
	}
	return prefixes, nil
}

// Auth configures sign-in for the dashboard and the operational API (handoff §13).
// Without users the service stays open, which is the localhost default; a deployment that
// is reachable for anyone else configures users and a signing key.
type Auth struct {
	// SessionKeyEnv names the environment variable holding the HMAC key that signs
	// session cookies. The key itself never appears in this file.
	SessionKeyEnv string `yaml:"session_key_env"`
	// SessionHours is how long a sign-in lasts. Zero takes DefaultSessionHours.
	SessionHours int    `yaml:"session_hours"`
	Users        []User `yaml:"users"`
}

// Enabled reports whether authentication is configured at all.
func (a Auth) Enabled() bool { return len(a.Users) > 0 }

// User is one operator. The password is stored as a hash produced by `gohorizon passwd`;
// the plaintext is never written here.
type User struct {
	Name         string `yaml:"name"`
	PasswordHash string `yaml:"password_hash"`
	// Role is viewer, operator or administrator. Empty means viewer, the least a session may
	// be, so a user added without one is never more privileged than intended (docs/adr/0010).
	Role string `yaml:"role"`
}

type Storage struct {
	Driver    string    `yaml:"driver"`
	Path      string    `yaml:"path"`
	Retention Retention `yaml:"retention"`
}

// Retention configures how long each level of metrics history lives (handoff §9). Raw
// telemetry is measured in hours because the handoff's window is 24–72 hours; the
// aggregates are measured in days.
type Retention struct {
	RawHours   int `yaml:"raw_hours"`
	MinuteDays int `yaml:"minute_days"`
	HourlyDays int `yaml:"hourly_days"`
	DailyDays  int `yaml:"daily_days"`
}

type Redis struct {
	Address     string `yaml:"address"`
	Username    string `yaml:"username"`
	PasswordEnv string `yaml:"password_env"`
	DB          int    `yaml:"db"`
	TLS         bool   `yaml:"tls"`
}

type Application struct {
	ID              string       `yaml:"id"`
	Name            string       `yaml:"name"`
	Path            string       `yaml:"path"`
	PHP             string       `yaml:"php"`
	Artisan         string       `yaml:"artisan"`
	Environment     string       `yaml:"environment"`
	RedisConnection string       `yaml:"redis_connection"`
	Supervisors     []Supervisor `yaml:"supervisors"`
	// Database is the schema the native handlers may write (docs/adr/0015 item 1). It is only
	// read when a pipeline is configured.
	Database Database `yaml:"database"`
	// Pipelines are the native job streams this service executes itself (docs/adr/0015). An
	// application with none runs no native jobs, which is the default: the runtime is additive
	// and off until it is configured.
	Pipelines []Pipeline `yaml:"pipelines"`
	// Routes copy envelopes from a source pipeline to the external pipelines whose workers run their handlers.
	// An application with routes and no pipelines still runs the native runtime's start-up guard.
	Routes []Route `yaml:"routes"`
	// Processes are external workers this service starts, watches, restarts and stops (docs/architecture/
	// php-task-routing.md). They run only on the supervised application, so their heartbeats share its
	// Redis namespace.
	Processes []Process `yaml:"processes"`
}

// Process is an external worker: a command GoHorizon starts, restarts and stops. GoHorizon never reads
// what the command does with its work, so nothing here names a workload. The command is an argv list run
// without a shell.
type Process struct {
	Name string `yaml:"name"`
	// Kind selects how the process is supervised. Only "external" exists today.
	Kind    string   `yaml:"kind"`
	Command []string `yaml:"command"`
	// WorkingDir is the directory the command starts in. It must be absolute.
	WorkingDir string `yaml:"working_dir"`
	// Env names the environment variables passed to the command. Nothing else from the service's
	// environment reaches it, so secrets the command does not need stay out of its reach.
	Env []string `yaml:"env"`
	// Restart is "always" (restart after any exit, with backoff) or "never".
	Restart string `yaml:"restart"`
	// Backoff is the first delay in seconds before a restart. Consecutive quick failures double it, up
	// to a minute or Backoff, whichever is larger.
	Backoff int `yaml:"backoff"`
	// StopSignal is sent first when the service stops the process: SIGTERM, SIGINT, SIGQUIT or SIGHUP.
	StopSignal string `yaml:"stop_signal"`
	// StopGrace is how many seconds the process has to exit after StopSignal before it is killed with
	// SIGKILL. It must cover the longest unit of work the process finishes before it exits.
	StopGrace int `yaml:"stop_grace"`
	// Heartbeat is the name of the heartbeat key the process writes (gohorizon:{application}:{environment}:
	// coord:heartbeat:{name}). When set, the health report shows whether that heartbeat is fresh. Empty
	// means the process is supervised but not observed.
	Heartbeat string `yaml:"heartbeat"`
}

// Database references the application's own schema. The service writes through a user with no
// DDL rights: the application's migrations still own the tables, and a pipeline names the one
// its handler may write.
type Database struct {
	// DSNEnv names the environment variable holding the MySQL DSN, so the password stays in the
	// environment and never in this file.
	DSNEnv string `yaml:"dsn_env"`
	// DSNFile names a file holding the MySQL DSN, for a deployment that keeps secrets in files. The file
	// is read when the job runtime starts, so a rotated DSN takes effect at the next start. It must be
	// readable by the service user only.
	DSNFile string `yaml:"dsn_file"`
}

// DSN resolves the DSN the configuration names, at connection time. The value is never stored on the
// config or logged. An empty result means neither source is set.
func (d Database) DSN() (string, error) {
	if d.DSNFile != "" {
		return readDSNFile(d.DSNFile)
	}
	if d.DSNEnv != "" {
		return os.Getenv(d.DSNEnv), nil
	}
	return "", nil
}

// readDSNFile reads a DSN from a file that no one but its owner can read. A DSN in a file that group or
// others can read is a password those users can read too, so the file is refused rather than used.
func readDSNFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("database.dsn_file: %w", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("database.dsn_file %s is readable by its group or others (mode %04o); make it readable by its owner only (0600)", path, info.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("database.dsn_file: %w", err)
	}
	return strings.TrimSpace(string(raw)), nil
}

// Pipeline is one native job pipeline: a stream this service reads, the handlers it may route
// to, and the pool that executes them.
type Pipeline struct {
	// External marks a pipeline whose handlers run in another process, a worker that pulls from this stream. GoHorizon
	// runs no handler for it, so it needs neither a table nor handlers that this build implements.
	External bool `yaml:"external"`
	// Name is the pipeline's identifier and the whole stream address: the envelope's pipeline
	// field and the `jobs:{name}` key segment, so there is no separate stream setting to drift
	// from it.
	Name string `yaml:"name"`
	// Handlers are the handler names this pipeline routes. A name this build does not implement
	// refuses startup rather than acknowledging work it cannot do.
	Handlers []string `yaml:"handlers"`
	// Table is the one table this pipeline's handler may write, in the application's database.
	// The application's migrations own it and its unique key on idempotency_key is what makes a
	// redelivery a no-op (docs/adr/0015 items 1 and 2).
	Table string `yaml:"table"`
	// Concurrency bounds how many handlers of this pipeline run at once. Zero takes
	// jobs.DefaultConcurrency.
	Concurrency int `yaml:"concurrency"`
	// ClaimIdleSeconds is how long an entry may stay pending before this pipeline takes it back for a
	// redelivery. Zero takes jobs.DefaultClaimIdle (five minutes). A shorter value redelivers a crashed
	// delivery sooner, and a shorter value than a handler's run time redelivers work still in progress.
	ClaimIdleSeconds int `yaml:"claim_idle_seconds"`
}

// Route sends the envelopes of one source pipeline to the external pipelines that run their handlers. The source
// is read only by the router, so it must not also be a configured pipeline.
type Route struct {
	From string `yaml:"from"`
	// Handlers maps each handler name to the external pipeline whose worker runs it.
	Handlers map[string]string `yaml:"handlers"`
	// Batch bounds how many entries one read or claim asks for. Zero takes the router's default (64).
	Batch int `yaml:"batch"`
	// BlockSeconds is how long a read waits for new entries before the router tries a claim.
	// Zero takes the router's default (2 seconds).
	BlockSeconds int `yaml:"block_seconds"`
	// ClaimIdleSeconds is how long an entry may stay pending before the router claims it again
	// for a retry. Zero takes the router's default (30 seconds).
	ClaimIdleSeconds int `yaml:"claim_idle_seconds"`
	// ShutdownGraceSeconds bounds an in-flight route step during a stop. Zero takes the
	// router's default (5 seconds).
	ShutdownGraceSeconds int `yaml:"shutdown_grace_seconds"`
}

type Supervisor struct {
	ID      string   `yaml:"id"`
	Queues  []string `yaml:"queues"`
	Balance Balance  `yaml:"balance"`
	Workers Workers  `yaml:"workers"`
	Worker  Worker   `yaml:"worker"`
	// ShutdownGrace is the number of seconds between SIGTERM and SIGKILL.
	ShutdownGrace int `yaml:"shutdown_grace"`
	// RestartBackoff is the base number of seconds before restarting a crashed worker.
	RestartBackoff int `yaml:"restart_backoff"`
	// SystemdUnit names an existing systemd service that carries this supervisor's worker. GoHorizon
	// watches it, starts it once at its own startup if it is inactive, and reports its state in health.
	// It never restarts a unit an operator stopped, and never starts a failed unit: systemd's restart
	// policy owns failures. Use it on one host only: on a multi-host install each host watches the same
	// unit and may start it. Plain service names only; templates and instances are refused.
	SystemdUnit string `yaml:"systemd_unit"`
	// Stream names the job stream the watched unit consumes (the `jobs:{name}` key segment), in place of
	// queues. GoHorizon measures that stream itself: a Laravel queue of the same name is another key and
	// would read as empty (docs/adr/0022). Needs systemd_unit; several units may consume one stream.
	Stream string `yaml:"stream"`
	// SystemdStopOnExit stops the unit when GoHorizon shuts down. Off by default, so restarting
	// GoHorizon never stops a unit that was already running. Needs systemd_unit.
	SystemdStopOnExit bool `yaml:"systemd_stop_on_exit"`
	// SystemdRestartLimit is how many automatic restarts of the unit, whatever their result, within ten
	// minutes make it broken ("restarting often"). Zero takes the default, 10. Needs systemd_unit.
	SystemdRestartLimit int `yaml:"systemd_restart_limit"`
	// RunAs names a local, non-root account the supervisor's workers run as, so the workers can
	// read and write files that account owns without GoHorizon's own user. Empty keeps the
	// default: workers run as GoHorizon's user. Only this file sets it; no API or dashboard does.
	// The service needs CAP_SETUID, CAP_SETGID and CAP_KILL to use it.
	RunAs string `yaml:"run_as"`
	// WorkerEnv names the environment variables this supervisor's workers receive from GoHorizon's own
	// environment, on top of the fixed set a run_as worker keeps. Values are read at startup and never
	// logged; a name that is not set makes startup fail, naming the variable. Use it for settings such as
	// APP_ENV that a worker needs and that the account's own files do not supply.
	WorkerEnv []string `yaml:"worker_env"`
}

type Balance struct {
	Strategy string `yaml:"strategy"`
}

type Workers struct {
	Min int `yaml:"min"`
	Max int `yaml:"max"`
}

type Worker struct {
	Sleep   int    `yaml:"sleep"`
	Tries   int    `yaml:"tries"`
	Timeout int    `yaml:"timeout"`
	Memory  Memory `yaml:"memory"`
	MaxJobs int    `yaml:"max_jobs"`
	MaxTime int    `yaml:"max_time"`
	Rest    int    `yaml:"rest"`
	Backoff int    `yaml:"backoff"`
}

// Defaults from `php artisan queue:work` (Laravel 13) where a zero value would be
// either invalid or surprising.
const (
	DefaultSleep          = 3
	DefaultTries          = 1
	DefaultTimeout        = 60
	DefaultMemory         = Memory("128")
	DefaultShutdownGrace  = 120
	DefaultRestartBackoff = 5

	// Defaults for an external process whose block leaves them out.
	DefaultProcessRestart   = "always"
	DefaultProcessStopGrace = 60
	DefaultProcessStop      = "SIGTERM"

	// DefaultSessionHours bounds a sign-in for a day when the configuration is silent.
	DefaultSessionHours = 12

	// Metrics retention (handoff §9): the upper end of the raw window, then 7 days of
	// minute buckets, 30 days of hours and 12 months of days.
	DefaultRawRetentionHours   = 72
	DefaultMinuteRetentionDays = 7
	DefaultHourlyRetentionDays = 30
	DefaultDailyRetentionDays  = 365
)

const SupportedVersion = 1

// Load reads and parses a configuration file.
func Load(path string) (*Config, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	cfg, err := Parse(src)
	if err != nil {
		return nil, fmt.Errorf("config %q: %w", path, err)
	}
	return cfg, nil
}

// Parse expands environment variables, parses YAML and normalises defaults.
// Validate is deliberately not called; callers decide when to validate.
func Parse(src []byte) (*Config, error) {
	expanded, err := ExpandEnv(src)
	if err != nil {
		return nil, err
	}

	k := koanf.New(".")
	if err := k.Load(rawbytes.Provider(expanded), yaml.Parser()); err != nil {
		return nil, fmt.Errorf("parse yaml: %w", err)
	}

	var cfg Config
	err = k.UnmarshalWithConf("", &cfg, koanf.UnmarshalConf{
		Tag: "yaml",
		DecoderConfig: &mapstructure.DecoderConfig{
			DecodeHook:       memoryDecodeHook,
			WeaklyTypedInput: true,
			ErrorUnused:      true,
			TagName:          "yaml",
		},
	})
	if err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}

	cfg.normalize()
	return &cfg, nil
}

func (c *Config) normalize() {
	for i := range c.Applications {
		for j := range c.Applications[i].Processes {
			process := &c.Applications[i].Processes[j]
			if process.Restart == "" {
				process.Restart = DefaultProcessRestart
			}
			if process.Backoff == 0 {
				process.Backoff = DefaultRestartBackoff
			}
			if process.StopSignal == "" {
				process.StopSignal = DefaultProcessStop
			}
			if process.StopGrace == 0 {
				process.StopGrace = DefaultProcessStopGrace
			}
		}
	}
	retention := &c.Storage.Retention
	if retention.RawHours == 0 {
		retention.RawHours = DefaultRawRetentionHours
	}
	if retention.MinuteDays == 0 {
		retention.MinuteDays = DefaultMinuteRetentionDays
	}
	if retention.HourlyDays == 0 {
		retention.HourlyDays = DefaultHourlyRetentionDays
	}
	if retention.DailyDays == 0 {
		retention.DailyDays = DefaultDailyRetentionDays
	}

	if c.Server.Auth.Enabled() && c.Server.Auth.SessionHours == 0 {
		c.Server.Auth.SessionHours = DefaultSessionHours
	}
	for i := range c.Server.Auth.Users {
		if c.Server.Auth.Users[i].Role == "" {
			c.Server.Auth.Users[i].Role = auth.RoleViewer
		}
	}

	for ai := range c.Applications {
		app := &c.Applications[ai]
		if app.Artisan == "" {
			app.Artisan = "artisan"
		}
		if app.PHP == "" {
			app.PHP = "/usr/bin/php"
		}
		for si := range app.Supervisors {
			sup := &app.Supervisors[si]
			if sup.Worker.Sleep == 0 {
				sup.Worker.Sleep = DefaultSleep
			}
			if sup.Worker.Timeout == 0 {
				sup.Worker.Timeout = DefaultTimeout
			}
			if sup.Worker.Memory == "" {
				sup.Worker.Memory = DefaultMemory
			}
			if sup.ShutdownGrace == 0 {
				sup.ShutdownGrace = DefaultShutdownGrace
			}
			if sup.RestartBackoff == 0 {
				sup.RestartBackoff = DefaultRestartBackoff
			}
			if sup.Balance.Strategy == "" {
				sup.Balance.Strategy = "fixed"
			}
		}
	}
}

// Application returns the application PHP supervision manages: the one that declares supervisors.
// Validation allows exactly one, so callers must have validated the configuration first. It is nil
// when no application declares supervisors.
func (c *Config) Application() *Application {
	for i := range c.Applications {
		if len(c.Applications[i].Supervisors) > 0 {
			return &c.Applications[i]
		}
	}
	return nil
}

// NativeApplications returns every application that runs native pipelines, in configuration order. The
// supervised application is among them when it declares pipelines too.
func (c *Config) NativeApplications() []*Application {
	var apps []*Application
	for i := range c.Applications {
		if len(c.Applications[i].Pipelines) > 0 || len(c.Applications[i].Routes) > 0 {
			apps = append(apps, &c.Applications[i])
		}
	}
	return apps
}

func (s *Supervisor) ShutdownGraceDuration() time.Duration {
	return time.Duration(s.ShutdownGrace) * time.Second
}

func (s *Supervisor) RestartBackoffDuration() time.Duration {
	if s.RestartBackoff <= 0 {
		return time.Second
	}
	return time.Duration(s.RestartBackoff) * time.Second
}

// Password resolves redis.password_env at connection time. The value is never
// stored on the config or logged.
func (r Redis) Password() string {
	if r.PasswordEnv == "" {
		return ""
	}
	return os.Getenv(r.PasswordEnv)
}

var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)

// ExpandEnv substitutes ${VAR} and ${VAR:-default}. It fails on an unset variable
// that has no default, instead of expanding to an empty string.
func ExpandEnv(src []byte) ([]byte, error) {
	var missing []string

	out := envRef.ReplaceAllFunc(src, func(match []byte) []byte {
		groups := envRef.FindSubmatch(match)
		name := string(groups[1])
		if value, ok := os.LookupEnv(name); ok {
			return []byte(value)
		}
		if groups[2] != nil {
			return groups[2]
		}
		missing = append(missing, name)
		return match
	})

	if len(missing) > 0 {
		return nil, fmt.Errorf("unset environment variable(s): %s (use ${VAR:-default} for an optional value)", strings.Join(missing, ", "))
	}
	return out, nil
}

var memoryType = reflect.TypeOf(Memory(""))

func memoryDecodeHook(_, to reflect.Type, data any) (any, error) {
	if to != memoryType {
		return data, nil
	}
	switch v := data.(type) {
	case Memory:
		return v, nil
	case string:
		return Memory(strings.TrimSpace(v)), nil
	case int:
		return Memory(strconv.Itoa(v)), nil
	case int64:
		return Memory(strconv.FormatInt(v, 10)), nil
	case float64:
		return Memory(strconv.FormatFloat(v, 'f', -1, 64)), nil
	case nil:
		return Memory(""), nil
	}
	return nil, fmt.Errorf("memory must be megabytes or a percentage, got %T", data)
}
