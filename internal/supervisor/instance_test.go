package supervisor

import (
	"os"
	"path/filepath"
	"testing"
)

// TestTheInstanceIdentifierIsCreatedOnceAndKept: a restart reads back the identifier the first start
// wrote, so a manager that tracks an instance by it does not see a new one each time it comes up.
func TestTheInstanceIdentifierIsCreatedOnceAndKept(t *testing.T) {
	dir := t.TempDir()

	first, err := loadOrCreateInstanceID(dir)
	if err != nil {
		t.Fatalf("first start: %v", err)
	}
	if !uuidV4.MatchString(first) {
		t.Fatalf("identifier %q is not a version-4 UUID", first)
	}

	second, err := loadOrCreateInstanceID(dir)
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	if second != first {
		t.Fatalf("restart changed the identifier from %q to %q", first, second)
	}
}

// TestInstancesWithSeparateStorageGetDifferentIdentifiers: two installs that keep their storage apart
// are told apart, even when their configuration is identical.
func TestInstancesWithSeparateStorageGetDifferentIdentifiers(t *testing.T) {
	a, err := loadOrCreateInstanceID(t.TempDir())
	if err != nil {
		t.Fatalf("instance a: %v", err)
	}
	b, err := loadOrCreateInstanceID(t.TempDir())
	if err != nil {
		t.Fatalf("instance b: %v", err)
	}
	if a == b {
		t.Fatalf("two instances share the identifier %q", a)
	}
}

// TestAnInvalidInstanceFileIsReplaced: a file that does not hold a UUID is not an identity, so the next
// start writes a new one rather than publishing whatever the file contains.
func TestAnInvalidInstanceFileIsReplaced(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, instanceIDFile)
	if err := os.WriteFile(path, []byte("not-a-uuid\n"), 0o600); err != nil {
		t.Fatalf("seed invalid file: %v", err)
	}

	id, err := loadOrCreateInstanceID(dir)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !uuidV4.MatchString(id) {
		t.Fatalf("identifier %q is not a version-4 UUID", id)
	}

	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read stored identifier: %v", err)
	}
	if string(stored) != id+"\n" {
		t.Fatalf("stored %q, want the returned identifier %q", stored, id)
	}
}
