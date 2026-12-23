// Package redis owns every key GoHorizon writes.
//
// Key ownership (docs/adr/0003-redis-namespace.md):
//
//	gohorizon:{application}:{environment}:events              telemetry stream
//	gohorizon:{application}:{environment}:jobs:{pipeline}      native job stream (ADR 0015)
//	gohorizon:{application}:{environment}:jobs:{pipeline}:workers consumer group for it
//	gohorizon:{application}:{environment}:jobs:{pipeline}:discarded durable discard count (ADR 0015)
//	gohorizon:{application}:{environment}:jobs:{pipeline}:handled   durable handled count (ADR 0015)
//	gohorizon:{application}:{environment}:jobs:{pipeline}:dead      dead-letter stream for exhausted jobs (ADR 0016)
//	gohorizon:{application}:{environment}:jobs:{pipeline}:dead_lettered durable dead-letter count (ADR 0016, retention proposal)
//	gohorizon:{application}:{environment}:jobs:{pipeline}:results completion results stream (job-wire-contract.md §12)
//	gohorizon:{application}:{environment}:coord:lock:supervisor ownership lock
//	gohorizon:{application}:{environment}:coord:lock:supervisor:loss durable loss record
//	gohorizon:{application}:{environment}:coord:supervisor:{id} supervisor control
//	gohorizon:{application}:{environment}:metrics:*            aggregates (later)
//
// The Laravel application owns "queues:*" and "illuminate:*" with its own prefix.
// This package has no scan, no raw client access and no key builder outside these
// segments, so a GoHorizon command can never reach an application key by accident.
package redis

import (
	"fmt"
	"regexp"
)

// segmentRE keeps a name from containing ':', whitespace or a cluster hash tag, so a
// key can never escape its namespace or accidentally co-locate in a hash slot.
var segmentRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// Keys is the key builder for one application/environment.
type Keys struct {
	application string
	environment string
}

// NewKeys validates the namespace segments and returns a builder.
func NewKeys(application, environment string) (Keys, error) {
	if !segmentRE.MatchString(application) {
		return Keys{}, fmt.Errorf("application id %q must match %s", application, segmentRE)
	}
	if !segmentRE.MatchString(environment) {
		return Keys{}, fmt.Errorf("environment %q must match %s", environment, segmentRE)
	}
	return Keys{application: application, environment: environment}, nil
}

func (k Keys) Application() string { return k.application }
func (k Keys) Environment() string { return k.environment }

// Scope is the common prefix, ending with ':'.
func (k Keys) Scope() string {
	return "gohorizon:" + k.application + ":" + k.environment + ":"
}

// Events is the telemetry stream (handoff §6.3). The Laravel package builds the same
// string in src/Redis/Keys.php and both sides have a test asserting it.
func (k Keys) Events() string { return k.Scope() + "events" }

// Coordinates returns the coordination namespace prefix, ending with ':'.
func (k Keys) Coordinates() string { return k.Scope() + "coord:" }

// Jobs is the native job transport for one pipeline (ADR 0015). It is a stream of its own
// rather than part of the events stream: an event describes a job that ran, and losing one
// costs history, while a job is work that has not run yet. The application's queue keys stay
// the application's — this segment is GoHorizon's only place for work it executes itself.
func (k Keys) Jobs(pipeline string) (string, error) {
	if !segmentRE.MatchString(pipeline) {
		return "", fmt.Errorf("pipeline %q must match %s", pipeline, segmentRE)
	}
	return k.Scope() + "jobs:" + pipeline, nil
}

// JobsGroup is the consumer group that reads one pipeline, named beside the stream it
// consumes so an operator reading Redis sees which group belongs to which pipeline.
func (k Keys) JobsGroup(pipeline string) (string, error) {
	stream, err := k.Jobs(pipeline)
	if err != nil {
		return "", err
	}
	return stream + ":workers", nil
}

// JobsDiscarded is the durable count of entries one pipeline's runner acknowledged without
// handling (ADR 0015). It is a plain counter beside the stream it counts, like the lock loss
// record: the in-memory count a restart resets would hide a discard that happened before the
// next scrape, and the work it counts will never run.
func (k Keys) JobsDiscarded(pipeline string) (string, error) {
	stream, err := k.Jobs(pipeline)
	if err != nil {
		return "", err
	}
	return stream + ":discarded", nil
}

// JobsDeadLettered is the durable count of entries one pipeline has dead-lettered. It is kept
// beside the dead-letter stream, not read from it: the stream may be trimmed once an operator has
// dealt with its entries, and a count that fell with it would look to Prometheus like a counter
// reset (docs/architecture/dead-letter-retention.md §2).
func (k Keys) JobsDeadLettered(pipeline string) (string, error) {
	stream, err := k.Jobs(pipeline)
	if err != nil {
		return "", err
	}
	return stream + ":dead_lettered", nil
}

// JobsHandled is the durable count of entries one pipeline's runner acknowledged after
// handling (ADR 0015). It is the discarded count's pair: the acknowledgement and the count
// are one step, and the in-memory count a restart resets would lose a handled job that
// happened before the next scrape.
func (k Keys) JobsHandled(pipeline string) (string, error) {
	stream, err := k.Jobs(pipeline)
	if err != nil {
		return "", err
	}
	return stream + ":handled", nil
}

// SupervisorLock is the single-instance ownership lock (ADR 0004).
func (k Keys) SupervisorLock() string { return k.Coordinates() + "lock:supervisor" }

// SupervisorLockLoss is the durable record of ownership losses (ADR 0004): how many, when the last
// one was and why. It outlives the instance that suffered the loss, which is the whole point: the
// lock samples that describe a loss in flight are reset by the restart that follows it.
func (k Keys) SupervisorLockLoss() string { return k.Coordinates() + "lock:supervisor:loss" }

// SupervisorControl is the per-supervisor control key (pause/resume, desired state).
func (k Keys) SupervisorControl(supervisorID string) (string, error) {
	if !segmentRE.MatchString(supervisorID) {
		return "", fmt.Errorf("supervisor id %q must match %s", supervisorID, segmentRE)
	}
	return k.Coordinates() + "supervisor:" + supervisorID, nil
}

// JobsDead is the dead-letter stream of one pipeline (ADR 0016): an entry whose attempts reached
// its max_attempts is copied here, with its payload, before it is acknowledged. The stream is
// not trimmed, so its length is the total that was dead-lettered and needs no counter of its own.
func (k Keys) JobsDead(pipeline string) (string, error) {
	stream, err := k.Jobs(pipeline)
	if err != nil {
		return "", err
	}
	return stream + ":dead", nil
}

// JobsResults is the completion results stream of one pipeline (job-wire-contract.md §12): a result
// is appended in the same step as an acknowledgement or a dead-letter, so an entry has exactly one
// result. A producer that triggers further work on completion reads it with its own consumer group.
func (k Keys) JobsResults(pipeline string) (string, error) {
	stream, err := k.Jobs(pipeline)
	if err != nil {
		return "", err
	}
	return stream + ":results", nil
}
