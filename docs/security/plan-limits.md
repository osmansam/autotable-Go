# Workspace plan limits

Each workspace (tenant) has a plan. A workspace without one is treated as Starter.

| Feature | Starter | Pro | Corporate | Enterprise |
| --- | --- | --- | --- | --- |
| Basic (OIDC) SSO | Yes | Yes | Yes | Yes |
| Two-factor authentication | No | Yes | Yes | Yes |
| Record change history and audit logs | No | 30 days | 60 days | 180 days |
| Projects (measured only) | 3 | 10 | Unlimited | Unlimited |
| Builders (measured only) | 1 | 5 | 20 | Unlimited |
| Records (measured only) | 20,000 | 50,000 | 250,000 | Unlimited |
| Website AI requests per month (measured only) | 25 | 100 | 300 | Unlimited |

The limits are defined in `models/plan.go`. SAML is not built yet, so it has no limit.
Audit events are still stored for 180 days on every plan. The plan only decides how much
history is shown, so an upgrade reveals older events immediately. Enterprise cannot go past
180 days without a retention change.

## Measured limits

"Measured only" limits are shown but **do not block anything yet**. The numbers are drafts.
Tenant Panel shows them on **Plan & usage** (`GET /api/v1/tenant/plan-usage`) to owners,
administrators, billing managers and auditors.

- Projects include deactivated ones, because they keep their data and can be turned on again.
- Builders are active owners and administrators, plus active members with an administrator,
  developer or editor role in any project. Each person counts once. Viewers and support are free.
- Records exclude app users and roles. The count comes from collection metadata, so it can be
  slightly off for a short time after a crash.
- Website AI requests are counted per calendar month in UTC, starting when this version is
  released. Every accepted request counts, even if the AI service then fails. Translation is not counted.

To see who would be affected if limits started blocking (reads only):

```sh
go run ./cmd/autotable-plan --uri "$MONGO_URI" --database <name> --usage
```

`FULL` means the next item would be refused; `OVER` means the workspace is already past the limit.

## Changing a plan

There is no billing connection and no API for changing a plan. An operator runs:

```sh
go run ./cmd/autotable-plan --uri "$MONGO_URI" --database <name>                                      # list all
go run ./cmd/autotable-plan --uri "$MONGO_URI" --database <name> --tenant <slug>                      # show
go run ./cmd/autotable-plan --uri "$MONGO_URI" --database <name> --tenant <slug> --plan pro           # preview
go run ./cmd/autotable-plan --uri "$MONGO_URI" --database <name> --tenant <slug> --plan pro --apply   # save
```

Changes apply to the next request; no restart is needed.

## After a downgrade to Starter

- People already using two-factor authentication keep it. They can replace codes or disable it.
- An existing workspace requirement stays active, and members can still enroll to satisfy it.
  Owners can turn the requirement off but cannot turn it on or change it.
- Record history is hidden, not deleted.

Refused requests return HTTP 403 with `data.code=plan_upgrade_required`.

The general audit-log list (`/admin/audit-logs/` and the application's own `/audit-logs`)
follows the same limits, for all events including sign-ins. A date filter cannot reach past them.
`/audit-logs/config` returns `includedInPlan`, which `react-template` uses to hide its Audit Logs
page on Starter.

## Before releasing

Every existing workspace counts as Starter until its plan is set, so its apps would lose the
Audit Logs page. Set existing customers' plans before deploying this version. The current live
version ignores the plan, so setting it early is safe.
