package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gohorizon/gohorizon/internal/audit"
	"github.com/gohorizon/gohorizon/internal/auth"
	"github.com/gohorizon/gohorizon/internal/health"
)

const machineInstance = "6f1d2c3e-4a5b-4c6d-8e7f-0a1b2c3d4e5f"

// tokenRouter is the authenticated router with a token store bound to machineInstance, and the store
// the test mints tokens into.
func tokenRouter(t *testing.T) (http.Handler, *auth.MachineTokens) {
	t.Helper()
	handler, tokens, _ := tokenRouterLogged(t)
	return handler, tokens
}

// tokenRouterLogged is tokenRouter with its log kept, so a test can read the audit lines the refusal
// or the acceptance wrote. Alice is an operator and vera a viewer.
func tokenRouterLogged(t *testing.T) (http.Handler, *auth.MachineTokens, *bytes.Buffer) {
	t.Helper()
	hash, err := auth.HashPassword("s3cret")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	tokens, err := auth.OpenMachineTokens(filepath.Join(t.TempDir(), "gohorizon.db"), machineInstance)
	if err != nil {
		t.Fatalf("OpenMachineTokens: %v", err)
	}
	t.Cleanup(func() { _ = tokens.Close() })
	store, err := auth.New(auth.Options{
		Users: map[string]auth.User{
			"alice": {PasswordHash: hash, Role: auth.RoleOperator},
			"vera":  {PasswordHash: hash, Role: auth.RoleViewer},
		},
		Key:    []byte("0123456789abcdef0123456789abcdef"),
		Tokens: tokens,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var logged bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logged, nil))
	provider := &stubProvider{report: health.Report{Status: "ok"}, caps: descriptor()}
	return NewRouter(provider, log, WithAuth(store)), tokens, &logged
}

// assertionFor signs an assertion naming user, for the token record, with the key the test holds.
func assertionFor(t *testing.T, key ed25519.PrivateKey, record auth.TokenRecord, user, id string) string {
	t.Helper()
	now := time.Now()
	header, err := auth.SignAssertion(key, auth.Assertion{
		TokenID:    record.ID,
		InstanceID: machineInstance,
		User:       user,
		IssuedAt:   now.Unix(),
		ExpiresAt:  now.Add(auth.MaxAssertionLifetime).Unix(),
		ID:         id,
	})
	if err != nil {
		t.Fatalf("SignAssertion: %v", err)
	}
	return header
}

// keyedToken mints a token with a fresh assertion key and returns the key the test signs with.
func keyedToken(t *testing.T, tokens *auth.MachineTokens, permission string) (auth.TokenRecord, string, ed25519.PrivateKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	record, secret, err := tokens.CreateWithKey(context.Background(), "ci", permission, "mark", public)
	if err != nil {
		t.Fatalf("CreateWithKey: %v", err)
	}
	return record, secret, private
}

// requestWithHeaders sends a request with the given headers, from a fixed client address.
func requestWithHeaders(handler http.Handler, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request := httptest.NewRequest(method, target, reader)
	request.RemoteAddr = "192.0.2.10:5555"
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// getWithHeaders sends a GET with the given headers, from a fixed client address.
func getWithHeaders(handler http.Handler, target string, headers map[string]string) *httptest.ResponseRecorder {
	return requestWithHeaders(handler, http.MethodGet, target, "", headers)
}

// postRetry asks for a failed job's retry, which an operator may do and a viewer may not.
func postRetry(handler http.Handler, headers map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/failed/job-1/retry", strings.NewReader(""))
	request.RemoteAddr = "192.0.2.10:5555"
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func TestAReadTokenIsRefusedAnOperatorAction(t *testing.T) {
	handler, tokens := tokenRouter(t)
	_, secret, err := tokens.Create(context.Background(), "dashboard", auth.PermissionRead, "mark")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	recorder := postRetry(handler, map[string]string{"Authorization": "Bearer " + secret})
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "operator role required") {
		t.Fatalf("a read token answered %d %s; want 403 operator role required", recorder.Code, recorder.Body.String())
	}
}

// TestAnOperatorTokenIsRefusedOperatorActionsUntilAHumanIsAsserted: an operator token may hold the
// permission, but it acts for no person, so an operator action is refused with the reason, and the
// refusal is recorded. Nothing about the token's own check is what refuses it.
func TestAnOperatorTokenIsRefusedOperatorActionsUntilAHumanIsAsserted(t *testing.T) {
	handler, tokens := tokenRouter(t)
	_, secret, err := tokens.Create(context.Background(), "ci", auth.PermissionOperator, "mark")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	recorder := postRetry(handler, map[string]string{"Authorization": "Bearer " + secret})
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "no responsible human is asserted") {
		t.Fatalf("an operator token answered %d %s; want 403 with the responsible-human reason", recorder.Code, recorder.Body.String())
	}
}

// TestASessionStillNeedsItsCSRFToken: the exemption is for the token, not for requests in general.
func TestASessionStillNeedsItsCSRFToken(t *testing.T) {
	handler, _ := tokenRouter(t)
	signIn := httptest.NewRequest(http.MethodPost, "/api/v1/session", strings.NewReader(`{"name":"alice","password":"s3cret"}`))
	signIn.RemoteAddr = "192.0.2.10:5555"
	signIn.Header.Set("Content-Type", "application/json")
	signedIn := httptest.NewRecorder()
	handler.ServeHTTP(signedIn, signIn)
	if signedIn.Code != http.StatusOK {
		t.Fatalf("sign-in answered %d %s", signedIn.Code, signedIn.Body.String())
	}
	var sessionCookie *http.Cookie
	for _, cookie := range signedIn.Result().Cookies() {
		if cookie.Name == auth.SessionCookie {
			sessionCookie = cookie
		}
	}
	if sessionCookie == nil {
		t.Fatal("sign-in set no session cookie")
	}

	recorder := postRetry(handler, nil, sessionCookie)
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "CSRF token missing or mismatched") {
		t.Fatalf("a session without its CSRF token answered %d %s", recorder.Code, recorder.Body.String())
	}
}

// TestARevokedTokenIsRefusedAtTheNextRequest: a token the operator revoked stops working without a
// restart, because the check reads the store on every request.
func TestARevokedTokenIsRefusedAtTheNextRequest(t *testing.T) {
	handler, tokens := tokenRouter(t)
	record, secret, err := tokens.Create(context.Background(), "ci", auth.PermissionOperator, "mark")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := tokens.Revoke(context.Background(), record.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	recorder := postRetry(handler, map[string]string{"Authorization": "Bearer " + secret})
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("a revoked token answered %d %s; want 401", recorder.Code, recorder.Body.String())
	}
}

// TestAnAssertedOperatorMayRetryThroughAnOperatorToken: an operator token acts for the operator an
// assertion names, and one audit line records the person, the token and the target.
func TestAnAssertedOperatorMayRetryThroughAnOperatorToken(t *testing.T) {
	handler, tokens, logged := tokenRouterLogged(t)
	record, secret, key := keyedToken(t, tokens, auth.PermissionOperator)

	request := bearerHeaders(secret, assertionFor(t, key, record, "alice", "a-1"))
	recorder := postRetry(handler, request)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("an asserted operator answered %d %s; want 202", recorder.Code, recorder.Body.String())
	}

	var allowed []map[string]any
	for _, event := range auditRecords(t, logged) {
		if event["action"] == audit.ActionFailedJobRetry && event["outcome"] == audit.OutcomeAllowed {
			allowed = append(allowed, event)
		}
	}
	if len(allowed) != 1 {
		t.Fatalf("allowed failed-job-retry records = %d, want one:\n%s", len(allowed), logged.String())
	}
	line := allowed[0]
	if line["user"] != "alice" || line["role"] != auth.RoleOperator {
		t.Fatalf("record = %v, want alice as operator", line)
	}
	if detail := line["detail"]; detail != "queue unknown; delegated by token ci ("+record.ID+")" {
		t.Fatalf("detail = %v, want the target and the token on one line", detail)
	}
}

// TestATokenReadIsAuditedWithTheTokenAndTarget: every read authenticated by a machine token is a
// token-request audit line naming the token and the request target (docs/adr/0018).
func TestATokenReadIsAuditedWithTheTokenAndTarget(t *testing.T) {
	handler, tokens, logged := tokenRouterLogged(t)
	record, secret, err := tokens.Create(context.Background(), "dashboard", auth.PermissionRead, "mark")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	for _, target := range []string{"/api/v1/health", "/api/v1/session"} {
		recorder := getWithHeaders(handler, target, map[string]string{"Authorization": "Bearer " + secret})
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200 (body %s)", target, recorder.Code, recorder.Body)
		}
	}

	var reads []map[string]any
	for _, event := range auditRecords(t, logged) {
		if event["action"] == audit.ActionTokenRequest && event["outcome"] == audit.OutcomeAllowed {
			reads = append(reads, event)
		}
	}
	if len(reads) != 2 {
		t.Fatalf("allowed token-request records = %d, want one per read:\n%s", len(reads), logged.String())
	}
	for i, target := range []string{"/api/v1/health", "/api/v1/session"} {
		line := reads[i]
		if line["user"] != "token dashboard ("+record.ID+")" || line["role"] != auth.RoleViewer {
			t.Errorf("record = %v, want the read token as a viewer", line)
		}
		if line["method"] != http.MethodGet || line["path"] != target {
			t.Errorf("record = %v, want GET %s", line, target)
		}
		if line["address"] != "192.0.2.10" {
			t.Errorf("address = %v, want the client address", line["address"])
		}
	}
	if strings.Contains(logged.String(), secret) {
		t.Fatal("the audit log contains the token secret")
	}
}

// TestADelegatedTokenReadRecordsTheAssertedUserAndToken: a read with a valid assertion names the
// person as the actor and keeps the token in the detail.
func TestADelegatedTokenReadRecordsTheAssertedUserAndToken(t *testing.T) {
	handler, tokens, logged := tokenRouterLogged(t)
	record, secret, key := keyedToken(t, tokens, auth.PermissionRead)

	recorder := getWithHeaders(handler, "/api/v1/health", bearerHeaders(secret, assertionFor(t, key, record, "alice", "read-1")))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", recorder.Code, recorder.Body)
	}

	var read map[string]any
	for _, event := range auditRecords(t, logged) {
		if event["action"] == audit.ActionTokenRequest && event["outcome"] == audit.OutcomeAllowed {
			read = event
		}
	}
	if read == nil {
		t.Fatalf("no allowed token-request record:\n%s", logged.String())
	}
	if read["user"] != "alice" || read["role"] != auth.RoleViewer {
		t.Errorf("record = %v, want alice capped to viewer by the read token", read)
	}
	if detail, _ := read["detail"].(string); detail != "delegated by token ci ("+record.ID+")" {
		t.Errorf("detail = %q, want the token that acted", read["detail"])
	}
}

// TestSessionReadsAreNotAuditedAsTokenRequests: the dashboard polls reads with a cookie, and the
// contract covers machine tokens, not session reads.
func TestSessionReadsAreNotAuditedAsTokenRequests(t *testing.T) {
	handler, _, logged := tokenRouterLogged(t)
	signedIn := serve(handler, http.MethodPost, "/api/v1/session", `{"name":"alice","password":"s3cret"}`)
	if signedIn.Code != http.StatusOK {
		t.Fatalf("sign-in: status = %d", signedIn.Code)
	}
	cookie := sessionCookie(t, signedIn)
	if recorder := serve(handler, http.MethodGet, "/api/v1/health", "", cookie); recorder.Code != http.StatusOK {
		t.Fatalf("health: status = %d", recorder.Code)
	}
	for _, event := range auditRecords(t, logged) {
		if event["action"] == audit.ActionTokenRequest {
			t.Fatalf("a session read produced a token-request record: %v", event)
		}
	}
}

// TestRefusedBearerAttemptsAreAuditedWithoutTheSecret: a bearer credential that does not
// authenticate is recorded with its reason and, when the secret matched a token, the token name
// and id. The secret itself never enters the log.
func TestRefusedBearerAttemptsAreAuditedWithoutTheSecret(t *testing.T) {
	handler, tokens, logged := tokenRouterLogged(t)
	unknownSecret := "gho_unknown-secret"
	if recorder := getWithHeaders(handler, "/api/v1/health", map[string]string{"Authorization": "Bearer " + unknownSecret}); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("unknown bearer on health: status = %d, want 401", recorder.Code)
	}

	record, revokedSecret, err := tokens.Create(context.Background(), "ci", auth.PermissionRead, "mark")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := tokens.Revoke(context.Background(), record.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if recorder := getWithHeaders(handler, "/api/v1/health", map[string]string{"Authorization": "Bearer " + revokedSecret}); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("revoked bearer on health: status = %d, want 401", recorder.Code)
	}
	if recorder := getWithHeaders(handler, "/api/v1/session", map[string]string{"Authorization": "Bearer " + unknownSecret}); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("unknown bearer on session: status = %d, want 401", recorder.Code)
	}

	var refused []map[string]any
	for _, event := range auditRecords(t, logged) {
		if event["action"] == audit.ActionTokenRequest && event["outcome"] == audit.OutcomeRefused {
			refused = append(refused, event)
		}
	}
	if len(refused) != 3 {
		t.Fatalf("refused token-request records = %d, want one per refused attempt:\n%s", len(refused), logged.String())
	}

	unknown := refused[0]
	if unknown["detail"] != "unknown token" || unknown["method"] != http.MethodGet || unknown["path"] != "/api/v1/health" {
		t.Errorf("record = %v, want an unknown-token refusal for GET /api/v1/health", unknown)
	}
	if _, hasUser := unknown["user"]; hasUser {
		t.Errorf("an unknown token carries a user: %v", unknown)
	}
	if _, hasRole := unknown["role"]; hasRole {
		t.Errorf("a refused bearer carries a role: %v", unknown)
	}

	revoked := refused[1]
	if revoked["detail"] != "token revoked" || revoked["user"] != "token ci ("+record.ID+")" {
		t.Errorf("record = %v, want a revoked refusal naming the token", revoked)
	}
	if revoked["address"] != "192.0.2.10" {
		t.Errorf("address = %v, want the client address", revoked["address"])
	}
	if refused[2]["path"] != "/api/v1/session" || refused[2]["detail"] != "unknown token" {
		t.Errorf("record = %v, want the session route's refusal", refused[2])
	}
	if strings.Contains(logged.String(), unknownSecret) || strings.Contains(logged.String(), revokedSecret) {
		t.Fatal("the audit log contains a bearer secret")
	}
}

// TestRefusedBearerOnSessionActionsIsAudited: POST and DELETE /api/v1/session record a refused
// bearer credential as token-request. POST answers it like GET does and does not sign in;
// DELETE still clears the cookie and answers 204.
func TestRefusedBearerOnSessionActionsIsAudited(t *testing.T) {
	handler, tokens, logged := tokenRouterLogged(t)
	unknownSecret := "gho_unknown-secret"
	record, revokedSecret, err := tokens.Create(context.Background(), "ci", auth.PermissionRead, "mark")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := tokens.Revoke(context.Background(), record.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	if recorder := requestWithHeaders(handler, http.MethodDelete, "/api/v1/session", "", map[string]string{"Authorization": "Bearer " + unknownSecret}); recorder.Code != http.StatusNoContent {
		t.Fatalf("unknown bearer on DELETE /session: status = %d, want 204", recorder.Code)
	}
	if recorder := requestWithHeaders(handler, http.MethodDelete, "/api/v1/session", "", map[string]string{"Authorization": "Bearer " + revokedSecret}); recorder.Code != http.StatusNoContent {
		t.Fatalf("revoked bearer on DELETE /session: status = %d, want 204", recorder.Code)
	}

	const credentials = `{"name":"alice","password":"s3cret"}`
	get := getWithHeaders(handler, "/api/v1/session", map[string]string{"Authorization": "Bearer " + unknownSecret})
	post := requestWithHeaders(handler, http.MethodPost, "/api/v1/session", credentials, map[string]string{"Authorization": "Bearer " + unknownSecret})
	if post.Code != http.StatusUnauthorized || post.Body.String() != get.Body.String() || post.Header().Get("Cache-Control") != get.Header().Get("Cache-Control") {
		t.Fatalf("unknown bearer on POST /session answered %d %s (cache %q); want the GET answer %d %s (cache %q)",
			post.Code, post.Body.String(), post.Header().Get("Cache-Control"), get.Code, get.Body.String(), get.Header().Get("Cache-Control"))
	}
	for _, cookie := range post.Result().Cookies() {
		if cookie.Name == auth.SessionCookie && cookie.Value != "" {
			t.Fatalf("a refused bearer on sign-in set a session cookie: %v", cookie)
		}
	}
	if recorder := requestWithHeaders(handler, http.MethodPost, "/api/v1/session", credentials, map[string]string{"Authorization": "Bearer " + revokedSecret}); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("revoked bearer on POST /session: status = %d, want 401", recorder.Code)
	}

	for _, event := range auditRecords(t, logged) {
		if event["action"] == audit.ActionSignIn && event["outcome"] == audit.OutcomeAllowed {
			t.Fatalf("a refused bearer still signed in: %v", event)
		}
	}
	var refused []map[string]any
	for _, event := range auditRecords(t, logged) {
		if event["action"] == audit.ActionTokenRequest && event["outcome"] == audit.OutcomeRefused {
			refused = append(refused, event)
		}
	}
	if len(refused) != 5 {
		t.Fatalf("refused token-request records = %d, want one per attempt:\n%s", len(refused), logged.String())
	}
	want := []struct {
		method, detail, user string
	}{
		{http.MethodDelete, "unknown token", ""},
		{http.MethodDelete, "token revoked", tokenLabel("ci", record.ID)},
		{http.MethodGet, "unknown token", ""},
		{http.MethodPost, "unknown token", ""},
		{http.MethodPost, "token revoked", tokenLabel("ci", record.ID)},
	}
	for i, tc := range want {
		line := refused[i]
		if line["method"] != tc.method || line["path"] != "/api/v1/session" || line["detail"] != tc.detail {
			t.Errorf("record = %v, want %s /api/v1/session refused with %q", line, tc.method, tc.detail)
		}
		if tc.user == "" {
			if _, hasUser := line["user"]; hasUser {
				t.Errorf("an unknown token carries a user: %v", line)
			}
		} else if line["user"] != tc.user {
			t.Errorf("record = %v, want user %q", line, tc.user)
		}
	}
	if strings.Contains(logged.String(), unknownSecret) || strings.Contains(logged.String(), revokedSecret) {
		t.Fatal("the audit log contains a bearer secret")
	}
}

// TestAViewerNamedInAnAssertionIsRefusedAnOperatorAction: naming a viewer does not make an operator
// token an operator for that person.
func TestAViewerNamedInAnAssertionIsRefusedAnOperatorAction(t *testing.T) {
	handler, tokens, _ := tokenRouterLogged(t)
	record, secret, key := keyedToken(t, tokens, auth.PermissionOperator)

	recorder := postRetry(handler, bearerHeaders(secret, assertionFor(t, key, record, "vera", "a-1")))
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "operator role required") {
		t.Fatalf("a named viewer answered %d %s; want 403 operator role required", recorder.Code, recorder.Body.String())
	}
}

// TestAReadTokenCannotBeLiftedByAnAssertion: the token's own permission caps the delegated role too.
func TestAReadTokenCannotBeLiftedByAnAssertion(t *testing.T) {
	handler, tokens, _ := tokenRouterLogged(t)
	record, secret, key := keyedToken(t, tokens, auth.PermissionRead)

	recorder := postRetry(handler, bearerHeaders(secret, assertionFor(t, key, record, "alice", "a-1")))
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "operator role required") {
		t.Fatalf("a read token with an operator named answered %d %s; want 403 operator role required", recorder.Code, recorder.Body.String())
	}
}

// TestAnAssertionCannotBeUsedTwice: the second request with the same assertion is refused, and the
// refusal says nothing about the user.
func TestAnAssertionCannotBeUsedTwice(t *testing.T) {
	handler, tokens, logged := tokenRouterLogged(t)
	record, secret, key := keyedToken(t, tokens, auth.PermissionOperator)
	headers := bearerHeaders(secret, assertionFor(t, key, record, "alice", "a-1"))

	if first := postRetry(handler, headers); first.Code != http.StatusAccepted {
		t.Fatalf("the first use was refused: %d %s", first.Code, first.Body.String())
	}
	second := postRetry(handler, headers)
	if second.Code != http.StatusForbidden || !strings.Contains(second.Body.String(), "delegated request refused") {
		t.Fatalf("a replayed assertion answered %d %s; want 403 delegated request refused", second.Code, second.Body.String())
	}
	var refused map[string]any
	for _, event := range auditRecords(t, logged) {
		if event["action"] == audit.ActionFailedJobRetry && event["outcome"] == audit.OutcomeRefused {
			refused = event
		}
	}
	if refused == nil || refused["user"] != "alice" || refused["role"] != auth.RoleOperator {
		t.Fatalf("refusal record = %v, want alice as operator", refused)
	}
	if detail := refused["detail"]; detail != "the assertion id was already used; delegated by token ci ("+record.ID+")" {
		t.Fatalf("detail = %v, want the reason and the token on one line", detail)
	}
}

// TestAnAssertionForAnUnconfiguredUserIsRefusedWithoutNamingIt: the caller learns the request was
// refused and not which users exist; the audit line says why.
func TestAnAssertionForAnUnconfiguredUserIsRefusedWithoutNamingIt(t *testing.T) {
	handler, tokens, logged := tokenRouterLogged(t)
	record, secret, key := keyedToken(t, tokens, auth.PermissionOperator)

	recorder := postRetry(handler, bearerHeaders(secret, assertionFor(t, key, record, "mallory", "a-1")))
	if recorder.Code != http.StatusForbidden || strings.Contains(recorder.Body.String(), "mallory") {
		t.Fatalf("an unconfigured user answered %d %s; want 403 without the name", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(logged.String(), "not configured") {
		t.Fatalf("the audit line does not say why the assertion was refused:\n%s", logged.String())
	}
}

// bearerHeaders is the header set of a request made with a token and an assertion.
func bearerHeaders(secret, assertion string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + secret, auth.AssertionHeader: assertion}
}
