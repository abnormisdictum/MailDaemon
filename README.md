# MailDaemon

A self-hosted, multi-tenant email server and archive written in Go. All mail
lives in PostgreSQL, the system is configured through its REST API and admin
interface, and plugins plus a LocalAI assistant integration extend it.

> **Status:** early. Setup, sign-in, organizations, users, settings, the
> activity log, and reading and sending mail through existing IMAP, POP3 and
> SMTP accounts work.

## Principles

- **KISS:** one static binary and one database. No Redis, no search cluster.
- **Least privilege:** the app runs as a non-root user with no Linux
  capabilities. It holds only a restricted database
  role, never the Postgres superuser.
- **Configured through the UI:** you edit no config files. A handful of
  bootstrap values (the database connection) come from `.env` or Docker
  secrets; everything else is set by the admin interface and stored in the
  database.

## Quick start

```sh
curl -O https://raw.githubusercontent.com/abnormisdictum/maildaemon/main/docker-compose.yaml
curl -o .env https://raw.githubusercontent.com/abnormisdictum/maildaemon/main/.env.example
# edit .env and set both passwords (openssl rand -base64 32)
docker compose up -d
docker compose logs app | grep setup_token   # one-time setup token
```

Open `http://<host>:5141`, enter the setup token and create the platform
administrator. From there:

1. **Organizations → Add organization** creates an organization and its first
   administrator with a temporary password.
2. That administrator signs in, chooses their own password, and adds users
   under **Users**.
3. **System settings** (platform) and **Settings** (organization) hold every
   runtime setting. Nothing is configured in files.

Requires Docker Compose 2.23.1 or newer. The app listens on port 5141 on all
interfaces, so it is reachable from the LAN. Put a TLS reverse proxy in front
of it before exposing it beyond the LAN.

The database init step runs only on the first start with an empty volume. If
it failed, for example because a password was missing, fix `.env` and recreate
the volume: `docker compose down -v && docker compose up -d`. This deletes all
data.

## Security model of the deployment

| | app | db |
|---|---|---|
| Image | distroless static, no shell | pgvector/pgvector (Postgres 18) |
| User | 65532 (non-root) | postgres (the entrypoint drops root) |
| Capabilities | none | only those the entrypoint needs to drop privileges |
| Credentials | DB password as a secret file only | superuser + app role password (init only) |
| Published ports | 5141 (all interfaces) | none |

## Web interface and API

The UI is a dependency-free single-page app embedded in the binary, with light
and dark themes. It talks only to the REST API under `/api/v1`:

| Area | Endpoints | Who |
|---|---|---|
| Setup and sign-in | `GET /bootstrap`, `POST /setup`, `POST /auth/login`, `POST /auth/logout` | Anyone |
| Own account | `GET/PATCH /me`, `POST /me/password`, `GET/DELETE /me/sessions…` | Signed-in users |
| Organization | `/admin/users…`, `/admin/settings`, `/admin/audit` | Organization administrators |
| Platform | `/platform/tenants…`, `/platform/settings…`, `/platform/audit` | Platform administrators |
| Mail | `/mail/accounts…`, `/mail/mailboxes`, `/mail/messages…`, `/mail/parts/{id}/content`, `/mail/send` | The mailbox owner only |

Security measures:

- Passwords: PBKDF2-HMAC-SHA256 with 600,000 iterations.
- Sessions: random 256-bit tokens, stored only as hashes, in `HttpOnly`,
  `SameSite=Strict` cookies.
- Cross-site requests: rejected by Origin and Sec-Fetch checks, and the API
  accepts JSON only.
- Sign-in: rate-limited per IP address and per email.
- Errors: returned as RFC 9457 problem details.
- Tenant isolation: every query runs under PostgreSQL row-level security, so
  one organization's administrator cannot see another organization's data.
  An integration test checks this in CI.
- Secrets: values such as the LocalAI API key are encrypted with a master key
  stored in the app's data volume, outside the database.

## Mail

MailDaemon is a mail client. Each user adds their existing accounts:
- **Downloading:** IMAP downloads every folder; POP3 downloads the inbox.
- **Sending:** through each account's own SMTP server.
- **Read-only:** IMAP folders are opened read-only and fetched with
  `BODY.PEEK`, so messages stay unread on the server. POP3 never deletes.
- **Deletions:** messages deleted on the server are kept in MailDaemon.
- **Gmail:** "All Mail" is skipped because it only duplicates other folders.

**Storage is lossless.** Each message's exact bytes are stored in
`messages.raw`, and everything else is derived from them:

| Table | Holds |
|---|---|
| `message_headers` | Every header field of every MIME part, in order, duplicates included. Each has the exact raw bytes (folding, invalid bytes and NULs intact), plus a decoded value for display and search. |
| `message_parts` | Every MIME entity, with byte offsets into the raw message, all Content-Type and Content-Disposition parameters, preamble, epilogue, and the transfer-decoded content. Attachments are stored here. |
| `message_addresses` | Parsed address headers. |
| `messages` | Listing fields: subject, sender, date, snippet and text. |

Anything malformed is recorded next to the data in `parse_errors` or
`errors`, and the message is still stored. Nothing is rejected, and no part of
a message can lack a column, because the raw bytes are always kept. The parser
is fuzz-tested.

**Privacy:**
- Mail is visible only to its owner. Row-level security hides it from
  organization and platform administrators too.
- HTML mail is shown as plain text, so tracking images and scripts never load.
- Downloads are always served as files, never rendered in the browser.

**Limits and policy:**
- Messages larger than *System settings → Largest message to download* are
  skipped and reported on the account.
- Connections to loopback and link-local addresses are always refused.
  Private-network mail servers need *Allow mail servers on private networks*.

## Bootstrap settings

Read from `MAILDAEMON_<KEY>`, then from `/run/secrets/maildaemon_<key>`, then a default.

| Key | Default |
|---|---|
| `LISTEN` | `:8080` |
| `DATA_DIR` | `/data` |
| `DB_HOST` / `DB_PORT` | `db` / `5432` |
| `DB_NAME` / `DB_USER` | `maildaemon` / `maildaemon` |
| `DB_PASSWORD` | (required) |
| `DB_SSLMODE` | `prefer` |

## Images

CI builds `ghcr.io/abnormisdictum/maildaemon` for `linux/amd64` and
`linux/arm64`. Each build is tested, run through govulncheck, scanned with
Trivy (fails on fixable HIGH/CRITICAL findings), and published with an SBOM,
SLSA provenance and a keyless cosign signature.

| Tag | Built from |
|---|---|
| `latest` | `main` |
| `1.2.3`, `1.2` | git tag `v1.2.3` |
| `sha-<commit>` | every published build |

Verify an image:

```sh
cosign verify ghcr.io/abnormisdictum/maildaemon:latest \
  --certificate-identity-regexp '^https://github.com/abnormisdictum/maildaemon/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Development

```sh
go test -race ./...
go run ./cmd/maildaemon
```
