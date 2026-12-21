package cra

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Artifact is one file in the release evidence set with its SHA-256 digest.
type Artifact struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// ReleaseManifest records what a release evidence set contains.
type ReleaseManifest struct {
	Product     string     `json:"product"`
	Tag         string     `json:"tag"`
	Commit      string     `json:"commit"`
	GoVersion   string     `json:"go_version"`
	GeneratedAt string     `json:"generated_at"`
	Binary      Artifact   `json:"binary"`
	SBOM        Artifact   `json:"sbom"`
	Evidence    []Artifact `json:"evidence"`
}

// BuildManifest hashes the release binary, SBOM and required CRA evidence files.
// Paths are relative to root unless they are absolute.
func BuildManifest(root, tag, commit, binaryPath, sbomPath string) (ReleaseManifest, error) {
	if strings.TrimSpace(tag) == "" {
		return ReleaseManifest{}, fmt.Errorf("tag is empty")
	}
	if strings.TrimSpace(commit) == "" {
		return ReleaseManifest{}, fmt.Errorf("commit is empty")
	}
	if strings.TrimSpace(binaryPath) == "" {
		return ReleaseManifest{}, fmt.Errorf("binary path is empty")
	}
	if strings.TrimSpace(sbomPath) == "" {
		return ReleaseManifest{}, fmt.Errorf("sbom path is empty")
	}

	binary, err := hashArtifact(root, binaryPath)
	if err != nil {
		return ReleaseManifest{}, fmt.Errorf("binary: %w", err)
	}
	sbom, err := hashArtifact(root, sbomPath)
	if err != nil {
		return ReleaseManifest{}, fmt.Errorf("sbom: %w", err)
	}
	evidence := make([]Artifact, 0, len(RequiredEvidence))
	for _, ev := range RequiredEvidence {
		artifact, err := hashArtifact(root, ev.Path)
		if err != nil {
			return ReleaseManifest{}, fmt.Errorf("evidence %s: %w", ev.Path, err)
		}
		evidence = append(evidence, artifact)
	}
	return ReleaseManifest{
		Product:     "github.com/gohorizon/gohorizon",
		Tag:         tag,
		Commit:      commit,
		GoVersion:   runtime.Version(),
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Binary:      binary,
		SBOM:        sbom,
		Evidence:    evidence,
	}, nil
}

// WriteManifest writes the manifest as indented JSON.
func WriteManifest(path string, manifest ReleaseManifest) error {
	payload, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, payload, 0o644)
}

func hashArtifact(root, path string) (Artifact, error) {
	resolved := path
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(root, path)
	}
	file, err := os.Open(resolved)
	if err != nil {
		return Artifact{}, err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return Artifact{}, err
	}
	return Artifact{
		Path:   filepath.ToSlash(path),
		SHA256: hex.EncodeToString(hash.Sum(nil)),
	}, nil
}
