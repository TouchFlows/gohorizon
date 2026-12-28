// Package supervisor wires configuration, the ownership lock and the process managers
// into one service. It owns no worker semantics itself.
package supervisor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gohorizon/gohorizon/internal/adapter"
	"github.com/gohorizon/gohorizon/internal/audit"
	"github.com/gohorizon/gohorizon/internal/config"
	"github.com/gohorizon/gohorizon/internal/errtext"
	"github.com/gohorizon/gohorizon/internal/health"
	"github.com/gohorizon/gohorizon/internal/jobs"
	"github.com/gohorizon/gohorizon/internal/jobs/route"
	"github.com/gohorizon/gohorizon/internal/metrics"
	"github.com/gohorizon/gohorizon/internal/process"
	"github.com/gohorizon/gohorizon/internal/redis"
	"github.com/gohorizon/gohorizon/internal/telemetry"
	"github.com/gohorizon/gohorizon/internal/version"
	jobsapi "github.com/gohorizon/gohorizon/pkg/jobs"
)

const (
	lockTTL = 30 * time.Second
	// startupRedisWait bounds how long startup waits for a Redis that is still loading.
	startupRedisWait = time.Minute
	lockRenew        = 10 * time.Second
	lockTimeout      = 5 * time.Second

	// lockSilenceAllowance is how long renewals may go unconfirmed before this instance
	// treats the silence as a loss. One TTL is the point at which any other instance could
	// have taken the key; the extra half TTL covers a renewal that was already in flight
	// when Redis stopped answering (docs/adr/0004).
	lockSilenceAllowance = lockTTL + lockTTL/2

	// telemetryDrainTimeout bounds the final ingestion pass of a stop. A slow or
	// unreachable Redis must never hold a shutdown open (handoff §2.11).
	telemetryDrainTimeout = 5 * time.Second

	// defaultPruneInterval bounds how far the metrics database can outgrow its
	// retention windows between two prune passes. It is a field on the service so a
	// test can watch the scheduled pass without waiting an hour.
	defaultPruneInterval = time.Hour

	// defaultQueueInterval is how often queue depth is sampled through the adapter.
	// Counts are observations, never an execution ledger (docs/adr/0001).
	defaultQueueInterval = 15 * time.Second

	// defaultProbeInterval is how often the application's capabilities are re-read. It is slow
	// on purpose: the answer changes when the deployment is repaired, upgraded or broken, not
	// between two jobs, and every read starts PHP. It is a field on the service so a test can
	// watch a re-read without waiting (docs/adr/0014).
	defaultProbeInterval = 30 * time.Second

	// probeFailureThreshold is how many consecutive failed re-reads replace a readable descriptor
	// with the failure. One is a blip — a PHP run can time out because the machine is busy — and
	// withdrawing every control for an interval over that is worse than waiting for the next
	// read, which is the same reason the dashboard keeps the last descriptor it was given
	// (docs/adr/0014).
	probeFailureThreshold = 2

	// queueFailureThreshold is how many consecutive failed queue samples replace the last good
	// sample with the failure. One is a blip — the inspection command runs PHP on the
	// application's host, so a busy machine can time it out — and blanking every depth for an
	// interval over that is worse than waiting for the next sample, which is the same rule the
	// descriptor's re-read already follows (probeFailureThreshold, docs/adr/0014).
	queueFailureThreshold = 2

	// lockLossAttempts, lockLossTimeout and lockLossRetryDelay bound the write that records an
	// ownership loss. Redis going silent is one of the ways ownership is lost, so the write is
	// retried; it runs beside the drain rather than before it, so these bound what the process waits
	// for at exit and never what the workers wait for (docs/adr/0004).
	lockLossAttempts   = 3
	lockLossTimeout    = time.Second
	lockLossRetryDelay = 250 * time.Millisecond
)

// ErrLocked is returned when another instance owns the supervisor lock. Startup
// aborts: two supervisors must never manage the same pool (docs/adr/0004).
var ErrLocked = errors.New("another GoHorizon instance holds the supervisor lock")

// ErrLockLost is returned when this instance no longer owns the lock, either because
// Redis answered that the key is gone or taken over, or because renewals went unconfirmed
// for longer than the lock could survive. The service stops its workers before returning,
// so the pool is left to the new owner instead of being supervised by two instances
// (docs/adr/0004).
var ErrLockLost = errors.New("supervisor lock lost; this instance stopped supervising")

// errLockKeyGone names the definitive loss Redis reports when the key is missing: an
// expiry that another instance can take over from immediately.
var errLockKeyGone = errors.New("the supervisor lock key no longer exists")

// queueInspector is the adapter surface queue depth is sampled through
// (docs/adr/0001). adapter.Probe implements it.
type queueInspector interface {
	Queues(ctx context.Context, connection string, queues []string) (adapter.Inspection, error)
}

// capabilityProbe is the adapter surface the descriptor is read through, at startup and then
// on the service's own interval. adapter.Probe implements it; a test supplies answers without
// a PHP application behind them.
type capabilityProbe interface {
	Capabilities(ctx context.Context) (adapter.Capabilities, error)
}

// lockLossStore is the durable half of a lock loss. The fact has to outlive the process that
// suffered it, so it is written to the shared Redis rather than kept in this instance: everything
// else this service publishes about the lock is reset by the restart that follows the loss
// (docs/adr/0004). redis.Client implements it; a test supplies one that outlives the service it
// restarts.
type lockLossStore interface {
	RecordSupervisorLockLoss(ctx context.Context, at time.Time, reason string) (int, error)
	SupervisorLockLoss(ctx context.Context) (redis.LossRecord, error)
	RecordSupervisorStart(ctx context.Context) (int, error)
}

// failedJobStore is the adapter surface the failed-job read and the two actions go through,
// so a failed job is listed, re-published or deleted by the application, never by GoHorizon
// writing a queue key (docs/adr/0012, docs/adr/0013). adapter.Probe implements it.
type failedJobStore interface {
	FailedJobs(ctx context.Context, query adapter.FailedJobQuery) (adapter.FailedJobsPage, error)
	RetryFailedJob(ctx context.Context, id string) error
	ForgetFailedJob(ctx context.Context, id string) error
}

type Service struct {
	cfg    *config.Config
	log    *slog.Logger
	client *redis.Client
	// nativeClients are the clients of the native applications other than the supervised one. Each is
	// bound to one application's keys, so each application's runners need their own (docs/adr/0015).
	nativeClients []nativeStore
	// losses records an ownership loss where the next instance will read it. It is the client in
	// production and an interface so a test can restart a service against the same record.
	losses lockLossStore
	// lossWrites tracks the loss records being written. The fence starts the write and returns, so
	// the workers stop at once; Run waits for these before the process exits, because the record is
	// the only trace that outlives it (docs/adr/0004).
	lossWrites sync.WaitGroup
	consumer   *telemetry.Consumer
	store      *metrics.Store
	managers   []*process.Manager
	// units are the systemd services this service watches instead of spawning workers for them.
	units []*process.Unit
	// externals are the external workers this service starts, watches and stops. They run beside the
	// managers and stop with them, under the same ownership lock (docs/architecture/php-task-routing.md).
	externals []*process.External
	// pipelines are the configured job streams this process executes itself (docs/adr/0015).
	// They are started and stopped with the managers and hold no lock of their own.
	pipelines []*jobs.Runner
	// routers copy envelopes from a route's source pipeline to the external pipelines that run its handlers.
	routers []*route.Router

	// streams are the job streams the watched units consume, each with its last reading. The list is fixed
	// at construction; the readings are written under mu.
	streams     []health.Stream
	streamMeter streamMeter

	inspector     queueInspector
	failer        failedJobStore
	queues        []string
	queueInterval time.Duration
	pruneInterval time.Duration
	// renewInterval is lockRenew in production. It is a field so a test can watch a
	// lock loss without waiting 10s for the next renewal.
	renewInterval time.Duration
	// renewLock is client.RenewSupervisorLock in production. It is a field so the silent
	// path can be tested with a renewal that never answers, which a real Redis cannot be
	// made to do on demand without disturbing the machine it runs on.
	renewLock func(ctx context.Context, owner string, ttl time.Duration) (bool, error)
	// fenceAfter is lockSilenceAllowance in production: how long renewals may go
	// unconfirmed before the lock is presumed gone.
	fenceAfter time.Duration
	started    time.Time
	owner      string
	instanceID string
	// probed is the capabilities answer the endpoint publishes and probeErr says why it could
	// not answer when it did not. They begin as the launch preflight's answer and are re-read on
	// probeInterval, so a deployment repaired while the service runs is published as repaired
	// without a restart (docs/adr/0014). capsMu guards them: the HTTP path reads what the loop
	// writes, and neither may see a half-updated pair.
	probed        adapter.Capabilities
	probeErr      error
	probe         capabilityProbe
	probeInterval time.Duration
	capsMu        sync.RWMutex
	// probeMu serializes reads of the descriptor. The loop and an administrator's re-read can
	// ask at the same time, and the answer published has to be the one read last rather than
	// whichever read happened to finish last, so it is held across the command; capsMu stays the
	// lock the HTTP path reads the published pair under (docs/adr/0014).
	probeMu sync.Mutex
	// probeFailures counts the failed re-reads since the last one that answered, so a single
	// blip cannot withdraw a readable descriptor. It is written under capsMu with the answer it
	// belongs to.
	probeFailures int
	// contradiction is what the current answer contradicts in the launch configuration, in the
	// words the preflight refuses with. A pool that is already running cannot be un-launched, so
	// this is published rather than enforced (docs/adr/0014). Written under capsMu with the
	// answer it belongs to.
	contradiction string
	// lastRead is when the loop last got an answer, zero when it never has. A re-read loop that
	// stopped publishes a healthy-looking descriptor, so staleness needs its own field
	// (docs/adr/0014). Written under capsMu with the answer it belongs to.
	lastRead time.Time
	// readOnlySince is when the deployment was first presented as read-only, zero while it is
	// readable. A transition stamps it and a repair clears it, so it is the age of the state
	// rather than of the loop; the launch probe stamps it too, because a service that starts
	// read-only has already transitioned and no re-read will ever record that (docs/adr/0014).
	// Written under capsMu with the answer it belongs to.
	readOnlySince time.Time
	// appID names the application in the re-read's log lines.
	appID string
	// auditor records a descriptor transition with no actor: "when did this go read-only, and
	// why" is asked after the fact, and the log line it would otherwise be lost in is a
	// warning about a state, not a record an operator can select on (docs/adr/0014).
	auditor *audit.Logger

	mu       sync.Mutex
	lockHeld bool
	lockErr  string
	// lockConfirmed is when ownership was last acquired or a renewal confirmed, and
	// lockUnconfirmed the renewals since then that could not. A lost lock is a fact about
	// ownership; an unconfirmed renewal is the window before the fence, which is the only part
	// of it an operator can act in (docs/adr/0004).
	lockConfirmed   time.Time
	lockUnconfirmed int
	// lockLossCount, lockLossAt and lockLossReason are the durable record as last read or
	// written, which Report publishes. They are not what this process knows about its own
	// ownership, which is the fields above: they survive the restart those fields do not
	// (docs/adr/0004). Written under mu with the record they belong to.
	lockLossCount  int
	lockLossAt     time.Time
	lockLossReason string
	// startCount is how many launches this application's supervisor has recorded, as last read or
	// written. It is written at the top of Run, before the lock is attempted, and it is the count a
	// restart loop is read from: a life that begins and ends between two scrapes leaves the start
	// instant unseen, but it still incremented this (docs/adr/0014). Written under mu.
	startCount int
	queueDepth health.Queues
	// queueFailures counts the failed samples since the last one that answered, so a single
	// blip cannot blank the queue screen while it is still the only evidence that the loop is
	// running. Written under mu with the sample it belongs to.
	queueFailures int
}

// Option configures the service at construction. The job handlers are supplied this way
// because a pipeline may only route to code the running binary contains, and the binary is
// what knows it.
type Option func(*options)

// options is everything a caller can supply at construction. None of it outlives New: the
// handler map is read once, when the runners are built, so it is not service state.
type options struct {
	handlers    map[string]jobsapi.Handler
	appHandlers map[string]map[string]jobsapi.Handler
}

// handlersFor is the handler map an application's pipelines route through: its own when one was
// registered, otherwise the shared map.
func (o options) handlersFor(application string) map[string]jobsapi.Handler {
	if handlers, ok := o.appHandlers[application]; ok {
		return handlers
	}
	return o.handlers
}

// WithHandlers registers the job handlers this build implements, by the name a pipeline
// configures. A pipeline naming a handler absent here refuses startup rather than reading work
// it cannot execute (docs/adr/0015).
func WithHandlers(handlers map[string]jobsapi.Handler) Option {
	return func(o *options) { o.handlers = handlers }
}

// WithApplicationHandlers registers the handlers for one application's pipelines. A tenant's handlers
// write into that tenant's own database, so they are never shared with another application.
func WithApplicationHandlers(application string, handlers map[string]jobsapi.Handler) Option {
	return func(o *options) {
		if o.appHandlers == nil {
			o.appHandlers = map[string]map[string]jobsapi.Handler{}
		}
		o.appHandlers[application] = handlers
	}
}

func New(ctx context.Context, cfg *config.Config, log *slog.Logger, opts ...Option) (*Service, error) {
	app := cfg.Application()
	if app == nil {
		return nil, errors.New("configuration has no application")
	}

	// A timeout Laravel cannot enforce, or one at or above the connection's
	// retry_after, stops startup instead of producing workers that silently
	// double-run jobs (docs/adr/0002). A missing package degrades the check with a
	// warning rather than blocking supervision (docs/adr/0001).
	probe := adapter.Probe{PHP: app.PHP, Artisan: app.Artisan, Dir: app.Path}
	auditor := audit.New(log)
	caps, probeErr := probe.Capabilities(ctx)
	// A deployment that is read-only the moment the service starts has already transitioned:
	// the launch read is the first answer, so there is no earlier one to compare it with and no
	// re-read will record it. It is recorded here, with the launch's own reason, so a restart
	// into the read-only state leaves a line rather than only the warning above — and it is
	// recorded before Redis is opened, so an instance that cannot start still says what it found.
	readOnlySince := recordStartupReadOnly(auditor, caps, probeErr, time.Now())
	switch {
	case probeErr != nil:
		log.Warn("application capabilities unavailable; pcntl and retry_after preflight skipped",
			"application", app.ID, "php", app.PHP, "error", probeErr)
	case !caps.Supported():
		// A schema this service does not understand is as unusable as one that never
		// arrived: the launch checks would read fields that may mean something else, so
		// they are skipped, and the endpoint publishes the deployment as read-only with
		// both schema numbers as the reason (docs/adr/0014). Supervision continues, so
		// the operator can see the deployment and repair it instead of finding a service
		// that refuses to start.
		log.Warn("application capabilities schema not understood; pcntl and retry_after preflight skipped",
			"application", app.ID, "schema", caps.Schema, "understood", adapter.SchemaVersion)
	default:
		if err := adapter.Check(&caps, app); err != nil {
			return nil, fmt.Errorf("refusing to start: %w", err)
		}
	}

	keys, err := redis.NewKeys(app.ID, app.Environment)
	if err != nil {
		return nil, err
	}
	redisConfig := redis.Config{
		Address:  cfg.Redis.Address,
		Username: cfg.Redis.Username,
		Password: cfg.Redis.Password(),
		DB:       cfg.Redis.DB,
		TLS:      cfg.Redis.TLS,
	}
	client, err := redis.OpenWhenReady(ctx, redisConfig, keys, startupRedisWait, func(err error) {
		log.Warn("redis not ready at startup; waiting for it", "address", cfg.Redis.Address, "wait", startupRedisWait, "error", err)
	})
	if err != nil {
		return nil, err
	}

	// The launch read is the first answer the loop has: without it health would report no
	// re-read at all until the first interval, which is the state a stopped loop also looks
	// like (docs/adr/0014).
	var launchRead time.Time
	if probeErr == nil {
		launchRead = time.Now()
	}

	var instanceID string
	if cfg.Storage.Path != "" {
		instanceID, err = loadOrCreateInstanceID(filepath.Dir(cfg.Storage.Path))
		if err != nil {
			return nil, err
		}
	}

	s := &Service{
		cfg:           cfg,
		log:           log,
		client:        client,
		losses:        client,
		renewLock:     client.RenewSupervisorLock,
		started:       time.Now(),
		owner:         fmt.Sprintf("%s-%d", version.Version, time.Now().UnixNano()),
		instanceID:    instanceID,
		inspector:     probe,
		failer:        probe,
		probe:         probe,
		probeInterval: defaultProbeInterval,
		appID:         app.ID,
		auditor:       auditor,
		probed:        caps,
		probeErr:      probeErr,
		lastRead:      launchRead,
		readOnlySince: readOnlySince,
		queues:        configuredQueues(app),
		streams:       watchedStreams(app),
		streamMeter:   client,
		queueInterval: defaultQueueInterval,
		pruneInterval: defaultPruneInterval,
		renewInterval: lockRenew,
		fenceAfter:    lockSilenceAllowance,
	}
	var settings options
	for _, opt := range opts {
		opt(&settings)
	}

	for i := range app.Supervisors {
		sup := &app.Supervisors[i]
		if sup.SystemdUnit != "" {
			unit, err := process.NewUnit(process.UnitSpec{
				Name:         sup.SystemdUnit,
				StopOnExit:   sup.SystemdStopOnExit,
				RestartLimit: sup.SystemdRestartLimit,
				Logger:       log,
			})
			if err != nil {
				client.Close()
				return nil, fmt.Errorf("supervisor %q: %w", sup.ID, err)
			}
			s.units = append(s.units, unit)
			continue
		}
		warnIfShortPool(log, sup)
		runAs, err := process.ResolveRunAs(sup.RunAs)
		if err != nil {
			client.Close()
			return nil, fmt.Errorf("supervisor %q: %w", sup.ID, err)
		}
		workerEnv, missing := process.ResolveEnv(sup.WorkerEnv, os.LookupEnv)
		if len(missing) > 0 {
			client.Close()
			return nil, fmt.Errorf("supervisor %q: worker_env names variables this service does not have: %s",
				sup.ID, strings.Join(missing, ", "))
		}
		manager, err := process.New(process.Spec{
			ApplicationID: app.ID,
			Environment:   app.Environment,
			SupervisorID:  sup.ID,
			Launch: process.LaunchSpec{
				PHP:        app.PHP,
				Artisan:    app.Artisan,
				Dir:        app.Path,
				Connection: app.RedisConnection,
				Sleep:      sup.Worker.Sleep,
				Tries:      sup.Worker.Tries,
				Timeout:    sup.Worker.Timeout,
				Memory:     string(sup.Worker.Memory),
				MaxJobs:    sup.Worker.MaxJobs,
				MaxTime:    sup.Worker.MaxTime,
				Rest:       sup.Worker.Rest,
				Backoff:    sup.Worker.Backoff,
				RunAs:      runAs,
				Env:        workerEnv,
			},
			Queues:         sup.Queues,
			Desired:        sup.Workers.Min,
			ShutdownGrace:  sup.ShutdownGraceDuration(),
			RestartBackoff: sup.RestartBackoffDuration(),
			StatePath:      filepath.Join(filepath.Dir(cfg.Storage.Path), "workers-"+sup.ID+".json"),
			Logger:         log,
		})
		if err != nil {
			client.Close()
			return nil, fmt.Errorf("supervisor %q: %w", sup.ID, err)
		}
		s.managers = append(s.managers, manager)
	}

	// The native job runtime (docs/adr/0015). The guard runs before a runner exists, so a
	// Redis that cannot keep a published job refuses startup instead of accepting work it would
	// lose; a configured pipeline with no handler here is the same kind of refusal.
	open := func(ctx context.Context, keys redis.Keys) (nativeStore, error) {
		return redis.Open(ctx, redisConfig, keys)
	}
	runners, routers, opened, err := openNativeRuntimes(ctx, cfg.NativeApplications(), app, client, open, settings.handlersFor, s.owner+"-jobs", log)
	s.nativeClients = opened
	if err != nil {
		s.closeClients()
		return nil, err
	}
	s.pipelines = append(s.pipelines, runners...)
	s.routers = append(s.routers, routers...)

	// An external worker's environment is an allow-list: a name the service does not hold is logged
	// by name and left out, and its value is never written anywhere.
	for i := range app.Processes {
		proc := &app.Processes[i]
		sig, _ := process.StopSignal(proc.StopSignal)
		env, missing := process.ResolveEnv(proc.Env, os.LookupEnv)
		for _, name := range missing {
			log.Warn("external process environment variable is not set; the process will not receive it",
				"process", proc.Name, "variable", name)
		}
		external, err := process.NewExternal(process.ExternalSpec{
			Name:       proc.Name,
			Command:    proc.Command,
			Dir:        proc.WorkingDir,
			Env:        env,
			Restart:    proc.Restart == "always",
			Backoff:    time.Duration(proc.Backoff) * time.Second,
			StopSignal: sig,
			StopGrace:  time.Duration(proc.StopGrace) * time.Second,
			Logger:     log,
		})
		if err != nil {
			client.Close()
			return nil, err
		}
		s.externals = append(s.externals, external)
	}

	// Metrics history is durable but never a reason to refuse supervision: if the
	// database cannot be opened, history is disabled with a warning and the workers
	// start anyway (docs/adr/0007).
	var store *metrics.Store
	if cfg.Storage.Driver == "sqlite" {
		opened, openErr := metrics.Open(cfg.Storage.Path, metricsRetention(cfg))
		if openErr != nil {
			log.Warn("metrics history disabled: the storage database could not be opened",
				"path", cfg.Storage.Path, "error", openErr)
		} else {
			store = opened
		}
	} else {
		log.Warn("metrics history disabled: storage.driver is not sqlite", "driver", cfg.Storage.Driver)
	}

	// The consumer feeds WorkerStopping reasons back to the managers, so an exit is
	// classified by what Laravel reported instead of by the exit status alone
	// (docs/adr/0002 item 5), and persists job metrics. It is built last because it
	// needs the managers.
	spec := telemetry.Spec{
		Application:     app.ID,
		Environment:     app.Environment,
		Logger:          log,
		OnWorkerStopped: s.noteStopReason,
	}
	if store != nil {
		spec.Sink = store
	}
	consumer, err := telemetry.New(client, spec)
	if err != nil {
		if store != nil {
			_ = store.Close()
		}
		client.Close()
		return nil, err
	}
	s.consumer = consumer
	s.store = store

	// The last recorded loss is read once, so the first scrape after a restart already carries
	// it: the instance that suffered it drained and exited before anyone could look
	// (docs/adr/0004). A failure is a missing history, not a reason to refuse supervision.
	s.loadLockLoss(ctx)

	return s, nil
}

// nativeStore is what one native application's runners and start-up guard read through. The Redis
// client satisfies it; a test can supply a fake, so the start-up path runs without a server.
type nativeStore interface {
	jobs.Stream
	PendingJobs(ctx context.Context, pipeline, group string) (int, error)
	PipelineReaderCount(ctx context.Context, pipeline string) (int, error)
	EnqueueJob(ctx context.Context, pipeline, payload string) (string, error)
	JobPersistence(ctx context.Context) (redis.Persistence, error)
	Close() error
}

// nativeOpener connects the store of one application other than the supervised one, on that
// application's own keys (docs/adr/0015).
type nativeOpener func(ctx context.Context, keys redis.Keys) (nativeStore, error)

// openNativeRuntimes builds the runners of every native application. The supervised application
// reads through primary, which is already open; every other application gets its own store from
// open, so its pipelines read only its own keys. Each store is checked by the persistence guard before
// a runner exists. It returns the stores it opened beyond primary, so the caller closes them even when
// the start is refused.
func openNativeRuntimes(ctx context.Context, apps []*config.Application, primary *config.Application, primaryStore nativeStore, open nativeOpener, handlersFor func(string) map[string]jobsapi.Handler, consumer string, log *slog.Logger) ([]*jobs.Runner, []*route.Router, []nativeStore, error) {
	var runners []*jobs.Runner
	var routers []*route.Router
	var opened []nativeStore
	for _, native := range apps {
		keys, err := redis.NewKeys(native.ID, native.Environment)
		if err != nil {
			return nil, nil, opened, err
		}
		store := primaryStore
		if native != primary {
			store, err = open(ctx, keys)
			if err != nil {
				return nil, nil, opened, err
			}
			opened = append(opened, store)
		}
		persistence, err := store.JobPersistence(ctx)
		if err != nil {
			return nil, nil, opened, fmt.Errorf("jobs runtime of %q: %w", native.ID, err)
		}
		if err := persistence.RequireForJobs(); err != nil {
			return nil, nil, opened, err
		}
		built, err := buildRunners(native, keys, handlersFor(native.ID), store, consumer, log)
		if err != nil {
			return nil, nil, opened, err
		}
		runners = append(runners, built...)
		routed, err := buildRouters(native, keys, store, consumer, log)
		if err != nil {
			return nil, nil, opened, err
		}
		warnUnreadRoutes(ctx, native, store, log)
		routers = append(routers, routed...)
	}
	return runners, routers, opened, nil
}

// buildRouters creates one router per route source. Its consumer group is the one a runner of that stream would
// use, so the router is the only reader of a source that no pipeline of this application configures.
func buildRouters(app *config.Application, keys redis.Keys, streams route.Streams, consumer string, log *slog.Logger) ([]*route.Router, error) {
	routers := make([]*route.Router, 0, len(app.Routes))
	for _, source := range app.Routes {
		group, err := keys.JobsGroup(source.From)
		if err != nil {
			return nil, err
		}
		router, err := route.New(streams, route.Spec{
			Application:   app.ID,
			Source:        source.From,
			Group:         group,
			Consumer:      consumer,
			Routes:        source.Handlers,
			Batch:         int64(source.Batch),
			Block:         time.Duration(source.BlockSeconds) * time.Second,
			ClaimIdle:     time.Duration(source.ClaimIdleSeconds) * time.Second,
			ShutdownGrace: time.Duration(source.ShutdownGraceSeconds) * time.Second,
			Logger:        log,
		})
		if err != nil {
			return nil, fmt.Errorf("route from %q: %w", source.From, err)
		}
		routers = append(routers, router)
	}
	return routers, nil
}

// warnUnreadRoutes warns once per route target whose job stream has no consumer registered yet: the
// router can copy entries there, but no worker is reading them, so they wait on the target stream
// until one starts. A check that cannot read Redis is logged and not fatal; the router starts anyway.
func warnUnreadRoutes(ctx context.Context, app *config.Application, store nativeStore, log *slog.Logger) {
	for _, source := range app.Routes {
		targets := make([]string, 0, len(source.Handlers))
		seen := map[string]bool{}
		for _, target := range source.Handlers {
			if !seen[target] {
				seen[target] = true
				targets = append(targets, target)
			}
		}
		sort.Strings(targets)
		for _, target := range targets {
			readers, err := store.PipelineReaderCount(ctx, target)
			if err != nil {
				log.Warn("could not check whether a route target has a worker reading it",
					"source", source.From, "target", target, "error", err)
				continue
			}
			if readers == 0 {
				log.Warn("a route target has no worker reading it; routed jobs will wait on the target stream",
					"source", source.From, "target", target)
			}
		}
	}
}

// buildRunners creates one runner per configured pipeline, refusing a pipeline that names a
// handler this build does not implement. The group name is derived from the key layout rather
// than configured, so the producer and the consumer cannot disagree about the address.
func buildRunners(app *config.Application, keys redis.Keys, handlers map[string]jobsapi.Handler, streams jobs.Stream, consumer string, log *slog.Logger) ([]*jobs.Runner, error) {
	runners := make([]*jobs.Runner, 0, len(app.Pipelines))
	for _, pipeline := range app.Pipelines {
		if pipeline.External {
			// An external pipeline is read by its own worker, so this process builds no runner for it.
			continue
		}
		routed := make(map[string]jobsapi.Handler, len(pipeline.Handlers))
		for _, name := range pipeline.Handlers {
			handler, ok := handlers[name]
			if !ok {
				return nil, fmt.Errorf("pipeline %q of application %q names handler %q, which this build does not implement; register it with supervisor.WithHandlers or remove it from applications[].pipelines[]",
					pipeline.Name, app.ID, name)
			}
			routed[name] = handler
		}

		group, err := keys.JobsGroup(pipeline.Name)
		if err != nil {
			return nil, err
		}
		runner, err := jobs.New(streams, jobs.Spec{
			Application: app.ID,
			Pipeline:    pipeline.Name,
			Group:       group,
			Consumer:    consumer,
			Handlers:    routed,
			Concurrency: pipeline.Concurrency,
			ClaimIdle:   time.Duration(pipeline.ClaimIdleSeconds) * time.Second,
			Logger:      log,
		})
		if err != nil {
			return nil, fmt.Errorf("pipeline %q: %w", pipeline.Name, err)
		}
		runners = append(runners, runner)
	}
	return runners, nil
}

// startPipelines runs the configured pipelines until ctx ends. They are tracked by the
// service's wait group, so Run does not return while a handler is still writing.
func (s *Service) startPipelines(ctx context.Context, wg *sync.WaitGroup) {
	for _, router := range s.routers {
		wg.Add(1)
		go func(router *route.Router) {
			defer wg.Done()
			if err := router.Run(ctx); err != nil {
				s.log.Error("job router stopped", "error", err)
			}
		}(router)
	}
	for _, runner := range s.pipelines {
		wg.Add(1)
		go func(runner *jobs.Runner) {
			defer wg.Done()
			runner.Run(ctx)
			stats := runner.Stats()
			s.log.Info("job pipeline stopped",
				"handled", stats.Handled, "failed", stats.Failed, "discarded", stats.Discarded)
		}(runner)
	}
}

// Buckets reads persisted queue history at one resolution for the read-only metrics
// endpoint. A service whose store never opened answers ErrDisabled instead of an empty
// list that would look like "no jobs ran" (docs/adr/0007).
func (s *Service) Buckets(ctx context.Context, resolution metrics.Resolution, queue string, from, to time.Time) ([]metrics.Bucket, error) {
	if s.store == nil {
		return nil, metrics.ErrDisabled
	}
	return s.store.Buckets(ctx, resolution, queue, from, to)
}

// Jobs reads one page of job history for the read-only jobs endpoint. As with Buckets, a
// service whose store never opened answers ErrDisabled rather than an empty page that would
// look like "no job ran" (docs/adr/0007).
func (s *Service) Jobs(ctx context.Context, query metrics.JobQuery) ([]metrics.Job, error) {
	if s.store == nil {
		return nil, metrics.ErrDisabled
	}
	return s.store.Jobs(ctx, query)
}

// Job reads one job's newest attempt by identity for the detail endpoint, and answers
// ErrDisabled when history was never opened.
func (s *Service) Job(ctx context.Context, jobID string) (metrics.Job, error) {
	if s.store == nil {
		return metrics.Job{}, metrics.ErrDisabled
	}
	return s.store.Job(ctx, jobID)
}

// RestartWorker stops one worker gracefully. The supervisor's next reconcile starts its
// replacement in the same slot, so the job in flight finishes instead of being killed — which
// is what "restart" has to mean for a queue worker (docs/adr/0002). A UUID no supervisor runs
// is reported so the caller can answer 404 rather than pretend something happened.
func (s *Service) RestartWorker(uuid string) error {
	if uuid == "" {
		return errors.New("no worker id given")
	}
	for _, manager := range s.managers {
		if err := manager.StopWorker(uuid); err == nil {
			s.log.Info("worker restart requested", "uuid", uuid)
			return nil
		}
	}
	return fmt.Errorf("no running worker with id %s", uuid)
}

// Capabilities returns the application descriptor the service last read, or the error that
// stopped it answering. The launch preflight's answer is the first one; probeLoop replaces it,
// so the endpoint publishes what the application says now rather than only what it said at
// startup (docs/adr/0014).
func (s *Service) Capabilities() (adapter.Capabilities, error) {
	s.capsMu.RLock()
	defer s.capsMu.RUnlock()
	return s.probed, s.probeErr
}

// CapabilityRead is the descriptor the service last read together with the facts the document
// publishes about that read: when the loop got the answer, when the deployment went read-only,
// and what the answer contradicts. They are taken under one lock, so the endpoint builds a
// document from one read rather than from four that a probe may have landed between — an answer
// printed beside another read's dates is the mixed story the descriptor exists to avoid
// (docs/adr/0014).
func (s *Service) CapabilityRead() health.CapabilityRead {
	s.capsMu.RLock()
	defer s.capsMu.RUnlock()
	return s.capabilityReadLocked()
}

// capabilityReadLocked builds one read. The caller holds capsMu, which is what makes every field
// of it describe the same answer.
func (s *Service) capabilityReadLocked() health.CapabilityRead {
	return health.CapabilityRead{
		Capabilities:  s.probed,
		Err:           s.probeErr,
		LastReadAt:    unixSeconds(s.lastRead),
		ReadOnlySince: unixSeconds(s.readOnlySince),
		Contradiction: s.contradiction,
	}
}

// probeLoop keeps the published descriptor current, so a deployment repaired, upgraded or
// broken while the service runs is presented as it is now without a restart. The endpoint
// itself still starts no PHP: it reads the answer this loop published (docs/adr/0014).
func (s *Service) probeLoop(ctx context.Context) {
	ticker := time.NewTicker(s.probeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.probeOnce(ctx)
		}
	}
}

// ReprobeCapabilities re-reads the application's capabilities now instead of at the next
// interval, and answers with what it published. It exists for the person who has just repaired a
// deployment: waiting out the interval to learn whether the repair worked is half a minute of
// guessing, and restarting the service to force a read would stop the pool to answer a question
// (docs/adr/0014).
//
// The answer is published as it was read, without the debounce a scheduled read gets. The caller
// asked for the state now and is looking at the result, so keeping the last answer would tell
// them nothing, and a failure is exactly what they need to see. It is still only published: a
// contradiction found here is reported, never enforced, like every other re-read.
func (s *Service) ReprobeCapabilities(ctx context.Context) health.CapabilityRead {
	return s.reprobe(ctx, true)
}

// probeOnce is the scheduled re-read: ReprobeCapabilities without a caller waiting on it, so a
// failed read is debounced instead of published at once.
func (s *Service) probeOnce(ctx context.Context) {
	s.reprobe(ctx, false)
}

// reprobe reads the descriptor, publishes that answer in place of the one it replaces, and
// answers with what it published. Only the descriptor changes: the launch preflight is a decision
// about workers that are already running, so a contradiction found here is published, never
// enforced.
//
// A read that fails is debounced unless forced. One failure keeps the last answer, because a
// single PHP run can fail for reasons that have nothing to do with the deployment, and taking
// every control away over it would be a worse lie than the answer a moment ago; consecutive
// failures are the application failing to answer, and those are published as the read-only state
// they are. A read that answers at all — including one with a schema this service does not know —
// resets the count, because the application is answering.
func (s *Service) reprobe(ctx context.Context, force bool) health.CapabilityRead {
	s.probeMu.Lock()
	defer s.probeMu.Unlock()

	caps, err := s.probe.Capabilities(ctx)

	s.capsMu.Lock()
	before, beforeErr := s.probed, s.probeErr
	beforeContradiction := s.contradiction
	publish := true
	if err != nil {
		s.probeFailures++
		// An already unreadable descriptor is republished with the newest reason: there is no
		// good answer to protect, and the reason is the operator's only signal. A forced read is
		// published for the same reason one step earlier: somebody asked, and is waiting.
		publish = force || beforeErr != nil || s.probeFailures >= probeFailureThreshold
	} else {
		s.probeFailures = 0
	}
	if publish {
		s.probed, s.probeErr = caps, err
		// Any answer proves the loop is running, including one this service cannot read: a
		// schema it does not understand is reported by `available`, and using it to withhold
		// this timestamp would make two different failures look alike (docs/adr/0014).
		if err == nil {
			s.lastRead = time.Now()
		}
		// The preflight ran once, at launch. An application that lowers a retry_after under a
		// worker's timeout while the pool runs is the same contradiction, found late: the
		// answer is published with the new descriptor instead of waiting for a restart
		// (docs/adr/0014).
		s.contradiction = s.contradictionFor(caps, err)
		// The same transition stamps when the deployment went read-only, and clears that instant
		// when it is repaired. The answer stamps it, not the tick: a debounced blip is not a
		// transition, and moving the instant would report an age that started over for no change
		// in what the deployment can do (docs/adr/0014).
		s.noteReadOnly(caps, err, time.Now())
	}
	after, afterErr := s.probed, s.probeErr
	failures := s.probeFailures
	contradiction := s.contradiction
	// Built before the lock is released, so the answer and its dates are one reading.
	read := s.capabilityReadLocked()
	s.capsMu.Unlock()

	if !publish {
		s.log.Warn("application capabilities re-read failed; keeping the last answer",
			"application", s.appID, "failures", failures, "threshold", probeFailureThreshold, "error", err)
		return read
	}
	if detail := capabilityTransition(before, after, beforeErr, afterErr); detail != "" {
		// No request and no user: the service noticed, and the line says what changed and why.
		s.auditor.Record(nil, audit.Event{
			Action:  audit.ActionCapabilityChange,
			Outcome: audit.OutcomeChanged,
			Detail:  detail,
		})
	}
	if contradiction != beforeContradiction {
		if contradiction == "" {
			s.log.Info("worker launch contradiction cleared; the pool keeps running", "application", s.appID)
		} else {
			s.log.Warn("worker launch contradicts the application's capabilities; the pool keeps running",
				"application", s.appID, "contradiction", contradiction)
		}
	}
	if sameCapabilityAnswer(before, beforeErr, after, afterErr) {
		return read
	}
	switch {
	case err != nil:
		s.log.Warn("application capabilities unavailable; the deployment is presented as read-only",
			"application", s.appID, "failures", failures, "error", err)
	case !caps.Supported():
		s.log.Warn("application capabilities schema not understood; the deployment is presented as read-only",
			"application", s.appID, "schema", caps.Schema, "understood", adapter.SchemaVersion)
	default:
		s.log.Info("application capabilities re-read; the controls follow the application",
			"application", s.appID, "schema", caps.Schema, "package", caps.Package)
	}
	return read
}

// noteReadOnly stamps when the deployment was first presented as read-only and clears that
// instant once it is readable again. It records nothing: the transition line is the audit's, and
// this is the number health publishes so the line does not have to be searched for. The caller
// holds capsMu.
func (s *Service) noteReadOnly(caps adapter.Capabilities, err error, now time.Time) {
	if err == nil && caps.Supported() {
		s.readOnlySince = time.Time{}
		return
	}
	if s.readOnlySince.IsZero() {
		s.readOnlySince = now
	}
}

// recordStartupReadOnly does for the launch probe what noteReadOnly does for a re-read, and
// returns the instant health publishes: now for an answer the deployment cannot act on, zero for
// a readable one, which is the normal state and not worth a record. It takes the auditor rather
// than a service because the launch happens before the service exists.
func recordStartupReadOnly(auditor *audit.Logger, caps adapter.Capabilities, err error, now time.Time) time.Time {
	if err == nil && caps.Supported() {
		return time.Time{}
	}
	auditor.Record(nil, audit.Event{
		Action:  audit.ActionCapabilityChange,
		Outcome: audit.OutcomeChanged,
		Detail:  "started read-only: " + caps.Reason(err),
	})
	return now
}

// capabilityTransition is what an operator would look for later, or "" when the two answers
// describe the same deployment: the readable state, the reason it is not readable, or a package
// upgrade under a readable one. A schema change only happens across that boundary, and the
// read-only reason already names both numbers. A reason that varies while the deployment stays
// read-only is left to the log: the audit line records when it went read-only and why it was
// then, not every wording of a failing command's output (docs/adr/0014).
func capabilityTransition(before, after adapter.Capabilities, beforeErr, afterErr error) string {
	wasReadable := beforeErr == nil && before.Supported()
	isReadable := afterErr == nil && after.Supported()

	switch {
	case wasReadable && !isReadable:
		return "presented as read-only: " + after.Reason(afterErr)
	case !wasReadable && isReadable:
		return fmt.Sprintf("readable again (schema %d, package %s %s)",
			after.Schema, after.Package, after.PackageVersion)
	case wasReadable && isReadable:
		if before.Package != after.Package || before.PackageVersion != after.PackageVersion {
			return fmt.Sprintf("package %s %s -> %s %s",
				before.Package, before.PackageVersion, after.Package, after.PackageVersion)
		}
	}
	return ""
}

// contradictionFor is what the current answer contradicts in the launch configuration, or "" when
// it contradicts nothing. It is the launch preflight's own check, so the sentence a monitor reads
// is the one a refused launch would have printed; an answer this service cannot read claims
// nothing and is not a contradiction (docs/adr/0014).
func (s *Service) contradictionFor(caps adapter.Capabilities, err error) string {
	if err != nil || !caps.Supported() || s.cfg == nil {
		return ""
	}
	app := s.cfg.Application()
	if app == nil {
		return ""
	}
	if checkErr := adapter.Check(&caps, app); checkErr != nil {
		return checkErr.Error()
	}
	return ""
}

// unixSeconds is a timestamp for the health body, 0 for a time that never happened so the field
// stays out of the document.
func unixSeconds(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// sameCapabilityAnswer reports whether two reads would be published identically, so a loop that
// runs every interval records a change once instead of a line per read.
func sameCapabilityAnswer(before adapter.Capabilities, beforeErr error, after adapter.Capabilities, afterErr error) bool {
	if (beforeErr == nil) != (afterErr == nil) {
		return false
	}
	if beforeErr != nil && beforeErr.Error() != afterErr.Error() {
		return false
	}
	return before.Schema == after.Schema && before.Package == after.Package
}

// FailedJobs lists the application's own failed jobs for the dashboard. It is a read through
// the same adapter retry and delete use, so the screen names the records those actions can
// actually act on rather than the pruned history GoHorizon observed (docs/adr/0013).
func (s *Service) FailedJobs(ctx context.Context, query adapter.FailedJobQuery) (adapter.FailedJobsPage, error) {
	if s.failer == nil {
		return adapter.FailedJobsPage{}, errors.New("the application adapter is unavailable")
	}
	return s.failer.FailedJobs(ctx, query)
}

// RetryFailedJob asks the application to push one failed job back onto its queue. The
// application's own command is the only thing that touches its failed record or its payload,
// so this is delegation rather than a second implementation of retry (docs/adr/0012). A
// history store that never opened is not consulted here: the caller decides whether an
// identity is worth asking about.
func (s *Service) RetryFailedJob(ctx context.Context, id string) error {
	if s.failer == nil {
		return errors.New("the application adapter is unavailable")
	}
	if err := s.failer.RetryFailedJob(ctx, id); err != nil {
		return err
	}
	s.log.Info("failed job retry requested", "job", id)
	return nil
}

// ForgetFailedJob asks the application to delete one failed job, through the same adapter as a
// retry: the failed record belongs to the application (docs/adr/0012).
func (s *Service) ForgetFailedJob(ctx context.Context, id string) error {
	if s.failer == nil {
		return errors.New("the application adapter is unavailable")
	}
	if err := s.failer.ForgetFailedJob(ctx, id); err != nil {
		return err
	}
	s.log.Info("failed job delete requested", "job", id)
	return nil
}

// closeClients closes the supervised application's client and every native application's client opened
// so far. It is the cleanup for a failed start, so no connection outlives a refused configuration.
func (s *Service) closeClients() {
	if s.client != nil {
		_ = s.client.Close()
	}
	for _, client := range s.nativeClients {
		_ = client.Close()
	}
}

func (s *Service) Close() error {
	err := s.client.Close()
	for _, client := range s.nativeClients {
		if closeErr := client.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}
	if s.store != nil {
		if storeErr := s.store.Close(); storeErr != nil && err == nil {
			err = storeErr
		}
	}
	return err
}

// pruneLoop keeps the metrics database from growing without bound: it prunes on startup
// and then every pruneInterval (an hour in production, docs/adr/0007). It is a no-op
// when history is disabled.
func (s *Service) pruneLoop(ctx context.Context) {
	if s.store == nil {
		return
	}
	s.pruneOnce(ctx)
	ticker := time.NewTicker(s.pruneInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.pruneOnce(ctx)
		}
	}
}

func (s *Service) pruneOnce(ctx context.Context) {
	pruneCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	now := time.Now()
	// Rollups run before pruning: pruning the minutes first would leave holes in the
	// hours and days that are built from them. A failed rollup skips this prune pass
	// rather than risking that, and the next pass retries (docs/adr/0007).
	if err := s.store.Rollup(pruneCtx, now); err != nil {
		s.log.Warn("metrics rollup failed; skipping this prune pass", "error", err)
		return
	}

	pruned, err := s.store.Prune(pruneCtx, now)
	if err != nil {
		s.log.Warn("metrics retention pruning failed", "error", err)
		return
	}
	if pruned.Events > 0 || pruned.Jobs > 0 || pruned.Minutes > 0 || pruned.Hourly > 0 || pruned.Daily > 0 {
		s.log.Info("pruned metrics history", "events", pruned.Events, "jobs", pruned.Jobs,
			"minutes", pruned.Minutes, "hours", pruned.Hourly, "days", pruned.Daily)
	}
}

// metricsRetention maps the configured windows onto the store's durations.
func metricsRetention(cfg *config.Config) metrics.Retention {
	retention := cfg.Storage.Retention
	return metrics.Retention{
		Raw:    time.Duration(retention.RawHours) * time.Hour,
		Minute: time.Duration(retention.MinuteDays) * 24 * time.Hour,
		Hourly: time.Duration(retention.HourlyDays) * 24 * time.Hour,
		Daily:  time.Duration(retention.DailyDays) * 24 * time.Hour,
	}
}

// queueLoop samples queue depth through the Laravel adapter. A missing package or a
// failing command leaves an error in the report body and never affects the workers
// (docs/adr/0001).
func (s *Service) queueLoop(ctx context.Context) {
	// An application whose units all consume streams has no queue to ask about, and an inspection without
	// names would report the connection's default queue instead.
	if len(s.queues) == 0 {
		return
	}
	s.sampleQueues(ctx)
	ticker := time.NewTicker(s.queueInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.sampleQueues(ctx)
		}
	}
}

func (s *Service) sampleQueues(ctx context.Context) {
	// A payload this service cannot read is refused before the command runs: every tick would
	// otherwise start PHP to decode an answer it already knows it cannot use. The descriptor's
	// reason is published as the queue error instead, and the next tick after a repair reads
	// again (docs/adr/0014).
	if reason := s.inspectRefusal(); reason != "" {
		s.publishQueueError(errors.New(reason),
			"queue depth withheld; the application's inspect payload is not one this service reads")
		return
	}

	inspection, err := s.inspector.Queues(ctx, s.cfg.Application().RedisConnection, s.queues)
	if err != nil {
		s.noteSampleFailure(err, "queue depth unavailable; the application's inspection command failed")
		return
	}

	depths := make([]health.QueueDepth, 0, len(inspection.Queues))
	for _, queue := range inspection.Queues {
		oldestPendingError := ""
		if queue.OldestPendingError != nil {
			// The application's own answer reaches health from here, so it is bounded like the
			// queue error: a driver failure that arrives with a whole exception message behind
			// it must not be reprinted whole on the queue screen (see errtext).
			oldestPendingError = errtext.Clip(*queue.OldestPendingError)
		}
		depths = append(depths, health.QueueDepth{
			Queue:              queue.Queue,
			Pending:            queue.Pending,
			Reserved:           queue.Reserved,
			Delayed:            queue.Delayed,
			OldestPendingAt:    queue.OldestPendingAt,
			OldestPendingError: oldestPendingError,
		})
	}
	s.mu.Lock()
	recovered := s.queueDepth.Error != ""
	s.queueFailures = 0
	s.queueDepth = health.Queues{
		Connection: inspection.Connection,
		Depths:     depths,
		// The instant the counts were read is part of the sample: without it a loop that
		// stopped publishes its last observation as if it were current, and the depth a
		// stalled queue is judged by is exactly the one nobody can date (docs/adr/0014).
		SampledAt: unixSeconds(time.Now()),
	}
	s.mu.Unlock()
	if recovered {
		s.log.Info("queue depth inspection recovered")
	}
}

// inspectRefusal is the descriptor's reason when queue depth must not be read at all, or "" when
// the read may go ahead. It is the same sentence the descriptor publishes for the withheld
// operation, so the queue screen and the API cannot tell two stories about one deployment.
func (s *Service) inspectRefusal() string {
	s.capsMu.RLock()
	caps := s.probed
	s.capsMu.RUnlock()
	return caps.InspectPayloadRefusal()
}

// publishQueueError records why there is no depth to publish, and logs it once per change: the
// loop runs every few seconds, so an unchanged reason is not news. The reason is kept bounded
// because health publishes it, and an artisan failure that arrives with a whole command's output
// behind it must not be reprinted whole on the queue screen (see errtext).
//
// A withheld read is a fact about the deployment rather than a blip — the descriptor already says
// not to run the command — so it is published at once, and it clears the sample as well as the
// streak.
func (s *Service) publishQueueError(err error, message string) {
	reason := errtext.Clip(err.Error())
	s.mu.Lock()
	changed := s.queueDepth.Error != reason
	s.queueFailures = 0
	s.queueDepth = health.Queues{Error: reason}
	s.mu.Unlock()
	if changed {
		s.log.Warn(message, "error", err)
	}
}

// noteSampleFailure records a failed inspection. One failure keeps the last sample and its
// instant, with the failure counted beside it: the depth the operator was looking at a moment ago
// is still the best answer the deployment has, and replacing it with a blank screen over one
// interval is worse than saying it is one sample old (docs/adr/0014 has the same rule for the
// descriptor). queueFailureThreshold consecutive failures publish the reason and drop the sample,
// because a depth nobody can refresh is not a current answer — and keeping its age next to the
// failure would invite exactly the reading the field exists to prevent.
func (s *Service) noteSampleFailure(err error, message string) {
	reason := errtext.Clip(err.Error())
	s.mu.Lock()
	s.queueFailures++
	failures := s.queueFailures
	// Only a sample that answered is worth protecting, and only until the run is confirmed: a
	// service that has never sampled publishes its first failure immediately, exactly as the
	// launch read does.
	keep := s.queueDepth.Error == "" && s.queueDepth.SampledAt != 0 && failures < queueFailureThreshold
	published := false
	if keep {
		s.queueDepth.FailedSamples = failures
	} else {
		published = s.queueDepth.Error != reason
		s.queueDepth = health.Queues{Error: reason, FailedSamples: failures}
	}
	s.mu.Unlock()
	if keep {
		s.log.Warn("queue depth sample failed; keeping the last one",
			"failures", failures, "threshold", queueFailureThreshold, "error", err)
		return
	}
	if published {
		s.log.Warn(message, "error", err)
	}
}

// configuredQueues lists every queue the supervisors launch workers for, once.
func configuredQueues(app *config.Application) []string {
	seen := make(map[string]bool)
	var queues []string
	for _, sup := range app.Supervisors {
		for _, queue := range sup.Queues {
			if !seen[queue] {
				seen[queue] = true
				queues = append(queues, queue)
			}
		}
	}
	return queues
}

// noteStopReason hands a reported WorkerStopping reason to the manager that owns the
// worker. An unmatched reason belongs to a worker this instance no longer tracks.
func (s *Service) noteStopReason(worker, reason string) {
	for _, manager := range s.managers {
		if manager.NoteStopReason(worker, reason) {
			return
		}
	}
	s.log.Debug("worker stop reason did not match a live worker", "worker", worker, "reason", reason)
}

// Run acquires the ownership lock, starts every supervisor and blocks until the
// context is cancelled. Worker shutdown happens inside the managers, so cancelling
// the context is a graceful stop, not a kill. Ingestion outlives those workers by one
// final pass, so the event for a job that finishes during the stop is accounted for by
// the process that ran it.
func (s *Service) Run(ctx context.Context) error {
	// Counted before the lock is attempted: a launch that never acquires the pool exits at once, and
	// a series of those is the loop this count exists to make visible (docs/adr/0014).
	s.recordStart(ctx)

	acquired, err := s.client.AcquireSupervisorLock(ctx, s.owner, lockTTL)
	if err != nil {
		return err
	}
	if !acquired {
		holder, _ := s.client.SupervisorLockHolder(ctx)
		return fmt.Errorf("%w (owner %q)", ErrLocked, holder)
	}
	acquiredAt := time.Now()
	s.confirmLock()
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), lockTimeout)
		defer cancel()
		if err := s.client.ReleaseSupervisorLock(releaseCtx, s.owner); err != nil {
			s.log.Warn("could not release supervisor lock", "error", err)
		}
	}()

	app := s.cfg.Application()
	s.log.Info("supervisor lock acquired",
		"application", app.ID, "environment", app.Environment,
		"supervisors", len(s.managers), "pipelines", len(s.pipelines), "processes", len(s.externals), "owner", s.owner)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	errs := make(chan error, len(s.managers))
	// lost carries a definitive lock loss. Redis that cannot answer is an outage, not a
	// loss, so only a compare-and-pexpire miss lands here.
	lost := make(chan error, 1)
	var lockLost error

	for _, manager := range s.managers {
		wg.Add(1)
		go func(m *process.Manager) {
			defer wg.Done()
			if err := m.Run(runCtx); err != nil {
				errs <- fmt.Errorf("supervisor %q: %w", m.Snapshot().SupervisorID, err)
			}
		}(manager)
	}

	for _, unit := range s.units {
		wg.Add(1)
		go func(u *process.Unit) {
			defer wg.Done()
			u.Run(runCtx)
		}(unit)
	}

	// External workers share runCtx, so the fence that stops the managers stops them too. Run does not
	// return until each has stopped its command (docs/architecture/php-task-routing.md).
	for _, external := range s.externals {
		wg.Add(1)
		go func(e *process.External) {
			defer wg.Done()
			e.Run(runCtx)
		}(external)
	}

	// The pipelines share runCtx with the managers: the fence that stops the workers stops the
	// job pool too, because this process must not keep executing jobs after it has lost
	// ownership of the pool (docs/adr/0015 item 3).
	s.startPipelines(runCtx, &wg)

	// Telemetry is observation: Run never returns an error and never touches the
	// workers, so a Redis outage degrades telemetry and nothing else (handoff §2.11).
	// It also does not share runCtx: a worker publishes its last job's event while it
	// exits, so ingestion has to outlive the workers to account for that job here.
	consumerCtx, stopConsumer := context.WithCancel(context.Background())
	consumerDone := make(chan struct{})
	go func() {
		defer close(consumerDone)
		s.consumer.Run(consumerCtx)
		stats := s.consumer.Stats()
		s.log.Info("telemetry consumer stopped", "events", stats.Events,
			"duplicates", stats.Duplicates, "invalid", stats.Invalid, "errors", stats.Errors)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		s.renewLoop(runCtx, lost, acquiredAt)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		s.pruneLoop(runCtx)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		s.queueLoop(runCtx)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		s.streamLoop(runCtx)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		s.probeLoop(runCtx)
	}()

	// A definitive lock loss fences this instance: it stops every worker through the
	// normal graceful path, so an in-flight job still finishes, and the pool is left to
	// whoever owns the lock (docs/adr/0004). Cancelling runCtx is that graceful stop.
	select {
	case <-ctx.Done():
	case lockLost = <-lost:
		s.log.Error("supervisor lock lost; stopping this instance's workers so the pool has one owner",
			"owner", s.owner, "error", lockLost)
		cancel()
	}

	wg.Wait()
	close(errs)

	// The workers are gone, so everything they published is already in the stream. One
	// last pass records the job a graceful stop let finish before this process ends;
	// without it the next start would be the first to read that job's event.
	stopConsumer()
	<-consumerDone
	drainCtx, cancelDrain := context.WithTimeout(context.Background(), telemetryDrainTimeout)
	s.consumer.Drain(drainCtx)
	cancelDrain()

	// The loss record is written beside all of the above, so it may still be in flight; the process
	// must not exit with it half-done, or that exit leaves no durable trace of why it happened
	// (docs/adr/0004). Its own attempts bound the wait.
	s.lossWrites.Wait()

	// The lock loss explains the exit, so it outranks a manager error that the same
	// shutdown produced.
	if lockLost != nil {
		return lockLost
	}
	for err := range errs {
		return err
	}
	return nil
}

// renewLoop keeps the ownership observable and fences when ownership is lost, either
// because Redis answered that the key is no longer ours or because it has not confirmed a
// renewal for longer than the lock could possibly survive. A shorter silence only degrades
// health: Redis may be unreachable, and stopping healthy workers over a telemetry outage
// would break handoff §2.11. Confirmed ownership restarts the clock.
func (s *Service) renewLoop(ctx context.Context, lost chan<- error, confirmedAt time.Time) {
	ticker := time.NewTicker(s.renewInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			renewCtx, cancel := context.WithTimeout(context.Background(), lockTimeout)
			held, err := s.renewLock(renewCtx, s.owner, lockTTL)
			var holder string
			if err == nil && !held {
				// Only used to say who owns the pool now; the failure to read it is not
				// itself a reason to change the decision.
				holder, _ = s.client.SupervisorLockHolder(renewCtx)
			}
			cancel()

			now := time.Now()
			switch {
			case err != nil:
				// No answer is not proof by itself, but the key expires without a renewal,
				// so past the allowance the lock is gone whether or not Redis speaks.
				if shouldFence(confirmedAt, now, s.fenceAfter) {
					s.fence(lost, fmt.Errorf("renewal has not confirmed ownership for %s",
						now.Sub(confirmedAt).Round(time.Second)))
					return
				}
				s.log.Warn("supervisor lock renewal failed; supervision continues, telemetry is degraded", "error", err)
				s.noteUnconfirmedLock(err)
			case !held:
				reason := errLockKeyGone
				if holder != "" {
					reason = fmt.Errorf("the lock is now held by %q", holder)
				}
				s.fence(lost, reason)
				return
			default:
				confirmedAt = now
				s.confirmLock()
			}
		}
	}
}

// fence tells Run that this instance no longer owns the pool, so its workers are stopped
// gracefully instead of sharing it with whoever owns the lock now.
func (s *Service) fence(lost chan<- error, reason error) {
	fenced := fmt.Errorf("%w (%v)", ErrLockLost, reason)
	// Started, not waited for: the record is the only trace that outlives this process, but it is
	// written beside the drain rather than before it, because Redis going silent is both a cause of
	// the loss and the reason the write retries (docs/adr/0004).
	s.recordLockLossAsync(fenced.Error())
	s.setLock(false, fenced.Error())
	// Never blocks the loop's exit: Run may already be stopping for a signal.
	select {
	case lost <- fenced:
	default:
	}
}

// shouldFence reports whether renewals have gone unconfirmed long enough that the lock
// cannot still be ours. The allowance is one TTL plus slack for a renewal that was in
// flight when Redis stopped answering.
func shouldFence(confirmedAt, now time.Time, allowance time.Duration) bool {
	return !now.Before(confirmedAt.Add(allowance))
}

// setLock records ownership and, when it is lost, why. The reason is kept bounded because health
// publishes it: a Redis failure can arrive with a whole command and its reply in the message, and
// the dashboard would reprint all of it (see errtext).
func (s *Service) setLock(held bool, lastErr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lockHeld = held
	s.lockErr = errtext.Clip(lastErr)
}

// confirmLock records that this instance owns the pool: the acquisition, or a renewal Redis
// answered. It stamps the instant so the age of the last proof is published, and clears the
// streak, because one answer is what makes every failed renewal before it history.
func (s *Service) confirmLock() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lockHeld = true
	s.lockErr = ""
	s.lockConfirmed = time.Now()
	s.lockUnconfirmed = 0
}

// noteUnconfirmedLock records a renewal that did not confirm ownership. It is not a loss yet —
// the fence stops the workers only once the allowance has run out — so the confirmation instant
// stays where it was: its age is what measures the window left, and re-stamping it here would
// make a lock that has not been confirmed for a minute look a second old.
func (s *Service) noteUnconfirmedLock(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lockHeld = false
	s.lockErr = errtext.Clip(err.Error())
	s.lockUnconfirmed++
}

// recordStart counts this launch in the durable record. It is not retried and never refuses
// supervision: Redis that cannot answer is also a lock that cannot be acquired, so the launch fails
// on its own terms a moment later — and the count, like the loss, is only as good as the record it
// is written to (docs/adr/0014).
func (s *Service) recordStart(ctx context.Context) {
	if s.losses == nil {
		return
	}
	startCtx, cancel := context.WithTimeout(ctx, lockTimeout)
	defer cancel()
	starts, err := s.losses.RecordSupervisorStart(startCtx)
	if err != nil {
		if s.log != nil {
			s.log.Warn("could not record this supervisor start; the restart count undercounts", "error", err)
		}
		return
	}
	s.mu.Lock()
	s.startCount = starts
	s.mu.Unlock()
}

// loadLockLoss reads the durable record at startup. A record that cannot be read is a missing
// history, never a reason to refuse supervision.
func (s *Service) loadLockLoss(ctx context.Context) {
	if s.losses == nil {
		return
	}
	loadCtx, cancel := context.WithTimeout(ctx, lockTimeout)
	defer cancel()
	record, err := s.losses.SupervisorLockLoss(loadCtx)
	if err != nil {
		s.log.Warn("could not read the recorded supervisor lock loss", "error", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lockLossCount = record.Count
	s.lockLossAt = record.LastAt
	s.lockLossReason = errtext.Clip(record.Reason)
	s.startCount = record.Starts
}

// recordLockLossAsync starts the durable write and returns at once. The fence is the moment the
// workers have to start stopping: the drain may not wait out the write's retries, which is seconds
// exactly when Redis is the thing that failed. Run waits for the write before the process returns,
// so nothing is lost by not waiting here (docs/adr/0004).
func (s *Service) recordLockLossAsync(reason string) {
	if s.losses == nil {
		return
	}
	s.lossWrites.Add(1)
	go func() {
		defer s.lossWrites.Done()
		s.recordLockLoss(reason)
	}()
}

// recordLockLoss writes the loss where the next instance will read it, beside the drain. The write is
// retried because Redis going silent is one of the ways ownership is
// lost, and bounded because a dead Redis must not hold the exit open; a loss that could not be
// recorded is logged as such, and the reason the process manager carries is unchanged.
func (s *Service) recordLockLoss(reason string) {
	if s.losses == nil {
		return
	}
	reason = errtext.Clip(reason)
	at := time.Now()
	var err error
	for attempt := 1; attempt <= lockLossAttempts; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), lockLossTimeout)
		count, recordErr := s.losses.RecordSupervisorLockLoss(ctx, at, reason)
		cancel()
		if recordErr == nil {
			s.mu.Lock()
			s.lockLossCount = count
			s.lockLossAt = at
			s.lockLossReason = reason
			s.mu.Unlock()
			return
		}
		err = recordErr
		if attempt < lockLossAttempts {
			time.Sleep(lockLossRetryDelay)
		}
	}
	if s.log != nil {
		s.log.Warn("could not record the supervisor lock loss; this exit leaves no durable trace",
			"error", err, "attempts", lockLossAttempts)
	}
}

// unservedQueues returns the queues that get no worker slot. A manager assigns
// queues[slot % len(queues)], so slots 0..workers-1 cover the first workers queues and the
// rest are only reached once the pool is at least as long as the list.
func unservedQueues(queues []string, workers int) []string {
	if workers < 0 {
		workers = 0
	}
	if workers >= len(queues) {
		return nil
	}
	return queues[workers:]
}

// warnIfShortPool logs one startup warning naming the queues this supervisor will never
// launch a worker for. It is a warning rather than an error because a queue may
// legitimately be served by another supervisor or by Laravel itself, but a pool that
// silently serves half its list is a configuration mistake nobody would notice
// (docs/adr/0005).
func warnIfShortPool(log *slog.Logger, sup *config.Supervisor) {
	unserved := unservedQueues(sup.Queues, sup.Workers.Min)
	if len(unserved) == 0 {
		return
	}
	log.Warn("pool is shorter than its queue list; these queues get no worker of their own",
		"supervisor", sup.ID, "workers", sup.Workers.Min, "queues", len(sup.Queues),
		"unserved", strings.Join(unserved, ","))
}

// Report builds the health payload.
func (s *Service) Report() health.Report {
	s.mu.Lock()
	held, lockErr := s.lockHeld, s.lockErr
	confirmed, unconfirmed := s.lockConfirmed, s.lockUnconfirmed
	lossCount, lossAt, lossReason := s.lockLossCount, s.lockLossAt, s.lockLossReason
	starts := s.startCount
	queues := s.queueDepth
	streams := slices.Clone(s.streams)
	s.mu.Unlock()

	// The same answer the endpoint publishes, read once so a scrape cannot report a descriptor
	// and a streak from different reads.
	s.capsMu.RLock()
	caps, capsErr := s.probed, s.probeErr
	capsFailures := s.probeFailures
	contradiction := s.contradiction
	lastRead := s.lastRead
	readOnlySince := s.readOnlySince
	s.capsMu.RUnlock()

	app := s.cfg.Application()
	report := health.Report{
		Status:        "ok",
		Version:       version.Version,
		InstanceID:    s.instanceID,
		UptimeSeconds: int64(time.Since(s.started).Seconds()),
		StartedAt:     unixSeconds(s.started),
		Starts:        starts,
		Lock: health.Lock{
			Held:                held,
			Degraded:            lockErr != "",
			LastConfirmedAt:     unixSeconds(confirmed),
			UnconfirmedRenewals: unconfirmed,
			LossCount:           lossCount,
			LastLossAt:          unixSeconds(lossAt),
			LastLossReason:      lossReason,
			LastError:           lockErr,
		},
		Queues: queues,
		Capabilities: health.Capabilities{
			Available:     capsErr == nil && caps.Supported(),
			Schema:        caps.Schema,
			FailedReads:   capsFailures,
			Contradiction: contradiction,
			LastReadAt:    unixSeconds(lastRead),
			ReadOnlySince: unixSeconds(readOnlySince),
		},
	}
	if !report.Capabilities.Available {
		report.Capabilities.Error = caps.Reason(capsErr)
	}
	if app != nil {
		report.Application = app.ID
		report.Environment = app.Environment
	}
	stats := s.consumer.Stats()
	report.Telemetry = health.Telemetry{
		Events:     stats.Events,
		Duplicates: stats.Duplicates,
		Invalid:    stats.Invalid,
		Errors:     stats.Errors,
		Failing:    stats.Failing,
		LastError:  stats.LastError,
	}
	// Ingestion is reported in the body but never degrades the status: a failed health
	// check would restart or kill a supervisor whose workers are fine.
	if !held {
		report.Status = "degraded"
	}

	report.Jobs = append(jobPipelines(s.pipelines), routePipelines(s.routers)...)
	report.Routers = routerHealth(s.routers)
	report.ExternalWorkers = s.externalWorkerHealth(app)
	report.Streams = streams
	report.Units = s.unitHealth()
	// A broken unit degrades the status but does not change the HTTP answer: only lost ownership does
	// (see the router and docs/adr/0004). The unit's own row says what is wrong.
	for _, unit := range report.Units {
		if unit.Broken && report.Status == "ok" {
			report.Status = "degraded"
		}
	}

	for _, manager := range s.managers {
		stats := manager.Snapshot()
		sup := health.Supervisor{
			ID:          stats.SupervisorID,
			Desired:     stats.Desired,
			Running:     stats.Running,
			Stopping:    stats.Stopping,
			Crashed:     stats.Crashed,
			Adopted:     stats.Adopted,
			Escalations: stats.Escalations,
		}
		for _, worker := range stats.Workers {
			sup.Workers = append(sup.Workers, healthWorker(worker))
		}
		report.Supervisors = append(report.Supervisors, sup)
	}
	return report
}

// jobPipelines turns the runners' counters into the report's per-pipeline rows, in the order the
// configuration lists them, each with the window its counter covers.
func jobPipelines(runners []*jobs.Runner) []health.JobPipeline {
	// One deadline for the whole report. The backlogs are read one after another, so a bound on
	// each would make a report wait for every pipeline in turn when Redis stops answering.
	ctx, cancel := context.WithTimeout(context.Background(), backlogReadTimeout)
	defer cancel()
	pipelines := make([]health.JobPipeline, 0, len(runners))
	for _, runner := range runners {
		stats := runner.Stats()
		row := health.JobPipeline{
			Application:  runner.Application(),
			Pipeline:     runner.Pipeline(),
			Handled:      health.Lifetime(stats.Handled),
			Failed:       health.SinceStart(stats.Failed),
			Discarded:    health.Lifetime(stats.Discarded),
			DeadLettered: health.Lifetime(stats.DeadLettered),
		}
		backlog, err := runner.DeadLetterBacklog(ctx)
		if err == nil {
			current := health.Current(backlog)
			row.DeadLetterBacklog = &current
		}
		pipelines = append(pipelines, row)
	}
	return pipelines
}

// routePipelines turns each route source's counters into the report's per-pipeline rows, so a route
// source's dead-letter backlog and lifetime counts are visible beside the runners' rows. The reads
// share one deadline for the same reason jobPipelines shares one.
func routePipelines(routers []*route.Router) []health.JobPipeline {
	ctx, cancel := context.WithTimeout(context.Background(), backlogReadTimeout)
	defer cancel()
	pipelines := make([]health.JobPipeline, 0, len(routers))
	for _, router := range routers {
		row := health.JobPipeline{
			Application: router.Application(),
			Pipeline:    router.Pipeline(),
			Failed:      health.SinceStart(0),
		}
		if handled, err := router.HandledJobs(ctx); err == nil {
			row.Handled = health.Lifetime(handled)
		}
		if discarded, err := router.DiscardedJobs(ctx); err == nil {
			row.Discarded = health.Lifetime(discarded)
		}
		if deadLettered, err := router.DeadLetteredJobs(ctx); err == nil {
			row.DeadLettered = health.Lifetime(deadLettered)
		}
		backlog, err := router.DeadLetterBacklog(ctx)
		if err == nil {
			current := health.Current(backlog)
			row.DeadLetterBacklog = &current
		}
		pipelines = append(pipelines, row)
	}
	return pipelines
}

// routerHealth turns each router's read loop and pending count into the report's router rows. The
// pending reads share one deadline for the same reason jobPipelines shares one.
func routerHealth(routers []*route.Router) []health.Router {
	ctx, cancel := context.WithTimeout(context.Background(), backlogReadTimeout)
	defer cancel()
	rows := make([]health.Router, 0, len(routers))
	for _, router := range routers {
		stats := router.Stats()
		row := health.Router{
			Application:   router.Application(),
			Pipeline:      router.Pipeline(),
			Running:       stats.Running,
			LastSuccessAt: unixSeconds(stats.LastSuccess),
			FailedReads:   stats.FailedReads,
			LastError:     errtext.Clip(stats.LastError),
		}
		if pending, err := router.PendingJobs(ctx); err == nil {
			current := health.Current(pending)
			row.Pending = &current
		}
		rows = append(rows, row)
	}
	return rows
}

// unitHealth reports each watched systemd unit as GoHorizon last observed it.
func (s *Service) unitHealth() []health.Unit {
	rows := make([]health.Unit, 0, len(s.units))
	for _, unit := range s.units {
		st := unit.Status()
		rows = append(rows, health.Unit{
			Name:         st.Name,
			LoadState:    st.LoadState,
			ActiveState:  st.ActiveState,
			SubState:     st.SubState,
			Result:       st.Result,
			Starts:       st.Starts,
			Restarts:     st.Restarts,
			Readable:     st.Readable,
			Broken:       st.Broken,
			BrokenReason: st.BrokenReason,
			Note:         st.Note,
			LastError:    st.LastError,
			ObservedAt:   st.ObservedAt,
		})
	}
	return rows
}

// externalWorkerHealth reads the heartbeat of every external pipeline of the supervised application. The
// reads share one deadline, as the backlog reads do, so a Redis that stops answering does not hold a report.
func (s *Service) externalWorkerHealth(app *config.Application) []health.ExternalWorker {
	if app == nil || s.client == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), backlogReadTimeout)
	defer cancel()
	var rows []health.ExternalWorker
	for _, pipeline := range app.Pipelines {
		if !pipeline.External {
			continue
		}
		at, found, err := s.client.WorkerHeartbeat(ctx, pipeline.Name)
		rows = append(rows, externalWorkerRow(app.ID, pipeline.Name, at, found, err, time.Now()))
	}
	// A supervised external process is observed through its heartbeat too, when it names one. It is
	// read the same way, and its row says which process it is.
	for _, proc := range app.Processes {
		if proc.Heartbeat == "" {
			continue
		}
		at, found, err := s.client.WorkerHeartbeat(ctx, proc.Heartbeat)
		row := externalWorkerRow(app.ID, "", at, found, err, time.Now())
		row.Process = proc.Name
		rows = append(rows, row)
	}
	return rows
}

// externalWorkerRow is one external worker's report row. A heartbeat older than health.HeartbeatStale, or
// none at all, is not alive; a read that failed says why and is not alive either.
func externalWorkerRow(application, pipeline string, at time.Time, found bool, err error, now time.Time) health.ExternalWorker {
	row := health.ExternalWorker{Application: application, Pipeline: pipeline}
	if err != nil {
		row.LastError = errtext.Clip(err.Error())
		return row
	}
	if !found {
		return row
	}
	row.LastHeartbeatAt = unixSeconds(at)
	row.Alive = now.Sub(at) <= health.HeartbeatStale
	return row
}

// backlogReadTimeout bounds the reads of every pipeline's dead-letter backlog in one report. A
// report is built on every scrape and on other endpoints, so a Redis that stops answering must not
// hold them; the fields that could not be read are left out, and nothing else records the failure.
const backlogReadTimeout = time.Second

// healthWorker is one worker as the health report publishes it. The exit reason is a sentence
// from the runtime or from PHP's own output, so it is bounded where it is kept: the record's full
// reason still reaches the log, but a payload a person reads carries at most errtext.Limit runes
// (docs/adr/0014).
func healthWorker(worker process.Record) health.Worker {
	return health.Worker{
		UUID:           worker.UUID,
		Queue:          worker.Queue,
		PID:            worker.PID,
		State:          string(worker.State),
		Restarts:       worker.RestartCount,
		CrashLooping:   worker.CrashLooping,
		LastExitCode:   worker.LastExitCode,
		LastExitReason: errtext.Clip(worker.LastExitReason),
		Adopted:        worker.Adopted,
	}
}
