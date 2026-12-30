# Optional tenant MFA access policy

This phase adds an opt-in management-access requirement with three modes: off (default), workspace owners/admins, or all active workspace members. Application/end-user sessions remain separate. Local roles and live account MFA state determine applicability; stale token roles do not decide policy.

An unenrolled user can still sign in to a restricted tenant account and reach their own account/security endpoints, logout and tenant switching. Business/project access is denied with `mfa_enrollment_required` until enrollment succeeds. The panel guides that user to MFA setup instead of looping through login. Existing project workspaces can return to their matching tenant workspace. Disabling a personal factor can restrict access again; it does not remove the workspace's policy or bypass it.

Changing policy requires an owner/admin tenant session, fresh password and local MFA, a matching configuration version, and a transaction-local authority check. An administrator must enroll before enabling a requirement. Missing enrollment-key configuration prevents enabling a requirement, while an enrolled administrator can use a recovery code to turn an existing requirement off. The policy change and its bounded, secret-free history entry commit in the same Mongo transaction. No endpoint deletes or edits history entries; this is not a tamper-proof external evidence archive or compliance attestation.

## Configuration and API

The panel exposes **Workspace security** at `/settings/security` to tenant owners/admins. The policy defaults to optional for every existing tenant. The `admins` mode means tenant owners/admins, not project administrators. `all` covers all active management members, including viewers, billing and audit roles. Existing enrolled accounts still have to present valid session evidence matching their current MFA generation.

| Method | Route relative to `/api/v1` | Result or input |
| --- | --- | --- |
| GET | `/tenant/auth/security-policy` | Policy/version, caller enrollment state and enrollment availability |
| PUT | `/tenant/auth/security-policy` | `mfaMode` (`off`, `admins`, `all`), `version`, fresh `password`, authenticator or recovery `code` |
| GET | `/tenant/auth/security-policy/history` | Newest 50 changes and optional opaque `nextCursor`; pass it as `cursor` for older changes |

All three endpoints require live tenant owner/admin authorization and tenant scope. They send no-store responses, including authentication failures. PUT requires fresh local MFA on every attempt; it is never automatically refreshed/replayed by Axios. Stale edits return HTTP 409 `security_policy_changed`; the panel offers a reload. A policy no-op creates no duplicate event. Invalid persisted modes fail closed for unenrolled users.

Tenant session, password login, SSO completion and tenant switching include `mfaEnrollmentRequired`. The panel clears protected cached data when that state changes, routes to account security, and restores a matching tenant context when a project session is blocked. Recovery codes remain on screen until acknowledged; the live session is checked after that acknowledgment. Role/scope and tenant identity checks remain in place during restoration.

## Storage and operations

Policy is stored in `tenants.securityPolicy`. The dedicated policy endpoints own its serialization and changes. Startup ensures the `tenant_security_events` tenant/order and unique tenant/version indexes. Policy mutation, actor/session checks and event insertion share a Mongo transaction, so a failed history insert rolls back the policy. A replica set and `MANAGEMENT_MFA_ENCRYPTION_KEY` are required for normal enrollment and policy rollout; no additional key is introduced.

History contains only actor account ID, action, old/new mode, policy version and timestamp. There are no public history mutation endpoints, passwords, factor codes or request bodies. Database administrators can still modify the underlying records; external retention, tamper evidence, administrator recovery and export operations need a separate design. Personal MFA disable remains possible and restores restricted access until enrollment is completed again.

No existing tenant is opted in automatically and nothing is deployed. See [verification](../verification/2026-12-28-tenant-mfa-policy.md) for the exercised boundaries and repeatable commands.


## Account-container review follow-up

Protected auth/role container data routes now preserve the HTTP 403 `data.code=mfa_enrollment_required` contract and `Cache-Control: no-store` for management cookies and management Bearer credentials. The conditional account boundary and strict management permission middleware share the same response helper. Live membership and policy checks remain authoritative. A disposable Mongo regression exercises the actual conditional auth/role paths and confirms that changing policy back to off restores previously permitted reads. See [review verification](../verification/2026-12-28-security-review-followup.md).
