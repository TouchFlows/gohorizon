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

type Supervisor struct {
	ID string `yaml:"id"`
	// Kind is what each worker runs: "queue" (the default) runs `artisan queue:work` on a Laravel queue, "stream"
	// runs `artisan gohorizon:consume` on a job wire contract pipeline (docs/architecture/job-wire-contract.md).
	Kind   string   `yaml:"kind"`
	Queues []string `yaml:"queues"`
	// Pipelines are the job streams a "stream" supervisor's workers consume, allocated to slots as queues are.
	Pipelines []string `yaml:"pipelines"`
	Balance   Balance  `yaml:"balance"`
	Workers   Workers  `yaml:"workers"`
	Worker    Worker   `yaml:"worker"`
	// ShutdownGrace is the number of seconds between SIGTERM and SIGKILL.
	ShutdownGrace int `yaml:"shutdown_grace"`
	// RestartBackoff is the base number of seconds before restarting a crashed worker.
	RestartBackoff int `yaml:"restart_backoff"`
}

type Balance struct {
	Strategy string `yaml:"strategy"`
	// The fields below apply to "simple" and "auto" only (docs/adr/0021).
	// TimeToClear is the number of seconds the pool should need to clear its backlog.
	TimeToClear int `yaml:"time_to_clear"`
	// MaxShift is the most workers one decision adds or removes.
	MaxShift int `yaml:"max_shift"`
	// Cooldown is the number of seconds the pool holds after a change.
	Cooldown int `yaml:"cooldown"`
	// DefaultRuntimeMS is the job duration assumed for a queue with no metrics history.
	DefaultRuntimeMS int `yaml:"default_runtime_ms"`
}

// Balanced reports whether the pool size moves between workers.min and workers.max.
func (b Balance) Balanced() bool {
	return b.Strategy == "simple" || b.Strategy == "auto"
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

	// Balancing defaults (docs/adr/0021).
	DefaultTimeToClear = 60
	DefaultMaxShift    = 1
	DefaultCooldown    = 30
	DefaultRuntimeMS   = 1000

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
			if sup.Balance.Balanced() {
				if sup.Balance.TimeToClear == 0 {
					sup.Balance.TimeToClear = DefaultTimeToClear
				}
				if sup.Balance.MaxShift == 0 {
					sup.Balance.MaxShift = DefaultMaxShift
				}
				if sup.Balance.Cooldown == 0 {
					sup.Balance.Cooldown = DefaultCooldown
				}
				if sup.Balance.DefaultRuntimeMS == 0 {
					sup.Balance.DefaultRuntimeMS = DefaultRuntimeMS
				}
			}
			if sup.Kind == "" {
				sup.Kind = SupervisorKindQueue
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
		if len(c.Applications[i].Pipelines) > 0 {
			apps = append(apps, &c.Applications[i])
		}
	}
	return apps
}

const (
	SupervisorKindQueue  = "queue"
	SupervisorKindStream = "stream"
)

// Lanes is what the supervisor allocates its worker slots over: its queues, or its pipelines for a stream supervisor.
func (s *Supervisor) Lanes() []string {
	if s.Kind == SupervisorKindStream {
		return s.Pipelines
	}
	return s.Queues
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
