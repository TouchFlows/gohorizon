# ADR 0010 — Roles and audit records

**Status:** accepted (Milestone 3, second slice)
**Implements:** handoff §13 (three roles, audit log), continuing docs/adr/0009.

## Context

ADR 0009 added authentication and deferred two things it named explicitly: roles, because no
endpoint read one, and audit records, because there was no actor to record. There is an actor
now, and the next slice of Milestone 3 is administration — restarting a worker, retrying a
failed job — which is the first thing worth restricting and the first thing worth recording.

## Decision

1. **A role is a property of the configured user**, `server.auth.users[].role`, one of
   `viewer`, `operator`, `administrator`. An absent role is `viewer`: least privilege for a
   user added without one. An unknown role is a validation error and is refused by the
   session store too, so a configuration that never passed validation cannot start with a
   role nobody can check.
2. **The role is configuration, not a claim.** The signed token says who a session is for and
   when it ends; the role is read from the configured users on every request. A signed claim
   would freeze whatever the role was when the operator signed in, so a demotion would last
   until that session expired — and two answers to one question eventually disagree. Reading
   it live means a changed role takes effect at the operator's next request, the same way a
   removed user already stops being accepted at the next request.
3. **Nothing is enforced in this slice, and that is stated rather than implied.** Every
   endpoint here reports operational state, which the least of the three roles may read, so
   there was nothing for a check to refuse: the role is audit data and a value the API reports.
   The middleware that refuses a `viewer` arrived with the first mutating endpoint, in the same
   commit as the endpoint, because a check with nothing to protect is a control nobody verifies
   (docs/adr/0011).
4. **An audit record is one line in the service log**, written under the message `audit` with
   stable field names: `action`, `outcome`, `user`, `role`, `address`, and `detail` when it
   says something. Actions are dotted names (`sign-in`, `sign-out`); outcomes are `allowed`,
   `refused` or `limited`. `address` is the same client address the sign-in limiter counts, so
   a record and a lockout can be read against one another.
5. **Session actions are recorded: sign-in allowed, refused and limited, and sign-out.** These
   are the events that exist, they are the ones an operator asks about after a lockout or a
   suspected leak, and they are written by the handlers that already answer them. A refused
   sign-in names the name that was claimed and carries no role, because no role was
   established; the actor's role appears only where a session existed.
6. **A record cannot fail the action it describes.** The write is a log call with nothing to
   return; a lost line must not turn a successful sign-in into an error. Shipping, rotation
   and retention are the operator's, through whatever reads the service log.
7. **Machine-token requests are recorded under `token-request`.** A read authenticated by a
   machine token is an `allowed` line naming the token (or the asserted user, with the token
   in `detail`), the role, method and path. A bearer credential that fails authentication is a
   `refused` line with the reason, and the token name and id when the secret matched a token;
   this covers every route that sees a bearer header, including `POST` and `DELETE /api/v1/session`.
   It carries no role. One operator action by a machine token is one line from its handler,
   with the action's target and the token on that line (docs/adr/0018, docs/adr/0020).

## Consequences

- The audit trail is only as durable and as trustworthy as the service log: it is
  append-only in practice, not tamper-evident, and it is not queryable from the dashboard.
- `GET /api/v1/session` reports the role as the configuration currently has it, so the
  dashboard can show it later; nothing in the bundle branches on it yet.
- Every request reads the user table for the role, which is a map lookup and not a store
  round trip; there is no cached identity to invalidate when the configuration changes.
- Once deferred here, delivered elsewhere: the authorisation middleware and the first endpoint
  it guards are docs/adr/0011. Still deferred with their owners: a queryable audit history (and
  the store it would need), and a record for each future action — those arrive with the
  actions.
