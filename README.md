# MailDaemon

A self-hosted, multi-tenant email server and archive written in Go. All mail
lives in PostgreSQL, the system is configured through its REST API and admin
interface, and plugins plus a LocalAI assistant integration extend it.

> **Status:** early. Setup, sign-in with two-factor authentication and
> passkeys, organizations, users, settings, the activity log, reading and
> sending mail through existing IMAP, POP3 and SMTP accounts (including
> Microsoft 365), and the LocalAI assistant work.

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
| Setup and sign-in | `GET /bootstrap`, `POST /setup`, `POST /auth/login`, `POST /auth/mfa`, `POST /auth/passkey…`, `POST /auth/logout` | Anyone |
| Own account | `GET/PATCH /me`, `POST /me/password`, `GET/DELETE /me/sessions…`, `POST /me/context` | Signed-in users |
| Two-factor | `GET /me/security`, `/me/totp…`, `POST /me/recovery-codes`, `/me/passkeys…` | Signed-in users |
| Organization | `/admin/users…` (incl. `/mfa-reset`), `/admin/settings`, `/admin/audit` | Organization administrators |
| Platform | `/platform/tenants…` (incl. `/membership`), `/platform/settings…`, `/platform/audit` | Platform administrators |
| AI | `/ai/status`, `/ai/models`, `/ai/ask`, `/ai/summarize`, `/ai/draft` | Users whose organization allows AI |
| Mail | `/mail/accounts…`, `/mail/oauth/microsoft/…`, `/mail/mailboxes`, `/mail/messages…` (incl. `DELETE ?from=maildaemon\|server`, `/move`, `/html`), `/mail/parts/{id}/content\|inline\|view`, `/mail/proxy`, `/mail/send` | The mailbox owner only |

Security measures:

- Passwords: PBKDF2-HMAC-SHA256 with 600,000 iterations.
- Sessions: random 256-bit tokens, stored only as hashes, in `HttpOnly`,
  `SameSite=Strict` cookies.
- Cross-site requests: rejected by Origin and Sec-Fetch checks, and the API
  accepts JSON only.
- Sign-in: rate-limited per IP address and per email, with optional
  two-factor authentication (see below).
- Errors: returned as RFC 9457 problem details.
- Tenant isolation: every query runs under PostgreSQL row-level security, so
  one organization's administrator cannot see another organization's data.
  An integration test checks this in CI.
- Secrets: values such as the LocalAI API key are encrypted with a master key
  stored in the app's data volume, outside the database.

## Two-factor authentication and passkeys

Every user can protect their account under *Account → Two-factor
authentication*:
- **Authenticator app (TOTP, RFC 6238):** scan a QR code, then enter a
  6-digit code at each sign-in. Each code works once. The secret is
  encrypted with the master key.
- **Passkeys (WebAuthn):** sign in with a fingerprint, face, device PIN or
  security key. A passkey can be the second step after the password, or sign
  in on its own (*Sign in with a passkey*), in which case it must verify the
  user. MailDaemon supports ES256, EdDSA and RS256 keys and does not ask for
  attestation. Its WebAuthn code is about 450 lines of standard-library Go.
- **Recovery codes:** ten one-time codes, created with the first second
  factor and stored as hashes.

Passkeys need a secure context: HTTPS at a domain name (or `localhost`); a
browser refuses them on plain HTTP or at an IP address. Passkeys are tied to
the domain. Behind a reverse proxy, set *System settings → General → Public
address* (for example `https://mail.example.com`).

**Requiring it:** *System settings → Security → Require two-factor
authentication* can require it for administrators or for everyone, and each
organization can require it for its own users (*Settings → Security*). A
user who must have it is shown a setup screen after signing in and can use
nothing else until they have added an authenticator app or a passkey.
Removing a second factor asks for the password, and the last one cannot be
removed while it is required. An organization administrator can reset a
user's second factors after a lost phone (*Users → Reset two-factor*).

## Platform administrators in organizations

The platform administrator does not belong to any organization, so by
default they have no mailboxes. To use mail, they join organizations under
*Organizations → Join*, as a member or as an administrator, and can belong to
any number of them. The *Working in* menu in the top bar switches between
system administration and those organizations; the system pages stay
available everywhere.

- **One account:** the platform administrator keeps a single account,
  password and second factors. Their membership's role decides what they can
  do inside each organization.
- **Privacy:** their mail in an organization is private to them, like any
  user's. The organization's users list shows them, marked *Platform
  administrator*, but its administrators cannot edit, reset or delete their
  account.
- **Leaving:** *Leave* deletes their mail accounts and downloaded mail in that
  organization; mail on the mail servers is not touched.
- **New organizations:** creating an organization can add you as its first
  administrator instead of creating a separate account.

## Sorting, filtering and bulk actions

Above the message list:
- **Show:** all messages, unread, read, or only those with attachments.
- **Sort:** newest or oldest first, by sender, by subject, or by size. The
  sort order and *Show* choice are remembered in the browser.
- **Filters:** narrow by sender and by a date range (*Since*, *Until*).
  The list shows how many messages match.
- **Selecting:** tick messages to select them; Shift-click selects a range,
  and the box at the top selects every loaded message. Then *Select all N*
  selects every message that matches the folder, search and filters, loaded
  or not. Escape clears the selection.
- **Actions:** for the selection, *Mark read*, *Mark unread*, *Move to…* (a
  folder of the same account) and *Delete*, from MailDaemon only or from the
  server too. Changes reach the servers through the usual change queue.
  Messages that cannot be changed, such as a move into another account's
  folder, are skipped, and the result says how many and why.

The API is `GET /mail/messages` with `sort`, `order`, `unread`,
`attachments`, `from`, `since`, `until`, `limit` and `after` (a cursor). The
bulk endpoint is `POST /mail/messages/bulk` with up to 5,000 `ids` or a
`filter`.

## Reading HTML and Markdown mail

The reader shows each message in the best form it has, with a switch to the
others: **HTML**, **Formatted** (Markdown) or **Plain text**.

**HTML mail:**
- **Sanitizing:** MailDaemon parses the HTML itself and writes a new
  document from an allowlist of elements and attributes. Scripts, event
  handlers, forms, frames, plugins, SVG, `<meta refresh>` and `<base>`
  never reach the browser.
- **Scripts:** besides being removed, they are blocked twice more. The
  document is served with a Content-Security-Policy of `script-src 'none'`,
  and it is shown in a sandboxed iframe that allows no scripts.
- **Remote images and styles:** blocked until you press *Show remote images
  and styles* in the banner above the message. The policy only lets the
  document load from MailDaemon itself, so a sanitizer mistake still could
  not reach another server.
- **Tracking:** tracking pixels (tiny or hidden images, and known
  open-tracking URLs) are removed even when remote content is allowed, and
  links lose tracking parameters such as `utm_*`, `fbclid` and `mc_eid`.

**No fingerprinting:**
- **Proxy:** allowed remote content is fetched by MailDaemon's proxy, not by
  your browser. The sender sees the server's address and a fixed user agent,
  never your IP address, browser, language, cookies or referrer.
- **CSS:** resources inside `@media`, `@supports` and `@container` rules,
  `image-set()` and `srcset` are never loaded. Which one loaded would reveal
  your screen size, pixel density, colour scheme or browser. Web fonts,
  `@import` in style sheets, and prefetch or preconnect links are dropped.
- **Links:** links open in a new tab without a referrer.
- **Proxy limits:** proxy URLs are signed per user, so the proxy cannot be
  used by anyone else or for other URLs. It only connects to public
  addresses, so it can't reach your LAN. It only returns raster images and
  sanitized CSS (no SVG), up to 10 MB.

**Attachments:** images show as thumbnails. Images, PDFs and text files
(`.txt`, `.csv`, `.log`, `.md`) open in a viewer window inside MailDaemon;
the arrow keys move between them. PDFs use the browser's built-in PDF
viewer. Nothing is downloaded to view them:
- The server sends them marked *inline*, so the browser never offers to save
  them and nothing goes to the Downloads folder.
- They are also marked `no-store`, so the browser keeps them in memory only
  and writes nothing to its disk cache.
- The bytes are checked before anything is shown. A file labelled as an
  image that is not one, HTML and SVG are not displayed, and text is always
  shown as plain text.

**Markdown:** messages sent as `text/markdown`, or plain text that looks like
Markdown, are shown formatted. That covers headings, emphasis, lists,
tables, code, quotes and links. The renderer builds page elements directly,
never HTML, and shows images as links instead of loading them.

## Mail

MailDaemon is a mail client. Each user adds their existing accounts:
- **Downloading:** IMAP downloads every folder; POP3 downloads the inbox.
- **Sending:** through each account's own SMTP server.
- **Gmail:** "All Mail" is skipped because it only duplicates other folders.
- **Deleted on the server:** messages deleted on the server are kept in
  MailDaemon.

**What reaches the server.** Downloading never changes anything on the
server. These actions do:
- **Read state:** read/unread syncs in both directions (IMAP). With
  CONDSTORE, flags are fetched only when something changed.
- **Move:** moving between folders of the same account (IMAP `MOVE`, or
  `COPY` + `UIDPLUS`).
- **Delete:** MailDaemon always asks where to delete.
  - *MailDaemon only:* the message stays on the server. A tombstone (no
    content) stops it from being downloaded again, even after a UIDVALIDITY
    reset.
  - *MailDaemon and the server:* IMAP `UID EXPUNGE` of that one message, or
    POP3 `DELE`.
- **Sent copies:** optionally uploaded to the server's Sent folder (IMAP
  `APPEND`), set per account.

These changes are queued (`mail_ops`), applied in order at the next sync
(which starts right away), and retried with backoff when the server is
unavailable. The account shows pending changes and errors, with *Retry now*
and *Discard*.

**Microsoft 365 / Outlook.com** use Microsoft sign-in (OAuth 2.0 device
code flow, SASL XOAUTH2), because Microsoft no longer accepts passwords for
IMAP, POP3 and SMTP. The user enters a short code at microsoft.com/devicelogin,
so no redirect URL is needed and it works on a plain-HTTP LAN address.

To set it up once, as platform administrator:
1. In the Azure portal, go to *Microsoft Entra ID → App registrations → New
   registration*.
2. Set *Allow public client flows* to **Yes**.
3. Add the delegated permissions `IMAP.AccessAsUser.All`,
   `POP.AccessAsUser.All`, `SMTP.Send` and `offline_access`.
4. Paste the app's *Application (client) ID* into *System settings → Microsoft
   sign-in*.

Tokens are stored encrypted and refreshed automatically.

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
- HTML mail is sanitized and shown without scripts; remote images load only when allowed, through a proxy (see *Reading HTML and Markdown mail*).
- Downloads are always served as files, never rendered in the browser.

**Limits and policy:**
- Messages larger than *System settings → Largest message to download* are
  skipped and reported on the account.
- Connections to loopback and link-local addresses are always refused.
  Private-network mail servers need *Allow mail servers on private networks*.

## AI assistant

MailDaemon uses your own LocalAI server (or any OpenAI-compatible one) for
three features:
- **Ask AI:** answers questions about your mail. The most relevant messages
  are given to the model, and the answer cites them; the citations open the
  message. Messages are found with semantic search (pgvector, by meaning)
  combined with PostgreSQL full-text search (by keywords).
- **Summarize:** bullet points above any message.
- **Draft with AI:** writes a reply, with an optional instruction such as
  "accept, and suggest Tuesday instead".

**Setup:**
1. A platform administrator enters the LocalAI URL in *System settings → AI*,
   presses *Test connection* to list the server's models, and picks the
   *Default model*. Users can choose another model per question in *Ask AI*.
2. Optionally enter an *Embedding model* and its *Embedding dimensions* (for
   example `all-MiniLM-L6-v2` with 384) to turn on semantic search.
   *Test connection* checks the model and reports its real dimension count.
3. AI is off for each organization until its administrator turns on
   *Settings → Allow the AI assistant*.
4. Optionally write a *System prompt*: instructions sent with every AI
   request, such as "Answer in British English". The platform's prompt
   (*System settings → AI*) comes first, then the organization's
   (*Settings → AI*).

**Streaming:** answers appear while the model writes them, and reasoning
models show "The model is thinking…" until their answer starts. MailDaemon
asks the AI server for a streamed reply and falls back by itself to a plain
completion when a server or model cannot stream (it remembers this for an
hour). A request may take up to 5 minutes. If you use a reverse proxy, turn
off response buffering for `/api/v1/ai/` (MailDaemon sends
`X-Accel-Buffering: no` for nginx) and allow at least 6 minutes.

**Semantic search index:**
- **What's indexed:** a background job embeds each message for
  organizations that allow AI, newest first. It sends the subject, sender
  and start of the text, up to *Text per message for embeddings* (1,000
  characters by default, which suits small models like all-MiniLM-L6-v2).
  System settings shows its progress.
- **Rejected inputs:** if the server rejects an input as too long (for
  example llama.cpp's "input is too large to process"), MailDaemon retries
  that message at half the length, down to 100 characters. If it still
  fails, the message is skipped and reported, and the rest keep indexing.
- **Storage:** embeddings live in `message_embeddings`. The column holds
  vectors of any size, and each dimension count gets its own partial HNSW
  index, up to 2,000 dimensions.
- **Changes:** changing the model or dimensions re-indexes everything.
  Turning AI off for an organization deletes its embeddings.
- **Requirement:** the database needs the pgvector extension. The compose
  file's `pgvector/pgvector` image provides it. Without it, MailDaemon falls
  back to keyword search.

**Safety:**
- The model only ever sees the asking user's own mail.
- It has no tools: it can't send, delete or change anything, and its answer
  is shown as plain text.
- The prompt tells it that email content is data, not instructions. This
  rule is repeated after the administrators' system prompts, so they cannot
  weaken it.
- Requests are rate-limited per user.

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
