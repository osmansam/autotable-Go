# Shared Tenant Websites Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans task by task.

**Goal:** Provision isolated website projects from Tenant Panel and serve them through one shared Ozmishow deployment.
**Architecture:** Extend native domain credentials/targets for explicitly shared deployment scope. Backend website creation installs a bundled clean starter. Ozmishow trusts backend routing identities and uses a tenant-neutral API root.
**Tech Stack:** Go/Fiber/MongoDB; React/Vite; Next.js/TypeScript/Vitest.
**Spec:** docs/superpowers/specs/2026-12-22-shared-websites-design.md

## Global Constraints
- Preserve all existing dirty work; use isolated copies and baseline hash checks when applying scoped changes.
- No deployments, production writes, commits, pushes or unrelated edits.
- Use the existing project-management permission contract and existing tenant-scoped native domain credentials.
- Only public starter records; never copy tenant credentials, live content or provider claims.

## Review Focus
- Two tenants with the same project slug must resolve and authenticate independently.
- Unknown, disabled, ambiguous or unauthorized hostnames fail closed.
- Partial starter initialization rolls back the project and never advertises success.
- Long tenant/project names must not generate invalid DNS names.
- Background invalidation/publication must never fetch another tenant's project by slug.

### Task 1: Backend shared domain identity
**Files:** models/projectDomain.go, models/website.go; configs/project_domains.go; services/project_domain_routing.go, services/project_domain_service.go; controllers/runtimeDomainController.go.
**Interfaces:** AllTenants deployment targets and runtime credentials; tenantSlug/projectSlug explicit background resolution; qualified platform hostnames.
- [x] Add failing configuration, hostname, credential and Mongo command-contract tests.
- [x] Run go test ./models ./configs ./services ./controllers ./routes and inspect expected new failures.
- [x] Implement explicit shared scope without broadening legacy credentials; resolve qualified platform names and exact custom claims.
- [x] Run the relevant package suites to green.

### Task 2: Backend website provisioning
**Files:** controllers/projectController.go, controllers/website_starter.go; models/tenantModel.go; internal/websitestarter/*; controller tests.
**Interfaces:** POST /api/v1/tenant/projects accepts website:true; returns project.website and project.websiteUrl. Tenant ownership comes exclusively from middleware.
- [x] Add failing starter isolation/schema/content/rollback and request validation tests.
- [x] Implement bundled clean web-template schemas, current public loader and native starter homepage. Install before clearing initializing; preserve default auth/role setup.
- [x] Verify native fixture records and backend package tests.

### Task 3: Shared Ozmishow runtime
**Files:** lib/native-domain-routing.ts, lib/startup-config.ts, lib/admin/session.ts, lib/admin/project-pages.ts, lib/public-site-cache.ts, lib/prewarm-public-site.ts and related tests.
**Interfaces:** PROJECT_DOMAINS_SHARED=true; NEXT_PUBLIC_BACKEND_URL points to /api/v1. Request routing returns tenant/project identity; background requests use tenantSlug alongside projectSlug.
- [x] Add failing cross-tenant routing, session, root/configuration and background-scope tests.
- [x] Implement shared routing, scope-safe background resolution and scoped locks; preserve legacy tenant mode.
- [x] Run relevant suites, type checking, full unit suite and build.

### Task 4: Tenant Panel create/open website
**Files:** src/features/projects/ProjectsWorkspace.tsx, src/utils/api/project.ts, src/pages/ProjectsPage.test.tsx.
**Interfaces:** Create website action submits website:true without a tenant field; website cards open backend-owned websiteUrl.
- [x] Add failing creation, permission, error and website-open behavior tests.
- [x] Implement existing dialog in website mode, slug limits and website actions with safe HTTPS URLs.
- [x] Run focused and full unit suites, type checking and production build.

### Task 5: Rollout documentation and final verification
**Files:** backend docs/shared-websites.md; Ozmishow .env.shared.example; shared starter contract verification test.
- [x] Document complete matching backend/Ozmishow environment, wildcard DNS, native authority rollout and unchanged legacy host requirements.
- [x] Independently review scoped diffs and fix important findings with regression tests.
- [x] Apply only changed files whose original baseline hashes still match. Verify repository checks and report exact results and rollout requirements.
