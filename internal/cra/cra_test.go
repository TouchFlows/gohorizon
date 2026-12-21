package cra

import (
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

func TestCheckPassesOnRepositoryEvidence(t *testing.T) {
	if problems := Check(repoRoot(t)); len(problems) > 0 {
		t.Fatalf("CRA evidence check failed:\n%s", strings.Join(problems, "\n"))
	}
}

func TestCheckRequiresEnterpriseThreatModel(t *testing.T) {
	root := t.TempDir()
	writeEvidenceSet(t, root)
	path := filepath.Join(root, "docs", "cra", "enterprise-service-threat-model.md")
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove threat model: %v", err)
	}
	want := "missing required evidence: docs/cra/enterprise-service-threat-model.md"
	found := false
	for _, problem := range Check(root) {
		if problem == want {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("a missing enterprise service threat model passed the gate")
	}
}

func TestCheckReportsMissingFile(t *testing.T) {
	root := t.TempDir()
	problems := Check(root)
	want := "missing required evidence: SECURITY.md"
	found := false
	for _, problem := range problems {
		if problem == want {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("problems = %v; want %q", problems, want)
	}
}

func TestCheckReportsMissingMarker(t *testing.T) {
	root := t.TempDir()
	for _, ev := range RequiredEvidence {
		path := filepath.Join(root, filepath.FromSlash(ev.Path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte("placeholder without markers\n"), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	problems := Check(root)
	if len(problems) == 0 {
		t.Fatal("a placeholder evidence set passed the gate")
	}
	for _, problem := range problems {
		if !strings.Contains(problem, "missing required marker") {
			t.Fatalf("unexpected problem: %s", problem)
		}
	}
}

func TestCheckReportsEmptyFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "SECURITY.md")
	if err := os.WriteFile(path, []byte("   \n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	problems := Check(root)
	found := false
	for _, problem := range problems {
		if problem == "empty required evidence: SECURITY.md" {
			found = true
		}
	}
	if !found {
		t.Fatalf("an empty evidence file passed the gate: %v", problems)
	}
}

func TestGenerateSBOMIncludesAllEcosystems(t *testing.T) {
	sbom, err := GenerateSBOM(repoRoot(t), "test-version")
	if err != nil {
		t.Fatalf("GenerateSBOM: %v", err)
	}
	if sbom.BOMFormat != "CycloneDX" || sbom.SpecVersion != "1.5" {
		t.Fatalf("bomFormat = %q, specVersion = %q", sbom.BOMFormat, sbom.SpecVersion)
	}
	if sbom.Metadata.Component.Version != "test-version" {
		t.Fatalf("component version = %q, want test-version", sbom.Metadata.Component.Version)
	}
	if len(sbom.Components) == 0 {
		t.Fatal("SBOM has no components")
	}
	var goCount, npmCount, composerCount int
	for _, c := range sbom.Components {
		switch {
		case strings.HasPrefix(c.PURL, "pkg:golang/"):
			goCount++
		case strings.HasPrefix(c.PURL, "pkg:npm/"):
			npmCount++
		case strings.HasPrefix(c.PURL, "pkg:composer/"):
			composerCount++
		default:
			t.Fatalf("unexpected purl %q", c.PURL)
		}
		if c.Name == "" || c.Version == "" {
			t.Fatalf("component with empty name or version: %+v", c)
		}
	}
	if goCount == 0 || npmCount == 0 {
		t.Fatalf("components by ecosystem: go=%d npm=%d", goCount, npmCount)
	}
	if _, err := os.Stat(filepath.Join(repoRoot(t), "packages/laravel/composer.lock")); err == nil && composerCount == 0 {
		t.Fatal("composer.lock exists but the SBOM has no composer components")
	}
}

func TestComposerComponentsParsesLock(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "packages", "laravel")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	lock := `{"packages":[{"name":"laravel/framework","version":"v13.43.0"}],"packages-dev":[{"name":"phpunit/phpunit","version":"12.0.0"}]}`
	if err := os.WriteFile(filepath.Join(dir, "composer.lock"), []byte(lock), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	components, err := composerComponents(root)
	if err != nil {
		t.Fatalf("composerComponents: %v", err)
	}
	if len(components) != 1 || components[0].Name != "laravel/framework" || components[0].Version != "13.43.0" {
		t.Fatalf("components = %+v", components)
	}
}

func TestComposerComponentsSkipsMissingLock(t *testing.T) {
	components, err := composerComponents(t.TempDir())
	if err != nil || len(components) != 0 {
		t.Fatalf("components = %v, err = %v; want none and no error", components, err)
	}
}

func TestGenerateSBOMRejectsEmptyVersion(t *testing.T) {
	if _, err := GenerateSBOM(repoRoot(t), ""); err == nil {
		t.Fatal("empty version was accepted")
	}
}

func writeEvidenceSet(t *testing.T, root string) {
	t.Helper()
	for _, ev := range RequiredEvidence {
		path := filepath.Join(root, filepath.FromSlash(ev.Path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		content := strings.Join(ev.Markers, "\n") + "\n"
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
}

func TestCheckReleaseRejectsMissingComposerLock(t *testing.T) {
	root := t.TempDir()
	writeEvidenceSet(t, root)
	problems := CheckRelease(root)
	if len(problems) != 1 || !strings.Contains(problems[0], "packages/laravel/composer.lock") {
		t.Fatalf("problems = %v; want one missing PHP lock problem", problems)
	}
}

func TestCheckReleaseAcceptsComposerLock(t *testing.T) {
	root := t.TempDir()
	writeEvidenceSet(t, root)
	dir := filepath.Join(root, "packages", "laravel")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	lock := `{"packages":[{"name":"laravel/framework","version":"v13.43.0"}]}`
	if err := os.WriteFile(filepath.Join(dir, "composer.lock"), []byte(lock), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if problems := CheckRelease(root); len(problems) > 0 {
		t.Fatalf("release check failed with a lock file: %v", problems)
	}
}

// writeSBOMFixture creates a self-contained module with a committed npm lock
// and, when withComposer is true, a PHP lock file.
func writeSBOMFixture(t *testing.T, withComposer bool) string {
	t.Helper()
	root := t.TempDir()
	write := func(rel, content string) {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	write("go.mod", "module example.com/fixture\n\ngo 1.26.0\n")
	write("cmd/gohorizon/main.go", "package main\n\nfunc main() {}\n")
	write("web/package-lock.json", `{"packages":{"":{"name":"fixture"},"node_modules/react":{"version":"19.3.1"}}}`)
	if withComposer {
		write("packages/laravel/composer.lock", `{"packages":[{"name":"laravel/framework","version":"v13.43.0"}]}`)
	}
	return root
}

func TestGenerateSBOMAllowsCleanCheckoutWithoutComposerLock(t *testing.T) {
	root := writeSBOMFixture(t, false)
	sbom, err := GenerateSBOM(root, "clean")
	if err != nil {
		t.Fatalf("GenerateSBOM on clean checkout: %v", err)
	}
	sawNPM := false
	for _, c := range sbom.Components {
		if strings.HasPrefix(c.PURL, "pkg:composer/") {
			t.Fatalf("clean checkout without lock has PHP component: %+v", c)
		}
		if strings.HasPrefix(c.PURL, "pkg:npm/") {
			sawNPM = true
		}
	}
	if !sawNPM {
		t.Fatal("clean checkout SBOM has no npm component")
	}
}

func TestGenerateReleaseSBOMRejectsMissingComposerLock(t *testing.T) {
	root := writeSBOMFixture(t, false)
	_, err := GenerateReleaseSBOM(root, "release")
	if err == nil || !strings.Contains(err.Error(), "packages/laravel/composer.lock") {
		t.Fatalf("err = %v; want missing composer.lock error", err)
	}
}

func TestGenerateReleaseSBOMIncludesPHPComponents(t *testing.T) {
	root := writeSBOMFixture(t, true)
	sbom, err := GenerateReleaseSBOM(root, "release")
	if err != nil {
		t.Fatalf("GenerateReleaseSBOM: %v", err)
	}
	for _, c := range sbom.Components {
		if c.PURL == "pkg:composer/laravel/framework@13.43.0" {
			return
		}
	}
	t.Fatalf("release SBOM has no PHP component: %+v", sbom.Components)
}
