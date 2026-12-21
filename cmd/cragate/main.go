// Command cragate checks the pre-launch CRA evidence set and generates an SBOM.
//
//	cragate check [-root path] [-release]
//	cragate sbom  [-root path] [-version v] [-out path] [-release]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/gohorizon/gohorizon/internal/cra"
	"github.com/gohorizon/gohorizon/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "check":
		return runCheck(args[1:], stdout, stderr)
	case "sbom":
		return runSBOM(args[1:], stdout, stderr)
	default:
		usage(stderr)
		return 2
	}
}

func runCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", ".", "repository root")
	release := fs.Bool("release", false, "also require PHP components for a release SBOM")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	problems := cra.Check(*root)
	if *release {
		problems = cra.CheckRelease(*root)
	}
	if len(problems) > 0 {
		for _, problem := range problems {
			fmt.Fprintln(stderr, problem)
		}
		return 1
	}
	if *release {
		fmt.Fprintf(stdout, "CRA release gate: OK (%d files, PHP components present)\n", len(cra.RequiredEvidence))
		return 0
	}
	fmt.Fprintf(stdout, "CRA evidence gate: OK (%d files)\n", len(cra.RequiredEvidence))
	return 0
}

func runSBOM(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sbom", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", ".", "repository root")
	releaseVersion := fs.String("version", version.Version, "product version for the SBOM")
	out := fs.String("out", "", "output file (default stdout)")
	release := fs.Bool("release", false, "require PHP components in the SBOM")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	var sbom cra.SBOM
	var err error
	if *release {
		sbom, err = cra.GenerateReleaseSBOM(*root, *releaseVersion)
	} else {
		sbom, err = cra.GenerateSBOM(*root, *releaseVersion)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	payload, err := json.MarshalIndent(sbom, "", "  ")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	payload = append(payload, '\n')
	if *out == "" {
		_, _ = stdout.Write(payload)
		return 0
	}
	if err := os.WriteFile(filepath.Clean(*out), payload, 0o644); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s (%d components)\n", *out, len(sbom.Components))
	return 0
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: cragate check [-root path] [-release]")
	fmt.Fprintln(w, "       cragate sbom [-root path] [-version v] [-out path] [-release]")
}
