# Workspace plan limits

Each workspace (tenant) has a plan. A workspace without one is treated as Starter.

| Feature | Starter | Pro | Corporate | Enterprise |
| --- | --- | --- | --- | --- |
| Basic (OIDC) SSO | Yes | Yes | Yes | Yes |
| Two-factor authentication | No | Yes | Yes | Yes |
| Record change history and audit logs | No | 30 days | 60 days | 180 days |

The limits are defined in `models/plan.go`. SAML is not built yet, so it has no limit.
Audit events are still stored for 180 days on every plan. The plan only decides how much
history is shown, so an upgrade reveals older events immediately. Enterprise cannot go past
180 days without a retention change.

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
