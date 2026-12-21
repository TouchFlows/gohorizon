package auth

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Permissions a machine token can hold. A read token is answered as a viewer and an operator
// token as an operator, so a read token cannot retry, delete or restart: the role check is the
// same one a human's session passes (docs/architecture/open-core-design.md §3.1).
const (
	PermissionRead     = "read"
	PermissionOperator = "operator"
)

// MaxOverlap is the longest a rotated token may keep working after its replacement exists. The
// design's default is 24 hours and it may not be lengthened past seven days without a separate
// decision.
const MaxOverlap = 7 * 24 * time.Hour

// DefaultRotationOverlap is how long a rotated token keeps working when the operator does not say.
const DefaultRotationOverlap = 24 * time.Hour

// tokenPrefix marks a machine token secret, so one pasted into the wrong place is recognisable.
const tokenPrefix = "gho_"

// ErrTokenRefused is returned for a secret that does not authenticate: unknown, revoked, expired,
// or bound to another instance. The reason is not given to the caller.
var ErrTokenRefused = errors.New("machine token refused")

// machineTokensFile sits beside the storage database, so the tokens belong to the same install as
// the instance identifier they are bound to.
const machineTokensFile = "machine-tokens.db"

const machineTokensSchema = `
CREATE TABLE IF NOT EXISTS machine_tokens (
	id          TEXT PRIMARY KEY,
	name        TEXT NOT NULL,
	permission  TEXT NOT NULL CHECK (permission IN ('read', 'operator')),
	instance_id TEXT NOT NULL,
	secret_hash TEXT NOT NULL UNIQUE,
	created_by  TEXT NOT NULL,
	created_at  INTEGER NOT NULL,
	rotated_from TEXT NOT NULL DEFAULT '',
	expires_at  INTEGER NOT NULL DEFAULT 0,
	revoked_at  INTEGER NOT NULL DEFAULT 0,
	assertion_key BLOB NOT NULL DEFAULT x''
);
CREATE TABLE IF NOT EXISTS assertion_key_overlap (
	token_id   TEXT NOT NULL,
	public_key BLOB NOT NULL,
	expires_at INTEGER NOT NULL,
	PRIMARY KEY (token_id, public_key)
);
CREATE TABLE IF NOT EXISTS assertion_replays (
	token_id     TEXT NOT NULL,
	assertion_id TEXT NOT NULL,
	expires_at   INTEGER NOT NULL,
	PRIMARY KEY (token_id, assertion_id)
);`

// migrateMachineTokens adds the assertion key to a database created before delegation existed. A
// token from that database has no key, so it cannot make delegated requests until one is set.
func migrateMachineTokens(db *sql.DB) error {
	var present int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('machine_tokens') WHERE name = 'assertion_key'`).Scan(&present); err != nil {
		return fmt.Errorf("read machine token columns: %w", err)
	}
	if present > 0 {
		return nil
	}
	if _, err := db.Exec(`ALTER TABLE machine_tokens ADD COLUMN assertion_key BLOB NOT NULL DEFAULT x''`); err != nil {
		return fmt.Errorf("add assertion key column: %w", err)
	}
	return nil
}

// MachineTokens is the store of machine tokens for one instance. Only the SHA-256 of a secret is
// kept, so a copy of the database does not hand out a working token, and the secret itself is
// returned once, by Create or Rotate.
type MachineTokens struct {
	db         *sql.DB
	instanceID string
	now        func() time.Time
}

// TokenRecord is one token as the store holds it. A zero time means the field is not set.
type TokenRecord struct {
	ID          string
	Name        string
	Permission  string
	InstanceID  string
	CreatedBy   string
	CreatedAt   time.Time
	RotatedFrom string
	ExpiresAt   time.Time
	RevokedAt   time.Time
	// AssertionKey verifies the delegated user assertions this token presents. Nil means the token
	// cannot make delegated requests.
	AssertionKey ed25519.PublicKey
}

// OpenMachineTokens opens (creating if needed) the token database beside storagePath. Tokens are
// bound to instanceID; a token minted for another instance is refused here.
func OpenMachineTokens(storagePath, instanceID string) (*MachineTokens, error) {
	if storagePath == "" {
		return nil, errors.New("machine tokens need a storage path to live beside")
	}
	if instanceID == "" {
		return nil, errors.New("machine tokens need the instance identifier they are bound to")
	}
	dir := filepath.Dir(storagePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create machine token directory %s: %w", dir, err)
	}
	path := filepath.Join(dir, machineTokensFile)
	// The file holds secret hashes and no reader needs it, so it is created owner-only before SQLite
	// opens it; the write-ahead files it spawns take the same mode.
	created, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create machine token database %s: %w", path, err)
	}
	if err := created.Close(); err != nil {
		return nil, fmt.Errorf("create machine token database %s: %w", path, err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("open machine token database %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(machineTokensSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate machine token database %s: %w", path, err)
	}
	if err := migrateMachineTokens(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate machine token database %s: %w", path, err)
	}
	return &MachineTokens{db: db, instanceID: instanceID, now: time.Now}, nil
}

// Close releases the database.
func (m *MachineTokens) Close() error { return m.db.Close() }

// Create mints a token with a permission and returns it with its secret, which is not kept. The token
// cannot make delegated requests; CreateWithKey registers the key that lets it.
func (m *MachineTokens) Create(ctx context.Context, name, permission, createdBy string) (TokenRecord, string, error) {
	return m.CreateWithKey(ctx, name, permission, createdBy, nil)
}

// CreateWithKey mints a token that also registers the public key its delegated user assertions are
// verified with. A nil key mints a token without delegation.
func (m *MachineTokens) CreateWithKey(ctx context.Context, name, permission, createdBy string, key ed25519.PublicKey) (TokenRecord, string, error) {
	if err := validateName(name); err != nil {
		return TokenRecord{}, "", err
	}
	if err := validatePermission(permission); err != nil {
		return TokenRecord{}, "", err
	}
	if strings.TrimSpace(createdBy) == "" {
		return TokenRecord{}, "", errors.New("a token needs the human who creates it")
	}
	if err := validateAssertionKey(key); err != nil {
		return TokenRecord{}, "", err
	}
	return m.insert(ctx, name, permission, createdBy, "", key)
}

// Rotate mints a replacement for an active token and lets the old one work for overlap more. A zero
// overlap revokes the old token at once. The replacement keeps the name, permission, instance and
// assertion key, so a rotated token keeps the delegation it had.
func (m *MachineTokens) Rotate(ctx context.Context, id string, overlap time.Duration, createdBy string) (TokenRecord, string, error) {
	if overlap < 0 || overlap > MaxOverlap {
		return TokenRecord{}, "", fmt.Errorf("the overlap must be between 0 and %s", MaxOverlap)
	}
	if strings.TrimSpace(createdBy) == "" {
		return TokenRecord{}, "", errors.New("a token needs the human who rotates it")
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return TokenRecord{}, "", fmt.Errorf("begin rotation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	old, err := scanToken(tx.QueryRowContext(ctx, selectColumns+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return TokenRecord{}, "", ErrTokenNotFound
	}
	if err != nil {
		return TokenRecord{}, "", fmt.Errorf("read token: %w", err)
	}
	now := m.now()
	// A token already in its overlap has been replaced once. Rotating it again would restart its
	// window from now, so the chain of replacements could keep an old token alive past the limit.
	if !old.RevokedAt.IsZero() || !old.ExpiresAt.IsZero() {
		return TokenRecord{}, "", errors.New("the token is no longer active, so it cannot be rotated")
	}

	ends := now.Add(overlap)
	if overlap == 0 {
		_, err = tx.ExecContext(ctx, `UPDATE machine_tokens SET revoked_at = ? WHERE id = ?`, now.Unix(), id)
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE machine_tokens SET expires_at = ? WHERE id = ?`, ends.Unix(), id)
	}
	if err != nil {
		return TokenRecord{}, "", fmt.Errorf("end the old token: %w", err)
	}

	record, secret, err := m.insertIn(ctx, tx, old.Name, old.Permission, createdBy, old.ID, old.AssertionKey)
	if err != nil {
		return TokenRecord{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return TokenRecord{}, "", fmt.Errorf("commit rotation: %w", err)
	}
	return record, secret, nil
}

// Revoke ends a token at once. Revoking a token that is already gone is an error the caller can
// tell apart, so a repeated command says so rather than succeeding silently.
func (m *MachineTokens) Revoke(ctx context.Context, id string) error {
	result, err := m.db.ExecContext(ctx,
		`UPDATE machine_tokens SET revoked_at = ? WHERE id = ? AND revoked_at = 0`, m.now().Unix(), id)
	if err != nil {
		return fmt.Errorf("revoke token: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("revoke token: %w", err)
	}
	if changed == 0 {
		return ErrTokenNotFound
	}
	return nil
}

// List returns every token, newest first, active or not, so an operator sees what was revoked.
func (m *MachineTokens) List(ctx context.Context) ([]TokenRecord, error) {
	rows, err := m.db.QueryContext(ctx, selectColumns+` ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("list tokens: %w", err)
	}
	defer rows.Close()
	var listed []TokenRecord
	for rows.Next() {
		record, err := scanToken(rows)
		if err != nil {
			return nil, fmt.Errorf("read token: %w", err)
		}
		listed = append(listed, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tokens: %w", err)
	}
	return listed, nil
}

// Authenticate resolves a presented secret to the token it belongs to. It refuses a secret that is
// unknown, revoked, past its overlap, or minted for another instance, all with ErrTokenRefused.
func (m *MachineTokens) Authenticate(ctx context.Context, secret string) (TokenRecord, error) {
	record, _, err := m.authenticate(ctx, secret)
	return record, err
}

// authenticate is Authenticate with the reason a secret was refused, for the audit line. It
// returns the stored record when the secret matched a token even if that token is refused, so the
// audit can name it; an unknown secret returns no record. The reason is for logs only.
func (m *MachineTokens) authenticate(ctx context.Context, secret string) (TokenRecord, string, error) {
	if secret == "" {
		return TokenRecord{}, "empty bearer token", ErrTokenRefused
	}
	if !strings.HasPrefix(secret, tokenPrefix) {
		return TokenRecord{}, "not a machine token", ErrTokenRefused
	}
	record, err := scanToken(m.db.QueryRowContext(ctx, selectColumns+` WHERE secret_hash = ?`, hashSecret(secret)))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return TokenRecord{}, "unknown token", ErrTokenRefused
		}
		return TokenRecord{}, "could not read machine token", ErrTokenRefused
	}
	now := m.now()
	switch {
	case record.InstanceID != m.instanceID:
		return record, "token minted for another instance", ErrTokenRefused
	case !record.RevokedAt.IsZero():
		return record, "token revoked", ErrTokenRefused
	case !record.ExpiresAt.IsZero() && !now.Before(record.ExpiresAt):
		return record, "token expired", ErrTokenRefused
	}
	return record, "", nil
}

// ErrTokenNotFound is returned when an id names no token.
var ErrTokenNotFound = errors.New("no machine token has that id")

const selectColumns = `SELECT id, name, permission, instance_id, created_by, created_at, rotated_from, expires_at, revoked_at, assertion_key FROM machine_tokens`

// execer is the part of a transaction or a database that writes one row.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (m *MachineTokens) insert(ctx context.Context, name, permission, createdBy, rotatedFrom string, key ed25519.PublicKey) (TokenRecord, string, error) {
	return m.insertIn(ctx, m.db, name, permission, createdBy, rotatedFrom, key)
}

func (m *MachineTokens) insertIn(ctx context.Context, db execer, name, permission, createdBy, rotatedFrom string, key ed25519.PublicKey) (TokenRecord, string, error) {
	id, err := randomHex(16)
	if err != nil {
		return TokenRecord{}, "", err
	}
	secret, err := newSecret()
	if err != nil {
		return TokenRecord{}, "", err
	}
	created := m.now().Unix()
	// An absent key is stored as an empty blob: the column is NOT NULL, and an empty key is what
	// "cannot make delegated requests" reads as.
	stored := []byte(key)
	if stored == nil {
		stored = []byte{}
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO machine_tokens (id, name, permission, instance_id, secret_hash, created_by, created_at, rotated_from, assertion_key)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, name, permission, m.instanceID, hashSecret(secret), createdBy, created, rotatedFrom, stored); err != nil {
		return TokenRecord{}, "", fmt.Errorf("store token: %w", err)
	}
	return TokenRecord{
		ID:           id,
		Name:         name,
		Permission:   permission,
		InstanceID:   m.instanceID,
		CreatedBy:    createdBy,
		CreatedAt:    time.Unix(created, 0).UTC(),
		RotatedFrom:  rotatedFrom,
		AssertionKey: key,
	}, secret, nil
}

// Rekey registers a new assertion key for an active token. The key it replaces keeps verifying the
// token's assertions for overlap more, so Enterprise can switch keys without a window in which its
// requests are refused; a zero overlap retires the old key at once. A token with no key yet takes this
// one as its first.
func (m *MachineTokens) Rekey(ctx context.Context, id string, key ed25519.PublicKey, overlap time.Duration) (TokenRecord, error) {
	if len(key) != ed25519.PublicKeySize {
		return TokenRecord{}, errors.New("the assertion key must be an Ed25519 public key")
	}
	if overlap < 0 || overlap > MaxOverlap {
		return TokenRecord{}, fmt.Errorf("the overlap must be between 0 and %s", MaxOverlap)
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return TokenRecord{}, fmt.Errorf("begin rekey: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	record, err := scanToken(tx.QueryRowContext(ctx, selectColumns+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return TokenRecord{}, ErrTokenNotFound
	}
	if err != nil {
		return TokenRecord{}, fmt.Errorf("read token: %w", err)
	}
	if !record.RevokedAt.IsZero() || !record.ExpiresAt.IsZero() {
		return TokenRecord{}, errors.New("the token is no longer active, so its assertion key cannot be replaced")
	}
	now := m.now()
	if len(record.AssertionKey) > 0 && overlap > 0 {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR REPLACE INTO assertion_key_overlap (token_id, public_key, expires_at) VALUES (?, ?, ?)`,
			id, []byte(record.AssertionKey), now.Add(overlap).Unix()); err != nil {
			return TokenRecord{}, fmt.Errorf("keep the old assertion key: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM assertion_key_overlap WHERE expires_at <= ?`, now.Unix()); err != nil {
		return TokenRecord{}, fmt.Errorf("prune assertion keys: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE machine_tokens SET assertion_key = ? WHERE id = ?`, []byte(key), id); err != nil {
		return TokenRecord{}, fmt.Errorf("store assertion key: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return TokenRecord{}, fmt.Errorf("commit rekey: %w", err)
	}
	record.AssertionKey = key
	return record, nil
}

// VerificationKeys are the keys an assertion from this token may verify under: its current key, and any
// key a rekey is still overlapping. A key whose overlap has ended verifies nothing.
func (m *MachineTokens) VerificationKeys(ctx context.Context, rec TokenRecord) ([]ed25519.PublicKey, error) {
	var keys []ed25519.PublicKey
	if len(rec.AssertionKey) > 0 {
		keys = append(keys, rec.AssertionKey)
	}
	rows, err := m.db.QueryContext(ctx,
		`SELECT public_key FROM assertion_key_overlap WHERE token_id = ? AND expires_at > ?`, rec.ID, m.now().Unix())
	if err != nil {
		return nil, fmt.Errorf("read overlapping assertion keys: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key []byte
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("read overlapping assertion key: %w", err)
		}
		keys = append(keys, ed25519.PublicKey(key))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read overlapping assertion keys: %w", err)
	}
	return keys, nil
}

// RecordAssertion marks an assertion id as used by a token until the assertion expires, and refuses
// an id it has already seen. The check and the mark are one insert, so two requests carrying the same
// assertion cannot both pass. Marks that have expired are dropped first, so the table stays small.
func (m *MachineTokens) RecordAssertion(ctx context.Context, tokenID, assertionID string, expires, now time.Time) error {
	if _, err := m.db.ExecContext(ctx, `DELETE FROM assertion_replays WHERE expires_at <= ?`, now.Unix()); err != nil {
		return fmt.Errorf("prune assertion ids: %w", err)
	}
	result, err := m.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO assertion_replays (token_id, assertion_id, expires_at) VALUES (?, ?, ?)`,
		tokenID, assertionID, expires.Unix())
	if err != nil {
		return fmt.Errorf("record assertion id: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("record assertion id: %w", err)
	}
	if changed == 0 {
		return ErrAssertionReplayed
	}
	return nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanToken(row scanner) (TokenRecord, error) {
	var (
		record                    TokenRecord
		created, expires, revoked int64
		key                       []byte
	)
	if err := row.Scan(&record.ID, &record.Name, &record.Permission, &record.InstanceID, &record.CreatedBy,
		&created, &record.RotatedFrom, &expires, &revoked, &key); err != nil {
		return TokenRecord{}, err
	}
	record.CreatedAt = time.Unix(created, 0).UTC()
	if expires != 0 {
		record.ExpiresAt = time.Unix(expires, 0).UTC()
	}
	if revoked != 0 {
		record.RevokedAt = time.Unix(revoked, 0).UTC()
	}
	if len(key) > 0 {
		record.AssertionKey = ed25519.PublicKey(key)
	}
	return record, nil
}

// newSecret returns a token secret: a prefix and 256 random bits. The prefix is not a secret.
func newSecret() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	return tokenPrefix + base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func hashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate token id: %w", err)
	}
	return hex.EncodeToString(b), nil
}

func validateName(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || len(trimmed) > 64 || trimmed != name {
		return errors.New("a token name is 1 to 64 characters with no surrounding spaces")
	}
	return nil
}

func validatePermission(permission string) error {
	switch permission {
	case PermissionRead, PermissionOperator:
		return nil
	default:
		return fmt.Errorf("permission must be %q or %q", PermissionRead, PermissionOperator)
	}
}

// RoleFor is the role a machine token's permission is answered with, so the same role checks that
// guard a session guard a token.
func RoleFor(permission string) string {
	if permission == PermissionOperator {
		return RoleOperator
	}
	return RoleViewer
}
