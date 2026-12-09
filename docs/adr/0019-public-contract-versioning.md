# ADR 0019 — Versioning and support policy for the public contracts

**Status:** accepted by the product owner, as written. The product owner has decided that the HTTP API's read and
operator endpoints and `pkg/jobs` become public contracts (design §3.1 item 1, §3.2). This ADR is the policy that
must exist before publication (design §11 item 10). Its numbers are the defaults in design §11 item 5, now confirmed.
Publication itself, declaring those contracts supported, is a separate step and is not done by accepting this ADR.
**Relates to:** docs/adr/0014 (capability descriptor schema), docs/adr/0016 (public contract of the attempt limit),
design §10.5 (envelope compatibility), §10.10 (payload schemas).

## Context

Publication is the step that makes an interface a supported contract. Until a policy says what a version
promises, publishing one would promise nothing a consumer can plan against. Three interfaces are in scope, and
each is versioned by a different mechanism:

| Interface | Consumer | Version carried by |
|---|---|---|
| HTTP API `/api/v1` (read and operator routes) | the management service, scripts | the path (`/api/v1`) |
| `pkg/jobs` (Go module, envelope `protocol_version`, payload schemas) | producers and the runner | the module tag and `protocol_version` |
| Capability descriptor | the dashboard and the management service | its `schema` number (ADR 0014) |

## Decision

1. **Scope.** The contract is the list of routes, fields, status codes, error wording that is documented in
   `docs/api.md`, and the exported identifiers and wire formats of `pkg/jobs`. Anything not documented as
   contract is internal and may change in any release. Log wording, the dashboard bundle and the Redis key layout
   are not contract.
2. **Additive change needs no new version.** A new route, a new optional response field, a new optional request
   field, or a new status code for a new condition may be added within a version. Consumers must ignore fields
   they do not know. A change that makes an optional field required, changes a field's meaning, removes a field,
   or changes a status code that an existing condition returns is breaking.
3. **HTTP API.** A breaking change is served as a new path version (`/api/v2`) beside the old one. The old version
   is not changed in place. An enum value that is added to an existing field counts as additive only if the
   documentation says consumers must tolerate unknown values; otherwise it is breaking.
4. **`pkg/jobs`.** The Go module follows semantic versioning. A breaking change to an exported identifier or to a
   wire format takes a new major version and a new module path. The envelope's `protocol_version` changes only with
   a breaking wire change, and the compatibility rules in design §10.5 apply. A payload schema follows the rules in
   §10.10: a new handler version is a new file, not an edit.
5. **Capability descriptor.** Its `schema` number changes only for a breaking change. A consumer that reads a schema
   number it does not know reports that and withholds what it cannot read, as ADR 0014 already requires.
6. **Support window (§11 item 5, accepted).** A previous major version stays supported for 12 months after its
   successor is released, and for at least one minor release. A deprecation is announced 6 months before the
   version stops being supported. The product owner may change these figures; this ADR records them as the default.
7. **Deprecation signal.** A deprecated route answers with a `Deprecation` header and a `Sunset` header (RFC 9745,
   RFC 8594) carrying the date it stops, and the changelog names it. The signal is added in the same change that
   deprecates.
8. **Publishing a version is a release decision.** Creating a tag or a release is a maintainer act. It is not a step
   in a change, and in this repository a tag can trigger a deploy, so none is created without that decision.

## Consequences

- Publication is blocked until the policy is accepted, and the product owner has confirmed the §11 item 5 figures.
- Every breaking change needs an entry in the changelog naming the version it first ships in and the date the old
  version stops.
- The machine-token contract (ADR 0018) is a new contract surface. Its route set is published with the API.
- Nothing here changes the current routes. This ADR states how they will be versioned once published.
