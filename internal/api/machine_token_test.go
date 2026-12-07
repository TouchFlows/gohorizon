package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gohorizon/gohorizon/internal/auth"
	"github.com/gohorizon/gohorizon/internal/health"
)

const machineInstance = "6f1d2c3e-4a5b-4c6d-8e7f-0a1b2c3d4e5f"

// tokenRouter is the authenticated router with a token store bound to machineInstance, and the store
// the test mints tokens into.
func tokenRouter(t *testing.T) (http.Handler, *auth.MachineTokens) {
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
		Users:  map[string]auth.User{"alice": {PasswordHash: hash, Role: auth.RoleOperator}},
		Key:    []byte("0123456789abcdef0123456789abcdef"),
		Tokens: tokens,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	provider := &stubProvider{report: health.Report{Status: "ok"}}
	return NewRouter(provider, log, WithAuth(store)), tokens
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
