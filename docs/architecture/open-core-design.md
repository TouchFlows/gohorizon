# Open-core design (Deliverable B)

Proposal only. Nothing here is implemented. It depends on the decisions in
[open-core-assessment.md](open-core-assessment.md) §8, above all the licence model. Its
structure follows the handoff §3 principles: a clean core, explicit boundaries, no speculative
abstraction, no edition checks in the execution path.

## 1. Community Edition architecture

The Community Edition is this repository as it is today: one binary (`cmd/gohorizon`), with the
supervisor as composition root, the Redis coordination and telemetry planes, the native job
runner, the SQLite history, the HTTP API and the embedded dashboard. It has no imports of any
commercial code, because none exists.

```
cmd/gohorizon  (composition root: builds handlers, auth store, router)
   │
   ├── internal/supervisor ──► process, adapter, telemetry, jobs, metrics, health, audit
   │        │
   │        └──► redis  (leaf: keys, lock, loss record, streams)
   ├── internal/api  ──► adapter, auth, health, metrics, telemetry, audit, web
   └── internal/config
```

Rules that already hold and should keep holding:

- `internal/redis` imports nothing internal. Key ownership stays there.
- The execution path (`internal/jobs`, `internal/process`, `internal/supervisor`) never reads an
  edition, a licence or an account. Handoff §3A and §3D.
- The API is not in the per-job path. The runner executes handlers in-process (ADR 0015 item 3).

## 2. Commercial module integration model

### 2.1 Where commercial code lives

Commercial code lives **outside this repository**, in a private repository, and imports only
public packages from this one. A separate binary, `cmd/gohorizon-enterprise` in that private
repository, composes the Community core with the commercial modules. The Community binary never
imports them, and the core's `go.mod` never lists them.

This matches the handoff's "must not require a fork": the commercial repository depends on a
released version of the core, and does not copy its source.

### 2.2 The seams that exist now

| Seam | Type | Commercial use |
|---|---|---|
| `jobs.Handler` / `jobs.HandlerFunc` | interface, `internal/jobs` | Commercial job handlers, registered through `supervisor.WithHandlers` |
| `supervisor.WithHandlers(map[string]jobs.Handler)` | option | Composition hook, already used by `cmd/gohorizon/main.go` |
| `api.NewRouter(..., api.WithAuth(store))` | option | Auth substitution (e.g. SSO front end) would need a new option; see §3 |
| `config.Config` sections | YAML schema | A new section for each commercial module, validated in its own package |

### 2.3 Seams that do not exist and are not proposed yet

- A router-extension option (commercial HTTP pages). Needed only when a commercial module has a
  page. Proposed shape, when needed: `api.WithRoutes(func(chi.Router))`. Not added now.
- A supervisor lifecycle hook (start/stop of a commercial background component). Needed only for a
  commercial background job. The fence already stops the managers; a hook would have to respect
  it. Not added now.
- A pluggable authentication provider beyond `auth.Store`. Needed only for SSO. Not added now.

Each would be a new public interface. Each needs a real consumer first (handoff §3C).

## 3. Core interfaces

### 3.1 Public surface (proposed, not created)

Go's `internal/` rule means the commercial repository cannot import any of the packages above.
A public surface is therefore a precondition for any commercial code. Proposed, in the order the
commercial repository would need them:

1. `pkg/jobs` — the envelope (`Envelope`, `Limits`, `Decode`, protocol v1) and the `Handler` and
   `HandlerFunc` types. **Done** (ADR 0016): one package, not `pkg/protocol` plus `pkg/jobs`, because
   the envelope and the handler are one contract with one consumer boundary.
2. The `WithHandlers` option stays in `internal/supervisor` for now. A licensed module reaches it
   through the composition root in its own binary, which is the seam §2.2 describes. It is not
   exported until a module needs it.

Not proposed: a public `pkg/process`, `pkg/redis`, `pkg/supervisor` wholesale. The internal
packages keep their current shape.

### 3.2 Versioning

Public packages would follow semantic versioning from their first release. Until a versioning
policy is written and approved, nothing is moved. This is a product decision (assessment §7.5).

## 4. Dependency direction

```
commercial (private repo) ──► pkg/* (public, Apache or PolyForm, per decision)
                                ▲
core: internal/* ──────────────┘  (core implements pkg/*; core never imports commercial)
```

The core depends on nothing commercial, and the commercial repository depends on the core only
through `pkg/*`. The direction is one-way and is enforced by where the code lives: the core has
no path to the commercial repository.

## 5. Build and distribution

- **Community**: built from this repository, `go build ./cmd/gohorizon`. Its dashboard bundle is
  committed under `web/dist` (ADR 0008) and embedded by `web/embed.go`, so a clean clone builds
  with no Node.
- **Commercial**: built in the private repository from a pinned core version. Its dashboard, if
  it has one, is a separate bundle that the enterprise binary serves on its own routes. The
  Community bundle is not forked.
- **Guard**: when the first commercial module exists, CI adds one check in this repository: the
  core's dependency list must not include the commercial module path. For example,
  `go list -deps ./cmd/gohorizon | grep -c 'gohorizon-enterprise'` must print `0`, and the step must
  check the exit status, not the output text. **Not added now**; there is nothing to guard yet, and
  the CI change is a workflow edit that needs approval.

## 6. Future licensing boundary

The licence boundary is the module boundary, which is the reason to keep commercial code out of
this tree. The boundary has two parts, and neither exists yet:

- **Community tree**: whatever licence the product owner chooses. The current `LICENSE` is
  PolyForm Noncommercial 1.0.0 (assessment §5.1). The handoff's Apache-2.0 plan requires that
  decision before any file header or `LICENSE` changes.
- **Public `pkg/*`**: the handoff says SDKs and public interfaces are Apache-2.0. Whether they
  carry a different licence from the core is a separate decision.
- **Commercial repository**: proprietary EULA, with no code copied from the core except what its
  licence allows.

The MPL-2.0 driver (`go-sql-driver/mysql`) stays a dependency of the core's provider handler. Any
change that moves that handler into a commercial module must be checked against MPL's file-level
terms first.

No licence checks are added to the core. The handoff's §3A forbids them in execution paths, and
the boundary is enforced by build composition rather than by a runtime flag.

## 7. Phased plan (each phase waits for approval)

| Phase | Work | Changes behaviour or public API? | Needs |
|---|---|---|---|
| 0 (this assessment) | Deliverables A and B | No | Review of both documents |
| 1 | Decide licence model; decide whether `Limits.MaxAttempts` is enforced (§3.1 of the assessment) | Enforcement changes job semantics | Done: enforced, ADR 0016 (licence model still open) |
| 2 | Add the dependency guard (§5) to CI once a commercial path exists | CI only | Approval of a workflow change |
| 3 | Public `pkg/jobs` (§3.1) | Public API | Done (ADR 0016); versioning policy still to write |
| 4 | Router, lifecycle or auth seams (§2.3), each with its first consumer | Public API | A concrete commercial feature |
| 5 | Split `internal/supervisor` (1548 lines) | Internal only | Only if a measured need appears; regression risk is the largest in this plan |

Phase 1 and the licence decision block the others. Phases 3 onward should not start until the
licence and provenance questions are answered.

## 8. Verification for later phases (handoff Deliverable D)

Required before any phase after 0 is called done. None of it is run for this document:

- Full test suite: `go test -count=1 ./...`, exit status checked. Acceptance suites with
  `GOHORIZON_E2E=1` in CI.
- Build of the Community binary with no commercial path present.
- Dependency analysis: `go list -deps` diff before and after, and the licence scan from
  assessment §5.3, run with a proper tool.
- Before/after package structure, as a diff of `go list ./...`.
- A list of public-API and persisted-data changes, with the approval each one needed.

## 9. Not decided here

- The licence model and whether to relicense existing code.
- Contributor provenance (DCO or CLA).
- Whether basic auth and roles are Community or commercial.
- Whether the handoff's execution list is the Community contract or a target.
- Whether a Fleet Management module would replace ADR 0004's single-owner lock. That is a core
  coordination change, not a commercial add-on.
