# Built-in project domains

Date: 2026-11-26.
Status: revision 2 incorporates the user's conditional review of 2026-11-26; the user selected Native implementation after reviewing the design and plan. Operational defaults remain configurable.
Repositories: `autotable-Go`, `tenantPanel`, and `ozmishow-nextjs`.

## Intent and confirmed requirements

The user wants domain connection handled at the AutoTable platform level because configuring a domains container and many workflows for every project creates too many steps. The user clarified: every project has its own domain.

Each domain belongs to exactly one project, and that project's tenant. Tenant-level domains that route to several projects are outside this release. AutoTable owns the durable connection state and lifecycle, rather than project-authored schemas and workflows.

User experience: open a project's Domains settings, enter a hostname, and copy the DNS instructions. AutoTable automatically checks newly connected domains until they are ready or the bounded checking window ends. Manual Verify remains available. Provider credentials, deployment identifiers, workflow definitions, and routing refresh URLs are not project-user inputs.

## Approaches

1. **Built-in project-domain service in AutoTable (selected direction, conditionally approved with six revisions).** Central ownership, authorization, provider integration, and runtime lookup replace the repeated project configuration. Requires coordinated backend, panel, and website-runtime changes.
2. **A reusable domains container/workflow template.** Reduces copying initially, but still leaves domain infrastructure, credentials, and upgrades attached to each project's application schema. It preserves the setup burden the user wants removed, so it is unsuitable for this requirement.

The user's review supports the native service and one primary plus aliases, requires the six changes recorded at the end of this document, and keeps Vercel as the only initial provider. Numeric limits below are proposed configurable operational defaults, not business-plan prices or user-confirmed subscription packages.

## Existing evidence

- `models/tenantModel.go` already gives each project a stable ID and tenant ID, alongside mutable project/tenant slugs.
- `routes/management_contracts.go` and `services/management_authorization.go` require explicit identity, target scope, and live membership permissions for management operations.
- The supplied JSON implements connect, verify, primary selection, and removal through dynamic workflows, with hardcoded Vercel deployment and website refresh configuration.
- `ozmishow-nextjs/lib/admin/domains.ts` currently calls the project's dynamic domains collection and manual workflows.
- `ozmishow-nextjs/lib/project-domain-sources.ts` currently enumerates project collections to build a domain registry. `lib/project-domains.ts` routes only active exact-hostname claims.
- `ozmishow-nextjs/lib/project-routing.ts` binds the website deployment to its configured tenant backend. This release preserves that tenant boundary; it does not convert one website deployment into an unrestricted multi-tenant runtime.
- `ozmishow-nextjs/lib/admin/backend.ts` signs administrators into project application `/auth/login` and stores a `project_v2_*` access cookie. Those sessions are application identities, not AutoTable management memberships.
- `controllers/project_cleanup.go` deletes project data and generic outbox rows. Domain-provider cleanup must survive this path.

## Ownership and cardinality

Store native records in a global `project_domains` collection with stable ObjectID fields `tenantId` and `projectId`. Resolve both from the authenticated project target, never from writable request-body ownership fields.

Each normalized hostname has at most one current claim across AutoTable, including pending, failed, and removing records. A database unique index enforces this; an application preflight alone is insufficient. A tenant cannot claim a hostname already reserved by another tenant/project. Return a generic conflict without disclosing the other tenant's identity.

Retain support for aliases such as `example.com` and `www.example.com`, with one optional primary domain per project, as supported in the user's review. Every alias is separately verified. Store `primaryDomainId` on the project and derive the API's `isPrimary` value; do not maintain competing mutable primary booleans. A primary reference is usable only when its domain is active and belongs to that project.

Suggested domain fields:

```text
id, tenantId, projectId, hostname
deploymentTargetId, attachmentProvenance
status: pending | verifying | active | failed | removing
dnsRecords: [{type, name, value}]
ownershipStatus, providerOwnershipStatus, dnsStatus, tlsStatus, routingStatus
lastCheckedAt, nextCheckAt, autoCheckDeadline, autoCheckCount
reservationExpiresAt, ownershipVerifiedAt
operationState: idle | queued | in_flight | reconciling | quarantined
version, verifiedAt, createdAt, updatedAt
lastErrorCode, lastErrorMessage
```

Provider credentials never appear on domain records or in API responses. Hostnames are immutable; changing one is an explicit add/remove operation. Tenant/project slug changes do not change ownership.

## Reservation policy, ownership proof, and allowances

The existing rate-limit middleware skips enforcement when Redis is unavailable and does not by itself implement tenant-wide domain quotas. Enforce durable domain quotas and domain creation/verification windows in MongoDB, atomically with the reservation or job enqueue. Redis/IP limits may supplement them; Redis failure cannot turn the durable limits off. Concurrent writers must contend on tenant/project quota guards, rather than separately counting documents and inserting.

Proposed configurable initial defaults:

| Setting | Project | Tenant |
| --- | --- | --- |
| Maximum unverified claims | 5 | 20 |
| Maximum total custom-domain claims | 10 | 100 |
| Creation requests per rolling hour | 10 | 30 |
| Manual verification requests per rolling hour | 20 | 60 |

Reservation lifetime is **72 hours**, with a **60-second per-domain manual verification cooldown**. Values must be positive and deployment-configurable; invalid policy fails closed for new domain writes without disabling existing active resolution. All non-released claims, including failed, removing, and quarantined records, count toward total capacity. Claims without AutoTable ownership proof also count toward unverified capacity. A pending owned domain waiting for TLS consumes total capacity but not the unverified allowance.

Use a `DomainAllowanceProvider` boundary to obtain effective project/tenant total-domain limits, falling back to the deployment policy until billing exists. Aliases each consume one slot; platform subdomains consume none. Subscription allowances and abuse controls are separate: an entitlement cannot bypass hostname uniqueness, ownership proof, rate limits, unverified caps, or quarantine. Decreasing an allowance never automatically disconnects existing active domains; it prevents additional reservations until usage is below the allowance. No Stripe integration or commercial package names are part of V1.

**AutoTable ownership is separate from provider-account ownership.** A shared Vercel account/project may already consider a hostname verified; that does not establish which AutoTable tenant controls it. For each fresh claim generation, issue a cryptographically random claim-bound TXT challenge at `_autotable-verification.<hostname>`. Verify the matching TXT value through a bounded DNS lookup before marking `ownershipStatus=ready`. Bind the challenge to stable tenant/project/domain IDs and generation. Provider verification and an A/CNAME pointing at the shared deployment are not substitutes. The intended-public challenge appears in the project's DNS instructions; management/runtime bearer secrets never do. A new claim or recovery uses a fresh token; an old TXT record cannot authorize it.

Only unverified reservations expire automatically. Repeated Verify, provider failures, process restarts, or editing unrelated metadata never extend `reservationExpiresAt`. Before expiry wins against a proof result, both operations must contend on the same claim version/transaction guard. At expiry, mark removing, disable activation, and enqueue cleanup; never use MongoDB TTL deletion to free a hostname. Release capacity and the unique claim only after safe cleanup and settlement of prior provider operations. A proof completed before expiry is persisted and cancels the unverified-expiry condition; already active claims do not expire under this policy.

V1 includes an **operator-only recovery command and runbook**, outside tenant HTTP APIs. An operator validates a fresh DNS TXT challenge for the requesting active tenant/project, records an audit reason and evidence, stops the previous unverified claim, and uses the same cleanup/quarantine path before issuing a fresh reservation. Recovery may preempt abandoned unverified reservations; it cannot blindly overwrite active/verified claims or release quarantine. Active ownership disputes and ambiguous provider-side operations require explicit provider-assisted operational resolution, not an automated tenant takeover endpoint. Recovery output does not disclose another tenant's identity to the requester.

## Provider and deployment configuration

Start with a Vercel adapter because the provided connection uses Vercel. Keep the provider interface small (attach, inspect DNS/ownership/routing readiness, verify, detach); adding other providers is deferred.

Use server-managed deployment targets: stable target ID, provider, Vercel project/account identity, secret reference, allowed tenant IDs, platform base domains, and trusted runtime refresh configuration. Configure the shared website deployment once and use it as the default for its allowed tenants. Creating a project inherits this default without provider setup in the project UI. A missing or ambiguous target is a deployment configuration error, never a guess based on a hostname supplied by a user.

This release does not add a provider-account marketplace, arbitrary user-supplied provider URLs, or a generic deployment-target editor. Secret loading/encryption should reuse applicable existing infrastructure; never expose secret values to browser code, runtime lookup consumers, audit payloads, or logs.

During implementation verify Vercel's current official API contracts, ownership requirements, readiness semantics, rate limits, and recommended DNS values. Do not hardcode example IP addresses or treat successful attachment alone as proof of ownership.

## Native management API and permissions

Use the established project scope `/api/v1/:tenantSlug/:projectSlug/domains`:

| Method | Path suffix | Result |
| --- | --- | --- |
| GET | `/` | Paginated project domains and platform hostname |
| POST | `/` | Add `{hostname}` and enqueue connection; return 202 and domain state |
| POST | `/:id/verify` | Enqueue an ownership/DNS check; return 202 |
| POST | `/:id/primary` | Select an active domain as primary |
| DELETE | `/:id` | Begin removal; return 202 while work remains |

Introduce explicit `project.domains.read` and `project.domains.manage` permission contracts through the existing management authorizer. **Only Project Admin may manage domains by default.** Project Admin, Developer, Editor, Viewer, and Support may view, matching existing configuration-read eligibility. Keep the manage capability separate so future role policies can explicitly grant it without broadening schema/page permissions. A tenant role alone does not bypass the repository's existing project-membership requirement. Tenant-wide domain administration and published-app user delegation are deferred.

Every record lookup and write is scoped by both tenant and project, including asynchronous operations. Existing runtime application tokens and project integration tokens do not automatically grant management authority. Cookie and request protections follow existing management routes.

Return state, DNS instructions including the intended-public ownership challenge, primary status, sanitized errors, reservation expiry, checking status, last/next check times, and pending work status. Do not return bearer secrets, provider raw responses, or internal target configuration. Return 409 for hostname conflicts, 409 with code `domain_quota_exceeded` for exhausted allowance/capacity, and 429 with Retry-After for request-window/cooldown exhaustion. Duplicate operations for an existing claim must not allocate another slot or queue duplicate provider work.

## Connection lifecycle and durable work

Normalize hostnames consistently on write and runtime lookup: lowercase, remove one terminal DNS dot, and convert supported international names to canonical ASCII. Reject URLs, paths, ports, wildcard hostnames, local/IP addresses, invalid DNS labels, and the configured platform base domains and their subdomains.

Persist state transitions and a native domain job atomically using MongoDB transactions. Follow the existing deployment's replica-set transaction requirement. Domain jobs live outside dynamic-workflow jobs so removing a project's workflows or generic project outbox cannot cancel provider cleanup.

Jobs use leases, bounded request timeouts, retry backoff, attempt limits, operation IDs, and expected domain versions. The worker rechecks current ownership, version, and project/tenant activity before each provider operation and before acknowledging results. Retrying attach/verify/detach must reconcile provider state instead of assuming exactly-once HTTP delivery. Provider 429/timeouts are retryable; permanent failures are visible and explicitly retryable through the UI. A provider call that succeeds before a worker crash must be safe to reconcile on replay.

Track attachment provenance: created by an acknowledged native operation, adopted through an explicit staged migration, or none/unknown. Discovering a pre-existing provider attachment is not authorization to adopt or later delete it. Ordinary creation must stop with a sanitized conflict for an unexpected pre-existing attachment; only the migration path can explicitly adopt one after ownership checks. Expiry/removal may detach only a native-created or explicitly adopted attachment with settled operations. Unknown provenance is reconciled/quarantined, never treated as an ordinary cleanup candidate.

- **Add:** reserve the hostname, issue its AutoTable TXT challenge, and enqueue connection. The worker attaches it to the configured deployment, stores provider-supplied DNS instructions, and automatically schedules checks while the claim is current. Attachment alone never activates routing.
- **Verify:** observe AutoTable claim ownership, provider ownership, DNS configuration, certificate issuance/readiness, and target attachment. Activate only when every required observation is ready. Missing records/certificate evidence remain pending with instructions; a hard provider error becomes failed.
- **Primary:** in a transaction, verify the domain is active and belongs to the project and set the project's primary reference. Use the same domain/project concurrency guard as removal so a racing removal cannot produce a usable primary reference to a removing domain. No provider reattachment is needed.
- **Remove:** atomically clear a matching primary reference, increment the version, mark removing, and enqueue detach. Removing records stop resolving before detach is acknowledged. Release the unique hostname claim only after provider cleanup completes. Failures remain removing with retry information, rather than disappearing from the UI.
- **Retries and races:** coalesce duplicate verify/removal requests. Use renewable leases and generation checks to coordinate normal provider work, with the quarantine protocol below for ambiguous requests. Neither lease expiry nor a compare-and-swap fences an already in-flight provider request.

Audit actor, project/tenant/domain IDs, hostname, operation, and outcome through existing management audit infrastructure. Automatic checks for new claims are in V1; ongoing periodic revalidation of already active domains is a separate future feature.

### Automatic initial verification

Use durable `nextCheckAt` scheduling, not a timer in an HTTP request or an open panel tab. Proposed default intervals start at **30 seconds**, double up to **30 minutes**, and apply bounded jitter. Stop at active/removing, a permanent failure, **160 automatic checks**, or **72 hours from initial creation**, whichever comes first. A restart or repeated manual Verify does not reset the count or deadline. Schedule/provider Retry-After values must not exceed the current deadline; transient errors consume budget and remain observable. Configure a deployment-wide provider concurrency limit and retry budget so many tenants cannot overwhelm the shared provider account.

Manual Verify is retained, coalesces with an already queued/in-flight check, obeys cooldown/rate limits, and can request a single check after automatic checks pause for an owned claim. It cannot renew an unverified expired claim. The UI distinguishes 'Automatically checking', 'Waiting for DNS', 'Waiting for ownership proof', 'Waiting for certificate', 'Checks paused; retry', and sanitized provider errors using actual observations. Successful activation cancels future initial-verification jobs. Expiry handling runs independently even when checks have paused.

### Observable readiness

Represent `ownershipStatus`, `providerOwnershipStatus`, `dnsStatus`, `tlsStatus`, and `routingStatus` independently using `unknown`, `pending`, `ready`, or `error`, with timestamp and evidence source. `ownershipStatus=ready` means the current AutoTable TXT challenge was observed; it is not Vercel's team-level `verified` flag. Use `ready` consistently rather than mixing `verified` and `ready` serialized values.

The provider adapter maps only documented observations. In particular, `misconfigured=false` is a configuration/certificate-generation eligibility signal, **not proof that a certificate has already been issued and is available**. A valid matching provider certificate observation is needed for TLS readiness; an absent observation is unknown/pending, not an invented certificate-issuance progress percentage. Target membership/attachment supplies routing readiness. Record observation time and sanitize provider error categories. The Vercel adapter must establish a supported certificate-observation contract for automatically issued certificates before production activation is enabled; if its configured credentials cannot observe it, report an actionable configuration error and do not declare the domain active.

No arbitrary HTTP/TLS probe to user-supplied addresses is introduced by these checks. If a future adapter requires a network probe, it needs a separate trusted-target and egress design.

### Ambiguous provider operations and quarantine

Persist a provider operation ledger before mutation dispatch, including domain/claim generation, provider target, operation ID, attempt ID, dispatch/acknowledgement times, outcome, and lease owner. A timeout, lost response, worker crash after mutation dispatch, or expired in-flight mutation lease transitions the hostname to reconciling; it does not authorize a replacement worker to blindly send the opposite operation. A read-only inspection or DNS timeout follows the bounded retry policy and does not by itself require mutation quarantine. Outstanding mutation ambiguity prevents activation, new conflicting provider mutations, and claim release. Clear a primary reference and make the claim non-routable when a destructive mutation is ambiguous.

Read-only provider inspection can establish current state but cannot by itself prove that a delayed older detach will never execute. If no provider operation/fencing contract can prove a terminal outcome, mark the hostname quarantined, retain its unique claim, and surface an operator action. A 404 snapshot, elapsed lease, retry exhaustion, or successful new attachment is not sufficient to lift quarantine. Do not auto-release after an arbitrary time delay. A known late acknowledgement may settle its own attempt but cannot change a newer generation's ownership or activate routing by itself.

Unquarantine only after all older dispatched mutations are accounted for, or provider-assisted operational evidence establishes that none can still alter the attachment. Record that evidence and reconcile expected target state before resuming cleanup or attachment. If this cannot be established, the hostname stays reserved and unavailable for transfer. This deliberately trades availability for preventing cross-project damage; the UI explains that support is needed.

Acceptance must simulate worker A dispatching a detach, losing its lease/response, worker B seeing an apparently absent attachment, a tenant attempting reclaim, and A's operation completing late. B must retain/quarantine the claim, deny reassignment, and never let A's stale result authorize or disconnect a different project.

## Website routing and administration

Add a server-to-server exact-hostname resolution endpoint, such as `GET /api/v1/runtime/domains/resolve?hostname=example.com`. It uses a dedicated runtime credential bound to one deployment target and its allowed tenants. Reuse an applicable service-secret mechanism if available; otherwise configure a dedicated secret with constant-time verification. Management cookies, public unauthenticated registry access, and arbitrary project integration tokens are not substitutes.

Also provide a deployment/tenant-scoped project-routing snapshot (`GET /api/v1/runtime/domains/project?projectSlug=...`) for current primary/active-alias metadata on platform hosts and background prewarming. Each runtime credential is bound to an exact tenant/target pair; a target's tenant allowlist is an additional restriction, not a caller-controlled tenant selector. Both endpoints return only current active project/tenant routing data and use the same readiness checks. Custom-host resolution includes the project's active aliases and primary in its single response so rendering/canonical metadata does not need a second native domain query. Platform-subdomain requests may use the project snapshot; the zero-lookup requirement applies to immutable public assets, not tenant-sensitive platform pages.

Resolve only active domains whose tenant and project are currently active and whose deployment target matches the caller. Return minimal routing data: tenant/project IDs and current slugs, hostname, primary hostname if active, and mapping version. Unknown, inactive, cross-tenant, and wrong-deployment claims must not resolve. A database failure is an unavailable error, not a valid mapping or fallback project.

Replace custom-hostname collection scanning in Ozmishow with this native resolver. The configured runtime tenant must match the resolver result before constructing a backend URL. Custom hostname requests perform a fresh authorized resolution per request, memoized within that request only. Do not introduce cross-request positive mapping caches initially: removal/deactivation must not keep serving a formerly active domain from a cached registry. Preserve existing platform-subdomain behavior and reject custom-host fallback based on query parameters or untrusted forwarded-host values.

Website-to-AutoTable data requests carry expected stable tenant/project IDs alongside the slug URL. Backend scope resolution compares these IDs against the URL-resolved scope and rejects a mismatch; these optional headers only narrow access and never establish identity, select a different project, or grant a permission. This prevents slug rename/reuse between hostname resolution and a backend data fetch from crossing projects.

Cached page content still requires the live host/project check before being served. A request already authorized when removal commits can finish; subsequent checks must reject the removed mapping. Cache refreshes for content/metadata are native coordination jobs with trusted server configuration and retries, not project-authored API steps. Their failure must not reactivate a domain or silently report completed cleanup.

### Resolver performance and availability acceptance

Keep a live resolver for V1, accepting its explicit availability dependency: if AutoTable/MongoDB cannot verify a custom-host mapping, return a controlled unavailable response (503, no-store) instead of serving a stale mapping or another project. Distinguish an unknown hostname (404) from dependency failure. Never describe this release as independently available static hosting during an AutoTable outage.

Domain resolution belongs on tenant-sensitive page/data paths, not indiscriminately in middleware for every request. `middleware.ts` currently excludes `_next/static` but still handles image optimization and other paths; preserve its image-source checks and routing-header protections. Public immutable JS/CSS/fonts and canonical image optimization requests must perform **zero** domain-resolver calls. Assets, media, API responses, or dynamic metadata that contain project-specific/private material still need their own exact project authorization; a file extension alone is not permission to bypass it. Keep `/.well-known/acme-challenge/` available to the hosting provider without rewriting it into customer page routing.

Memoize the resolver promise by normalized hostname for the entire server request, including failures, so layout, rendering, canonical metadata, and repeated activity checks share **at most one native domain resolution**. Do not cache that decision across requests or let a CDN/full-route page cache bypass it. The implementation must demonstrate this on a **production build**, since unit tests of a resolver function cannot establish that every cached route is gated. Audit custom-host pages, native/public API entry points, revalidation/prewarm paths, internal `sites-render` routes, and canonical-host logic.

The request gate must run before serving cached HTML/RSC responses, not just inside page rendering. Implement it on the relevant middleware paths and pass an authenticated request-only resolver context to server rendering to avoid a second lookup. Strip inbound context headers, bind the context to the exact normalized Host and target, authenticate it with a server-only signing key, and never expose it as a public response header. Immutable assets bypass the domain lookup, while the existing middleware image-source and spoofed-routing-header protections remain active. Deployment/CDN routing must demonstrably invoke this gate on cached delivery requests; if it bypasses the gate, disable that page-cache path or block cutover rather than weakening revocation.

The current `sites-render` page exports `dynamic="error"` and uses ISR (`revalidate=60`), which cannot directly consume a live, request-specific resolver decision. Proposed V1 implementation: make the **page shell dynamic** and retain the existing project-keyed published-content/data cache and immutable asset caching. Use the authenticated middleware context and request memoization for rendering/metadata, and remove conflicting static-shell exports. Do not claim unchanged full-page ISR performance. Adjust prewarm/invalidation to warm/invalidate published data rather than relying on reusable unguarded HTML. Benchmark against the current implementation and report any page-render/TTFB increase alongside resolver latency. This is an implementation proposal driven by the existing static-render constraint.

Required reproducible performance harness: seed **200 projects**, run a **50 requests/second, five-minute** custom-host workload against a warm production runtime and a real MongoDB replica set with provider fakes, and record resolver call count, latency p50/p95/p99, error rate, and MongoDB queries per lookup. Include platform-subdomain and immutable-asset controls, fresh-process cold starts, cache-warm published pages, bursts, AutoTable timeout, MongoDB outage, and remove/deactivate during traffic. Proposed same-region release budgets are **p95 <= 50 ms and p99 <= 100 ms incremental resolver latency**, with **no unexpected errors** in the healthy run. These are acceptance targets, not measured performance claims; deployment-region latency must be reported separately.

The runtime resolver request has a proposed **one-second timeout** and no automatic in-request retry; report a controlled 503 on dependency timeout. Backend lookup uses the unique hostname index and bounded joins/reads for current project/tenant activity and primary mapping, never project collection enumeration. Future Redis/edge mapping caches require a separate versioned invalidation and availability design; a short TTL alone is not accepted as immediate revocation.

The existing Ozmishow admin session is a published-application identity. Manage native domains in the Tenant Panel and replace the old runtime admin controls with a link to the project's panel settings using a trusted configured panel origin. The panel requires its own management login; an application access token is never forwarded as management authority. Retire the old domain mutation proxy routes at cutover. Do not introduce application-user domain management as incidental migration work.

## Tenant Panel

Add a project Domains area using existing settings, queries, and permission helpers. Show platform hostname, custom hostnames, primary status, DNS/ownership instructions, individual readiness observations, reservation expiry, next automatic check, checking/paused/quarantine status, sanitized errors, and allowance usage. Actions are Add, Verify, Make primary, and Remove, with mutations available only to Project Admin. Poll while jobs are in progress; checks continue when the panel is closed. Report queued work accurately. Use existing components and navigation conventions; exact layout is left to implementation.

## Migration and rollout

Implement and validate the native service behind deployment configuration first. Then connect the panel and website runtime. Do not make live provider changes or remove existing project workflows as part of merely deploying dormant code.

Provide a dry-run-first import for existing dynamic domains, mapping each source project to stable IDs and the configured deployment target. Report malformed hostnames and competing claims for resolution. Import existing provider attachments by reconciliation; do not detach and reattach working hostnames. Previously active records must pass native provider checks and a fresh AutoTable claim-bound ownership challenge before becoming native active; source status or shared-provider verification alone cannot bypass that proof. Stage challenges with sufficient DNS time while the legacy read path continues serving existing domains. Preserve valid primary intent after verification. Do not automatically clean up pre-existing imported provider attachments merely because the new migration challenge expires: imported rows remain non-routable natively and block cutover, and the migration runbook requires an explicit removal decision for legacy live infrastructure. New native reservations use the ordinary expiry cleanup path.

For a selected deployment, stage and reconcile native records, then disable/fence the legacy domain mutation routes and drain their in-flight jobs before making native management available. Persist legacy source schema/project IDs and authority mode so renaming a container or replaying its old snapshot cannot bypass the fence. Cutover also requires the old platform Vercel credential to be revoked/rotated out of dynamic-workflow access: disabling only one named workflow is not sufficient when a project can copy its API steps. Produce a dry-run impact report for exact credential grants; any provider credential used by other workloads must be separated before it is retired. Native credentials stay outside dynamic credential grants. Old dispatched operations must settle or remain quarantined regardless of credential revocation. **After fencing, credential retirement, and legacy-job settlement, perform a final provider/ownership/readiness reconciliation.** A legacy detach completing during drain invalidates earlier readiness; block cutover until it is safely restored and re-observed. Record reconciliation against the fenced authority generation and exact domain versions, and transactionally reject cutover if those versions change or any required claim is not ready. Keep the legacy read path until these conditions hold. Do not concurrently run two authorities that can attach or detach the same hostnames. Keep the legacy container read-only for rollback evidence; retiring or deleting its data requires a separate explicit migration action.

Project deactivation immediately prevents native resolution. Project deletion first marks domains removing and persists cleanup jobs/tombstones with all provider scope needed after the project row is gone; generic deletion must not erase those jobs or release their claims. Domain workers may execute removal for a deleted/inactive project, but cannot execute new attachment/activation. Project templates must never copy domain claims, primary references, target overrides, or pending jobs into a new project.

## Verification and acceptance

Use provider HTTP fakes and MongoDB integration tests for the meaningful external/state boundaries. Cover:

- Global normalized-host uniqueness and cross-tenant/project isolation.
- Live management permissions and rejection of runtime identities on mutations.
- DNS/ownership/readiness transitions, including unverified attachment and misconfigured routing.
- Automatic initial checks with an injected clock, restart recovery, manual coalescing, budget/deadline exhaustion, and independent expiry cleanup.
- Admin-only mutations for every fixed project role and mixed tenant/project role set.
- Concurrent quota/rate-limit enforcement, Redis-unavailable behavior, non-renewable unverified expiry, and recovery with fresh claim-bound ownership proof.
- DNS configured but certificate absent/unknown; never activate based only on certificate-generation eligibility.
- Worker retries after ambiguous HTTP success, lease recovery, concurrent verify/remove, and stale in-flight results.
- Quarantined ambiguous detach followed by attempted reclaim and a late old-worker result; no unsafe release or transfer.
- Primary selection versus removal and project deactivation/deletion cleanup.
- Deployment-bound runtime credentials, wrong-tenant responses, unknown hosts, and dependency failure.
- Cached-content host checks after removal, without stale positive domain mappings.
- Production-build resolver call counts, static asset exclusions, latency budgets, dependency outages, and removal/deactivation under traffic.
- Import collisions, idempotent reconciliation, legacy-job fencing, and template exclusions.
- Panel lifecycle/error states and one end-to-end add -> DNS instructions -> verify -> route -> remove journey against local fakes.

Acceptance: a newly created project needs no domains container or custom workflows. A Project Admin enters its hostname, receives DNS instructions, and automatic checks activate it once claim ownership, provider ownership, DNS, TLS, and routing are ready. Another project or tenant cannot claim it concurrently. Removing the hostname or deactivating the project stops new custom-domain resolutions and leaves durable, retryable or quarantined provider cleanup. Abandoned unverified reservations are expired safely, and published-content requests meet the resolver call-count and measured performance requirements.

## Proposed release boundaries to review

The initial release supports the current shared Vercel deployment, admin-only project management, one primary plus optional aliases, automatic checks for newly connected domains, bounded reservations/allowances, operator recovery/quarantine, and dedicated website-runtime resolution. Additional providers, tenant portal domains, published-application domain managers, periodic revalidation of already active domains, Stripe integration, edge/Redis routing maps, and a provider configuration UI are deferred.

## Conditional review resolution

| Requested change | Revision 2 resolution |
| --- | --- |
| 1. Automatic verification of newly connected domains | Durable bounded checks with backoff, manual Verify retained, deadlines/counters survive restart |
| 2. Live resolver performance and availability | V1 consistency retained; asset exclusions, request memoization, production cache-gating proof, load budgets, and outage tests required |
| 3. Admin-only management | Separate capability granted only to Project Admin; current configuration-read roles may view |
| 4. Reservation abuse prevention | Atomic project/tenant caps and request windows, non-renewable expiry, cleanup before release, fresh TXT ownership proof, operator recovery |
| 5. Explicit SSL/routing readiness | Separate observed statuses and times; certificate-generation eligibility cannot stand in for actual certificate evidence |
| 6. Ambiguous provider fencing | Dispatch ledger, reconciliation/quarantine, no TTL/lease-based release, and a specific late-detach/reclaim acceptance test |

The review's allowance suggestion is captured as a billing-independent policy boundary. The numeric policy and performance values above are proposed operational defaults. No price tiers, production benchmarks, or external audit ratings are asserted by this design.

## Provider evidence checked for this revision

- [Vercel domain configuration API](https://vercel.com/docs/rest-api/domains/get-a-domain-s-configuration): recommended DNS values and configuration/certificate-generation eligibility; it does not assert an already-issued certificate.
- [Vercel SSL lifecycle](https://vercel.com/docs/domains/working-with-ssl): certificate validation, issuance, installation, and the reserved ACME challenge path are distinct from merely adding the domain.
- [Vercel certificate listing API](https://vercel.com/docs/rest-api/certs/get-certs): provider certificate observations include covered names and expiry; implementation must confirm automatic-certificate visibility with the intended account permissions.
