package api

import (
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gohorizon/gohorizon/internal/health"
)

// prometheusContentType is the exposition format's own media type. A bare text/plain is
// accepted too, but announcing the version lets a scraper pick the right parser.
const prometheusContentType = "text/plain; version=0.0.4; charset=utf-8"

// The metric names are part of the contract an alerting rule or a panel is written
// against, so they are fixed and renamed only as a breaking change.
const (
	metricUp = "gohorizon_up"
	// metricProcessStart is the process's own start. Every lock sample below is put back in the
	// startup window by the next launch, so an instance that loses ownership, drains, exits and is
	// started again leaves nothing for a hold to catch; this instant survives that, and its age is
	// the current run's uptime. Restarts are counted from the recorded total below rather than from
	// this sample's changes, because a life shorter than the scrape interval never exposes it
	// (docs/adr/0014).
	metricProcessStart = "gohorizon_process_start_time_seconds"
	// metricSupervisorStarts is the launch count the supervisor records in Redis before it attempts
	// the lock, so it counts a launch that never owns the pool and a burst of lives that no scrape
	// saw. It is a counter across restarts, not since this process started (docs/adr/0014).
	metricSupervisorStarts = "gohorizon_supervisor_starts_total"
	metricLockHeld         = "gohorizon_lock_held"
	// metricLockLastConfirmed dates the last proof of ownership, for an operator reading a scrape
	// rather than for a rule: no shipped rule reads it, because the instance that loses the lock
	// exits and the next launch dates its own acquisition instead. The page is written on the
	// streak below and, once the fence has fired, on the recorded loss; the age of this instant is
	// the allowance left, which the runbook reads by hand (docs/runbook.md,
	// GoHorizonSupervisorLockUnconfirmed).
	metricLockLastConfirmed = "gohorizon_lock_last_confirmed_timestamp_seconds"
	metricLockUnconfirmed   = "gohorizon_lock_unconfirmed_renewals"
	// metricLockLosses and metricLockLastLoss are the durable half of a loss, recorded in Redis
	// because a lost lock ends with the instance draining and exiting: every sample above is reset
	// by the restart that follows, and a page written on the held gauge only fires when a scrape
	// happens to land in the drain (docs/adr/0004). The count is a counter, and only survives as
	// one because the restart does not reset it.
	metricLockLosses   = "gohorizon_lock_losses_total"
	metricLockLastLoss = "gohorizon_lock_last_loss_timestamp_seconds"
	// metricUnitBroken is 1 for each watched systemd unit that needs an operator, labelled by unit.
	metricUnitBroken = "gohorizon_unit_broken"
	// metricUnitRestarts is systemd's own automatic-restart counter for a watched unit. It resets when
	// the unit is reset, so it is a gauge, not a counter.
	metricUnitRestarts    = "gohorizon_unit_restarts"
	metricCapsAvailable   = "gohorizon_capabilities_available"
	metricCapsFailedReads = "gohorizon_capabilities_failed_reads"
	// metricCapsContradiction is the late version of the launch preflight: 1 when the
	// application's current answer contradicts the running configuration.
	metricCapsContradiction = "gohorizon_capabilities_contradiction"
	// metricCapsLastSuccess is when the re-read loop last got an answer, because every other
	// capabilities sample describes the last answer and a loop that stopped looks healthy.
	metricCapsLastSuccess = "gohorizon_capabilities_last_success_timestamp_seconds"
	// metricCapsReadOnlySince is when the deployment was first presented as read-only, so an
	// alert can fire on how long it has been that way instead of on a log search. It is zero
	// while the deployment is readable, and the alert compares only above zero.
	metricCapsReadOnlySince = "gohorizon_capabilities_read_only_since_timestamp_seconds"
	metricTelemetryEvents   = "gohorizon_telemetry_events_total"
	metricQueueJobs         = "gohorizon_queue_jobs"
	// metricQueuesLastSuccess is when the sampling loop last got an inspection. Every depth
	// sample describes the last answer, and one kept through a blip is dated as the sample it
	// is, so without this a loop that stopped publishes counts that look current.
	metricQueuesLastSuccess = "gohorizon_queues_last_success_timestamp_seconds"
	// metricQueueFailedSamples is the streak behind the queue sample, the counterpart of the
	// descriptor's failed_reads: it separates a kept sample from a loop that never answered.
	metricQueueFailedSamples = "gohorizon_queues_failed_samples"
	// metricQueueBacklogAge is how long the oldest waiting job has waited, which is the state a
	// small depth hides. Health publishes the instant; this is the age a rule compares.
	metricQueueBacklogAge = "gohorizon_queue_oldest_pending_age_seconds"
	metricWorkers         = "gohorizon_workers"
	// metricSupervisorDesired is the slots a supervisor was configured for. The worker gauge
	// only counts states that exist, so without this a pool running one worker short is
	// indistinguishable from a pool whose desired count is the one it has -- and an alert
	// cannot compare a count to a number that is not in the scrape.
	metricSupervisorDesired = "gohorizon_supervisor_desired"
	metricCrashLooping      = "gohorizon_crash_looping_workers"
	// The job plane's deliveries, per pipeline: handled means a handler returned nil and the
	// delivery was acknowledged; failed means it stayed pending for a retry; discarded means it
	// was acknowledged without being handled; dead-lettered means it used its attempts and was
	// copied to the dead-letter stream (docs/adr/0016). Discarded is work lost, so it has an
	// alert (docs/adr/0015); dead-lettered is work waiting for a person, and is exposed for one.
	metricJobsHandled      = "gohorizon_jobs_handled_total"
	metricJobsFailed       = "gohorizon_jobs_failed_total"
	metricJobsDiscarded    = "gohorizon_jobs_discarded_total"
	metricJobsDeadLettered = "gohorizon_jobs_dead_lettered_total"
	// The backlog is what the dead-letter stream holds now. It is a gauge because it falls when an
	// operator trims the stream, and it has no sample when Redis could not be read at the report.
	metricJobsDeadLetterBacklog = "gohorizon_jobs_dead_letter_backlog"
	// The read status is written for every pipeline, so an unreadable backlog is a 0 an alert can
	// see, not a missing sample it cannot tell from an empty stream.
	metricJobsDeadLetterBacklogReadOK = "gohorizon_jobs_dead_letter_backlog_read_ok"
	// Each route source's read loop: running says the loop is alive, last success dates its
	// heartbeat, failed reads is the streak behind a Redis outage, and pending is what the source
	// group holds unacknowledged now. Pending is absent when Redis could not be read; the read_ok
	// gauge beside it makes that failure visible instead of looking like an empty group.
	metricRouterRunning       = "gohorizon_router_running"
	metricRouterLastSuccess   = "gohorizon_router_last_success_timestamp_seconds"
	metricRouterFailedReads   = "gohorizon_router_failed_reads"
	metricRouterPending       = "gohorizon_router_pending"
	metricRouterPendingReadOK = "gohorizon_router_pending_read_ok"
	// The job streams that watched units consume. The ages are what the rules compare; read_ok is written for
	// every stream, so one that cannot be measured is a 0 instead of missing samples (docs/adr/0022).
	metricStreamJobs        = "gohorizon_stream_jobs"
	metricStreamOldestAge   = "gohorizon_stream_oldest_age_seconds"
	metricStreamReadOK      = "gohorizon_stream_read_ok"
	metricStreamLastSuccess = "gohorizon_stream_last_success_timestamp_seconds"
)

// writeStreams writes what each watched job stream held at its last reading.
func writeStreams(b *strings.Builder, streams []health.Stream, now time.Time) {
	writeFamily(b, metricStreamJobs, "gauge",
		"Jobs in each watched job stream by state: unread by any consumer, or pending (received and not acknowledged). No sample while the stream cannot be measured.")
	for _, stream := range streams {
		if stream.Depth == nil {
			continue
		}
		writeSample(b, metricStreamJobs, stream.Depth.Unread, "application", stream.Application, "pipeline", stream.Pipeline, "state", "unread")
		writeSample(b, metricStreamJobs, stream.Depth.Pending, "application", stream.Application, "pipeline", stream.Pipeline, "state", "pending")
	}
	writeFamily(b, metricStreamOldestAge, "gauge",
		"Seconds since the oldest job in each state was published to a watched job stream; no sample when there is no such job.")
	for _, stream := range streams {
		if stream.Depth == nil {
			continue
		}
		for _, oldest := range []struct {
			state string
			at    int64
		}{{"unread", stream.Depth.OldestUnreadAt}, {"pending", stream.Depth.OldestPendingAt}} {
			if oldest.at == 0 {
				continue
			}
			writeSample(b, metricStreamOldestAge, int(max(now.Unix()-oldest.at, 0)), "application", stream.Application, "pipeline", stream.Pipeline, "state", oldest.state)
		}
	}
	writeFamily(b, metricStreamReadOK, "gauge",
		"Whether each watched job stream can be measured: 0 when Redis does not answer, or when the stream or its consumer group does not exist. A 0 does not mean the stream is empty.")
	for _, stream := range streams {
		writeSample(b, metricStreamReadOK, streamReadOK(stream), "application", stream.Application, "pipeline", stream.Pipeline)
	}
	writeFamily(b, metricStreamLastSuccess, "gauge",
		"Unix seconds when each watched job stream was last measured, 0 when it never was.")
	for _, stream := range streams {
		writeSample(b, metricStreamLastSuccess, int(stream.LastSuccessAt), "application", stream.Application, "pipeline", stream.Pipeline)
	}
}

func streamReadOK(stream health.Stream) int {
	if stream.Depth == nil {
		return 0
	}
	return 1
}

// labelValueEscaper escapes a label value as the text format requires: a backslash, the
// quote that would otherwise end the value, and the line feed that would otherwise split
// the sample. HELP text is a constant here, so it cannot hold a character that needs this.
var labelValueEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// metricsExposition serves the state /api/v1/health reports in the Prometheus text
// format. There is no client library: the body is a fixed set of families, fewer lines than the
// dependency would add. Like health it is read-only and unauthenticated, and it reads no
// store, so a disabled database changes nothing here.
func metricsExposition(provider Provider) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", prometheusContentType)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, exposition(provider.Report(), time.Now()))
	}
}

// exposition renders one report as the format's families: every sample of a family
// together, each preceded by its HELP and TYPE lines. now is the scrape's instant, which is what
// turns the backlog's timestamp into the age a rule compares; it is a parameter so a test can
// read the same report at a known moment rather than one the clock happened to pick.
func exposition(report health.Report, now time.Time) string {
	var b strings.Builder

	writeFamily(&b, metricUp, "gauge",
		"1 while GoHorizon answers a scrape; a failed scrape is the absence of this sample.")
	writeSample(&b, metricUp, 1)

	// A start instant rather than an uptime: uptime rises with every scrape, so counting changes in
	// it would count scrapes, while this changes only when the process does. It is written here,
	// before the lock, because it is what a restart is seen through: the lock samples below are
	// reset to the startup window on every launch (docs/adr/0014).
	writeFamily(&b, metricProcessStart, "gauge",
		"Unix seconds when this process started, unchanged until it restarts.")
	writeSample(&b, metricProcessStart, int(report.StartedAt))

	// Beside the loss record, because it is written there: a counter a restart does not reset is the
	// only way a burst of lives shorter than the scrape interval leaves a trace a rule can read
	// (docs/adr/0014).
	writeFamily(&b, metricSupervisorStarts, "counter",
		"Supervisor launches recorded for this application, kept across restarts.")
	writeSample(&b, metricSupervisorStarts, report.Starts)

	held := 0
	if report.Lock.Held {
		held = 1
	}
	writeFamily(&b, metricLockHeld, "gauge",
		"1 when this instance holds the supervisor lock, 0 when it has lost it or cannot confirm it.")
	writeSample(&b, metricLockHeld, held)

	// Both are written before the first confirmation, as zero: the zero is the startup window
	// rather than a loss, and the unconfirmed rule reads it that way. The published instant is not
	// what any rule fires on -- a restart resets it -- but it is the age an operator subtracts from
	// now to see how much of the fence allowance is left.
	writeFamily(&b, metricLockLastConfirmed, "gauge",
		"Unix seconds when the supervisor lock was last acquired or a renewal confirmed, 0 when it never has been; for inspection, as no rule reads it (the loss rule reads gohorizon_lock_last_loss_timestamp_seconds).")
	writeSample(&b, metricLockLastConfirmed, int(report.Lock.LastConfirmedAt))
	writeFamily(&b, metricLockUnconfirmed, "gauge",
		"Consecutive lock renewals that could not confirm ownership since the last one that did.")
	writeSample(&b, metricLockUnconfirmed, report.Lock.UnconfirmedRenewals)

	// The recorded loss, not the gauge above: the last loss is a fact that survives the process,
	// and the age of the instant is what a rule fires on. Zero means no loss has ever been
	// recorded, which is the state of every deployment before its first one.
	// One sample per watched systemd unit. Broken is the state an operator must act on: a failed, missing,
	// masked or refused unit, or a crash loop. A unit stopped cleanly by an operator is not broken.
	writeFamily(&b, metricUnitBroken, "gauge",
		"1 when a systemd unit this supervisor watches is broken (failed, not installed, masked, could not be started, unreadable, in a crash loop or restarting often), 0 when it is not.")
	for _, unit := range report.Units {
		broken := 0
		if unit.Broken {
			broken = 1
		}
		writeSample(&b, metricUnitBroken, broken, "unit", unit.Name)
	}
	writeFamily(&b, metricUnitRestarts, "gauge",
		"Automatic restarts systemd reports for a watched unit (its NRestarts counter), which systemd resets.")
	for _, unit := range report.Units {
		// A unit that cannot be read has no current count, so no sample is written for it.
		if !unit.Readable {
			continue
		}
		writeSample(&b, metricUnitRestarts, unit.Restarts, "unit", unit.Name)
	}
	writeFamily(&b, metricLockLosses, "counter",
		"Ownership losses recorded for this application, kept across restarts.")
	writeSample(&b, metricLockLosses, report.Lock.LossCount)
	writeFamily(&b, metricLockLastLoss, "gauge",
		"Unix seconds of the last recorded ownership loss, 0 when none has been recorded.")
	writeSample(&b, metricLockLastLoss, int(report.Lock.LastLossAt))

	// A read-only deployment is a state to alert on, not a failed scrape: the service still
	// supervises its pool, so this is the gauge rather than the health status (docs/adr/0014).
	available := 0
	if report.Capabilities.Available {
		available = 1
	}
	writeFamily(&b, metricCapsAvailable, "gauge",
		"1 when the application's capabilities are readable, 0 when the deployment is presented as read-only.")
	writeSample(&b, metricCapsAvailable, available)

	// The re-read is debounced, so the streak is what separates a probe that does not answer from
	// an answer this service cannot read: the read-only gauge is 0 for both, this is above zero
	// only for the first.
	writeFamily(&b, metricCapsFailedReads, "gauge",
		"Consecutive failed capabilities re-reads since the last one that answered.")
	writeSample(&b, metricCapsFailedReads, report.Capabilities.FailedReads)

	// The launch preflight only runs once. A contradiction found by a later re-read is the same
	// state, so it gets the same treatment: a gauge to alert on, with the sentence in health.
	contradiction := 0
	if report.Capabilities.Contradiction != "" {
		contradiction = 1
	}
	writeFamily(&b, metricCapsContradiction, "gauge",
		"1 when the application's current answer contradicts the running configuration (a retry_after under a worker timeout, a --timeout without pcntl), 0 when it does not.")
	writeSample(&b, metricCapsContradiction, contradiction)

	// A timestamp rather than an age, so an alert is `time() - this > 3 * interval` and a scrape
	// that stopped reporting is visible as the samples going stale. Zero means no read has
	// answered since start, which is its own alert.
	writeFamily(&b, metricCapsLastSuccess, "gauge",
		"Unix seconds when the capabilities re-read loop last got an answer, 0 when it never has.")
	writeSample(&b, metricCapsLastSuccess, int(report.Capabilities.LastReadAt))

	// The age of the read-only state, not of the loop: a timestamp so a rule says "read-only for
	// half an hour" without searching the log for the transition. Zero while readable, which is
	// why the shipped rule compares it only above zero (docs/adr/0014).
	writeFamily(&b, metricCapsReadOnlySince, "gauge",
		"Unix seconds when the deployment was first presented as read-only, 0 while its capabilities are readable.")
	writeSample(&b, metricCapsReadOnlySince, int(report.Capabilities.ReadOnlySince))

	// These are counters since start, so zero is a fact about the run and is always written.
	// "error" is a Redis read, ack or sink failure that was retried, not a failed job.
	writeFamily(&b, metricTelemetryEvents, "counter",
		"Telemetry outcomes since start, by result: events handled, duplicates, discarded invalid events and retried Redis failures.")
	writeSample(&b, metricTelemetryEvents, report.Telemetry.Events, "result", "event")
	writeSample(&b, metricTelemetryEvents, report.Telemetry.Duplicates, "result", "duplicate")
	writeSample(&b, metricTelemetryEvents, report.Telemetry.Invalid, "result", "invalid")
	writeSample(&b, metricTelemetryEvents, report.Telemetry.Errors, "result", "error")

	// The sample's own age, from the instant health publishes. A timestamp rather than an age,
	// so the rule is `time() - this > 2 * interval`; zero means the loop has not answered since
	// start, which the streak below is the alert for rather than an age measured from 1970.
	writeFamily(&b, metricQueuesLastSuccess, "gauge",
		"Unix seconds when the queue sampling loop last got an inspection, 0 when it never has.")
	writeSample(&b, metricQueuesLastSuccess, int(report.Queues.SampledAt))

	// The debounce's streak: one failed inspection keeps the last sample, so this above one is
	// the difference between a sample the operator can still trust and a loop that is failing.
	writeFamily(&b, metricQueueFailedSamples, "gauge",
		"Consecutive failed queue inspections since the last one that answered.")
	writeSample(&b, metricQueueFailedSamples, report.Queues.FailedSamples)

	// A depth the driver could not report has no sample: writing it as 0 would claim the
	// queue is empty when nobody knows.
	writeFamily(&b, metricQueueJobs, "gauge",
		"Jobs waiting in each queue by state, from the last inspection.")
	for _, depth := range sortedDepths(report.Queues.Depths) {
		if depth.Pending != nil {
			writeSample(&b, metricQueueJobs, *depth.Pending, "queue", depth.Queue, "state", "pending")
		}
		if depth.Reserved != nil {
			writeSample(&b, metricQueueJobs, *depth.Reserved, "queue", depth.Queue, "state", "reserved")
		}
		if depth.Delayed != nil {
			writeSample(&b, metricQueueJobs, *depth.Delayed, "queue", depth.Queue, "state", "delayed")
		}
	}

	// The backlog's age, not its depth: three jobs can be stalled for a day, and the unix instant
	// health publishes needs arithmetic before a rule can use it. Only a queue whose driver
	// reported the instant gets a sample, and an instant from this host's future is written as
	// zero rather than as a negative age.
	writeFamily(&b, metricQueueBacklogAge, "gauge",
		"Seconds the oldest waiting job has been waiting, per queue; no sample when the driver could not report it.")
	for _, depth := range sortedDepths(report.Queues.Depths) {
		if depth.OldestPendingAt == nil {
			continue
		}
		age := max(now.Unix()-*depth.OldestPendingAt, 0)
		writeSample(&b, metricQueueBacklogAge, int(age), "queue", depth.Queue)
	}

	// Written for every supervisor, before its workers: a pool with no workers at all has no
	// sample in the family below, and the shortfall rule reads this one to say so.
	writeFamily(&b, metricSupervisorDesired, "gauge",
		"Worker slots the supervisor was configured for, per supervisor.")
	for _, supervisor := range report.Supervisors {
		writeSample(&b, metricSupervisorDesired, supervisor.Desired, "supervisor", supervisor.ID)
	}

	writeFamily(&b, metricWorkers, "gauge", "Workers a supervisor has in each state.")
	for _, supervisor := range report.Supervisors {
		counts := make(map[string]int, len(supervisor.Workers))
		for _, worker := range supervisor.Workers {
			counts[worker.State]++
		}
		for _, state := range slices.Sorted(maps.Keys(counts)) {
			writeSample(&b, metricWorkers, counts[state], "supervisor", supervisor.ID, "state", state)
		}
	}

	// One sample per configured pipeline, zero included: a rules file compares the count, and
	// a pipeline that has not run is a zero rather than a missing series. Handled and discarded
	// are lifetime counters read from their records in Redis, so a restart before the next scrape
	// still moves them; failed is since this process started, which the help line of each family
	// says and the health report repeats per pipeline (docs/adr/0015).
	pipelines := sortedPipelines(report.Jobs)
	writeFamily(&b, metricJobsHandled, "counter",
		"Native jobs a handler completed and this runner acknowledged, per pipeline, since its record was created.")
	for _, pipeline := range pipelines {
		writeSample(&b, metricJobsHandled, pipeline.Handled.Total, "application", pipeline.Application, "pipeline", pipeline.Pipeline)
	}
	writeFamily(&b, metricJobsFailed, "counter",
		"Native jobs whose handler failed and whose delivery stayed pending for a retry, per pipeline, since this process started.")
	for _, pipeline := range pipelines {
		writeSample(&b, metricJobsFailed, pipeline.Failed.Total, "application", pipeline.Application, "pipeline", pipeline.Pipeline)
	}
	writeFamily(&b, metricJobsDiscarded, "counter",
		"Native jobs acknowledged without being handled because a redelivery could not fix them (a malformed envelope, another pipeline's job, an unregistered handler), per pipeline, since the record was created.")
	for _, pipeline := range pipelines {
		writeSample(&b, metricJobsDiscarded, pipeline.Discarded.Total, "application", pipeline.Application, "pipeline", pipeline.Pipeline)
	}
	writeFamily(&b, metricJobsDeadLettered, "counter",
		"Native jobs that used their max_attempts and were moved to the dead-letter stream, per pipeline, since the stream was created. They wait there for a person; they are not lost.")
	for _, pipeline := range pipelines {
		writeSample(&b, metricJobsDeadLettered, pipeline.DeadLettered.Total, "application", pipeline.Application, "pipeline", pipeline.Pipeline)
	}
	// A watched stream has no runner here, so it is never also a row above: validation refuses that. Its
	// dead letters join these two families because the rules about them are the same; whether they could be
	// read is the stream's own read_ok, so one fault raises one alert.
	streams := sortedStreams(report.Streams)
	for _, stream := range streams {
		if stream.Depth != nil {
			writeSample(&b, metricJobsDeadLettered, stream.Depth.DeadLettered, "application", stream.Application, "pipeline", stream.Pipeline)
		}
	}
	writeFamily(&b, metricJobsDeadLetterBacklog, "gauge",
		"Native jobs waiting in the dead-letter stream now, per pipeline. It falls when the stream is trimmed. No sample means Redis could not be read at the scrape.")
	for _, pipeline := range pipelines {
		if pipeline.DeadLetterBacklog != nil {
			writeSample(&b, metricJobsDeadLetterBacklog, pipeline.DeadLetterBacklog.Total, "application", pipeline.Application, "pipeline", pipeline.Pipeline)
		}
	}
	for _, stream := range streams {
		if stream.Depth != nil {
			writeSample(&b, metricJobsDeadLetterBacklog, stream.Depth.DeadLetters, "application", stream.Application, "pipeline", stream.Pipeline)
		}
	}
	writeFamily(&b, metricJobsDeadLetterBacklogReadOK, "gauge",
		"Whether the dead-letter backlog could be read at the scrape, per pipeline: 1 when it was, 0 when Redis did not answer. A 0 means the backlog gauge is stale or absent, not that the stream is empty.")
	for _, pipeline := range pipelines {
		ok := 0
		if pipeline.DeadLetterBacklog != nil {
			ok = 1
		}
		writeSample(&b, metricJobsDeadLetterBacklogReadOK, ok, "application", pipeline.Application, "pipeline", pipeline.Pipeline)
	}

	writeStreams(&b, streams, now)

	// One row per route source, in name order: a stopped loop is a zero on the running gauge, its
	// last success goes stale, and a pending count that is absent is a failed read rather than an
	// empty group.
	routers := sortedRouters(report.Routers)
	writeFamily(&b, metricRouterRunning, "gauge",
		"1 when the route source's read loop is running, 0 when it has stopped or failed to start.")
	for _, router := range routers {
		running := 0
		if router.Running {
			running = 1
		}
		writeSample(&b, metricRouterRunning, running, "application", router.Application, "pipeline", router.Pipeline)
	}
	writeFamily(&b, metricRouterLastSuccess, "gauge",
		"Unix seconds when the route source's read loop last read successfully, 0 when it never has.")
	for _, router := range routers {
		writeSample(&b, metricRouterLastSuccess, int(router.LastSuccessAt), "application", router.Application, "pipeline", router.Pipeline)
	}
	writeFamily(&b, metricRouterFailedReads, "gauge",
		"Consecutive failed reads or claims of the route source since the last one that succeeded.")
	for _, router := range routers {
		writeSample(&b, metricRouterFailedReads, router.FailedReads, "application", router.Application, "pipeline", router.Pipeline)
	}
	writeFamily(&b, metricRouterPending, "gauge",
		"Entries in the route source's consumer group that were read and not acknowledged now. No sample means Redis could not be read at the scrape.")
	for _, router := range routers {
		if router.Pending != nil {
			writeSample(&b, metricRouterPending, router.Pending.Total, "application", router.Application, "pipeline", router.Pipeline)
		}
	}
	writeFamily(&b, metricRouterPendingReadOK, "gauge",
		"Whether the route source's pending count could be read at the scrape: 1 when it was, 0 when Redis did not answer.")
	for _, router := range routers {
		ok := 0
		if router.Pending != nil {
			ok = 1
		}
		writeSample(&b, metricRouterPendingReadOK, ok, "application", router.Application, "pipeline", router.Pipeline)
	}

	// Every supervisor gets a sample: an alert on this gauge needs a zero to compare, and
	// the count is known whether or not anyone is crash looping.
	writeFamily(&b, metricCrashLooping, "gauge",
		"Workers currently crash looping, per supervisor.")
	for _, supervisor := range report.Supervisors {
		crashLooping := 0
		for _, worker := range supervisor.Workers {
			if worker.CrashLooping {
				crashLooping++
			}
		}
		writeSample(&b, metricCrashLooping, crashLooping, "supervisor", supervisor.ID)
	}

	return b.String()
}

// sortedPipelines orders the pipelines by application and name, so two scrapes of the same state are the same
// bytes whatever order the configuration lists them in.
func sortedPipelines(pipelines []health.JobPipeline) []health.JobPipeline {
	ordered := slices.Clone(pipelines)
	slices.SortFunc(ordered, func(a, b health.JobPipeline) int {
		if c := strings.Compare(a.Application, b.Application); c != 0 {
			return c
		}
		return strings.Compare(a.Pipeline, b.Pipeline)
	})
	return ordered
}

// sortedRouters orders the route sources by application and pipeline, so two scrapes of the same
// state are the same bytes whatever order the configuration lists them in.
func sortedRouters(routers []health.Router) []health.Router {
	ordered := slices.Clone(routers)
	slices.SortFunc(ordered, func(a, b health.Router) int {
		if c := strings.Compare(a.Application, b.Application); c != 0 {
			return c
		}
		return strings.Compare(a.Pipeline, b.Pipeline)
	})
	return ordered
}

// sortedStreams orders the watched streams by pipeline, for the same reason as sortedRouters. They all belong
// to the supervised application.
func sortedStreams(streams []health.Stream) []health.Stream {
	ordered := slices.Clone(streams)
	slices.SortFunc(ordered, func(a, b health.Stream) int { return strings.Compare(a.Pipeline, b.Pipeline) })
	return ordered
}

// sortedDepths orders the queues by name, so two scrapes of the same state are the same
// bytes whatever order the inspection command printed.
func sortedDepths(depths []health.QueueDepth) []health.QueueDepth {
	ordered := slices.Clone(depths)
	slices.SortFunc(ordered, func(a, b health.QueueDepth) int { return strings.Compare(a.Queue, b.Queue) })
	return ordered
}

func writeFamily(b *strings.Builder, name, kind, help string) {
	b.WriteString("# HELP " + name + " " + help + "\n")
	b.WriteString("# TYPE " + name + " " + kind + "\n")
}

// writeSample writes one sample. labels are alternating name and value pairs, in the order
// the family documents them.
func writeSample(b *strings.Builder, name string, value int, labels ...string) {
	b.WriteString(name)
	if len(labels) > 0 {
		b.WriteString("{")
		for i := 0; i+1 < len(labels); i += 2 {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(labels[i])
			b.WriteString(`="`)
			b.WriteString(labelValueEscaper.Replace(labels[i+1]))
			b.WriteString(`"`)
		}
		b.WriteString("}")
	}
	b.WriteString(" ")
	b.WriteString(strconv.Itoa(value))
	b.WriteString("\n")
}
