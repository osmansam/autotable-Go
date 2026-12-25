# Shared tenant websites

Tenant Panel → Projects → **Create website** creates a website project owned by the authenticated tenant. The backend installs a clean, bundled `web-template` starter automatically: website content schemas, the public-page loader, site configuration, a published editable homepage, and the normal isolated auth/role schemas. No Acme website content, users, sessions, provider domains or external API credentials are copied. There is no new deployment for each website.

Example: tenant `northwind` creates `store`, then visits `https://northwind--store.fastdesign.autoapi.org`. Ozmishow resolves the hostname through AutoTable and uses `https://api-production.autoapi.org/api/v1/northwind/store`. Another tenant can create its own `store` with independent content, sessions, cache tags, localization, publishing and domain ownership.

## Backend deployment configuration

Keep the existing backend database, auth, Redis, provider, rate-limit and CORS settings. Configure one shared deployment target and an explicit shared runtime credential:

```dotenv
AUTOTABLE_DOMAINS_ENABLED=true
AUTOTABLE_DOMAIN_TARGETS=[{"id":"website","provider":"vercel","projectId":"prj_REPLACE_WITH_REAL_OZMISHOW_PROJECT_ID","tokenEnv":"NATIVE_VERCEL_TOKEN","allTenants":true,"baseDomains":["fastdesign.autoapi.org"]}]
AUTOTABLE_DOMAIN_RUNTIME_CREDENTIALS=[{"id":"website-runtime","targetId":"website","allTenants":true,"tokenEnv":"WEBSITE_RUNTIME_TOKEN"}]
NATIVE_VERCEL_TOKEN=replace-with-the-server-only-provider-token
WEBSITE_RUNTIME_TOKEN=replace-with-at-least-32-random-characters
```

Include `teamId`/`teamSlug` in the target if required by the existing provider account. `allTenants:true` automatically covers newly registered tenants; omit `tenantIds`. Only one all-tenant target is allowed, and it cannot overlap another target. Old tenant-bound runtime credentials remain tenant-bound even on a shared target. Neither the public browser nor a Tenant Panel request can select a runtime credential or deployment target.

For existing bare addresses such as `web-template.fastdesign.autoapi.org`, the shared runtime credential may additionally specify the existing Acme `tenantId` as an explicit legacy fallback. New qualified addresses still route across all tenants. Without that fallback, bare project addresses return 404 instead of guessing a tenant. Verified custom domains resolve from their persisted target/tenant/project ownership.

The target must reach native authority through the existing [migration and recovery workflow](domains/migration-and-recovery.md). Use `allTenants:true` and omit `tenantIds` in the reviewed migration manifest too. Preflight inventories all tenants for conflicting legacy provider writers. For a fresh deployment the manifest can have empty `sources` and `credentialIds`, but it still goes through the same stage/fence/reconcile/cutover sequence. Preserve the existing target ID and physical provider binding when extending an existing deployment. Do not create authority documents manually or bypass the migration checks.

## Production workflow secrets and setup errors

The GitHub production workflow forwards these repository secrets into the backend container environment: `AUTOTABLE_DOMAINS_ENABLED`, `AUTOTABLE_DOMAIN_TARGETS`, `AUTOTABLE_DOMAIN_RUNTIME_CREDENTIALS`, `NATIVE_VERCEL_TOKEN`, and `WEBSITE_RUNTIME_TOKEN`. Its deployment preset requires the exact token references shown above, separate provider/runtime secret values, and one runtime credential. It validates target IDs, required fields and tenant bindings before shipping. Structured values and credentials are quoted without shell or Compose interpolation, and enabling domains with missing/invalid bindings fails before deployment. Missing settings keep hosting disabled; simply moving source changes to the current branch does not activate production hosting.

A 503 now includes a non-secret `data.code`: `website_hosting_not_configured` for missing/invalid backend initialization, `website_shared_target_missing` for an absent shared target, `website_shared_runtime_missing` for an absent shared runtime credential, `website_native_authority_not_ready` before native cutover, or `website_hosting_unavailable` for temporary domain-service failures. Configure the matching backend settings and complete native activation, then restart/redeploy. Changing only Ozmishow's `NEXT_PUBLIC_BACKEND_URL` cannot initialize the backend host service.

## Ozmishow deployment configuration

Use `ozmishow-nextjs/.env.shared.example` as the configuration reference. The essential settings are:

```dotenv
NEXT_PUBLIC_BACKEND_URL=https://api-production.autoapi.org/api/v1
AUTOTABLE_API_ROOT=https://api-production.autoapi.org/api/v1
NEXT_PUBLIC_PROJECT_BASE_DOMAIN=fastdesign.autoapi.org
PROJECT_DOMAINS_NATIVE=true
NEXT_PUBLIC_PROJECT_DOMAINS_NATIVE=true
PROJECT_DOMAINS_SHARED=true
AUTOTABLE_DOMAIN_TARGET_ID=website
AUTOTABLE_DOMAIN_RUNTIME_TOKEN=same-private-value-as-backend-WEBSITE_RUNTIME_TOKEN
AUTOTABLE_DOMAIN_CONTEXT_SECRET=a-separate-random-secret-at-least-32-characters
ADMIN_SESSION_SECRET=another-random-secret-at-least-32-characters
OZMISHOW_SNAPSHOT_PROJECTS=
```

The API root has no tenant suffix. Only the backend resolver supplies tenant/project identity. Runtime and context secrets stay server-only. Retain the real rate-limit gateway settings and existing maintenance secrets. Rebuild Ozmishow after changing routing mode or public variables. Shared runtime setup is validated at production startup.

Attach the wildcard `*.fastdesign.autoapi.org` to the shared Ozmishow deployment and configure its DNS/TLS through the hosting provider. A single tenant/project label such as `northwind--store` works with one wildcard. Two-character tenant slugs use the reversible `t--ab--store` form because IDNA reserves hyphens in positions three and four. The base domain must match the backend target. Changing to a two-level address such as `store.northwind...` would require different wildcard/TLS coverage and is not this routing format.

Tenant Panel uses its existing backend API configuration. It receives `website` and `websiteUrl` from the backend and provides **Open website** and **Edit website** actions. Its current New Project/template flow continues to work.

## Project API and lifecycle

```http
POST /api/v1/tenant/projects
Content-Type: application/json

{"name":"Northwind Store","slug":"store","website":true}
```

Use the existing tenant management authentication and permissions. Tenant ownership is taken from that identity, never from the body. The response includes the created project with `website:true` and `websiteUrl`. Website creation rejects another `templateProjectId`, template-copy options, and external credential bindings. Without a matching native-authority shared target and a configured shared runtime credential it returns 503. Invalid/overlong addresses return 400. Existing same-tenant slugs return 409. A project stays `initializing` until all website schemas and records are installed; failure enters the existing rollback and does not advertise the website as created.

The tenant slug, two hyphens, and project slug must fit a single 63-character DNS label. Website project slugs are fixed after provisioning; changing the display name is still supported. Starter indexing defaults off. Site content can be edited in Ozmishow and published using the existing live workflow. The shared deployment does not automatically enable snapshot publishing; after installing its storage/workflows, allowlist entries use `tenantSlug/projectSlug`, e.g. `northwind/store`.

Ozmishow admin accounts and Tenant Panel management accounts remain separate, as in the existing native integration. The project owner can manage the new project's `auth` collection in Tenant Panel, create a project account through the existing managed collection flow, and assign its project `admin` role before signing in at the website's `/admin`. Public self-registration remains disabled. No password is copied from a tenant or starter account.

Background project reads include tenant slug and stable IDs. Shared peer publication-cache messages include and revalidate that ownership. Cache keys/tags and editor locks include tenant/project identity. Unknown/inactive/ambiguous hostnames, mismatched scope, or resolver outages fail closed. Legacy projects whose combined slugs exceed a DNS label limit retain their verified custom domains and explicitly allowed legacy aliases; only the invalid derived alias is omitted.

## Verification performed

The implementation has unit tests for shared credential/target bounds, routing of equal project names in different tenants, DNS length limits, session and cache isolation, scoped localization, background lookup, snapshot rollout and peer refresh. MongoDB integration tests exercise website creation for two tenants, duplicate/invalid requests, real homepage workflow execution, transactional section reordering, injected failure rollback, and address immutability. A frontend contract test validates and renders the Go starter's actual exported records through Ozmishow's public renderer. Deployment, DNS, provider migration and production tenant creation remain operator rollout steps.

## Web-template authorization

New website projects receive an isolated web-template with these permissions:

| Surface | Anonymous visitor | Project user | Project admin / superAdmin |
| --- | --- | --- | --- |
| Published page and published site index workflows | Read published content | Read published content | Read published content |
| Raw content list/item/search/filter/selection APIs | Denied | Denied | Allowed within their project |
| Content creation, updates, deletion and section reordering | Denied | Denied | Allowed within their project |
| Role records | Denied | Denied | Read within their project |
| Account/role administration | Denied | Denied | Existing management permissions are additionally required |

Self-registration remains disabled. Passwords use the existing hashed project-auth fields. Accounts, credentials and provider claims are never copied from Acme or another tenant. Project tokens for another tenant/project fail authorization even if they carry an administrator role.

Raw content APIs protect draft pages and editor records. Public metadata and prewarming use the fixed `loadPublicSite` workflow, which ignores request-supplied filters/schema names and selects `status=published`; the page loader still selects published pages and their declared resources. The public server transport is read-only, validates the returned project and page publication states, and cannot turn an authentication failure into a raw-data read. Older projects that do not yet have this workflow retain their existing metadata path only on the explicit `404 {"error":"Workflow not found"}` response, preserving migration compatibility. Other 404s and authentication/availability errors fail closed. An invalid theme falls back to built-in defaults and malformed published metadata rows are omitted without discarding the site's indexing policy.

The secured template is installed for new website creation. This code does not silently alter the permissions or data of existing production projects. Apply any existing-project template migration through the project's managed schema/workflow administration after deploying the compatible public loaders.

## Shared maintenance compatibility

In shared mode the legacy `/api/project-domains-refresh` and `/api/project-domains-cache` endpoints are retired with 410 (no cache/peer side effects). Remove carried-over legacy domain-refresh callers and their `PROJECT_DOMAINS_CACHE_ORIGINS` / `PROJECT_DOMAINS_CACHE_SECRET` settings; native domain management remains in Tenant Panel. Publication-cache coordination is separate and retains its scoped checks.

For `POST /api/revalidate?prewarm=1` on a shared `public-site:v1:<tenantId>:<projectId>` tag, include `host` in the JSON body. Ozmishow resolves that host and verifies both IDs before invalidation and background warming. Missing/mismatched context returns 400, unknown hosts 404 and resolver outages 503. Tag-only revalidation without prewarm remains supported; explicit-host `POST /api/prewarm` is also available. No new secrets are needed. See `ozmishow-nextjs/docs/shared-mode-maintenance.md` for request examples and the nullable native admin `platformHostname` contract.
