# HTTPS between Cloudflare and the server

Visitors reach Cloudflare over HTTPS. Without this setup, Cloudflare continues to the server over plain HTTP on port 80.

HTTPS turns on during a deployment when both files exist on the server:

| File | Content |
|---|---|
| `~/autotable-tls/origin.pem` | Cloudflare Origin CA certificate for `api-production.autoapi.org` |
| `~/autotable-tls/origin.key` | Its private key. Never commit it, send it or paste it into a chat. |

The folder is outside `~/autotable` because deployments delete unknown files there. `AUTOTABLE_TLS_DIRECTORY` changes it.

`scripts/deploy-production.sh` stops before changing anything if a file is missing, the two do not match, or the certificate has expired or is for another host. It then adds `listen.conf` to the folder. Port 80 keeps working, so the steps below can be done over several days.

## Turn it on

Do the steps in this order. Switching Cloudflare (step 5) before the others takes the API offline.

1. **Check that port 443 is free.** On the server, this must print nothing:

   ```sh
   ss -tln | grep ':443 '
   ```

2. **Create the certificate.** In Cloudflare, open `autoapi.org`, then **SSL/TLS > Origin Server > Create Certificate**. Let Cloudflare generate the key, use only the hostname `api-production.autoapi.org`, and choose the PEM format. The key is shown once, so keep the page open until step 3 is done.

3. **Save both files on the server.** Paste the certificate into the first file and the private key into the second:

   ```sh
   mkdir -p ~/autotable-tls && chmod 700 ~/autotable-tls
   nano ~/autotable-tls/origin.pem
   nano ~/autotable-tls/origin.key
   chmod 600 ~/autotable-tls/origin.key
   ```

   Then run the "Deploy to Digital Ocean" workflow on `main`. The deployment requests `/ready` over HTTPS and rolls back the app if that fails.

4. **Open port 443 in the DigitalOcean firewall** `autotable-cloudflare-only`: add an HTTPS rule with the same Cloudflare ranges as the HTTP rule.

5. **Switch Cloudflare for this host only.** Under **Rules > Configuration Rules**, create a rule for hostname `api-production.autoapi.org` that sets **SSL** to **Full (strict)**. Then open <https://api-production.autoapi.org/health>.

   If it shows error 521, 522, 525 or 526, disable the rule. Traffic returns to the previous path.

6. **Confirm, then close port 80.** After a day without problems, remove the HTTP rule from the firewall. Requests keep working only if Cloudflare really uses port 443; if they fail, add the rule back.

## Renew or turn off

- **Renew:** replace both files and deploy again. Cloudflare does not warn before an origin certificate expires, so put the date in a calendar.
- **Turn off:** open port 80 in the firewall, disable the Cloudflare rule, delete both files, then deploy. Do not delete the files without deploying: nginx could not restart.
