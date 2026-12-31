# Visitor IP addresses

IP rate limits (login included) and login/logout audit logs use `c.IP()`. In production a request passes two proxies:

```
visitor -> Cloudflare -> nginx container -> app container
```

1. **nginx** accepts `CF-Connecting-IP` only from Cloudflare's published ranges (`set_real_ip_from` in `nginx.conf` and `nginx-init.conf`). Anyone who connects to the server directly keeps their own address. nginx then overwrites `X-Real-IP` in every proxied location.
2. **The API** accepts `X-Real-IP` only from `TRUSTED_PROXIES`. It ignores the header from other peers, and it never takes the IP from `X-Forwarded-For`, which contains whatever the client sent.

## `TRUSTED_PROXIES`

Comma-separated IPs or CIDR ranges. An invalid entry, or one that covers every address, stops startup.

- **Local development:** leave it empty. The API uses the direct peer.
- **`docker-compose.yml`:** defaults to Docker's address pools, `172.16.0.0/12,192.168.0.0/16`. This is safe only while the app publishes no host port, so that only containers can reach it. If Docker uses other pools on the host, or the port gets published, set the exact proxy network.
- **Other deployments:** set it to the network of the proxy that connects to the API, and make that proxy overwrite `X-Real-IP`. Until then, all visitors share the proxy's address, as before.

The setting also decides whether `X-Forwarded-Proto` is believed. It does not affect `/metrics` or pprof, which always need the diagnostics token.

## Cloudflare ranges

The ranges come from <https://www.cloudflare.com/ips/>. If Cloudflare adds one, visitors using it share Cloudflare's address until both nginx files are updated. The DigitalOcean firewall `autotable-cloudflare-only` also lists these ranges, so update it too; until then it blocks those visitors.

## Check after a deployment

`scripts/deploy-production.sh` recreates nginx when its configuration changed, which briefly interrupts connections. Afterwards, open the API from a known address and run this on the server:

```sh
docker compose logs --tail=20 nginx
```

The first field must be your public address. A `172.x` or `192.168.x` address means Docker hides the source address, and a Cloudflare address means its range is missing. In both cases visitors still share limits. nginx access logs now contain visitor addresses instead of Cloudflare's.
