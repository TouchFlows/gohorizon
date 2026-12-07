package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gohorizon/gohorizon/internal/auth"
	"github.com/gohorizon/gohorizon/internal/jobs"
)

const (
	testNativePipeline = "provider-ingestion"
	testDeadEntry      = "9-0"
)

// nativeRequest sends a requeue (POST) or purge (DELETE) of one dead entry, with the token and the
// session the test signed in with.
func nativeRequest(handler http.Handler, method, pipeline, id, token string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	path := "/api/v1/native/" + pipeline + "/dead/" + id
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
			provider.nativePipelines = []string{testNativePipeline}
			provider.requeueNew, provider.requeueSource = "1-0", "4-0"
			session, csrf := signInForAdmin(t, handler)
			token := ""
			switch tc.token {
			case "cookie":
				token = csrf.Value
			}

			recorder := nativeRequest(handler, tc.method, testNativePipeline, testDeadEntry, token, session, csrf)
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
	provider.nativePipelines = []string{testNativePipeline}
	provider.requeueNew, provider.requeueSource = "1-0", "4-0"
	session, csrf := signInForAdmin(t, handler)

	recorder := nativeRequest(handler, http.MethodPost, testNativePipeline, testDeadEntry, csrf.Value, session, csrf)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (body %s)", recorder.Code, recorder.Body)
	}
	var answer map[string]string
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode answer: %v", err)
	}
	if answer["requeued"] != "1-0" || answer["job"] != testDeadEntry {
		t.Errorf("answer = %v, want the new entry and the dead entry", answer)
	}

	allowed := lastNativeRecord(t, auditRecords(t, records))
	if allowed["action"] != "native-job-requeue" || allowed["outcome"] != "allowed" {
		t.Fatalf("record = %v, want an allowed native-job-requeue", allowed)
	}
	if allowed["user"] != "alice" || allowed["role"] != auth.RoleOperator || allowed["address"] != "192.0.2.10" {
		t.Errorf("record = %v, want alice as operator from the client address", allowed)
	}
	want := "pipeline provider-ingestion, dead entry 9-0, source 4-0, new entry 1-0"
	if allowed["detail"] != want {
		t.Errorf("detail = %v, want %q", allowed["detail"], want)
	}
}

func TestPurgeIsAudited(t *testing.T) {
	handler, provider, records := adminRouter(t, auth.RoleOperator)
	provider.nativePipelines = []string{testNativePipeline}
	session, csrf := signInForAdmin(t, handler)

	recorder := nativeRequest(handler, http.MethodDelete, testNativePipeline, testDeadEntry, csrf.Value, session, csrf)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", recorder.Code, recorder.Body)
	}
	allowed := lastNativeRecord(t, auditRecords(t, records))
	if allowed["action"] != "native-job-purge" || allowed["outcome"] != "allowed" {
		t.Fatalf("record = %v, want an allowed native-job-purge", allowed)
	}
	if want := "pipeline provider-ingestion, dead entry 9-0"; allowed["detail"] != want {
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
			provider.nativePipelines = []string{testNativePipeline}
			provider.requeueErr = tc.err
			session, csrf := signInForAdmin(t, handler)

			recorder := nativeRequest(handler, http.MethodPost, testNativePipeline, testDeadEntry, csrf.Value, session, csrf)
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

	recorder := nativeRequest(handler, http.MethodPost, testNativePipeline, testDeadEntry, csrf.Value, session, csrf)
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

	with := read(&stubProvider{caps: descriptor(), nativePipelines: []string{testNativePipeline}})
	if !with["native_job_requeue"] || !with["native_job_purge"] {
		t.Errorf("operations with a native pipeline = %v, want both native operations offered", with)
	}
	without := read(&stubProvider{caps: descriptor()})
	if without["native_job_requeue"] || without["native_job_purge"] {
		t.Errorf("operations with no native pipeline = %v, want both withheld", without)
	}
	unreadable := read(&stubProvider{capsErr: errors.New("the application cannot answer"), nativePipelines: []string{testNativePipeline}})
	if !unreadable["native_job_requeue"] || !unreadable["native_job_purge"] {
		t.Errorf("operations with an unreadable application = %v, want the native operations still offered", unreadable)
	}
}

// nativeListing reads the dead-entry listing of one pipeline with the session the test signed in with.
func nativeListing(handler http.Handler, pipeline, query string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/native/"+pipeline+"/dead"+query, nil)
	request.RemoteAddr = "192.0.2.10:5555"
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// TestDeadJobListingAnswersEverySignedInRoleWithoutPayloads checks that a viewer may read the listing,
// that each entry is named by its id, source and attempts, and that no other field leaves the service.
func TestDeadJobListingAnswersEverySignedInRoleWithoutPayloads(t *testing.T) {
	handler, provider, _ := adminRouter(t, auth.RoleViewer)
	provider.nativePipelines = []string{testNativePipeline}
	provider.deadEntries = []jobs.DeadJob{{ID: testDeadEntry, SourceID: "4-0", Attempts: 3}}
	session, _ := signInForAdmin(t, handler)

	recorder := nativeListing(handler, testNativePipeline, "", session)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", recorder.Code, recorder.Body)
	}
	if provider.deadLimit != defaultNativeDeadLimit {
		t.Errorf("limit = %d, want the default %d", provider.deadLimit, defaultNativeDeadLimit)
	}
	var answer struct {
		Entries []map[string]any `json:"entries"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(answer.Entries) != 1 || answer.Entries[0]["id"] != testDeadEntry || answer.Entries[0]["source_id"] != "4-0" {
		t.Fatalf("entries = %v, want the dead entry with its source", answer.Entries)
	}
	for key := range answer.Entries[0] {
		if key != "id" && key != "source_id" && key != "attempts" {
			t.Errorf("entry carries %q; the listing names only id, source_id and attempts", key)
		}
	}
}

// TestDeadJobListingRefusesAnUnknownPipelineAndABadLimit checks that a bad request is answered before
// the service reads the dead-letter stream, and that an unknown pipeline is a 404.
func TestDeadJobListingRefusesAnUnknownPipelineAndABadLimit(t *testing.T) {
	cases := []struct {
		name, query string
		err         error
		status      int
		calls       int
	}{
		{name: "an unknown pipeline", query: "", err: fmt.Errorf("%w: %q", jobs.ErrNoNativePipeline, "other"), status: http.StatusNotFound, calls: 1},
		{name: "a limit of zero", query: "?limit=0", status: http.StatusBadRequest, calls: 0},
		{name: "a limit over the maximum", query: "?limit=201", status: http.StatusBadRequest, calls: 0},
		{name: "a limit that is not a number", query: "?limit=ten", status: http.StatusBadRequest, calls: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler, provider, _ := adminRouter(t, auth.RoleViewer)
			provider.nativePipelines = []string{testNativePipeline}
			provider.deadErr = tc.err
			session, _ := signInForAdmin(t, handler)

			recorder := nativeListing(handler, testNativePipeline, tc.query, session)
			if recorder.Code != tc.status {
				t.Fatalf("status = %d, want %d (body %s)", recorder.Code, tc.status, recorder.Body)
			}
			if provider.deadCalls != tc.calls {
				t.Errorf("the service was asked %d time(s), want %d", provider.deadCalls, tc.calls)
			}
		})
	}
}
