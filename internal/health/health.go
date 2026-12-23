package health

import (
	"time"

	"github.com/gohorizon/gohorizon/internal/adapter"
)

// Report is the /api/v1/health payload and the single source of truth for whether
// GoHorizon is doing its job.
type Report struct {
	Status      string `json:"status"`
	Version     string `json:"version"`
	Application string `json:"application,omitempty"`
	Environment string `json:"environment,omitempty"`
	// InstanceID identifies this install across restarts: a random UUID kept beside its storage. It is
	// absent when the install has no storage path to keep it in.
	InstanceID    string `json:"instance_id,omitempty"`
	UptimeSeconds int64  `json:"uptime_seconds"`
	// StartedAt is when this process started, in unix seconds: the instant the uptime above is
	// measured from. Uptime is a number that rises with every read, so it cannot say that the
	// process changed; this can, and /metrics exports it as the sample a restart is counted from
	// (docs/adr/0014).
	StartedAt int64 `json:"started_at,omitempty"`
	// Starts is how many launches this application's supervisor has recorded, kept in Redis beside
	// the loss record so it survives the restart it counts. A life that begins and ends between two
	// scrapes never exposes a start instant, so this is the count a restart loop is read from; 0 is a
	// launch that could not record itself (docs/adr/0014).
	Starts       int          `json:"starts,omitempty"`
	Lock         Lock         `json:"lock"`
	Telemetry    Telemetry    `json:"telemetry"`
	Queues       Queues       `json:"queues"`
	Capabilities Capabilities `json:"capabilities"`
	Supervisors  []Supervisor `json:"supervisors"`
	// Jobs are the native pipelines' delivery counters, each printed with the window it
	// covers. They are body-only for the same reason telemetry is: work dropped by the job
	// plane is a state to look at, not a failed health check, and /metrics is where a rule
	// reads it (docs/adr/0015).
	Jobs []JobPipeline `json:"jobs,omitempty"`
	// Routers are the route sources' read loops, each with whether it is running, when it last
	// read successfully, how many consecutive reads failed, and the pending entries in its source
	// group now. They are body-only like jobs: a route source that stopped is a state to act on,
	// not a failed health check (docs/adr/0004).
	Routers []Router `json:"routers,omitempty"`
	// ExternalWorkers are the workers of this application's external pipelines, which GoHorizon does not
	// start or stop. Each shows whether its heartbeat is fresh, so a worker that stopped is a state to act
	// on, not a failed health check: body-only like routers.
	ExternalWorkers []ExternalWorker `json:"external_workers,omitempty"`
	// Streams are the job streams the watched units consume, as last measured. They are body-only like
	// queues: a backlog is a state to act on, not a failed health check (docs/adr/0022).
	Streams []Stream `json:"streams,omitempty"`
	// Units are the systemd services GoHorizon watches for a supervisor, as it last observed them.
	Units []Unit `json:"units,omitempty"`
}

// Stream is one job stream that watched units consume. Depth is absent when the stream could not be
// measured, and Error then says why, so an unreadable stream never looks like an empty one. LastSuccessAt
// dates the last good reading, unix seconds, 0 before the first; FailedReads counts the failures since it.
type Stream struct {
	Application   string       `json:"application"`
	Pipeline      string       `json:"pipeline"`
	Supervisors   []string     `json:"supervisors"`
	Depth         *StreamDepth `json:"depth,omitempty"`
	LastSuccessAt int64        `json:"last_success_at,omitempty"`
	FailedReads   int          `json:"failed_reads"`
	Error         string       `json:"error,omitempty"`
}

// StreamDepth is what a job stream held at one reading. Unread jobs have reached no consumer; pending ones
// have, and are not acknowledged. The instants are when the oldest of each was published, unix seconds, absent
// when there is none. DeadLetters waits in the dead-letter stream now; DeadLettered is the lifetime count.
type StreamDepth struct {
	Unread          int   `json:"unread"`
	Pending         int   `json:"pending"`
	OldestUnreadAt  int64 `json:"oldest_unread_at,omitempty"`
	OldestPendingAt int64 `json:"oldest_pending_at,omitempty"`
	DeadLetters     int   `json:"dead_letters"`
	DeadLettered    int   `json:"dead_lettered"`
}

// HeartbeatStale is how old a worker's heartbeat may be before the worker is reported not alive. A
// worker writes its heartbeat several times within this window.
const HeartbeatStale = time.Minute

// Unit is one watched systemd service. LoadState, ActiveState, SubState and Result are systemd's own
// words; Note says what GoHorizon is doing about the unit; Starts counts the starts GoHorizon made.
// ObservedAt is when the reading was taken, unix seconds.
type Unit struct {
	Name        string `json:"name"`
	LoadState   string `json:"load_state,omitempty"`
	ActiveState string `json:"active_state,omitempty"`
	SubState    string `json:"sub_state,omitempty"`
	Result      string `json:"result,omitempty"`
	Starts      int    `json:"starts"`
	Restarts    int    `json:"restarts"`
	// Readable is false when the last reading failed, so Restarts is stale.
	Readable     bool   `json:"readable"`
	Broken       bool   `json:"broken"`
	BrokenReason string `json:"broken_reason,omitempty"`
	Note         string `json:"note,omitempty"`
	LastError    string `json:"last_error,omitempty"`
	ObservedAt   int64  `json:"observed_at,omitempty"`
}

// ExternalWorker is one external pipeline's worker as the report sees it. Alive is true when the last
// heartbeat is within HeartbeatStale; LastHeartbeatAt is that instant in unix seconds, absent when no
// heartbeat is held. LastError is set when Redis could not be read, in which case Alive is false.
type ExternalWorker struct {
	Application string `json:"application"`
	// Pipeline names an external pipeline's worker; Process names a supervised external process's. One is set.
	Pipeline        string `json:"pipeline,omitempty"`
	Process         string `json:"process,omitempty"`
	Alive           bool   `json:"alive"`
	LastHeartbeatAt int64  `json:"last_heartbeat_at,omitempty"`
	LastError       string `json:"last_error,omitempty"`
}

// Router is one route source's read loop as health publishes it. Pending is the current number of
// entries in the source group that were read and not acknowledged; it is absent when Redis could not
// be read at this report. FailedReads counts consecutive failed reads or claims, reset by a
// successful read. LastSuccessAt is when the loop last read successfully, in unix seconds, 0 before
// its first success.
type Router struct {
	Application   string    `json:"application"`
	Pipeline      string    `json:"pipeline"`
	Running       bool      `json:"running"`
	LastSuccessAt int64     `json:"last_success_at,omitempty"`
	FailedReads   int       `json:"failed_reads"`
	LastError     string    `json:"last_error,omitempty"`
	Pending       *JobCount `json:"pending,omitempty"`
}

// JobCount is one count of native deliveries and the window it covers. The two are printed
// together because they no longer agree between counters: a reader who assumes they share a
// window would take a lifetime total and a per-process total for a rate. A count that stops
// moving after a restart is a lifetime one rather than a pipeline that stopped working.
type JobCount struct {
	Total  int    `json:"total"`
	Window string `json:"window"`
}

// WindowLifetime is a count read from its record in Redis: it keeps its total across a
// restart, so it is the pipeline's whole life rather than this process's.
const WindowLifetime = "lifetime"

// WindowCurrent is a count read from Redis at this report: it is neither a total nor a process
// count, and it moves down as well as up.
const WindowCurrent = "current"

// Current is a count read at this report, for a quantity that can fall.
func Current(total int) JobCount {
	return JobCount{Total: total, Window: WindowCurrent}
}

// WindowProcess is a count kept in memory: it is since this process started, and a restart
// begins it again at zero.
const WindowProcess = "process"

// Lifetime is a count read from the record that survives a restart.
func Lifetime(total int) JobCount {
	return JobCount{Total: total, Window: WindowLifetime}
}

// SinceStart is a count kept in memory since this process started.
func SinceStart(total int) JobCount {
	return JobCount{Total: total, Window: WindowProcess}
}

// JobPipeline is one pipeline's deliveries, each with its own window: Handled and Discarded
// are lifetime totals read from the records that survive a restart, while Failed is since this
// process started. A discard is a delivery acknowledged without being handled — a malformed
// envelope, another pipeline's job, or a handler this build does not register — so it is the
// count that says work was dropped rather than retried, and Handled and Discarded are kept in
// Redis because a restart before the next scrape would otherwise hide them (docs/adr/0015).
//
// DeadLetterBacklog is what is in the dead-letter stream now, not a total: it falls when an operator
// trims the stream. It is absent when Redis could not be read at this report.
type JobPipeline struct {
	// Application is the application that owns the pipeline. Pipeline names are unique only inside one.
	Application       string    `json:"application"`
	Pipeline          string    `json:"pipeline"`
	Handled           JobCount  `json:"handled"`
	Failed            JobCount  `json:"failed"`
	Discarded         JobCount  `json:"discarded"`
	DeadLettered      JobCount  `json:"dead_lettered"`
	DeadLetterBacklog *JobCount `json:"dead_letter_backlog,omitempty"`
}

// Capabilities is what the application said about itself and whether this service can act on
// it, which is the state the dashboard's controls and the administrative routes follow
// (docs/adr/0014). It is body-only: a deployment presented as read-only still supervises its
// pool, so it never degrades the report status — an alert reads this field or the gauge, never
// the health check an orchestrator would restart on.
type Capabilities struct {
	Available bool `json:"available"`
	// Schema is the version the application reported, 0 when it could not answer at all.
	Schema int `json:"schema,omitempty"`
	// FailedReads counts the consecutive re-reads that did not answer since the last one that
	// did, so a run of them is visible before the deployment is presented as read-only.
	FailedReads int    `json:"failed_reads"`
	Error       string `json:"error,omitempty"`
	// Contradiction is what the application's current answer contradicts in the running
	// configuration — a retry_after below a worker's timeout, a --timeout without pcntl — in the
	// words the launch preflight refuses with. The pool is already running, so this is published
	// and never enforced (docs/adr/0014).
	Contradiction string `json:"contradiction,omitempty"`
	// LastReadAt is when the re-read loop last got an answer, in unix seconds, 0 when it never
	// has. Every other field here describes the last answer, so a loop that stopped looks like a
	// healthy one; this is the field an alert on staleness reads (docs/adr/0014).
	LastReadAt int64 `json:"last_read_at,omitempty"`
	// ReadOnlySince is when the deployment was first presented as read-only, in unix seconds, 0
	// while it is readable. A transition stamps it and a repair clears it, so it is the age of
	// the state rather than of the loop: "how long has this been read-only" is arithmetic
	// instead of a log search, and a service that starts read-only stamps it at launch instead
	// of waiting for a change that already happened (docs/adr/0014).
	ReadOnlySince int64 `json:"read_only_since,omitempty"`
}

// CapabilityRead is one reading of the application's descriptor and the facts this service
// publishes about that reading: the answer, the error that stopped it answering when it did not,
// and the two instants the document dates itself with. The endpoint takes one from the provider
// and builds the whole document from it, so an answer and the dates printed beside it always
// describe the same read rather than two a probe happened to land between (docs/adr/0014).
type CapabilityRead struct {
	Capabilities  adapter.Capabilities
	Err           error
	LastReadAt    int64
	ReadOnlySince int64
	Contradiction string
}

type Lock struct {
	Held     bool `json:"held"`
	Degraded bool `json:"degraded"`
	// LastConfirmedAt is when this instance last acquired the ownership lock or had a renewal
	// confirmed, in unix seconds, 0 when it never has. A lock that cannot be confirmed is not
	// lost yet: the fence waits one TTL plus slack, and stopping the workers is what the
	// allowance is for. The age of this instant is that window, which is the only part of a
	// lock loss an operator can act in (docs/adr/0004).
	LastConfirmedAt int64 `json:"last_confirmed_at,omitempty"`
	// UnconfirmedRenewals counts the consecutive renewals that did not confirm ownership since
	// the last one that did. One is a Redis hiccup the next renewal usually clears; two is an
	// ownership this instance can no longer prove, with the fence allowance left to run. It is
	// the streak rather than a hold time that is alertable here, because the state ends — by
	// confirmation or by the instance stopping its workers and exiting — before any hold a rule
	// would use could elapse.
	UnconfirmedRenewals int `json:"unconfirmed_renewals"`
	// LossCount, LastLossAt and LastLossReason are the durable half of a loss. The fields above
	// describe this process, and a loss is over before the next scrape: the instance drains and
	// exits, and every sample of it is reset by the next launch. These are recorded in Redis when
	// the fence fires and read back at startup, so a single loss is still published after the
	// instance that suffered it has gone (docs/adr/0004).
	LossCount      int    `json:"loss_count"`
	LastLossAt     int64  `json:"last_loss_at,omitempty"`
	LastLossReason string `json:"last_loss_reason,omitempty"`
	LastError      string `json:"last_error,omitempty"`
}

// Telemetry is the ingestion path: counters since start plus whether it is failing
// right now. It is body-only for monitoring: a failing ingestion path neither
// degrades the report status nor affects the workers.
type Telemetry struct {
	Events     int    `json:"events"`
	Duplicates int    `json:"duplicates"`
	Invalid    int    `json:"invalid"`
	Errors     int    `json:"errors"`
	Failing    bool   `json:"failing"`
	LastError  string `json:"last_error,omitempty"`
}

// Queues is the last queue-depth sample taken through the package's inspection
// command. It is body-only: a missing or failing package leaves the report status
// alone, because a failed health check must not restart a supervisor whose workers are
// healthy (docs/adr/0001, docs/adr/0004 item 7).
//
// A count the driver cannot report is null rather than zero.
type Queues struct {
	Connection string `json:"connection,omitempty"`
	Error      string `json:"error,omitempty"`
	// SampledAt is when the depths below were read, in unix seconds, 0 when nothing has been
	// sampled. Counts are observations, and an observation needs an age: a sampling loop that
	// stopped would otherwise publish its last sample forever with nothing to tell it from a
	// current one, which is the failure Capabilities.LastReadAt exists to expose too
	// (docs/adr/0014). It dates the sample that answered, so a sample kept through a blip keeps
	// its instant rather than being redated as if it had just been read.
	SampledAt int64 `json:"sampled_at,omitempty"`
	// FailedSamples counts the consecutive samples that could not answer since the last one
	// that did, against whatever object this is: the depths kept through a blip, or the reason
	// that replaced them once the run is long enough to publish. Any sample that answers resets
	// it, so a single failure is visible without taking the queue screen down with it.
	FailedSamples int          `json:"failed_samples"`
	Depths        []QueueDepth `json:"depths"`
}

type QueueDepth struct {
	Queue    string `json:"queue"`
	Pending  *int   `json:"pending"`
	Reserved *int   `json:"reserved"`
	Delayed  *int   `json:"delayed"`
	// OldestPendingAt is the unix time the oldest waiting job was enqueued, so a stalled
	// queue is visible even when its depth looks small. nil means the driver could not
	// report it, which is not the same as zero.
	OldestPendingAt    *int64 `json:"oldest_pending_at"`
	OldestPendingError string `json:"oldest_pending_error,omitempty"`
}

type Supervisor struct {
	ID          string   `json:"id"`
	Desired     int      `json:"desired"`
	Running     int      `json:"running"`
	Stopping    int      `json:"stopping"`
	Crashed     int      `json:"crashed"`
	Adopted     int      `json:"adopted"`
	Escalations int      `json:"escalations"`
	Workers     []Worker `json:"workers"`
}

type Worker struct {
	UUID           string `json:"uuid"`
	Queue          string `json:"queue"`
	PID            int    `json:"pid"`
	State          string `json:"state"`
	Restarts       int    `json:"restarts"`
	LastExitCode   int    `json:"last_exit_code"`
	LastExitReason string `json:"last_exit_reason,omitempty"`
	Adopted        bool   `json:"adopted"`
	// CrashLooping marks a worker that keeps dying before it can do any work. The pool
	// keeps replacing it, so this is body-only and leaves the report status alone.
	CrashLooping bool `json:"crash_looping"`
}
