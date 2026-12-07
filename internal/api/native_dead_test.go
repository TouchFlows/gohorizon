package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gohorizon/gohorizon/internal/auth"
	"github.com/gohorizon/gohorizon/internal/jobs"
)

const (
	testNativeApplication = "tenant-admo"
	testNativePipeline    = "provider-ingestion"
	testDeadEntry         = "9-0"
)

// testNativePipelines is the one native pipeline the stub reports, in the application that owns it.
var testNativePipelines = []jobs.NativePipeline{{Application: testNativeApplication, Pipeline: testNativePipeline}}

// nativeRequest sends a requeue (POST) or purge (DELETE) of one dead entry, with the token and the
// session the test signed in with.
func nativeRequest(handler http.Handler, method, application, pipeline, id, token string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	path := "/api/v1/native/" + application + "/" + pipeline + "/dead/" + id
	if method == http.MethodPost {
		path += "/requeue"
	}
	request := httptest.NewRequest(method, path, nil)
	request.RemoteAddr = "192.0.2.10:5555"
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	if token != "" {
		request.Header.Set(auth.CSRFHeader, token)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// lastNativeRecord is the newest audit record, which every native action writes exactly once.
func lastNativeRecord(t *testing.T, records []map[string]any) map[string]any {
	t.Helper()
	if len(records) == 0 {
		t.Fatal("no audit record was written")
	}
	return records[len(records)-1]
}

func TestNativeActionsNeedTheTokenAndAnOperatorRole(t *testing.T) {
	cases := []struct {
		name, method, role, token string
		want                      int
	}{
		{name: "a viewer with the token", method: http.MethodPost, role: auth.RoleViewer, token: "cookie", want: http.StatusForbidden},
		{name: "an operator with no token", method: http.MethodPost, role: auth.RoleOperator, token: "", want: http.StatusForbidden},
		{name: "an operator with the token", method: http.MethodPost, role: auth.RoleOperator, token: "cookie", want: http.StatusAccepted},
		{name: "a viewer purging", method: http.MethodDelete, role: auth.RoleViewer, token: "cookie", want: http.StatusForbidden},
		{name: "an operator purging with no token", method: http.MethodDelete, role: auth.RoleOperator, token: "", want: http.StatusForbidden},
		{name: "an operator purging with the token", method: http.MethodDelete, role: auth.RoleOperator, token: "cookie", want: http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler, provider, _ := adminRouter(t, tc.role)
			provider.nativePipelines = testNativePipelines
			provider.requeueNew, provider.requeueSource = "1-0", "4-0"
			session, csrf := signInForAdmin(t, handler)
			token := ""
			switch tc.token {
			case "cookie":
				token = csrf.Value
			}

			recorder := nativeRequest(handler, tc.method, testNativeApplication, testNativePipeline, testDeadEntry, token, session, csrf)
			if recorder.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %s)", recorder.Code, tc.want, recorder.Body)
			}
			acted := len(provider.requeued) + len(provider.purged)
			want := 0
			if tc.want < 300 {
				want = 1
			}
			if acted != want {
				t.Errorf("the service acted %d time(s), want %d: a refused call must not reach the streams", acted, want)
			}
		})
	}
}

func TestRequeueIsAuditedWithItsSourceAndNewEntryButNotThePayload(t *testing.T) {
	handler, provider, records := adminRouter(t, auth.RoleOperator)
	provider.nativePipelines = testNativePipelines
	provider.requeueNew, provider.requeueSource = "1-0", "4-0"
	session, csrf := signInForAdmin(t, handler)

	recorder := nativeRequest(handler, http.MethodPost, testNativeApplication, testNativePipeline, testDeadEntry, csrf.Value, session, csrf)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (body %s)", recorder.Code, recorder.Body)
	}
	var answer map[string]string
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode answer: %v", err)
	}
	if answer["application"] != testNativeApplication || answer["requeued"] != "1-0" || answer["job"] != testDeadEntry {
		t.Errorf("answer = %v, want the new entry and the dead entry", answer)
	}

	allowed := lastNativeRecord(t, auditRecords(t, records))
	if allowed["action"] != "native-job-requeue" || allowed["outcome"] != "allowed" {
		t.Fatalf("record = %v, want an allowed native-job-requeue", allowed)
	}
	if allowed["user"] != "alice" || allowed["role"] != auth.RoleOperator || allowed["address"] != "192.0.2.10" {
		t.Errorf("record = %v, want alice as operator from the client address", allowed)
	}
	want := "application tenant-admo, pipeline provider-ingestion, dead entry 9-0, source 4-0, new entry 1-0"
	if allowed["detail"] != want {
		t.Errorf("detail = %v, want %q", allowed["detail"], want)
	}
}

func TestPurgeIsAudited(t *testing.T) {
	handler, provider, records := adminRouter(t, auth.RoleOperator)
	provider.nativePipelines = testNativePipelines
	session, csrf := signInForAdmin(t, handler)

	recorder := nativeRequest(handler, http.MethodDelete, testNativeApplication, testNativePipeline, testDeadEntry, csrf.Value, session, csrf)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", recorder.Code, recorder.Body)
	}
	allowed := lastNativeRecord(t, auditRecords(t, records))
	if allowed["action"] != "native-job-purge" || allowed["outcome"] != "allowed" {
		t.Fatalf("record = %v, want an allowed native-job-purge", allowed)
	}
	if want := "application tenant-admo, pipeline provider-ingestion, dead entry 9-0"; allowed["detail"] != want {
		t.Errorf("detail = %v, want %q", allowed["detail"], want)
	}
}

// TestNativeActionAnswersEachRefusalWithItsStatusAndRecord maps every refusal the service can give
// onto one status, and records each as refused with the reason.
func TestNativeActionAnswersEachRefusalWithItsStatusAndRecord(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
	}{
		{name: "an unknown pipeline", err: fmt.Errorf("%w: %q", jobs.ErrNoNativePipeline, "other"), status: http.StatusNotFound},
		{name: "an entry that is gone", err: jobs.ErrDeadJobNotFound, status: http.StatusNotFound},
		{name: "an entry the runner would refuse", err: fmt.Errorf("%w: envelope belongs to other-app/x", jobs.ErrDeadJobRefused), status: http.StatusConflict},
		{name: "an entry that changed after it was read", err: jobs.ErrDeadJobChanged, status: http.StatusConflict},
		{name: "a store that failed", err: errors.New("redis is down"), status: http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler, provider, records := adminRouter(t, auth.RoleOperator)
			provider.nativePipelines = testNativePipelines
			provider.requeueErr = tc.err
			session, csrf := signInForAdmin(t, handler)

			recorder := nativeRequest(handler, http.MethodPost, testNativeApplication, testNativePipeline, testDeadEntry, csrf.Value, session, csrf)
			if recorder.Code != tc.status {
				t.Fatalf("status = %d, want %d (body %s)", recorder.Code, tc.status, recorder.Body)
			}
			refused := lastNativeRecord(t, auditRecords(t, records))
			if refused["action"] != "native-job-requeue" || refused["outcome"] != "refused" {
				t.Errorf("record = %v, want a refused native-job-requeue", refused)
			}
		})
	}
}

func TestNativeActionsAreRefusedWhenTheServiceRunsNoNativePipeline(t *testing.T) {
	handler, provider, records := adminRouter(t, auth.RoleOperator)
	session, csrf := signInForAdmin(t, handler)

	recorder := nativeRequest(handler, http.MethodPost, testNativeApplication, testNativePipeline, testDeadEntry, csrf.Value, session, csrf)
	if recorder.Code == http.StatusAccepted {
		t.Fatalf("status = 202 with no native pipeline configured; body %s", recorder.Body)
	}
	if len(provider.requeued) != 0 {
		t.Fatalf("requeued %v with no native pipeline configured", provider.requeued)
	}
	if refused := lastNativeRecord(t, auditRecords(t, records)); refused["outcome"] != "refused" {
		t.Errorf("record = %v, want a refused record", refused)
	}
}

// TestDescriptorOffersNativeActionsOnlyWithANativePipeline checks what the dashboard is told: the
// native operations follow whether a native pipeline runs, and an unreadable application descriptor
// does not withhold them, because they are GoHorizon's own (docs/adr/0017).
func TestDescriptorOffersNativeActionsOnlyWithANativePipeline(t *testing.T) {
	read := func(provider *stubProvider) map[string]bool {
		t.Helper()
		recorder := get(t, provider, "/api/v1/capabilities")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", recorder.Code, recorder.Body)
		}
		var answer struct {
			Operations map[string]bool `json:"operations"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return answer.Operations
	}

	with := read(&stubProvider{caps: descriptor(), nativePipelines: testNativePipelines})
	if !with["native_job_requeue"] || !with["native_job_purge"] || !with["native_job_list"] {
		t.Errorf("operations with a native pipeline = %v, want the native operations and the listing offered", with)
	}
	without := read(&stubProvider{caps: descriptor()})
	if without["native_job_requeue"] || without["native_job_purge"] || without["native_job_list"] {
		t.Errorf("operations with no native pipeline = %v, want the native operations and the listing withheld", without)
	}
	unreadable := read(&stubProvider{capsErr: errors.New("the application cannot answer"), nativePipelines: testNativePipelines})
	if !unreadable["native_job_requeue"] || !unreadable["native_job_purge"] {
		t.Errorf("operations with an unreadable application = %v, want the native operations still offered", unreadable)
	}
}

// TestNativeActionsActOnTheApplicationTheyName checks the path's application reaches the service, so a
// pipeline name shared by two applications is never acted on in the wrong one.
func TestNativeActionsActOnTheApplicationTheyName(t *testing.T) {
	handler, provider, _ := adminRouter(t, auth.RoleOperator)
	provider.nativePipelines = testNativePipelines
	provider.requeueNew, provider.requeueSource = "1-0", "4-0"
	session, csrf := signInForAdmin(t, handler)

	if recorder := nativeRequest(handler, http.MethodPost, "tenant-other", testNativePipeline, testDeadEntry, csrf.Value, session, csrf); recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (body %s)", recorder.Code, recorder.Body)
	}
	if want := []string{"tenant-other/" + testNativePipeline + "/" + testDeadEntry}; fmt.Sprint(provider.requeued) != fmt.Sprint(want) {
		t.Errorf("requeued = %v, want %v", provider.requeued, want)
	}
}

// nativeList sends a read of a native pipeline's dead-letter stream with the session the test signed in with.
func nativeList(handler http.Handler, path string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.RemoteAddr = "192.0.2.10:5555"
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// TestListDeadJobsAnswersOnePageWithoutPayloads checks the page a viewer reads: what failed and why, the
// cursor to the next page, and no payload anywhere in the answer (docs/adr/0017).
func TestListDeadJobsAnswersOnePageWithoutPayloads(t *testing.T) {
	handler, provider, _ := adminRouter(t, auth.RoleViewer)
	provider.nativePipelines = testNativePipelines
	dead := time.UnixMilli(1789462200000).UTC()
	provider.deadPage = jobs.DeadJobsPage{
		Jobs:       []jobs.DeadJob{{ID: "1789462200000-0", SourceID: "4-0", Attempts: 3, Category: "timeout", DeadAt: dead}},
		NextBefore: "1789462200000-0",
	}
	session, _ := signInForAdmin(t, handler)

	recorder := nativeList(handler, "/api/v1/native/tenant-admo/provider-ingestion/dead?limit=5&before=1789462300000-0", session)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", recorder.Code, recorder.Body)
	}
	var answer struct {
		Application string `json:"application"`
		Pipeline    string `json:"pipeline"`
		DeadJobs    []struct {
			ID       string    `json:"id"`
			SourceID string    `json:"source_id"`
			Attempts int       `json:"attempts"`
			Category string    `json:"category"`
			DeadAt   time.Time `json:"dead_at"`
		} `json:"dead_jobs"`
		NextBefore string `json:"next_before"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if answer.Application != testNativeApplication || answer.Pipeline != testNativePipeline {
		t.Errorf("answer names %s/%s, want %s/%s", answer.Application, answer.Pipeline, testNativeApplication, testNativePipeline)
	}
	if len(answer.DeadJobs) != 1 || answer.DeadJobs[0].Category != "timeout" || answer.DeadJobs[0].SourceID != "4-0" || answer.DeadJobs[0].Attempts != 3 {
		t.Fatalf("dead jobs = %+v, want the one entry with its source, attempts and category", answer.DeadJobs)
	}
	if !answer.DeadJobs[0].DeadAt.Equal(dead) || answer.NextBefore != "1789462200000-0" {
		t.Errorf("answer = %+v, want the dead time and the cursor for the next page", answer)
	}
	if strings.Contains(recorder.Body.String(), "payload") {
		t.Errorf("the list carries a payload field: %s", recorder.Body)
	}
	if want := `tenant-admo/provider-ingestion/"1789462300000-0"/5`; len(provider.listed) != 1 || provider.listed[0] != want {
		t.Errorf("provider read = %v, want %q", provider.listed, want)
	}
}

// Every role may read the list, so a viewer's session is enough.
func TestListDeadJobsIsOpenToAViewer(t *testing.T) {
	handler, provider, _ := adminRouter(t, auth.RoleViewer)
	provider.nativePipelines = testNativePipelines
	session, _ := signInForAdmin(t, handler)
	if recorder := nativeList(handler, "/api/v1/native/"+testNativeApplication+"/"+testNativePipeline+"/dead", session); recorder.Code != http.StatusOK {
		t.Fatalf("status = %d for a viewer, want 200 (body %s)", recorder.Code, recorder.Body)
	}
	if len(provider.listed) != 1 {
		t.Errorf("provider read %d times, want once", len(provider.listed))
	}
}

// A malformed page request is refused before the service is asked.
func TestListDeadJobsRefusesABadPageRequestBeforeReadingIt(t *testing.T) {
	cases := []string{"limit=0", "limit=201", "limit=many", "before=abc", "before=1-2-3"}
	for _, query := range cases {
		t.Run(query, func(t *testing.T) {
			handler, provider, _ := adminRouter(t, auth.RoleViewer)
			provider.nativePipelines = testNativePipelines
			session, _ := signInForAdmin(t, handler)
			recorder := nativeList(handler, "/api/v1/native/"+testNativeApplication+"/"+testNativePipeline+"/dead?"+query, session)
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body %s)", recorder.Code, recorder.Body)
			}
			if len(provider.listed) != 0 {
				t.Errorf("the service was asked %v, want no read", provider.listed)
			}
		})
	}
}

// A pipeline the service does not run is a 404 that names it; a stream that cannot be read is a 503 that
// does not echo the store's error.
func TestListDeadJobsAnswersAnUnknownPipelineAndAnUnreadableStreamApart(t *testing.T) {
	handler, provider, _ := adminRouter(t, auth.RoleViewer)
	provider.nativePipelines = testNativePipelines
	session, _ := signInForAdmin(t, handler)

	provider.deadErr = fmt.Errorf("%w: application %q, pipeline %q", jobs.ErrNoNativePipeline, "tenant-other", testNativePipeline)
	if recorder := nativeList(handler, "/api/v1/native/tenant-other/"+testNativePipeline+"/dead", session); recorder.Code != http.StatusNotFound {
		t.Errorf("unknown pipeline status = %d, want 404 (body %s)", recorder.Code, recorder.Body)
	}

	provider.deadErr = errors.New("redis is down at 10.0.0.5:6379")
	recorder := nativeList(handler, "/api/v1/native/"+testNativeApplication+"/"+testNativePipeline+"/dead", session)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Errorf("unreadable stream status = %d, want 503 (body %s)", recorder.Code, recorder.Body)
	}
	if strings.Contains(recorder.Body.String(), "10.0.0.5") {
		t.Errorf("the answer echoes the store's error: %s", recorder.Body)
	}
}

// The list is a signed-in read: without a session nothing is returned and the service is not asked.
func TestListDeadJobsNeedsASession(t *testing.T) {
	handler, provider, _ := adminRouter(t, auth.RoleViewer)
	recorder := nativeList(handler, "/api/v1/native/"+testNativeApplication+"/"+testNativePipeline+"/dead")
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d without a session, want 401 (body %s)", recorder.Code, recorder.Body)
	}
	if len(provider.listed) != 0 {
		t.Errorf("the service was asked without a session: %v", provider.listed)
	}
}

// The listing is gated on its capability: with no native pipeline the operation is withheld, the answer
// names why, and the service is not asked to read a stream it does not run.
func TestListDeadJobsIsWithheldWithoutANativePipeline(t *testing.T) {
	handler, provider, _ := adminRouter(t, auth.RoleViewer)
	session, _ := signInForAdmin(t, handler)
	recorder := nativeList(handler, "/api/v1/native/"+testNativeApplication+"/"+testNativePipeline+"/dead", session)
	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), "no native job pipeline") {
		t.Fatalf("status = %d, want 503 naming the missing pipeline (body %s)", recorder.Code, recorder.Body)
	}
	if len(provider.listed) != 0 {
		t.Errorf("the service was asked %v with no native pipeline", provider.listed)
	}
}
