package supervisor

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/gohorizon/gohorizon/internal/config"
	"github.com/gohorizon/gohorizon/internal/redis"
	jobsapi "github.com/gohorizon/gohorizon/pkg/jobs"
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

// A route copies into the pipeline its worker reads. When that pipeline has no consumer registered
// on its stream yet, the startup warning names the route source and the target, so a missing worker
// is visible before routed jobs sit unread; once a reader exists, the warning is gone.
func TestARouteToATargetWithNoReaderWarnsAtStartup(t *testing.T) {
	app := &config.Application{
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
	primary := newFakeNativeStore(durableStore)
	open := func(context.Context, redis.Keys) (nativeStore, error) { return newFakeNativeStore(durableStore), nil }
	handlersFor := func(string) map[string]jobsapi.Handler { return map[string]jobsapi.Handler{} }
	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))

	_, _, extra, err := openNativeRuntimes(context.Background(), []*config.Application{app}, app, primary, open, handlersFor, "owner-jobs", logger)
	if err != nil {
		t.Fatalf("openNativeRuntimes: %v", err)
	}
	for _, store := range extra {
		_ = store.Close()
	}
	if !strings.Contains(logs.String(), "a route target has no worker reading it") ||
		!strings.Contains(logs.String(), `"target":"talkwalker"`) ||
		!strings.Contains(logs.String(), `"source":"ingest"`) {
		t.Errorf("startup logs = %s, want the warning naming source ingest and target talkwalker", logs.String())
	}

	primary.readers = map[string]int{"talkwalker": 1}
	logs.Reset()
	_, _, extra, err = openNativeRuntimes(context.Background(), []*config.Application{app}, app, primary, open, handlersFor, "owner-jobs", logger)
	if err != nil {
		t.Fatalf("openNativeRuntimes with a reader: %v", err)
	}
	for _, store := range extra {
		_ = store.Close()
	}
	if strings.Contains(logs.String(), "a route target has no worker reading it") {
		t.Errorf("startup logs = %s, want no warning when the target has a registered reader", logs.String())
	}
}
