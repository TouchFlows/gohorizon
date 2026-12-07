package supervisor

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/gohorizon/gohorizon/internal/config"
	"github.com/gohorizon/gohorizon/internal/jobs"
	"github.com/gohorizon/gohorizon/internal/redis"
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

// TestNativePipelinesNameTheRunnersAndNoOthers checks that the actions are offered only for the
// pipelines this service runs, in configuration order, and that an unknown name is refused before any
// stream is touched (docs/adr/0017).
func TestNativePipelinesNameTheRunnersAndNoOthers(t *testing.T) {
	service := nativeService(t, "reports", "provider-ingestion")
	names := service.NativePipelines()
	if len(names) != 2 || names[0] != "reports" || names[1] != "provider-ingestion" {
		t.Fatalf("NativePipelines = %v, want the two configured pipelines in order", names)
	}

	_, _, err := service.RequeueDeadJob(context.Background(), "other", "9-0")
	if !errors.Is(err, jobs.ErrNoNativePipeline) {
		t.Errorf("RequeueDeadJob(unknown pipeline) = %v, want ErrNoNativePipeline", err)
	}
	if err := service.PurgeDeadJob(context.Background(), "other", "9-0"); !errors.Is(err, jobs.ErrNoNativePipeline) {
		t.Errorf("PurgeDeadJob(unknown pipeline) = %v, want ErrNoNativePipeline", err)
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
