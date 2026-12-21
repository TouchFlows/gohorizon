# Cybersecurity risk assessment (planned commercial edition)

**Status:** draft for pre-launch preparation. Not legal advice. Legal review is open.

This assessment covers the planned GoHorizon commercial enterprise edition and the
Community core delivered with it. It must be kept current through design, build,
delivery and maintenance.

## 1. Assets and trust boundaries

| Asset | Risk if lost or misused |
|---|---|
| Worker supervision and process control | Unauthorised worker restart, stop or launch; disruption of application queues |
| Redis coordination and job streams | Unauthorised job actions, lock takeover, job loss or duplicate execution |
| Application database and credentials | Read or write outside the tenant scope through the native job sink |
| Dashboard, HTTP API and machine tokens | Unauthorised operator actions; account or token misuse |
| Audit log and operational history (SQLite) | Loss of accountability and incident evidence |
| Embedded dashboard bundle and binary | Supply-chain tampering |
| Configuration and secrets (YAML, environment) | Credential exposure; open API if authentication is disabled |
| Commercial management service and licence data (planned) | Unauthorised enterprise features; exposure of customer data |

Trust boundaries: operator browser to HTTP API, commercial management service to
Community HTTP API (machine token and delegated assertions), GoHorizon to Redis,
GoHorizon to the application database and PHP CLI, release build to customer host.
The enterprise service flows, actors and threats are detailed in
[enterprise-service-threat-model.md](enterprise-service-threat-model.md).

## 2. Threats and risks

Likelihood and impact are qualitative (low / medium / high).

| # | Threat | Likelihood | Impact | Current or planned control | State |
|---|---|---|---|---|---|
| R1 | API exposed without authentication | Medium | High | Auth is off until `server.auth.users` is set; service documentation requires a reverse proxy or auth; systemd unit runs as a dedicated user | Check deployment guide, secure default before sale |
| R2 | Weak or leaked session signing key or password | Medium | High | Minimum key length enforced; PBKDF2 hashes; five failed sign-ins lock the address for one minute | Existing; document key handling in Annex II |
| R3 | Machine token misuse or replay | Medium | High | Scoped token per instance, hashed storage, separate read/operator permissions, rotation overlap, signed short-lived delegated assertions | Existing (ADRs 0018, 0020); verify before sale |
| R4 | Unauthorised worker control or queue actions | Medium | High | Session authentication, roles, CSRF protection, capability gating, audit records | Existing; verify commercial additions keep the same checks |
| R5 | Redis compromise or untrusted network producer | Medium | High | TLS option for Redis; namespaced keys; trusted-network assumption for producers is documented | **OPEN (engineering):** document network isolation in Annex II; reassess per-application Redis ACLs |
| R6 | Job payload or envelope handling flaw | Medium | Medium | Envelope validation, JSON Schema validation, permanent rejection of bad payloads, bounded payload size | Existing; add to test evidence |
| R7 | Supply-chain compromise of Go, npm or PHP dependencies | Medium | High | Lock files, dependency notices, SBOM per release (new), dependency updates, daily scheduled vulnerability audit plus audit on each push and pull request | **OPEN (engineering):** assign the response owner and fix time for failed audits |
| R8 | Insecure update path or version confusion | Medium | Medium | Version in CLI and health; release checklist; Ed25519 signing of `SHA256SUMS` with `cragate sign`/`verify`, SBOM and release manifest in the `v*` release workflow | **OPEN (business/engineering):** provision the release signing key (public key is a placeholder), decide key rotation/revocation and the update channel |
| R9 | New enterprise service adds attack surface | Medium | High | Separate process, public contracts only, no Redis access, audited delegated actions; threat model in `enterprise-service-threat-model.md` | Threat model written (`docs/cra/enterprise-service-threat-model.md`); **OPEN (engineering):** verify the commercial service against it before launch |
| R10 | Incident evidence loss or late report | Low | High | Structured audit log, runbook in this folder | **OPEN (legal/engineering):** ENISA SRP access and CSIRT France contact |
| R11 | Default configuration is insecure | Medium | Medium | Validation refuses unsafe combinations; auth off by default is a deployment choice | **OPEN (business):** decide secure default for commercial packaging |
| R12 | Personal or customer data in logs, streams or dead letters | Medium | High | Runbook warns about payload content; dead-letter payloads kept only as needed | Document retention and access in Annex II |

## 3. Essential security requirements mapping

| Requirement area | Where addressed | State |
|---|---|---|
| Secure by default | Auth, roles, CSRF, validation, TLS options | Review commercial defaults (R1, R11) |
| Access control | Session roles, machine tokens, capability gating | Existing |
| Confidentiality and integrity | TLS in transit for Redis and HTTPS termination; local SQLite permissions | Document operator duties |
| Availability and resilience | Lock fencing, graceful shutdown, advisory-only health failures | Existing |
| Secure update path | Version identification, release checklist, SBOM, signed checksums | Key provisioning and update policy open |
| Logging and audit | Structured audit lines, shared audit file | Existing |
| Vulnerability handling | `SECURITY.md`, `vulnerability-handling.md` | Procedure drafted |
| User information (Annex II) | `annex-ii-user-instructions.md` | Draft, legal review open |

## 4. Residual risks and sign-off

**OPEN (business/engineering):** review R1, R4, R5, R7, R8, R9, R10, R11 and record
accepted residual risks before the first commercial sale.

**OPEN (legal):** approve this assessment as part of the technical documentation.

## 5. Review trigger

Review on each commercial release, after any security incident, and at least once a
year. Record the reviewer, date and changes in the release evidence.
