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

func TestBearerReportsWhyCredentialWasRefused(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	storage := filepath.Join(t.TempDir(), "gohorizon.db")
	tokens := openTokensAt(t, storage, testInstance, &now)
	store, err := New(Options{
		Users:  map[string]User{"alice": {PasswordHash: mustHash(t, "s3cret"), Role: RoleOperator}},
		Key:    []byte("0123456789abcdef0123456789abcdef"),
		Now:    func() time.Time { return now },
		Tokens: tokens,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	request := func(header string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		if header != "" {
			r.Header.Set("Authorization", header)
		}
		return r
	}

	if got := store.Bearer(request("")); got.Presented || got.OK {
		t.Fatalf("no bearer header = %+v, want not presented", got)
	}

	empty := store.Bearer(request("Bearer    "))
	if !empty.Presented || empty.OK || empty.Reason != "empty bearer token" {
		t.Fatalf("empty bearer = %+v, want an empty-token refusal", empty)
	}

	notToken := store.Bearer(request("Bearer not-a-token"))
	if !notToken.Presented || notToken.OK || notToken.Reason != "not a machine token" {
		t.Fatalf("non-token bearer = %+v, want a not-a-token refusal", notToken)
	}

	unknown := store.Bearer(request("Bearer " + tokenPrefix + "unknown-secret"))
	if !unknown.Presented || unknown.OK || unknown.Reason != "unknown token" || unknown.Token.ID != "" {
		t.Fatalf("unknown bearer = %+v, want an unknown-token refusal with no record", unknown)
	}

	record, secret, err := tokens.Create(context.Background(), "dashboard", PermissionRead, "mark")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	valid := store.Bearer(request("Bearer " + secret))
	if !valid.Presented || !valid.OK || valid.Token.ID != record.ID || !valid.Identity.Machine || valid.Identity.Role != RoleViewer {
		t.Fatalf("valid bearer = %+v, want the read token as a viewer", valid)
	}

	revokedRecord, revokedSecret, err := tokens.Create(context.Background(), "ci", PermissionOperator, "mark")
	if err != nil {
		t.Fatalf("Create revoked: %v", err)
	}
	if err := tokens.Revoke(context.Background(), revokedRecord.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	revoked := store.Bearer(request("Bearer " + revokedSecret))
	if revoked.OK || revoked.Reason != "token revoked" || revoked.Token.ID != revokedRecord.ID {
		t.Fatalf("revoked bearer = %+v, want a revoked refusal naming the token", revoked)
	}

	expiring, expiringSecret, err := tokens.Create(context.Background(), "old", PermissionRead, "mark")
	if err != nil {
		t.Fatalf("Create expiring: %v", err)
	}
	if _, _, err := tokens.Rotate(context.Background(), expiring.ID, time.Hour, "mark"); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	now = now.Add(2 * time.Hour)
	expired := store.Bearer(request("Bearer " + expiringSecret))
	if expired.OK || expired.Reason != "token expired" || expired.Token.ID != expiring.ID {
		t.Fatalf("expired bearer = %+v, want an expired refusal naming the token", expired)
	}

	otherTokens := openTokensAt(t, storage, "11111111-2222-4333-8444-555555555555", &now)
	otherStore, err := New(Options{
		Users:  map[string]User{"alice": {PasswordHash: mustHash(t, "s3cret"), Role: RoleOperator}},
		Key:    []byte("0123456789abcdef0123456789abcdef"),
		Now:    func() time.Time { return now },
		Tokens: otherTokens,
	})
	if err != nil {
		t.Fatalf("New other store: %v", err)
	}
	otherRecord, otherSecret, err := otherTokens.Create(context.Background(), "other", PermissionRead, "mark")
	if err != nil {
		t.Fatalf("Create other: %v", err)
	}
	wrongInstance := store.Bearer(request("Bearer " + otherSecret))
	if wrongInstance.OK || wrongInstance.Reason != "token minted for another instance" || wrongInstance.Token.ID != otherRecord.ID {
		t.Fatalf("wrong-instance bearer = %+v, want a wrong-instance refusal naming the token", wrongInstance)
	}
	if got := otherStore.Bearer(request("Bearer " + otherSecret)); !got.OK {
		t.Fatalf("the token was refused by its own instance: %+v", got)
	}

	plain := newTestStore(t, nil)
	noStore := plain.Bearer(request("Bearer " + tokenPrefix + "anything"))
	if !noStore.Presented || noStore.OK || noStore.Reason != "machine tokens are not configured" {
		t.Fatalf("bearer with no token store = %+v, want a not-configured refusal", noStore)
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
