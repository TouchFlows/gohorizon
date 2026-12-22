package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gohorizon/gohorizon/internal/health"
)

// prometheusReport is a report with one of everything: a held lock, counters, two queues
// (one with a count the driver could not report) and a supervisor whose pool is running
// with one worker stuck in a crash loop.
func prometheusReport() health.Report {
	pending, reserved := 5, 0
	pendingCurrent := health.Current(4)
	return health.Report{
		Status:       "ok",
		Lock:         health.Lock{Held: true},
		Capabilities: health.Capabilities{Available: true, Schema: 1},
		Telemetry:    health.Telemetry{Events: 42, Duplicates: 3, Invalid: 1, Errors: 2},
		Queues: health.Queues{
			Depths: []health.QueueDepth{
				{Queue: "reports", Pending: &pending}, // only one of its three counts is known
				{Queue: "default", Pending: &pending, Reserved: &reserved},
			},
		},
		Jobs: []health.JobPipeline{
			{Application: "production", Pipeline: "reports"}, // configured second, written first here to prove the order
			{Application: "production", Pipeline: "provider-ingestion", Handled: health.Lifetime(9), Failed: health.SinceStart(2), Discarded: health.Lifetime(1), DeadLettered: health.Lifetime(4)},
		},
		Routers: []health.Router{
			{Application: "touchflows-connect", Pipeline: "ingest", Running: true, LastSuccessAt: 1763600000, FailedReads: 1, Pending: &pendingCurrent},
		},
		Supervisors: []health.Supervisor{{
			ID:      "default",
			Desired: 3,
			Workers: []health.Worker{
				{UUID: "a", State: "running"},
				{UUID: "b", State: "crashed", CrashLooping: true},
				{UUID: "c", State: "running"},
			},
		}},
	}
}

// TestMetricsExpositionReportsJobDeliveriesPerPipeline is the job plane's half: every configured
// pipeline has its own handled, failed and discarded counters, labelled by pipeline and ordered by
// name rather than by the order the configuration lists them in.
func TestMetricsExpositionReportsJobDeliveriesPerPipeline(t *testing.T) {
	body := exposition(prometheusReport(), time.Unix(1763600000, 0))

	for _, want := range []string{
		"# TYPE gohorizon_jobs_handled_total counter\n" +
			"gohorizon_jobs_handled_total{application=\"production\",pipeline=\"provider-ingestion\"} 9\n" +
			"gohorizon_jobs_handled_total{application=\"production\",pipeline=\"reports\"} 0\n",
		"# TYPE gohorizon_jobs_failed_total counter\n" +
			"gohorizon_jobs_failed_total{application=\"production\",pipeline=\"provider-ingestion\"} 2\n" +
			"gohorizon_jobs_failed_total{application=\"production\",pipeline=\"reports\"} 0\n",
		"# TYPE gohorizon_jobs_discarded_total counter\n" +
			"gohorizon_jobs_discarded_total{application=\"production\",pipeline=\"provider-ingestion\"} 1\n" +
			"gohorizon_jobs_discarded_total{application=\"production\",pipeline=\"reports\"} 0\n",
		"# TYPE gohorizon_jobs_dead_lettered_total counter\n" +
			"gohorizon_jobs_dead_lettered_total{application=\"production\",pipeline=\"provider-ingestion\"} 4\n" +
			"gohorizon_jobs_dead_lettered_total{application=\"production\",pipeline=\"reports\"} 0\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("exposition missing:\n%s", want)
		}
	}
}

func TestMetricsExpositionServesTheOperationalState(t *testing.T) {
	recorder := get(t, &stubProvider{report: prometheusReport()}, "/metrics")

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if got := recorder.Header().Get("Content-Type"); got != "text/plain; version=0.0.4; charset=utf-8" {
		t.Errorf("content type = %q, want the exposition format's own media type", got)
	}

	body := recorder.Body.String()
	for _, want := range []string{
		"# TYPE gohorizon_up gauge\ngohorizon_up 1\n",
		// The process's own start, written even before a stub has one: the age an operator reads a
		// run's uptime from, so it must exist from the first scrape.
		"# TYPE gohorizon_process_start_time_seconds gauge\ngohorizon_process_start_time_seconds 0\n",
		// The launch count, recorded in Redis before the lock is attempted, so it survives the
		// restart it counts and a burst of lives no scrape saw still moves it (docs/adr/0014).
		"# TYPE gohorizon_supervisor_starts_total counter\ngohorizon_supervisor_starts_total 0\n",
		"# TYPE gohorizon_lock_held gauge\ngohorizon_lock_held 1\n",
		// The lock's freshness, not only its held state: the two numbers an alert on a lock
		// loss is written against, because the loss itself ends in seconds.
		"# TYPE gohorizon_lock_last_confirmed_timestamp_seconds gauge\ngohorizon_lock_last_confirmed_timestamp_seconds 0\n",
		"# TYPE gohorizon_lock_unconfirmed_renewals gauge\ngohorizon_lock_unconfirmed_renewals 0\n",
		// The durable half: the record a restart does not reset, which is what a page on a single
		// loss is written against (docs/adr/0004).
		"# TYPE gohorizon_lock_losses_total counter\ngohorizon_lock_losses_total 0\n",
		"# TYPE gohorizon_lock_last_loss_timestamp_seconds gauge\ngohorizon_lock_last_loss_timestamp_seconds 0\n",
		"# TYPE gohorizon_capabilities_available gauge\ngohorizon_capabilities_available 1\n",
		"# TYPE gohorizon_capabilities_failed_reads gauge\ngohorizon_capabilities_failed_reads 0\n",
		"# TYPE gohorizon_capabilities_contradiction gauge\ngohorizon_capabilities_contradiction 0\n",
		"# TYPE gohorizon_capabilities_last_success_timestamp_seconds gauge\ngohorizon_capabilities_last_success_timestamp_seconds 0\n",
		"# TYPE gohorizon_capabilities_read_only_since_timestamp_seconds gauge\ngohorizon_capabilities_read_only_since_timestamp_seconds 0\n",
		"# TYPE gohorizon_telemetry_events_total counter\n",
		"gohorizon_telemetry_events_total{result=\"event\"} 42\n",
		"gohorizon_telemetry_events_total{result=\"duplicate\"} 3\n",
		"gohorizon_telemetry_events_total{result=\"invalid\"} 1\n",
		"gohorizon_telemetry_events_total{result=\"error\"} 2\n",
		"# TYPE gohorizon_queues_last_success_timestamp_seconds gauge\ngohorizon_queues_last_success_timestamp_seconds 0\n",
		"# TYPE gohorizon_queues_failed_samples gauge\ngohorizon_queues_failed_samples 0\n",
		"# TYPE gohorizon_queue_jobs gauge\n",
		"gohorizon_queue_jobs{queue=\"default\",state=\"pending\"} 5\n",
		// A known zero is a fact, so a count the driver did report is written.
		"gohorizon_queue_jobs{queue=\"default\",state=\"reserved\"} 0\n",
		"gohorizon_queue_jobs{queue=\"reports\",state=\"pending\"} 5\n",
		// The desired count is its own sample: the state counts below cannot say a pool is
		// short, because a state nobody is in produces no sample at all.
		"# TYPE gohorizon_supervisor_desired gauge\ngohorizon_supervisor_desired{supervisor=\"default\"} 3\n",
		"# TYPE gohorizon_workers gauge\n",
		"gohorizon_workers{supervisor=\"default\",state=\"crashed\"} 1\n",
		"gohorizon_workers{supervisor=\"default\",state=\"running\"} 2\n",
		"# TYPE gohorizon_crash_looping_workers gauge\n",
		"gohorizon_crash_looping_workers{supervisor=\"default\"} 1\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body has no %q\n%s", want, body)
		}
	}

	// The driver could not report these, so no sample may claim they are zero.
	if strings.Contains(body, `queue="reports",state="reserved"`) ||
		strings.Contains(body, `queue="reports",state="delayed"`) {
		t.Errorf("body states a count the driver never reported:\n%s", body)
	}

	// Queues are ordered by name, so a scrape of the same state is the same bytes.
	if strings.Index(body, `queue="default"`) > strings.Index(body, `queue="reports"`) {
		t.Errorf("queues are not in name order:\n%s", body)
	}
}

// TestMetricsExpositionReportsRouterHealth is the route-source half: the loop's running state,
// heartbeat, failed-read streak and pending count are exported per source, and an unread pending
// count is a read_ok of 0 rather than a zero that looks like an empty group.
func TestMetricsExpositionReportsRouterHealth(t *testing.T) {
	body := exposition(prometheusReport(), time.Unix(1763600000, 0))
	for _, want := range []string{
		"# TYPE gohorizon_router_running gauge\ngohorizon_router_running{application=\"touchflows-connect\",pipeline=\"ingest\"} 1\n",
		"# TYPE gohorizon_router_last_success_timestamp_seconds gauge\ngohorizon_router_last_success_timestamp_seconds{application=\"touchflows-connect\",pipeline=\"ingest\"} 1763600000\n",
		"# TYPE gohorizon_router_failed_reads gauge\ngohorizon_router_failed_reads{application=\"touchflows-connect\",pipeline=\"ingest\"} 1\n",
		"# TYPE gohorizon_router_pending gauge\ngohorizon_router_pending{application=\"touchflows-connect\",pipeline=\"ingest\"} 4\n",
		"# TYPE gohorizon_router_pending_read_ok gauge\ngohorizon_router_pending_read_ok{application=\"touchflows-connect\",pipeline=\"ingest\"} 1\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("exposition missing:\n%s", want)
		}
	}

	unread := prometheusReport()
	unread.Routers[0].Pending = nil
	body = exposition(unread, time.Unix(1763600000, 0))
	if strings.Contains(body, "gohorizon_router_pending{") {
		t.Error("exposition has a pending sample for a read that failed")
	}
	if !strings.Contains(body, "gohorizon_router_pending_read_ok{application=\"touchflows-connect\",pipeline=\"ingest\"} 0\n") {
		t.Error("exposition lacks a pending read_ok of 0 for a failed read")
	}
}

// TestMetricsExpositionDatesTheQueueSampleAndAgesTheBacklog is the queue loop's half of the
// staleness story. The sample's instant travels so a loop that stopped is visible while the
// depths still look current, and the backlog is exported as an age because a rule cannot compare
// the unix instant health publishes without arithmetic of its own.
func TestMetricsExpositionDatesTheQueueSampleAndAgesTheBacklog(t *testing.T) {
	pending, reserved := 3, 0
	oldest := int64(1763600000)
	future := int64(1763600300)
	report := health.Report{Queues: health.Queues{
		SampledAt:     oldest,
		FailedSamples: 1,
		Depths: []health.QueueDepth{
			{Queue: "default", Pending: &pending, OldestPendingAt: &oldest},
			{Queue: "future", Pending: &pending, OldestPendingAt: &future},
			{Queue: "unknown", Pending: &pending, Reserved: &reserved},
		},
	}}

	body := exposition(report, time.Unix(1763600300, 0))
	for _, want := range []string{
		"\ngohorizon_queues_last_success_timestamp_seconds 1763600000\n",
		"\ngohorizon_queues_failed_samples 1\n",
		// A sample kept through a blip is still dated as the sample it is: the streak is what
		// says the loop has not answered since.
		"gohorizon_queue_oldest_pending_age_seconds{queue=\"default\"} 300\n",
		// An instant from this host's future is not a negative age.
		"gohorizon_queue_oldest_pending_age_seconds{queue=\"future\"} 0\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body has no %q\n%s", want, body)
		}
	}
	// A queue whose driver could not report the instant has no age: writing zero would claim it
	// received a job just now.
	if strings.Contains(body, `gohorizon_queue_oldest_pending_age_seconds{queue="unknown"}`) {
		t.Errorf("body invents a backlog age for a queue that reported none:\n%s", body)
	}
}

// TestMetricsExpositionReportsWhenTheLoopLastAnswered is the staleness sample: a timestamp rather
// than an age, so an alert is `time() - this > 3 * interval` and a loop that stopped is visible
// while every other capabilities sample still looks healthy (docs/adr/0014).
func TestMetricsExpositionReportsWhenTheLoopLastAnswered(t *testing.T) {
	report := prometheusReport()
	report.Capabilities.LastReadAt = 1763600000

	body := get(t, &stubProvider{report: report}, "/metrics").Body.String()

	if !strings.Contains(body, "\ngohorizon_capabilities_last_success_timestamp_seconds 1763600000\n") {
		t.Errorf("body has no last-success sample:\n%s", body)
	}
}

// TestMetricsExpositionReportsALateContradiction is the preflight's second life: a retry_after the
// application lowered under a worker's timeout while the pool runs is a state to alert on, since
// the launch it would have refused already happened (docs/adr/0014).
// TestMetricsExpositionReportsHowLongTheDeploymentHasBeenReadOnly is the age: the same instant
// health publishes, so a rule can fire on a state nobody acted on without searching the log for
// the transition. A readable deployment writes zero rather than a stale instant.
func TestMetricsExpositionReportsHowLongTheDeploymentHasBeenReadOnly(t *testing.T) {
	report := prometheusReport()
	report.Capabilities.ReadOnlySince = 1763600000

	body := get(t, &stubProvider{report: report}, "/metrics").Body.String()
	if !strings.Contains(body, "\ngohorizon_capabilities_read_only_since_timestamp_seconds 1763600000\n") {
		t.Errorf("body has no read-only-since sample:\n%s", body)
	}

	report.Capabilities.ReadOnlySince = 0
	readable := get(t, &stubProvider{report: report}, "/metrics").Body.String()
	if !strings.Contains(readable, "\ngohorizon_capabilities_read_only_since_timestamp_seconds 0\n") {
		t.Errorf("body = %s, want a zero instant for a readable deployment", readable)
	}
}

func TestMetricsExpositionReportsALateContradiction(t *testing.T) {
	report := prometheusReport()
	report.Capabilities.Contradiction = "worker launch contradicts the application's capabilities: retry_after (30s) is below worker.timeout (60s)"

	body := get(t, &stubProvider{report: report}, "/metrics").Body.String()

	if !strings.Contains(body, "\ngohorizon_capabilities_contradiction 1\n") {
		t.Errorf("body has no contradiction sample:\n%s", body)
	}
}

// TestMetricsExpositionReportsAnUnreadableDescriptor is the alertable state: a deployment the
// service presents as read-only is a zero on the gauge with the failed-re-read streak beside it,
// so an alert fires without anyone reading the log (docs/adr/0014).
func TestMetricsExpositionReportsAnUnreadableDescriptor(t *testing.T) {
	provider := &stubProvider{report: health.Report{
		Status: "ok",
		Capabilities: health.Capabilities{
			Available:   false,
			Schema:      2,
			FailedReads: 2,
			Error:       "the application reports capabilities schema 2; this GoHorizon understands schema 1",
		},
	}}

	body := get(t, provider, "/metrics").Body.String()
	for _, want := range []string{
		"gohorizon_capabilities_available 0\n",
		"gohorizon_capabilities_failed_reads 2\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body has no %q\n%s", want, body)
		}
	}
	// The sample itself, not the HELP line that also begins with the metric name.
	if strings.Contains(body, "\ngohorizon_capabilities_available 1\n") {
		t.Errorf("body reports an unreadable descriptor as available:\n%s", body)
	}
}

func TestMetricsExpositionEscapesLabelValues(t *testing.T) {
	pending := 1
	odd := "we\"ird\\queue\nowned"
	provider := &stubProvider{report: health.Report{
		Queues:      health.Queues{Depths: []health.QueueDepth{{Queue: odd, Pending: &pending}}},
		Supervisors: []health.Supervisor{{ID: "sup\"1"}},
	}}

	body := get(t, provider, "/metrics").Body.String()

	// The quote and the backslash are escaped, so the value neither ends early nor is read
	// as an escape that is not there.
	if want := `gohorizon_queue_jobs{queue="we\"ird\\queue\nowned",state="pending"} 1`; !strings.Contains(body, want) {
		t.Errorf("body has no %q\n%s", want, body)
	}
	if want := `gohorizon_crash_looping_workers{supervisor="sup\"1"} 0`; !strings.Contains(body, want) {
		t.Errorf("body has no %q\n%s", want, body)
	}
	// A line feed in a value would split the sample; it is written as its escape instead.
	newline := &stubProvider{report: health.Report{
		Queues: health.Queues{Depths: []health.QueueDepth{{Queue: "two\nlines", Pending: &pending}}},
	}}
	line := get(t, newline, "/metrics").Body.String()
	if !strings.Contains(line, `queue="two\nlines"`) {
		t.Errorf("a line feed in a queue name split the sample:\n%s", line)
	}
}

// A lost lock is a zero on the gauge, not a failing scrape: the endpoint still answers so a
// downstream alert can see why.
func TestMetricsExpositionReportsALostLock(t *testing.T) {
	provider := &stubProvider{report: health.Report{
		Status: "degraded",
		Lock:   health.Lock{Degraded: true, LastError: "lock renewal failed"},
	}}

	recorder := get(t, provider, "/metrics")

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 while the lock is only lost", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), "gohorizon_lock_held 0\n") {
		t.Errorf("body = %s, want a zero lock gauge", recorder.Body.String())
	}
}

// TestMetricsExpositionDatesTheLastProvenOwnership is the half the held gauge cannot carry: the
// loss ends with the instance draining and exiting, so the age of the last confirmation and the
// streak of renewals since it are what a rule can actually see.
func TestMetricsExpositionDatesTheLastProvenOwnership(t *testing.T) {
	provider := &stubProvider{report: health.Report{Lock: health.Lock{
		Degraded:            true,
		LastConfirmedAt:     1763600000,
		UnconfirmedRenewals: 2,
		LastError:           "redis: i/o timeout",
	}}}

	body := get(t, provider, "/metrics").Body.String()

	for _, want := range []string{
		"\ngohorizon_lock_held 0\n",
		"\ngohorizon_lock_last_confirmed_timestamp_seconds 1763600000\n",
		"\ngohorizon_lock_unconfirmed_renewals 2\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body has no %q\n%s", want, body)
		}
	}
}

// TestMetricsExpositionDatesTheProcessStartSoARestartIsVisible is the restart loop's evidence.
// A supervisor that loses the lock, drains and exits is reset by the next launch: the lock samples
// go back to the startup window and its state lasts seconds, so a cycle can repeat with both lock
// rules quiet. The start instant is the one sample that survives it, and changes() over it is the
// restart count (docs/adr/0014).
func TestMetricsExpositionDatesTheProcessStartSoARestartIsVisible(t *testing.T) {
	report := prometheusReport()
	report.StartedAt = 1763599600

	body := exposition(report, time.Unix(1763600000, 0))
	if !strings.Contains(body, "\ngohorizon_process_start_time_seconds 1763599600\n") {
		t.Errorf("body has no process start sample:\n%s", body)
	}

	// Uptime moves with every scrape; the start instant must not, or changes() would count scrapes
	// and every healthy instance would page on its own clock.
	for _, uptime := range []int64{400, 401, 460} {
		report.UptimeSeconds = uptime
		at := exposition(report, time.Unix(1763600000+uptime, 0))
		if !strings.Contains(at, "\ngohorizon_process_start_time_seconds 1763599600\n") {
			t.Errorf("uptime %d moved the start sample:\n%s", uptime, at)
		}
	}
}

// TestMetricsExpositionReportsTheStartCount is the launch count beside the loss record: a total that
// a restart does not reset, so a burst of lives shorter than the scrape interval still leaves a
// number a rule can read (docs/adr/0014).
func TestMetricsExpositionReportsTheStartCount(t *testing.T) {
	report := prometheusReport()
	report.Starts = 7

	body := get(t, &stubProvider{report: report}, "/metrics").Body.String()
	if want := "\ngohorizon_supervisor_starts_total 7\n"; !strings.Contains(body, want) {
		t.Errorf("body has no %q\n%s", want, body)
	}
}

// TestMetricsExpositionReportsTheRecordedLoss is the durable half of a lock loss: the count survives
// the restart as well as being exported, and the instant is written whether or not it is the current
// instance's loss -- that is the half a scrape in the drain used to decide (docs/adr/0004).
func TestMetricsExpositionReportsTheRecordedLoss(t *testing.T) {
	report := prometheusReport()
	report.Lock.LossCount = 3
	report.Lock.LastLossAt = 1763600000

	body := get(t, &stubProvider{report: report}, "/metrics").Body.String()
	for _, want := range []string{
		"\ngohorizon_lock_losses_total 3\n",
		"\ngohorizon_lock_last_loss_timestamp_seconds 1763600000\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body has no %q\n%s", want, body)
		}
	}
}

// TestHealthAndMetricsAgreeOnEveryJobPipeline is the cross-check the runbook describes for after
// a publish: the report and the exposition render the same counters in two places, and a build can
// ship one without the other. Every configured pipeline must appear in `jobs[]` and in every
// family -- a zero included -- each count must carry its family's window, and the totals must
// agree, not only the shape (docs/runbook.md).
func TestHealthAndMetricsAgreeOnEveryJobPipeline(t *testing.T) {
	type jobCount struct {
		Total  int    `json:"total"`
		Window string `json:"window"`
	}

	fixture := prometheusReport()
	for i := range fixture.Jobs {
		fixture.Jobs[i].Handled.Window = health.WindowLifetime
		fixture.Jobs[i].Failed.Window = health.WindowProcess
		fixture.Jobs[i].Discarded.Window = health.WindowLifetime
		fixture.Jobs[i].DeadLettered.Window = health.WindowLifetime
	}
	provider := &stubProvider{report: fixture}

	var report struct {
		Jobs []struct {
			Pipeline     string   `json:"pipeline"`
			Handled      jobCount `json:"handled"`
			Failed       jobCount `json:"failed"`
			Discarded    jobCount `json:"discarded"`
			DeadLettered jobCount `json:"dead_lettered"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(get(t, provider, "/api/v1/health").Body.Bytes(), &report); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if len(report.Jobs) == 0 {
		t.Fatal("the report has no pipelines, so this check would compare nothing")
	}

	samples := jobTotals(t, get(t, provider, "/metrics").Body.String())

	configured := make(map[string]bool, len(report.Jobs))
	for _, pipeline := range report.Jobs {
		configured[pipeline.Pipeline] = true
		for _, window := range []struct {
			name string
			got  string
			want string
		}{
			{"handled", pipeline.Handled.Window, health.WindowLifetime},
			{"failed", pipeline.Failed.Window, health.WindowProcess},
			{"discarded", pipeline.Discarded.Window, health.WindowLifetime},
			{"dead_lettered", pipeline.DeadLettered.Window, health.WindowLifetime},
		} {
			if window.got != window.want {
				t.Errorf("%s.window for pipeline %q = %q, want %q", window.name, pipeline.Pipeline, window.got, window.want)
			}
		}
		for metric, want := range map[string]int{
			metricJobsHandled:      pipeline.Handled.Total,
			metricJobsFailed:       pipeline.Failed.Total,
			metricJobsDiscarded:    pipeline.Discarded.Total,
			metricJobsDeadLettered: pipeline.DeadLettered.Total,
		} {
			got, ok := samples[pipeline.Pipeline][metric]
			if !ok {
				t.Errorf("no %s sample for pipeline %q", metric, pipeline.Pipeline)
				continue
			}
			if got != want {
				t.Errorf("%s{pipeline=%q} = %d, the report says %d", metric, pipeline.Pipeline, got, want)
			}
		}
	}

	// A sample for a pipeline the report does not list would be a count nothing accounts for.
	for pipeline := range samples {
		if !configured[pipeline] {
			t.Errorf("exposition has samples for pipeline %q, which the report does not list", pipeline)
		}
	}
}

// jobTotals reads the three job families from an exposition, keyed by pipeline and then by
// metric name. Labels other than pipeline are not expected on these samples.
func jobTotals(t *testing.T, body string) map[string]map[string]int {
	t.Helper()
	totals := make(map[string]map[string]int)
	for _, line := range strings.Split(body, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, rest, ok := strings.Cut(line, "{")
		if !ok || (name != metricJobsHandled && name != metricJobsFailed && name != metricJobsDiscarded && name != metricJobsDeadLettered) {
			continue
		}
		labels, value, ok := strings.Cut(rest, "} ")
		if !ok {
			t.Fatalf("sample %q has no labels or value", line)
		}
		pipeline, ok := labelValue(labels, "pipeline")
		if !ok {
			t.Fatalf("sample %q is not labelled by pipeline", line)
		}
		if _, ok := labelValue(labels, "application"); !ok {
			t.Fatalf("sample %q is not labelled by application", line)
		}
		total, err := strconv.Atoi(value)
		if err != nil {
			t.Fatalf("sample %q has a non-numeric total: %v", line, err)
		}
		if totals[pipeline] == nil {
			totals[pipeline] = make(map[string]int)
		}
		totals[pipeline][name] = total
	}
	return totals
}

// A service that has sampled nothing yet still exposes every family, with no sample that
// would claim a queue or a supervisor exists.
func TestMetricsExpositionBeforeAnySample(t *testing.T) {
	body := get(t, &stubProvider{}, "/metrics").Body.String()

	for _, want := range []string{
		"# TYPE gohorizon_up gauge\ngohorizon_up 1\n",
		"# TYPE gohorizon_telemetry_events_total counter\ngohorizon_telemetry_events_total{result=\"event\"} 0\n",
		// A loop that has not sampled yet states that rather than omitting the sample, which is
		// what the stale rule's zero guard reads.
		"# TYPE gohorizon_queues_last_success_timestamp_seconds gauge\ngohorizon_queues_last_success_timestamp_seconds 0\n",
		"# TYPE gohorizon_workers gauge\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body has no %q\n%s", want, body)
		}
	}
	for _, unwanted := range []string{"gohorizon_queue_jobs{", "gohorizon_queue_oldest_pending_age_seconds{", "gohorizon_workers{", "gohorizon_supervisor_desired{", "gohorizon_crash_looping_workers{"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("body invents %s before anything was sampled:\n%s", unwanted, body)
		}
	}
}

// TestDeadLetterBacklogIsAGaugeWrittenOnlyWhenItWasRead: the backlog is what the stream holds now,
// so it is a gauge with its sample when Redis answered, and no sample when it did not. A zero
// written for an unread backlog would tell an alert that the stream is empty, so the read status
// is written beside it: 1 for a read, 0 for a failed one.
func TestDeadLetterBacklogIsAGaugeWrittenOnlyWhenItWasRead(t *testing.T) {
	const sample = `gohorizon_jobs_dead_letter_backlog{application="production",pipeline="provider-ingestion"} 3`
	const readOK = `gohorizon_jobs_dead_letter_backlog_read_ok{application="production",pipeline="provider-ingestion"}`

	read := prometheusReport()
	current := health.Current(3)
	read.Jobs[1].DeadLetterBacklog = &current // provider-ingestion; Jobs[0] is reports
	body := get(t, &stubProvider{report: read}, "/metrics").Body.String()
	if !strings.Contains(body, "# TYPE gohorizon_jobs_dead_letter_backlog gauge") {
		t.Error("the backlog family is not declared as a gauge")
	}
	if !strings.Contains(body, sample+"\n") {
		t.Errorf("exposition lacks %q", sample)
	}
	if !strings.Contains(body, readOK+" 1\n") {
		t.Errorf("exposition lacks %q 1 for a read that succeeded", readOK)
	}

	unread := prometheusReport()
	unread.Jobs[1].DeadLetterBacklog = nil
	body = get(t, &stubProvider{report: unread}, "/metrics").Body.String()
	if strings.Contains(body, "gohorizon_jobs_dead_letter_backlog{") {
		t.Error("exposition has a backlog sample for a read that failed; a zero would hide the failure")
	}
	if !strings.Contains(body, readOK+" 0\n") {
		t.Errorf("exposition lacks %q 0 for a read that failed", readOK)
	}
}

// labelValue reads one label from a sample's label set, such as `application="production",pipeline="x"`.
func labelValue(labels, name string) (string, bool) {
	for _, pair := range strings.Split(labels, ",") {
		if value, ok := strings.CutPrefix(pair, name+`="`); ok {
			return strings.TrimSuffix(value, `"`), true
		}
	}
	return "", false
}
