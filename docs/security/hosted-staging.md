# Hosted staging handoff

The exact five-service bundle has passed [local verification](../verification/2026-12-29-exact-staging-compose.md). This runbook covers the next step: a separate hosted staging environment with SSO initially disabled. No server, public DNS record, managed database or deployment is created by these instructions or by the preflight command.

## Information still needed

Record these decisions in the operator's private handoff. Do not put credentials, signing keys or connection strings in a Git document, ticket or chat.

| Decision | Current state | Required input |
| --- | --- | --- |
| Hosting | Existing SSH alias `autotable` reaches the supplied x86_64 origin; production services also run there | Separate staging directory/project, capacity limits and deployment ownership |
| API address | User supplied `api-staging.autoapi.org`, a Cloudflare-proxied A record | Origin server/deployment access and ingress/firewall plan |
| Panel address | `panel-staging.autoapi.org`; user supplied its A-record target | Hosted panel/ingress acceptance |
| Database | Disposable local replica set tested | Separate hosted Mongo replica set, database owner and least-privilege application credentials |
| TLS | Local temporary certificate tested | Full chain, private key, renewal method and expiry-alert owner |
| Recovery | Local logical restore tested | Encrypted off-host backups, retention, restore owner, recovery targets and rehearsal date |
| Operations | Local health/log settings tested | Monitoring destination, incident owner and retention policy |
| Identity provider | Local Keycloak tested | Real provider/broker and client owner; leave SSO disabled for initial acceptance |

Existing production hosting does not establish that its account, server or database is available for this isolated environment. Confirm those choices with the owner before reusing infrastructure. Select capacity from measured build/runtime/storage needs; do not infer it from the local pilot's success.

Public read-only checks on 2026-12-29 found JSON HTTP 200 responses at `https://api-staging.autoapi.org/health` and `/ready`, and JSON 404 at `/login`. The panel's `/login` returned HTTP 403. These are reachability observations, not acceptance of this security release. Read-only SSH inspection found production AutoTable containers and an nginx route naming only `api-production.autoapi.org`, listening on port 80. The running API revision and database isolation for the staging address are not verified. No remote files or services were changed.

The bundle now supports a separate panel through `--panel-hostname`. It selects `edge-split.conf.template`, routes the API hostname to Go and the panel hostname to the panel, builds the panel with an absolute API URL and permits only the panel origin in backend CORS. Cookies remain Secure/HttpOnly, host-only and SameSite=Lax. Use same-site API/panel hosts, as with these two `autoapi.org` names; unrelated sites require a separate cookie/CSRF design. The single-origin default remains available for existing local pilots.

Cloudflare's [proxy documentation](https://developers.cloudflare.com/dns/proxy-status/) explains why public DNS shows Cloudflare addresses instead of the origin server. Read the A record's **Content** in the authenticated dashboard or identify the existing deployment target; do not turn proxying off to discover it. No connected Cloudflare account or usable browser session was available during this preparation.

## Prepare on the staging host

Use a separate application directory with the reviewed backend/panel sources, Docker Engine/Compose v2, Python 3 and OpenSSL. Record the actual source revisions or reviewed source snapshot, dirty-tree status and built image IDs. A Git HEAD alone does not describe the currently uncommitted security changes. Do not copy production `.env`, customer data or production keys into staging.

From the separate staging backend directory, generate a new private bundle. Do not place it under the production deployment directory, which its deployment job can replace:

```sh
python3 scripts/prepare-staging.py \
  --directory .staging/hosted-pilot \
  --hostname api-staging.autoapi.org \
  --panel-hostname panel-staging.autoapi.org \
  --panel ../tenantPanel
```

In a secure editor or the approved secret-management process:

1. Set `MONGO_URI_BASE` and `MONGO_URI_SUFFIX` in `api.env` to the separate staging replica set. The API constructs `BASE + COLLECTION_NAME + SUFFIX`: retain the generated database name, a trailing slash on the base, and any connection options in the suffix. Direct `mongodb://` connections require `replicaSet` and verified TLS; `mongodb+srv://` uses verified TLS by default. Supply the correct authentication database for the operator's database user. Retain the generator's quoted JSON string format; escape a literal `$` as `$$` for Compose. Never pass a credential-bearing URI on the command line.
2. Preserve the independent generated keys and matching Redis password. Put encrypted recovery copies in the chosen secret store. Keep all four `MANAGEMENT_SSO_*` settings empty.
3. Place the server full chain at `tls.crt` and matching unencrypted key at `tls.key` inside the bundle. Keep the directory mode 0700 and environment/key files 0600. The certificate must cover **both** hostnames and chain to the configured trust store. Keep the edge bound to `127.0.0.1:8443` during the private trial.

A private local split-host candidate and CSR are prepared at `.staging/hosted-split-20261229/`. Only the CSR is intended for signing; its TLS private key remains private. It is not deployed and contains unresolved Mongo settings. Paths in `compose.env` currently refer to the local checkouts and must be reviewed/regenerated for the hosting machine. The earlier `.staging/hosted-api-staging-20261229/` single-origin draft is superseded and marked not for deployment.

For Cloudflare, [Full (strict)](https://developers.cloudflare.com/ssl/origin-configuration/ssl-modes/full-strict/) validates the origin certificate; successful browser HTTPS alone does not prove origin encryption. A [Cloudflare Origin CA certificate](https://developers.cloudflare.com/ssl/origin-configuration/origin-ca/) can cover the two staging names while the records stay proxied. For direct checks, explicitly trust its approved CA with `SSL_CERT_FILE=/path/to/approved-origin-ca.pem` for the preflight and `curl --cacert /path/to/approved-origin-ca.pem` for the tunnel. Do not disable verification or install a global trust bypass. Scope Cloudflare TLS policy to the staging hostnames: changing a zone-wide mode before the existing production origin supports HTTPS can disrupt production. Origin certificate signing and the account's actual TLS policy remain pending.

Run the read-only check:

```sh
python3 scripts/check-staging.py --directory .staging/hosted-pilot
# For a sanitized structured result:
python3 scripts/check-staging.py --directory .staging/hosted-pilot --json
```

The command does not contact Mongo, resolve public DNS, connect to a Docker daemon, change files, or start services. It checks generated file permissions, origins, database naming/URI options, independent key formats, Redis agreement, disabled SSO, TLS key/chain/hostname/expiry and the resolved five-service Compose configuration. Certificates need at least 14 days remaining. OpenSSL uses this machine's configured trust store; passing does not establish trust from external clients. The command fails on missing inputs/tools, prints no environment values, and always reports hosted verification as pending. Default generated Mongo placeholders and local `.test` certificates are expected to fail.

The check intentionally requires loopback-only ingress on 443/8443 for this first trial. Public ingress is a later operator decision. It discards inherited Compose/staging overrides while resolving the model. For the manual Docker commands below, use a clean administrative shell with no conflicting `COMPOSE_*`, `STAGING_*` or generated Compose variable overrides. Use only the explicit environment file and Compose file; do not print the full resolved configuration because it contains secrets.

## Private hosted trial

Once the host, database access and certificate are supplied, run on that host:

The inspected origin is shared with production and has roughly 4 GiB total RAM. Build reviewed amd64 images outside this server, or use a separately bounded builder; do not run an unbounded panel/API build alongside production. Record the image IDs and ensure the tags match the generated staging project before loading/using them. The commands below show the general build/start lifecycle; on this shared origin, perform the build off-host and start the loaded, reviewed images with `up --no-build`.

```sh
docker compose --env-file .staging/hosted-pilot/compose.env \
  -f deploy/staging/compose.yml build
docker compose --env-file .staging/hosted-pilot/compose.env \
  -f deploy/staging/compose.yml up -d --no-build --wait --wait-timeout 180
docker compose --env-file .staging/hosted-pilot/compose.env \
  -f deploy/staging/compose.yml exec -T api \
  wget --quiet --spider http://127.0.0.1:4000/ready
```

Check nginx configuration in both panel and edge, service restart counts, actual log limits and image/binary architecture. Use the internal container `/ready` check as the primary API check. Split-host ingress also forwards the API hostname's `/ready` to Go; `/ready` on the panel hostname can return SPA HTML. Verify an actual HTTPS response after startup; `nginx -t` alone does not prove the edge rendered a listener.

For an initial remote HTTPS smoke check, tunnel the remote loopback port from the operator's workstation:

```sh
ssh -N -L 127.0.0.1:9443:127.0.0.1:8443 operator@staging-server
# In a second terminal:
curl --fail --silent --show-error \
  --connect-to panel-staging.autoapi.org:443:127.0.0.1:9443 \
  https://panel-staging.autoapi.org/login --output /dev/null
```

This preserves hostname/SNI verification without privileged local ports or trust-store changes. Do not use `curl -k`. This tunnel does not validate public DNS or public ingress. Inspect one canonical HSTS header and the intended CSP behavior, then run the hosted acceptance journeys with disposable accounts: MFA enrollment/recovery/login/refresh, tenant/project authorization, policy/history, upload above 1 MiB and sign-out/revocation. Do not run the local disposable Compose runner against hosted databases or accounts; it creates and removes its own test project.

## Recovery, monitoring and public ingress

Before public/customer access, record evidence for each item:

- Verify private Mongo/Redis/API/panel reachability and deny direct public access to their ports. Restrict host administration. The only intended application ingress is HTTPS through the edge.
- Back up the staging database using the chosen provider's supported consistent-backup method. Include durable uploaded assets wherever they are actually stored, configuration and the encryption keys needed to recover MFA/external credentials. A database dump alone does not recover these assets or keys. Keep backups encrypted, access-controlled and off-host, with separate recovery-key custody.
- Restore into a separate replica set/database with isolated credentials and networking. Verify the normal production API, MFA login, policy/history and uploaded assets against that restored environment. Record recovery time and lost-data window. Do not restore over the source. The existing local logical restore proves application/key compatibility, not consistency under live writes or a hosted recovery objective.
- Monitor internal API readiness, Redis/Mongo availability, restart loops, memory/disk, TLS expiry and external HTTPS. Assign alerts and an incident owner. Docker's two-file/5 MB rotation does not bound database storage, named-volume application logs, uploaded assets or external log collectors; decide those separately. Preserve callback query/header redaction at every upstream proxy.
- Configure real public DNS and trusted HTTPS, then deliberately select the public bind/port and firewall settings. Verify the externally observed chain, canonical origin, headers and callbacks. The initial loopback preflight is not the public-ingress acceptance gate.
- Test certificate renewal and edge recreation. Certificates are mounted as individual files: atomically replacing host files can leave running containers bound to the old inode. Recreate the edge after replacement, confirm the externally presented certificate and keep the previous working material available for recovery.

Keep a previous compatible image set and its exact configuration/key references. For a failed trial, remove public access, stop this staging project's services and retain volumes and diagnostics. `docker compose down --volumes` deletes staging data and is not a rollback. Do not use the production deployment script for this bundle. Database/schema changes require their own compatibility/recovery decision before selecting older binaries.

Only after hosted acceptance should the real identity-provider work begin: register the exact callback, verify outbound public endpoint reachability, configure the allowlist and independent SSO key, link a disposable identity and test login/MFA/refresh/unlink/revocation. SAML still needs a selected broker/provider integration. No compliance attestation follows from this trial.
