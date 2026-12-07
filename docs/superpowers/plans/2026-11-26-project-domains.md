# Built-in Project Domains Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace repeated project domains containers/workflows with native project-owned domain connection, automatic initial checks, and safe website routing.

**Architecture:** Go owns the unique hostname registry, management authorization, quotas, readiness observations, and durable provider operations. A Vercel adapter serves the initial shared deployment; Tenant Panel supplies management and Ozmishow consumes deployment/tenant-bound runtime routing. Keep a live request gate and dynamic page shell with cached published data; uncertain provider mutations retain the claim in quarantine.

**Tech Stack:** Existing Go 1.24/Fiber/MongoDB replica-set transactions, React/TanStack Query/Vitest in Tenant Panel, Next.js/Vitest/Playwright in Ozmishow. Use Go's existing x/net IDNA support; do not add a generic workflow or billing framework.

**Spec:** `docs/superpowers/specs/2026-11-26-project-domains-design.md`, revision 2. Read it before implementation. Paths below are relative to `autotable-Go` unless prefixed `../tenantPanel/` or `../ozmishow-nextjs/`.

## Global Constraints

- Each domain belongs to exactly one stable tenant/project pair; hostname claims are globally unique until safely released.
- Only Project Admin may mutate domains; Admin, Developer, Editor, Viewer, and Support may read.
- No published-application token, tenant role alone, or project integration token substitutes for project management authority.
- Vercel only in V1. Deployment targets and credentials are configured once by the platform, outside project application schemas and browser input.
- Proposed initial unverified caps: project 5 / tenant 20; total caps: project 10 / tenant 100; creation per hour: project 10 / tenant 30; manual verification per hour: project 20 / tenant 60.
- Reservation lifetime is 72 hours; per-domain manual verification cooldown is 60 seconds. Domain-write limits remain enforced if Redis is unavailable.
- Initial automatic checks start after 30 seconds, double to a 30-minute cap, and stop at 160 checks or 72 hours; manual Verify cannot renew a reservation or reset that budget.
- Readiness values are exactly `unknown | pending | ready | error`, separately for AutoTable ownership, provider ownership, DNS, TLS, and routing. No activation without every required `ready` observation.
- Every fresh claim needs a fresh `_autotable-verification.<hostname>` TXT challenge. Provider team verification is not AutoTable tenant ownership.
- Expiry, a lease timeout, a provider 404 snapshot, or a retry limit never frees an ambiguous hostname. Keep quarantine until all older mutations are settled.
- New immutable public assets make zero resolver calls. A custom-host page/data request makes at most one native routing lookup, including metadata/rendering; failures are request-memoized too.
- Native published-data cache keys include stable tenant/project IDs; expected scope headers only narrow the URL-resolved target.
- Live resolver timeout: one second, no automatic in-request retry. Unknown mapping is 404; an unavailable dependency is 503 with no-store, without stale/alternate-project fallback.
- Benchmark: 200 projects, 50 requests/second for five minutes; proposed same-region added resolver p95 <= 50 ms / p99 <= 100 ms, no unexpected healthy-run errors. Report full page TTFB versus baseline too.
- Keep rollout dormant by default. Tests use owned loopback services, provider fakes, and isolated databases, never application/production credentials or collections.
- Preserve all pre-existing working-tree changes. Commit task-owned files only when git writes are permitted. Deployment, live import/adoption, and production migration remain separate operational actions.

## Review Focus

1. A late detach after lease loss must not affect a new claimant: Task 4's quarantine/reclaim barrier test.
2. Two separate projects in one tenant race their final shared quota slot, including with Redis down: Task 2's transactional quota tests.
3. Existing same-team Vercel verification or a previous TXT token must not activate a fresh tenant claim: Tasks 1/3/4 ownership tests.
4. A warm full-route/CDN cache or direct internal render URL must not bypass removal/deactivation: Tasks 7/10 production-build tests.
5. Migration reservation expiry must not delete an existing live attachment: Task 9's provenance/expiry tests.

## File Boundaries and Shared Types

- `models/projectDomain.go`: domain/readiness/DNS/job/operation/target/policy/allowance/routing DTOs; no provider secrets in response DTOs.
- `configs/project_domains.go`: validated feature flag, server target/secret references, and configurable defaults.
- `services/project_domain_policy.go`: hostname normalization, claim challenges, checking schedule, allowance boundary.
- `repositories/project_domain_repository.go`, `project_domain_indexes.go`, `project_domain_jobs.go`, `project_domain_quotas.go`: persistence, transactions, durable scheduling, ledger, and quota guards.
- `services/project_domain_provider.go`, `project_domain_vercel.go`: provider interface and Vercel HTTP mapping.
- `services/project_domain_service.go`, `project_domain_worker.go`, `project_domain_reconciliation.go`: authorized operations, state transitions, and provider work.
- `controllers/projectDomainController.go`, `runtimeDomainController.go`, `routes/projectDomainRoutes.go`, `runtimeDomainRoutes.go`: native management/runtime transport boundaries.
- `internal/domainmigration/` and `cmd/autotable-domains/`: dry-run-first migration/recovery and operator reconciliation.
- `../tenantPanel/src/types/domains.ts`, `src/utils/api/domains.ts`, `src/pages/ProjectDomainsPage.tsx`: management DTOs, hooks, and UI.
- `../ozmishow-nextjs/lib/native-domain-routing.ts`, `domain-routing-context.ts`: native runtime client and authenticated request context; no dynamic-domain collection reads.
- Tests live beside backend units, in existing frontend test conventions, and in a dedicated production-runtime acceptance harness.

Core model types, finalized in Task 1 and shared unchanged by later tasks:

```go
type DomainScope struct { TenantID, ProjectID primitive.ObjectID }
type DomainAllowance struct { ProjectLimit, TenantLimit int }
type DomainObservation struct {
    Status DomainReadiness // unknown, pending, ready, error
    CheckedAt time.Time
    Source, ErrorCode string
}
type ProviderDomainState struct {
    Ownership, DNS, TLS, Routing DomainObservation
    DNSRecords []DomainDNSRecord
    Attached bool
}
```

`ProjectDomain` contains the spec's identity, challenge/provenance, lifecycle, five observation, version, scheduling, and expiry fields. `DomainRouting` contains stable IDs/current slugs, target ID, exact hostname, active aliases, optional primary hostname, and version. Keep observed time/evidence internal where not needed by runtime clients. Persist provider credentials only through server secret references.

### Task 1: Policy, configuration, normalization, and ownership challenges

**Files:** Create `models/projectDomain.go`, `configs/project_domains.go`, `services/project_domain_policy.go` and corresponding `_test.go` files.

**Interfaces:**
- `configs.LoadProjectDomainConfig() (models.ProjectDomainConfig, error)` validates `AUTOTABLE_DOMAINS_ENABLED` (default false), platform-managed targets/credential references, and spec defaults. Secrets use environment references, not JSON response fields.
- `services.NormalizeDomainHostname(raw string, reservedBases []string) (string, error)` uses IDNA and canonical DNS validation.
- `services.NewDomainChallenge(scope models.DomainScope, domainID primitive.ObjectID, version int64) (models.DomainDNSRecord, error)` uses 32 random bytes and binds the generation in persisted metadata.
- `services.NextInitialDomainCheck(createdAt, now time.Time, count int, policy models.DomainPolicy) (time.Time, bool)` returns no next time after a terminal budget/deadline; jitter uses an injected source for tests.
- `services.DomainAllowanceProvider.Allowance(context.Context, models.DomainScope) (models.DomainAllowance, error)`; initial implementation returns configured operational caps without Stripe.

- [ ] Write table tests: `WWW.Example.COM.` -> `www.example.com`; IDNA equivalents share a claim key; reject URL, port, wildcard, IP, local names, malformed/overlong labels and reserved platform names. Challenge generations must differ and an old generation's token must not verify a new claim.
- [ ] Add schedule/config tests: 30-second initial check, doubling capped at 30 minutes, stop by 160 checks/72 hours; false feature flag leaves infrastructure dormant; invalid nonpositive policy/ambiguous tenant-target defaults reject new configuration.
- [ ] Run `go test ./models ./configs ./services -run 'TestDomain(Policy|Hostname|Challenge|Schedule|Config|Allowance)' -count=1`; expect missing-symbol failures before implementation.
- [ ] Implement the listed types/functions and exact defaults. Keep production secret values out of formatting/JSON methods.
- [ ] Rerun the focused command; expect PASS. Commit only these task-owned files with `feat: define native project domain policy`.

### Task 2: Transactional registry, quotas, jobs, and primary ownership

**Files:** Create `repositories/project_domain_repository.go`, `project_domain_indexes.go`, `project_domain_jobs.go`, `project_domain_quotas.go`, and `project_domain_mongo_integration_test.go`; create `scripts/test-project-domains-mongo-integration.sh`. Modify `models/tenantModel.go` for `PrimaryDomainID` and a domain-write concurrency version only.

**Interfaces:**
- `repositories.NewProjectDomainRepository(db *mongo.Database) *ProjectDomainRepository` and `EnsureIndexes(ctx context.Context) error`.
- `Reserve(ctx context.Context, input models.DomainReservationInput) (*models.ProjectDomain, error)` atomically writes claim, challenge, request-window/quota guard, creation job, and durable audit event. Input includes resolved scope, normalized hostname, actor, target, policy/allowance snapshot, and time.
- `List(ctx context.Context, scope models.DomainScope, page, limit int) (models.DomainPage, error)` and `Get(ctx context.Context, scope models.DomainScope, id primitive.ObjectID) (*models.ProjectDomain, error)` always constrain both scope IDs.
- `QueueVerification(ctx context.Context, input models.DomainMutationInput) (*models.ProjectDomain, error)`, `SetPrimary(...)`, and `BeginRemoval(...)` share that input type (scope, domain ID, actor, expected version, time, policy), transactional concurrency guards, and duplicate-job coalescing.
- `LeaseNext(ctx context.Context, workerID string, now time.Time) (*models.DomainJob, error)` and `RecordDispatch(ctx context.Context, input models.DomainOperationInput) (*models.DomainOperation, error)` never turn a previously dispatched uncertain mutation into a freely retryable opposite operation.
- `DomainJob`, `DomainOperation`, `DomainMutationInput`, `DomainReservationInput`, and `DomainOperationInput` are defined in Task 1's model file as needed here; services consume them, repositories do not import services.

- [ ] Add replica-set tests named `TestDomainRegistry*`: normalized hostname collision across tenants yields one claim; domain ownership cannot be changed by request input; primary/remove race yields no usable removed primary; duplicate Verify yields one job.
- [ ] Add `TestDomainQuota*`: 20 concurrent projects competing for one remaining tenant slot admit exactly one; unverified/total counters include failed/removing/quarantined; quota holds with nil Redis; a changed entitlement prevents new claims without disconnecting old ones. Hour-window and 60-second cooldown errors include retry timing. Transaction retries must not double charge.
- [ ] Add `TestDomainReservationExpiryRace`: proof/expiry contenders share a write guard, at most one transition wins, and expiry cannot delete the row directly. Verify/restart never moves its original expiry.
- [ ] Create a task-owned loopback replica-set launcher based on the existing collaboration launcher. Reuse `internal/testmongo` through its existing `AUTOTABLE_COLLABORATION_MONGO_URI` contract; isolate task databases and select only `^TestDomain` tests. Run `bash scripts/test-project-domains-mongo-integration.sh`; confirm missing implementation failures rather than skipped tests.
- [ ] Implement indexed hostname claims, tenant/project quota guard records, rolling request windows, due-job indexes, provider ledger, and project primary reference. Use write-conflict retries inside transactions; never perform provider HTTP inside a MongoDB transaction.
- [ ] Rerun the launcher; require PASS with an actual replica set and no skipped mandatory domain tests. Commit with `feat: persist project domain claims and durable jobs`.

### Task 3: Vercel adapter and observable readiness

**Files:** Create `services/project_domain_provider.go`, `project_domain_vercel.go`, `project_domain_vercel_test.go`, and `docs/domains/provider-contract.md`.

**Interfaces:**
```go
type DomainProvider interface {
    Attach(context.Context, models.DomainDeploymentTarget, string) (models.ProviderDomainState, error)
    Inspect(context.Context, models.DomainDeploymentTarget, string) (models.ProviderDomainState, error)
    Verify(context.Context, models.DomainDeploymentTarget, string) (models.ProviderDomainState, error)
    Detach(context.Context, models.DomainDeploymentTarget, string) error
}
```
- `NewVercelDomainProvider(client *http.Client, secrets DomainSecretResolver) DomainProvider`; `DomainSecretResolver` resolves a configured secret reference server-side. Production API origin is fixed; tests inject an HTTP transport, not user-controlled URLs.
- Typed errors distinguish retryable, permanent, unexpected attachment, capability/configuration failure, and ambiguous dispatched mutation. Timeout after dispatch is not equivalent to a rejected request.

- [ ] First pin current official Vercel contracts in the provider-contract doc: project attachment/verification, config API, certificate visibility for automatic certificates, recommended DNS record selection, account scope, and detach outcome semantics. Use primary docs/OpenAPI or official SDK code; do not infer TLS readiness from `misconfigured=false`.
- [ ] Write HTTP-fixture tests `TestDomainVercel*`: recommended rank-one CNAME/IPv4; no hardcoded fallback records; provider verification ready but AutoTable proof absent; DNS eligible but certificate absent -> TLS pending/unknown; matching valid certificate -> TLS ready; insufficient cert permissions -> capability error; wrong project/team data rejected; 429 Retry-After honored; credentials redacted.
- [ ] Add provenance test: an unexpected pre-existing attachment is not silently adopted/detached by an ordinary fresh claim. A dispatched timeout is ambiguous; no Vercel account credential is sent to a hostname from the user.
- [ ] Run `go test ./services -run '^TestDomainVercel' -count=1`; confirm failing fixtures first, implement adapter, rerun for PASS. A supported automatic-certificate evidence contract is a production activation prerequisite; unknown capability must remain a visible configuration failure.
- [ ] Commit with `feat: add Vercel domain provider adapter`.

### Task 4: Automatic checks, expiry, reconciliation, and quarantine

**Files:** Create `services/project_domain_worker.go`, `project_domain_reconciliation.go`, `project_domain_worker_test.go`, `project_domain_worker_mongo_integration_test.go`; extend the Task 2 repository job/ledger methods.

**Interfaces:**
- `DomainTXTResolver.LookupTXT(context.Context, string) ([]string, error)` is injected; compare the current claim's challenge, not any old/provider TXT token.
- `NewProjectDomainWorker(repo *repositories.ProjectDomainRepository, provider DomainProvider, dns DomainTXTResolver, policy models.DomainPolicy) *ProjectDomainWorker`.
- `(*ProjectDomainWorker).ProcessNext(ctx context.Context, workerID string, now time.Time) (bool, error)` and `StartProjectDomainWorker(ctx context.Context, worker *ProjectDomainWorker, workerID string, interval time.Duration)`.
- Repository operations `FinishCheck`, `MarkOperationAmbiguous`, `ApplyOperationAcknowledgement`, `ExpireUnverifiedClaims`, and `ReleaseSettledClaim` require exact claim generation/operation IDs and transactionally preserve audit/quota/job state. Define their inputs in `models/projectDomain.go`; never acknowledge just by hostname.

- [ ] Write injected-clock/provider tests `TestDomainAutomatic*`: progressing TXT/DNS/TLS observations activate without an open panel; missing DNS schedules the next bounded check; restart preserves count/deadline; manual Verify coalesces; paused checks still allow independent expiry; owned claims waiting on TLS do not expire as unverified.
- [ ] Write `TestDomainQuarantineLateDetachReclaim`: block worker A inside Detach, expire its lease, let worker B inspect absence, attempt project B reclaim, then unblock A. Assert claimant B is rejected, hostname remains reserved/quarantined until terminal evidence, and A cannot activate/change another generation. No sleep-based timing; use channels/barriers and injected time.
- [ ] Cover crash after dispatch before acknowledgement, stale check vs removal, automatic-check cap, provider-wide concurrency, permanent error, unknown attachment provenance, and active domain canceling initial scheduled checks.
- [ ] Run `go test ./services -run '^TestDomain(Automatic|Quarantine|Worker|Expiry)' -count=1` and the replica-set launcher; confirm initial FAIL, then implement worker/ledger reconciliation with dispatch persisted before mutation.
- [ ] Require PASS and audit assertions for retry, quarantine, expiry, and final release. Commit with `feat: reconcile and automatically verify project domains`.

### Task 5: Management API and admin-only authorization

**Files:** Create `services/project_domain_service.go`, `controllers/projectDomainController.go`, `routes/projectDomainRoutes.go`, and focused service/controller/route tests. Modify `services/management_authorization.go`, `routes/management_contracts.go`, `routes/projectRoutes.go`, and their permission/contract tests.

**Interfaces:**
- `NewProjectDomainService(repo *repositories.ProjectDomainRepository, authorizer ManagementAuthorizer, allowances DomainAllowanceProvider, config models.ProjectDomainConfig) *ProjectDomainService`.
- `Add(ctx context.Context, subject models.ManagementAuthorizationSubject, target models.ManagementAuthorizationTarget, hostname string) (*models.ProjectDomain, error)`.
- `List(ctx context.Context, subject models.ManagementAuthorizationSubject, target models.ManagementAuthorizationTarget, page, limit int) (models.DomainPage, error)`.
- `Verify(ctx context.Context, subject models.ManagementAuthorizationSubject, target models.ManagementAuthorizationTarget, domainID string) (*models.ProjectDomain, error)`; `MakePrimary` and `Remove` have the same arguments/return type.
- Register `/api/v1/:tenantSlug/:projectSlug/domains` GET/POST; `/:id/verify` POST; `/:id/primary` POST; `/:id` DELETE using explicit strict management contracts and resolved project scope. Manage permission is only `project_admin`; read allowlist matches the spec.
- DTOs return public DNS challenge and observable status; no target tokens, secret references, or provider raw bodies. Writes returning queued work use 202; successful primary uses 200.

- [ ] Write permission matrix tests `TestDomainManagement*` for all project roles, tenant-only roles, mixed unrelated roles, disabled memberships, cross-project IDs, runtime project_v2 identity, and integration tokens. Reads must never authorize a write.
- [ ] Write HTTP tests for body ownership injection, malformed hostname, generic claim conflict, quota exhaustion (409, `domain_quota_exceeded`), Retry-After, duplicate calls, and queued-vs-complete state. Assert only authenticated live management targets can access the service; every controller filters by stable scope.
- [ ] Run `go test ./services ./controllers ./routes -run '^TestDomainManagement' -count=1`; confirm FAIL, implement only native transport/service/permission changes, rerun for PASS. Run existing management contract/authorization suites after the change.
- [ ] Commit with `feat: expose administrator domain management API`.

### Task 6: Native runtime lookup and project lifecycle integration

**Files:** Create `controllers/runtimeDomainController.go`, `routes/runtimeDomainRoutes.go`, `services/project_domain_routing.go`, and focused tests; modify `main.go`, `controllers/projectController.go`, `controllers/project_cleanup.go`, and project lifecycle/template tests. Add repository routing and deletion methods without restructuring unrelated project code.
**Files:** Modify `utils/tenantContext.go` and add `utils/domain_scope_binding_test.go` for narrowing expected-ID headers. Create `controllers/runtimeDomainController.go`, `routes/runtimeDomainRoutes.go`, `services/project_domain_routing.go`, and focused tests; modify `main.go`, `controllers/projectController.go`, `controllers/project_cleanup.go`, and project lifecycle/template tests. Add repository routing and deletion methods without restructuring unrelated project code.

**Interfaces:**
- `ResolveDomainRouting(ctx context.Context, runtime models.DomainRuntimePrincipal, hostname string) (*models.DomainRouting, error)` and `ResolveProjectDomainRouting(ctx context.Context, runtime models.DomainRuntimePrincipal, projectSlug string) (*models.DomainRouting, error)`.
- Runtime principal is derived from a dedicated secret bound to exactly one tenant/target pair. `GET /api/v1/runtime/domains/resolve?hostname=...` and `/project?projectSlug=...` return current routing plus primary/aliases. Never accept a tenant selector that broadens credential scope.
- `PrepareProjectDomainDeletion(ctx context.Context, scope models.DomainScope, now time.Time) error` persists removal state and cleanup tombstones before generic deletion; owned removal work must be executable after project deletion.

- [ ] Add `TestDomainRuntime*`: active exact host resolves through the unique index; unknown/inactive/quarantined, wrong target, wrong tenant, inactive project/tenant fail; primary/aliases exclude inactive rows; DB failure is 503/no-store; tokens cannot mutate management routes.
- [ ] Add `TestDomainProjectLifecycle*`: deactivation denies the next lookup, deleting a project retains claim/jobs and detaches only native/adopted owned attachments, retries deletion safely, and template creation never copies primary/claims/jobs/target overrides.
- [ ] Run focused unit tests and the isolated Mongo launcher for initial FAIL. Implement runtime secret comparison, bounded indexed lookups, no positive mapping cache, lifecycle hooks, index initialization and cancellation-aware worker startup behind default-off configuration. Ensure cleanup operations remain possible when domain creation policy is misconfigured.
- [ ] Rerun focused and existing project cleanup/template tests for PASS; use query instrumentation to record a fixed bounded lookup plan, not per-project enumeration. Commit with `feat: resolve native domains and preserve project cleanup`.

### Task 7: Ozmishow live request gate and cached-data integration

**Files:** Create `../ozmishow-nextjs/lib/native-domain-routing.ts`, `lib/domain-routing-context.ts`, and matching tests. Modify `middleware.ts`, `next.config.js`, `lib/project-domains.ts`, `lib/project-domain-sources.ts`, `lib/server-project.ts`, `lib/public-site-cache.ts`, `lib/prewarm-public-site.ts`, `app/sites-render/[siteHost]/[[...sitePath]]/page.tsx`, and affected auth/public API/canonical-host tests. Audit all current `resolveProjectAsync` call sites before retiring legacy helpers.
**Files:** Create `../ozmishow-nextjs/lib/native-domain-routing.ts`, `lib/domain-routing-context.ts`, and matching tests. Modify `middleware.ts`, `next.config.js`, `lib/project-domains.ts`, `lib/project-domain-sources.ts`, `lib/server-project.ts`, `data/server-public-page.ts`, `data/server-published-page.ts`, `data/server-published-index.ts`, `lib/public-site-cache.ts`, `lib/prewarm-public-site.ts`, `app/sites-render/[siteHost]/[[...sitePath]]/page.tsx`, and affected auth/public API/canonical-host tests. Audit all current `resolveProjectAsync` call sites before retiring legacy helpers.

**Interfaces:**
- `NativeDomainRouting` mirrors the Go runtime DTO with exact current tenant/target identity.
- `fetchNativeDomainRouting(hostname: string, signal?: AbortSignal): Promise<NativeDomainRouting>` and `fetchNativeProjectDomainRouting(projectSlug: string, signal?: AbortSignal)` use a trusted configured origin, server-only runtime credential, `cache: 'no-store'`, one-second timeout and no retry.
- `shouldResolveDomainForRequest(pathname: string): boolean` classifies tenant-sensitive routes explicitly; static extension guesses do not bypass project authorization.
- `signDomainRoutingContext(routing: NativeDomainRouting, hostname: string): Promise<string>` / `verifyDomainRoutingContext(value: string, hostname: string): Promise<NativeDomainRouting | null>` use Web Crypto HMAC, a separate configured server-only context key, exact Host/tenant/target binding, and an issued-at freshness bound. Strip incoming context headers before creating the request-only signed context.
- `getRequestDomainRouting(hostname: string): Promise<NativeDomainRouting>` verifies the middleware context or memoizes one direct native call per request when called outside middleware-driven rendering. No context header is copied into responses/cache keys shared across tenants.

- [ ] Write `tests/native-domain-routing.test.ts` and `tests/domain-routing-context.test.ts`: timeout -> unavailable without retry, result tenant mismatch rejected, failed promise reused, HMAC/host/target mismatch rejected, inbound forged headers stripped, and current metadata/rendering share one lookup.
- [ ] Add `tests/domain-routing-middleware.test.ts`: immutable JS/CSS/font and canonical image requests make zero resolver calls while image-source checks still reject invalid input; customer HTML/RSC and tenant-sensitive data are gated; ACME path is not rewritten into customer pages; internal delivery host must match the authorized Host.
- [ ] Run `npm test -- tests/native-domain-routing.test.ts tests/domain-routing-context.test.ts tests/domain-routing-middleware.test.ts` in Ozmishow; confirm FAIL, implement native client and request gate.
- [ ] Include stable tenant/project IDs in every native published-data cache key, then pass trusted tenant/project IDs through `ProjectContext` and server-side backend fetches as `X-AutoTable-Expected-Tenant-ID` / `X-AutoTable-Expected-Project-ID`; assert a slug reuse race returns a mismatch rather than data from the new project. These headers never grant authentication or override a URL target.
- [ ] Switch `sites-render` to a dynamic page shell; remove conflicting `dynamic='error'`/ISR shell exports. Keep project-keyed published data caching, metadata correctness, public renderer, localization/publication behavior, and immutable assets. Change prewarm/invalidation to use native routing snapshots and cached published data; remove collection enumeration and runtime dependencies on schemaName=domains after cutover configuration selects native mode.
- [ ] Run focused tests, existing domain/canonical/public-delivery/publication tests, `npm run type-check`, and `npm run build`. Production-build cache/revocation proof remains mandatory in Task 10; unit PASS alone does not establish safe cutover. Commit in Ozmishow with `feat: gate website routing with native project domains`.

### Task 8: Tenant Panel Domains and runtime-admin migration

**Files:** Create `../tenantPanel/src/types/domains.ts`, `src/utils/api/domains.ts`, `src/pages/ProjectDomainsPage.tsx`, and focused tests. Modify `src/utils/managementPermissions.ts`, `src/utils/managementWriteGuard.ts`, `src/navigation/constants.ts`, `src/navigation/routes.tsx`, `src/common/Sidebar.tsx`, relevant locales and permission/navigation tests. Modify `../ozmishow-nextjs/app/admin/AdminDomains.tsx`, `lib/admin/domains.ts`, related admin domain API handlers/tests to retire legacy mutations and link to the trusted panel origin.

**Interfaces:**
- Panel `DomainScope = {tenantId: string; projectId: string; tenantSlug: string; projectSlug: string}`; query/mutation keys include stable scope and current management session.
- Hooks: `useProjectDomains(scope)`, `useAddProjectDomain(scope)`, `useVerifyProjectDomain(scope)`, `useMakePrimaryProjectDomain(scope)`, `useRemoveProjectDomain(scope)` use native endpoints and existing cookie refresh machinery.
- Protected panel route `/domains` requires project context and domains.read. Mutations use domains.manage and `assertScopedManagementWrite`; a workspace/role change cancels in-flight writes and invalidates scope-local queries.
- Ozmishow runtime admin displays a trusted-config panel link with the project selection hint, requiring independent management sign-in; no application token or user-provided return origin is forwarded.

- [ ] Add `ProjectDomainsPage.test.tsx` and API/guard tests: admin sees actions, each other role sees read-only state; deadline/automatic checking/TLS pending/paused/quarantine/allowance/429 states render accurately; switching project before a response prevents stale data or writes; queued 202 remains queued until polled state changes.
- [ ] Add Ozmishow admin tests asserting domain mutation proxies cannot call the old dynamic workflows in native mode and cannot exchange application tokens for management access. A missing trusted panel origin produces a useful configuration message.
- [ ] Run focused Vitest tests in each repository for initial FAIL; implement existing-component UI, native hooks, permission/write guards, navigation and translations. Poll only while work is pending; backend checks must continue without the UI.
- [ ] Rerun panel tests with `yarn test` focused on the new page/API/guards and permission suites; run `yarn build`/`yarn lint`. Run affected Ozmishow admin tests/type-check. Commit task-owned changes separately in each repository with `feat: manage project domains from Tenant Panel`.

### Task 9: Safe staged migration, operator recovery, and quarantine runbook

**Files:** Create `internal/domainmigration/preflight.go`, `apply.go`, `recovery.go`, related tests, `cmd/autotable-domains/main.go`, and `docs/domains/migration-and-recovery.md`. Modify `services/dynamic_service.go`, `services/dynamic_workflow.go`, `services/dynamic_outbox.go`, and `services/workflow_outbox_replay.go` only to enforce persisted legacy domain source/authority fencing at writes and immediately before legacy provider mutation dispatch. Extend native migration-mode/provenance fields; do not change unrelated dynamic schemas globally. Preserve pre-existing edits in `services/dynamic_service.go`.

**Interfaces:**
- `domainmigration.Preflight(ctx context.Context, db *mongo.Database, input MigrationInput) (MigrationReport, error)` is read-only and default.
- `domainmigration.Stage(ctx context.Context, db *mongo.Database, report MigrationReport) error` writes inactive native claims/challenges and exact source-to-stable-ID mapping without detaching provider infrastructure.
- `domainmigration.Cutover(ctx context.Context, db *mongo.Database, targetID string) error` refuses competing claims, unverified/missing readiness, unfenced legacy mutations or unaccounted legacy dispatched jobs.
- Recovery command issues and validates a fresh challenge for an authorized active destination project, preempts only unverified claims through settled cleanup, audits evidence, and cannot auto-transfer an active or quarantined claim. Quarantine resolution records provider terminal evidence for exact operation IDs before normal lifecycle work resumes.
- CLI defaults to dry run; explicit subcommands identify stage, cutover, recovery and reconcile, and require exact target/scope IDs. Live execution is a distinct operator action outside implementation tests.

- [ ] Write `TestDomainMigration*`: dry run writes nothing; duplicates/malformed/source-scope mismatch fail; repeat stage is idempotent; old provider verification/TXT cannot bypass a new native challenge; imported challenge expiry never detaches a legacy live attachment; preserve a verified primary without reattachment; templates remain isolated.
- [ ] Write `TestDomainRecovery*`: fresh proof can recover an abandoned unverified reservation only after settled cleanup; active/quarantined claims cannot be overwritten; unrelated operator scopes/evidence cannot clear quarantine; no owner identity is returned to a tenant requester.
- [ ] Prove cutover blocks until legacy domain mutation routes are fenced and queued/in-flight legacy provider work is drained or operationally quarantined. Persist exact legacy source schema/project IDs so renamed containers/replayed snapshots cannot evade authority mode. Require a dry-run credential-grant impact report and operator evidence that the old platform Vercel secret is revoked/rotated out of all dynamic-workflow access, so copying API steps into another workflow cannot recreate a second authority. Separate any unrelated workload credentials before retirement. Native secrets are never dynamic-workflow grants. Credential revocation cannot settle an already-dispatched mutation.
- [ ] Add `TestDomainMigrationFinalReconciliation`: an imported domain initially looks ready, a legacy detach completes while draining, and cutover remains blocked until post-fence provider/ownership/readiness checks restore current evidence. Bind final reconciliation to authority generation and domain versions, rejecting any concurrent change before cutover commit.
- [ ] Run focused unit tests and replica-set launcher for initial FAIL, implement CLI/services/native legacy-domain fences, rerun for PASS. Document operator steps for stage -> DNS/provider reconciliation -> fence/drain -> cutover -> verification; rollback cannot re-enable competing writers. Commit with `feat: stage native domain migration and recovery`.

### Task 10: Production-runtime correctness, load testing, and rollout evidence

**Files:** Create `../ozmishow-nextjs/scripts/verify-native-domain-routing.ts`, `tests/e2e/native-domain-routing.spec.ts`, and `loadtest/scripts/06_project_domains.sh` with reproducible fake provider/native fixtures. Add task-owned metrics to existing observability boundaries and create `docs/domains/rollout-checklist.md`.

**Interfaces:**
- Harness accepts only explicit owned loopback runtime/API/Mongo endpoints by default, seeds 200 isolated tenant/project/domain fixtures, and controls native/provider responses without production secrets.
- Metrics: resolver calls/duration/outcome and query counts, operation ambiguity/quarantine count, due-job delay, verification outcome, provider retry/latency. Do not label metrics by raw hostname or secret/token to avoid high cardinality and exposure.
- Save machine-readable benchmark artifacts with baseline/runtime versions, cold/warm classification, p50/p95/p99, expected/actual errors, native lookup count, database calls, workload duration/rate and asset controls.

- [ ] Write deterministic production-build acceptance cases: add -> public TXT/provider DNS instructions -> automatic checks -> TLS ready -> route correct project -> primary/alias -> remove -> next request rejected. Test every non-admin cannot mutate. Keep provider/DNS endpoints local fakes.
- [ ] Prime page/data caches, revoke/remove/deactivate while requesting HTML, RSC, metadata, alias/canonical routes, direct internal delivery URLs and project APIs. Assert next authorized lookup denies access and stale HTML is not served. Test unknown host 404 versus API/Mongo outage 503/no-store, no fallback, and one lookup per custom-host request including metadata/rendering.
- [ ] Assert immutable asset/image controls make zero domain-resolver calls while tenant-specific data remains protected. Test cold processes, malicious forwarded/context headers, and current project rename/slug resolution. Exercise late detach/reclaim quarantine through the real worker/replica set.
- [ ] Run production build and acceptance harness, then `bash loadtest/scripts/06_project_domains.sh`: 50 requests/second for five minutes over 200 projects, plus warm/cold/platform/asset/burst/outage controls. Compare current baseline against dynamic-shell published-data caching. Budget failure is a release blocker to investigate, not permission to add a positive TTL cache.
- [ ] Run the complete domain integration launcher; relevant existing Go auth/management/project/workflow tests; Tenant Panel tests/build/lint; Ozmishow tests/type-check/lint/build and production acceptance. Report any unavailable environment as unverified, never PASS. Deployment topology must separately prove its CDN invokes the live gate before native cutover.
- [ ] Commit harness/docs/metrics with `test: verify native domain routing and lifecycle under load`. Request whole-change review against all six conditional requirements and the production acceptance evidence before enabling native authority or running live migration.

## Execution Order and Handoff

Tasks 1-6 establish the backend contracts before routing and UI consume them; Tasks 7-9 depend on those contracts and share migration/cutover behavior. Task 10 is the release gate. This is one coupled feature, not independent projects to ship with mismatched authority modes.

Recommended execution is **Native**: implement tasks sequentially in this session with the listed verification gates, then a fresh whole-change review. The repository interfaces, domain state machine, and rollout authority are tightly coupled; this avoids independently changing those contracts across task workers. Subagent-driven implementation is available if independent task-level reviews are preferred.

No implementation task is marked complete by preparing this document. No production configuration, credentials, domains, provider attachments, or dynamic workflows have been changed.
