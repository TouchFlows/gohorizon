package auth

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testInstance = "6f1d2c3e-4a5b-4c6d-8e7f-0a1b2c3d4e5f"

// openTokensAt opens the token store beside a storage path, on a clock the test moves.
func openTokensAt(t *testing.T, storage, instance string, now *time.Time) *MachineTokens {
	t.Helper()
	store, err := OpenMachineTokens(storage, instance)
	if err != nil {
		t.Fatalf("OpenMachineTokens: %v", err)
	}
	store.now = func() time.Time { return *now }
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// TestTheTokenDatabaseIsOwnerOnly: it holds secret hashes, so no other account on the host may read it.
func TestTheTokenDatabaseIsOwnerOnly(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	storage := filepath.Join(t.TempDir(), "gohorizon.db")
	openTokensAt(t, storage, testInstance, &now)

	info, err := os.Stat(filepath.Join(filepath.Dir(storage), machineTokensFile))
	if err != nil {
		t.Fatalf("stat token database: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("token database mode is %o, want 600", mode)
	}
}

func TestAMintedTokenAuthenticatesAndIsStoredOnlyAsAHash(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	store := openTokensAt(t, filepath.Join(t.TempDir(), "gohorizon.db"), testInstance, &now)

	record, secret, err := store.Create(context.Background(), "dashboard", PermissionRead, "mark")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !strings.HasPrefix(secret, tokenPrefix) {
		t.Fatalf("secret %q does not carry the token prefix", secret)
	}

	got, err := store.Authenticate(context.Background(), secret)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if got.ID != record.ID || got.Permission != PermissionRead || got.CreatedBy != "mark" {
		t.Fatalf("authenticated as %+v, want the token minted above", got)
	}

	var stored string
	if err := store.db.QueryRow(`SELECT secret_hash FROM machine_tokens WHERE id = ?`, record.ID).Scan(&stored); err != nil {
		t.Fatalf("read stored hash: %v", err)
	}
	if stored == secret || stored != hashSecret(secret) {
		t.Fatalf("the database holds %q, want only the SHA-256 of the secret", stored)
	}
}

// TestASecretThatIsNotAValidTokenIsRefused covers what a caller can present: a value without the
// prefix, a value with the prefix that matches nothing, and an empty value.
func TestASecretThatIsNotAValidTokenIsRefused(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	store := openTokensAt(t, filepath.Join(t.TempDir(), "gohorizon.db"), testInstance, &now)
	if _, _, err := store.Create(context.Background(), "dashboard", PermissionRead, "mark"); err != nil {
		t.Fatalf("Create: %v", err)
	}

	for _, presented := range []string{"", "not-a-token", tokenPrefix + "unknown-secret"} {
		if _, err := store.Authenticate(context.Background(), presented); !errors.Is(err, ErrTokenRefused) {
			t.Fatalf("Authenticate(%q) = %v, want ErrTokenRefused", presented, err)
		}
	}
}

// TestARevokedTokenIsRefusedAtOnce: a revoked token stops working on the next request, and revoking
// it again says it was already gone instead of succeeding silently.
func TestARevokedTokenIsRefusedAtOnce(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	store := openTokensAt(t, filepath.Join(t.TempDir(), "gohorizon.db"), testInstance, &now)
	record, secret, err := store.Create(context.Background(), "ci", PermissionOperator, "mark")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := store.Revoke(context.Background(), record.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, err := store.Authenticate(context.Background(), secret); !errors.Is(err, ErrTokenRefused) {
		t.Fatalf("a revoked token authenticated: %v", err)
	}
	if err := store.Revoke(context.Background(), record.ID); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("revoking twice = %v, want ErrTokenNotFound", err)
	}
}

// TestARotatedTokenKeepsWorkingForItsOverlapAndNoLonger: during the overlap the old and new tokens
// both work; once it has passed, only the new one does.
func TestARotatedTokenKeepsWorkingForItsOverlapAndNoLonger(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	store := openTokensAt(t, filepath.Join(t.TempDir(), "gohorizon.db"), testInstance, &now)
	old, oldSecret, err := store.Create(context.Background(), "ci", PermissionOperator, "mark")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	fresh, freshSecret, err := store.Rotate(context.Background(), old.ID, DefaultRotationOverlap, "mark")
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if fresh.Name != old.Name || fresh.Permission != old.Permission || fresh.RotatedFrom != old.ID {
		t.Fatalf("replacement %+v does not carry the old token's name, permission and link", fresh)
	}
	if _, err := store.Authenticate(context.Background(), oldSecret); err != nil {
		t.Fatalf("the old token refused during its overlap: %v", err)
	}
	if _, err := store.Authenticate(context.Background(), freshSecret); err != nil {
		t.Fatalf("the new token refused: %v", err)
	}

	now = now.Add(DefaultRotationOverlap)
	if _, err := store.Authenticate(context.Background(), oldSecret); !errors.Is(err, ErrTokenRefused) {
		t.Fatalf("the old token still worked after its overlap: %v", err)
	}
	if _, err := store.Authenticate(context.Background(), freshSecret); err != nil {
		t.Fatalf("the new token refused after the overlap: %v", err)
	}
}

func TestRotatingWithNoOverlapEndsTheOldTokenAtOnce(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	store := openTokensAt(t, filepath.Join(t.TempDir(), "gohorizon.db"), testInstance, &now)
	old, oldSecret, err := store.Create(context.Background(), "ci", PermissionRead, "mark")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if _, _, err := store.Rotate(context.Background(), old.ID, 0, "mark"); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if _, err := store.Authenticate(context.Background(), oldSecret); !errors.Is(err, ErrTokenRefused) {
		t.Fatalf("the old token worked after a zero overlap: %v", err)
	}
}

// TestATokenAlreadyInItsOverlapCannotBeRotatedAgain: rotating a retiring token would restart its window,
// and a chain of such rotations could keep the first token alive past the overlap limit.
func TestATokenAlreadyInItsOverlapCannotBeRotatedAgain(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	store := openTokensAt(t, filepath.Join(t.TempDir(), "gohorizon.db"), testInstance, &now)
	old, _, err := store.Create(context.Background(), "ci", PermissionRead, "mark")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, _, err := store.Rotate(context.Background(), old.ID, DefaultRotationOverlap, "mark"); err != nil {
		t.Fatalf("first Rotate: %v", err)
	}

	if _, _, err := store.Rotate(context.Background(), old.ID, DefaultRotationOverlap, "mark"); err == nil {
		t.Fatal("a token already in its overlap was rotated again")
	}
}

func TestRotationRefusesAnOverlapOutsideTheAllowedRange(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	store := openTokensAt(t, filepath.Join(t.TempDir(), "gohorizon.db"), testInstance, &now)
	old, _, err := store.Create(context.Background(), "ci", PermissionRead, "mark")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	for _, overlap := range []time.Duration{-time.Second, MaxOverlap + time.Second} {
		if _, _, err := store.Rotate(context.Background(), old.ID, overlap, "mark"); err == nil {
			t.Fatalf("Rotate accepted an overlap of %s", overlap)
		}
	}
}

func TestARevokedTokenCannotBeRotated(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	store := openTokensAt(t, filepath.Join(t.TempDir(), "gohorizon.db"), testInstance, &now)
	old, _, err := store.Create(context.Background(), "ci", PermissionRead, "mark")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := store.Revoke(context.Background(), old.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	if _, _, err := store.Rotate(context.Background(), old.ID, DefaultRotationOverlap, "mark"); err == nil {
		t.Fatal("a revoked token was rotated back into service")
	}
}

// TestATokenMintedForAnotherInstanceIsRefused: the database sits beside one install's storage, so a
// token presented to a service reading the same database under another identifier is not its own.
func TestATokenMintedForAnotherInstanceIsRefused(t *testing.T) {
	storage := filepath.Join(t.TempDir(), "gohorizon.db")
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)

	first := openTokensAt(t, storage, testInstance, &now)
	_, secret, err := first.Create(context.Background(), "ci", PermissionOperator, "mark")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := first.Authenticate(context.Background(), secret); err != nil {
		t.Fatalf("the minting instance refused its own token: %v", err)
	}

	other := openTokensAt(t, storage, "11111111-2222-4333-8444-555555555555", &now)
	if _, err := other.Authenticate(context.Background(), secret); !errors.Is(err, ErrTokenRefused) {
		t.Fatalf("another instance accepted the token: %v", err)
	}
}

func TestCreateChecksTheNameThePermissionAndTheCreator(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	store := openTokensAt(t, filepath.Join(t.TempDir(), "gohorizon.db"), testInstance, &now)
	ctx := context.Background()

	if _, _, err := store.Create(ctx, "ci", "administrator", "mark"); err == nil {
		t.Fatal("a permission above operator was accepted")
	}
	if _, _, err := store.Create(ctx, "  ", PermissionRead, "mark"); err == nil {
		t.Fatal("a blank name was accepted")
	}
	if _, _, err := store.Create(ctx, "ci", PermissionRead, ""); err == nil {
		t.Fatal("a token with no creating human was accepted")
	}
}

// TestAStoredPermissionCannotExceedItsRoleCheck: the database refuses a permission the code does not
// know, so a row written by hand cannot grant more than read or operator.
func TestAStoredPermissionCannotExceedItsRoleCheck(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	store := openTokensAt(t, filepath.Join(t.TempDir(), "gohorizon.db"), testInstance, &now)

	_, err := store.db.Exec(`INSERT INTO machine_tokens (id, name, permission, instance_id, secret_hash, created_by, created_at)
		VALUES ('x', 'x', 'administrator', ?, 'h', 'mark', 0)`, testInstance)
	if err == nil {
		t.Fatal("the database accepted a permission outside read and operator")
	}
}

func TestRoleForAnswersAReadTokenAsAViewer(t *testing.T) {
	if RoleFor(PermissionRead) != RoleViewer {
		t.Fatalf("read token answered as %q", RoleFor(PermissionRead))
	}
	if RoleFor(PermissionOperator) != RoleOperator {
		t.Fatalf("operator token answered as %q", RoleFor(PermissionOperator))
	}
}
