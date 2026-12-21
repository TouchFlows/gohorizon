package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gohorizon/gohorizon/internal/cra"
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

func TestEvidenceWritesManifest(t *testing.T) {
	root := repoRoot(t)
	tmp := t.TempDir()
	binary := filepath.Join(tmp, "gohorizon")
	sbom := filepath.Join(tmp, "sbom.json")
	out := filepath.Join(tmp, "manifest.json")
	for _, path := range []string{binary, sbom} {
		if err := os.WriteFile(path, []byte("content"), 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"evidence", "-root", root, "-tag", "v1.0.0", "-commit", "abc123", "-binary", binary, "-sbom", sbom, "-out", out}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var manifest struct {
		Tag      string `json:"tag"`
		Commit   string `json:"commit"`
		Evidence []any  `json:"evidence"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatalf("manifest is not valid JSON: %v", err)
	}
	if manifest.Tag != "v1.0.0" || manifest.Commit != "abc123" || len(manifest.Evidence) == 0 {
		t.Fatalf("manifest = %+v", manifest)
	}
}

func TestEvidenceRequiresFlags(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"evidence"}, &stdout, &stderr); code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
}

func testSigningKeys(t *testing.T) (string, string) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		t.Fatalf("marshal public: %v", err)
	}
	privDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatalf("marshal private: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER}))
}

func TestVerifyCommandValidTamperedAndMissingInputs(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gohorizon"), []byte("binary"), 0o644); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"checksums", "-dir", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("checksums exit = %d, stderr = %s", code, stderr.String())
	}
	pubPEM, privPEM := testSigningKeys(t)
	pubPath := filepath.Join(t.TempDir(), "public.pem")
	if err := os.WriteFile(pubPath, []byte(pubPEM), 0o644); err != nil {
		t.Fatalf("write public key: %v", err)
	}
	t.Setenv("GOHORIZON_TEST_SIGNING_KEY", privPEM)
	stdout.Reset()
	stderr.Reset()
	checksums := filepath.Join(dir, cra.ChecksumsFileName)
	if code := run([]string{"sign", "-key-env", "GOHORIZON_TEST_SIGNING_KEY", "-checksums", checksums}, &stdout, &stderr); code != 0 {
		t.Fatalf("sign exit = %d, stderr = %s", code, stderr.String())
	}
	stderr.Reset()
	if code := run([]string{"verify", "-checksums", checksums, "-public-key", pubPath}, &stdout, &stderr); code != 0 {
		t.Fatalf("verify exit = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "release verification OK") {
		t.Fatalf("stdout = %q", stdout.String())
	}

	if err := os.WriteFile(filepath.Join(dir, "gohorizon"), []byte("tampered"), 0o644); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"verify", "-checksums", checksums, "-public-key", pubPath}, &stdout, &stderr); code != 1 {
		t.Fatalf("tampered exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "checksum mismatch") {
		t.Fatalf("stderr = %q", stderr.String())
	}

	if err := os.Remove(checksums + ".sig"); err != nil {
		t.Fatalf("remove signature: %v", err)
	}
	stderr.Reset()
	if code := run([]string{"verify", "-checksums", checksums, "-public-key", pubPath}, &stdout, &stderr); code != 1 {
		t.Fatalf("missing signature exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "missing signature file") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestVerifyCommandRejectsWrongKey(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gohorizon"), []byte("binary"), 0o644); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"checksums", "-dir", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("checksums exit = %d", code)
	}
	_, privPEM := testSigningKeys(t)
	pubPEM, _ := testSigningKeys(t)
	pubPath := filepath.Join(t.TempDir(), "public.pem")
	if err := os.WriteFile(pubPath, []byte(pubPEM), 0o644); err != nil {
		t.Fatalf("write public key: %v", err)
	}
	t.Setenv("GOHORIZON_TEST_SIGNING_KEY", privPEM)
	checksums := filepath.Join(dir, cra.ChecksumsFileName)
	if code := run([]string{"sign", "-key-env", "GOHORIZON_TEST_SIGNING_KEY", "-checksums", checksums}, &stdout, &stderr); code != 0 {
		t.Fatalf("sign exit = %d, stderr = %s", code, stderr.String())
	}
	stderr.Reset()
	if code := run([]string{"verify", "-checksums", checksums, "-public-key", pubPath}, &stdout, &stderr); code != 1 {
		t.Fatalf("wrong key exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "signature verification failed") {
		t.Fatalf("stderr = %q", stderr.String())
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
