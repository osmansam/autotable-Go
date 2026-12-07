# Native project domains: release evidence and rollout gate

Native authority remains disabled by default. Passing local correctness tests does not authorize production cutover. Every unchecked deployment gate below must be resolved before enabling it.

## Reproduce local evidence

From the backend feature worktree, with the website sibling available:

```sh
go test ./...
bash scripts/test-project-domains-mongo-integration.sh
bash scripts/run-project-domain-acceptance.sh
python3 scripts/benchmark-legacy-domain-baseline.py
DOMAIN_BASELINE_REF=c32e4aa DOMAIN_BASELINE_LABEL="feature-off shared dynamic shell" python3 scripts/benchmark-legacy-domain-baseline.py
```

The acceptance launcher proves ownership of a new loopback MongoDB replica set, creates a random test database and test-only Go server, builds the actual Next production runtime with native mode enabled, and owns every server it terminates. Its provider and DNS implementations are local fakes. The 200-project fixture explicitly uses a 1,000-domain tenant allowance; production defaults remain unchanged. Fixture controls require a generated secret and bind only to loopback. Temporary secret files stay in a private artifact directory and must never be committed or shared.

Acceptance writes `acceptance.json`, `mongo-outage.json`, and `benchmark.json`, plus build/server/test logs. Benchmark data contains versions, topology, request counts/rate/duration, cold/warm/platform/asset/burst distributions, errors, lookup counts, data-read counts and database-query counts. Each HTTP workload records both headers-received latency (the TTFB proxy) and complete-response latency. Healthy acceptance requires successful cold, warm, platform, asset, burst and resolver controls; fast errors can never improve a passing score. A load exit code of **2 means a release-blocking latency miss**; it is not PASS. Shortened runs through `DOMAIN_LOAD_SECONDS` / `DOMAIN_LOAD_RATE` are smoke tests, not the five-minute release workload. Both HTTP origins must be explicit `127.0.0.1` ports. No production endpoints, DNS changes, hosting attachments or credentials are used.

The legacy comparison archives exact website commit `97685f34c07d7f585ea643ae9bbb80ee92ee61d9` into a separate scratch directory and runs its real production ISR build with a local legacy workflow/domain fixture. It excludes unrelated initial dirty edits. Its 200-project cold sample and 50 rps/60-second warm sample must be reported with those durations, separately from the native five-minute workload. Do not compare the legacy cached-HTML number to native resolver latency as if they measured the same operation.

## Current evidence

- Actual native production acceptance: 49 checks passed in the final clean committed archive. Includes one resolver call across HTML/metadata, warm RSC, stable-ID content cache reuse, forged forwarding/context headers, direct internal delivery denial, JS/CSS/fonts/images without lookups, ACME miss isolation, project/tenant deactivation, unknown 404 versus API failure/deadline 503, current slugs, every non-admin role, automatic DNS/TLS activation, primary redirect and immediate removal rejection.
- Actual single-node MongoDB suspension: HTML returns no-store 503 in approximately 807 ms while the font asset remains 200. Recovery is checked after resuming the owned process.
- Complete backend and replica-set suites cover late detach/reclaim quarantine, global uniqueness, cross-project quota races, durable operation settlement, copied legacy mutations, template isolation and support/migration evidence fencing.
- Initial real resolver sample with MongoDB 5.0.27 default journal interval: 50 requests; p50 **433 ms**, p95 **451 ms**, p99 **499 ms**. **This fails the proposed p95 ≤50 ms / p99 ≤100 ms resolver budget.** Four sequential primary linearizable reads account for most latency. No positive routing cache was added and reads were not weakened to meet the target.
- [Five-minute native artifact](evidence/2026-11-27-native-benchmark.json): 15,000 page requests at 50 rps across 200 projects, zero errors, 16,500/16,500 expected lookups including 1,500 direct API samples. Warm page p50/p95/p99: **412/465/474 ms**; resolver **393/444/452 ms**. The 83,399 monitored database reads include 82,500 resolver reads (five each) and 899 published-data scope reads on cache misses. A 100-request burst had no errors and p95 755 ms. **The resolver release budget fails.** The [exact pre-feature legacy comparison](evidence/2026-11-27-legacy-benchmark.json) had zero errors: 200 cold requests p95 **17.2 ms**; 3,000 warm requests at50rps/60s p95 **5.27 ms**. Native warm full-response p95 is about **459.5 ms higher** on these local fixtures; ISR and dynamic-shell costs differ. These are total response times, not independently instrumented first-byte measurements.
- [Final production acceptance](evidence/2026-11-27-final-production-acceptance.json) and [final real Mongo outage](evidence/2026-11-27-final-mongo-outage.json) retain individual check results.

The resolver deliberately requires current primary reads to reject previously completed revocations, including after a primary change. MongoDB documents both the extra cost of linearizable reads and that they cannot be used in causally consistent sessions; a proposed causal-session shortcut was rejected. See [MongoDB linearizable read concern](https://www.mongodb.com/docs/manual/reference/read-concern-linearizable/). A safe implementation or deployment improvement must be measured against the same revocation and outage checks; a positive hostname mapping TTL is not a remedy.

The native delivery route now has an explicit dynamic shell. Its `generateStaticParams` and `revalidate` shell exports were removed after actual Next 15.5.12 requests exposed static-to-dynamic failures. Both feature modes pay shell rendering cost; explicit project-scoped published-data caching remains. Next control signals are propagated, not caught as lookup failures. See [Next dynamic server errors](https://nextjs.org/docs/messages/dynamic-server-error).

## Deployment gates

- [ ] Resolve the measured resolver latency miss; run the full same-region workload with production-equivalent replica-set size, journaling, network RTT and concurrent traffic. Retain p95/p99, errors and query counts. Any remaining miss blocks native rollout.
- [ ] Repeat cold/warm HTML, RSC, metadata, project APIs and canonical/alias revocation checks on the actual deployment/CDN. Prove every tenant-sensitive request invokes the live gate even when content is warm. A CDN overriding no-store or bypassing middleware blocks rollout.
- [ ] Prove static JS/CSS/fonts and approved image requests have zero domain-resolver calls on that topology, including during backend outages.
- [ ] Confirm runtime bearer credentials are bound to the intended stable tenant/target and remain server-only. Set a separate context signing key. Build with native mode; do not reuse legacy ISR build artifacts by changing runtime environment alone.
- [ ] Confirm the fixed Vercel project/account mapping and actual issued certificate visibility with the deployment credential. A certificate eligibility flag or missing/incomplete certificate observation cannot activate a domain.
- [ ] Review operational quotas, nonrenewable reservation lifetime, automatic-check budget, Retry-After handling and provider concurrency for this deployment. Billing integration is intentionally separate.
- [ ] Deploy fence-aware backend, workers, cron and outbox consumers everywhere before migration. Inventory and retire copied inline tokens and provider grants upstream; unknown old operations remain quarantined.
- [ ] Follow [migration and recovery](migration-and-recovery.md): reviewed preflight → stage → fresh claim DNS proof → fence/retire/drain → final reconciliation → cutover. Final evidence expires after five minutes and a newer reconcile invalidates it immediately. No competing legacy writer may be re-enabled on rollback.
- [x] Completed one fresh whole-change review and the single tested fix pass for all Important findings, including the two regraded operational/UI issues. See [review and dispositions](whole-change-review.md). The separate performance and deployment gates remain unchecked.

## Observe and recover

Prometheus domain metrics have bounded labels only: `domain_resolver_duration_seconds`, `domain_resolver_queries`, `domain_provider_duration_seconds`, `domain_jobs_total`, `domain_job_due_delay_seconds` and `domain_verifications_total`. Raw hostnames, tenant/project IDs, tokens and provider response bodies are not metric labels. Provider outcomes distinguish known retry/permanent failure from ambiguous mutations; job outcomes expose quarantine. Durable per-operation evidence and domain events remain in MongoDB after project deletion.

Monitor resolver unavailable/error rates and latency, due-job lag, pending verification age, known retries and quarantine events. Alert thresholds are deployment-specific. A quarantine is an operator workflow: an absent provider attachment, expired lease or old DNS observation alone never releases a hostname. Record authoritative terminal evidence for each exact operation before resuming normal lifecycle work. Periodic revalidation of already-active domains remains deferred; initial verification is automatic and durable.

## Final review verification

The final committed website tree passes 3,309 tests in 393 files. The working website checkout includes separate in-progress editor additions with two editor-panel expectation failures; these edits remain untouched. The complete panel suite passes 1,142 tests in 194 files, build and lint ratchet pass. Complete Go and owned-replica-set suites pass. Website type checking and lint pass (existing warning baseline retained). Benchmark timing tests include a real delayed-body response and a fast-error workload that must fail health acceptance.

## Final five-minute measurements

[Final native artifact](evidence/2026-11-27-final-native-benchmark.json): **healthy=true**, 15,000/15,000 pages at 50 rps across 200 projects, plus 1,500 successful direct resolver calls. Exactly 16,500/16,500 expected lookups; 83,419 database reads = 82,500 resolver reads + 919 published-data scope reads. All 200 cold, 10 platform, 100 asset and 100 burst controls succeeded.

| Operation | Full response p50 / p95 / p99 (ms) | Headers received p50 / p95 / p99 (ms) |
| --- | --- | --- |
| Native warm page | 411.4 / 464.3 / 472.8 | 409.3 / 461.8 / 470.6 |
| Native resolver | 391.6 / 444.8 / 451.4 | 391.5 / 444.8 / 451.4 |
| Native cold page | 445.2 / 458.2 / 466.8 | 443.9 / 456.5 / 465.1 |
| 100-request burst | 654.4 / 681.6 / 682.5 | 628.3 / 665.2 / 665.5 |

**The resolver budget still FAILS** (p95 target 50 ms; p99 target 100 ms). Exit 2 deliberately preserves this result as a release blocker. Healthy controls do not waive it. No positive mapping cache or weaker read concern was introduced. Independently measured headers-received latency is the HTTP TTFB proxy; complete response latency includes body consumption.

The fresh [exact legacy baseline](evidence/2026-11-27-final-legacy-benchmark.json) and [current feature-off baseline](evidence/2026-11-27-final-feature-off-benchmark.json) each use 200 cold projects plus 3,000 warm requests at 50 rps for 60 seconds, with zero errors. Their durations are shorter than native's five-minute sample.

| Warm page mode | Full response p50 / p95 / p99 (ms) | Headers received p50 / p95 / p99 (ms) |
| --- | --- | --- |
| Exact pre-feature legacy ISR | 7.6 / 8.6 / 23.7 | 7.6 / 8.6 / 23.7 |
| Current feature-off dynamic shell | 8.9 / 12.2 / 63.5 | 8.5 / 11.3 / 61.2 |
| Current native dynamic shell | 411.4 / 464.3 / 472.8 | 409.3 / 461.8 / 470.6 |

The observed native warm headers-received p95 is about 453.2 ms above the exact legacy baseline and 450.5 ms above feature-off. Feature-off's observed p95 is about 2.8 ms above legacy for headers and 3.6 ms for the complete response. These local fixture comparisons do not establish production CDN performance. Both modes retain the shared dynamic shell, so its nonzero feature-off cost is disclosed independently of native resolver cost.
