# Optional tenant SSO pilot

The next release adds one optional OIDC connection per tenant. A SAML-capable broker can later supply OIDC; this release does not implement native SAML or claim compliance. No provider or staging environment has been selected. Existing password sign-in remains available.

Users explicitly link a provider identity while signed in, using their current password and local MFA. Login uses the stable issuer/subject pair, never email matching or automatic provisioning. Membership and roles remain local. An SSO session is restricted to its tenant and becomes invalid when its connection or identity link is removed or changed. Local MFA still applies.

The implementation uses an established OIDC verifier, authorization code flow, PKCE S256, nonce, expiring single-use state and browser-bound HttpOnly cookies. Discovery, token and JWKS traffic uses an operator host allowlist and the existing DNS-pinned public-network transport. Callback and panel return addresses are fixed deployment settings. Client secrets and pending verifier material use a separate encryption key. No provider tokens are retained or returned to the panel.

Implementation order: protocol and network tests; persistent connection/link/flow storage and session evidence; authenticated configuration/linking and public login endpoints; panel setup, login and completion views; local fake-provider and Mongo regressions; full compile/test/build checks and deployment documentation. Production deployment, real credentials, mandatory SSO, SCIM and compliance programs remain separate follow-on work.

## Deployment settings and activation

Leave all four `MANAGEMENT_SSO_*` settings empty until a provider and HTTPS API/panel addresses exist. Partial configuration fails startup. The server checks that the panel origin is CORS-trusted and that the SSO key differs from the MFA key. SSO collections receive unique connection/identity indexes and a TTL index at startup when configured. Use a Mongo replica set: connection changes, identity linking, and session completion use authorization transactions.

| Setting | Required value |
| --- | --- |
| `MANAGEMENT_SSO_ENCRYPTION_KEY` | Independent base64-encoded 32-byte random key, shared across API replicas; store in the deployment secret manager |
| `MANAGEMENT_SSO_CALLBACK_URL` | Exact HTTPS API address ending in `/api/v1/tenant/auth/sso/callback` |
| `MANAGEMENT_SSO_PANEL_URL` | Exact HTTPS panel address ending in `/auth/sso/callback`; no query or fragment |
| `MANAGEMENT_SSO_ALLOWED_HOSTS` | Comma-separated exact public DNS hostnames used by discovery, authorization, token and JWKS endpoints; no wildcards, IP literals, private networks or HTTP |

The production workflow now carries both MFA and SSO settings into the generated environment file using its existing quoted-secret mechanism. This is deployment plumbing only; no workflow was dispatched. No real keys, provider credentials or accounts were created. Key backups and any future key rotation require a deliberate migration of encrypted connection secrets; changing the environment key in place is not a rotation procedure.

Provider registration must use a confidential web client, authorization code flow, `openid`, RS256 or ES256 signatures, and explicitly advertised PKCE S256 support. Add the exact API callback URI at the provider. Browser cookies are host-only, HttpOnly, SameSite=Lax, Secure in production. Use the existing same-site HTTPS API/panel deployment model; unrelated API/panel sites need a separately reviewed cookie/CSRF design. Reverse-proxy access logs must omit callback query strings containing authorization codes.

When hosting is ready: configure server settings; restart and check readiness; add the provider connection at **Company SSO** as a tenant owner/admin; allow company sign-in; sign in with a password and explicitly link an identity under **Account security**; test a fresh company sign-in, local MFA/recovery, project access, unlink and connection disablement. Keep password sign-in available during the pilot. Issuer/client ID changes require removing the connection and relinking users. There is no automatic account creation, email-based linking, role assignment, provisioning, or mandatory SSO.

## API boundaries

All routes are under `/api/v1/tenant/auth/sso`, return no-store responses, and use the existing rate/body limits. Configuration and self-account routes require a live tenant-scoped management session. The account is always the current principal.

| Method | Suffix | Authority / behavior |
| --- | --- | --- |
| GET | `/config` | Owner/admin; returns public connection metadata, availability and callback URI; never the secret |
| PUT | `/config` | Owner/admin; versioned save, encrypted optional secret replacement; immutable issuer/client ID |
| DELETE | `/config` | Owner/admin; removes the connection and its identity links, invalidating SSO sessions; works without contacting the provider |
| GET | `/account` | Current tenant member; linked/available flags |
| POST | `/link` | Current password plus local MFA when enabled; starts browser-bound identity linking |
| POST | `/unlink` | Current password plus local MFA when enabled; removes only the current user's tenant identity link |
| POST | `/start` | Public, trusted Origin; workspace slug; returns provider authorization URL and an opaque browser cookie |
| GET | `/callback` | Public; consumes browser-bound state before exchanging/verifying the code; redirects only to the fixed panel completion address |
| POST | `/complete` | Public, trusted Origin and HttpOnly continuation/browser cookies; enforces local MFA and transactionally consumes the continuation while creating the session |

State and completion handles are random, hashed in storage, single-use, and expire after five minutes. Pending PKCE/nonce material is encrypted and purpose-bound. Provider access/refresh/ID tokens are neither retained nor returned to the panel. Provider errors are reduced to safe messages. MFA uses the existing account-wide attempt and replay protections. The panel does not refresh or replay factor-bearing link/unlink/completion requests, and drains cookie-changing SSO requests before logout. Logout clears both SSO continuation cookies.

SSO evidence retains the connection generation, stable identity-link ID and account version through signed management tokens, server sessions, refresh, project switching and MFA session renewal. Access and refresh validate the live binding, active account, tenant and membership. Cross-tenant switching is rejected for SSO sessions; sign in independently to access another tenant. Password sign-in continues to support ordinary tenant switching.

## Local verification — 2026-12-28

- Full backend `go test -race ./...`: passed, including OIDC protocol rejection tests and HTTP authorization/origin boundaries.
- `make lint`: passed; module tidy/vet and Staticcheck have no new findings against the reviewed legacy baseline.
- Disposable Mongo integration suite with SSO, MFA, record history and collaboration: passed. SSO covers explicit linking, rejecting email auto-linking, browser mismatch/state replay, concurrent one-time completion, local MFA/recovery replay, cross-tenant session denial, membership removal, unlinking and connection disablement. The test provider verifies PKCE and signs disposable ID tokens; negative tests cover issuer, audience/authorized party, nonce, expiry and signature mismatches.
- Panel full suite: 216 files / 1,389 tests passed. Focused follow-up tests cover the final shared-checkbox and request-classification adjustments. The production build passed after completing the typed test fixture; the existing bundle-size warning remains.
- Changed SSO/authentication panel files: no lint blockers or regressions against the existing baseline. Whole-checkout lint retains unrelated existing worktree/demo/generated-hook limitations; the baseline is unchanged.
- Deployment-environment/script regression suite: 36 tests passed. The tests use synthetic settings and do not execute a real deployment.

There is no hosted staging environment and no real provider yet. These checks establish local behavior; provider interoperability, HTTPS browser/cookie behavior in hosting, and operational recovery still need validation before customer activation. Native SAML, advanced enforcement/SCIM, GDPR operations, SOC 2 examination/report access, HIPAA/BAA and GovCloud remain follow-on work.

## Review fixes — 2026-12-28

The initial service-level tests missed two HTTP consumers that constructed a principal without its signed SSO evidence. Tenant session discovery therefore rejected a valid SSO session, and invitation account resolution silently fell back to the refresh cookie. Session discovery, invitation access/refresh recognition, and management authentication now use `utils.ManagementPrincipalFromClaims`, which retains all authentication evidence and copies the roles slice. The session repository's evidence comparison remains enforced. `/tenant/auth/me` also explicitly returns no-store headers.

SSO now supplies its own host policy to the shared DNS-pinned public-network transport. `WORKFLOW_CALL_API_ALLOWED_DOMAINS` continues to constrain workflow traffic and does not constrain SSO. `MANAGEMENT_SSO_ALLOWED_HOSTS` is the SSO host allowlist. Mixed/private DNS answers, private literals, environment proxies, redirects and unallowlisted requests remain blocked. A regression uses the actual pinned TLS transport for discovery, token exchange and JWKS verification with an unrelated workflow allowlist.

Unlink responses include `signInRequired`. When the current browser uses SSO, the backend clears its tenant auth cookies and SSO temporary cookies; the panel completes sign-out and offers retry if sign-out fails. Unlink from a password session preserves that session. Unlink now participates in logout request ordering because it can clear cookies. Failed provider callbacks clear both completion and browser-binding cookies.

The added HTTP/Mongo tests complete a verified continuation using the real endpoint, then call the real tenant session and account endpoints. They also cover revocation, invitation preview/reauthentication/verification/acceptance with access-only, refresh-only and refresh-fallback SSO sessions, account mismatch protection, a full same-account invitation journey, and cookie cleanup.

To run the panel's actual route guard and SSO completion page against the disposable backend (without mocking session/account endpoints):

```sh
AUTOTABLE_TENANT_PANEL_DIR=/absolute/path/to/tenantPanel \
  bash scripts/test-workflow-mongo-integration.sh -race \
  -run 'TestSSO|TestMFA|TestManagementMFA|TestRecordHistory|TestCollaborationMongo'
```

`TestSSOPanelLiveSessionJourney` supplies a loopback HTTP API and synthetic continuation cookies to the panel's opt-in integration test. It exercises the real completion page, Axios interceptors, user context, `refreshManagementContext`, `useAuth` and protected route guard. The HTTP adapter carries cookies over real requests; it does not emulate production browser HTTPS/SameSite/CORS behavior. The panel's ordinary standalone suite skips that one test when no disposable API is supplied. Hosted browser/provider validation remains an activation prerequisite.


## Panel nginx log privacy follow-up

The panel nginx server now explicitly selects a safe access format containing remote address, method, normalized path (`$uri`), status, response bytes and timing. Query strings, cookies, authorization headers and referrers are excluded. Callback success and failure keep sanitized access entries. Callback-specific raw nginx error logging is disabled because upstream-failure messages otherwise include the full OAuth callback request; the exception covers case and trailing-slash variants accepted by the API. The callback and ordinary API locations share the same proxy directives through the image's `api-proxy.conf` include.

The outer staging edge also suppresses raw callback upstream-error details while retaining its safe access entries. Both supplied staging Compose configurations bound panel nginx Docker logs to two 5 MB files. The combined staging bundle applies the same limit to its edge nginx. Deployments that replace these configs must preserve the safe formats and configure their own bounded retention. These changes do not erase previously retained logs or apply configuration to a running deployment.

The existing staging-container smoke now sends synthetic successful/failed callbacks and checks actual panel container logs for query/header leakage. The same probe can run locally against a task-owned native nginx:

```sh
NGINX_BINARY=/absolute/path/to/nginx yarn test:nginx-logging
```

See [review verification](../verification/2026-12-28-security-review-followup.md) for results and the Docker runtime limitation.

The logging fixture also accepts `NGINX_CONFIG=/absolute/path/to/autotable-Go/deploy/staging/edge.conf.template` to exercise the outer edge policy on its owned HTTP listener. This is a log-privacy check, not a TLS/certificate test.
