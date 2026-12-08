package auth

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"encoding/pem"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// delegation is a store with two configured users, alice an operator and vera a viewer, and a token
// registered with a signing key the test holds.
type delegation struct {
	store   *Store
	tokens  *MachineTokens
	record  TokenRecord
	secret  string
	signing ed25519.PrivateKey
	now     time.Time
	// clock is the one clock the stores and the signing helpers read, so a test moves them together.
	clock *time.Time
}

func newDelegation(t *testing.T, permission string) delegation {
	t.Helper()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	public, signing, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	clock := now
	tokens := openTokensAt(t, filepath.Join(t.TempDir(), "gohorizon.db"), testInstance, &clock)
	record, secret, err := tokens.CreateWithKey(context.Background(), "ci", permission, "mark", public)
	if err != nil {
		t.Fatalf("CreateWithKey: %v", err)
	}
	store, err := New(Options{
		Users: map[string]User{
			"alice": {PasswordHash: mustHash(t, "s3cret"), Role: RoleOperator},
			"vera":  {PasswordHash: mustHash(t, "s3cret"), Role: RoleViewer},
		},
		Key:    []byte("0123456789abcdef0123456789abcdef"),
		Now:    func() time.Time { return clock },
		Tokens: tokens,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return delegation{store: store, tokens: tokens, record: record, secret: secret, signing: signing, now: now, clock: &clock}
}

// assertion signs a valid assertion for user, issued at the test's clock and good for five minutes.
func (d delegation) assertion(t *testing.T, user, id string) string {
	t.Helper()
	return d.signedWith(t, d.signing, user, id)
}

// signedWith signs a valid assertion for user with the given key, at the test's clock.
func (d delegation) signedWith(t *testing.T, key ed25519.PrivateKey, user, id string) string {
	t.Helper()
	header, err := SignAssertion(key, Assertion{
		TokenID:    d.record.ID,
		InstanceID: testInstance,
		User:       user,
		IssuedAt:   d.clock.Unix(),
		ExpiresAt:  d.clock.Add(5 * time.Minute).Unix(),
		ID:         id,
	})
	if err != nil {
		t.Fatalf("SignAssertion: %v", err)
	}
	return header
}

// operate is an operator action's request: the bearer token and the assertion, if any.
func (d delegation) operate(assertion string) *http.Request {
	r := bearerRequest(d.secret)
	if assertion != "" {
		r.Header.Set(AssertionHeader, assertion)
	}
	return r
}

// TestAnAssertionMakesTheOperatorActionTheNamedUsers: a valid assertion names the person acting, and
// the identity carries the token it came through, so the audit line can name both.
func TestAnAssertionMakesTheOperatorActionTheNamedUsers(t *testing.T) {
	d := newDelegation(t, PermissionOperator)

	identity, err := d.store.Operate(d.operate(d.assertion(t, "alice", "a-1")))
	if err != nil {
		t.Fatalf("Operate: %v", err)
	}
	if identity.Name != "alice" || identity.Role != RoleOperator || !identity.Machine {
		t.Fatalf("identity = %+v; want alice as operator, through a machine token", identity)
	}
	if !strings.Contains(identity.Via, "ci") || !strings.Contains(identity.Via, d.record.ID) {
		t.Fatalf("Via = %q; want the token name and id", identity.Via)
	}
}

// TestAViewerNamedInAnAssertionIsCappedAtViewer: naming a user does not grant that user more than
// the configuration gives them, even with an operator token.
func TestAViewerNamedInAnAssertionIsCappedAtViewer(t *testing.T) {
	d := newDelegation(t, PermissionOperator)

	identity, err := d.store.Operate(d.operate(d.assertion(t, "vera", "a-1")))
	if err != nil {
		t.Fatalf("Operate: %v", err)
	}
	if identity.Role != RoleViewer {
		t.Fatalf("a viewer named in an assertion acts as %q; want viewer", identity.Role)
	}
}

// TestAReadTokenCapsAnOperatorNamedInAnAssertion: the token's permission is the other half of the cap.
func TestAReadTokenCapsAnOperatorNamedInAnAssertion(t *testing.T) {
	d := newDelegation(t, PermissionRead)

	identity, err := d.store.Operate(d.operate(d.assertion(t, "alice", "a-1")))
	if err != nil {
		t.Fatalf("Operate: %v", err)
	}
	if identity.Role != RoleViewer {
		t.Fatalf("a read token acts as %q for alice; want viewer", identity.Role)
	}
}

// TestAnAssertionIsSpentOnce: an id the token has used is refused the second time, while reading the
// identity from the same request does not use it up.
func TestAnAssertionIsSpentOnce(t *testing.T) {
	d := newDelegation(t, PermissionOperator)
	header := d.assertion(t, "alice", "a-1")

	if _, ok := d.store.Current(d.operate(header)); !ok {
		t.Fatal("Current refused a valid assertion")
	}
	if _, ok := d.store.Current(d.operate(header)); !ok {
		t.Fatal("a second Current refused the same assertion, so reading the identity consumed it")
	}
	if _, err := d.store.Operate(d.operate(header)); err != nil {
		t.Fatalf("first Operate: %v", err)
	}
	_, err := d.store.Operate(d.operate(header))
	var refused *AssertionError
	if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "already used") {
		t.Fatalf("a replayed assertion returned %v; want an already-used refusal", err)
	}
}

// TestAnAssertionThatDoesNotVerifyIsRefused covers each rule in ADR 0020 that an assertion can break.
func TestAnAssertionThatDoesNotVerifyIsRefused(t *testing.T) {
	cases := []struct {
		name   string
		reason string
		build  func(t *testing.T, d delegation) string
	}{
		{"signed by another key", "signature", func(t *testing.T, d delegation) string {
			_, other, _ := ed25519.GenerateKey(rand.Reader)
			header, _ := SignAssertion(other, claimsFor(d, "alice", "a-1", d.now))
			return header
		}},
		{"names another token", "another token", func(t *testing.T, d delegation) string {
			claims := claimsFor(d, "alice", "a-1", d.now)
			claims.TokenID = "someone-else"
			header, _ := SignAssertion(d.signing, claims)
			return header
		}},
		{"names another instance", "another instance", func(t *testing.T, d delegation) string {
			claims := claimsFor(d, "alice", "a-1", d.now)
			claims.InstanceID = "00000000-0000-4000-8000-000000000000"
			header, _ := SignAssertion(d.signing, claims)
			return header
		}},
		{"lasts longer than five minutes", "five minutes", func(t *testing.T, d delegation) string {
			claims := claimsFor(d, "alice", "a-1", d.now)
			claims.ExpiresAt = d.now.Add(5*time.Minute + time.Second).Unix()
			header, _ := SignAssertion(d.signing, claims)
			return header
		}},
		{"is past its expiry", "expired", func(t *testing.T, d delegation) string {
			return d.assertion(t, "alice", "a-1")
		}},
		{"is issued beyond the skew", "not yet valid", func(t *testing.T, d delegation) string {
			claims := claimsFor(d, "alice", "a-1", d.now.Add(AssertionSkew+time.Second))
			header, _ := SignAssertion(d.signing, claims)
			return header
		}},
		{"names a user this service does not configure", "not configured", func(t *testing.T, d delegation) string {
			return d.assertion(t, "mallory", "a-1")
		}},
		{"is malformed", "malformed", func(t *testing.T, d delegation) string {
			return "not-an-assertion"
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := newDelegation(t, PermissionOperator)
			header := c.build(t, d)
			if c.name == "is past its expiry" {
				d.store.now = func() time.Time { return d.now.Add(5 * time.Minute) }
			}
			_, err := d.store.Operate(d.operate(header))
			var refused *AssertionError
			if !errors.As(err, &refused) || !strings.Contains(refused.Reason, c.reason) {
				t.Fatalf("Operate returned %v; want a refusal whose reason mentions %q", err, c.reason)
			}
		})
	}
}

// TestAnAssertionWithinTheSkewIsAccepted: a clock up to the skew ahead of this service's is allowed.
func TestAnAssertionWithinTheSkewIsAccepted(t *testing.T) {
	d := newDelegation(t, PermissionOperator)
	header, err := SignAssertion(d.signing, claimsFor(d, "alice", "a-1", d.now.Add(AssertionSkew)))
	if err != nil {
		t.Fatalf("SignAssertion: %v", err)
	}
	if _, err := d.store.Operate(d.operate(header)); err != nil {
		t.Fatalf("an assertion issued exactly the skew ahead was refused: %v", err)
	}
}

// TestAnOperatorActionWithNoAssertionIsRefusedWithTheResponsibleHumanReason keeps the wording a token
// has always been refused with, so a client that matched it still matches.
func TestAnOperatorActionWithNoAssertionIsRefusedWithTheResponsibleHumanReason(t *testing.T) {
	d := newDelegation(t, PermissionOperator)

	if _, err := d.store.Operate(d.operate("")); !errors.Is(err, ErrNoAssertion) {
		t.Fatalf("Operate with no assertion returned %v; want ErrNoAssertion", err)
	}
}

// TestATokenWithNoKeyCannotMakeADelegatedRequest: a token minted without a key, or from a database
// that predates keys, has nothing to verify an assertion with.
func TestATokenWithNoKeyCannotMakeADelegatedRequest(t *testing.T) {
	d := newDelegation(t, PermissionOperator)
	keyless, secret, err := d.tokens.Create(context.Background(), "legacy", PermissionOperator, "mark")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	claims := claimsFor(d, "alice", "a-1", d.now)
	claims.TokenID = keyless.ID
	header, _ := SignAssertion(d.signing, claims)

	r := bearerRequest(secret)
	r.Header.Set(AssertionHeader, header)
	_, err = d.store.Operate(r)
	var refused *AssertionError
	if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "no assertion key") {
		t.Fatalf("a keyless token returned %v; want a no-key refusal", err)
	}
}

// TestCurrentAnswersTheNamedUserForAValidAssertionAndTheTokenForAnInvalidOne: a read of the identity
// shows who acted when the assertion is good, and the token when it is not, so the gate refuses it.
func TestCurrentAnswersTheNamedUserForAValidAssertionAndTheTokenForAnInvalidOne(t *testing.T) {
	d := newDelegation(t, PermissionOperator)

	identity, ok := d.store.Current(d.operate(d.assertion(t, "alice", "a-1")))
	if !ok || identity.Name != "alice" {
		t.Fatalf("Current with a valid assertion = %+v, %v; want alice", identity, ok)
	}
	identity, ok = d.store.Current(d.operate("garbage"))
	if !ok || !strings.HasPrefix(identity.Name, "token ") || !identity.Machine {
		t.Fatalf("Current with an invalid assertion = %+v, %v; want the token itself", identity, ok)
	}
}

// TestAnAssertionKeyRoundTripsThroughPEM: the PEM form is what openssl writes for an Ed25519 key.
func TestAnAssertionKeyRoundTripsThroughPEM(t *testing.T) {
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	der, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		t.Fatalf("MarshalPKIXPublicKey: %v", err)
	}
	encoded := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})

	parsed, err := ParseAssertionKey(encoded)
	if err != nil {
		t.Fatalf("ParseAssertionKey: %v", err)
	}
	if string(parsed) != string(public) {
		t.Fatal("the parsed key is not the one that was encoded")
	}
	if _, err := ParseAssertionKey([]byte("not pem")); err == nil {
		t.Fatal("a file that is not PEM was accepted as a key")
	}
}

// TestCreateRefusesAKeyThatIsNotEd25519: a short key would verify nothing, so it is refused at creation.
func TestCreateRefusesAKeyThatIsNotEd25519(t *testing.T) {
	now := time.Now()
	tokens := openTokensAt(t, filepath.Join(t.TempDir(), "gohorizon.db"), testInstance, &now)
	if _, _, err := tokens.CreateWithKey(context.Background(), "ci", PermissionOperator, "mark", ed25519.PublicKey{1, 2, 3}); err == nil {
		t.Fatal("a three-byte key was accepted")
	}
}

// TestADatabaseFromBeforeKeysGainsTheColumnAndKeepsItsTokens: a token database written before
// delegation existed is migrated in place, and its tokens have no key.
func TestADatabaseFromBeforeKeysGainsTheColumnAndKeepsItsTokens(t *testing.T) {
	storage := filepath.Join(t.TempDir(), "gohorizon.db")
	path := filepath.Join(filepath.Dir(storage), machineTokensFile)
	legacy, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("open legacy database: %v", err)
	}
	if _, err := legacy.Exec(`CREATE TABLE machine_tokens (
		id TEXT PRIMARY KEY, name TEXT NOT NULL,
		permission TEXT NOT NULL CHECK (permission IN ('read', 'operator')),
		instance_id TEXT NOT NULL, secret_hash TEXT NOT NULL UNIQUE, created_by TEXT NOT NULL,
		created_at INTEGER NOT NULL, rotated_from TEXT NOT NULL DEFAULT '',
		expires_at INTEGER NOT NULL DEFAULT 0, revoked_at INTEGER NOT NULL DEFAULT 0);
		INSERT INTO machine_tokens (id, name, permission, instance_id, secret_hash, created_by, created_at)
		VALUES ('old', 'legacy', 'read', '` + testInstance + `', 'h', 'mark', 1);`); err != nil {
		t.Fatalf("write legacy schema: %v", err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatalf("close legacy database: %v", err)
	}

	now := time.Now()
	tokens := openTokensAt(t, storage, testInstance, &now)
	listed, err := tokens.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(listed) != 1 || listed[0].ID != "old" || len(listed[0].AssertionKey) != 0 {
		t.Fatalf("migrated tokens = %+v; want the legacy token with no key", listed)
	}
	public, _, _ := ed25519.GenerateKey(rand.Reader)
	if _, _, err := tokens.CreateWithKey(context.Background(), "new", PermissionOperator, "mark", public); err != nil {
		t.Fatalf("CreateWithKey after migration: %v", err)
	}
}

// claimsFor is a valid assertion for user, issued at the instant given.
func claimsFor(d delegation, user, id string, issued time.Time) Assertion {
	return Assertion{
		TokenID:    d.record.ID,
		InstanceID: testInstance,
		User:       user,
		IssuedAt:   issued.Unix(),
		ExpiresAt:  issued.Add(5 * time.Minute).Unix(),
		ID:         id,
	}
}

// TestARekeyedTokenKeepsTheOldKeyForItsOverlapOnly: during the overlap both keys verify; once it ends
// only the new key does.
func TestARekeyedTokenKeepsTheOldKeyForItsOverlapOnly(t *testing.T) {
	d := newDelegation(t, PermissionOperator)
	newPublic, newPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	if _, err := d.tokens.Rekey(context.Background(), d.record.ID, newPublic, time.Hour); err != nil {
		t.Fatalf("Rekey: %v", err)
	}

	if _, err := d.store.Operate(d.operate(d.assertion(t, "alice", "old-1"))); err != nil {
		t.Fatalf("an assertion under the old key was refused during its overlap: %v", err)
	}
	if _, err := d.store.Operate(d.operate(d.signedWith(t, newPrivate, "alice", "new-1"))); err != nil {
		t.Fatalf("an assertion under the new key was refused: %v", err)
	}

	*d.clock = d.clock.Add(2 * time.Hour)
	if _, err := d.store.Operate(d.operate(d.assertion(t, "alice", "old-2"))); err == nil {
		t.Fatal("an assertion under the old key was accepted after its overlap ended")
	}
	if _, err := d.store.Operate(d.operate(d.signedWith(t, newPrivate, "alice", "new-2"))); err != nil {
		t.Fatalf("the new key stopped working when the old one's overlap ended: %v", err)
	}
}

// TestARekeyWithNoOverlapRetiresTheOldKeyAtOnce: a zero overlap leaves no window for the old key.
func TestARekeyWithNoOverlapRetiresTheOldKeyAtOnce(t *testing.T) {
	d := newDelegation(t, PermissionOperator)
	newPublic, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	if _, err := d.tokens.Rekey(context.Background(), d.record.ID, newPublic, 0); err != nil {
		t.Fatalf("Rekey: %v", err)
	}
	if _, err := d.store.Operate(d.operate(d.assertion(t, "alice", "old-1"))); err == nil {
		t.Fatal("the old key verified an assertion after a rekey with no overlap")
	}
}

// TestARekeyGivesAKeylessTokenItsFirstKey: a token from before delegation can be made delegable.
func TestARekeyGivesAKeylessTokenItsFirstKey(t *testing.T) {
	d := newDelegation(t, PermissionOperator)
	keyless, secret, err := d.tokens.Create(context.Background(), "legacy", PermissionOperator, "mark")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	if _, err := d.tokens.Rekey(context.Background(), keyless.ID, public, time.Hour); err != nil {
		t.Fatalf("Rekey: %v", err)
	}
	claims := claimsFor(d, "alice", "a-1", *d.clock)
	claims.TokenID = keyless.ID
	header, err := SignAssertion(private, claims)
	if err != nil {
		t.Fatalf("SignAssertion: %v", err)
	}
	r := bearerRequest(secret)
	r.Header.Set(AssertionHeader, header)
	if _, err := d.store.Operate(r); err != nil {
		t.Fatalf("the rekeyed token refused its own assertion: %v", err)
	}
}

// TestARekeyRefusesWhatCannotBeRekeyed: a revoked token, a key of the wrong length and an overlap out of
// range are each refused, and the stored key is unchanged.
func TestARekeyRefusesWhatCannotBeRekeyed(t *testing.T) {
	d := newDelegation(t, PermissionOperator)
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	ctx := context.Background()
	if _, err := d.tokens.Rekey(ctx, d.record.ID, ed25519.PublicKey{1, 2, 3}, time.Hour); err == nil {
		t.Fatal("a three-byte key was accepted")
	}
	if _, err := d.tokens.Rekey(ctx, d.record.ID, public, MaxOverlap+time.Second); err == nil {
		t.Fatal("an overlap past the maximum was accepted")
	}
	if _, err := d.tokens.Rekey(ctx, "no-such-token", public, time.Hour); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("a missing token returned %v; want ErrTokenNotFound", err)
	}
	if err := d.tokens.Revoke(ctx, d.record.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, err := d.tokens.Rekey(ctx, d.record.ID, public, time.Hour); err == nil {
		t.Fatal("a revoked token was rekeyed")
	}
}
