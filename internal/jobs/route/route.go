// Package route moves envelopes from one pipeline's job stream to the stream of the worker that handles them.
//
// A producer (Laravel) publishes every job to a source pipeline. The router reads that stream as one consumer group,
// and for each envelope copies the entry to the stream named by the envelope's handler. The copy is made before the
// source entry is acknowledged, so a crash in between delivers the job twice rather than not at all. Workers must
// therefore treat idempotency_key as the deduplication key.
//
// An entry the router cannot route is dead-lettered on the source pipeline, where it can be inspected and requeued.
// An entry whose copy fails is left pending, so it is retried on the next claim.
package route

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	jobstore "github.com/gohorizon/gohorizon/internal/jobs"
	"github.com/gohorizon/gohorizon/internal/redis"
	"github.com/gohorizon/gohorizon/pkg/jobs"
)

// Streams is the part of the Redis job layer the router uses. *redis.Client satisfies it.
type Streams interface {
	EnsureJobsGroup(ctx context.Context, pipeline, group string) error
	ReadJobsGroup(ctx context.Context, pipeline, group, consumer, id string, count int64, block time.Duration) ([]redis.StreamMessage, error)
	ClaimJobsGroup(ctx context.Context, pipeline, group, consumer string, minIdle time.Duration, count int64) ([]redis.StreamMessage, error)
	PendingJobs(ctx context.Context, pipeline, group string) (int, error)
	AckJobs(ctx context.Context, pipeline, group, outcome string, results ...redis.JobResult) (int, error)
	DeadLetterJob(ctx context.Context, pipeline, group string, result redis.JobResult, maxAttempts int, reason, category, payload string) (bool, error)
	EnqueueJob(ctx context.Context, pipeline, payload string) (string, error)
	HandledJobs(ctx context.Context, pipeline string) (int, error)
	DiscardedJobs(ctx context.Context, pipeline string) (int, error)
	DeadLetteredJobs(ctx context.Context, pipeline string) (int, error)
	jobstore.DeadStream
}

// Defaults for a router's options: one read claims at most 64 entries and blocks for 2 s, an
// entry may stay pending for 30 s before it is claimed again, and a route step in flight at stop
// has 5 s to finish.
const (
	DefaultBatch         = 64
	DefaultBlock         = 2 * time.Second
	DefaultClaimIdle     = 30 * time.Second
	DefaultShutdownGrace = 5 * time.Second
)

// Spec describes one router. Routes maps a handler name to the pipeline whose stream runs that handler.
// ShutdownGrace bounds one route step (copy or dead-letter and its acknowledgement) once it has
// started, so a stop lets an in-flight entry finish without waiting forever.
type Spec struct {
	Application   string
	Source        string
	Group         string
	Consumer      string
	Routes        map[string]string
	Batch         int64
	Block         time.Duration
	ClaimIdle     time.Duration
	ShutdownGrace time.Duration
	Logger        *slog.Logger
}

// Stats is how the router's read loop is doing now and since it started.
// FailedReads counts consecutive failed reads or claims: a successful read resets it. LastError
// holds the latest read or start failure, cleared by the next successful read.
type Stats struct {
	Running     bool
	LastSuccess time.Time
	FailedReads int
	LastError   string
}

// Router copies envelopes from its source stream to the streams their handlers read.
type Router struct {
	streams Streams
	spec    Spec

	mu    sync.Mutex
	stats Stats
}

// Application is the application that owns the source pipeline, so operators act only on the
// stream in the application they named.
func (r *Router) Application() string { return r.spec.Application }

// Pipeline is the route's source pipeline: the stream this router reads and dead-letters.
func (r *Router) Pipeline() string { return r.spec.Source }

// New checks the spec and returns a router that is not yet running.
func New(streams Streams, spec Spec) (*Router, error) {
	switch {
	case streams == nil:
		return nil, errors.New("router requires a stream")
	case spec.Application == "":
		return nil, errors.New("router requires an application")
	case spec.Source == "":
		return nil, errors.New("router requires a source pipeline")
	case spec.Group == "":
		return nil, errors.New("router requires a consumer group")
	case spec.Consumer == "":
		return nil, errors.New("router requires a consumer name")
	case len(spec.Routes) == 0:
		return nil, errors.New("router requires at least one route")
	}
	for handler, target := range spec.Routes {
		if handler == "" || target == "" {
			return nil, errors.New("router has a route without a handler or target pipeline")
		}
		if target == spec.Source {
			return nil, fmt.Errorf("route %q copies into its own source pipeline %q, which would loop", handler, target)
		}
	}
	if spec.Batch <= 0 {
		spec.Batch = DefaultBatch
	}
	if spec.Block <= 0 {
		spec.Block = DefaultBlock
	}
	if spec.ClaimIdle <= 0 {
		spec.ClaimIdle = DefaultClaimIdle
	}
	if spec.ShutdownGrace <= 0 {
		spec.ShutdownGrace = DefaultShutdownGrace
	}
	if spec.Logger == nil {
		spec.Logger = slog.Default()
	}
	return &Router{streams: streams, spec: spec}, nil
}

// Run reads the source stream until ctx is done. A failed read is logged and retried after a pause, so a Redis
// outage does not stop the loop for good.
func (r *Router) Run(ctx context.Context) error {
	if err := r.streams.EnsureJobsGroup(ctx, r.spec.Source, r.spec.Group); err != nil {
		r.noteError(err)
		return fmt.Errorf("router for %q: %w", r.spec.Source, err)
	}
	r.noteRunning(true)
	defer r.noteRunning(false)
	for ctx.Err() == nil {
		messages, err := r.streams.ReadJobsGroup(ctx, r.spec.Source, r.spec.Group, r.spec.Consumer, ">", r.spec.Batch, r.spec.Block)
		if err != nil {
			r.noteFailure(err)
			r.spec.Logger.Warn("router read failed", "source", r.spec.Source, "error", err)
			if !wait(ctx, time.Second) {
				break
			}
			continue
		}
		r.noteSuccess(time.Now())
		if len(messages) == 0 {
			messages, err = r.streams.ClaimJobsGroup(ctx, r.spec.Source, r.spec.Group, r.spec.Consumer, r.spec.ClaimIdle, r.spec.Batch)
			if err != nil {
				r.noteFailure(err)
				r.spec.Logger.Warn("router claim failed", "source", r.spec.Source, "error", err)
			} else {
				r.noteSuccess(time.Now())
			}
		}
		// A stop does not start another entry: the entries left in the batch stay pending.
		for _, message := range messages {
			if ctx.Err() != nil {
				break
			}
			r.route(ctx, message)
		}
	}
	return nil
}

// Stats returns a snapshot of the router's read loop.
func (r *Router) Stats() Stats {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stats
}

// PendingJobs reports how many entries of the source stream are pending for the router's group now.
func (r *Router) PendingJobs(ctx context.Context) (int, error) {
	return r.streams.PendingJobs(ctx, r.spec.Source, r.spec.Group)
}

func (r *Router) noteRunning(running bool) {
	r.mu.Lock()
	r.stats.Running = running
	r.mu.Unlock()
}

func (r *Router) noteSuccess(at time.Time) {
	r.mu.Lock()
	r.stats.LastSuccess = at
	r.stats.FailedReads = 0
	r.stats.LastError = ""
	r.mu.Unlock()
}

func (r *Router) noteError(err error) {
	r.mu.Lock()
	r.stats.LastError = err.Error()
	r.mu.Unlock()
}

func (r *Router) noteFailure(err error) {
	r.mu.Lock()
	r.stats.FailedReads++
	r.stats.LastError = err.Error()
	r.mu.Unlock()
}

// route moves one entry. It returns nothing: the outcome is either an acknowledgement with a routed
// result, a dead-letter with its result, or a pending entry that the next claim retries, and each of
// those is logged or counted where it happens. The step runs on its own context with the shutdown
// grace as its deadline, detached from the loop's cancellation: an entry already started when the
// service stops gets the grace to finish its copy and acknowledgement, and no more.
func (r *Router) route(ctx context.Context, message redis.StreamMessage) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.spec.ShutdownGrace)
	defer cancel()
	result := redis.JobResult{EntryID: message.ID}
	payload, ok := message.Fields["payload"]
	if !ok {
		r.deadLetter(ctx, result, "", "entry has no payload field")
		return
	}
	envelope, err := jobs.Decode([]byte(payload))
	if err != nil {
		r.deadLetter(ctx, result, payload, fmt.Sprintf("envelope does not decode: %v", err))
		return
	}
	result.JobID = envelope.JobID
	result.IdempotencyKey = envelope.IdempotencyKey
	if err := envelope.Validate(); err != nil {
		r.deadLetter(ctx, result, payload, fmt.Sprintf("envelope is invalid: %v", err))
		return
	}
	if envelope.Application != r.spec.Application {
		r.deadLetter(ctx, result, payload, fmt.Sprintf("envelope is for application %q, not %q", envelope.Application, r.spec.Application))
		return
	}
	target, ok := r.spec.Routes[envelope.Handler]
	if !ok {
		r.deadLetter(ctx, result, payload, fmt.Sprintf("no route for handler %q", envelope.Handler))
		return
	}

	if _, err := r.streams.EnqueueJob(ctx, target, payload); err != nil {
		r.spec.Logger.Warn("router copy failed; entry stays pending", "source", r.spec.Source, "target", target, "job_id", envelope.JobID, "error", err)
		return
	}
	if _, err := r.streams.AckJobs(ctx, r.spec.Source, r.spec.Group, redis.ResultRouted, result); err != nil {
		r.spec.Logger.Warn("router acknowledge failed; the job may be copied twice", "source", r.spec.Source, "job_id", envelope.JobID, "error", err)
	}
}

// DeadLetterBacklog reads how many entries wait in the source pipeline's dead-letter stream now.
func (r *Router) DeadLetterBacklog(ctx context.Context) (int, error) {
	return jobstore.DeadLetterBacklog(ctx, r.streams, r.spec.Source)
}

// HandledJobs reads the source pipeline's lifetime count of copied entries the router acknowledged.
func (r *Router) HandledJobs(ctx context.Context) (int, error) {
	return r.streams.HandledJobs(ctx, r.spec.Source)
}

// DiscardedJobs reads the source pipeline's lifetime discarded count.
func (r *Router) DiscardedJobs(ctx context.Context) (int, error) {
	return r.streams.DiscardedJobs(ctx, r.spec.Source)
}

// DeadLetteredJobs reads the source pipeline's lifetime count of entries the router dead-lettered.
func (r *Router) DeadLetteredJobs(ctx context.Context) (int, error) {
	return r.streams.DeadLetteredJobs(ctx, r.spec.Source)
}

// ListDeadJobs reads one page of the source pipeline's dead-letter stream, newest first.
func (r *Router) ListDeadJobs(ctx context.Context, before string, limit int) (jobstore.DeadJobsPage, error) {
	return jobstore.ListDeadJobs(ctx, r.streams, r.spec.Source, before, limit)
}

// RequeueDeadJob moves one dead-lettered entry back to the source pipeline so the router routes it
// again. It is refused when a redelivery would be dead-lettered again: a payload that does not
// decode, another application's envelope, or a handler this router has no route for.
func (r *Router) RequeueDeadJob(ctx context.Context, id string) (requeued, sourceID string, err error) {
	return jobstore.RequeueDeadJob(ctx, r.streams, r.spec.Source, id, r.refuseUnroutable)
}

// refuseUnroutable applies the router's routing checks to a dead-lettered payload, so a requeue is
// refused for what the router would dead-letter again.
func (r *Router) refuseUnroutable(payload string) error {
	envelope, err := jobs.Decode([]byte(payload))
	if err != nil {
		return fmt.Errorf("%w: %v", jobstore.ErrDeadJobRefused, err)
	}
	if err := envelope.Validate(); err != nil {
		return fmt.Errorf("%w: envelope is invalid: %v", jobstore.ErrDeadJobRefused, err)
	}
	if envelope.Application != r.spec.Application {
		return fmt.Errorf("%w: envelope belongs to application %s", jobstore.ErrDeadJobRefused, envelope.Application)
	}
	if _, ok := r.spec.Routes[envelope.Handler]; !ok {
		return fmt.Errorf("%w: no route is configured for handler %q", jobstore.ErrDeadJobRefused, envelope.Handler)
	}
	return nil
}

// PurgeDeadJob removes one dead-lettered entry from the source pipeline's dead-letter stream.
func (r *Router) PurgeDeadJob(ctx context.Context, id string) error {
	return jobstore.PurgeDeadJob(ctx, r.streams, r.spec.Source, id)
}

// deadLetter parks an entry the router cannot route. One delivery is the attempt limit, because the router never
// retries an entry it could not route: waiting would not make a missing route appear.
func (r *Router) deadLetter(ctx context.Context, result redis.JobResult, payload, reason string) {
	moved, err := r.streams.DeadLetterJob(ctx, r.spec.Source, r.spec.Group, result, 1, reason, unroutableCategory, payload)
	if err != nil {
		r.spec.Logger.Warn("router could not dead-letter an entry; it stays pending", "source", r.spec.Source, "entry", result.EntryID, "reason", reason, "error", err)
		return
	}
	if moved {
		r.spec.Logger.Warn("router dead-lettered an entry", "source", r.spec.Source, "entry", result.EntryID, "reason", reason)
	}
}

// unroutableCategory is the dead-letter category of every entry the router parks.
const unroutableCategory = "unroutable"

func wait(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
