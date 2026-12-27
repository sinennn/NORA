# NORA

Watches websites and APIs, and alerts you on Telegram, Discord, email and
WhatsApp when one goes down, while it stays down, and when it recovers.

```bash
cp .env.example .env      # fill it in
go run . check            # check everything once
go run . test-alert       # prove alerts reach you
go run .                  # watch
```

## What to watch

`monitors.json` lists the monitors. Only `name` and `url` are required.
`url` can use `${NAME}` too, to keep an address out of the file. NORA refuses to
start if a variable used here is not set.

| Field | Default | Meaning |
|---|---|---|
| `expect_status` | anything under 400 | Healthy status codes |
| `contains` | | Text a healthy response must include |
| `headers` | | Request headers. `${NAME}` is read from the environment |
| `method` | `GET` | |
| `no_redirects` | `false` | Judge the redirect itself, not where it leads |
| `interval` | `10s` | Time between checks |
| `timeout` | `10s` | No answer in this time is a failure |
| `failures` | `2` | Checks in a row, one second apart, that must fail before alerting. The same number must pass before it counts as recovered |

Worst case, an alert leaves `interval` + 1 second after a hard failure, plus up
to two `timeout`s if the site hangs instead of failing.

If a site gives no answer and NORA cannot reach Google or Cloudflare either,
NORA assumes its own connection is the problem and does not alert.

### The Interlude monitors

- **API + database** sends a made-up API key. Interlude looks it up in
  Postgres, so the healthy answer is `401 invalid_api_key`; with the database
  down it is a 500. Interlude's own `/health` never touches the database.
- **File downloads** expects `403 files_link_invalid`, the files Worker's answer
  to an unsigned link. A Worker missing its secrets answers 503.
- **Sign-in** monitors check that each provider is configured and redirecting.

## Who gets alerted

Set any of `ALERT_TELEGRAM`, `ALERT_DISCORD`, `ALERT_EMAILS` and
`ALERT_WHATSAPP`. Each takes a comma-separated list. Use at least two services, so one can fail.

## Telegram setup

1. Message @BotFather, send `/newbot`, and put the token in `TELEGRAM_BOT_TOKEN`.
2. Send your new bot any message. Bots cannot write to you first.
3. Open `https://api.telegram.org/bot<TOKEN>/getUpdates` and put the number at
   `message.chat.id` in `ALERT_TELEGRAM`.
4. Run `go run . test-alert`.

## Discord setup

1. In your server, open the channel's settings, then Integrations → Webhooks →
   New Webhook, and copy its URL to `ALERT_DISCORD`. The URL is a secret.
2. Set that channel's notifications to All Messages, or your phone stays quiet.
3. Run `go run . test-alert`.

## WhatsApp setup

1. At developers.facebook.com, create a Business app and add WhatsApp. Copy the
   phone number ID to `WHATSAPP_PHONE_NUMBER_ID`.
2. If you use Meta's test number, add your own number as a recipient.
3. In WhatsApp Manager, create a **Utility** template named `nora_alert`,
   language English (`en`), with this body, and wait for approval:

   ```
   NORA alert: {{1}}
   Details: {{2}}
   This is an automated uptime message.
   ```

4. In Business settings, create a system user with access to the app and the
   WhatsApp account, and generate a token with `whatsapp_business_messaging`.
   Put it in `WHATSAPP_TOKEN`. The token on the app's setup page expires within
   a day, so don't use that one.
5. Run `go run . test-alert` and check your phone. Meta accepting a message does
   not prove it was delivered.

## Where to run it

On an always-on machine that is not the one being watched: if they share a
server, they go down together. Set `HEARTBEAT_URL` so something tells you when
NORA itself stops.

```bash
docker build -t nora .
docker run -d --name nora --restart unless-stopped --env-file .env -v nora:/data nora
```

Docker's `--env-file` keeps quote marks, so write `SMTP_FROM=NORA <you@example.com>`
without them there.

## REST API (optional)

Set `DIRECT_URL` and `JWT_SECRET` to also watch sites added through
`POST /api/sites`. Signup is closed unless `ALLOW_SIGNUP=true`, because every
site alerts the people in `.env`. Alerts keep working when this database is down.
