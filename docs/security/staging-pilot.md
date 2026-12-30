# Staging and HTTPS security pilot

This change prepares a staging bundle and a local browser pilot. It does not create a hosting account, publish DNS, dispatch a workflow, or deploy services. No production .env is read or modified. Keep SSO disabled on hosted environments until the provider, addresses, TLS and operational recovery have been reviewed.

## Prepared staging bundle

Generate a new private directory; the command refuses to overwrite an existing one:

```sh
python3 scripts/prepare-staging.py \
  --directory .staging/my-pilot \
  --hostname staging.example.test \
  --panel ../tenantPanel
```

It generates independent JWT, MFA, external-credential and Redis keys; an isolated `autotable_staging_*` database name; a production-mode API environment; a config with staging-only CORS origins and internal Redis; and a manifest recording both checkout heads and whether either working tree is dirty. Those files and keys are excluded from Git and the Docker build context. The public config file is readable by the non-root container user, inside a private host directory; environment/key files are mode 0600. SSO and invitation delivery start disabled. No real users are enrolled.

Before deployment review, replace the generated Mongo placeholders with a **separate staging replica set** (or a managed replica-set/SRV URI), supply `tls.crt` and `tls.key` for the chosen staging hostname, and decide hosting, backups, retention and provider ownership. The sample `staging.example.test` hostname does not exist publicly. Use the correct production-mode app config through `AUTOTABLE_CONFIG_FILE`; setting NODE_ENV to staging would change cookie policy and is not required.

The container bundle serves the production panel and real API behind a TLS ingress, with an internal Redis and private service network. The API alone has outbound access for its staging database/provider. It uses the panel's existing `/api/v1` proxy. Default publishing is loopback-only on 8443; actual public hosting requires an explicit binding/port decision and a valid certificate. Origin/callback URLs are for canonical HTTPS on 443, so a local preview must map that canonical origin to the loopback listener (as the browser pilot does).

Validate configuration without starting containers or printing secrets:

```sh
docker compose --env-file .staging/my-pilot/compose.env \
  -f deploy/staging/compose.yml config --quiet
```

The concrete files are reviewable before any later start/deploy action. There is no automatic workflow, merge, push or deployment in this change. Local Docker builds and runtime checks are now recorded in [the container verification report](../verification/2026-12-29-container-security-pilot.md). Hosted activation still requires its own infrastructure validation.

## Repeatable local HTTPS browser pilot

Requirements: Go from go.mod, Node/Yarn with the panel dependencies and Playwright Chromium installed, a local mongod and Mongo shell, redis-server/redis-cli, OpenSSL, and Java for the pinned Keycloak distribution. Linux users can set `MONGOD_BIN` and `MONGO_SHELL_BIN`; the macOS default uses the existing Homebrew Mongo installation. Use a supported JDK for ongoing CI. The official [Keycloak container/testing guide](https://www.keycloak.org/server/containers) and [26.8.4 release](https://www.keycloak.org/2026/12/keycloak-2684-released) document the provider used here. Development-mode Keycloak is for this disposable loopback pilot only.

```sh
# Backend checkout: caches the versioned official archive after SHA-256 checking.
bash scripts/install-pilot-keycloak.sh

# Panel checkout: starts and cleans up its own infrastructure and browser.
cd ../tenantPanel
node node_modules/@playwright/test/cli.js test \
  --config playwright.security-pilot.config.ts
```

Use `PILOT_BACKEND_DIR` and `SECURITY_PILOT_KEYCLOAK_HOME` for different checkout/distribution paths. The runner copies the pristine provider distribution, excluding any data directory, into a private temporary directory and imports a fresh realm. It creates fresh passwords, client secrets, keys, TLS material, Mongo database, Redis instance and browser context for each run. It verifies local Mongo PID/data-path ownership and Redis PID/password before using them. No global hosts file or certificate store changes are made. Cleanup stops only owned processes and drops/removes only disposable data.

The browser uses two different test sites over HTTPS: `panel.autotable.test` and `identity.autotable-idp.test`. A task-only Chromium DNS/port mapping sends them to a high loopback port, without binding privileged port 443. Chromium accepts the temporary self-signed certificate only in its isolated test context. Go verifies the certificate and issuer hostname using the explicit pilot CA.

The API runs with NODE_ENV=production, real routes/authorization/session stores, and actual Secure/HttpOnly/SameSite cookies. A build-tagged (`integration`) fixture routes the explicitly configured issuer to the loopback TLS edge. The production SSO allowlist, DNS pinning and private-network restrictions are unchanged; this fixture cannot be built into a normal production binary. Keycloak discovery, code exchange, PKCE, nonce, issuer/audience verification and JWKS signatures remain real.

The smoke journeys cover password login, MFA enrollment and recovery, explicit company identity linking, the provider login/callback, local MFA after SSO, recovery-code replay rejection, protected panel verification, refresh, project access, cross-tenant denial, unlink/sign-out, membership removal and connection disablement. Test controls exist only in the integration fixture and require a random per-run key; they are not included in the hosted staging bundle.

Artifacts are under the panel's ignored `output/playwright/security-pilot/` directory. They contain only disposable test accounts/data; the private fixture credentials are removed on shutdown. Do not use this runner with real accounts or data. Hosted TLS trust, public DNS, real provider administration and operator-owned backup/restore still need validation before a customer pilot. The exact Compose bundle now has the separate local check below.


## Tenant MFA policy extension

The same `yarn test:security-pilot` command now also exercises an opt-in MFA requirement through the owner settings UI, a separate unenrolled member's restricted setup journey, recovery-code acknowledgment, restored project access and policy-history role checks. See [tenant MFA policy verification](../verification/2026-12-28-tenant-mfa-policy.md) for the latest three-journey result. This uses disposable accounts and does not enable a policy for any real tenant.


## Repeatable Docker pilot

The panel's `yarn test:security-pilot:containers` runs the same HTTPS browser journeys through actual panel/edge images, then validates production API MFA/policy behavior and nginx proxy/log privacy. It uses only disposable keys, accounts and databases. Build instructions, image gates and cleanup boundaries are in `tenantPanel/docs/security/container-pilot.md`. The tested production API has no integration controls; a separately compiled integration fixture handles local provider routing.

The staging edge now builds the panel Dockerfile's shared `nginx-runtime` target, which installs the patched nginx core and OS packages. It also joins a separate ingress network: Docker does not publish a listener from an internal-only network. Panel, Redis and collector remain on the private network, and default external port binding remains loopback-only. This prepares a deployable configuration; no hosted stack has been started.

## Exact staging Compose check

Run from the backend checkout with a local Docker engine and Compose v2, Go, Python 3 and OpenSSL. Cache `mongo:7` locally first (`docker pull mongo:7`); the disposable database uses `--pull=never`. Building the application images can require registry/package-network access and several GB of Docker storage.

```sh
python3 scripts/test-staging-compose.py
# Optional: --panel /absolute/path/to/tenantPanel
```

This runs the single `deploy/staging/compose.yml` file without service overrides: production API, panel, TLS edge, Redis and CSP collector, with their normal entrypoints. It generates a fresh project, keys, hostname certificate and database. A separate disposable Mongo replica set joins that project's outbound network, has no published ports and keeps its data in tmpfs. Only the edge publishes an ephemeral loopback port. No existing staging directory, global DNS mapping, certificate trust store or Docker credential configuration is modified. Inherited `COMPOSE_*` and `STAGING_*` settings are discarded to keep the probe scoped to its generated project.

The check validates the rendered HTTPS listener, cookies and HSTS, CSP reporting, MFA/recovery login/refresh, project access, policy history and a real Excel import larger than 1 MiB. It checks non-root named-volume writes, authentication after an API restart, readiness during Redis outage/recovery, and a logical Mongo backup/restore followed by MFA login using the retained encryption key. It also stops the API and verifies that synthetic SSO/Google callback credentials do not appear in service logs. SSO remains disabled; provider/browser SSO has its separate pilot above.

The runner verifies service log-rotation settings and ownership, then removes its containers, networks, volumes, Mongo data and generated key/configuration directory. Images and build caches remain. A private result is written to ignored `build/staging-compose/`; failed runs can retain private service diagnostics there. If cleanup cannot be verified, the runner fails and retains its generated directory for inspection. This is a disposable recovery rehearsal, not a hosted backup service or an operator recovery commitment.

See [the exact Compose verification report](../verification/2026-12-29-exact-staging-compose.md). The first run caught a missing nginx template-output directory; the shared runtime now recreates `/etc/nginx/conf.d` after the package upgrade so the normal edge entrypoint can render its TLS server.

For the next hosted step, use [the operator handoff](hosted-staging.md) and `python3 scripts/check-staging.py --directory .staging/hosted-pilot`. That command performs read-only offline checks and leaves hosted verification pending; it does not provision infrastructure or enable SSO.

The optional `--panel-hostname` argument to `prepare-staging.py` prepares separate same-site API/panel hosts. Reproduce that configuration with `python3 scripts/test-staging-compose.py --split-hosts`; this additionally runs a real Chromium panel login against the production API, including MFA, credentialed cross-origin requests, API-only host cookies, refresh, reload and logout. It needs the panel's existing Playwright dependencies and Chromium installation. Both names use the disposable local certificate/DNS mapping; the browser accepts that certificate only in its isolated context. Hosted Cloudflare/provider behavior remains separate. See [split-host verification](../verification/2026-12-29-split-host-staging.md).


## Container review fixes — 2026-12-29

The proxy callback matcher now protects both tenant SSO and project Google OAuth callbacks. API transport bodies are capped at 25 MiB at panel and edge, with smaller route-specific limits retained by Go. The TLS edge hides upstream HSTS copies and emits one staging policy (`max-age=86400`); the standalone panel hides API-supplied copies before adding its own policy. Prepared API and Redis container logs now use the same bounded rotation settings as the other services.

The API Dockerfile uses BuildKit build/target platform arguments, and the image checker verifies ELF machine type against image metadata. Default builds follow their requested platform; `AUTOTABLE_CHECK_PLATFORM=linux/amd64` or `linux/arm64` selects an explicit check. The shared nginx runtime skips the optional IPv6 auto-edit hook that attempted package lookups during offline startup.

See [the review verification report](../verification/2026-12-29-container-review-followup.md). These software fixes do not supply a hosting account/server, public DNS/trusted TLS, real provider administration or backup/restore ownership. Hosted SSO remains disabled in the prepared configuration until those prerequisites are reviewed.
