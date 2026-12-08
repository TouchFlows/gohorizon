package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	log := slog.New(slog.NewTextHandler(&logged, nil))
	provider := &stubProvider{report: health.Report{Status: "ok"}}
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
// assertion names, and the audit line records both the person and the token.
func TestAnAssertedOperatorMayRetryThroughAnOperatorToken(t *testing.T) {
	handler, tokens, logged := tokenRouterLogged(t)
	record, secret, key := keyedToken(t, tokens, auth.PermissionOperator)

	request := bearerHeaders(secret, assertionFor(t, key, record, "alice", "a-1"))
	recorder := postRetry(handler, request)
	if recorder.Code == http.StatusForbidden {
		t.Fatalf("an asserted operator was refused: %d %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(logged.String(), "delegated by token ci") {
		t.Fatalf("the audit line does not record the token that acted:\n%s", logged.String())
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
	handler, tokens, _ := tokenRouterLogged(t)
	record, secret, key := keyedToken(t, tokens, auth.PermissionOperator)
	headers := bearerHeaders(secret, assertionFor(t, key, record, "alice", "a-1"))

	if first := postRetry(handler, headers); first.Code == http.StatusForbidden {
		t.Fatalf("the first use was refused: %d %s", first.Code, first.Body.String())
	}
	second := postRetry(handler, headers)
	if second.Code != http.StatusForbidden || !strings.Contains(second.Body.String(), "delegated request refused") {
		t.Fatalf("a replayed assertion answered %d %s; want 403 delegated request refused", second.Code, second.Body.String())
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
