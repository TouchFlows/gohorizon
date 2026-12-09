package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tokenConfig writes a configuration whose storage sits in a fresh directory, which is where the
// token database and the instance identifier are kept.
func tokenConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "gohorizon.yaml")
	body := "storage:\n  path: " + filepath.Join(dir, "gohorizon.db") + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

// secretFrom reads the secret a create or rotate printed; it is the only place it is ever shown.
func secretFrom(t *testing.T, output string) string {
	t.Helper()
	for _, line := range strings.Split(output, "\n") {
		if value, ok := strings.CutPrefix(line, "secret: "); ok {
			return value
		}
	}
	t.Fatalf("no secret in output:\n%s", output)
	return ""
}

func idFrom(t *testing.T, output string) string {
	t.Helper()
	for _, line := range strings.Split(output, "\n") {
		if value, ok := strings.CutPrefix(line, "id: "); ok {
			return value
		}
	}
	t.Fatalf("no id in output:\n%s", output)
	return ""
}

// TestTheTokenCommandsCreateListRotateAndRevoke drives the whole host-side lifecycle through the
// command, and checks that the secret is printed by create and never by list.
func TestTheTokenCommandsCreateListRotateAndRevoke(t *testing.T) {
	config := tokenConfig(t)
	var out, errOut bytes.Buffer

	if code := runToken([]string{"create", "-config", config, "-name", "ci", "-permission", "operator"}, &out, &errOut); code != 0 {
		t.Fatalf("create exited %d: %s", code, errOut.String())
	}
	created := out.String()
	secret := secretFrom(t, created)
	id := idFrom(t, created)
	if !strings.HasPrefix(secret, "gho_") {
		t.Fatalf("secret %q lacks the token prefix", secret)
	}

	out.Reset()
	if code := runToken([]string{"list", "-config", config}, &out, &errOut); code != 0 {
		t.Fatalf("list exited %d: %s", code, errOut.String())
	}
	if strings.Contains(out.String(), secret) || !strings.Contains(out.String(), id) {
		t.Fatalf("list shows the secret or hides the id:\n%s", out.String())
	}

	out.Reset()
	if code := runToken([]string{"rotate", "-config", config, "-id", id}, &out, &errOut); code != 0 {
		t.Fatalf("rotate exited %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "keeps working for 24h0m0s") {
		t.Fatalf("rotate did not say how long the old token lasts:\n%s", out.String())
	}

	out.Reset()
	if code := runToken([]string{"rotate", "-config", config, "-id", id, "-overlap", "0"}, &out, &errOut); code == 0 {
		t.Fatal("rotating a token that is already in its overlap exited 0")
	}

	out.Reset()
	if code := runToken([]string{"revoke", "-config", config, "-id", id}, &out, &errOut); code != 0 {
		t.Fatalf("revoke exited %d: %s", code, errOut.String())
	}
	out.Reset()
	if code := runToken([]string{"revoke", "-config", config, "-id", id}, &out, &errOut); code == 0 {
		t.Fatal("revoking a token twice exited 0")
	}
}

func TestTheTokenCommandRefusesAConfigWithoutStorage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gohorizon.yaml")
	if err := os.WriteFile(path, []byte("server: {}\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	var out, errOut bytes.Buffer
	if code := runToken([]string{"create", "-config", path, "-name", "ci", "-permission", "read"}, &out, &errOut); code == 0 {
		t.Fatal("a token was minted for a configuration with no storage to bind it to")
	}
	if !strings.Contains(errOut.String(), "storage.path") {
		t.Fatalf("the refusal does not name the missing setting: %q", errOut.String())
	}
}

// TestTheTokenCreateRegistersAnAssertionKey: a token created with a PEM public key is listed as able to
// make delegated requests, and a file that is not a key mints nothing.
func TestTheTokenCreateRegistersAnAssertionKey(t *testing.T) {
	config := tokenConfig(t)
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	der, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		t.Fatalf("MarshalPKIXPublicKey: %v", err)
	}
	keyPath := filepath.Join(t.TempDir(), "enterprise.pub.pem")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	var out, errOut bytes.Buffer

	if code := runToken([]string{"create", "-config", config, "-name", "enterprise", "-permission", "operator", "-assertion-key", keyPath}, &out, &errOut); code != 0 {
		t.Fatalf("create with a key exited %d: %s", code, errOut.String())
	}
	out.Reset()
	if code := runToken([]string{"list", "-config", config}, &out, &errOut); code != 0 {
		t.Fatalf("list exited %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "\tkey\n") {
		t.Fatalf("list does not show the token can make delegated requests:\n%s", out.String())
	}

	notAKey := filepath.Join(t.TempDir(), "not-a-key.pem")
	if err := os.WriteFile(notAKey, []byte("not pem"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	out.Reset()
	if code := runToken([]string{"create", "-config", config, "-name", "bad", "-permission", "operator", "-assertion-key", notAKey}, &out, &errOut); code == 0 {
		t.Fatal("a file that is not a key was accepted")
	}
	out.Reset()
	if code := runToken([]string{"list", "-config", config}, &out, &errOut); code != 0 {
		t.Fatalf("list exited %d: %s", code, errOut.String())
	}
	if strings.Contains(out.String(), "\tbad\t") {
		t.Fatalf("a refused create still minted a token:\n%s", out.String())
	}
}

// TestTheTokenRekeyReplacesTheAssertionKey: rekey takes a new PEM key for an existing token, and an
// operator who gives a file that is not a key gets an error and no change.
func TestTheTokenRekeyReplacesTheAssertionKey(t *testing.T) {
	config := tokenConfig(t)
	var out, errOut bytes.Buffer
	if code := runToken([]string{"create", "-config", config, "-name", "enterprise", "-permission", "operator"}, &out, &errOut); code != 0 {
		t.Fatalf("create exited %d: %s", code, errOut.String())
	}
	id := idFrom(t, out.String())

	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	der, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		t.Fatalf("MarshalPKIXPublicKey: %v", err)
	}
	keyPath := filepath.Join(t.TempDir(), "next.pub.pem")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}

	out.Reset()
	if code := runToken([]string{"rekey", "-config", config, "-id", id, "-assertion-key", keyPath, "-overlap", "1h"}, &out, &errOut); code != 0 {
		t.Fatalf("rekey exited %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "keeps verifying for 1h0m0s") {
		t.Fatalf("rekey did not say how long the old key keeps working:\n%s", out.String())
	}

	out.Reset()
	if code := runToken([]string{"rekey", "-config", config, "-id", id, "-assertion-key", filepath.Join(t.TempDir(), "missing.pem")}, &out, &errOut); code == 0 {
		t.Fatal("rekey with a missing key file exited 0")
	}
}

// TestTheTokenCommandsAuditEachChange: a create and a revoke each write an audit line to the service log's
// format, a refused revoke is recorded as refused, and the secret never appears in the log.
func TestTheTokenCommandsAuditEachChange(t *testing.T) {
	config := tokenConfig(t)
	var out, errOut bytes.Buffer

	if code := runToken([]string{"create", "-config", config, "-name", "ci", "-permission", "operator"}, &out, &errOut); code != 0 {
		t.Fatalf("create exited %d: %s", code, errOut.String())
	}
	secret := secretFrom(t, out.String())
	id := idFrom(t, out.String())
	if !strings.Contains(errOut.String(), `"msg":"audit"`) || !strings.Contains(errOut.String(), `"action":"token-create"`) ||
		!strings.Contains(errOut.String(), `"outcome":"allowed"`) {
		t.Fatalf("create wrote no allowed token-create audit line:\n%s", errOut.String())
	}

	errOut.Reset()
	if code := runToken([]string{"revoke", "-config", config, "-id", "no-such-token"}, &out, &errOut); code == 0 {
		t.Fatal("revoking an unknown token exited 0")
	}
	if !strings.Contains(errOut.String(), `"action":"token-revoke"`) || !strings.Contains(errOut.String(), `"outcome":"refused"`) {
		t.Fatalf("a refused revoke wrote no refused audit line:\n%s", errOut.String())
	}

	errOut.Reset()
	if code := runToken([]string{"revoke", "-config", config, "-id", id}, &out, &errOut); code != 0 {
		t.Fatalf("revoke exited %d: %s", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), `"action":"token-revoke"`) || !strings.Contains(errOut.String(), `"outcome":"allowed"`) {
		t.Fatalf("revoke wrote no allowed audit line:\n%s", errOut.String())
	}
	if strings.Contains(errOut.String(), secret) {
		t.Fatal("the audit output contains a token secret")
	}
}

// TestTheTokenChangesAreWrittenToTheSharedFile: a change lands in the audit file beside storage, where the
// service writes too.
func TestTheTokenChangesAreWrittenToTheSharedFile(t *testing.T) {
	config := tokenConfig(t)
	var out, errOut bytes.Buffer
	if code := runToken([]string{"create", "-config", config, "-name", "ci", "-permission", "operator"}, &out, &errOut); code != 0 {
		t.Fatalf("create exited %d: %s", code, errOut.String())
	}
	body, err := os.ReadFile(filepath.Join(filepath.Dir(config), "audit.log"))
	if err != nil {
		t.Fatalf("the shared audit file was not written: %v", err)
	}
	if !strings.Contains(string(body), `"action":"token-create"`) || !strings.Contains(string(body), `"outcome":"allowed"`) {
		t.Fatalf("the shared file has no token-create line:\n%s", body)
	}
}

// TestATokenChangeIsRefusedWhenItCannotBeRecorded: no change happens unless its line can be written first.
func TestATokenChangeIsRefusedWhenItCannotBeRecorded(t *testing.T) {
	config := tokenConfig(t)
	if err := os.Mkdir(filepath.Join(filepath.Dir(config), "audit.log"), 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	var out, errOut bytes.Buffer
	if code := runToken([]string{"create", "-config", config, "-name", "ci", "-permission", "operator"}, &out, &errOut); code == 0 {
		t.Fatal("a change was made although its audit line could not be written")
	}
	if strings.Contains(out.String(), "secret:") {
		t.Fatal("a secret was printed for a token that was refused")
	}
	if !strings.Contains(errOut.String(), "audit file") {
		t.Fatalf("the refusal does not name the audit file: %q", errOut.String())
	}
}
