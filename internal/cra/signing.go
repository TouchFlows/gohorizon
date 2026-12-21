package cra

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// ChecksumsFileName is the name of the checksum list signed for a release.
const ChecksumsFileName = "SHA256SUMS"

// ParsePublicKeyPEM reads an Ed25519 public key in PEM PKIX format.
func ParsePublicKeyPEM(data []byte) (ed25519.PublicKey, error) {
	if strings.Contains(strings.ToUpper(string(data)), "PLACEHOLDER") {
		return nil, fmt.Errorf("release signing public key is a placeholder; replace docs/cra/release-signing-public-key.pem and record its fingerprint before the first release")
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("public key file contains no PEM block")
	}
	if block.Type != "PUBLIC KEY" {
		return nil, fmt.Errorf("public key PEM block is %q, want PUBLIC KEY", block.Type)
	}
	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse public key: %w", err)
	}
	public, ok := key.(ed25519.PublicKey)
	if !ok {
		return nil, fmt.Errorf("public key is not Ed25519")
	}
	return public, nil
}

// ParsePrivateKeyPEM reads an Ed25519 private key in PEM PKCS#8 format.
func ParsePrivateKeyPEM(data []byte) (ed25519.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("private key contains no PEM block")
	}
	if block.Type != "PRIVATE KEY" {
		return nil, fmt.Errorf("private key PEM block is %q, want PRIVATE KEY", block.Type)
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse private key: %w", err)
	}
	private, ok := key.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("private key is not Ed25519")
	}
	return private, nil
}

// PublicKeyFingerprint returns SHA256 over the DER SubjectPublicKeyInfo.
func PublicKeyFingerprint(public ed25519.PublicKey) (string, error) {
	der, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(der)
	return "SHA256:" + hex.EncodeToString(sum[:]), nil
}

// SignChecksums returns a base64 detached Ed25519 signature over the checksum bytes.
func SignChecksums(private ed25519.PrivateKey, checksums []byte) string {
	signature := ed25519.Sign(private, checksums)
	return base64.StdEncoding.EncodeToString(signature) + "\n"
}

// VerifySignature checks a base64 detached signature over data.
func VerifySignature(public ed25519.PublicKey, data, signature []byte) error {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(signature)))
	if err != nil {
		return fmt.Errorf("signature is not valid base64: %w", err)
	}
	if len(raw) != ed25519.SignatureSize {
		return fmt.Errorf("signature has %d bytes, want %d", len(raw), ed25519.SignatureSize)
	}
	if !ed25519.Verify(public, data, raw) {
		return fmt.Errorf("signature verification failed: signature does not match the public key or the checksum file was changed")
	}
	return nil
}

// Checksum is one entry in SHA256SUMS.
type Checksum struct {
	Path string
	Hash string
}

// WriteChecksums writes a sorted SHA256SUMS file for every file under dir,
// excluding the output file and its .sig companion.
func WriteChecksums(dir, out string) (int, error) {
	dir = filepath.Clean(dir)
	out = filepath.Clean(out)
	sigPath := out + ".sig"
	var paths []string
	err := filepath.WalkDir(dir, func(current string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		clean := filepath.Clean(current)
		if clean == out || clean == sigPath {
			return nil
		}
		paths = append(paths, current)
		return nil
	})
	if err != nil {
		return 0, err
	}
	sort.Strings(paths)
	var builder strings.Builder
	for _, file := range paths {
		digest, err := hashFile(file)
		if err != nil {
			return 0, err
		}
		rel, err := filepath.Rel(dir, file)
		if err != nil {
			return 0, err
		}
		fmt.Fprintf(&builder, "%s  %s\n", digest, filepath.ToSlash(rel))
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return 0, err
	}
	if err := os.WriteFile(out, []byte(builder.String()), 0o644); err != nil {
		return 0, err
	}
	return len(paths), nil
}

// ParseChecksums reads SHA256SUMS lines in the sha256sum text format.
func ParseChecksums(data []byte) ([]Checksum, error) {
	var entries []Checksum
	seen := map[string]bool{}
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, fmt.Errorf("checksum line %d is malformed", i+1)
		}
		digest := strings.ToLower(fields[0])
		if len(digest) != 64 {
			return nil, fmt.Errorf("checksum line %d has an invalid SHA-256 value", i+1)
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return nil, fmt.Errorf("checksum line %d has an invalid SHA-256 value", i+1)
		}
		name := strings.TrimPrefix(fields[1], "*")
		clean := path.Clean(name)
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(clean) {
			return nil, fmt.Errorf("checksum line %d has an unsafe path %q", i+1, name)
		}
		if seen[clean] {
			return nil, fmt.Errorf("checksum line %d repeats path %q", i+1, clean)
		}
		seen[clean] = true
		entries = append(entries, Checksum{Path: clean, Hash: digest})
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("checksum file has no entries")
	}
	return entries, nil
}

// VerifyRelease checks the detached signature over checksums, then checks every
// listed file under dir. It returns the number of verified files.
func VerifyRelease(dir string, checksums, signature []byte, public ed25519.PublicKey) (int, error) {
	if err := VerifySignature(public, checksums, signature); err != nil {
		return 0, err
	}
	entries, err := ParseChecksums(checksums)
	if err != nil {
		return 0, err
	}
	dir = filepath.Clean(dir)
	for _, entry := range entries {
		resolved := filepath.Join(dir, filepath.FromSlash(entry.Path))
		rel, err := filepath.Rel(dir, resolved)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return 0, fmt.Errorf("checksum path %q escapes the release directory", entry.Path)
		}
		digest, err := hashFile(resolved)
		if err != nil {
			if os.IsNotExist(err) {
				return 0, fmt.Errorf("checksummed file %s is missing", entry.Path)
			}
			return 0, fmt.Errorf("read %s: %w", entry.Path, err)
		}
		if !strings.EqualFold(digest, entry.Hash) {
			return 0, fmt.Errorf("checksum mismatch for %s: expected %s, got %s", entry.Path, entry.Hash, digest)
		}
	}
	return len(entries), nil
}

func hashFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
