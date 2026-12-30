# Email through Amazon SES

AutoTable sends project invitations, email verification codes and password reset links over SMTP. Amazon SES needs no
AWS SDK and no move to AWS hosting: only the settings below.

## 1. In the AWS console

1. Choose one region and stay in it. Verified senders, SMTP credentials and approval belong to that region.
2. In SES, verify your **domain** and add the DNS records it shows (DKIM). Add an SPF and DMARC record too.
3. Request **production access**. Until AWS approves it, you can send only to addresses you verified,
   up to 200 messages a day.
4. Open **SMTP settings** and create **SMTP credentials**. These are different from AWS access keys;
   access keys do not work here. AWS shows the password once.

## 2. Settings

| Name | Value |
|---|---|
| `INVITATION_SMTP_HOST` | `email-smtp.<region>.amazonaws.com` |
| `INVITATION_SMTP_PORT` | `2587` |
| `INVITATION_SMTP_TLS_MODE` | `starttls` |
| `INVITATION_SMTP_FROM` | `AutoTable <noreply@your-verified-domain>` |
| `INVITATION_SMTP_USERNAME` | SES SMTP username |
| `INVITATION_SMTP_PASSWORD` | SES SMTP password |
| `INVITATION_PANEL_URL` | HTTPS address of the Tenant Panel, without a path |
| `INVITATION_DELIVERY_KEYS_JSON` | `{"key-1":"<output of openssl rand -base64 32>"}` |
| `INVITATION_DELIVERY_ACTIVE_KEY_ID` | `key-1` |

**Set the port explicitly.** DigitalOcean blocks 25, 465 and 587 on Droplets by default, and an empty
port means 587. SES also accepts 2587.

- **Live server:** add them as GitHub Actions **secrets** in this repository, then deploy. The workflow
  already copies these names. A local `.env` is not copied.
- **Local:** add them to `.env`, which Git ignores. Never put real values in `.env.example`.

Keep the delivery key safe and unchanged. Queued emails cannot be read without it.

## 3. Send a test

This sends one real email. It does not open the database or start the API, and it works while
invitations are still switched off.

On the server, after deploying the settings:

```bash
cd ~/autotable && docker compose exec app ./server send-test-email --to you@example.com
```

Locally:

```bash
go run . send-test-email --to you@example.com
```

A failure says which step failed and what to check. "Accepted" means that SES took the message, not
that it reached the inbox, so check the inbox and the spam folder.

## 4. Switch invitations on

Leave `COLLABORATION_INVITATIONS_ENABLED` as `false` until the test email arrives. Invitations also need
`COLLABORATION_MEMBERS_ENABLED=true` and the database migration in
[collaboration operations](collaboration/operations.md).

## 5. Switch password reset on

After the test email arrives, deploy the Tenant Panel version that has the reset pages, then set
`PASSWORD_RESET_ENABLED=true` and deploy the backend. It needs all the settings above but not the
collaboration settings or migration. The backend refuses to start if a mail setting is missing.
The "Forgot your password?" link appears on the sign-in page only while the switch is on.

- A link works once, for 30 minutes. A newer email replaces the older link.
- An account can request one email a minute and five an hour. Extra requests get the normal answer.
- Changing the password signs out every panel session. Two-factor authentication stays on, and the person
  must sign in again with it.
- It covers Tenant Panel accounts only, not the people who sign in to customers' own projects.


- Bounces and complaints are visible in the SES console only; AutoTable does not read them.
- Password reset for the people who sign in to customers' own projects.

Sources: [SES SMTP credentials](https://docs.aws.amazon.com/ses/latest/dg/smtp-credentials.html),
[DigitalOcean SMTP limits](https://docs.digitalocean.com/support/why-is-smtp-blocked/)
