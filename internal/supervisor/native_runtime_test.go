package supervisor

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/gohorizon/gohorizon/internal/config"
	"github.com/gohorizon/gohorizon/internal/redis"
	jobsapi "github.com/gohorizon/gohorizon/pkg/jobs"
)

// durableStore is a Redis that keeps a published job across a restart and never evicts a stream.
var durableStore = redis.Persistence{AOFEnabled: true, MaxMemoryPolicy: "noeviction"}

// fakeNativeStore is one application's store without Redis: the fixture job stream, the persistence
// it reports to the guard, and whether it was closed.
type fakeNativeStore struct {
	*fixtureJobsStream
	persistence redis.Persistence
	closed      bool
}

func newFakeNativeStore(persistence redis.Persistence) *fakeNativeStore {
	return &fakeNativeStore{fixtureJobsStream: &fixtureJobsStream{}, persistence: persistence}
}

func (f *fakeNativeStore) JobPersistence(context.Context) (redis.Persistence, error) {
	return f.persistence, nil
}

// EnqueueJob is unused by these start-up tests, which only check the guard and the runners.
func (f *fakeNativeStore) EnqueueJob(context.Context, string, string) (string, error) {
	return "", errors.New("the start-up fake does not enqueue")
}

func (f *fakeNativeStore) Close() error {
	f.closed = true
	return nil
}

// noopHandler is a handler that is registered but never called; the start-up path only routes to it.
var noopHandler = jobsapi.HandlerFunc(func(context.Context, jobsapi.Envelope) error { return nil })

// TestEachNativeApplicationRunsOnItsOwnStoreAndHandlers checks the multi-application start-up: the
// supervised application reads through the store already open, every other application gets a store of
// its own on its own keys, and each application's pipelines are routed through its own handlers.
func TestEachNativeApplicationRunsOnItsOwnStoreAndHandlers(t *testing.T) {
	production := &config.Application{ID: "production", Environment: "production", Pipelines: []config.Pipeline{
		{Name: "reports", Handlers: []string{"provider.fetch-and-store"}},
	}}
	tenant := &config.Application{ID: "tenant-admo", Environment: "production", Pipelines: []config.Pipeline{
		{Name: "talkwalker-clouds", Handlers: []string{"talkwalker.cloud"}},
	}}
	primary := newFakeNativeStore(durableStore)
	var opened []string
	open := func(_ context.Context, keys redis.Keys) (nativeStore, error) {
		opened = append(opened, keys.Application())
		return newFakeNativeStore(durableStore), nil
	}
	handlersFor := func(application string) map[string]jobsapi.Handler {
		switch application {
		case "production":
			return map[string]jobsapi.Handler{"provider.fetch-and-store": noopHandler}
		case "tenant-admo":
			return map[string]jobsapi.Handler{"talkwalker.cloud": noopHandler}
		}
		return nil
	}

	runners, _, extra, err := openNativeRuntimes(context.Background(), []*config.Application{production, tenant}, production, primary, open, handlersFor, "owner-jobs", discardLogger())
	if err != nil {
		t.Fatalf("openNativeRuntimes: %v", err)
	}
	if len(runners) != 2 {
		t.Fatalf("runners = %d, want one per configured pipeline (2)", len(runners))
	}
	if runners[0].Application() != "production" || runners[0].Pipeline() != "reports" {
		t.Errorf("runner 0 = %s/%s, want production/reports", runners[0].Application(), runners[0].Pipeline())
	}
	if runners[1].Application() != "tenant-admo" || runners[1].Pipeline() != "talkwalker-clouds" {
		t.Errorf("runner 1 = %s/%s, want tenant-admo/talkwalker-clouds", runners[1].Application(), runners[1].Pipeline())
	}
	if len(opened) != 1 || opened[0] != "tenant-admo" {
		t.Errorf("opened stores for %v, want exactly one, for tenant-admo: the supervised application uses the store already open", opened)
	}
	if len(extra) != 1 {
		t.Fatalf("returned %d extra stores, want the one opened for tenant-admo", len(extra))
	}
	if extra[0] == nativeStore(primary) {
		t.Errorf("the supervised application's own store was returned for closing; it is closed by the service")
	}
}

// TestATenantsHandlersDoNotReachAnotherApplication checks that a handler registered for one application is
// not offered to another: a production pipeline naming a tenant's handler is refused at start-up.
func TestATenantsHandlersDoNotReachAnotherApplication(t *testing.T) {
	production := &config.Application{ID: "production", Environment: "production", Pipelines: []config.Pipeline{
		{Name: "reports", Handlers: []string{"talkwalker.cloud"}},
	}}
	tenant := &config.Application{ID: "tenant-admo", Environment: "production", Pipelines: []config.Pipeline{
		{Name: "talkwalker-clouds", Handlers: []string{"talkwalker.cloud"}},
	}}
	handlersFor := func(application string) map[string]jobsapi.Handler {
		if application == "tenant-admo" {
			return map[string]jobsapi.Handler{"talkwalker.cloud": noopHandler}
		}
		return map[string]jobsapi.Handler{}
	}
	open := func(context.Context, redis.Keys) (nativeStore, error) { return newFakeNativeStore(durableStore), nil }

	_, _, _, err := openNativeRuntimes(context.Background(), []*config.Application{production, tenant}, production, newFakeNativeStore(durableStore), open, handlersFor, "owner-jobs", discardLogger())
	if err == nil || !strings.Contains(err.Error(), `application "production"`) {
		t.Fatalf("openNativeRuntimes = %v, want production refused for naming a handler only tenant-admo registers", err)
	}
}

// TestAGuardRefusalReturnsTheStoresAlreadyOpened checks that a store refused by the persistence guard
// is still handed back, so the caller closes it and no connection outlives a refused start.
func TestAGuardRefusalReturnsTheStoresAlreadyOpened(t *testing.T) {
	production := &config.Application{ID: "production", Environment: "production", Pipelines: []config.Pipeline{
		{Name: "reports", Handlers: []string{"provider.fetch-and-store"}},
	}}
	tenant := &config.Application{ID: "tenant-admo", Environment: "production", Pipelines: []config.Pipeline{
		{Name: "talkwalker-clouds", Handlers: []string{"talkwalker.cloud"}},
	}}
	handlersFor := func(application string) map[string]jobsapi.Handler {
		return map[string]jobsapi.Handler{"provider.fetch-and-store": noopHandler, "talkwalker.cloud": noopHandler}
	}
	refused := newFakeNativeStore(redis.Persistence{AOFEnabled: false, MaxMemoryPolicy: "noeviction"})
	open := func(context.Context, redis.Keys) (nativeStore, error) { return refused, nil }

	runners, _, extra, err := openNativeRuntimes(context.Background(), []*config.Application{production, tenant}, production, newFakeNativeStore(durableStore), open, handlersFor, "owner-jobs", discardLogger())
	if err == nil || !strings.Contains(err.Error(), "aof_enabled:0") {
		t.Fatalf("openNativeRuntimes = %v, want the guard to refuse a Redis without AOF", err)
	}
	if runners != nil {
		t.Errorf("runners = %d after a refusal, want none", len(runners))
	}
	if len(extra) != 1 || extra[0] != nativeStore(refused) {
		t.Fatalf("returned %d stores after a refusal, want the refused tenant store so it can be closed", len(extra))
	}
}

// TestAnOpenFailureReturnsTheStoresOpenedBeforeIt checks the leak a second application's failure would
// cause: the first tenant's store is opened, the second fails, and the first is still returned.
func TestAnOpenFailureReturnsTheStoresOpenedBeforeIt(t *testing.T) {
	production := &config.Application{ID: "production", Environment: "production", Pipelines: []config.Pipeline{
		{Name: "reports", Handlers: []string{"provider.fetch-and-store"}},
	}}
	first := &config.Application{ID: "tenant-admo", Environment: "production", Pipelines: []config.Pipeline{
		{Name: "talkwalker-clouds", Handlers: []string{"talkwalker.cloud"}},
	}}
	second := &config.Application{ID: "tenant-other", Environment: "production", Pipelines: []config.Pipeline{
		{Name: "talkwalker-series", Handlers: []string{"talkwalker.series"}},
	}}
	handlersFor := func(application string) map[string]jobsapi.Handler {
		return map[string]jobsapi.Handler{"provider.fetch-and-store": noopHandler, "talkwalker.cloud": noopHandler, "talkwalker.series": noopHandler}
	}
	opened := newFakeNativeStore(durableStore)
	open := func(_ context.Context, keys redis.Keys) (nativeStore, error) {
		if keys.Application() == "tenant-other" {
			return nil, context.DeadlineExceeded
		}
		return opened, nil
	}

	_, _, extra, err := openNativeRuntimes(context.Background(), []*config.Application{production, first, second}, production, newFakeNativeStore(durableStore), open, handlersFor, "owner-jobs", discardLogger())
	if err == nil {
		t.Fatal("openNativeRuntimes succeeded although tenant-other could not be opened")
	}
	if len(extra) != 1 || extra[0] != nativeStore(opened) {
		t.Fatalf("returned %d stores, want the tenant-admo store opened before the failure", len(extra))
	}
}

// TestCloseClosesEveryNativeStore checks the shutdown path: every store opened beyond the supervised
// application is closed, and the service still closes when it has no primary client.
func TestCloseClosesEveryNativeStore(t *testing.T) {
	first, second := newFakeNativeStore(durableStore), newFakeNativeStore(durableStore)
	service := &Service{nativeClients: []nativeStore{first, second}}
	service.closeClients()
	if !first.closed || !second.closed {
		t.Errorf("closed = %v and %v, want both native stores closed", first.closed, second.closed)
	}
}

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
