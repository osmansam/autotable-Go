# Website runtime integration

Native routing is opt-in. Build and deploy the website with `PROJECT_DOMAINS_NATIVE=true` only after the target's staged migration has reached native authority. The build also sets the public boolean `NEXT_PUBLIC_PROJECT_DOMAINS_NATIVE`; changing this mode requires a new build. Keep provider and runtime credentials out of `NEXT_PUBLIC_*` variables.

Website server configuration:

| Variable | Meaning |
| --- | --- |
| `NEXT_PUBLIC_BACKEND_URL` | Trusted AutoTable tenant API root, such as `https://api.example/api/v1/acme`; HTTPS is required except literal `127.0.0.1` / `[::1]` HTTP fixtures; the resolver may update its tenant slug, never its origin/API root. |
| `NEXT_PUBLIC_PROJECT_BASE_DOMAIN` | Platform hostname suffix matching this deployment target's configured base domain. |
| `AUTOTABLE_DOMAIN_TENANT_ID` | Stable tenant ID bound to the runtime credential. |
| `AUTOTABLE_DOMAIN_TARGET_ID` | Deployment target ID bound to the runtime credential. |
| `AUTOTABLE_DOMAIN_RUNTIME_TOKEN` | Server-only resolver credential, at least 32 characters, configured in AutoTable's runtime-credential binding. |
| `AUTOTABLE_DOMAIN_CONTEXT_SECRET` | Separate random server-only HMAC key, at least 32 characters; middleware and rendering on the deployment must share it. |
| `TENANT_PANEL_ORIGIN` | Exact HTTPS management-panel origin, with no path/query/credentials. Native website admin links to its Domains page using stable selection hints and requires an independent management sign-in. |

The middleware makes one uncached resolver request per customer page/API request, with a one-second timeout and no retry. Platform hosts use a project snapshot and must appear in that snapshot's platform-host list. Custom hosts require an exact active claim. Unknown/inactive hosts return an uncached 404; resolver/configuration failures return an uncached 503. Incoming delivery/context headers are stripped, then a short-lived host-bound signed context is passed only to server rendering. Metadata and rendering verify this context rather than making another resolver request.

Native HTML is a dynamic shell with `private, no-store`. Published page/index data retains its 60-second explicit cache, keyed by stable tenant and project IDs plus the existing URL/path keys. All trusted backend data/auth requests carry expected stable-ID headers, which only narrow the URL-selected scope and never grant access. Application sessions are bound to the same IDs and remain separate from Tenant Panel management sessions.

Shared Next static assets, canonical image optimization requests, the explicitly shared public asset/font paths, and ACME challenge paths do not call the resolver. Image optimization retains its canonical-source and configured source restrictions. Arbitrary page extensions do not bypass authorization. Maintenance/prewarm/cache-coordination endpoints authenticate their existing independent secrets and use explicit native snapshots for project work; their host need not be a customer domain.

Domain changes need no HTML invalidation job in native mode because the page shell and canonical host metadata are resolved live on every request. Existing publication cache coordination still invalidates project data and may prewarm public paths. Native mode never enumerates legacy `schemaName=domains` records for routing or background work.

Production-build cache/revocation tests and resolver load measurements are separate acceptance gates. Unit tests and this configuration document do not authorize a production cutover.

Native anonymous browser content reads use the same-origin GET-only `/api/project-data/dynamic` and `/api/project-data/dynamic/:id` routes. Only the declared public schema/query allowlist is accepted. The server derives current stable scope from the signed context and forwards no caller cookies, authorization, or runtime credential to the public content request. Explicit server-side public reads also carry stable scope headers. Future public mutations need their own scoped application endpoints.

The held-domain operational ceiling is 10,000 per project, independent of lower billing/configured allowances. Runtime alias inventory is complete within that ceiling and fails closed above it. The signed request context projects only current host, primary, required platform fallback and declared scalar fields; both signer and verifier enforce an 8 KiB token bound.
