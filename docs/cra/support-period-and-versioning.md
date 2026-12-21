# Support period, version identification and updates

**Status:** draft for pre-launch preparation. Not legal advice. Legal review is open.

## 1. Support period

The CRA requires the support period to be stated to the customer at the time of
purchase and to be at least five years unless the expected use is shorter.

**Proposed rule (OPEN (business)):** a support period of at least five years from the
date each commercial version is first placed on the market, stated in the order or
contract. The exact duration and whether per-release or per-product is still a
decision.

For each commercial release, record:

| Field | Value |
|---|---|
| Product and version | to record |
| First placed on the market | to record |
| Support end date | to record |
| Security update channel | to record |
| Owner | to assign |

Until a version has its own recorded support end date, this preparation must not be
presented as a support commitment.

## 2. Version identification

- The binary reports its version with `gohorizon version`.
- `GET /api/v1/health` includes the version.
- `internal/version/version.go` is the single source of the release string.
- Release artifacts and the SBOM must carry the same version string.
- Customers need the version string to report a vulnerability or ask for support.

**OPEN (engineering):** define the release version format (semantic versioning) and
how it maps to `internal/version.Version` and release tags.

## 3. Update path

The current repository has no packaged update mechanism. Customers install and update
the binary from release artifacts.

Proposed update guidance for the commercial edition:

1. Take the new binary from the official release channel.
2. Verify the `SHA256SUMS` signature and every artifact hash with `cragate verify` (see `release-signing-key.md`).
3. Stop the service or replace the binary and restart under the service manager.
4. Run `gohorizon validate -config <path>` and check `/api/v1/health` for the new
   version.

**OPEN (engineering/business):** provision the signing key and fingerprint, define the
release channel, supported upgrade path, and whether an automated update mechanism is
offered.

## 4. Security advisories

- Publish advisories for security fixes that affect supported versions.
- State affected versions, fixed version, workaround if any, and severity.
- Use the coordinated disclosure process in `vulnerability-handling.md`.
- Send advisories to customers with a supported commercial licence.

**OPEN (business):** choose the advisory channel and subscriber list.

## 5. End of support

State the support end date for each version. After the end date, no security updates
are promised. Customers must be told before support ends.
