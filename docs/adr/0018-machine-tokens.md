# ADR 0018 — Machine tokens

**Status:** proposed (implements the machine-token contract in `docs/architecture/open-core-design.md` §3.1,
which the product owner decided; the delegated user assertion there is not part of this decision)
**Relates to:** docs/adr/0009 (sessions), docs/adr/0010 (roles and audit), docs/adr/0011 (administrative routes), docs/adr/0014 (capabilities)

## Context

A management service must call the operator API without a person's browser session. Sessions are signed
cookies that a browser carries and a CSRF header protects; a program has no such ambient credential, and the
cookie path must not be widened to serve it. The contract needs a credential bound to one instance, separate
read and operator permissions, revocation without a restart, a rotation overlap, and an audit trail.

## Decision

1. **Storage beside the instance.** Tokens live in `machine-tokens.db` beside `storage.path`, in the same
   directory as the instance identifier they are bound to (§3.1 item 3 of the design, PR #44). The
   token store is separate from the metrics history, so a failed history database does not take token
   authentication with it.
2. **Only a hash is kept.** A secret is `gho_` followed by 256 random bits. The store keeps its SHA-256, and
   the secret is printed once, by `gohorizon token create` or `rotate`, and cannot be read back. A SHA-256
   is enough because the secret is random, not a password; a password hash would only slow the check.
3. **Bound to one instance.** Each token records the instance identifier it was minted under. A token presented
   to a service with another identifier is refused, so a copy of the database cannot be used against a different
   install.
4. **Two permissions, mapped onto the existing roles.** `read` is answered as `viewer` and `operator` as
   `operator`. The existing role checks guard every route, so a read token cannot retry, delete or restart
   (docs/adr/0010, docs/adr/0011). No token is administrator.
5. **Authentication by bearer header, and only that.** A request with `Authorization: Bearer` is judged by its
   token. It never falls back to a session cookie, so a valid cookie cannot rescue a refused token.
6. **No CSRF header for a token.** A browser does not send a bearer header on its own, so there is no ambient
   credential for a cross-site form to ride. The double-submit check applies only to cookie sessions.
7. **Lifecycle from the host, with no restart.** `gohorizon token create|rotate|revoke|list` writes the token
   database that the service reads on every request. A revoked token is refused at its next request.
8. **Rotation overlap.** Rotating mints a replacement with the same name, permission and instance, and the old
   token keeps working for `--overlap`, which defaults to 24 hours and is limited to 0 through 7 days. Zero
   revokes the old token at once. A revoked or expired token cannot be rotated.
9. **Operator actions need a person.** A machine token's operator action is refused until the delegated user
   assertion is approved and built (§3.1). Read actions are unaffected.
10. **Ownership and audit.** Each token records the operating-system account that ran the command as its creator,
   and the time it was created. The audit line for a request names the token by its name and id. Every
   token-authenticated read is a `token-request` record with the token identity, method and path (the target);
   a delegated read names the asserted user as actor and keeps the token in `detail`. Every bearer credential
   that fails authentication is a `token-request` refused record with the reason, and the token name and id
   when the secret matched a token; that includes `POST` and `DELETE /api/v1/session`. `POST` answers a refused
   bearer as `401 authentication required`, the same as `GET`; `DELETE` still clears the cookie and answers `204`.
   The secret itself is never logged. Session-cookie reads are not recorded under `token-request`
   (docs/adr/0010, docs/adr/0020).

## Consequences and open points

- **Capability refresh stays administrator-only.** The contract lists it among operator actions, but the router
  has always required the administrator role for `POST /api/v1/capabilities/refresh` (docs/adr/0014). An operator
  token cannot refresh the descriptor. Changing that is a decision for the product owner.
- **Operator actions by machine token need a responsible human.** The contract says an action with no responsible
  human is refused. A token may read; an operator action made with it is refused unless it presents a verified
  delegated user assertion (§3.1, docs/adr/0020), and each refusal is audited with its reason.
- **CLI changes are audited to a shared file.** `gohorizon token create|rotate|rekey|revoke` writes one audit line per
  change (`token-create`, `token-rotate`, `token-rekey`, `token-revoke`) to `audit.log` beside `storage.path`, the same
  file the service appends its audit records to. A change is refused if that file cannot be opened, so none is made
  unrecorded, and the service refuses to start on the same condition. Without a storage path there is no file. The
  command also echoes its line to stderr.
- **No failed-attempt limit on tokens.** A 256-bit secret is not guessable, so the sign-in limiter is not applied
  to bearer attempts. A deployment that exposes the port should still keep it behind its proxy.
- **The token database is owner-only** (mode 0600), because it holds secret hashes.
- **Tokens need users configured.** Token authentication is mounted with the administrative routes, which exist
  only when `server.auth.users` is configured (docs/adr/0011).
