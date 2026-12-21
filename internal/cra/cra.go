// Package cra holds the pre-launch Cyber Resilience Act evidence gate for the
// future GoHorizon commercial enterprise edition. It checks that the evidence
// files exist and carry their required markers. It does not certify compliance.
package cra

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Evidence is one required file in the CRA readiness set. Markers are literal
// strings that must appear in the file, so an empty placeholder file fails the gate.
type Evidence struct {
	Path    string
	Markers []string
}

// RequiredEvidence is the CRA evidence set that must be present before a
// commercial release. Paths are relative to the repository root.
var RequiredEvidence = []Evidence{
	{Path: "SECURITY.md", Markers: []string{"Reporting a vulnerability"}},
	{Path: "docs/cra/README.md", Markers: []string{"pre-launch preparation"}},
	{Path: "docs/cra/scope-and-classification.md", Markers: []string{"Customer self-hosting", "not sold"}},
	{Path: "docs/cra/product-register.md", Markers: []string{"Product rows", "Pre-launch preparation only"}},
	{Path: "docs/cra/risk-assessment.md", Markers: []string{"risk assessment"}},
	{Path: "docs/cra/enterprise-service-threat-model.md", Markers: []string{"Threat model", "Trust boundaries", "Residual risk"}},
	{Path: "docs/cra/technical-documentation.md", Markers: []string{"Annex VII"}},
	{Path: "docs/cra/support-period-and-versioning.md", Markers: []string{"support period", "Version identification"}},
	{Path: "docs/cra/vulnerability-handling.md", Markers: []string{"Reporting a vulnerability"}},
	{Path: "docs/cra/incident-reporting-runbook.md", Markers: []string{"24 hours", "72 hours"}},
	{Path: "docs/cra/annex-ii-user-instructions.md", Markers: []string{"Annex II"}},
	{Path: "docs/cra/eu-declaration-of-conformity-template.md", Markers: []string{"NOT A COMPLETED DECLARATION"}},
	{Path: "docs/cra/self-assessment-module-a.md", Markers: []string{"NOT A COMPLETED SELF-ASSESSMENT"}},
	{Path: "docs/cra/supplier-due-diligence.md", Markers: []string{"Third-party component due diligence"}},
	{Path: "docs/cra/release-signing-key.md", Markers: []string{"Ed25519", "CRA_SIGNING_PRIVATE_KEY", "Fingerprint"}},
	{Path: "docs/cra/release-checklist.md", Markers: []string{"24-hour and 72-hour"}},
}

// Check returns a list of problems with the evidence set under root. An empty
// list means every required file exists, is not empty and contains its markers.
func Check(root string) []string {
	var problems []string
	for _, ev := range RequiredEvidence {
		path := filepath.Join(root, filepath.FromSlash(ev.Path))
		data, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				problems = append(problems, fmt.Sprintf("missing required evidence: %s", ev.Path))
			} else {
				problems = append(problems, fmt.Sprintf("cannot read %s: %v", ev.Path, err))
			}
			continue
		}
		text := string(data)
		if strings.TrimSpace(text) == "" {
			problems = append(problems, fmt.Sprintf("empty required evidence: %s", ev.Path))
			continue
		}
		for _, marker := range ev.Markers {
			if !strings.Contains(text, marker) {
				problems = append(problems, fmt.Sprintf("%s is missing required marker %q", ev.Path, marker))
			}
		}
	}
	return problems
}

// CheckRelease returns the evidence problems plus the release requirement that
// the SBOM must include PHP production components.
func CheckRelease(root string) []string {
	problems := Check(root)
	if err := requirePHPComponents(root); err != nil {
		problems = append(problems, err.Error())
	}
	return problems
}
