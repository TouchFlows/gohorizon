# GoHorizon — Open-Core Architecture Preparation

## Build Agent Handoff

**Project:** GoHorizon  
**Repository:** `/mnt/projects/touchflows.com/gohorizon`  
**Objective:** Prepare the codebase for an Apache-2.0 Community Edition and a separately licensed commercial edition.

---

## 1. Strategic context

GoHorizon is evolving into a language-neutral execution and operations platform.

It should not be positioned merely as a faster Laravel queue system or a Go-based replacement for Laravel workers.

Its intended purpose is to provide shared execution infrastructure across independently developed applications and services, including:

- PHP / Laravel
- Node.js
- Go
- Other runtimes through future SDKs and adapters

Laravel Go is an emerging competitor in the Laravel application and execution space. GoHorizon must therefore differentiate through independent execution, cross-language interoperability, workflow coordination and operational capabilities spanning multiple applications.

The product architecture should support this positioning.

### Product editions

**Community Edition**

- Open source under Apache-2.0.
- Independently deployable and production-capable.
- Contains the complete fundamental execution engine.
- Supports integrations and SDKs.
- Does not require a commercial licence to operate.

**Licensed Edition**

- Separately licensed commercial modules.
- Adds advanced enterprise management and governance capabilities.
- Uses the same underlying execution platform.
- Must not require a fork of the Community Edition.

These are product boundaries, not two competing implementations.

---

## 2. Initial feature allocation

Treat this as a proposed allocation, not an instruction to remove existing functionality.

### Community Edition — Apache-2.0

The following capabilities must remain part of the open-source foundation:

**Execution**

- Job submission and execution.
- Queues and workers.
- Scheduling and concurrency.
- Pipeline execution.
- Retry policies and failure handling.
- Durable execution and recovery.
- Leases, heartbeats and worker lifecycle.
- Idempotency support.
- Backpressure and bounded resource consumption.

**Integration**

- Versioned, language-neutral job envelope.
- Public APIs and protocols.
- PHP / Laravel SDK.
- Node.js SDK.
- Go-native integration.
- Public extension interfaces.

**Operations**

- Basic operational dashboard.
- Queue and worker visibility.
- Execution history.
- Basic metrics and health endpoints.
- Structured logging.
- OpenTelemetry integration.
- Dead-letter handling and basic recovery tooling.

The Community Edition must remain useful for real production workloads. Do not artificially degrade reliability, execution throughput or essential observability to encourage commercial upgrades.

### Licensed Edition — Commercial EULA

Potential commercial modules:

1. **Fleet Management**
   - Multi-instance and multi-cluster management.
   - Centralised deployment inventory.
   - Worker fleet configuration.
   - Environment and organisation management.
2. **Enterprise Access Management**
   - Advanced RBAC.
   - SSO integrations.
   - Organisation and team-level permissions.
   - Centralised identity management.
3. **Audit and Governance**
   - Advanced audit trails.
   - Policy enforcement.
   - Compliance-oriented reporting.
   - Administrative activity history.
   - Governance controls across environments.
4. **Advanced Analytics**
   - Cross-environment analytics.
   - Historical performance analysis.
   - Capacity planning.
   - Advanced operational reporting.

These are candidate commercial capabilities. Do not implement them merely to establish the boundary. First establish which ones are relevant to the existing codebase and roadmap.

---

## 3. Architectural principles

The most important requirement is a clean distinction between the execution engine and enterprise management functionality.

### A. Keep the core independent

The Community Edition must:

- Build without proprietary dependencies.
- Run without a licence server.
- Run without a commercial account.
- Remain operational if commercial services are unavailable.
- Expose stable interfaces for optional commercial modules.

Do not introduce licence checks into job execution, retries, persistence, recovery or other fundamental execution paths.

### B. Prefer explicit module boundaries

Explore a structure along these lines, adapting it to the existing GoHorizon architecture:

```text
gohorizon/
├── cmd/
│   └── gohorizon/
├── internal/
│   ├── execution/
│   ├── queue/
│   ├── pipeline/
│   ├── scheduler/
│   ├── persistence/
│   ├── recovery/
│   ├── worker/
│   └── observability/
├── pkg/
│   ├── api/
│   ├── protocol/
│   └── sdk/
├── modules/
│   ├── community/
│   └── commercial/
│       ├── fleet/
│       ├── access/
│       ├── audit/
│       └── analytics/
└── ...
```

This is illustrative, not a prescribed directory migration. Preserve the existing architecture where it is already sound.

The commercial modules should depend on public core interfaces, not on private implementation details.

The core must never depend on commercial modules.

### C. Avoid premature abstraction

Do not introduce a generic plugin framework simply because the product may eventually need extensions.

Use the smallest interfaces needed for actual module boundaries.

Do not create empty packages, speculative interfaces or placeholder implementations without a concrete use case.

### D. Avoid scattered edition checks

Do not spread code such as:

```go
if edition == "enterprise" {
    // ...
}
```

throughout the execution engine.

Where a commercial capability requires activation, it should be handled at the module or application composition boundary.

A missing commercial module must not compromise Community Edition functionality.

---

## 4. First assignment: architecture and feature audit

Before changing code, inspect the complete repository.

Identify:

- Existing application entry points.
- Existing packages and their dependencies.
- Core execution components.
- API and SDK boundaries.
- Persistence and migration architecture.
- Dashboard and administrative functionality.
- Existing authentication and authorisation.
- Existing metrics, tracing and audit capabilities.
- Existing extension points.
- Existing tests and build targets.
- Third-party dependencies and their licences.

Produce a feature inventory with the following classifications:

| Classification | Meaning |
|---|---|
| Community | Fundamental open-source capability |
| Commercial candidate | Potential separately licensed functionality |
| Shared foundation | Core interface or service used by both editions |
| Uncertain | Requires product decision |

For each existing component, document:

- Its purpose.
- Its current package and dependencies.
- Its proposed classification.
- Whether it needs to move.
- Whether it needs an interface boundary.
- Whether the change affects public APIs or persisted data.

Do not classify a feature as commercial merely because it is technically sophisticated.

---

## 5. Second assignment: introduce architectural boundaries

Once the audit is complete, implement only the justified structural changes.

Priorities:

1. Ensure core execution packages are independent of commercial functionality.
2. Identify and stabilise the interfaces needed by future commercial modules.
3. Establish a clean composition/initialisation boundary.
4. Ensure Community Edition builds and runs independently.
5. Establish a future location for commercial modules without requiring speculative implementations.
6. Document how a commercial module will integrate with the core.

Do not yet implement the commercial feature set or introduce a proprietary licence enforcement mechanism.

---

## 6. Licensing and intellectual property constraints

The intended licensing strategy is:

- Community source code: Apache License 2.0.
- Commercial modules: proprietary commercial EULA.
- SDKs and public integration interfaces: Apache-2.0.
- Documentation: CC BY 4.0, subject to third-party material.
- GoHorizon name and logo: controlled through a separate trademark policy.

Start with a Developer Certificate of Origin (DCO) contribution process.

Do not introduce a CLA or relicensing mechanism without an explicit product-owner decision.

Do not change existing licence headers or publish new licensing claims as part of this assignment.

Before release, licensing and contribution provenance will require a separate audit and legal review.

---

## 7. Testing and compatibility requirements

All architectural changes must preserve existing behaviour.

Requirements:

- Existing tests must continue to pass.
- No changes to job envelope semantics without explicit approval.
- No changes to persistence schemas without explicit approval.
- No regression in worker recovery or retry semantics.
- No dependency on commercial services in Community Edition.
- Community Edition must compile and run independently.
- Public interfaces must have tests and documentation.
- Existing benchmarks should be retained and used where applicable.

Where package movement is required, prefer incremental changes with small, reviewable commits.

---

## 8. Explicit non-goals

This assignment does NOT authorise:

- Building the commercial edition.
- Implementing licence activation or licence-server communication.
- Introducing artificial Community Edition limits.
- Removing existing features from Community Edition without approval.
- Rewriting the execution engine.
- Replacing Redis or MariaDB architecture.
- Changing job delivery guarantees.
- Introducing a generic plugin marketplace.
- Making unverified claims about Laravel Go compatibility.
- Changing public APIs or wire protocols without approval.

---

## 9. Required deliverables

### Deliverable A — Architecture audit

Create:

`docs/architecture/open-core-assessment.md`

Include:

- Current architecture.
- Feature classification.
- Dependency map.
- Proposed module boundaries.
- Risks and unresolved questions.

### Deliverable B — Proposed architecture

Create:

`docs/architecture/open-core-design.md`

Include:

- Community Edition architecture.
- Commercial module integration model.
- Core interfaces.
- Dependency direction.
- Build and distribution strategy.
- Future licensing boundary.

### Deliverable C — Implementation

Only after the audit and design are complete, implement the agreed structural changes.

### Deliverable D — Verification

Provide:

- Test results.
- Build results.
- Dependency analysis.
- Before/after package structure.
- Any compatibility concerns.
- A list of changes requiring product-owner decisions.

---

## 10. Definition of success

The work is successful when:

1. The Community Edition is a complete, independently usable execution platform.
2. Commercial functionality can be developed separately without forking the core.
3. Core execution has no dependency on proprietary code.
4. Both editions can use the same public APIs and execution interfaces.
5. The codebase reflects the cross-language platform strategy.
6. The architecture has not become unnecessarily abstract or complicated.

**Final instruction:** Start with the audit. Present the proposed boundaries and implementation plan before making structural changes. The product owner will approve the architecture before the implementation phase proceeds.