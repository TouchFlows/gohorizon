// Package talkwalkerbatch uploads Talkwalker documents in batches, as a batch handler of the job runner.
//
// It is the transport half of the batch proof (docs/architecture/talkwalker-batch-proof-plan.md §3.1 and §2). The
// producer builds each document, as the bots app does, and stores the upsert wrapper as the envelope's payload. This
// package joins the payloads into one array, gzips it, posts it, and turns Talkwalker's answer into one outcome per
// envelope.
package talkwalkerbatch

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gohorizon/gohorizon/pkg/jobs"
)

// DefaultTimeout bounds one upload's HTTP request. It must stay below the runner's claim window, so a
// batch that is still uploading is never reclaimed (plan §4.5 and §6 item 1).
const DefaultTimeout = 60 * time.Second

// maxResponseBytes bounds how much of Talkwalker's answer is read. A batch of 100 documents is answered in a few
// kilobytes, so anything larger is not a normal answer.
const maxResponseBytes = 16 << 20

// Talkwalker's status codes, as the bots app classifies them (talkwalker.upserts.processor.ts).
const (
	statusOK                   = "0"
	statusSearchExecution      = "2"
	statusProjectRefusedFirst  = "10"
	statusProjectRefusedSecond = "11"
	statusNoTopicMatch         = "16"
	redactedToken              = "REDACTED"
	userAgent                  = "GoHorizon Talkwalker connector"
	annotateQuery              = "annotate=sentiment"
	acceptHeader               = "*/*"
)

// Config is what the connector needs to reach one Talkwalker project.
type Config struct {
	// BaseURL is the documents endpoint without the project id, ending in a slash, as the bots app's
	// project rows store it (for example https://api.talkwalker.com/api/v2/docs/p/).
	BaseURL string
	// Project is the Talkwalker project id the batch is uploaded to.
	Project string
	// AccessToken is the project's token. It is sent in the query string, as Talkwalker requires, and it is
	// removed from every error this package returns.
	AccessToken string
	// Client is the HTTP client for uploads. Nil takes a client whose timeout is DefaultTimeout.
	Client *http.Client
}

// Upserter uploads batches of Talkwalker documents. It implements jobs.BatchHandler.
type Upserter struct {
	endpoint string
	token    string
	client   *http.Client
}

// New validates the configuration and returns an Upserter.
func New(config Config) (*Upserter, error) {
	if config.BaseURL == "" {
		return nil, errors.New("talkwalker upserter requires a base URL")
	}
	if config.Project == "" {
		return nil, errors.New("talkwalker upserter requires a project")
	}
	if config.AccessToken == "" {
		return nil, errors.New("talkwalker upserter requires an access token")
	}
	client := config.Client
	if client == nil {
		client = &http.Client{Timeout: DefaultTimeout}
	}
	return &Upserter{
		endpoint: strings.TrimSuffix(config.BaseURL, "/") + "/" + url.PathEscape(config.Project),
		token:    config.AccessToken,
		client:   client,
	}, nil
}

// HandleBatch uploads the batch as one request and returns one outcome per envelope, in order.
//
// An envelope whose payload has no upsert url is discarded before the request, because nothing can match its
// answer. The rest are sent together. Talkwalker answers per document, and each document's answer decides its
// envelope's outcome. A failure of the request as a whole is the outcome of every envelope in it.
func (u *Upserter) HandleBatch(ctx context.Context, batch []jobs.Envelope) []jobs.Outcome {
	outcomes := make([]jobs.Outcome, len(batch))

	type sent struct {
		index   int
		url     string
		payload json.RawMessage
	}
	var documents []sent
	for i, envelope := range batch {
		documentURL, err := upsertURL(envelope.Payload)
		if err != nil {
			outcomes[i] = jobs.Outcome{Result: jobs.Discard, Err: err}
			continue
		}
		documents = append(documents, sent{index: i, url: documentURL, payload: envelope.Payload})
	}
	if len(documents) == 0 {
		return outcomes
	}

	payloads := make([]json.RawMessage, len(documents))
	for i, document := range documents {
		payloads[i] = document.payload
	}
	reply, failure := u.send(ctx, payloads)
	if failure != nil {
		for _, document := range documents {
			outcomes[document.index] = *failure
		}
		return outcomes
	}

	// Results are matched by url, and a url that appears twice in the batch takes its results in order.
	results := make(map[string][]searchDocument)
	for _, result := range reply.ResultSearchdoc {
		results[result.URL] = append(results[result.URL], result)
	}
	for _, document := range documents {
		list := results[document.url]
		if len(list) == 0 {
			outcomes[document.index] = jobs.Outcome{
				Result: jobs.Retry,
				Err:    fmt.Errorf("talkwalker did not report on document %s in the batch's answer", document.url),
			}
			continue
		}
		results[document.url] = list[1:]
		outcomes[document.index] = list[0].outcome()
	}
	return outcomes
}

// send posts the batch. A non-nil failure is the outcome of every envelope in it; a nil failure means the reply
// is one Talkwalker answered with per-document results.
func (u *Upserter) send(ctx context.Context, payloads []json.RawMessage) (*reply, *jobs.Outcome) {
	body, err := gzipBatch(payloads)
	if err != nil {
		return nil, &jobs.Outcome{Result: jobs.Retry, Err: fmt.Errorf("the batch could not be compressed: %w", err)}
	}

	requestURL := u.endpoint + "?" + annotateQuery + "&access_token=" + url.QueryEscape(u.token)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, requestURL, bytes.NewReader(body))
	if err != nil {
		return nil, &jobs.Outcome{Result: jobs.Retry, Err: u.redact(fmt.Errorf("the upload request could not be built: %w", err))}
	}
	request.Header.Set("Accept", acceptHeader)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Content-Encoding", "gzip")
	request.Header.Set("User-Agent", userAgent)
	request.Header.Set("X-Request-Id", newRequestID())

	response, err := u.client.Do(request)
	if err != nil {
		return nil, &jobs.Outcome{Result: jobs.Retry, Err: u.redact(fmt.Errorf("upload failed: %w", err))}
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes))
	if err != nil {
		return nil, &jobs.Outcome{Result: jobs.Retry, Err: u.redact(fmt.Errorf("upload answer could not be read: %w", err))}
	}

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		// 408, 429 and 5xx can succeed later. The rest of 4xx is the request itself being refused, so the same body
		// would be refused again: it is discarded, as the bots app fails it.
		if response.StatusCode == http.StatusRequestTimeout || response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500 {
			return nil, &jobs.Outcome{Result: jobs.Retry, Err: fmt.Errorf("upload rejected with HTTP %d", response.StatusCode)}
		}
		// The project refusal is measured as HTTP 403 with status 11 in the body. It is read whatever the content type
		// claims, because no header has been recorded for it.
		if message, refused := projectRefusal(raw); refused {
			return nil, &jobs.Outcome{Result: jobs.Retry, Err: fmt.Errorf("project refused by talkwalker: %s", message)}
		}
		return nil, &jobs.Outcome{Result: jobs.Discard, Err: fmt.Errorf("upload rejected with HTTP %d (not retried)", response.StatusCode)}
	}

	var answer reply
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, &jobs.Outcome{Result: jobs.Retry, Err: fmt.Errorf("unrecognised upload answer (HTTP %d)", response.StatusCode)}
	}
	code := statusText(answer.StatusCode)
	if code == "" {
		return nil, &jobs.Outcome{Result: jobs.Retry, Err: fmt.Errorf("unrecognised upload answer (HTTP %d): no status code", response.StatusCode)}
	}
	if code == statusProjectRefusedFirst || code == statusProjectRefusedSecond {
		return nil, &jobs.Outcome{Result: jobs.Retry, Err: fmt.Errorf("project refused by talkwalker: %s", answer.StatusMessage)}
	}
	// A status other than OK is only usable with per-document results. Without them there is no evidence that any
	// document was stored.
	if code != statusOK && answer.ResultSearchdoc == nil {
		return nil, &jobs.Outcome{Result: jobs.Retry, Err: fmt.Errorf("upload answer with status %s carried no per-document results", code)}
	}
	// A status of OK without per-document results is not evidence either: it is retried, where the bots app
	// treats it as delivered.
	if answer.ResultSearchdoc == nil {
		return nil, &jobs.Outcome{Result: jobs.Retry, Err: errors.New("upload answer carried no per-document results")}
	}
	return &answer, nil
}

// reply is Talkwalker's answer to one upload.
type reply struct {
	StatusCode      json.RawMessage  `json:"status_code"`
	StatusMessage   string           `json:"status_message"`
	ResultSearchdoc []searchDocument `json:"result_searchdoc"`
}

// searchDocument is one document's answer.
type searchDocument struct {
	StatusCode    json.RawMessage `json:"status_code"`
	StatusMessage string          `json:"status_message"`
	URL           string          `json:"url"`
}

// outcome decides one document's envelope from its answer.
func (d searchDocument) outcome() jobs.Outcome {
	code := statusText(d.StatusCode)
	switch code {
	case statusOK:
		return jobs.Outcome{Result: jobs.Ack}
	case statusSearchExecution:
		// Talkwalker failed to run the search for this document, so it is not a rejected document.
		return jobs.Outcome{Result: jobs.Retry, Err: fmt.Errorf("talkwalker search execution failed: %s", d.StatusMessage)}
	case statusNoTopicMatch:
		return jobs.Outcome{Result: jobs.Discard, Err: fmt.Errorf("no topic of the project matches the document: %s", d.StatusMessage)}
	default:
		return jobs.Outcome{Result: jobs.Discard, Err: fmt.Errorf("talkwalker refused the document with status %s: %s", code, d.StatusMessage)}
	}
}

// upsertURL reads the document's url from its upsert wrapper, the form the bots app stores.
func upsertURL(payload json.RawMessage) (string, error) {
	var wrapper struct {
		Upsert *struct {
			URL string `json:"url"`
		} `json:"upsert"`
	}
	if err := json.Unmarshal(payload, &wrapper); err != nil {
		return "", fmt.Errorf("payload is not an upsert: %w", err)
	}
	if wrapper.Upsert == nil || wrapper.Upsert.URL == "" {
		return "", errors.New("payload has no upsert url, so its answer cannot be matched")
	}
	return wrapper.Upsert.URL, nil
}

// gzipBatch joins the payloads as the bots app does: one JSON array, each document on its own line, then gzips it.
func gzipBatch(payloads []json.RawMessage) ([]byte, error) {
	parts := make([][]byte, len(payloads))
	for i, payload := range payloads {
		parts[i] = payload
	}
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	if _, err := writer.Write([]byte("[")); err != nil {
		return nil, err
	}
	if _, err := writer.Write(bytes.Join(parts, []byte(",\n"))); err != nil {
		return nil, err
	}
	if _, err := writer.Write([]byte("]")); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// projectRefusal reports whether an answer is Talkwalker's project refusal, and its message.
func projectRefusal(raw []byte) (string, bool) {
	var answer reply
	if err := json.Unmarshal(raw, &answer); err != nil {
		return "", false
	}
	code := statusText(answer.StatusCode)
	if code != statusProjectRefusedFirst && code != statusProjectRefusedSecond {
		return "", false
	}
	return answer.StatusMessage, true
}

// statusText reads a status code that Talkwalker sends either as a number or as a string.
func statusText(raw json.RawMessage) string {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return ""
	}
	if strings.HasPrefix(text, `"`) {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return ""
		}
		return value
	}
	return text
}

// redact removes the access token from an error, because the request URL carries it and an error from the HTTP
// client includes the URL.
func (u *Upserter) redact(err error) error {
	message := strings.ReplaceAll(err.Error(), u.token, redactedToken)
	message = strings.ReplaceAll(message, url.QueryEscape(u.token), redactedToken)
	return errors.New(message)
}

// newRequestID returns a random id for the request, so a batch can be found in Talkwalker's logs.
func newRequestID() string {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "unavailable"
	}
	return hex.EncodeToString(id[:])
}
