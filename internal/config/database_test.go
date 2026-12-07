package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeDSNFile writes a DSN file with the given mode and returns its path.
func writeDSNFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	return path
}

func TestDSNFileIsReadTrimmedWhenOnlyItsOwnerCanRead(t *testing.T) {
	path := writeDSNFile(t, "app:secret@tcp(127.0.0.1:3306)/tenant_admo?parseTime=true\n", 0o600)
	dsn, err := Database{DSNFile: path}.DSN()
	if err != nil {
		t.Fatalf("DSN: %v", err)
	}
	if want := "app:secret@tcp(127.0.0.1:3306)/tenant_admo?parseTime=true"; dsn != want {
		t.Errorf("DSN = %q, want the file's content without its trailing newline", dsn)
	}
}

// A DSN that group or others can read is refused, and the refusal does not echo the DSN.
func TestDSNFileReadableByOthersIsRefusedWithoutEchoingIt(t *testing.T) {
	path := writeDSNFile(t, "app:secret@tcp(127.0.0.1:3306)/tenant_admo", 0o640)
	_, err := Database{DSNFile: path}.DSN()
	if err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("DSN = %v, want the file refused for its permissions", err)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("the refusal %q echoes the DSN", err)
	}
}

func TestDSNFileThatIsMissingIsAnError(t *testing.T) {
	_, err := Database{DSNFile: filepath.Join(t.TempDir(), "absent")}.DSN()
	if err == nil || !strings.Contains(err.Error(), "database.dsn_file") {
		t.Fatalf("DSN = %v, want an error naming database.dsn_file", err)
	}
}

func TestDSNEnvStillResolvesWhenNoFileIsNamed(t *testing.T) {
	t.Setenv("GOHORIZON_TEST_DSN_ENV", "app:pw@tcp(127.0.0.1:3306)/tenant_admo")
	dsn, err := Database{DSNEnv: "GOHORIZON_TEST_DSN_ENV"}.DSN()
	if err != nil || dsn != "app:pw@tcp(127.0.0.1:3306)/tenant_admo" {
		t.Fatalf("DSN = %q, %v; want the variable's value", dsn, err)
	}
}

// A pipeline needs exactly one way to reach its database, so the configuration cannot leave the
// connection without a source or give it two.
func TestAPipelineNeedsExactlyOneDatabaseSource(t *testing.T) {
	withFile := strings.Replace(nativeTenant, "dsn_env: GOHORIZON_TENANT_ADMO_DSN", "dsn_file: /etc/gohorizon/secrets/tenant-admo.dsn", 1)
	if _, err := parseValidate(t, minimal+withFile); err != nil {
		t.Errorf("Validate with dsn_file = %v, want it accepted", err)
	}

	both := strings.Replace(nativeTenant, "dsn_env: GOHORIZON_TENANT_ADMO_DSN", "dsn_env: GOHORIZON_TENANT_ADMO_DSN\n      dsn_file: /etc/gohorizon/secrets/tenant-admo.dsn", 1)
	if _, err := parseValidate(t, minimal+both); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Errorf("Validate with both sources = %v, want them refused together", err)
	}

	neither := strings.Replace(nativeTenant, "      dsn_env: GOHORIZON_TENANT_ADMO_DSN\n", "", 1)
	if _, err := parseValidate(t, minimal+neither); err == nil || !strings.Contains(err.Error(), "required when a pipeline is configured") {
		t.Errorf("Validate with no source = %v, want a pipeline without a database source refused", err)
	}
}
