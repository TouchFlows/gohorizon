package redis

import "testing"

func TestKeysMatchDocumentedLayout(t *testing.T) {
	k, err := NewKeys("production", "production")
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}

	// These exact strings are asserted again in packages/laravel/tests/KeysTest.php.
	// Changing them is a cross-language protocol change, not a refactor.
	if got, want := k.Events(), "gohorizon:production:production:events"; got != want {
		t.Errorf("Events() = %q, want %q", got, want)
	}
	if got, want := k.SupervisorLockLoss(), "gohorizon:production:production:coord:lock:supervisor:loss"; got != want {
		t.Errorf("SupervisorLockLoss() = %q, want %q", got, want)
	}
	if got, want := k.SupervisorLock(), "gohorizon:production:production:coord:lock:supervisor"; got != want {
		t.Errorf("SupervisorLock() = %q, want %q", got, want)
	}
	if got, want := k.Coordinates(), "gohorizon:production:production:coord:"; got != want {
		t.Errorf("Coordinates() = %q, want %q", got, want)
	}
	sup, err := k.SupervisorControl("default-supervisor")
	if err != nil {
		t.Fatalf("SupervisorControl: %v", err)
	}
	if got, want := sup, "gohorizon:production:production:coord:supervisor:default-supervisor"; got != want {
		t.Errorf("SupervisorControl() = %q, want %q", got, want)
	}
}

func TestJobsKeysMatchDocumentedLayout(t *testing.T) {
	k, err := NewKeys("production", "production")
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}

	// The stream's name is a cross-language protocol change: the Laravel publisher writes the
	// same string (docs/adr/0015).
	jobs, err := k.Jobs("provider-ingestion")
	if err != nil {
		t.Fatalf("Jobs: %v", err)
	}
	if got, want := jobs, "gohorizon:production:production:jobs:provider-ingestion"; got != want {
		t.Errorf("Jobs() = %q, want %q", got, want)
	}
	group, err := k.JobsGroup("provider-ingestion")
	if err != nil {
		t.Fatalf("JobsGroup: %v", err)
	}
	if got, want := group, "gohorizon:production:production:jobs:provider-ingestion:workers"; got != want {
		t.Errorf("JobsGroup() = %q, want %q", got, want)
	}
	discarded, err := k.JobsDiscarded("provider-ingestion")
	if err != nil {
		t.Fatalf("JobsDiscarded: %v", err)
	}
	if got, want := discarded, "gohorizon:production:production:jobs:provider-ingestion:discarded"; got != want {
		t.Errorf("JobsDiscarded() = %q, want %q", got, want)
	}
	handled, err := k.JobsHandled("provider-ingestion")
	if err != nil {
		t.Fatalf("JobsHandled: %v", err)
	}
	if got, want := handled, "gohorizon:production:production:jobs:provider-ingestion:handled"; got != want {
		t.Errorf("JobsHandled() = %q, want %q", got, want)
	}
	dead, err := k.JobsDead("provider-ingestion")
	if err != nil {
		t.Fatalf("JobsDead: %v", err)
	}
	if got, want := dead, "gohorizon:production:production:jobs:provider-ingestion:dead"; got != want {
		t.Errorf("JobsDead() = %q, want %q", got, want)
	}
	results, err := k.JobsResults("provider-ingestion")
	if err != nil {
		t.Fatalf("JobsResults: %v", err)
	}
	if got, want := results, "gohorizon:production:production:jobs:provider-ingestion:results"; got != want {
		t.Errorf("JobsResults() = %q, want %q", got, want)
	}
	for _, key := range []string{jobs, group, discarded, handled, dead, results} {
		if len(key) <= len(k.Scope()) || key[:len(k.Scope())] != k.Scope() {
			t.Errorf("key %q escapes scope %q", key, k.Scope())
		}
	}
}

func TestJobsRejectUnsafePipeline(t *testing.T) {
	k, err := NewKeys("app", "production")
	if err != nil {
		t.Fatal(err)
	}
	for _, pipeline := range []string{"", "Provider", "provider ingestion", "provider:ingestion", "{provider}"} {
		if _, err := k.Jobs(pipeline); err == nil {
			t.Errorf("Jobs(%q) accepted an unsafe pipeline", pipeline)
		}
		if _, err := k.JobsGroup(pipeline); err == nil {
			t.Errorf("JobsGroup(%q) accepted an unsafe pipeline", pipeline)
		}
		if _, err := k.JobsDiscarded(pipeline); err == nil {
			t.Errorf("JobsDiscarded(%q) accepted an unsafe pipeline", pipeline)
		}
		if _, err := k.JobsHandled(pipeline); err == nil {
			t.Errorf("JobsHandled(%q) accepted an unsafe pipeline", pipeline)
		}
		if _, err := k.JobsResults(pipeline); err == nil {
			t.Errorf("JobsResults(%q) accepted an unsafe pipeline", pipeline)
		}
	}
}

func TestKeysRejectUnsafeSegments(t *testing.T) {
	cases := []struct{ app, env string }{
		{"", "production"},
		{"Production", "production"},
		{"pro duction", "production"},
		{"prod:uction", "production"},
		{"{production}", "production"},
		{"production", "prod\nuction"},
		{"production", "-production"},
	}
	for _, tc := range cases {
		if _, err := NewKeys(tc.app, tc.env); err == nil {
			t.Errorf("NewKeys(%q, %q) accepted an unsafe segment", tc.app, tc.env)
		}
	}
}

func TestSupervisorControlRejectsUnsafeID(t *testing.T) {
	k, err := NewKeys("app", "production")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "Supervisor", "a:b", "a b"} {
		if _, err := k.SupervisorControl(id); err == nil {
			t.Errorf("SupervisorControl(%q) accepted an unsafe id", id)
		}
	}
}

func TestEventsKeyStaysInsideScope(t *testing.T) {
	k, _ := NewKeys("app", "production")
	for _, key := range []string{k.Events(), k.SupervisorLock(), k.Coordinates()} {
		if len(key) <= len(k.Scope()) || key[:len(k.Scope())] != k.Scope() {
			t.Errorf("key %q escapes scope %q", key, k.Scope())
		}
	}
}
