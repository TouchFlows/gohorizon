package cra

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testKeyPair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey, []byte, []byte) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		t.Fatalf("marshal public key: %v", err)
	}
	privDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	pubPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER})
	privPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER})
	return public, private, pubPEM, privPEM
}

func releaseFixture(t *testing.T) (string, ed25519.PublicKey, ed25519.PrivateKey, []byte, []byte) {
	t.Helper()
	public, private, pubPEM, privPEM := testKeyPair(t)
	dir := t.TempDir()
	for _, name := range []string{"gohorizon", "gohorizon-sbom.cdx.json", "gohorizon-release-manifest.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("content of "+name), 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
	}
	if _, err := WriteChecksums(dir, filepath.Join(dir, ChecksumsFileName)); err != nil {
		t.Fatalf("WriteChecksums: %v", err)
	}
	return dir, public, private, pubPEM, privPEM
}

func TestVerifyReleaseAcceptsValidSignatureAndChecksums(t *testing.T) {
	dir, public, private, _, _ := releaseFixture(t)
	checksums, err := os.ReadFile(filepath.Join(dir, ChecksumsFileName))
	if err != nil {
		t.Fatalf("read checksums: %v", err)
	}
	signature := []byte(SignChecksums(private, checksums))
	count, err := VerifyRelease(dir, checksums, signature, public)
	if err != nil {
		t.Fatalf("VerifyRelease: %v", err)
	}
	if count != 3 {
		t.Fatalf("verified %d files, want 3", count)
	}
	fingerprint, err := PublicKeyFingerprint(public)
	if err != nil || !strings.HasPrefix(fingerprint, "SHA256:") {
		t.Fatalf("fingerprint = %q, err = %v", fingerprint, err)
	}
}

func TestVerifyReleaseRejectsTamperedArtifact(t *testing.T) {
	dir, public, private, _, _ := releaseFixture(t)
	checksums, _ := os.ReadFile(filepath.Join(dir, ChecksumsFileName))
	signature := []byte(SignChecksums(private, checksums))
	if err := os.WriteFile(filepath.Join(dir, "gohorizon"), []byte("tampered"), 0o644); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	_, err := VerifyRelease(dir, checksums, signature, public)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch for gohorizon") {
		t.Fatalf("err = %v; want checksum mismatch", err)
	}
}

func TestVerifyReleaseRejectsTamperedChecksumFile(t *testing.T) {
	dir, public, private, _, _ := releaseFixture(t)
	checksums, _ := os.ReadFile(filepath.Join(dir, ChecksumsFileName))
	signature := []byte(SignChecksums(private, checksums))
	tamperedChecksums := []byte(strings.Replace(string(checksums), "gohorizon-sbom.cdx.json", "other.json", 1))
	_, err := VerifyRelease(dir, tamperedChecksums, signature, public)
	if err == nil || !strings.Contains(err.Error(), "signature verification failed") {
		t.Fatalf("err = %v; want signature failure", err)
	}
}

func TestVerifyReleaseRejectsMissingArtifact(t *testing.T) {
	dir, public, private, _, _ := releaseFixture(t)
	checksums, _ := os.ReadFile(filepath.Join(dir, ChecksumsFileName))
	signature := []byte(SignChecksums(private, checksums))
	if err := os.Remove(filepath.Join(dir, "gohorizon-release-manifest.json")); err != nil {
		t.Fatalf("remove: %v", err)
	}
	_, err := VerifyRelease(dir, checksums, signature, public)
	if err == nil || !strings.Contains(err.Error(), "is missing") {
		t.Fatalf("err = %v; want missing file", err)
	}
}

func TestVerifyReleaseRejectsWrongKeyAndMissingSignature(t *testing.T) {
	dir, _, private, _, _ := releaseFixture(t)
	otherPublic, _, _, _ := testKeyPair(t)
	checksums, _ := os.ReadFile(filepath.Join(dir, ChecksumsFileName))
	signature := []byte(SignChecksums(private, checksums))
	if _, err := VerifyRelease(dir, checksums, signature, otherPublic); err == nil || !strings.Contains(err.Error(), "signature verification failed") {
		t.Fatalf("wrong key err = %v", err)
	}
	if _, err := VerifyRelease(dir, checksums, nil, otherPublic); err == nil {
		t.Fatal("a missing signature was accepted")
	}
}

func TestParsePublicKeyPEMRejectsPlaceholder(t *testing.T) {
	if _, err := ParsePublicKeyPEM([]byte("PLACEHOLDER: not a real key\n")); err == nil || !strings.Contains(err.Error(), "placeholder") {
		t.Fatalf("err = %v; want placeholder error", err)
	}
}

func TestWriteChecksumsSkipsOutputAndSignature(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"gohorizon", "SHA256SUMS.sig"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	if _, err := WriteChecksums(dir, filepath.Join(dir, ChecksumsFileName)); err != nil {
		t.Fatalf("WriteChecksums: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, ChecksumsFileName))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	entries, err := ParseChecksums(data)
	if err != nil {
		t.Fatalf("ParseChecksums: %v", err)
	}
	if len(entries) != 1 || entries[0].Path != "gohorizon" {
		t.Fatalf("entries = %+v; want only gohorizon", entries)
	}
}
