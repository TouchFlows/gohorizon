package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	return root
}

func TestCheckPassesOnRepository(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"check", "-root", repoRoot(t)}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "CRA evidence gate: OK") {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestCheckFailsWithoutEvidence(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"check", "-root", t.TempDir()}, &stdout, &stderr); code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "missing required evidence") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestSBOMWritesJSONFile(t *testing.T) {
	out := filepath.Join(t.TempDir(), "sbom.cdx.json")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"sbom", "-root", repoRoot(t), "-version", "9.9.9", "-out", out}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read SBOM: %v", err)
	}
	var doc struct {
		BOMFormat  string `json:"bomFormat"`
		Components []any  `json:"components"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("SBOM is not valid JSON: %v", err)
	}
	if doc.BOMFormat != "CycloneDX" || len(doc.Components) == 0 {
		t.Fatalf("bomFormat = %q, components = %d", doc.BOMFormat, len(doc.Components))
	}
}

func TestReleaseCheckFlagFailsWithoutEvidence(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"check", "-release", "-root", t.TempDir()}, &stdout, &stderr); code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "missing required evidence") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestReleaseSBOMFailsWithoutComposerLock(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"sbom", "-release", "-root", t.TempDir(), "-version", "1.0.0"}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "packages/laravel/composer.lock") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestUsageExitCode(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(nil, &stdout, &stderr); code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
}
