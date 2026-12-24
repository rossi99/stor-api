# Hosting

The API is at https://stor-api-nine.vercel.app. It runs on Vercel (Hobby plan, London) and its data is in Neon Postgres (Free plan, London). Neither has a card on file, so neither can charge: past a limit they pause. Terms checked 22 December 2026.

| | Free allowance | What happens at the limit |
|---|---|---|
| Vercel functions | 4 CPU-hours, 1 million calls a month | Paused until the 30 days pass |
| Vercel Blob (backups) | 1 GB, 2,000 writes a month | Blob access stops for 30 days |
| Neon | 1 GB, 100 compute-hours a month (400 hours at the smallest size) | Suspended until next month; data is kept |

Vercel's Hobby plan is for personal, non-commercial use only. Charging for Stór, or running it as a business, needs another plan.

## Deploying

A merge to `main` deploys. No other branch does (`vercel.json`), so unmerged migrations can't reach the real database. Migrations run when the new version starts.

## Settings

Set these for the **Production** environment only.

| Name | Value |
|---|---|
| `DATABASE_URL` | Neon's pooled connection string |
| `CLIENT_IP_HEADER` | `X-Vercel-Forwarded-For`. Vercel overwrites it, so callers can't fake it |
| `CRON_SECRET` | Random; Vercel sends it when it starts the nightly job |
| `BLOB_READ_WRITE_TOKEN` | Set by Vercel when the private store is connected |
| `GOOGLE_CLIENT_ID` | The app's iOS client ID |
| `SMTP_ADDR`, `SMTP_USER`, `SMTP_PASSWORD`, `SMTP_FROM` | Any mail provider, port 587 (see Email). Without them, email sign-up, password reset and deletion codes answer 503 |
| `ALERT_EMAIL` | Who to email when backups fail or stop. Needs the mail settings above |

Never set `LOG_MAIL` here: it writes one-time codes to the log.

## Email

Signing up by email, resetting a password and deleting an Apple or Google account each email a code. A separate Gmail account sends them for free and needs no domain. People see its address as the sender.

1. Make a Gmail account for Stór and turn on 2-Step Verification.
2. Create an app password at https://myaccount.google.com/apppasswords.
3. In Vercel, set `SMTP_ADDR` to `smtp.gmail.com:587`, `SMTP_USER` to the Gmail address, `SMTP_PASSWORD` to the app password without spaces and `SMTP_FROM` to `Stór <that address>`. Mark the password as sensitive.
4. Redeploy.

## Backups

- Neon can rewind the last 6 hours.
- Every night between 03:00 and 04:00 UTC, `/internal/upkeep` saves a copy of the data to the private Blob store, where it is deleted after 30 days. Someone who deletes their account stays in those copies until then.
- `/healthz/backup` answers 503 when there has been no backup for 50 hours. `ALERT_EMAIL` is emailed when the nightly backup fails, and when someone opens the app and there has been no backup for 50 hours. The GitHub check (`backup.yml`) is only a spare: as of 24 December 2026 GitHub had never started it on its schedule.

To restore, download the newest file under `backups/` in the Vercel dashboard, make an empty Neon database, then:

    DATABASE_URL='postgres://...' go run ./cmd/restore -file stor-....tar.gz

It refuses to touch a database that already has accounts. Point the project's `DATABASE_URL` at the new database and redeploy. Everyone signs in again. Anyone who deleted their account after the backup was made will be back, so delete them again.
