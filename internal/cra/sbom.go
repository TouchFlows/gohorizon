package cra

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/gohorizon/gohorizon/internal/spawn"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// SBOM is a minimal CycloneDX 1.5 JSON document.
type SBOM struct {
	BOMFormat   string       `json:"bomFormat"`
	SpecVersion string       `json:"specVersion"`
	Version     int          `json:"version"`
	Metadata    SBOMMetadata `json:"metadata"`
	Components  []Component  `json:"components"`
}

// SBOMMetadata describes the product and the tool that made the SBOM.
type SBOMMetadata struct {
	Timestamp string      `json:"timestamp"`
	Tools     []Component `json:"tools"`
	Component SBOMProduct `json:"component"`
}

// SBOMProduct identifies the product the SBOM describes.
type SBOMProduct struct {
	Type    string `json:"type"`
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Component is one software component in the SBOM.
type Component struct {
	Type    string `json:"type"`
	Name    string `json:"name"`
	Version string `json:"version"`
	PURL    string `json:"purl,omitempty"`
}

const missingPHPComponents = "release SBOM requires PHP components: packages/laravel/composer.lock is missing or has no production packages"

// GenerateSBOM builds a CycloneDX SBOM for the repository at root with the
// existing Go toolchain and the committed npm and Composer lock files.
// A missing Composer lock file is allowed here so a clean checkout works; use
// GenerateReleaseSBOM for a release.
func GenerateSBOM(root, version string) (SBOM, error) {
	return generateSBOM(root, version, false)
}

// GenerateReleaseSBOM builds an SBOM that must include the PHP production
// components. It fails when packages/laravel/composer.lock is absent or empty.
func GenerateReleaseSBOM(root, version string) (SBOM, error) {
	return generateSBOM(root, version, true)
}

func generateSBOM(root, version string, requirePHP bool) (SBOM, error) {
	if strings.TrimSpace(version) == "" {
		return SBOM{}, fmt.Errorf("version is empty")
	}
	if requirePHP {
		if err := requirePHPComponents(root); err != nil {
			return SBOM{}, err
		}
	}
	goMods, err := goComponents(root)
	if err != nil {
		return SBOM{}, err
	}
	npm, err := npmComponents(root)
	if err != nil {
		return SBOM{}, err
	}
	composer, err := composerComponents(root)
	if err != nil {
		return SBOM{}, err
	}
	components := append(append(goMods, npm...), composer...)
	sort.Slice(components, func(i, j int) bool {
		if components[i].PURL != components[j].PURL {
			return components[i].PURL < components[j].PURL
		}
		return components[i].Name < components[j].Name
	})
	return SBOM{
		BOMFormat:   "CycloneDX",
		SpecVersion: "1.5",
		Version:     1,
		Metadata: SBOMMetadata{
			Timestamp: time.Now().UTC().Format(time.RFC3339),
			Tools: []Component{{
				Type:    "application",
				Name:    "gohorizon-cragate",
				Version: version,
			}},
			Component: SBOMProduct{
				Type:    "application",
				Name:    "github.com/gohorizon/gohorizon",
				Version: version,
			},
		},
		Components: components,
	}, nil
}

// goComponents lists the Go modules compiled into the GoHorizon binary.
func goComponents(root string) ([]Component, error) {
	cmd := exec.Command("go", "list", "-deps", "-f", "{{if .Module}}{{.Module.Path}} {{.Module.Version}}{{end}}", "./cmd/gohorizon")
	cmd.Dir = root
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := spawn.Run(cmd); err != nil {
		return nil, fmt.Errorf("go list -deps: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	seen := map[string]bool{}
	var components []Component
	for _, line := range strings.Split(stdout.String(), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[1] == "" || fields[0] == "github.com/gohorizon/gohorizon" {
			continue
		}
		purl := "pkg:golang/" + fields[0] + "@" + fields[1]
		if seen[purl] {
			continue
		}
		seen[purl] = true
		components = append(components, Component{
			Type:    "library",
			Name:    fields[0],
			Version: fields[1],
			PURL:    purl,
		})
	}
	return components, nil
}

type npmLock struct {
	Packages map[string]struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Dev     bool   `json:"dev"`
	} `json:"packages"`
}

// npmComponents lists the production npm packages in the embedded dashboard.
func npmComponents(root string) ([]Component, error) {
	data, err := os.ReadFile(filepath.Join(root, "web", "package-lock.json"))
	if err != nil {
		return nil, fmt.Errorf("read web/package-lock.json: %w", err)
	}
	var lock npmLock
	if err := json.Unmarshal(data, &lock); err != nil {
		return nil, fmt.Errorf("parse web/package-lock.json: %w", err)
	}
	seen := map[string]bool{}
	var components []Component
	for key, pkg := range lock.Packages {
		if key == "" || pkg.Dev || pkg.Version == "" {
			continue
		}
		name := pkg.Name
		if name == "" {
			if i := strings.LastIndex(key, "node_modules/"); i >= 0 {
				name = key[i+len("node_modules/"):]
			} else {
				name = key
			}
		}
		purl := "pkg:npm/" + name + "@" + pkg.Version
		if name == "" || seen[purl] {
			continue
		}
		seen[purl] = true
		components = append(components, Component{
			Type:    "library",
			Name:    name,
			Version: pkg.Version,
			PURL:    purl,
		})
	}
	return components, nil
}

type composerLock struct {
	Packages []struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"packages"`
}

// requirePHPComponents fails when the PHP production components are absent.
// A release SBOM or release gate must not silently leave them out.
func requirePHPComponents(root string) error {
	components, err := composerComponents(root)
	if err != nil {
		return err
	}
	if len(components) == 0 {
		return fmt.Errorf("%s", missingPHPComponents)
	}
	return nil
}

// composerComponents lists the production PHP packages in the Laravel adapter.
func composerComponents(root string) ([]Component, error) {
	data, err := os.ReadFile(filepath.Join(root, "packages", "laravel", "composer.lock"))
	if err != nil {
		// The Laravel package lock file is gitignored, so a fresh checkout does not
		// have it. The release checklist requires it before generating a release SBOM.
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read packages/laravel/composer.lock: %w", err)
	}
	var lock composerLock
	if err := json.Unmarshal(data, &lock); err != nil {
		return nil, fmt.Errorf("parse packages/laravel/composer.lock: %w", err)
	}
	seen := map[string]bool{}
	var components []Component
	for _, pkg := range lock.Packages {
		if pkg.Name == "" || pkg.Version == "" {
			continue
		}
		version := strings.TrimPrefix(pkg.Version, "v")
		purl := "pkg:composer/" + pkg.Name + "@" + version
		if seen[purl] {
			continue
		}
		seen[purl] = true
		components = append(components, Component{
			Type:    "library",
			Name:    pkg.Name,
			Version: version,
			PURL:    purl,
		})
	}
	return components, nil
}
