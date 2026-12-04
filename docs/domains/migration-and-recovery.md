# Native project domains: migration and recovery

This is an operator workflow for one shared Vercel deployment target. Normal project owners use Tenant Panel → Domains: add the exact hostname, install the displayed DNS records, and wait for automatic initial verification. They do not create a `domains` container or provider workflows.

Native management and website routing are disabled by default. The local tests use isolated MongoDB and fake provider/DNS implementations. They do not approve a production migration, retire a real credential, change DNS, or enable a deployment.

## Authority and prerequisites

An immutable binding connects a logical deployment target to its Vercel project/account and platform bases. Rotating the secret value/reference preserves this binding. Changing the Vercel project/account or platform bases under the same target ID is rejected. A physical Vercel project cannot be registered under a second authority ID.

Authority moves forward through `staged → draining → fenced → native`. Admission closes before credential retirement/drain processing. A failed retirement leaves the target draining, with both native writes and the retired legacy sources blocked. There is no rollback command which reopens legacy provider writers.

Before staging, deploy the fence-capable backend and workers everywhere, including cron/outbox workers. Configure the native target and tenant-bound runtime credentials as described in [runtime integration](runtime-integration.md). The website continues using its legacy read path until cutover. Native mutation workers do not operate on staged imports. Existing active provider attachments are never detached/re-attached merely to import them.

Inventory all legacy domain infrastructure for the target's tenants, including renamed containers, provider credential IDs, copied API steps, pending/processing/retried workflow jobs, and inline provider tokens. Preflight rejects omitted related provider sources. Separate unrelated workloads and credentials first. Business schemas named `domains` remain ordinary business schemas unless their exact stable container/project IDs are explicitly retired.

Native provider credentials must remain server-only and outside all dynamic-workflow credential grants. Retire the old platform token upstream: database revocation alone cannot invalidate copied inline secrets or already-dispatched provider requests. Any remaining unrelated credentials must lack authority over the protected target. Record provider confirmation of revocation/rotation and evidence that old processes and previously dispatched operations have drained. If terminal outcomes are unknown, retain quarantine and do not cut over.

Legacy domain HTTP admission checks both persisted source/credential IDs and the actual Vercel project-domain request. Copying raw API headers into another workflow does not bypass a protected target. Unbound provider-domain mutations with ambiguous project aliases/account scope are rejected once a Vercel domain authority exists; use explicit stable project IDs for unrelated Vercel domain workloads. Other provider targets and unrelated business data are unaffected.

## CLI and manifest

Build `go build -o /tmp/autotable-domains ./cmd/autotable-domains`. All mutating commands default to a database read-only dry run. They contact neither the provider nor DNS in dry-run mode. `--apply`, an operator identity, and an audit reason are required to execute an action. Use an explicitly chosen URI environment variable and database; the CLI never infers the application database. Do not place secrets in a manifest/report/evidence file.

Example manifest (replace every ID and host with the reviewed deployment inventory):

```json
{
  "operator": "operator@example.com",
  "reason": "Move project domains to native management",
  "target": {
    "id": "website",
    "provider": "vercel",
    "projectId": "prj_REVIEWED_STABLE_ID",
    "teamId": "team_REVIEWED_STABLE_ID",
    "tokenEnv": "NATIVE_VERCEL_TOKEN",
    "tenantIds": ["111111111111111111111111"],
    "baseDomains": ["sites.example.com"]
  },
  "sources": [{
    "tenantId": "111111111111111111111111",
    "projectId": "222222222222222222222222",
    "schemaId": "333333333333333333333333",
    "schemaNames": ["domains"]
  }],
  "credentialIds": ["444444444444444444444444"]
}
```

`schemaNames` may include historical names for snapshots captured before stable container IDs were added. New snapshots persist their stable source ID. The source scope is explicit: a row's `projectKey`, when present, must match that source project's current slug. Duplicate/malformed/reserved hostnames and competing primary intent block staging. Global unscoped legacy infrastructure requires explicit conversion/inventory before this project-scoped migration can proceed.

An empty `sources`/`credentialIds` manifest initializes a new deployment through the same review/fence/reconcile/cutover sequence. It cannot bypass preflight inventory when related legacy infrastructure exists.

## Stage and prove ownership

```sh
/tmp/autotable-domains preflight --uri-env DOMAINS_OPERATOR_MONGO_URI --database REVIEWED_DB --manifest domains-input.json > domains-report.json
/tmp/autotable-domains stage --uri-env DOMAINS_OPERATOR_MONGO_URI --database REVIEWED_DB --target-id website --report domains-report.json
```

Review the report and resolve every conflict. Stage with the same arguments plus `--apply --operator operator@example.com --reason 'Stage reviewed domains'`. The complete report is compared with a fresh canonical report, and current source rows are reread inside the staging transaction; caller-edited rows or copied hashes cannot change the staged inventory. Current allowances and the 10,000-held-domain project ceiling are checked again. Operator JSON input is bounded to 16 MiB. Repeated staging is idempotent; it cannot replace an existing target/retirement inventory. If the initial source inventory needs changing, resolve that before advancing authority.

`status --uri-env DOMAINS_OPERATOR_MONGO_URI --database REVIEWED_DB --target-id website` shows the staged claim-specific TXT challenges, readiness, authority and unsettled operation IDs. Results are paginated: `--page 1 --limit 100` (maximum 500 per page); inspect totals and `hasMore` for domains/native/legacy operations and continue pages until complete. `--include-history` explicitly includes terminal operation history. Global legacy outbox fencing streams bounded batches across the complete inventory before advancing authority. Install each fresh `_autotable-verification.<hostname>` TXT value. Old provider verification, an old TXT nonce, or a hostname pointing at the deployment does not prove native ownership.

Run `reconcile` with the common database/target flags and `--apply --operator … --reason …`. In staged mode this only observes DNS/provider state and saves inactive readiness; it cannot attach, verify, detach or activate provider infrastructure. Native ownership, provider ownership, DNS, TLS and routing must each be ready. TLS requires matching unexpired certificate evidence; confirm the deployment credential can observe automatically issued certificates as described in [the adapter contract](provider-contract.md).

Unproven staged challenges use the deployment reservation deadline, with a default of 72 hours. Expiry never detaches imported live infrastructure. `renew-challenge` requires exact `--tenant-id`, `--project-id`, `--domain-id`, `--apply`, operator and reason, and issues a different nonce/generation without changing hosting. Reinstall that new proof and reconcile again.

## Fence, retire credentials, drain, then reconcile again

Obtain a fresh `impact` report for the exact target. It includes every grant and copied workflow usage of each provider credential; secret values never appear. The reviewed impact hash is invalidated by changed grants, secret material or workload usage, while routine last-used timestamps do not invalidate it.

Prepare reviewed retirement evidence:

```json
{
  "operator": "operator@example.com",
  "reason": "Retire legacy domain authority",
  "impactHash": "HASH_FROM_CURRENT_IMPACT_REPORT",
  "providerRevocationReference": "provider-confirmation-or-change-record-for-upstream-token-retirement",
  "deploymentDrainReference": "evidence-all-old-workers-and-pre-instrumentation-dispatched-requests-are-terminal",
  "otherWorkloadsSeparated": true
}
```

`fence --evidence retirement.json` first previews status. Applying it closes admission, revokes the inventoried database credentials, removes all their grants, and retires affected queued jobs. Grant creation contends with retirement and cannot reopen a retired credential. A changed impact report fails closed. Repeating fencing advances the authority generation and invalidates earlier reconciliation.

Never treat a worker deployment, credential revocation, a 404 response, elapsed time, an expired lease, retry exhaustion, or a later successful retry as proof that an older dispatched mutation cannot still execute. The drain inventory includes copied provider jobs and completed jobs with earlier failed attempts. Uncertain attempts remain in the durable legacy-operation ledger; affected imports stay quarantined. Historical jobs that expired before instrumentation require independent terminal-operation evidence in the deployment-drain record. If that evidence cannot be established, keep the target fenced.

After all older mutations settle, run a fresh `reconcile --apply` in fenced mode. This rereads source intent and DNS/provider state after drain. Earlier staged readiness cannot authorize cutover. A legacy detach which finishes during drain therefore blocks activation even if the domain previously looked ready.

`reconcile --repair --apply` is an explicit operator repair. It may restore attachment/provider verification only after old mutations are terminal and the current source still requests that hostname with valid native ownership proof. Every mutation uses the durable native dispatch ledger, authority generation/run ID, target binding and normal ambiguity handling. Unexpected/ambiguous responses quarantine the claim; do not retry the opposite mutation blindly. No repair occurs when a source is absent, changed to another hostname/project, or removing.

If a legacy source was intentionally removed, keep its evidence. Once the source is absent/removing, all older operations are terminal, and a current provider inspection confirms the attachment is absent, `exclude-import` with the exact tenant/project/domain IDs and explicit apply records a reviewed exclusion and releases that staged hold. It never detaches an existing attachment. The legacy evidence is retained and included in the final source hash.

Each reconciliation invalidates previous cutover evidence before its first external read. A run ID prevents concurrent or stale runs from publishing observations over a newer run. Final evidence binds the fenced authority generation, source snapshot and exact native claim versions. It expires after five minutes; rerun reconciliation if review takes longer. `--timeout` can raise the bounded command deadline, up to 30 minutes, for larger inventories.

## Cut over and verify

Apply `cutover` with the common explicit flags, operator and reason. In one transaction it checks retirement/drain evidence, no outstanding native or legacy mutations, current source intent, fresh readiness, exact claim versions, active destinations and primary intent. It then enables native routing/management and makes verified imports ordinary owned native claims. Migration IDs remain as audit history.

Build/deploy the website with native routing enabled and the trusted server-only runtime/context configuration. Run the production-build/cache-revocation and load acceptance gates before directing production traffic through the new path. Separately prove the actual CDN/deployment invokes the live gate before cached customer HTML/RSC. Native aliases, primary canonical host, public data caching and static/image asset controls must pass.

Keep the retired legacy containers read-only for evidence. Template creation excludes their exact infrastructure IDs and provider-credential requirements, and copies no native claims, primary pointers or jobs. Legitimate business `domains` collections remain clonable.

After cutover, keep the native live gate enabled during rollback/redeployments. Disabling backend creation may leave durable cleanup queued, but must not restore legacy website reads or legacy provider writers. If native dependencies are unavailable, fail closed with the native unavailable response until repaired. A frontend artifact/config rollback to cached legacy routing is not a supported rollback.

## Recover an abandoned unverified reservation

Use `recovery-challenge --tenant-id … --project-id … --hostname … --apply --operator … --reason …` for the active destination project. Recovery can preempt only an expired, unverified native reservation. Active, proven, quarantined and staged/imported claims are protected; active ownership disputes require operational resolution. No tenant HTTP takeover endpoint exists.

Install the returned fresh TXT proof and apply `recover --recovery-id …` with the exact target and operator/reason. Old TXT values fail. The command first queues ordinary settled cleanup and returns `cleanup_pending` without disclosing another project's identity. It never releases a hold while older mutations are uncertain. After cleanup, retry the same recovery ID: normal reservation/allowance/rate-limit rules create a fresh destination-bound claim and queue its automatic checks. The worker checks the new nonce again. Recovery proofs expire after one hour.

## Resolve quarantine with exact terminal evidence

Inspect `status` and obtain authoritative terminal outcomes for every older attempt. Evidence must identify exact operation IDs, their reported generation/kind and whether each was applied, not applied or cancelled. For native operations also identify the exact domain ID. A snapshot or timeout alone is not terminal evidence.

```json
{
  "operator": "operator@example.com",
  "reason": "Provider confirmed the exact lost attempt is terminal",
  "kind": "provider-terminal",
  "reference": "provider-case-and-exact-attempt-evidence",
  "legacy": false,
  "domainId": "555555555555555555555555",
  "operations": [{
    "id": "666666666666666666666666",
    "generation": 2,
    "kind": "detach",
    "outcome": "applied"
  }]
}
```

Apply `resolve-terminal --evidence terminal.json` for the exact target. Wrong target/domain/generation/kind evidence is rejected. Partial settlement leaves other older operations blocking recovery; settlement alone never activates a domain or transfers ownership. For legacy rows use `legacy: true` and the exact kind/generation reported by status.

For staged imports, reconcile again after all old attempts are terminal. For native claims, apply `resume` with the exact tenant/project/domain IDs. It advances the claim generation and queues ordinary provider reconciliation or removal; expired unverified claims resume cleanup. Known provenance and settled dispatches are still required before reattachment/detachment. If no terminal contract can be established, retain the unique claim in quarantine indefinitely and continue provider-assisted support.

## Retry known failed cleanup after project deletion

After repairing credentials/provider configuration, `resume` can requeue a native `removing` claim with a settled failed operation even if its project has been deleted. Supply the exact target, tenant, project and domain IDs, `--apply`, operator and reason. The command atomically audits and queues the retry; all native and legacy attempts must be terminal. It never assumes an unresolved attempt is safe. Removal limits count actual provider inspections after acquiring a provider slot, so waiting for global capacity does not exhaust the cleanup budget.
