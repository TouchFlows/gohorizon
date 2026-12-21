# GoHorizon — Laravel Pulse Integration
## Roadmap Amendment and Build-Agent Handoff

**Status:** Approved product direction — planned, not implemented  
**Edition:** Community  
**Repository:** `Touchflows/gohorizon`  
**Integration type:** Optional first-party Laravel package integration  
**Licence:** Apache-2.0  
**Implementation approval:** Not yet granted

---

# Part 1 — Roadmap amendment

## Laravel Pulse integration

GoHorizon will provide an optional first-party integration with Laravel Pulse.

The purpose is to make GoHorizon execution telemetry available inside the Laravel observability experience, without duplicating Pulse's application-monitoring capabilities.

### Product rationale

Laravel Pulse already provides Laravel developers with application-level observability, including slow queries, exceptions, requests, cache activity and application-level job information.

GoHorizon operates at a different layer: execution infrastructure.

It manages workers, queues, pipelines, cross-language jobs, retries, backpressure, recovery and operational state.

The integration connects these two complementary perspectives.

**Laravel Pulse answers:** What is happening inside my Laravel application?

**GoHorizon answers:** What is happening across my execution infrastructure?

### Intended capabilities

The integration should eventually provide Pulse-compatible records or cards for relevant GoHorizon execution telemetry, including:

- Pipeline throughput and execution trends.
- Queue pressure and pending work.
- Worker availability and health.
- Job execution duration and outcomes.
- Retry activity and exhausted attempts.
- Dead-letter activity.
- Execution failures and recovery events.

The precise set of metrics and presentation should be determined by the public telemetry contract and the capabilities of Laravel Pulse.

### Roadmap placement

This is a post-foundation integration, sequenced after:

1. The public, documented GoHorizon execution telemetry contract.
2. The initial Node.js integration, establishing the cross-language telemetry model beyond Laravel.

It is not a launch blocker.

It should be delivered as an optional Laravel integration, independently installable and maintainable without requiring Pulse to be installed by GoHorizon itself.

### Architectural boundaries

- GoHorizon remains the authoritative source for execution and infrastructure state.
- Laravel Pulse remains responsible for application-level observability.
- The integration consumes documented GoHorizon telemetry interfaces.
- No direct dependency on GoHorizon internal packages.
- No dependency on Pulse in the GoHorizon execution engine or management service.
- No duplication of Pulse functionality inside GoHorizon.
- No Enterprise-only restriction on the basic integration.

The integration belongs in the Apache-2.0 community ecosystem.

Enterprise management remains a separate concern: centralised management and governance across multiple GoHorizon installations, applications and environments.

---

# Part 2 — Build-agent handoff

## 1. Objective

Design and, following approval, implement a first-party Laravel Pulse integration for GoHorizon.

The integration must allow Laravel developers to view relevant GoHorizon execution telemetry alongside their existing application observability.

It must strengthen GoHorizon's positioning as a language-neutral execution and operations platform.

It must not turn GoHorizon into a general-purpose application monitoring platform.

**This handoff authorises investigation and design only. It does not authorise implementation or changes to runtime behaviour.**

## 2. Product principles

The implementation must respect the following principles.

### Complement, do not replace

Laravel Pulse already provides application-level monitoring.

GoHorizon should contribute execution-infrastructure visibility rather than reproduce Pulse's existing capabilities.

### Cross-language first

The telemetry contract must describe GoHorizon execution concepts independently of Laravel or PHP.

Laravel Pulse is one consumer of that contract, not the owner of it.

The integration must not introduce Laravel-specific assumptions into GoHorizon's execution engine.

### Community first

The integration is an Apache-2.0 Community feature.

It must not require a commercial GoHorizon licence, Enterprise management service or external licensing server.

### Optional dependency

Neither GoHorizon nor its core packages should depend on Laravel Pulse.

Installing the integration must be optional.

A GoHorizon deployment without Laravel Pulse must continue to work normally.

## 3. Architecture

The intended relationship is:

```text
              GoHorizon execution engine
                         |
                         |
             Public execution telemetry
                  contract / API
                         |
                         |
               Laravel integration
                         |
                         |
                 Laravel Pulse
                         |
                         |
              Laravel observability UI
```

The integration should live in the Laravel integration ecosystem, not inside GoHorizon core.

It should consume documented, supported telemetry interfaces rather than reading internal GoHorizon data structures or Redis streams directly.

The existing separation between the execution plane and the management plane must remain intact.

## 4. Prerequisites

Before implementation begins, verify the following:

1. A documented public execution telemetry contract exists.
2. The contract exposes the lifecycle and operational information needed by the integration.
3. The telemetry interface is suitable for external consumers and is not tied to Laravel.
4. Authentication and authorisation are appropriate for the intended integration.
5. The initial Node.js integration has helped validate that the contract is genuinely language-neutral.

Do not create a parallel telemetry schema specifically for Pulse.

If the current contract does not expose a required metric, document the gap and propose a general-purpose contract extension.

Do not implement that extension without approval.

## 5. Investigation tasks

The agent should first inspect the current repository and relevant Laravel integration code.

Investigate:

- The current GoHorizon execution telemetry and event lifecycle.
- The existing public API and its documentation status.
- The Laravel package structure and extension points.
- The current Laravel Pulse extension and recorder mechanisms.
- Supported Laravel and Pulse versions.
- Authentication and connection configuration.
- Whether telemetry should be delivered through polling, events or another supported mechanism.
- How to avoid unnecessary load on GoHorizon and Pulse storage.

The agent should distinguish existing capabilities from proposed capabilities.

Do not assume that a GoHorizon event or endpoint exists merely because it appears in this handoff.

## 6. Proposed integration scope

Subject to contract support and product-owner approval, the initial integration should focus on a small, useful set of operational insights:

- Pipeline execution throughput.
- Queue pressure.
- Worker health and availability.
- Job execution duration.
- Success and failure trends.
- Retry and dead-letter activity.

Prefer a small number of useful Pulse cards or recorders over an extensive collection of metrics.

Avoid duplicating data that Pulse already collects natively.

Do not introduce a second independent job history or execution store merely to populate Pulse.

## 7. Explicit non-goals

The following are outside the scope of this integration:

- Reimplementing Laravel Pulse.
- Forking or embedding Pulse into GoHorizon.
- Building a general-purpose application performance monitoring system.
- SQL query profiling.
- HTTP request profiling.
- Cache analytics.
- User activity analytics.
- Replacing GoHorizon's own operational dashboard.
- Making Pulse mandatory for Laravel integrations.
- Adding Pulse-specific code to the GoHorizon execution engine.
- Introducing commercial dependencies or Enterprise licensing checks.

## 8. Acceptance criteria

A future implementation should meet these criteria:

1. The integration is independently installable.
2. It is Apache-2.0 licensed.
3. It uses documented public GoHorizon interfaces only.
4. It does not require Pulse for GoHorizon to operate.
5. It does not introduce Laravel-specific dependencies into GoHorizon core.
6. It exposes meaningful execution-infrastructure information in Pulse.
7. It does not duplicate Pulse's existing application-monitoring features.
8. It handles unavailable GoHorizon instances gracefully.
9. It avoids excessive polling, storage growth and telemetry overhead.
10. It is covered by automated tests.
11. It documents installation, configuration, supported versions and limitations.
12. Its absence does not affect the normal operation of GoHorizon or its other language integrations.

## 9. Required tests

The implementation phase should include:

- Unit tests for telemetry mapping.
- Tests for missing and optional telemetry fields.
- Tests for unavailable or unreachable GoHorizon instances.
- Tests for authentication failures.
- Tests for duplicate or repeated telemetry observations.
- Tests for timestamp and aggregation correctness.
- Integration tests against a supported GoHorizon telemetry interface.
- Compatibility tests against supported Laravel and Pulse versions.

The agent must not invent expected telemetry semantics. Those must be derived from the approved public contract.

## 10. Delivery sequence

The recommended sequence is:

**Phase A — Contract readiness**

Complete and document the public execution telemetry contract.

**Phase B — Cross-language validation**

Validate the contract with the initial Node.js integration.

**Phase C — Pulse integration design**

Confirm the Pulse extension mechanism, metric mapping, connection model and performance characteristics.

Submit the design for product-owner review.

**Phase D — Implementation**

Only after explicit approval, implement the optional Laravel integration and its tests.

**Phase E — Documentation and release**

Publish installation instructions, compatibility information and examples.

The integration must not delay the initial GoHorizon release or the delivery of the core execution platform.

## 11. Product-owner approval gates

The agent must stop and request approval before:

- Changing the public telemetry contract.
- Adding new public API endpoints.
- Changing authentication or authorisation.
- Adding dependencies to the Laravel package.
- Changing GoHorizon runtime behaviour.
- Creating new telemetry persistence mechanisms.
- Beginning implementation of the Pulse integration.

## 12. Expected investigation deliverable

Return a concise design proposal containing:

1. Current telemetry capabilities and relevant public interfaces.
2. Pulse extension mechanisms and supported-version findings.
3. Proposed metric-to-Pulse mapping.
4. Required contract additions, if any.
5. Recommended integration and delivery mechanism.
6. Performance and operational considerations.
7. Proposed package structure.
8. Test strategy.
9. Estimated implementation effort.
10. Explicit confirmation that no code or runtime behaviour was changed.

**End of handoff.**