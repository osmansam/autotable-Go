# Website Template Authorization and Setup Plan

> **For agentic workers:** Use superpowers:executing-plans inline; user requested autonomous work without more questions.

**Goal:** Provision web-template sites with proper project authorization and preserve public publishing while reporting hosting setup failures accurately.
**Architecture:** Raw content and role APIs require project administrator permissions. Fixed published-only workflows supply public rendering/metadata. Production CI forwards the native host settings, and creation returns actionable setup codes while retaining its readiness gate.
**Tech Stack:** Go/Fiber/MongoDB/Redis; Next.js/TypeScript; GitHub Actions/Python deployment tests.
**Spec:** User correction: provision this kind of web-template with proper authorizations; retain the shared website design in docs/superpowers/specs/2026-12-22-shared-websites-design.md.

## Constraints
- Preserve existing dirty files and current branches; isolated baselines and hash-checked scoped application.
- No production environment, DNS, provider, database or deployment changes.
- Existing account/role management and tenant/project token boundaries remain enforced.
- Public users read published pages only; never fall back to raw APIs on auth errors or outages.

## Tasks
- [x] Reproduce missing production environment forwarding; test and forward five native hosting settings safely, keeping the default disabled.
- [x] Reproduce anonymous raw-content permissions and missing public index; secure starter content/role routes, retain hashed auth and disabled self-registration, add fixed published-only workflow.
- [x] Add cached scoped public metadata transport and wire metadata/prewarming; explicit missing-workflow compatibility with older projects.
- [x] Add explicit setup reason codes without bypassing native authority/shared runtime readiness.
- [x] Verify real HTTP access for anonymous/user/admin/foreign tokens, published metadata, private draft denial, section workflows and rollback.
- [x] Review independently, run complete relevant suites/builds, and apply only verified scoped changes.

## Review Focus
- Draft/editor/account data must not be reachable anonymously via direct APIs, proxy, workflows, or metadata.
- A role name never authorizes a token for another tenant/project.
- Private APIs and public loaders must remain interoperable for metadata and editing.
- Deployment serialization must preserve JSON/tokens and never echo credentials.
- Legacy fallback is allowed only for missing new workflows, never auth/availability failures.
