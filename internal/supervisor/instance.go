package supervisor

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// instanceIDFile sits beside the storage database, so an install keeps its identifier for as long as
// it keeps its storage.
const instanceIDFile = "instance-id"

var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// loadOrCreateInstanceID returns this install's identifier, a random version-4 UUID written to dir on
// first start. A file that does not hold a UUID is replaced.
func loadOrCreateInstanceID(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("instance id directory: %w", err)
	}
	path := filepath.Join(dir, instanceIDFile)

	id, found, err := readInstanceID(path)
	if err != nil {
		return "", err
	}
	if found {
		return id, nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("replace instance id: %w", err)
	}

	id, err = newInstanceUUID()
	if err != nil {
		return "", err
	}
	// O_EXCL makes creation exclusive: when two installs start at once on the same directory, the
	// second one reads back the first one's identifier instead of overwriting it.
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		id, found, err = readInstanceID(path)
		if err != nil {
			return "", err
		}
		if !found {
			return "", fmt.Errorf("instance id file %s changed while it was being created", path)
		}
		return id, nil
	}
	if err != nil {
		return "", fmt.Errorf("create instance id: %w", err)
	}
	if _, err := file.WriteString(id + "\n"); err != nil {
		file.Close()
		return "", fmt.Errorf("write instance id: %w", err)
	}
	if err := file.Close(); err != nil {
		return "", fmt.Errorf("write instance id: %w", err)
	}
	return id, nil
}

// readInstanceID reports the identifier in path and whether the file holds a valid one.
func readInstanceID(path string) (string, bool, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read instance id: %w", err)
	}
	id := strings.TrimSpace(string(raw))
	return id, uuidV4.MatchString(id), nil
}

func newInstanceUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate instance id: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// LoadInstanceID returns the identifier of the install whose storage database is at storagePath,
// creating it on first use exactly as the service does at start, so a command that runs beside the
// service reads the same identity.
func LoadInstanceID(storagePath string) (string, error) {
	return loadOrCreateInstanceID(filepath.Dir(storagePath))
}
