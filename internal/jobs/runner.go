package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gohorizon/gohorizon/internal/redis"
	"github.com/gohorizon/gohorizon/pkg/jobs"
)

const (
	// DefaultConcurrency bounds how many handlers run at once. It is a start, not a tuning:
	// the pipeline's own limits arrive with the config surface (docs/adr/0015 item 3).
	DefaultConcurrency = 8
	// DefaultBatch is how many entries one read asks for.
	DefaultBatch = 16
	// DefaultBlock is how long an empty read waits before returning.
	DefaultBlock = 2 * time.Second
	// DefaultClaimIdle is how long an entry may stay pending before this runner takes it
	// back. It has to exceed the longest attempt the pipeline allows, or two runners would
	// work the same job at once.
	DefaultClaimIdle = 5 * time.Minute
	// DefaultShutdownGrace bounds what an in-flight handler may still do once the runner has
	// stopped reading: a job that has begun its write finishes it, and the acknowledgement
	// that follows is not dropped by the stop.
	DefaultShutdownGrace = 30 * time.Second
	// DefaultTimeoutSeconds bounds one attempt when the envelope asks for nothing else.
	DefaultTimeoutSeconds = 300
	// MaxBatchSize is the most entries one batch may hold. It is the working limit of the Talkwalker proof
	// (docs/architecture/talkwalker-batch-proof-plan.md §4.3).
	MaxBatchSize = 100
	// minBlock is the shortest read a batch pipeline asks for: XREADGROUP treats a block of zero as no limit.
	minBlock = time.Millisecond
	// ackTimeout bounds the acknowledgement write itself, which must not be the caller's
	// cancelled context: the whole point is that a finished job is not redelivered because the
	// service stopped at that instant.
	ackTimeout = 5 * time.Second
	// countTimeout bounds the reads and writes that keep the handled and discarded counts
	// across restarts. They are the acknowledgement's bound, not the caller's: a write that
	// arrives during a stop still has to land, or the restart it races would hide it.
	countTimeout = 5 * time.Second
	// minBackoff and maxBackoff pace a Redis that is not answering, as they do for the
	// telemetry consumer: retries stay in this runner and never reach the supervisors.
	minBackoff = 100 * time.Millisecond
	maxBackoff = 5 * time.Second
)

// Stream is the Redis surface a Runner needs: the delivery itself, and the count that says a
// discarded delivery will never run. *redis.Client implements it; tests supply a fake, so the
// runner's ordering is provable without a server.
type Stream interface {
	EnsureJobsGroup(ctx context.Context, pipeline, group string) error
	ReadJobsGroup(ctx context.Context, pipeline, group, consumer, id string, count int64, block time.Duration) ([]redis.StreamMessage, error)
	ClaimJobsGroup(ctx context.Context, pipeline, group, consumer string, minIdle time.Duration, count int64) ([]redis.StreamMessage, error)
	// AckJobs acknowledges entries and counts them in the same step, returning the new
	// total: a retried delivery whose first ack failed is one.
	AckJobs(ctx context.Context, pipeline, group string, ids ...string) (int, error)
	// HandledJobs is how many entries this pipeline has handled, from the record that
	// survives a restart; zero means it never has.
	HandledJobs(ctx context.Context, pipeline string) (int, error)
	// DiscardedJobs is how many entries this pipeline has discarded, from the record that
	// survives a restart; zero means it never has.
	DiscardedJobs(ctx context.Context, pipeline string) (int, error)
	// DiscardJobs acknowledges one entry it cannot route and counts it in the same step,
	// returning the new total, which a restart does not reset.
	DiscardJobs(ctx context.Context, pipeline, group, id string) (int, error)
	// DeadLetterJob copies an entry that has used its attempts to the dead-letter stream and
	// acknowledges it, in one step, reporting whether it did (docs/adr/0016).
	DeadLetterJob(ctx context.Context, pipeline, group, id string, maxAttempts int, reason, category, payload string) (bool, error)
	// DeadLetteredJobs is how many entries this pipeline has dead-lettered in total, from the
	// durable count that survives a restart and a trim; zero means it never has.
	DeadLetteredJobs(ctx context.Context, pipeline string) (int, error)
	// DeadLetterBacklog is how many entries are in this pipeline's dead-letter stream now.
	DeadLetterBacklog(ctx context.Context, pipeline string) (int, error)
	// DeadJobPayload reads one dead-lettered entry as stored: its payload, and the id it had on the
	// job stream. found is false when the entry is not in the stream.
	DeadJobPayload(ctx context.Context, pipeline, id string) (payload, sourceID string, found bool, err error)
	// RequeueDeadJob moves one dead-lettered entry back to the job stream with the payload it was
	// validated against, returning the new entry's id; moved is false when the entry is gone, and
	// redis.ErrDeadJobChanged is returned when its payload changed (docs/adr/0017).
	RequeueDeadJob(ctx context.Context, pipeline, id, payload string) (requeued string, moved bool, err error)
	// PurgeDeadJob removes one dead-lettered entry, reporting whether it was there (docs/adr/0017).
	PurgeDeadJob(ctx context.Context, pipeline, id string) (bool, error)
	// DeadJobs reads up to count dead-lettered entries, newest first, after before when it is set
	// (docs/adr/0017).
	DeadJobs(ctx context.Context, pipeline, before string, count int64) ([]redis.DeadEntry, error)
}

// Spec configures one pipeline's runner.
type Spec struct {
	Application string
	Pipeline    string
	// Group is the consumer group's name, from keys.JobsGroup.
	Group    string
	Consumer string
	// Handlers routes an envelope's handler name to its implementation. A batch pipeline takes
	// BatchHandler instead, and Handlers must be empty.
	Handlers map[string]jobs.Handler
	// BatchHandler, when set, makes this a batch pipeline: its entries are held in batches of at most
	// BatchSize and handed to it together (docs/architecture/talkwalker-batch-proof-plan.md §5.1).
	BatchHandler jobs.BatchHandler
	// BatchSize is the most entries one batch holds, from 1 to MaxBatchSize. Read and claim counts
	// follow it in a batch pipeline, and Batch is not used.
	BatchSize int
	// BatchWait is how long the oldest entry of a partial batch waits for the batch to fill. It must be
	// shorter than ClaimIdle, so an entry held for a batch is never reclaimed while it waits.
	BatchWait time.Duration

	Concurrency   int
	Batch         int64
	Block         time.Duration
	ClaimIdle     time.Duration
	ShutdownGrace time.Duration
	// TimeoutSeconds is the attempt bound for an envelope that asks for none.
	TimeoutSeconds int

	Logger *slog.Logger
}

// Stats is what this runner has observed since it started.
type Stats struct {
	// Handled counts the deliveries whose handler returned and which the acknowledgement
	// counted: a retried delivery whose first ack failed is one, not two, and the count is
	// written by the same step that acknowledges, so a crash between them cannot lose a
	// handled job and the record outlives the process.
	Handled int
	// Failed is per run: it counts the attempts whose handler failed, not the jobs.
	Failed int
	// Discarded counts the entries acknowledged without being handled, because a redelivery
	// could not fix them: a malformed envelope, another pipeline's job, or an unregistered
	// handler. It is written by the same step that acknowledges, like Handled.
	Discarded int
	// DeadLettered counts the entries moved to the dead-letter stream after their attempts reached
	// the envelope's max_attempts (docs/adr/0016). It starts from the stream's length, so like
	// Handled and Discarded it is the pipeline's lifetime total, not this run's.
	DeadLettered int
}

// Runner consumes one pipeline's stream and executes what it finds.
type Runner struct {
	streams Stream
	spec    Spec
	log     *slog.Logger

	mu    sync.Mutex
	stats Stats
}

// New validates the spec and returns a runner.
func New(streams Stream, spec Spec) (*Runner, error) {
	if streams == nil {
		return nil, errors.New("job runner requires a stream")
	}
	if spec.Pipeline == "" {
		return nil, errors.New("job runner requires a pipeline")
	}
	if spec.Group == "" {
		return nil, errors.New("job runner requires a consumer group")
	}
	if spec.Consumer == "" {
		return nil, errors.New("job runner requires a consumer name")
	}
	if spec.BatchHandler != nil {
		if len(spec.Handlers) > 0 {
			return nil, errors.New("job runner is a batch pipeline: it takes a BatchHandler, not Handlers")
		}
	} else if len(spec.Handlers) == 0 {
		return nil, errors.New("job runner requires at least one handler")
	}
	for name, handler := range spec.Handlers {
		if name == "" || handler == nil {
			return nil, fmt.Errorf("job runner has a handler without a name")
		}
	}
	if spec.Concurrency == 0 {
		spec.Concurrency = DefaultConcurrency
	}
	if spec.Concurrency < 0 {
		return nil, fmt.Errorf("job runner concurrency must be zero or positive, got %d", spec.Concurrency)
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
	if spec.TimeoutSeconds <= 0 {
		spec.TimeoutSeconds = DefaultTimeoutSeconds
	}
	if spec.BatchHandler != nil {
		if spec.BatchSize <= 0 || spec.BatchSize > MaxBatchSize {
			return nil, fmt.Errorf("job runner batch size must be from 1 to %d, got %d", MaxBatchSize, spec.BatchSize)
		}
		if spec.BatchWait <= 0 {
			return nil, errors.New("job runner batch wait must be positive")
		}
		if spec.BatchWait >= spec.ClaimIdle {
			return nil, fmt.Errorf("job runner batch wait %s must be shorter than the claim idle %s, or a held entry is reclaimed", spec.BatchWait, spec.ClaimIdle)
		}
		if attempt := time.Duration(spec.TimeoutSeconds) * time.Second; attempt >= spec.ClaimIdle {
			return nil, fmt.Errorf("job runner attempt timeout %s must be shorter than the claim idle %s, or a running batch is reclaimed", attempt, spec.ClaimIdle)
		}
	}
	if spec.Logger == nil {
		spec.Logger = slog.Default()
	}

	return &Runner{
		streams: streams,
		spec:    spec,
		log: spec.Logger.With(
			"component", "jobs",
			"pipeline", spec.Pipeline,
			"application", spec.Application,
		),
	}, nil
}

// Pipeline is the pipeline this runner consumes, so a caller publishing its counters can label
// them with the name the configuration uses.
func (r *Runner) Pipeline() string { return r.spec.Pipeline }

// Application is the application this runner's pipeline belongs to, so counters can be labelled by
// the tenant that owns them.
func (r *Runner) Application() string { return r.spec.Application }

// ClaimIdle is how long an entry may stay pending before this runner takes it back, after the
// configured value or DefaultClaimIdle.
func (r *Runner) ClaimIdle() time.Duration { return r.spec.ClaimIdle }

// DeadLetterBacklog reads how many entries wait in this pipeline's dead-letter stream now. It is
// read from Redis on each call, not kept in memory: an operator who trims the stream must be seen
// by the next read.
func (r *Runner) DeadLetterBacklog(ctx context.Context) (int, error) {
	return r.streams.DeadLetterBacklog(ctx, r.spec.Pipeline)
}

// ErrDeadJobNotFound means the dead-letter stream holds no such entry any more.
var ErrDeadJobNotFound = errors.New("dead job not found")

// ErrDeadJobChanged means the entry is still in the dead-letter stream, but its payload is not the one
// the caller read, so nothing was requeued. The operator reads it again before deciding (docs/adr/0017).
var ErrDeadJobChanged = errors.New("dead job changed since it was read")

// ErrDeadJobRefused means the entry is there but this runner would not run it, so requeueing it
// would only dead-letter or discard it again. The wrapped error says why.
var ErrDeadJobRefused = errors.New("dead job refused")

// ErrNoNativePipeline means this service runs no native job pipeline by that name.
var ErrNoNativePipeline = errors.New("no native pipeline by that name")

// NativePipeline names one native pipeline by the application that owns it. Pipeline names are only
// unique inside an application, so the pair is the identity an operator acts on.
type NativePipeline struct {
	Application string
	Pipeline    string
}

// RequeueDeadJob moves one dead-lettered entry back onto the job stream as a new entry. It returns
// the new entry's id and the id the entry had on the job stream, which the audit record names. The
// payload is decoded and checked the way the runner checks a delivery first, and is requeued exactly
// as stored (docs/adr/0017).
func (r *Runner) RequeueDeadJob(ctx context.Context, id string) (requeued, sourceID string, err error) {
	payload, sourceID, found, err := r.streams.DeadJobPayload(ctx, r.spec.Pipeline, id)
	if err != nil {
		return "", "", err
	}
	if !found {
		return "", "", ErrDeadJobNotFound
	}
	if err := r.refuseUnrunnable(payload); err != nil {
		return "", "", err
	}
	requeued, moved, err := r.streams.RequeueDeadJob(ctx, r.spec.Pipeline, id, payload)
	if errors.Is(err, redis.ErrDeadJobChanged) {
		return "", "", ErrDeadJobChanged
	}
	if err != nil {
		return "", "", err
	}
	if !moved {
		return "", "", ErrDeadJobNotFound
	}
	return requeued, sourceID, nil
}

// DeadJob is one dead-lettered entry as the dead-letter list shows it (docs/adr/0017). Category names the
// kind of failure that parked it (see FailureCategory). DeadAt is when the entry was dead-lettered, read
// from its stream id, which the stream writes at that moment.
type DeadJob struct {
	ID       string
	SourceID string
	Attempts int
	Category string
	DeadAt   time.Time
}

// DeadJobsPage is one page of a pipeline's dead-letter stream, newest first. NextBefore is the cursor
// for the page after it, empty on the last page.
type DeadJobsPage struct {
	Jobs       []DeadJob
	NextBefore string
}

const (
	// DefaultDeadJobsLimit is the page size when a caller names none.
	DefaultDeadJobsLimit = 50
	// MaxDeadJobsLimit bounds one page, which is read in one Redis call.
	MaxDeadJobsLimit = 200
)

// ListDeadJobs reads one page of the dead-letter stream, newest first, after the entry before names
// when it is set. It reads one entry more than the page holds, so a full page knows whether another
// follows without a second read.
func (r *Runner) ListDeadJobs(ctx context.Context, before string, limit int) (DeadJobsPage, error) {
	if limit < 1 || limit > MaxDeadJobsLimit {
		return DeadJobsPage{}, fmt.Errorf("dead-letter page size %d is outside 1 to %d", limit, MaxDeadJobsLimit)
	}
	entries, err := r.streams.DeadJobs(ctx, r.spec.Pipeline, before, int64(limit)+1)
	if err != nil {
		return DeadJobsPage{}, err
	}
	var page DeadJobsPage
	if len(entries) > limit {
		entries = entries[:limit]
		page.NextBefore = entries[limit-1].ID
	}
	page.Jobs = make([]DeadJob, 0, len(entries))
	for _, entry := range entries {
		page.Jobs = append(page.Jobs, DeadJob{
			ID:       entry.ID,
			SourceID: entry.SourceID,
			Attempts: entry.Attempts,
			Category: entry.Category,
			DeadAt:   deadAt(entry.ID),
		})
	}
	return page, nil
}

// deadAt is the time a stream id was written: the id leads with its milliseconds. An id it cannot read
// gives the zero time rather than failing a page that is otherwise good.
func deadAt(id string) time.Time {
	millis, _, _ := strings.Cut(id, "-")
	ms, err := strconv.ParseInt(millis, 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// PurgeDeadJob removes one dead-lettered entry, and nothing else (docs/adr/0017).
func (r *Runner) PurgeDeadJob(ctx context.Context, id string) error {
	removed, err := r.streams.PurgeDeadJob(ctx, r.spec.Pipeline, id)
	if err != nil {
		return err
	}
	if !removed {
		return ErrDeadJobNotFound
	}
	return nil
}

// refuseUnrunnable applies the checks handle applies to a delivery, so a requeue is refused for
// what the runner would discard: a payload that does not decode, another pipeline's envelope, a
// handler this build does not register, or a payload its handler refuses.
func (r *Runner) refuseUnrunnable(payload string) error {
	envelope, err := jobs.Decode([]byte(payload))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrDeadJobRefused, err)
	}
	if envelope.Application != r.spec.Application || envelope.Pipeline != r.spec.Pipeline {
		return fmt.Errorf("%w: envelope belongs to %s/%s", ErrDeadJobRefused, envelope.Application, envelope.Pipeline)
	}
	handler, ok := r.spec.Handlers[envelope.Handler]
	if !ok {
		return fmt.Errorf("%w: no handler is registered for %q", ErrDeadJobRefused, envelope.Handler)
	}
	if validator, ok := handler.(payloadValidator); ok {
		if err := validator.ValidatePayload(envelope.Payload); err != nil {
			return fmt.Errorf("%w: payload refused: %v", ErrDeadJobRefused, err)
		}
	}
	return nil
}

// Stats returns a snapshot.
func (r *Runner) Stats() Stats {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stats
}

// Run consumes the pipeline until the context is cancelled. Entries already delivered to this
// consumer are taken back before it starts reading, and an entry a handler could not finish is
// left pending rather than acknowledged: a redelivery is the retry, and the handler's unique
// key is what keeps it from counting twice.
//
// Reads and claims share one bounded pool, so a slow attempt never stops the pipeline from
// taking the next entry. A stop is graceful in one direction only: reading stops at once,
// handlers already running keep their bound (ShutdownGrace) and are acknowledged if they
// finish inside it.
func (r *Runner) Run(ctx context.Context) {
	r.loadCounts(ctx)
	r.ensureGroup(ctx)
	if r.spec.BatchHandler != nil {
		r.runBatches(ctx)
		r.log.Info("job runner stopped", "group", r.spec.Group, "handled", r.Stats().Handled)
		return
	}

	backoff := minBackoff
	var wg sync.WaitGroup
	slots := make(chan struct{}, r.spec.Concurrency)

	// A claim is work like any other: handling it here would put an attempt timeout between the
	// stop and the read loop, which is exactly what the pool exists to prevent.
	r.claimPending(ctx, &wg, slots)
	lastClaim := time.Now()

	for ctx.Err() == nil {
		if time.Since(lastClaim) >= r.spec.ClaimIdle {
			r.claimPending(ctx, &wg, slots)
			lastClaim = time.Now()
		}

		messages, err := r.streams.ReadJobsGroup(ctx, r.spec.Pipeline, r.spec.Group, r.spec.Consumer, ">", r.spec.Batch, r.spec.Block)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			r.warn("jobs runner could not read", err)
			if !wait(ctx, backoff) {
				break
			}
			backoff = grow(backoff)
			continue
		}
		backoff = minBackoff

		r.dispatch(ctx, &wg, slots, messages)
	}

	// A handler already running keeps its attempt bound, but the stop is not hostage to it:
	// whatever is still in flight when the grace expires is left unacknowledged for the next
	// claim, which is the same answer a crash gets.
	drained := make(chan struct{})
	go func() {
		wg.Wait()
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(r.spec.ShutdownGrace):
		r.log.Warn("jobs still running when the shutdown grace expired; their deliveries stay pending",
			"grace", r.spec.ShutdownGrace)
	}
	r.log.Info("job runner stopped", "group", r.spec.Group, "handled", r.Stats().Handled)
}

// dispatch hands every entry to the pool, and returns without waiting for them: the wait group
// is what the stop waits on, not the read loop.
func (r *Runner) dispatch(ctx context.Context, wg *sync.WaitGroup, slots chan struct{}, messages []redis.StreamMessage) {
	for _, message := range messages {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		wg.Add(1)
		go func(message redis.StreamMessage) {
			defer wg.Done()
			defer func() { <-slots }()
			r.handle(message)
		}(message)
	}
}

// loadCounts seeds the handled, discarded and dead-lettered counts from the records that survive
// a restart, so a discard followed by one before the next scrape is still the increase the alert
// reads, and a handled or dead-lettered job is still counted after it. They are read once, like
// the supervisor's loss record: a Redis that is not answering leaves them at zero and this launch
// reports only what it handles, discards and dead-letters itself.
func (r *Runner) loadCounts(ctx context.Context) {
	loadCtx, cancel := context.WithTimeout(ctx, countTimeout)
	defer cancel()
	count, err := r.streams.HandledJobs(loadCtx, r.spec.Pipeline)
	if err != nil {
		r.warn("jobs runner could not read its handled count", err)
	} else {
		r.count(func(s *Stats) { s.Handled = count })
	}
	count, err = r.streams.DiscardedJobs(loadCtx, r.spec.Pipeline)
	if err != nil {
		r.warn("jobs runner could not read its discarded count", err)
	} else {
		r.count(func(s *Stats) { s.Discarded = count })
	}
	count, err = r.streams.DeadLetteredJobs(loadCtx, r.spec.Pipeline)
	if err != nil {
		r.warn("jobs runner could not read its dead-lettered count", err)
	} else {
		r.count(func(s *Stats) { s.DeadLettered = count })
	}
}

// ensureGroup creates the consumer group, retrying a Redis that is not answering. A pipeline
// this service cannot read is not a reason to stop supervising PHP workers, so it only ends
// with the context.
func (r *Runner) ensureGroup(ctx context.Context) {
	backoff := minBackoff
	for {
		err := r.streams.EnsureJobsGroup(ctx, r.spec.Pipeline, r.spec.Group)
		if err == nil {
			return
		}
		if ctx.Err() != nil {
			return
		}
		r.warn("jobs runner could not create its consumer group", err)
		if !wait(ctx, backoff) {
			return
		}
		backoff = grow(backoff)
	}
}

// claimPending takes over what this consumer read and did not acknowledge, or what another
// consumer left behind for longer than the claim idle.
func (r *Runner) claimPending(ctx context.Context, wg *sync.WaitGroup, slots chan struct{}) {
	messages, err := r.streams.ClaimJobsGroup(ctx, r.spec.Pipeline, r.spec.Group, r.spec.Consumer, r.spec.ClaimIdle, r.spec.Batch)
	if err != nil {
		if ctx.Err() == nil {
			r.warn("jobs runner could not claim pending entries", err)
		}
		return
	}
	r.dispatch(ctx, wg, slots, messages)
}

// payloadValidator is implemented by a handler that can refuse its payload before it runs. A
// refusal is permanent: the same payload fails the same way on every delivery, so it is discarded
// rather than retried (docs/architecture/open-core-design.md §10.10).
type payloadValidator interface {
	ValidatePayload(payload json.RawMessage) error
}

// handle validates, routes and executes one delivery. It acknowledges exactly when the entry
// cannot be retried into a different answer — a malformed envelope, an envelope meant for
// another pipeline, a handler nobody registered, or a payload its handler refuses — and when a
// handler returned nil.
func (r *Runner) handle(message redis.StreamMessage) {
	envelope, payload, ok := r.admit(message)
	if !ok {
		return
	}

	handler, ok := r.spec.Handlers[envelope.Handler]
	if !ok {
		r.discard(message.ID, fmt.Sprintf("no handler is registered for %q", envelope.Handler))
		return
	}
	if validator, ok := handler.(payloadValidator); ok {
		if err := validator.ValidatePayload(envelope.Payload); err != nil {
			r.discard(message.ID, "payload refused: "+err.Error())
			return
		}
	}

	attemptCtx, cancel := context.WithTimeout(context.Background(), time.Duration(envelope.Timeout(r.spec.TimeoutSeconds))*time.Second)
	defer cancel()

	if err := handler.Handle(attemptCtx, envelope); err != nil {
		// Not acknowledged: the entry stays pending, the next claim delivers it again, and the
		// handler's unique key is what makes that safe (docs/adr/0015 item 2).
		r.count(func(s *Stats) { s.Failed++ })
		r.warn("job handler failed; the delivery stays pending", err)
		r.deadLetterIfExhausted(message.ID, envelope, payload, err)
		return
	}

	handled, err := r.ack(message.ID)
	if err != nil {
		return
	}
	r.recordHandled(handled)
}

// admit decodes an entry and checks it belongs to this pipeline. An entry that cannot run here is
// discarded, and admit reports false.
func (r *Runner) admit(message redis.StreamMessage) (jobs.Envelope, string, bool) {
	payload, ok := message.Fields["payload"]
	if !ok {
		r.discard(message.ID, "entry has no payload field")
		return jobs.Envelope{}, "", false
	}
	envelope, err := jobs.Decode([]byte(payload))
	if err != nil {
		r.discard(message.ID, err.Error())
		return jobs.Envelope{}, "", false
	}
	if envelope.Application != r.spec.Application || envelope.Pipeline != r.spec.Pipeline {
		r.discard(message.ID, fmt.Sprintf("envelope belongs to %s/%s", envelope.Application, envelope.Pipeline))
		return jobs.Envelope{}, "", false
	}
	return envelope, payload, true
}

// discard acknowledges an entry a redelivery cannot help and counts it, in one script: the
// acknowledgement and the count are a single step, so a crash between them cannot lose the
// discard and its redelivery cannot count it twice. A step that fails acknowledges nothing,
// so the entry stays pending and the retry is the one that counts it.
func (r *Runner) discard(id, reason string) {
	r.log.Warn("discarding a job this runner cannot route", "entry", id, "reason", reason)
	ctx, cancel := context.WithTimeout(context.Background(), countTimeout)
	defer cancel()
	count, err := r.streams.DiscardJobs(ctx, r.spec.Pipeline, r.spec.Group, id)
	if err != nil {
		r.warn("jobs runner could not discard a delivery; it stays pending", err)
		return
	}
	r.count(func(s *Stats) { s.Discarded = count })
}

// deadLetterIfExhausted moves a failed delivery to the dead-letter stream once its attempts reach
// the envelope's max_attempts. A limit of zero is no limit, and the entry keeps being redelivered
// as it always was. The check and the move are one step in the store, so this runner can only
// dead-letter an entry that has really been delivered that many times. A failed step leaves the
// entry pending, and the next claim tries again.
func (r *Runner) deadLetterIfExhausted(id string, envelope jobs.Envelope, payload string, cause error) {
	if envelope.Limits.MaxAttempts <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), countTimeout)
	defer cancel()
	moved, err := r.streams.DeadLetterJob(ctx, r.spec.Pipeline, r.spec.Group, id, envelope.Limits.MaxAttempts, cause.Error(), FailureCategory(cause), payload)
	if err != nil {
		r.warn("jobs runner could not check the attempt limit; the delivery stays pending", err)
		return
	}
	if !moved {
		return
	}
	r.log.Warn("job dead-lettered after reaching its attempt limit",
		"entry", id, "job_id", envelope.JobID, "max_attempts", envelope.Limits.MaxAttempts)
	r.count(func(s *Stats) { s.DeadLettered++ })
}

// ack acknowledges the deliveries and counts them in one step, even when the caller has stopped:
// a finished job is not redelivered by a shutdown at that instant, and the count the step
// writes is the one a restart keeps. A retried delivery whose first ack failed is counted
// once, by the ack that succeeded.
func (r *Runner) ack(ids ...string) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), countTimeout)
	defer cancel()
	acked, err := r.streams.AckJobs(ctx, r.spec.Pipeline, r.spec.Group, ids...)
	if err != nil {
		r.warn("jobs runner could not acknowledge a delivery", err)
		return 0, err
	}
	return acked, nil
}

func (r *Runner) warn(message string, err error) {
	r.log.Warn(message, "error", err)
}

// recordHandled takes the store's running total of handled deliveries. Deliveries finish on
// concurrent workers, and their totals can reach here out of order, so the count only moves up: a
// smaller total arriving late must not undo a larger one.
func (r *Runner) recordHandled(total int) {
	r.count(func(s *Stats) {
		if total > s.Handled {
			s.Handled = total
		}
	})
}

func (r *Runner) count(change func(*Stats)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	change(&r.stats)
}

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

func grow(d time.Duration) time.Duration {
	d *= 2
	if d > maxBackoff {
		return maxBackoff
	}
	return d
}
