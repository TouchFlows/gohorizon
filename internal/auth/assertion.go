package auth

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// A delegated request is an operator action a machine token makes for a named person. Enterprise
// sends its token as the bearer credential and, with it, an assertion naming the user, signed with
// the key registered for that token. The rules are in docs/adr/0020: the assertion is valid for five
// minutes at most, bound to one instance and one token, and verified against the key the token was
// created with. A replayed assertion is refused, and the user's configured role caps the action.

// AssertionHeader carries the assertion next to the bearer token.
const AssertionHeader = "X-GoHorizon-On-Behalf-Of"

// MaxAssertionLifetime is the longest an assertion may run from its issue instant to its expiry.
const MaxAssertionLifetime = 5 * time.Minute

// AssertionSkew is how far an assertion may be issued after this service's clock reads it. The
// expiry is not extended by it: an assertion past its expiry is refused exactly.
const AssertionSkew = 60 * time.Second

// ErrNoAssertion is an operator action made with a token that presented no assertion. It keeps the
// wording the refusal has always had, so a client that matched it still matches.
var ErrNoAssertion = errors.New("a machine token cannot take operator actions: no responsible human is asserted")

// ErrAssertionReplayed is returned for an assertion id this token has already used.
var ErrAssertionReplayed = errors.New("assertion id already used")

// AssertionError is an assertion that does not verify. Reason says what was wrong and goes in the
// audit line; the caller is told only that the request was refused, so a token holder cannot learn
// which users exist.
type AssertionError struct {
	Reason string
}

func (e *AssertionError) Error() string { return "delegated request refused: " + e.Reason }

// Assertion is what an assertion says. The JSON names are short because the header carries them.
type Assertion struct {
	TokenID    string `json:"tok"`
	InstanceID string `json:"ins"`
	User       string `json:"sub"`
	IssuedAt   int64  `json:"iat"`
	ExpiresAt  int64  `json:"exp"`
	ID         string `json:"jti"`
}

// SignAssertion returns the header value for a: the base64url JSON claims, a dot, and the base64url
// Ed25519 signature over the claims bytes. Enterprise produces the same form with its own key.
func SignAssertion(key ed25519.PrivateKey, a Assertion) (string, error) {
	payload, err := json.Marshal(a)
	if err != nil {
		return "", fmt.Errorf("encode assertion: %w", err)
	}
	signature := ed25519.Sign(key, payload)
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

// ParseAssertionKey reads an Ed25519 public key in PEM form, the output of
// `openssl pkey -pubout` for an Ed25519 private key.
func ParseAssertionKey(data []byte) (ed25519.PublicKey, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PUBLIC KEY" {
		return nil, errors.New("the assertion key must be a PEM PUBLIC KEY block")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("read the assertion key: %w", err)
	}
	key, ok := parsed.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("the assertion key must be an Ed25519 key")
	}
	return key, nil
}

func validateAssertionKey(key ed25519.PublicKey) error {
	if key != nil && len(key) != ed25519.PublicKeySize {
		return errors.New("the assertion key must be an Ed25519 public key")
	}
	return nil
}

// verifyAssertion checks everything about an assertion that needs no state: the signature under the
// token's key, the token and instance it names, its lifetime, and its issue and expiry instants. It
// does not look up the user and does not consume the assertion id, so it can run on every request.
func verifyAssertion(rec TokenRecord, keys []ed25519.PublicKey, header string, now time.Time) (Assertion, error) {
	if len(keys) == 0 {
		return Assertion{}, &AssertionError{Reason: "the token has no assertion key"}
	}
	parts := strings.Split(header, ".")
	if len(parts) != 2 {
		return Assertion{}, &AssertionError{Reason: "the assertion is malformed"}
	}
	payload, errPayload := base64.RawURLEncoding.DecodeString(parts[0])
	signature, errSignature := base64.RawURLEncoding.DecodeString(parts[1])
	if errPayload != nil || errSignature != nil {
		return Assertion{}, &AssertionError{Reason: "the assertion is malformed"}
	}
	if !signedByAny(keys, payload, signature) {
		return Assertion{}, &AssertionError{Reason: "the signature does not verify"}
	}
	var a Assertion
	if err := json.Unmarshal(payload, &a); err != nil || a.User == "" || a.ID == "" {
		return Assertion{}, &AssertionError{Reason: "the assertion is malformed"}
	}
	if a.TokenID != rec.ID {
		return Assertion{}, &AssertionError{Reason: "the assertion names another token"}
	}
	if a.InstanceID != rec.InstanceID {
		return Assertion{}, &AssertionError{Reason: "the assertion names another instance"}
	}
	lifetime := time.Duration(a.ExpiresAt-a.IssuedAt) * time.Second
	if lifetime <= 0 {
		return Assertion{}, &AssertionError{Reason: "the assertion expires before it is issued"}
	}
	if lifetime > MaxAssertionLifetime {
		return Assertion{}, &AssertionError{Reason: "the assertion lasts longer than five minutes"}
	}
	if now.Add(AssertionSkew).Before(time.Unix(a.IssuedAt, 0)) {
		return Assertion{}, &AssertionError{Reason: "the assertion is not yet valid"}
	}
	if !now.Before(time.Unix(a.ExpiresAt, 0)) {
		return Assertion{}, &AssertionError{Reason: "the assertion has expired"}
	}
	return a, nil
}

// delegate is the identity a verified assertion names: the configured user, with the lower of their
// role and the token's permission. A user this service does not configure is refused, not treated as
// anonymous.
func (s *Store) delegate(ctx context.Context, rec TokenRecord, header string, now time.Time) (Identity, Assertion, error) {
	keys, err := s.tokens.VerificationKeys(ctx, rec)
	if err != nil {
		return Identity{}, Assertion{}, err
	}
	a, err := verifyAssertion(rec, keys, header, now)
	if err != nil {
		return Identity{}, Assertion{}, err
	}
	user, known := s.users[a.User]
	if !known {
		return Identity{}, Assertion{}, &AssertionError{Reason: "the asserted user is not configured"}
	}
	role := user.Role
	if tokenRole := RoleFor(rec.Permission); Rank(tokenRole) < Rank(role) {
		role = tokenRole
	}
	return Identity{
		Name:      a.User,
		Role:      role,
		ExpiresAt: time.Unix(a.ExpiresAt, 0).UTC(),
		Machine:   true,
		Via:       "token " + rec.Name + " (" + rec.ID + ")",
	}, a, nil
}

// Operate answers an operator action made with a machine token. It verifies the assertion the
// request presents and consumes its id, so the same assertion cannot be used twice. The error is
// ErrNoAssertion when there is none, an *AssertionError when it does not verify, and anything else
// when the store fails.
func (s *Store) Operate(r *http.Request) (Identity, error) {
	secret, ok := bearerSecret(r)
	if !ok || s.tokens == nil {
		return Identity{}, ErrTokenRefused
	}
	rec, err := s.tokens.Authenticate(r.Context(), secret)
	if err != nil {
		return Identity{}, ErrTokenRefused
	}
	header := r.Header.Get(AssertionHeader)
	if header == "" {
		return Identity{}, ErrNoAssertion
	}
	now := s.now()
	identity, a, err := s.delegate(r.Context(), rec, header, now)
	if err != nil {
		return Identity{}, err
	}
	if err := s.tokens.RecordAssertion(r.Context(), rec.ID, a.ID, identity.ExpiresAt, now); err != nil {
		if errors.Is(err, ErrAssertionReplayed) {
			return Identity{}, &AssertionError{Reason: "the assertion id was already used"}
		}
		return Identity{}, err
	}
	return identity, nil
}

// signedByAny reports whether one of the keys verifies the signature over the payload.
func signedByAny(keys []ed25519.PublicKey, payload, signature []byte) bool {
	for _, key := range keys {
		if ed25519.Verify(key, payload, signature) {
			return true
		}
	}
	return false
}

// bearerSecret returns the token a bearer header carries, if it carries one.
func bearerSecret(r *http.Request) (string, bool) {
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		return "", false
	}
	secret := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	return secret, secret != ""
}
