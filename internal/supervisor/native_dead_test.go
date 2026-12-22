package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/gohorizon/gohorizon/internal/config"
	"github.com/gohorizon/gohorizon/internal/health"
	"github.com/gohorizon/gohorizon/internal/jobs"
	"github.com/gohorizon/gohorizon/internal/redis"
	"github.com/gohorizon/gohorizon/internal/telemetry"
	jobsapi "github.com/gohorizon/gohorizon/pkg/jobs"
)

// nativeService is a service holding one runner for each name, built the way Open builds them.
func nativeService(t *testing.T, names ...string) *Service {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app := config.Application{ID: "production", Environment: "production"}
	for _, name := range names {
		app.Pipelines = append(app.Pipelines, config.Pipeline{Name: name, Handlers: []string{"provider.fetch-and-store"}})
	}
	keys, err := redis.NewKeys(app.ID, app.Environment)
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	handlers := map[string]jobsapi.Handler{
		"provider.fetch-and-store": jobsapi.HandlerFunc(func(context.Context, jobsapi.Envelope) error { return nil }),
	}
	runners, err := buildRunners(&app, keys, handlers, &fixtureJobsStream{}, "owner-jobs", logger)
	if err != nil {
		t.Fatalf("buildRunners: %v", err)
	}
	return &Service{pipelines: runners}
}

// routeDeadStream is the routing fixture with a stored route dead letter and the counters a report
// reads, so the route-source path can be tested without Redis.
type routeDeadStream struct {
	routingStream
	payload      string
	requeued     []string
	purged       []string
	handled      int
	discarded    int
	deadLettered int
	backlog      int
	pending      int
}

func (s *routeDeadStream) DeadJobPayload(context.Context, string, string) (string, string, bool, error) {
	return s.payload, "4-0", true, nil
}
func (s *routeDeadStream) RequeueDeadJob(_ context.Context, pipeline, _, payload string) (string, bool, error) {
	s.requeued = append(s.requeued, pipeline+" "+payload)
	return "1-0", true, nil
}
func (s *routeDeadStream) PurgeDeadJob(_ context.Context, _, id string) (bool, error) {
	s.purged = append(s.purged, id)
	return true, nil
}
func (s *routeDeadStream) HandledJobs(context.Context, string) (int, error) { return s.handled, nil }
func (s *routeDeadStream) DiscardedJobs(context.Context, string) (int, error) {
	return s.discarded, nil
}
func (s *routeDeadStream) DeadLetteredJobs(context.Context, string) (int, error) {
	return s.deadLettered, nil
}
func (s *routeDeadStream) DeadLetterBacklog(context.Context, string) (int, error) {
	return s.backlog, nil
}
func (s *routeDeadStream) PendingJobs(context.Context, string, string) (int, error) {
	return s.pending, nil
}

func routeDeadService(t *testing.T, stream *routeDeadStream) *Service {
	t.Helper()
	app := config.Application{
		ID:          "touchflows-connect",
		Environment: "production",
		Routes: []config.Route{{
			From:     "ingest",
			Handlers: map[string]string{"talkwalker.messages": "talkwalker"},
		}},
		Pipelines: []config.Pipeline{{
			Name:     "talkwalker",
			External: true,
			Handlers: []string{"talkwalker.messages"},
		}},
	}
	keys, err := redis.NewKeys(app.ID, app.Environment)
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	routers, err := buildRouters(&app, keys, stream, "owner-jobs", discardLogger())
	if err != nil {
		t.Fatalf("buildRouters: %v", err)
	}
	return &Service{routers: routers}
}

func TestRouteSourceDeadLettersAreOfferedAndActedOn(t *testing.T) {
	payload := `{"protocol_version":1,"job_id":"job-1","application":"touchflows-connect","pipeline":"ingest","handler":"talkwalker.messages","idempotency_key":"key-1","payload":{"tenant":"acme"},"limits":{"timeout_seconds":30,"max_attempts":3}}`
	stream := &routeDeadStream{
		routingStream: routingStream{&fixtureJobsStream{
			deadList: []redis.DeadEntry{{ID: "1789462200000-0", SourceID: "4-0", Attempts: 1, Category: "unroutable"}},
		}},
		payload: payload,
	}
	service := routeDeadService(t, stream)

	pipelines := service.NativePipelines()
	want := []jobs.NativePipeline{{Application: "touchflows-connect", Pipeline: "ingest"}}
	if fmt.Sprint(pipelines) != fmt.Sprint(want) {
		t.Fatalf("NativePipelines = %v, want the route source: %v", pipelines, want)
	}

	page, err := service.ListDeadJobs(context.Background(), "touchflows-connect", "ingest", "", 10)
	if err != nil {
		t.Fatalf("ListDeadJobs: %v", err)
	}
	if len(page.Jobs) != 1 || page.Jobs[0].ID != "1789462200000-0" || page.Jobs[0].Category != "unroutable" {
		t.Fatalf("page = %+v, want the route source dead letter", page)
	}

	newID, sourceID, err := service.RequeueDeadJob(context.Background(), "touchflows-connect", "ingest", "1789462200000-0")
	if err != nil {
		t.Fatalf("RequeueDeadJob: %v", err)
	}
	if newID != "1-0" || sourceID != "4-0" {
		t.Errorf("RequeueDeadJob = %q, %q; want the new entry and source id", newID, sourceID)
	}
	if len(stream.requeued) != 1 || stream.requeued[0] != "ingest "+payload {
		t.Errorf("requeued = %v, want the stored payload back on the route source", stream.requeued)
	}

	if err := service.PurgeDeadJob(context.Background(), "touchflows-connect", "ingest", "1789462200000-0"); err != nil {
		t.Fatalf("PurgeDeadJob: %v", err)
	}
	if len(stream.purged) != 1 || stream.purged[0] != "1789462200000-0" {
		t.Errorf("purged = %v, want the route source dead letter", stream.purged)
	}

	if _, _, err := service.RequeueDeadJob(context.Background(), "tenant-admo", "ingest", "1789462200000-0"); !errors.Is(err, jobs.ErrNoNativePipeline) {
		t.Errorf("RequeueDeadJob(other application) = %v, want ErrNoNativePipeline", err)
	}
}

func TestRouteSourceDeadLettersReachTheReport(t *testing.T) {
	stream := &routeDeadStream{
		routingStream: routingStream{&fixtureJobsStream{
			deadList: []redis.DeadEntry{{ID: "1789462200000-0", SourceID: "4-0", Attempts: 1, Category: "unroutable"}},
		}},
		handled: 5, deadLettered: 2, backlog: 1, pending: 4,
	}
	routers := routeDeadService(t, stream).routers
	service := &Service{
		cfg:      preflightConfig(t, 60),
		log:      discardLogger(),
		consumer: &telemetry.Consumer{},
		started:  time.Now(),
		routers:  routers,
	}
	service.lockHeld = true

	report := service.Report()
	if len(report.Jobs) != 1 {
		t.Fatalf("jobs = %+v, want the route source row", report.Jobs)
	}
	row := report.Jobs[0]
	if row.Application != "touchflows-connect" || row.Pipeline != "ingest" {
		t.Fatalf("job row = %+v, want the route source", row)
	}
	if row.Handled != health.Lifetime(5) || row.Discarded != health.Lifetime(0) || row.DeadLettered != health.Lifetime(2) {
		t.Errorf("job row = %+v, want the route source lifetime counters", row)
	}
	if row.DeadLetterBacklog == nil || *row.DeadLetterBacklog != health.Current(1) {
		t.Errorf("dead-letter backlog = %v, want current 1", row.DeadLetterBacklog)
	}
	if len(report.Routers) != 1 {
		t.Fatalf("routers = %+v, want the route source row", report.Routers)
	}
	routerRow := report.Routers[0]
	if routerRow.Application != "touchflows-connect" || routerRow.Pipeline != "ingest" {
		t.Fatalf("router row = %+v, want the route source", routerRow)
	}
	if routerRow.Running || routerRow.FailedReads != 0 || routerRow.LastSuccessAt != 0 {
		t.Errorf("router row = %+v, want a stopped router with no failed reads yet", routerRow)
	}
	if routerRow.Pending == nil || *routerRow.Pending != health.Current(4) {
		t.Errorf("router pending = %v, want current 4", routerRow.Pending)
	}
}

// TestNativePipelinesNameTheRunnersAndNoOthers checks that the actions are offered only for the
// pipelines this service runs, in configuration order, and that an unknown name is refused before any
// stream is touched (docs/adr/0017).
func TestNativePipelinesNameTheRunnersAndNoOthers(t *testing.T) {
	service := nativeService(t, "reports", "provider-ingestion")
	pipelines := service.NativePipelines()
	want := []jobs.NativePipeline{{Application: "production", Pipeline: "reports"}, {Application: "production", Pipeline: "provider-ingestion"}}
	if fmt.Sprint(pipelines) != fmt.Sprint(want) {
		t.Fatalf("NativePipelines = %v, want the two configured pipelines in order: %v", pipelines, want)
	}

	_, _, err := service.RequeueDeadJob(context.Background(), "production", "other", "9-0")
	if !errors.Is(err, jobs.ErrNoNativePipeline) {
		t.Errorf("RequeueDeadJob(unknown pipeline) = %v, want ErrNoNativePipeline", err)
	}
	if err := service.PurgeDeadJob(context.Background(), "production", "other", "9-0"); !errors.Is(err, jobs.ErrNoNativePipeline) {
		t.Errorf("PurgeDeadJob(unknown pipeline) = %v, want ErrNoNativePipeline", err)
	}
}

// TestNativeActionsRefuseAPipelineNameInAnotherApplication checks that a pipeline is acted on only in
// the application that owns it: the same name in a tenant with no such runner is refused before any
// stream is touched.
func TestNativeActionsRefuseAPipelineNameInAnotherApplication(t *testing.T) {
	service := nativeService(t, "reports")
	if _, _, err := service.RequeueDeadJob(context.Background(), "tenant-admo", "reports", "9-0"); !errors.Is(err, jobs.ErrNoNativePipeline) {
		t.Errorf("RequeueDeadJob(other application) = %v, want ErrNoNativePipeline", err)
	}
	if err := service.PurgeDeadJob(context.Background(), "tenant-admo", "reports", "9-0"); !errors.Is(err, jobs.ErrNoNativePipeline) {
		t.Errorf("PurgeDeadJob(other application) = %v, want ErrNoNativePipeline", err)
	}
}

func TestNativePipelinesAreEmptyWithNoPipelineConfigured(t *testing.T) {
	if names := (&Service{}).NativePipelines(); len(names) != 0 {
		t.Errorf("NativePipelines = %v, want none", names)
	}
}

// TestClaimIdleComesFromTheConfiguredPipeline checks the claim window reaches the runner: the configured
// seconds when set, and the runner's default when the key is left at zero.
func TestClaimIdleComesFromTheConfiguredPipeline(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app := config.Application{ID: "production", Environment: "production", Pipelines: []config.Pipeline{
		{Name: "configured", Handlers: []string{"provider.fetch-and-store"}, ClaimIdleSeconds: 90},
		{Name: "defaulted", Handlers: []string{"provider.fetch-and-store"}},
	}}
	keys, err := redis.NewKeys(app.ID, app.Environment)
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	handlers := map[string]jobsapi.Handler{
		"provider.fetch-and-store": jobsapi.HandlerFunc(func(context.Context, jobsapi.Envelope) error { return nil }),
	}
	runners, err := buildRunners(&app, keys, handlers, &fixtureJobsStream{}, "owner-jobs", logger)
	if err != nil {
		t.Fatalf("buildRunners: %v", err)
	}
	if got := runners[0].ClaimIdle(); got != 90*time.Second {
		t.Errorf("configured claim idle = %v, want 90s", got)
	}
	if got := runners[1].ClaimIdle(); got != jobs.DefaultClaimIdle {
		t.Errorf("defaulted claim idle = %v, want %v", got, jobs.DefaultClaimIdle)
	}
}

// TestListDeadJobsIsScopedToItsApplication checks that the listing reads the named application's own
// dead-letter stream, and that another application's pipeline of the same name is not offered.
func TestListDeadJobsIsScopedToItsApplication(t *testing.T) {
	logger := discardLogger()
	app := config.Application{ID: "production", Environment: "production", Pipelines: []config.Pipeline{
		{Name: "reports", Handlers: []string{"provider.fetch-and-store"}},
	}}
	keys, err := redis.NewKeys(app.ID, app.Environment)
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	handlers := map[string]jobsapi.Handler{"provider.fetch-and-store": noopHandler}
	store := &fixtureJobsStream{deadList: []redis.DeadEntry{{ID: "1789462200000-0", SourceID: "4-0", Attempts: 3, Category: "timeout"}}}
	runners, err := buildRunners(&app, keys, handlers, store, "owner-jobs", logger)
	if err != nil {
		t.Fatalf("buildRunners: %v", err)
	}
	service := &Service{pipelines: runners}

	page, err := service.ListDeadJobs(context.Background(), "production", "reports", "", 10)
	if err != nil {
		t.Fatalf("ListDeadJobs: %v", err)
	}
	if len(page.Jobs) != 1 || page.Jobs[0].Category != "timeout" {
		t.Fatalf("page = %+v, want the production entry", page.Jobs)
	}

	if _, err := service.ListDeadJobs(context.Background(), "tenant-admo", "reports", "", 10); !errors.Is(err, jobs.ErrNoNativePipeline) {
		t.Errorf("ListDeadJobs(other application) = %v, want ErrNoNativePipeline", err)
	}
}
