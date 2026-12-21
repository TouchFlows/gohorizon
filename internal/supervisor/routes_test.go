package supervisor

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/gohorizon/gohorizon/internal/config"
	"github.com/gohorizon/gohorizon/internal/redis"
)

// routingStream is the fixture stream with the enqueue the router needs, so buildRouters can take it.
type routingStream struct{ *fixtureJobsStream }

func (routingStream) EnqueueJob(context.Context, string, string) (string, error) { return "1-0", nil }

// A route's worker pipeline runs in another process, so this process builds a router for the source and no runner
// for the worker's pipeline, even though the worker names a handler this build does not implement.
func TestAnExternalPipelineBuildsNoRunnerAndARouteBuildsOneRouter(t *testing.T) {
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
		t.Fatalf("keys: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	runners, err := buildRunners(&app, keys, nil, &fixtureJobsStream{}, "owner-jobs", logger)
	if err != nil {
		t.Fatalf("buildRunners refused an external pipeline: %v", err)
	}
	if len(runners) != 0 {
		t.Fatalf("buildRunners built %d runners for an external pipeline, want none", len(runners))
	}

	routers, err := buildRouters(&app, keys, routingStream{&fixtureJobsStream{}}, "owner-jobs", logger)
	if err != nil {
		t.Fatalf("buildRouters: %v", err)
	}
	if len(routers) != 1 {
		t.Fatalf("buildRouters built %d routers, want one per route source", len(routers))
	}
}
