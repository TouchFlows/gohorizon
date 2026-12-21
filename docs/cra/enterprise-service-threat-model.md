# Threat model: planned commercial enterprise service

**Status:** pre-launch preparation. Not legal advice. Legal review is open.
**Scope:** the planned GoHorizon commercial enterprise management service and its
interaction with a self-hosted GoHorizon Community instance.
**Related:** [risk-assessment.md](risk-assessment.md) (risk R9),
[open-core-design.md](../architecture/open-core-design.md),
[api.md](../api.md), ADRs 0003, 0004, 0009, 0010, 0011, 0014, 0018, 0019, 0020.

The commercial service is **not built and not sold**. This Threat model uses only what
this repository and its ADRs record. Anything that is not recorded is marked as an
assumption or an open decision below.

## 1. What the enterprise service is, and is not

From `docs/architecture/open-core-design.md` (Option A, confirmed by the product owner):

- The commercial management service is a **separate process in a private repository**.
  It calls one or more Community instances through the published `/api/v1` HTTP API.
  It may import `pkg/jobs` at compile time and imports no `internal/*` package.
- It **never connects to Redis** and never reads or writes a job stream, dead-letter
  stream or coordination key. By design it uses only the HTTP API, has no direct
  connection to the application database, and is **not in the job execution path**. A
  management-service outage stops no job.
- Community keeps local authentication, roles, CSRF, session handling, machine tokens
  and delegated user assertions. Community never checks a licence.
- Any licence check lives inside the commercial service, never in Community
  (`open-core-design.md` §6.1 and §6.4).
- Candidate commercial features recorded in `docs/architecture/open-core-assessment.md`
  §3.4 are fleet management, enterprise access (advanced RBAC, SSO, org/team
  permissions), audit and governance, and advanced analytics. They are candidates, not
  designed features; this Threat model does not assume their APIs.

## 2. Assets

| Asset | Why it matters |
|---|---|
| Community worker supervision and process control | Restart, stop or launch of application workers; disruption of queues |
| Community HTTP API and dashboard | Operational state, failed-job data, administrative actions |
| Machine token secrets (`gho_…`) and token database (`machine-tokens.db`) | Bearer access to one Community instance with read or operator permission |
| Delegated assertion signing key (held by the commercial service) | Proof of which human an enterprise request acts for |
| Commercial service licence data and subscription state | Unauthorised use of commercial features; revenue and customer data |
| Commercial service fleet inventory, configuration, user list and logs | Cross-instance view of the customer's deployments and identities |
| Redis job streams, dead-letter streams, coordination keys and telemetry | Job payloads, job execution and the single-supervisor lock |
| Application database (MySQL/MariaDB) and credentials | Application data written by the native job sink |
| PHP CLI and worker processes, Laravel application files | Commands executed on the operator host |
| Community storage directory (`gohorizon.db`, `machine-tokens.db`, `instance-id`, `audit.log`) | History, accountability, token hashes and instance identity |
| Configuration and secrets (YAML, environment variables) | Redis and database credentials, session signing key |
| Prometheus `/metrics` output | Operational state without authentication |
| Release artifacts (binary, SBOM, manifest, checksums, signature) | Supply-chain integrity |

## 3. Actors

| Actor | Trust and intent |
|---|---|
| Customer browser user on the Community dashboard | Authenticated human with a `viewer`, `operator` or `administrator` role |
| Enterprise user (human named in a delegated assertion) | Human who Community must also configure in `server.auth.users` for operator actions |
| Commercial service process | Client of Community; holds a per-instance machine token and assertion private key |
| Community service process | Trusted control plane on the operator host |
| Host operator / administrator | Trusted: runs `gohorizon` and `gohorizon token`, edits configuration, controls the host |
| Trusted producer (Laravel `JobPublisher`, Node SDK) | Trusted by the first-release trusted-network decision (`open-core-design.md` §10.4) |
| Prometheus scraper | Unauthenticated reader of `/metrics` |
| Remote network attacker | Untrusted; must not reach the listener or Redis directly |
| Compromised or malicious enterprise service | Can use its own token and assertion key until revoked; has no Redis or application database access |
| Compromised dependency or release source | Supply-chain attacker |

## 4. Trust boundaries

1. **Browser to Enterprise UI/API** (assumed; the commercial UI and its authentication
   are not designed in this repository).
2. **Browser to Community dashboard/API**: session cookie, CSRF token, or no
   authentication when `server.auth.users` is absent (ADR 0009, ADR 0011).
3. **Enterprise service to Community `/api/v1`**: `Authorization: Bearer` machine token;
   operator actions also carry `X-GoHorizon-On-Behalf-Of` (ADR 0018, ADR 0020).
4. **Community to Redis**: namespaced keys only (`internal/redis`, ADR 0003). Redis
   password and TLS are configuration options. Producers write job streams directly
   to Redis on the trusted network.
5. **Community to the application database**: native job sink using a dedicated user
   with no DDL rights, credentials from `dsn_env` or `dsn_file` (ADR 0015).
6. **Community to PHP CLI and worker processes**: same host, spawned as argument lists
   by the service user (`exec.Command`, no shell).
7. **Operator host boundary**: filesystem permissions, configuration file, environment
   secrets, `machine-tokens.db` (0600), `audit.log` (0600), `instance-id`, systemd unit
   and logs.
8. **Network edge**: the Go `http.Server` serves plain HTTP with no TLS configuration;
   the documented deployment puts a TLS-terminating reverse proxy in front (README,
   Annex II). `/metrics` is outside authentication.
9. **Release pipeline to customer host**: signed artifacts, SBOM and manifest
   (release workflow; signing key provisioning open).

## 5. Data flows

1. **Browser ⇄ Community**: the React bundle is served from the binary. Reads go to
   `/api/v1/*`. The session cookie is HMAC-SHA256 signed, `HttpOnly`, `SameSite=Lax`,
   and `Secure` over TLS or behind a listed `trusted_proxies` proxy. Mutations also
   send `X-CSRF-Token` matching the `gohorizon_csrf` cookie (ADR 0009, ADR 0011).
2. **Browser ⇄ Enterprise**: assumed to be an HTTPS console in front of the commercial
   service. It does not reuse a Community session cookie; no shared session store is
   recorded.
3. **Enterprise → Community API**: outbound request per instance to `/api/v1/health`,
   `/api/v1/capabilities`, history and failed-job reads, dead-letter metadata, and
   operator routes. Reads use the token alone. Operator actions add the short-lived
   Ed25519 assertion (token id, instance id, user, issue/expiry, unique id). Community
   verifies the assertion against the key registered for that token, consumes its
   unique id for replay protection, requires the named user in `server.auth.users`,
   and caps the role at the lower of the user's role and the token permission (ADR
   0020). Community never calls back to Enterprise.
4. **Enterprise → licence check** (assumed local or vendor-side): licence data is
   evaluated inside the commercial service only (`open-core-design.md` §6.1).
   **ASSUMPTION:** any online licence endpoint is not designed in this repository.
5. **Community → Redis**: lock, telemetry and native job stream claim/ack run over
   the configured Redis connection. Enterprise holds no Redis credentials.
6. **Community → application database**: the native job sink writes application tables
   with the scoped account.
7. **Community → PHP CLI**: `gohorizon:capabilities --json`, `gohorizon:inspect`,
   `gohorizon:failed:list --json`, `queue:retry`, `queue:forget` and `queue:work`.
   Worker identifiers come from the pool report and must match a running worker
   (ADR 0011). Failed-job identifiers must be one non-option argument (ADR 0012).
   Application, environment and pipeline names are restricted to `[a-z0-9][a-z0-9-]*`
   (ADR 0003). Native dead-letter requeue and purge act on Redis through the
   service's own key builder, not through PHP (ADR 0017).
8. **Producer → Redis**: PHP and Node producers append envelopes to
   `gohorizon:{application}:{environment}:jobs:{pipeline}` under the trusted-network
   assumption (`job-wire-contract.md`).
9. **Operator host → storage**: `gohorizon.db`, `machine-tokens.db`,
   `instance-id` and `audit.log` live beside `storage.path`. Token CLI changes append
   to the shared audit file and are refused if it cannot be opened; the service refuses
   to start if the audit file cannot be opened (ADR 0018). `instance_id` is published
   in `GET /api/v1/health`.
10. **Prometheus → `/metrics`**: unauthenticated scrape of operational counters and
    gauges, including capability, worker, lock and queue state.

## 6. Threats and controls

Likelihood and impact are qualitative (low / medium / high). "Residual risk" is the
expected risk with the mitigation in place. "Owner" names which part owns the control:
Community core, the commercial service, or a split. "Deployment" is a customer
operator duty documented by Community.

| # | Threat | Likelihood | Impact | Mitigation | Owner | Residual risk |
|---|---|---|---|---|---|---|
| T1 | Compromised enterprise service uses its machine token to read data or act on Community | Medium | High | Token is bound to one instance; read and operator permissions are separate; operator actions need a valid delegated user assertion and the user's configured role; no administrator permission on tokens; no Redis or database credentials in Enterprise; revoke/rotate on the host takes effect without restart (ADR 0018, ADR 0020) | Community core (checks) + commercial service (hardening, secret storage) | Medium |
| T2 | Machine token secret or assertion signing key leaks or is misused | Medium | High | 256-bit token secret shown once and stored only as SHA-256; `machine-tokens.db` is 0600; per-instance binding rejects a copied database on another install; key registration (`token create --assertion-key`) and rotation (`token rekey`) need host access and write audit lines; token rotation with 0–7 day overlap and immediate revoke (ADR 0018, ADR 0020) | Community core (store, rotation, CLI) + commercial service (secret custody) | Medium |
| T3 | Forged, replayed or stale delegated assertion | Medium | High | Assertion is Ed25519-signed with a key registered per token; lasts at most five minutes, is bound to token, instance and unique id; used ids are stored in the token database until expiry, so replay is refused across restarts; Community refuses unknown user, bad signature, wrong token/instance, expired or replayed assertions; effective role is the lower of user role and token permission; an assertion issued more than 60 seconds in the future is refused and expiry is not extended; NTP keeps clocks aligned (ADR 0020) | Community core (verification, role cap); deployment (clock sync) | Low |
| T4 | Brute-force or stuffing of bearer tokens | Low | High | 256-bit token entropy makes guessing infeasible. Bearer attempts are not rate-limited (ADR 0018); keep the port behind a proxy or private network | Community core (documented position); deployment (network restriction) | Low |
| T5 | User lists drift between Enterprise and Community | Medium | Medium | Community requires the asserted user in `server.auth.users` and refuses unknown users; a drifted user left with a high role in Community can still be asserted. Refusals are audited with the reason. User sync is manual today | Commercial service (user lifecycle); Community core (refusal and audit) | Medium |
| T6 | Compromised Enterprise performs bulk or destructive operator actions across the fleet | Medium | High | One token per instance limits scope; each instance independently verifies assertion, user role and capability; allowed actions and refusals are audited per instance; Enterprise should restrict fleet-wide actions and add its own approvals or rate limits | Community core (per-instance checks and audit) + commercial service (workflow, limits) | Medium |
| T7 | Enterprise stores copies of sensitive job data (exception messages, failed jobs, dead letters) | Medium | High | Exception messages are sanitised and truncated by the Laravel package (ADR 0006); failed-job list returns only the redacted first line and never the payload (ADR 0013); native dead-letter list never returns job payloads (ADR 0017); Enterprise should not mirror raw payloads and should encrypt, expire and restrict access to its own store | Commercial service (storage, retention, access); Community core (data minimisation already implemented) | Medium |
| T8 | Default or weak authentication exposes the Enterprise console or Community API | Medium | High | Community auth is off until `server.auth.users` is set, and administrative routes are not mounted without users (ADR 0009, ADR 0011). The Enterprise console is assumed to need its own authentication, role checks, CSRF protection and TLS. Commercial packaging and deployment must require authentication and TLS (risk R1, R11) | Commercial service (console design and packaging) + deployment (configuration) | High until designed and verified |
| T9 | Licence bypass or licence tampering | Medium | Medium | Licence checks stay in the commercial service and never in Community; Community is Apache-2.0 and does not gate features by licence; protect licence signing and storage in Enterprise | Commercial service | Medium |
| T10 | Redis compromise or untrusted producer (risk R5) | Medium | High | Enterprise has no Redis access; keys are namespaced and only `internal/redis` builds key strings; Redis password/TLS options and the trusted-network rule are documented; per-application Redis ACLs are not implemented | Community core (key ownership); deployment (network isolation, credentials) | Medium |
| T11 | Application database credentials exposed or misused by Community | Medium | High | Credentials come from `dsn_env` or `dsn_file`, not the YAML; the database user has no DDL rights and is scoped to one schema (ADR 0015); Enterprise has no direct database connection by design | Community core (scoped access); deployment (secret handling, DB grants) | Medium |
| T12 | Command or argument injection into PHP CLI through API input | Low | High | Worker restart accepts only an id from the health report; failed-job ids must be one non-option argument without control characters; application/environment/pipeline names are pattern-validated; processes are spawned as argument lists, not a shell; capability gating withholds commands the deployment cannot run (ADR 0003, ADR 0011, ADR 0012, ADR 0014) | Community core | Low |
| T13 | Operator host compromise (filesystem, environment, processes) | Medium | High | Dedicated `gohorizon` user; storage directory 0750; token database and audit file 0600; configuration and secrets readable only by the service account and administrators; systemd unit; log rotation (Annex II). Host compromise gives tokens, keys and audit access, so host hardening is an operator duty | Deployment (host hardening); Community core (file modes, dedicated user) | High (accepted for a compromised host) |
| T14 | Audit evidence loss or tampering hides actions | Medium | Medium | Audit records are one JSON line per record in `audit.log` and the service log; session actions, operator actions and refusals for an authenticated identity are recorded with actor, role and token where delegated; token CLI changes are refused if `audit.log` cannot be opened; the service refuses to start without it. The log is append-only in practice, not tamper-evident. Token-authenticated reads and refused bearer attempts that never resolve to an identity are not audited per request, although the design contract says every token request is audited (ADR 0010, ADR 0018, ADR 0020) | Community core (records, coverage); deployment (ship and protect the log) | Medium |
| T15 | Contract drift or version mismatch between Enterprise and Community | Medium | Medium | `/api/v1` and `pkg/jobs` are versioned public contracts with a 12-month support window after a new major version; Enterprise pins the contract version it targets; breaking changes need `/api/v2` (ADR 0019, `api.md`) | Community core (contract compatibility) + commercial service (version pinning) | Medium |
| T16 | Enterprise-to-Community traffic is intercepted or points at a wrong or attacker-controlled endpoint | Medium | High | Community has no built-in TLS listener; use a TLS-terminating reverse proxy or an isolated trusted network, and configure the Enterprise client to verify certificates. Enterprise should pin the expected `instance_id` from health and review its instance inventory. Tokens and assertions travel in headers | Deployment (TLS proxy, network); commercial service (certificate validation, endpoint list) | High if TLS is not enforced; Medium with TLS and instance pinning |
| T17 | `/metrics` leaks operational state without authentication | Medium | Medium | `/metrics` is intentionally unauthenticated for Prometheus; restrict network access or scrape through the proxy; it exposes counters, queue depths and capability state, not job payloads or credentials | Deployment (network access); Community core (data minimisation) | Medium |
| T18 | Supply-chain compromise of the commercial service or Community release | Medium | High | Community: lock files, SBOM per release, Ed25519 signature over `SHA256SUMS`, release manifest, CI and daily vulnerability audit. Signing is implemented but the public key is a placeholder, so the release workflow fails until the key is provisioned. Commercial service: separate private repository; define its SBOM, signing and vulnerability process before sale | Community core (implemented, key provisioning open) + commercial service (process open) | Medium |

## 7. Required mitigations before launch

These are not implemented by this document. Verify them in the commercial repository
and in deployment documentation:

- [ ] **Enterprise authentication:** design and test console authentication, role
      checks, CSRF/session protection and TLS (T8).
- [ ] **Transport security:** require TLS and certificate verification for every
      Enterprise-to-Community connection; document the Community proxy and
      `trusted_proxies` setup; pin `instance_id` (T16).
- [ ] **Token and key custody:** document how Enterprise stores its token secret and
      assertion private key; test revocation and rotation in release evidence (T1, T2).
- [ ] **User lifecycle and audit:** document manual user alignment; alert on
      `the asserted user is not configured` lines; decide and implement token-read audit
      coverage if the design contract requires it (T5, T14).
- [ ] **Enterprise data handling:** define what Enterprise mirrors, its retention,
      encryption and access rules; do not copy raw job payloads (T7).
- [ ] **Commercial release evidence:** SBOM, signing and vulnerability audit for the
      commercial service (T18).
- [ ] **Bulk action limits:** define authorisation and rate limits for fleet-wide
      actions in the commercial service (T6).

## 8. Assumptions

Marked **ASSUMPTION** where the repository does not record the fact:

1. **ASSUMPTION:** the commercial service runs on a customer-controlled host, alone or
   beside a Community instance; no deployment topology is recorded beyond "separate
   process, deployed separately" (`open-core-design.md` §5).
2. **ASSUMPTION:** the commercial service has its own datastore and user database (for
   the console, RBAC/SSO and analytics candidates). No schema, storage engine or
   encryption at rest is designed in this repository.
3. **ASSUMPTION:** the commercial service authenticates its own users (local accounts
   or enterprise SSO) and issues its own sessions. No identity provider or session
   design is recorded; SSO is only a candidate feature.
4. **ASSUMPTION:** any online licence check is an outbound call from the commercial
   service and does not make Community depend on the vendor. No licence format, key or
   endpoint is recorded.
5. The operator host, OS, systemd unit and reverse proxy are trusted and hardened by
   the customer. Host compromise is outside the security guarantee.
6. Redis and the queues it carries are on a trusted network with trusted producers
   (`open-core-design.md` §10.4). Enterprise never has Redis credentials.
7. The application database account given to Community is scoped to one schema with
   no DDL rights (ADR 0015).
8. Community enforces the published `/api/v1` contract and protocol v1; Enterprise
   targets one pinned contract version and ignores additive response fields.
9. The Community release signing key is generated and stored by the maintainers as a
   GitHub secret; provisioning is still open (`release-signing-key.md`).
10. The commercial service is not built yet, so none of these threats has been checked
    against commercial code or tests.

## 9. Open decisions

**OPEN (business):**
- Confirm the commercial feature set and the data each feature reads or stores
  (fleet inventory, identity, governance, analytics).
- Decide whether the Enterprise console and API are exposed beyond the customer's
  trusted network, and the support and disclosure process for the commercial service.
- Define licence format, signing and revocation, and whether an online licence check
  exists.

**OPEN (engineering):**
- Design Enterprise authentication, authorisation, session/token storage and TLS.
- Define Enterprise-to-Community transport security and certificate trust (private CA
  or public TLS). mTLS was rejected for this release (`open-core-design.md` §3.1);
  revisit if the console is exposed on an untrusted network.
- Define Enterprise storage, encryption at rest, retention and deletion for mirrored
  job, failed-job and analytics data.
- Decide user synchronisation between Enterprise and Community; manual sync and
  audited refusals are the current model (ADR 0020).
- Decide whether to rate-limit bearer-token failures (currently none, ADR 0018) and
  whether `POST /api/v1/capabilities/refresh` can be delegated (currently
  administrator-only and no token can be administrator; ADR 0018, ADR 0020).
- Decide whether token-authenticated reads and refused bearer attempts need audit
  lines to meet the contract in `open-core-design.md` §3.1; current code records
  operator actions and refusals for an authenticated identity (ADR 0018, ADR 0020).
- Add a commercial-service SBOM, signing and vulnerability-audit workflow.
- Add the commercial service to the CRA technical documentation evidence set when the
  private repository exists (`technical-documentation.md` §3).

**OPEN (legal/business):**
- Assign the security owner for the commercial service and include it in the
  vulnerability handling and incident reporting runbooks.

## 10. Review

Review this Threat model when the commercial service design is written, before the
first commercial release, after any security incident, and at least once a year, in
step with [risk-assessment.md](risk-assessment.md).
