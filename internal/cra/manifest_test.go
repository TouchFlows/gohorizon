package cra

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func sha256Of(data string) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

func TestBuildManifestHashesReleaseArtifactsAndEvidence(t *testing.T) {
	root := t.TempDir()
	writeEvidenceSet(t, root)
	write := func(rel, content string) {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	write("dist/gohorizon", "binary-content")
	write("dist/gohorizon-sbom.cdx.json", "{\"bomFormat\":\"CycloneDX\"}")

	manifest, err := BuildManifest(root, "v1.2.3", "abc123", "dist/gohorizon", "dist/gohorizon-sbom.cdx.json")
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	if manifest.Tag != "v1.2.3" || manifest.Commit != "abc123" {
		t.Fatalf("tag = %q, commit = %q", manifest.Tag, manifest.Commit)
	}
	if manifest.GoVersion != runtime.Version() {
		t.Fatalf("go_version = %q, want %q", manifest.GoVersion, runtime.Version())
	}
	if _, err := time.Parse(time.RFC3339, manifest.GeneratedAt); err != nil {
		t.Fatalf("generated_at %q is not RFC3339: %v", manifest.GeneratedAt, err)
	}
	if manifest.Binary.Path != "dist/gohorizon" || manifest.Binary.SHA256 != sha256Of("binary-content") {
		t.Fatalf("binary artifact = %+v", manifest.Binary)
	}
	if manifest.SBOM.Path != "dist/gohorizon-sbom.cdx.json" || manifest.SBOM.SHA256 != sha256Of("{\"bomFormat\":\"CycloneDX\"}") {
		t.Fatalf("sbom artifact = %+v", manifest.SBOM)
	}
	if len(manifest.Evidence) != len(RequiredEvidence) {
		t.Fatalf("evidence count = %d, want %d", len(manifest.Evidence), len(RequiredEvidence))
	}
	for i, ev := range RequiredEvidence {
		got := manifest.Evidence[i]
		if got.Path != ev.Path {
			t.Fatalf("evidence[%d].path = %q, want %q", i, got.Path, ev.Path)
		}
		if got.SHA256 != sha256Of(strings.Join(ev.Markers, "\n")+"\n") {
			t.Fatalf("evidence[%d] sha256 = %q", i, got.SHA256)
		}
	}

	out := filepath.Join(t.TempDir(), "nested", "manifest.json")
	if err := WriteManifest(out, manifest); err != nil {
		t.Fatalf("WriteManifest: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var decoded ReleaseManifest
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("manifest is not valid JSON: %v", err)
	}
	if decoded.Tag != "v1.2.3" || decoded.Binary.SHA256 != manifest.Binary.SHA256 {
		t.Fatalf("decoded manifest = %+v", decoded)
	}
}

func TestBuildManifestRejectsMissingInputs(t *testing.T) {
	root := t.TempDir()
	writeEvidenceSet(t, root)
	if _, err := BuildManifest(root, "v1.0.0", "abc", "missing-binary", "missing-sbom"); err == nil {
		t.Fatal("a missing binary was accepted")
	}
	if _, err := BuildManifest(root, "v1.0.0", "abc", "binary", "missing-sbom"); err == nil {
		t.Fatal("a missing SBOM was accepted")
	}
	if _, err := BuildManifest(root, "", "abc", "binary", "sbom"); err == nil {
		t.Fatal("an empty tag was accepted")
	}
}
