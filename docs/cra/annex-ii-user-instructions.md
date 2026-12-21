# Annex II user security instructions (draft)

**Status:** draft for pre-launch preparation. Not legal advice. Legal review is open.
This is not yet customer-facing text for a sold product.

These instructions will accompany the GoHorizon commercial enterprise edition when it
is placed on the market. The operator installs and runs the product on their own host.

## 1. Intended use and security environment

GoHorizon is a queue operations and worker orchestration control plane. It supervises
application workers and may expose operational controls over application
infrastructure and job queues.

Install it on a trusted host in a trusted network. GoHorizon treats producers and the
Redis instance as trusted. Do not expose the dashboard or API directly to the public
internet.

## 2. Secure installation

1. Create a dedicated service account and directories as described in `README.md`.
2. Install the binary under a path owned by root and readable by the service account.
3. Keep configuration in a file readable only by the service account and administrators.
4. Install and enable the provided systemd unit and log rotation configuration.
5. Place the HTTP endpoint behind a TLS-terminating reverse proxy.
6. Restrict network access so that only trusted hosts reach the HTTP port, Redis and the
   application database.

## 3. Secure configuration

- **Enable authentication.** Set `server.auth.users` with strong passwords and use at
  least one administrator. Authentication is off until users are configured.
- **Set the session key.** Provide a random signing key of at least the minimum length
  through the environment variable named by `server.auth.session_key_env`. Keep it
  secret and out of the configuration file.
- **Use least privilege.** Assign `viewer`, `operator` or `administrator` roles as
  needed. Limit administrator accounts.
- **Protect Redis.** Use a password and, where available, TLS. Restrict Redis to trusted
  hosts. Enable AOF and `noeviction` when native job pipelines are configured, as
  required by the service.
- **Protect secrets.** Keep Redis credentials, database credentials and signing keys in
  environment variables or a secret store, not in public files or logs.
- **Protect the storage directory.** Keep the SQLite history and audit file readable
  only by the service account and administrators.
- **Validate configuration.** Run `gohorizon validate -config <path>` before starting
  or restarting the service.
- **Keep within the trusted network.** Do not connect untrusted producers to a shared
  Redis instance unless the deployment provides isolation.

## 4. Secure use

- Check `GET /api/v1/health` and `/metrics` after installation and after upgrades.
- Review audit records for administrative actions.
- Treat dead-letter and job payloads as potentially sensitive. Access them only when
  needed.
- Back up the storage directory and configuration according to your own policy.
- Sign in only over HTTPS. Sign out of shared browsers.

## 5. Verify release artifacts

Every release ships with `SHA256SUMS`, a detached signature `SHA256SUMS.sig`, the
binary, SBOM, manifest and CRA evidence files. Verify the signature and every hash
before you install the release.

1. Get the public key and its fingerprint from the official repository:
   `docs/cra/release-signing-public-key.pem` and
   `docs/cra/release-signing-public-key.fingerprint`.
2. Compare the fingerprint with the value published in the release notes. Do not
   trust a key whose fingerprint does not match.
3. In the folder that contains the downloaded artifacts, run:

   ```sh
   go run ./cmd/cragate verify \
     -checksums dist/SHA256SUMS \
     -signature dist/SHA256SUMS.sig \
     -public-key docs/cra/release-signing-public-key.pem \
     -fingerprint "<expected fingerprint from the repository>"
   ```

   From the GoHorizon source tree, use that command with the paths to your downloaded
   files. The output must say `release verification OK` and the expected fingerprint.
4. If verification fails for a tampered file, missing signature, wrong key or
   fingerprint mismatch, do not install the release. Report it through
   `SECURITY.md`.

## 6. Updates and support

- Install security updates for supported versions from the official release channel.
- Verify release artifacts before installing them, as described in section 5.
- Report vulnerabilities privately as described in `SECURITY.md`.
- Support end date for this version: [TO BE RECORDED AT PURCHASE]
- **OPEN (business):** define the support period and the advisory channel before sale.

## 7. How to identify the version

Run `gohorizon version`, or read `version` in `GET /api/v1/health`. Give this version
when you report a problem.

## 8. More information

- `README.md`: installation, configuration and operations.
- `docs/runbook.md`: alerts and recovery steps.
- `SECURITY.md`: private vulnerability reporting.
- `docs/cra/support-period-and-versioning.md`: support and update policy (draft).
