# Enterprise security rollout

The user requested implementation after reviewing the phased recommendation. Work starts with opt-in MFA for management accounts and a read-only record-history view, retaining separate management/application identity domains. This is a local implementation, not a deployment or compliance attestation.

## First release

- Authenticator-app TOTP using an established library, encrypted enrollment secrets, ten one-time recovery codes, password reauthentication for enrollment/disable/recovery regeneration, bounded attempts, enrollment expiry, and atomic replay protection.
- MFA state has a monotonically increasing version. Management sessions retain their authentication evidence and version; access, refresh, tenant/project switching, and invitation session issuance must not upgrade evidence implicitly. Enrollment, disable, and recovery regeneration invalidate older sessions. The current tenant browser receives a replacement session using the mutation's verified generation, keeping recovery codes visible during background access checks. Application sessions remain separate.
- Panel tenant-account security page with local QR rendering, recovery-code display, and MFA-aware password login. Project users switch back to the tenant workspace before managing account factors. Secrets/codes stay in component memory and no-store responses.
- Project-management record history with existing audit-read authorization, bounded pagination, stable ordering, per-record bulk-event extraction, and recursive secret redaction. It is a read-only history of retained audit events, not complete historical reconstruction or restore.

## Implementation sequence and verification

1. Add and test MFA cryptographic helpers, persistent state, compare-and-set updates, enrollment/verification services, and independent account throttling.
2. Integrate evidence into signed management tokens and server-side sessions; test stale evidence on access/refresh and alternative session issuance.
3. Add authenticated MFA routes and MFA-aware password login; test route contracts and error/cookie behavior.
4. Add and test scoped record-history retrieval and response projection, including bulk isolation and secret redaction.
5. Add panel enrollment/login/history views and navigation; test errors, accessibility, recovery handling, and request boundaries.
6. Run Go and panel suites, compile/build checks, and available isolated Mongo integration tests. Preserve unrelated uncommitted work.

## Deployment prerequisites

Management MFA routes use the existing strict management boundary with tenant scope. The account being changed is always the authenticated principal, never a client-supplied user ID.

| Method | Route relative to `/api/v1` | Input / result |
| --- | --- | --- |
| GET | `/tenant/auth/mfa` | Availability, enabled state, remaining recovery-code count |
| POST | `/tenant/auth/mfa/enroll` | Password; returns expiring QR/manual setup data |
| POST | `/tenant/auth/mfa/confirm` | Enrollment ID and OTP; returns recovery codes once |
| POST | `/tenant/auth/mfa/disable` | Password and authenticator/recovery code |
| POST | `/tenant/auth/mfa/recovery-codes` | Password and authenticator/recovery code; replaces codes |
| GET | `/:tenantSlug/:projectSlug/admin/audit-logs/records/:schemaName/:documentId` | Audit-read permission; `page=1&limit=20`, maximum limit 100 |

Password login and invitation reauthentication accept an optional `mfaCode`. A valid password with a missing required factor returns HTTP 401 and `data.code=mfa_required`, without issuing session cookies. Invalid/reused codes return `mfa_invalid_code`; per-account throttling returns HTTP 429 and `mfa_rate_limited`. Factor changes return `signInRequired=false` when a replacement tenant-browser session was successfully created; failure to create that session does not discard the one-time recovery-code response.

Configure MANAGEMENT_MFA_ENCRYPTION_KEY as an independent base64-encoded 32-byte random key, shared across API replicas and stored in the deployment secret manager. Missing configuration disables enrollment and fails closed for authenticator verification. Independently hashed one-time recovery codes remain usable for enrolled accounts. Back up the key securely; replacing it requires a migration/recovery procedure, not an in-place environment edit. Confirm HTTPS/cookie/origin settings and local/staging MFA journeys before enabling for customers.

Existing audit retention is 180 days in production configuration. Older events may already be absent. History does not certify coverage of every mutation source. Audit snapshots and backups need an agreed privacy/retention policy before regulated use.

Update events require both captured snapshots before showing a field comparison. A missing snapshot is reported as unavailable rather than treating unknown old values as absent fields. Common credential fields are recursively omitted; custom sensitive fields need explicit data classification before regulated use.

## Follow-on releases

- Passkeys, administrative recovery policy, and a dedicated durable security-event evidence stream. Optional tenant MFA enforcement is implemented locally below.
- Tenant SAML/OIDC through a selected established identity broker; provider selection, credentials, domains, provisioning, billing and deployment remain open. Advanced SSO and SCIM follow actual customer requirements.
- GDPR data inventory and privacy workflows across dynamic records/uploads/caches/backups, processor agreements, subprocessors, and rights-request operations.
- SOC 2 control ownership, evidence collection, independent CPA examination, and restricted report distribution after issuance.
- Separately scoped HIPAA/BAA and GovCloud initiatives based on customer and deployment requirements. No badges or certification claims are enabled by this code.

## Local verification — 2026-12-28

- `go test -race ./...`: passed on the final backend sources. Tests requiring disposable loopback Redis/HTTP listeners were run outside the restrictive listener sandbox.
- `make lint`: passed; module tidy, vet and Staticcheck report no new findings against the existing reviewed baseline.
- Disposable MongoDB replica-set tests for MFA, history and collaboration: passed, including concurrent recovery-code consumption, access/refresh invalidation, replacement browser sessions, scoped history pagination, and MFA-bound invitation proofs. The runner verified process ownership and removed its disposable database/process afterward.
- Panel `yarn test --maxWorkers=2 --minWorkers=1`: 212 test files / 1,344 tests passed, with no type errors.
- Panel `yarn build`: passed. The existing bundle-size warning remains.
- Panel lint baseline comparison for all 17 changed source/test files: zero blockers and zero regressions. The standard whole-checkout `yarn lint` remains red on unrelated existing nested `.claude/worktrees`, demo scripts and generated modernization hooks. No baseline was relaxed or rewritten.
- Backend and panel `git diff --check`: passed. Existing unrelated uncommitted work was preserved. No real deployment keys were generated/applied, no customers were enrolled, and nothing was deployed.

## Review follow-up — 2026-12-28

MFA mutations now return an internal `MFAMutationResult` containing the exact evidence committed by their CAS loop. Confirmation, disable and recovery-code replacement pass that evidence directly to browser-session renewal. They never guess the version from the controller's earlier read. The disposable Mongo regression interleaves a second device's recovery-code replacement after the controller's account read; both disable and regeneration retain a valid version-3 browser session after the version-1 read and intervening version-2 commit.

History redaction now also handles common plural and compound credential aliases, including `secretKey`, `secret_key`, `tokens`, `secrets`, `apiKeys`, `passwd`, `pwd`, `authorizationHeader`, `sessionId`, signing keys and encryption keys. Nested objects and objects in arrays use the same projection. Ordinary fields such as `tokenCount`, `publicKey`, `secretary` and `sessionDuration` remain visible. This remains a known-name credential filter; it does not replace explicit classification of custom sensitive fields.

The panel trims pasted login codes, places the invitation factor before the submit button and focuses it after an MFA challenge, and explicitly prompts for sign-in on an expired management session without replaying factor mutations. A failed tenant-workspace switch returns false and cannot trigger the follow-up security-page navigation. Already-enabled factors have a specific error message. Server-side management evidence must match the account's enabled state as well as its version.

The subsequent Axios-specific follow-up centralizes MFA-mutation 401 classification as `ERR_MANAGEMENT_SESSION_EXPIRED`. It preserves original response/config metadata, leaves `mfa_*` business errors unchanged, and shares error policy with the panel through a dependency-free utility. It does not automatically refresh, replay a factor mutation or log out the browser. Trailing-slash/query variants of cookie-replacing MFA routes are included in logout ordering.

Axios follow-up verification: all 213 panel test files / 1,368 tests and the production build passed. The 84 targeted authentication/security tests passed; the five changed transport/error-policy source/test files have zero lint blockers or regressions against the existing baseline. Backend committed-evidence, redaction-alias and session-evidence regressions were rerun with race detection and passed. Both working trees pass `git diff --check`; changes remain local.

Verification after these fixes: full Go race suite and `make lint` passed; disposable MFA/history/collaboration Mongo tests passed, including the new concurrent-generation cases; all 213 panel test files / 1,358 tests passed; the production panel build passed. A lint-baseline comparison across all 20 security-related panel source/test files found zero blockers and zero regressions. This means no new lint debt against the existing baseline, not zero legacy lint findings. The unchanged whole-checkout lint limitations above still apply. Both repositories pass `git diff --check`; no deployment or real-account changes were performed.

## Optional tenant SSO pilot — 2026-12-28

The next engineering phase is implemented locally as an optional OIDC connection with explicit self-account linking, local MFA, one-time browser-bound flows and tenant-bound/revocable session evidence. See [tenant-sso.md](tenant-sso.md) for configuration, API contracts, verification and activation prerequisites. No provider or hosted staging environment exists yet, so SSO remains disabled by default. Native SAML requires the later broker/provider integration; advanced SSO and compliance work are not marked complete.

The SSO review follow-up fixes dropped principal evidence in tenant session discovery and invitation account resolution, decouples SSO from the workflow allowlist, and adds unlink/callback cookie cleanup. New regressions cover the HTTP consumers and a panel route transition against the real disposable API, including its session endpoint. See the review section in `tenant-sso.md` for the test command and remaining hosted-browser validation limits.


## Optional tenant MFA policy — 2026-12-28

Workspace owners/admins can now opt into requiring MFA for owners/admins or all management members, with policy off by default. Unenrolled members retain limited account access to finish setup, while live authorization blocks business/project access. Changes require fresh password plus local MFA and commit atomically with a secret-free, versioned policy history event. The panel includes policy controls, history, restricted enrollment guidance and safe project-to-tenant restoration. See [tenant-mfa-policy.md](tenant-mfa-policy.md) and its linked verification report. This is policy-change history, not a general compliance evidence system; no tenant was opted in and nothing was deployed.


## Docker validation — 2026-12-29

Production API/panel/collector/edge images were built and tested locally. Container execution reproduced and fixed the panel build heap limit, staging ingress reachability and vulnerable runtime OS package revisions. The final four-image OS gates and four real HTTPS container journeys pass. See [the Docker verification report](../verification/2026-12-29-container-security-pilot.md) for exact images, checks, isolation boundaries and hosted-staging work still outstanding. No real tenant was enrolled and nothing was deployed.
