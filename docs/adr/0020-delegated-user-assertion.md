# ADR 0020 — Delegated user assertion for machine-token operator actions

**Status:** accepted and implemented. The product owner decided that operator actions may be delegated
(§11 item 9 of `docs/architecture/open-core-design.md`). Key rotation for assertion keys and user-list sync are
not part of this implementation and remain open.
**Relates to:** docs/adr/0010 (roles are configuration; audit), docs/adr/0011 (administrative routes),
docs/adr/0018 (machine tokens).

## Context

A machine token acts for no person. The contract says an action Enterprise initiates for a human user
records both the token and that human, and an action with no responsible human is refused. Community has
no way today to learn which human an Enterprise request is for, so operator actions with a token stay refused.

Three things must be true before that changes:

- Community must be able to verify that a named user asked for the action. A bare header naming a user
  proves nothing: any holder of a token could name anyone.
- The user's authority must come from Community, not from Enterprise's claim. A user whose role on the
  instance is viewer must not gain operator rights by being named in a request.
- Every delegated request must be attributable afterwards, to the token and to the user, in the audit line.

## Decision

1. **A signed assertion, sent with the token.** Enterprise sends its machine token as the bearer credential
   and, in a second header, `X-GoHorizon-On-Behalf-Of`, a short-lived assertion that names the user. The
   assertion is signed with Ed25519 (Go standard library, no new dependency). Its claims are: the token id,
   the instance id, the user name, the issue and expiry instants, and a unique id.
2. **The key is registered with the token.** Creating a token takes the Enterprise public key:
   `gohorizon token create --assertion-key <file>`. The key is stored in the token database beside the token
   and is used only for that token's assertions. A token without a key cannot make delegated requests.
3. **Five minutes at most, and bound to one instance and one token.** Community refuses an assertion whose
   expiry is more than five minutes after its issue instant, whose instance id is not its own, whose token id
   is not the token presenting it, or which is past its expiry. A clock skew of up to 60 seconds is allowed
   either way.
4. **Replay is refused.** Community stores the unique id of each assertion it accepts until the assertion's
   expiry, and refuses an id it has seen. The store lives in the token database, so a restart does not reopen
   a replay window.
5. **The user must be a configured user, and their role limits the action.** The user is looked up in
   `server.auth.users` on every request, as sessions already are (docs/adr/0010, decision 2). The effective
   role of a delegated request is the lower of the user's configured role and the token's permission. A user
   Community does not configure is refused, not treated as anonymous. A viewer named in an assertion cannot
   perform an operator action even with an operator token.
6. **Reads need no assertion.** A read token, or an operator token making a read, is answered as today. The
   assertion is required only for an operator action, because only an operator action needs a responsible
   person.
7. **Audit.** An accepted delegated request is recorded once, by the action handler, with the asserted user
   as the actor, the role used, the action and its target, and `detail` naming the token
   (`delegated by token <name> (<id>)`), so the token and the target are on one line. A delegated read is a
   `token-request` record with the asserted user as actor and the token in `detail`. A refused one is recorded
   with the reason: unknown user, bad signature, expired assertion, replayed id, wrong instance or token;
   refusals also keep the token that acted in `detail` when it is known (docs/adr/0010, docs/adr/0018).
8. **Removing the gate.** When this is accepted and built, the refusal added in docs/adr/0018 for operator
   actions made with a machine token is replaced by the checks above. No other route changes.

## Alternatives considered

- **A plain header naming the user.** Rejected: nothing proves Enterprise sent it, so any token holder could
  act for any user.
- **Mutual TLS per request.** Rejected in §3.1 for this release: it moves identity into the transport without
  saying which user is acting, so it still needs an assertion.
- **A full OAuth 2.0 token exchange (RFC 8693) with a token service.** Rejected for now: it needs an identity
  service, which §3.1 places out of scope. The signed assertion above is the smallest form of the same idea.

## Consequences and open points

- **Enterprise rotates its signing key without a restart.** `gohorizon token rekey -id <id> -assertion-key <pem>
  -overlap <duration>` registers the new key. The old key keeps verifying for the overlap, as a rotated token
  does, and a zero overlap retires it at once. Rotating the token itself copies the current key over.
- **Users must exist in both systems.** An Enterprise user Community does not configure is refused. The duty is
  to keep Enterprise's list of users who can act in step with `server.auth.users`, by hand, when a user joins,
  leaves or changes role. The refusals are the drift signal: each one is audited as "the asserted user is not
  configured", so a steady stream of them means the lists have drifted. No sync channel exists; Community never
  tells a token holder which users it configures.
- **The 60-second skew is a default.** The product owner may choose a different figure.
- **Delegation is decided.** The product owner decided that operator actions may be delegated, with the role
  cap above (§11 item 9).
- **Built.** `gohorizon token create --assertion-key` registers the key, `token rekey` rotates it, and rotation of
  the token carries it over. The implementation follows decisions 1 to 8.
