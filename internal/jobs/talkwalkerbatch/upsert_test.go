package talkwalkerbatch

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gohorizon/gohorizon/pkg/jobs"
)

const (
	testProject = "a50bfc65-7743-4e4b-80a6-9beed19eb199"
	testToken   = "secret-token-value"
)

// fakeTalkwalker answers uploads with the reply the test sets, and records what it was sent.
type fakeTalkwalker struct {
	mu       sync.Mutex
	status   int
	reply    string
	bodies   []string
	requests []*http.Request
	query    []string
}

func (f *fakeTalkwalker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	reader, err := gzip.NewReader(bytes.NewReader(raw))
	body := ""
	if err == nil {
		decoded, _ := io.ReadAll(reader)
		body = string(decoded)
	}
	f.mu.Lock()
	f.bodies = append(f.bodies, body)
	f.requests = append(f.requests, r)
	f.query = append(f.query, r.URL.RawQuery)
	status, answer := f.status, f.reply
	f.mu.Unlock()
	if status == 0 {
		status = http.StatusOK
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, answer)
}

func newUpserter(t *testing.T, server *httptest.Server) *Upserter {
	t.Helper()
	upserter, err := New(Config{BaseURL: server.URL + "/api/v2/docs/p/", Project: testProject, AccessToken: testToken})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return upserter
}

// envelopeFor is a job whose payload is the upsert wrapper the bots app stores.
func envelopeFor(url string) jobs.Envelope {
	payload, _ := json.Marshal(map[string]any{"upsert": map[string]any{"url": url, "title": "a message", "provider": "zapier_discord"}})
	return jobs.Envelope{
		ProtocolVersion: jobs.Version,
		JobID:           "01J0000000000000000000000",
		Application:     "bots",
		Pipeline:        "talkwalker-customer",
		Handler:         "talkwalker.upsert",
		IdempotencyKey:  url,
		Payload:         payload,
	}
}

func resultFor(url, status, message string) string {
	return `{"status_code":"` + status + `","status_message":"` + message + `","url":"` + url + `"}`
}

func answer(status, message string, docs ...string) string {
	return `{"status_code":"` + status + `","status_message":"` + message + `","result_searchdoc":[` + strings.Join(docs, ",") + `]}`
}

func outcomesOf(t *testing.T, upserter *Upserter, batch ...jobs.Envelope) []jobs.Outcome {
	t.Helper()
	return upserter.HandleBatch(context.Background(), batch)
}

func TestTheBatchIsOneGzippedArrayOfTheStoredPayloads(t *testing.T) {
	fake := &fakeTalkwalker{reply: answer("0", "OK", resultFor("https://example.com/a", "0", "OK"), resultFor("https://example.com/b", "0", "OK"))}
	server := httptest.NewServer(fake)
	defer server.Close()
	batch := []jobs.Envelope{envelopeFor("https://example.com/a"), envelopeFor("https://example.com/b")}

	outcomes := outcomesOf(t, newUpserter(t, server), batch...)

	if len(fake.bodies) != 1 {
		t.Fatalf("requests = %d, want one request for the batch", len(fake.bodies))
	}
	want := "[" + string(batch[0].Payload) + ",\n" + string(batch[1].Payload) + "]"
	if fake.bodies[0] != want {
		t.Errorf("body = %q, want the payloads joined as the bots app joins them: %q", fake.bodies[0], want)
	}
	if got := fake.requests[0].Header.Get("Content-Encoding"); got != "gzip" {
		t.Errorf("Content-Encoding = %q, want gzip", got)
	}
	if query := fake.query[0]; !strings.Contains(query, "annotate=sentiment") || !strings.Contains(query, "access_token="+testToken) {
		t.Errorf("query = %q, want the sentiment annotation and the access token", query)
	}
	if path := fake.requests[0].URL.Path; path != "/api/v2/docs/p/"+testProject {
		t.Errorf("path = %q, want the project's documents endpoint", path)
	}
	for i, outcome := range outcomes {
		if outcome.Result != jobs.Ack {
			t.Errorf("outcome %d = %v, want Ack for a document Talkwalker stored", i, outcome.Result)
		}
	}
}

func TestPerDocumentStatusesDecideEachEnvelope(t *testing.T) {
	fake := &fakeTalkwalker{reply: answer("49", "Bulk partially failed",
		resultFor("https://example.com/a", "0", "OK"),
		resultFor("https://example.com/b", "2", "Search Execution Exception"),
		resultFor("https://example.com/c", "16", "Does not match any topic or channels"),
		resultFor("https://example.com/d", "99", "Document invalid"),
	)}
	server := httptest.NewServer(fake)
	defer server.Close()
	batch := []jobs.Envelope{
		envelopeFor("https://example.com/a"), envelopeFor("https://example.com/b"),
		envelopeFor("https://example.com/c"), envelopeFor("https://example.com/d"),
	}

	outcomes := outcomesOf(t, newUpserter(t, server), batch...)

	want := []jobs.Result{jobs.Ack, jobs.Retry, jobs.Discard, jobs.Discard}
	for i, result := range want {
		if outcomes[i].Result != result {
			t.Errorf("outcome %d = %v (%v), want %v", i, outcomes[i].Result, outcomes[i].Err, result)
		}
	}
	if !strings.Contains(outcomes[2].Err.Error(), "does not match") && !strings.Contains(outcomes[2].Err.Error(), "no topic") {
		t.Errorf("topic miss reason = %v, want it to say no topic matches", outcomes[2].Err)
	}
}

func TestADocumentTalkwalkerDoesNotReportIsRetried(t *testing.T) {
	fake := &fakeTalkwalker{reply: answer("0", "OK", resultFor("https://example.com/a", "0", "OK"))}
	server := httptest.NewServer(fake)
	defer server.Close()

	outcomes := outcomesOf(t, newUpserter(t, server), envelopeFor("https://example.com/a"), envelopeFor("https://example.com/b"))

	if outcomes[0].Result != jobs.Ack || outcomes[1].Result != jobs.Retry {
		t.Errorf("outcomes = %v, %v; want Ack for the reported document and Retry for the one it omitted", outcomes[0].Result, outcomes[1].Result)
	}
}

func TestADuplicateURLTakesItsResultsInOrder(t *testing.T) {
	fake := &fakeTalkwalker{reply: answer("49", "Bulk partially failed",
		resultFor("https://example.com/a", "0", "OK"),
		resultFor("https://example.com/a", "2", "Search Execution Exception"),
	)}
	server := httptest.NewServer(fake)
	defer server.Close()

	outcomes := outcomesOf(t, newUpserter(t, server), envelopeFor("https://example.com/a"), envelopeFor("https://example.com/a"))

	if outcomes[0].Result != jobs.Ack || outcomes[1].Result != jobs.Retry {
		t.Errorf("outcomes = %v, %v; want the first result for the first envelope and the second for the second", outcomes[0].Result, outcomes[1].Result)
	}
}

func TestTransientStatusesRetryTheWholeBatch(t *testing.T) {
	for _, status := range []int{http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		fake := &fakeTalkwalker{status: status, reply: `{}`}
		server := httptest.NewServer(fake)
		outcomes := outcomesOf(t, newUpserter(t, server), envelopeFor("https://example.com/a"), envelopeFor("https://example.com/b"))
		server.Close()
		for i, outcome := range outcomes {
			if outcome.Result != jobs.Retry {
				t.Errorf("HTTP %d: outcome %d = %v, want Retry", status, i, outcome.Result)
			}
		}
	}
}

func TestAnOrdinaryRejectionDiscardsTheWholeBatch(t *testing.T) {
	fake := &fakeTalkwalker{status: http.StatusBadRequest, reply: `{"status_code":"5","status_message":"bad request"}`}
	server := httptest.NewServer(fake)
	defer server.Close()

	outcomes := outcomesOf(t, newUpserter(t, server), envelopeFor("https://example.com/a"))

	if outcomes[0].Result != jobs.Discard {
		t.Errorf("outcome = %v, want Discard: the same body would be refused again", outcomes[0].Result)
	}
}

func TestAProjectRefusalIsRetriedNotDiscarded(t *testing.T) {
	cases := map[string]*fakeTalkwalker{
		"as HTTP 403 with status 11": &fakeTalkwalker{status: http.StatusForbidden, reply: `{"status_code":"11","status_message":"No such application linked"}`},
		"as a 2xx with status 10":    &fakeTalkwalker{reply: `{"status_code":"10","status_message":"project not active"}`},
	}
	for name, fake := range cases {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(fake)
			defer server.Close()

			outcomes := outcomesOf(t, newUpserter(t, server), envelopeFor("https://example.com/a"))

			if outcomes[0].Result != jobs.Retry || !strings.Contains(outcomes[0].Err.Error(), "project refused") {
				t.Errorf("outcome = %v (%v), want a Retry that names the project refusal", outcomes[0].Result, outcomes[0].Err)
			}
		})
	}
}

func TestAnUnrecognisedAnswerIsRetried(t *testing.T) {
	cases := map[string]*fakeTalkwalker{
		"an HTML page":                   &fakeTalkwalker{reply: "<html>gateway</html>"},
		"a JSON answer without a status": &fakeTalkwalker{reply: `{"result_searchdoc":[]}`},
		"status OK without per-document": &fakeTalkwalker{reply: `{"status_code":"0","status_message":"OK"}`},
		"a non-zero status without docs": &fakeTalkwalker{reply: `{"status_code":"49","status_message":"Bulk partially failed"}`},
	}
	for name, fake := range cases {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(fake)
			defer server.Close()

			outcomes := outcomesOf(t, newUpserter(t, server), envelopeFor("https://example.com/a"))

			if outcomes[0].Result != jobs.Retry {
				t.Errorf("outcome = %v (%v), want Retry: nothing confirms the document was stored", outcomes[0].Result, outcomes[0].Err)
			}
		})
	}
}

func TestADocumentWithoutAnURLIsDiscardedBeforeTheRequest(t *testing.T) {
	fake := &fakeTalkwalker{reply: answer("0", "OK", resultFor("https://example.com/b", "0", "OK"))}
	server := httptest.NewServer(fake)
	defer server.Close()
	noURL := jobs.Envelope{Payload: json.RawMessage(`{"upsert":{"title":"no url"}}`)}

	outcomes := outcomesOf(t, newUpserter(t, server), noURL, envelopeFor("https://example.com/b"))

	if outcomes[0].Result != jobs.Discard {
		t.Errorf("outcome 0 = %v, want Discard for a payload with no url", outcomes[0].Result)
	}
	if len(fake.bodies) != 1 || strings.Contains(fake.bodies[0], "no url") {
		t.Errorf("the request carried %q; the invalid payload must not be sent", fake.bodies)
	}
}

func TestTheTokenNeverAppearsInAnError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	upserter := newUpserter(t, server)
	server.Close()

	outcomes := outcomesOf(t, upserter, envelopeFor("https://example.com/a"))

	if outcomes[0].Result != jobs.Retry {
		t.Fatalf("outcome = %v, want Retry for a transport failure", outcomes[0].Result)
	}
	if message := outcomes[0].Err.Error(); strings.Contains(message, testToken) {
		t.Errorf("error %q carries the access token", message)
	}
}

func TestTheAttemptContextBoundsTheUpload(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	started := time.Now()
	outcomes := newUpserter(t, server).HandleBatch(ctx, []jobs.Envelope{envelopeFor("https://example.com/a")})

	if outcomes[0].Result != jobs.Retry {
		t.Errorf("outcome = %v, want Retry when the attempt ends mid-upload", outcomes[0].Result)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Errorf("the upload outlived its attempt: %s", elapsed)
	}
}

func TestNewRefusesAnIncompleteConfig(t *testing.T) {
	complete := Config{BaseURL: "https://example.test/docs/p/", Project: testProject, AccessToken: testToken}
	for name, mutate := range map[string]func(*Config){
		"no base url": func(c *Config) { c.BaseURL = "" },
		"no project":  func(c *Config) { c.Project = "" },
		"no token":    func(c *Config) { c.AccessToken = "" },
	} {
		t.Run(name, func(t *testing.T) {
			config := complete
			mutate(&config)
			if _, err := New(config); err == nil {
				t.Error("New accepted an incomplete config")
			}
		})
	}
	if _, err := New(complete); err != nil {
		t.Errorf("New refused a complete config: %v", err)
	}
}
