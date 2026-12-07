package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// bearerRequest is a request that presents a machine token the way a client does.
func bearerRequest(secret string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	r.Header.Set("Authorization", "Bearer "+secret)
	return r
}

// storeWithTokens is the session store with a token store bound to the test instance.
func storeWithTokens(t *testing.T, now time.Time) (*Store, *MachineTokens) {
	t.Helper()
	tokens := openTokensAt(t, filepath.Join(t.TempDir(), "gohorizon.db"), testInstance, &now)
	store, err := New(Options{
		Users:  map[string]User{"alice": {PasswordHash: mustHash(t, "s3cret"), Role: RoleOperator}},
		Key:    []byte("0123456789abcdef0123456789abcdef"),
		Now:    func() time.Time { return now },
		Tokens: tokens,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return store, tokens
}

func TestABearerTokenIsAnsweredAsItsPermissionsRole(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	store, tokens := storeWithTokens(t, now)
	_, readSecret, err := tokens.Create(context.Background(), "dashboard", PermissionRead, "mark")
	if err != nil {
		t.Fatalf("Create read: %v", err)
	}
	_, operatorSecret, err := tokens.Create(context.Background(), "ci", PermissionOperator, "mark")
	if err != nil {
		t.Fatalf("Create operator: %v", err)
	}

	read, ok := store.Current(bearerRequest(readSecret))
	if !ok || read.Role != RoleViewer || !read.Machine {
		t.Fatalf("a read token was answered %+v, %v; want a viewer machine identity", read, ok)
	}
	operator, ok := store.Current(bearerRequest(operatorSecret))
	if !ok || operator.Role != RoleOperator || !operator.Machine {
		t.Fatalf("an operator token was answered %+v, %v; want an operator machine identity", operator, ok)
	}
}

// TestAWrongBearerDoesNotFallBackToASessionCookie: a request that presents a bearer header is
// answered by that header alone, so a valid session cookie riding along cannot rescue a bad token.
func TestAWrongBearerDoesNotFallBackToASessionCookie(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	store, _ := storeWithTokens(t, now)
	recorder := httptest.NewRecorder()
	identity, err := store.Authenticate(signInRequest(), "alice", "s3cret")
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if err := store.Start(recorder, signInRequest(), identity); err != nil {
		t.Fatalf("Start: %v", err)
	}

	r := bearerRequest("gho_not-a-real-token")
	for _, cookie := range recorder.Result().Cookies() {
		r.AddCookie(cookie)
	}
	if _, ok := store.Current(r); ok {
		t.Fatal("a refused bearer token was rescued by a valid session cookie")
	}
}

func TestWithoutATokenStoreABearerIsRefused(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	store := newTestStore(t, func() time.Time { return now })
	_, secret, err := openTokensAt(t, filepath.Join(t.TempDir(), "gohorizon.db"), testInstance, &now).
		Create(context.Background(), "ci", PermissionOperator, "mark")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if _, ok := store.Current(bearerRequest(secret)); ok {
		t.Fatal("a store with no token store accepted a bearer token")
	}
}
