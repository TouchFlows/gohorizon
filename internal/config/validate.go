package config

import (
	"fmt"
	"net"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/gohorizon/gohorizon/internal/auth"
)

// ValidationError aggregates every problem found in a configuration so the operator
// sees all of them at once instead of one per restart.
type ValidationError struct {
	Problems []string
}

func (e *ValidationError) Error() string {
	if len(e.Problems) == 1 {
		return e.Problems[0]
	}
	return fmt.Sprintf("%d configuration problems:\n  - %s", len(e.Problems), strings.Join(e.Problems, "\n  - "))
}

func (e *ValidationError) add(format string, args ...any) {
	e.Problems = append(e.Problems, fmt.Sprintf(format, args...))
}

var (
	slugRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	usernameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	queueRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)
	artisanRE  = regexp.MustCompile(`^[A-Za-z0-9._=:-]+$`)
	// pipelineTableRE is quoted into SQL, so it is a bare identifier and nothing else.
	pipelineTableRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	listenRE        = regexp.MustCompile(`^[A-Za-z0-9._-]+:\d{1,5}$`)
)

// Validate checks every configuration invariant that does not need filesystem or
// network access. Every problem is reported; nothing is silently repaired.
func (c *Config) Validate() error {
	errs := &ValidationError{}

	if c.Version != SupportedVersion {
		errs.add("version: must be %d, got %d", SupportedVersion, c.Version)
	}

	if c.Server.Listen == "" {
		errs.add("server.listen: required (e.g. 127.0.0.1:8090)")
	} else if !listenRE.MatchString(c.Server.Listen) {
		errs.add("server.listen: %q must be host:port", c.Server.Listen)
	} else if _, _, err := net.SplitHostPort(c.Server.Listen); err != nil {
		errs.add("server.listen: %v", err)
	}

	if _, err := c.Server.ProxyPrefixes(); err != nil {
		errs.add("%v", err)
	}

	c.Server.Auth.validate(errs)

	switch c.Storage.Driver {
	case "sqlite":
		if c.Storage.Path == "" {
			errs.add("storage.path: required for the sqlite driver")
		} else if !filepath.IsAbs(c.Storage.Path) {
			errs.add("storage.path: %q must be an absolute path", c.Storage.Path)
		}
	case "":
		errs.add("storage.driver: required (supported: sqlite)")
	default:
		errs.add("storage.driver: %q is not supported (supported: sqlite)", c.Storage.Driver)
	}

	retention := c.Storage.Retention
	if retention.RawHours <= 0 {
		errs.add("storage.retention.raw_hours: must be at least 1 hour")
	}
	if retention.MinuteDays <= 0 {
		errs.add("storage.retention.minute_days: must be at least 1 day")
	}
	if retention.HourlyDays <= 0 {
		errs.add("storage.retention.hourly_days: must be at least 1 day")
	}
	if retention.DailyDays <= 0 {
		errs.add("storage.retention.daily_days: must be at least 1 day")
	}
	// Each rollup must outlive the level it is built from, otherwise pruning empties the
	// source before the aggregate that needs it exists.
	if retention.RawHours > 0 && retention.MinuteDays > 0 && retention.RawHours > retention.MinuteDays*24 {
		errs.add("storage.retention.raw_hours: %d must not exceed minute_days (%d days)", retention.RawHours, retention.MinuteDays)
	}
	if retention.MinuteDays > retention.HourlyDays {
		errs.add("storage.retention.minute_days: %d must not exceed hourly_days (%d)", retention.MinuteDays, retention.HourlyDays)
	}
	if retention.HourlyDays > retention.DailyDays {
		errs.add("storage.retention.hourly_days: %d must not exceed daily_days (%d)", retention.HourlyDays, retention.DailyDays)
	}

	if c.Redis.Address == "" {
		errs.add("redis.address: required")
	} else if _, _, err := net.SplitHostPort(c.Redis.Address); err != nil {
		errs.add("redis.address: %q must be host:port", c.Redis.Address)
	}
	if c.Redis.DB < 0 {
		errs.add("redis.db: must be zero or positive")
	}
	if c.Redis.PasswordEnv == "" {
		errs.add("redis.password_env: required; secrets are read from the environment, never from this file")
	}

	if len(c.Applications) == 0 {
		errs.add("applications: at least one application is required")
	}
	supervised := 0
	seenApps := map[string]bool{}
	for i := range c.Applications {
		app := &c.Applications[i]
		if len(app.Supervisors) > 0 {
			supervised++
		}
		// Each application's Redis namespace is its id and environment, so those must be unique together.
		key := app.ID + "/" + app.Environment
		if seenApps[key] {
			errs.add("applications[%d]: %q in environment %q is listed twice; each application's namespace must be unique", i, app.ID, app.Environment)
		}
		seenApps[key] = true
	}
	if len(c.Applications) > 0 && supervised != 1 {
		errs.add("applications: exactly one application must declare supervisors (PHP supervision manages one), got %d; the others run native pipelines only", supervised)
	}

	seenSupervisors := map[string]string{}
	seenUnits := map[string]string{}
	for i := range c.Applications {
		c.Applications[i].validate(errs, seenSupervisors, seenUnits)
	}

	if len(errs.Problems) > 0 {
		return errs
	}
	return nil
}

// validate checks the sign-in configuration. An empty block leaves the API open, which is
// how it runs on localhost; anything half-configured is an error rather than a silently
// unprotected service.
func (a *Auth) validate(errs *ValidationError) {
	if !a.Enabled() {
		if a.SessionKeyEnv != "" || a.SessionHours != 0 {
			errs.add("server.auth: session_key_env/session_hours are set but no users are configured; add a user (gohorizon passwd) or remove the block")
		}
		return
	}

	if a.SessionKeyEnv == "" {
		errs.add("server.auth.session_key_env: required; it names the environment variable holding the session signing key")
	}
	if a.SessionHours <= 0 || a.SessionHours > 720 {
		errs.add("server.auth.session_hours: must be between 1 and 720, got %d", a.SessionHours)
	}

	seen := map[string]bool{}
	for i, user := range a.Users {
		label := fmt.Sprintf("server.auth.users[%d]", i)
		if !usernameRE.MatchString(user.Name) {
			errs.add("%s.name: %q must be lowercase letters, digits, dot, dash or underscore", label, user.Name)
		} else if seen[user.Name] {
			errs.add("%s.name: %q is listed twice", label, user.Name)
		} else {
			seen[user.Name] = true
		}
		if err := auth.ValidateHash(user.PasswordHash); err != nil {
			errs.add("%s.password_hash: %v", label, err)
		}
		// Normalise gives every user a role, so this only catches a role written by hand in
		// a Config that skipped Parse.
		if user.Role != "" && !auth.ValidRole(user.Role) {
			errs.add("%s.role: %q is not a role (supported: %s, %s, %s)", label, user.Role,
				auth.RoleViewer, auth.RoleOperator, auth.RoleAdministrator)
		}
	}
}

// systemdUnitRE is the shape of a plain systemd service name accepted by systemd_unit.
var systemdUnitRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,119}\.service$`)

// envNameRE is the shape of an environment variable name accepted by worker_env.
var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// runAsRE is the shape of a Unix account name accepted by run_as.
var runAsRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

func (a *Application) validate(errs *ValidationError, seenSupervisors, seenUnits map[string]string) {
	label := fmt.Sprintf("applications[%s]", a.ID)

	if !slugRE.MatchString(a.ID) {
		errs.add("%s.id: %q must match %s", label, a.ID, slugRE)
	}
	if !slugRE.MatchString(a.Environment) {
		errs.add("%s.environment: %q must match %s", label, a.Environment, slugRE)
	}
	native := len(a.Pipelines) > 0 || len(a.Routes) > 0
	if len(a.Supervisors) == 0 && !native {
		errs.add("%s: an application needs supervisors (PHP-managed), pipelines or routes (native)", label)
	}
	// A native-only application runs no PHP, so the PHP fields below do not apply to it.
	if len(a.Supervisors) > 0 {
		if a.Path == "" {
			errs.add("%s.path: required", label)
		} else if !filepath.IsAbs(a.Path) {
			errs.add("%s.path: %q must be absolute", label, a.Path)
		}
		if !filepath.IsAbs(a.PHP) {
			errs.add("%s.php: %q must be an absolute path to the PHP binary", label, a.PHP)
		}
		if a.Artisan == "" {
			errs.add("%s.artisan: required", label)
		} else if filepath.IsAbs(a.Artisan) || strings.Contains(a.Artisan, "..") || !artisanRE.MatchString(a.Artisan) {
			errs.add("%s.artisan: %q must be a relative filename inside the application path", label, a.Artisan)
		}
		if a.RedisConnection == "" {
			errs.add("%s.redis_connection: required (the queue connection name, e.g. redis)", label)
		}
	}
	for i := range a.Supervisors {
		sup := &a.Supervisors[i]
		supLabel := fmt.Sprintf("%s.supervisors[%s]", label, sup.ID)

		if !slugRE.MatchString(sup.ID) {
			errs.add("%s.id: %q must match %s", supLabel, sup.ID, slugRE)
		}
		if owner, dup := seenSupervisors[sup.ID]; dup {
			errs.add("%s.id: duplicate supervisor id (also used by %s); ids are globally unique because the API addresses /supervisors/{id}", supLabel, owner)
		} else if slugRE.MatchString(sup.ID) {
			seenSupervisors[sup.ID] = label
		}

		if sup.SystemdUnit != "" {
			switch {
			case !systemdUnitRE.MatchString(sup.SystemdUnit):
				errs.add("%s.systemd_unit: %q must be a plain service name such as worker.service", supLabel, sup.SystemdUnit)
			case sup.SystemdUnit == "gohorizon.service":
				errs.add("%s.systemd_unit: GoHorizon cannot adopt its own service unit", supLabel)
			default:
				if owner, dup := seenUnits[sup.SystemdUnit]; dup {
					errs.add("%s.systemd_unit: %q is already watched by %s; one unit has one supervisor", supLabel, sup.SystemdUnit, owner)
				} else {
					seenUnits[sup.SystemdUnit] = supLabel
				}
			}
			if sup.RunAs != "" {
				errs.add("%s.run_as: cannot be combined with systemd_unit; the unit runs as the account its own file names", supLabel)
			}
			if len(sup.WorkerEnv) > 0 {
				errs.add("%s.worker_env: cannot be combined with systemd_unit; set the environment in the unit file", supLabel)
			}
		} else if sup.SystemdStopOnExit {
			errs.add("%s.systemd_stop_on_exit: needs systemd_unit", supLabel)
		}
		if sup.SystemdRestartLimit != 0 {
			switch {
			case sup.SystemdUnit == "":
				errs.add("%s.systemd_restart_limit: needs systemd_unit", supLabel)
			case sup.SystemdRestartLimit < 1 || sup.SystemdRestartLimit > 1000:
				errs.add("%s.systemd_restart_limit: %d must be between 1 and 1000", supLabel, sup.SystemdRestartLimit)
			}
		}
		for _, name := range sup.WorkerEnv {
			switch {
			case !envNameRE.MatchString(name):
				errs.add("%s.worker_env: %q is not a valid environment variable name", supLabel, name)
			case name == "HOME" || name == "USER" || name == "LOGNAME":
				errs.add("%s.worker_env: %q is set by run_as from the account; remove it", supLabel, name)
			}
		}
		if sup.RunAs != "" {
			if !runAsRE.MatchString(sup.RunAs) {
				errs.add("%s.run_as: %q is not a valid account name", supLabel, sup.RunAs)
			} else if sup.RunAs == "root" {
				errs.add("%s.run_as: root is not allowed; workers must run as a non-root account", supLabel)
			}
		}

		if sup.Stream != "" {
			validateStream(a, sup, supLabel, errs)
		} else if len(sup.Queues) == 0 {
			errs.add("%s.queues: at least one queue is required", supLabel)
		}
		seenQueues := map[string]bool{}
		for _, q := range sup.Queues {
			if !queueRE.MatchString(q) {
				errs.add("%s.queues: %q is not a valid queue name", supLabel, q)
			}
			if seenQueues[q] {
				errs.add("%s.queues: %q is listed twice", supLabel, q)
			}
			seenQueues[q] = true
		}

		switch sup.Balance.Strategy {
		case "fixed":
		case "simple", "auto":
			errs.add("%s.balance.strategy: %q is not implemented yet; Milestone 4 adds balancing, v1 supports \"fixed\"", supLabel, sup.Balance.Strategy)
		default:
			errs.add("%s.balance.strategy: unknown strategy %q (v1 supports \"fixed\")", supLabel, sup.Balance.Strategy)
		}

		if sup.Workers.Max <= 0 {
			errs.add("%s.workers.max: must be at least 1", supLabel)
		}
		if sup.Workers.Max > 100 {
			errs.add("%s.workers.max: %d exceeds the v1 ceiling of 100", supLabel, sup.Workers.Max)
		}
		if sup.Workers.Min < 0 {
			errs.add("%s.workers.min: must be zero or positive", supLabel)
		}
		if sup.Workers.Min > sup.Workers.Max {
			errs.add("%s.workers: min (%d) must not exceed max (%d)", supLabel, sup.Workers.Min, sup.Workers.Max)
		} else if sup.Balance.Strategy == "fixed" && sup.Workers.Min != sup.Workers.Max {
			// fixed runs exactly min workers, so a larger max would accept a pool that can
			// never grow. It becomes meaningful when balancing arrives.
			errs.add("%s.workers: max (%d) must equal min (%d) under the fixed strategy, which runs exactly min workers; scaling arrives with balancing in Milestone 4",
				supLabel, sup.Workers.Max, sup.Workers.Min)
		}

		w := sup.Worker
		if w.Sleep < 0 || w.Sleep > 60 {
			errs.add("%s.worker.sleep: must be between 0 and 60 seconds", supLabel)
		}
		if w.Tries < 0 {
			errs.add("%s.worker.tries: must be zero or positive (0 means retry indefinitely)", supLabel)
		}
		if w.Timeout <= 0 {
			errs.add("%s.worker.timeout: must be a positive number of seconds", supLabel)
		}
		if err := w.Memory.Validate(); err != nil {
			errs.add("%s.worker.memory: %v", supLabel, err)
		}
		if w.MaxJobs < 0 {
			errs.add("%s.worker.max_jobs: must be zero or positive (0 disables recycling)", supLabel)
		}
		if w.MaxTime < 0 {
			errs.add("%s.worker.max_time: must be zero or positive (0 disables recycling)", supLabel)
		}
		if w.Rest < 0 {
			errs.add("%s.worker.rest: must be zero or positive", supLabel)
		}
		if w.Backoff < 0 {
			errs.add("%s.worker.backoff: must be zero or positive", supLabel)
		}

		if sup.ShutdownGrace <= 0 {
			errs.add("%s.shutdown_grace: must be at least 1 second", supLabel)
		} else if w.Timeout > 0 && sup.ShutdownGrace <= w.Timeout+w.Sleep {
			errs.add("%s.shutdown_grace: %ds must exceed worker.timeout + worker.sleep (%ds) so a graceful stop can finish the job in flight",
				supLabel, sup.ShutdownGrace, w.Timeout+w.Sleep)
		}
		if sup.RestartBackoff < 0 {
			errs.add("%s.restart_backoff: must be zero or positive", supLabel)
		}
	}

	if hasLocalPipeline(a.Pipelines) {
		switch {
		case a.Database.DSNEnv == "" && a.Database.DSNFile == "":
			errs.add("%s.database: required when a pipeline is configured; set dsn_env (the environment variable holding the application DSN) or dsn_file (a file holding it)", label)
		case a.Database.DSNEnv != "" && a.Database.DSNFile != "":
			errs.add("%s.database: set dsn_env or dsn_file, not both", label)
		}
	}

	seenPipelines := map[string]bool{}
	for i := range a.Pipelines {
		pipeline := &a.Pipelines[i]
		pipelineLabel := fmt.Sprintf("%s.pipelines[%s]", label, pipeline.Name)

		if !slugRE.MatchString(pipeline.Name) {
			errs.add("%s.name: %q must match %s; it is the jobs:{name} key segment", pipelineLabel, pipeline.Name, slugRE)
		} else if seenPipelines[pipeline.Name] {
			errs.add("%s.name: %q is listed twice", pipelineLabel, pipeline.Name)
		} else {
			seenPipelines[pipeline.Name] = true
		}

		if !pipeline.External && !pipelineTableRE.MatchString(pipeline.Table) {
			errs.add("%s.table: %q must be a bare table name (letters, digits, underscore)", pipelineLabel, pipeline.Table)
		}

		if len(pipeline.Handlers) == 0 {
			errs.add("%s.handlers: at least one handler is required", pipelineLabel)
		}
		if pipeline.External && pipeline.Table != "" {
			errs.add("%s.table: an external pipeline's worker owns its table; remove table", pipelineLabel)
		}
		seenHandlers := map[string]bool{}
		for _, handler := range pipeline.Handlers {
			// The same alphabet the envelope accepts, because the name has to survive the wire
			// and the runner routes on it.
			if !queueRE.MatchString(handler) {
				errs.add("%s.handlers: %q is not a valid handler name", pipelineLabel, handler)
			}
			if seenHandlers[handler] {
				errs.add("%s.handlers: %q is listed twice", pipelineLabel, handler)
			}
			seenHandlers[handler] = true
		}

		// A pool larger than this is not a throughput setting: it is a bug in the pipeline's
		// shape, and the runner's memory is bounded by it.
		if pipeline.Concurrency < 0 || pipeline.Concurrency > 64 {
			errs.add("%s.concurrency: must be between 0 and 64, got %d", pipelineLabel, pipeline.Concurrency)
		}

		// A day is the ceiling: a claim window longer than that would leave a crashed delivery pending
		// past any operator's attention.
		if pipeline.ClaimIdleSeconds < 0 || pipeline.ClaimIdleSeconds > 86400 {
			errs.add("%s.claim_idle_seconds: must be between 0 and 86400, got %d", pipelineLabel, pipeline.ClaimIdleSeconds)
		}
	}
	validateRoutes(a, label, errs)
	validateProcesses(a, label, errs)
}

// Process limits. A stop grace is a whole number of seconds, bounded so a typo cannot hold a shutdown
// open for days; the bound is generous because a process may finish a long batch before it exits.
const (
	maxProcessStopGrace = 3600
	maxProcessBackoff   = 3600
)

var (
	processNameRE    = slugRE
	processEnvNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// stopSignals is what a process may be asked to stop with. KILL is not offered: it is the escalation
	// after the grace, and a clean exit is the only stop that lets the process finish its work.
	stopSignals = map[string]bool{"SIGTERM": true, "SIGINT": true, "SIGQUIT": true, "SIGHUP": true}
)

// validateProcesses checks the external workers. A process runs on the supervised application only, because
// its heartbeat is read through that application's Redis client. Every problem is reported.
func validateProcesses(a *Application, label string, errs *ValidationError) {
	if len(a.Processes) == 0 {
		return
	}
	if len(a.Supervisors) == 0 {
		errs.add("%s.processes: external workers run only on the supervised application; this application declares no supervisors", label)
	}

	seenNames := map[string]bool{}
	seenHeartbeats := map[string]bool{}
	for i := range a.Processes {
		process := &a.Processes[i]
		procLabel := fmt.Sprintf("%s.processes[%d]", label, i)

		if !processNameRE.MatchString(process.Name) {
			errs.add("%s.name: %q must match %s", procLabel, process.Name, processNameRE)
		} else if seenNames[process.Name] {
			errs.add("%s.name: %q is listed twice", procLabel, process.Name)
		}
		seenNames[process.Name] = true

		switch process.Kind {
		case "external":
		case "":
			errs.add("%s.kind: required (supported: external)", procLabel)
		default:
			errs.add("%s.kind: %q is not supported (supported: external)", procLabel, process.Kind)
		}

		if len(process.Command) == 0 {
			errs.add("%s.command: required; give the program and its arguments as a list", procLabel)
		} else {
			// Command is run without a shell, so the first element must be a real path: a bare name would
			// depend on the PATH of the service, which is not a value the operator can see here.
			if !filepath.IsAbs(process.Command[0]) {
				errs.add("%s.command: the first element %q must be an absolute path to the program", procLabel, process.Command[0])
			}
			for j, arg := range process.Command {
				if arg == "" {
					errs.add("%s.command[%d]: must not be empty", procLabel, j)
				}
			}
		}

		if process.WorkingDir == "" {
			errs.add("%s.working_dir: required", procLabel)
		} else if !filepath.IsAbs(process.WorkingDir) {
			errs.add("%s.working_dir: %q must be absolute", procLabel, process.WorkingDir)
		}

		seenEnv := map[string]bool{}
		for _, name := range process.Env {
			if !processEnvNameRE.MatchString(name) {
				errs.add("%s.env: %q is not a valid environment variable name", procLabel, name)
			}
			if seenEnv[name] {
				errs.add("%s.env: %q is listed twice", procLabel, name)
			}
			seenEnv[name] = true
		}

		switch process.Restart {
		case "always", "never":
		default:
			errs.add("%s.restart: %q is not supported (supported: always, never)", procLabel, process.Restart)
		}

		if process.Backoff < 1 || process.Backoff > maxProcessBackoff {
			errs.add("%s.backoff: must be between 1 and %d seconds, got %d", procLabel, maxProcessBackoff, process.Backoff)
		}

		if !stopSignals[process.StopSignal] {
			errs.add("%s.stop_signal: %q is not supported (supported: SIGTERM, SIGINT, SIGQUIT, SIGHUP)", procLabel, process.StopSignal)
		}

		if process.StopGrace < 1 || process.StopGrace > maxProcessStopGrace {
			errs.add("%s.stop_grace: must be between 1 and %d seconds, got %d", procLabel, maxProcessStopGrace, process.StopGrace)
		}

		if process.Heartbeat != "" {
			if !slugRE.MatchString(process.Heartbeat) {
				errs.add("%s.heartbeat: %q must match %s; it is a key segment", procLabel, process.Heartbeat, slugRE)
			} else if seenHeartbeats[process.Heartbeat] {
				errs.add("%s.heartbeat: %q is used by another process", procLabel, process.Heartbeat)
			}
			seenHeartbeats[process.Heartbeat] = true
		}
	}
}

// validateStream checks the job stream a watched unit consumes. A stream this process reads itself, as a
// pipeline or a route source, is refused: it is already measured, and a second consumer would take its jobs.
func validateStream(a *Application, sup *Supervisor, supLabel string, errs *ValidationError) {
	if !slugRE.MatchString(sup.Stream) {
		errs.add("%s.stream: %q must match %s; it is the jobs:{name} key segment", supLabel, sup.Stream, slugRE)
	}
	if sup.SystemdUnit == "" {
		errs.add("%s.stream: needs systemd_unit; GoHorizon launches queue:work, which does not read a job stream", supLabel)
	}
	if len(sup.Queues) > 0 {
		errs.add("%s.stream: set queues or stream, not both", supLabel)
	}
	for i := range a.Pipelines {
		if a.Pipelines[i].Name == sup.Stream && !a.Pipelines[i].External {
			errs.add("%s.stream: %q is a pipeline this service runs itself", supLabel, sup.Stream)
		}
	}
	for i := range a.Routes {
		if a.Routes[i].From == sup.Stream {
			errs.add("%s.stream: %q is a route source, which only the router reads", supLabel, sup.Stream)
		}
	}
}

// hasLocalPipeline reports whether any pipeline runs its handlers in this process, which is what needs a database.
func hasLocalPipeline(pipelines []Pipeline) bool {
	for i := range pipelines {
		if !pipelines[i].External {
			return true
		}
	}
	return false
}

// validateRoutes checks that every route names a source that no pipeline reads, and that each routed handler reaches
// an external pipeline listing it. A handler run in this process cannot also be routed, because the envelope would
// go to two consumers.
func validateRoutes(a *Application, label string, errs *ValidationError) {
	pipelines := map[string]*Pipeline{}
	local := map[string]bool{}
	for i := range a.Pipelines {
		pipeline := &a.Pipelines[i]
		pipelines[pipeline.Name] = pipeline
		if !pipeline.External {
			for _, handler := range pipeline.Handlers {
				local[handler] = true
			}
		}
	}

	seen := map[string]bool{}
	for i := range a.Routes {
		route := a.Routes[i]
		routeLabel := fmt.Sprintf("%s.routes[%d]", label, i)
		switch {
		case !slugRE.MatchString(route.From):
			errs.add("%s.from: %q must match %s", routeLabel, route.From, slugRE)
		case pipelines[route.From] != nil:
			errs.add("%s.from: %q is also a configured pipeline; a route source is read only by the router", routeLabel, route.From)
		case seen[route.From]:
			errs.add("%s.from: %q has more than one route block; list every handler in one block", routeLabel, route.From)
		}
		seen[route.From] = true
		if route.Batch < 0 || route.Batch > 1000 {
			errs.add("%s.batch: must be between 0 and 1000, got %d", routeLabel, route.Batch)
		}
		if route.BlockSeconds < 0 || route.BlockSeconds > 60 {
			errs.add("%s.block_seconds: must be between 0 and 60, got %d", routeLabel, route.BlockSeconds)
		}
		if route.ClaimIdleSeconds < 0 || route.ClaimIdleSeconds > 86400 {
			errs.add("%s.claim_idle_seconds: must be between 0 and 86400, got %d", routeLabel, route.ClaimIdleSeconds)
		}
		if route.ShutdownGraceSeconds < 0 || route.ShutdownGraceSeconds > 300 {
			errs.add("%s.shutdown_grace_seconds: must be between 0 and 300, got %d", routeLabel, route.ShutdownGraceSeconds)
		}
		if len(route.Handlers) == 0 {
			errs.add("%s.handlers: at least one handler is required", routeLabel)
		}
		for handler, target := range route.Handlers {
			handlerLabel := fmt.Sprintf("%s.handlers[%s]", routeLabel, handler)
			if !queueRE.MatchString(handler) {
				errs.add("%s: %q is not a valid handler name", handlerLabel, handler)
			}
			if local[handler] {
				errs.add("%s: a pipeline in this process already runs %q; a handler is either local or routed", handlerLabel, handler)
			}
			if target == route.From {
				errs.add("%s: target %q is the route's own source, which would loop", handlerLabel, target)
				continue
			}
			pipeline := pipelines[target]
			switch {
			case pipeline == nil:
				errs.add("%s: target %q is not a configured pipeline", handlerLabel, target)
			case !pipeline.External:
				errs.add("%s: target %q must set external: true; only an external worker can run a routed handler", handlerLabel, target)
			case !containsString(pipeline.Handlers, handler):
				errs.add("%s: target %q does not list handler %q", handlerLabel, target, handler)
			}
		}
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// Validate is the Memory validator for a single queue:work --memory value.
func (m Memory) Validate() error {
	s := strings.TrimSpace(string(m))
	if s == "" {
		return fmt.Errorf("must not be empty")
	}
	if strings.HasSuffix(s, "%") {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "%"))
		if err != nil || n <= 0 || n > 100 {
			return fmt.Errorf("%q must be a percentage between 1%% and 100%%", s)
		}
		return nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return fmt.Errorf("%q must be a positive number of megabytes or a percentage (e.g. 256 or 60%%)", s)
	}
	return nil
}
