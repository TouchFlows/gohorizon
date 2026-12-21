// Command cragate checks the pre-launch CRA evidence set, generates an SBOM
// and writes the release evidence manifest.
//
//	cragate check      [-root path] [-release]
//	cragate sbom       [-root path] [-version v] [-out path] [-release]
//	cragate evidence   [-root path] -tag tag -commit sha -binary path -sbom path -out path
//	cragate checksums  [-dir path] [-out path]
//	cragate sign       [-key-env name] -checksums path [-out path]
//	cragate verify     -checksums path [-signature path] [-public-key path] [-fingerprint fp]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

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
	case "evidence":
		return runEvidence(args[1:], stdout, stderr)
	case "checksums":
		return runChecksums(args[1:], stdout, stderr)
	case "sign":
		return runSign(args[1:], stdout, stderr)
	case "verify":
		return runVerify(args[1:], stdout, stderr)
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

func runEvidence(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("evidence", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", ".", "repository root")
	tag := fs.String("tag", "", "release tag")
	commit := fs.String("commit", "", "release commit SHA")
	binary := fs.String("binary", "", "path to the release binary")
	sbom := fs.String("sbom", "", "path to the release SBOM")
	out := fs.String("out", "", "output manifest path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *tag == "" || *commit == "" || *binary == "" || *sbom == "" || *out == "" {
		fmt.Fprintln(stderr, "evidence requires -tag, -commit, -binary, -sbom and -out")
		return 2
	}
	manifest, err := cra.BuildManifest(*root, *tag, *commit, *binary, *sbom)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := cra.WriteManifest(*out, manifest); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s (%d evidence files)\n", *out, len(manifest.Evidence))
	return 0
}

func runChecksums(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("checksums", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "directory to hash")
	out := fs.String("out", "", "output SHA256SUMS path (default DIR/SHA256SUMS)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *out == "" {
		*out = filepath.Join(*dir, cra.ChecksumsFileName)
	}
	count, err := cra.WriteChecksums(*dir, *out)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s (%d files)\n", *out, count)
	return 0
}

func runSign(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sign", flag.ContinueOnError)
	fs.SetOutput(stderr)
	keyEnv := fs.String("key-env", "CRA_SIGNING_PRIVATE_KEY", "environment variable holding the Ed25519 private key PEM")
	checksums := fs.String("checksums", "", "path to SHA256SUMS")
	out := fs.String("out", "", "signature output path (default CHECKSUMS.sig)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *checksums == "" {
		fmt.Fprintln(stderr, "sign requires -checksums")
		return 2
	}
	if *out == "" {
		*out = *checksums + ".sig"
	}
	raw := os.Getenv(*keyEnv)
	if strings.TrimSpace(raw) == "" {
		fmt.Fprintf(stderr, "environment variable %s is empty; set it from the GitHub secret\n", *keyEnv)
		return 1
	}
	private, err := cra.ParsePrivateKeyPEM([]byte(raw))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	data, err := os.ReadFile(*checksums)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	signature := []byte(cra.SignChecksums(private, data))
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := os.WriteFile(*out, signature, 0o644); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s\n", *out)
	return 0
}

func runVerify(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	checksums := fs.String("checksums", "", "path to SHA256SUMS")
	signature := fs.String("signature", "", "detached signature path (default CHECKSUMS.sig)")
	publicKey := fs.String("public-key", "docs/cra/release-signing-public-key.pem", "Ed25519 public key PEM")
	fingerprint := fs.String("fingerprint", "", "expected SHA256: fingerprint of the public key")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *checksums == "" {
		fmt.Fprintln(stderr, "verify requires -checksums")
		return 2
	}
	if *signature == "" {
		*signature = *checksums + ".sig"
	}
	checksumData, err := os.ReadFile(*checksums)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	signatureData, err := os.ReadFile(*signature)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Fprintf(stderr, "missing signature file %s\n", *signature)
		} else {
			fmt.Fprintln(stderr, err)
		}
		return 1
	}
	keyData, err := os.ReadFile(*publicKey)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	public, err := cra.ParsePublicKeyPEM(keyData)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	actualFingerprint, err := cra.PublicKeyFingerprint(public)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if expected := strings.TrimSpace(*fingerprint); expected != "" && !strings.EqualFold(expected, actualFingerprint) {
		fmt.Fprintf(stderr, "public key fingerprint mismatch: got %s, want %s\n", actualFingerprint, expected)
		return 1
	}
	count, err := cra.VerifyRelease(filepath.Dir(*checksums), checksumData, signatureData, public)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "release verification OK: %d artifacts, public key fingerprint %s\n", count, actualFingerprint)
	return 0
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: cragate check [-root path] [-release]")
	fmt.Fprintln(w, "       cragate sbom [-root path] [-version v] [-out path] [-release]")
	fmt.Fprintln(w, "       cragate evidence [-root path] -tag tag -commit sha -binary path -sbom path -out path")
	fmt.Fprintln(w, "       cragate checksums [-dir path] [-out path]")
	fmt.Fprintln(w, "       cragate sign [-key-env name] -checksums path [-out path]")
	fmt.Fprintln(w, "       cragate verify -checksums path [-signature path] [-public-key path] [-fingerprint fp]")
}
