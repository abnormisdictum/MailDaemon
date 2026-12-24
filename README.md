# MailDaemon

A self-hosted, multi-tenant email server and archive written in Go. All mail
lives in PostgreSQL, the system is configured through its REST API and admin
interface, and plugins plus a LocalAI assistant integration extend it.

> **Status:** early. Setup, sign-in with two-factor authentication and
> passkeys, organizations, users, settings, the activity log, a complete
> backup of existing IMAP and POP3 accounts (including Microsoft 365),
> sending through their SMTP servers, folders, stars, importance, tags,
> rules, and the LocalAI assistant with confirmed actions work.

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

**Behind a reverse proxy**, set two things in *System settings*:
- *Public address*: the address users open, such as
  `https://mail.example.com`. Passkeys and the single sign-on redirect URL
  use it.
- *Trusted reverse proxies*: the proxy's address or network, such as
  `172.18.0.0/16` for a proxy in the same Docker network. For requests from
  these addresses only, MailDaemon takes the client's address from
  `X-Forwarded-For` (reading from the right, skipping trusted proxies) and
  HTTPS from `X-Forwarded-Proto`. Sign-in limits and the activity log then
  see each real client instead of one shared proxy address, and cookies are
  marked Secure. Configure the proxy to set these headers (nginx:
  `proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;` and
  `proxy_set_header X-Forwarded-Proto $scheme;`; Caddy and Traefik do it by
  default). Never list addresses you do not control: a trusted address can
  claim to be any client.

The database init step runs only on the first start with an empty volume. If
it failed, for example because a password was missing, fix `.env` and recreate
the volume: `docker compose down -v && docker compose up -d`. This deletes all
data.

## Replicated database, failover and backups

`deploy/ha/` runs two PostgreSQL nodes under Patroni with three etcd members. One node is the primary; commits are acknowledged only after the standby has them, so a failover loses nothing. If the primary fails the standby takes over within about 30 seconds and the app, which lists both nodes, reconnects by itself. `deploy/ha/test-failover.sh` (run by CI) kills the primary and checks this.

```
cd deploy/ha && cp .env.example .env   # set the three passwords
docker compose up -d --build
```

Replication is not a backup: a mistaken delete is replicated too. The `backup` service writes a dump every 24 hours (`BACKUP_EVERY_HOURS`) and keeps the newest 14 (`BACKUP_KEEP`) in the `backups` volume. Stored mail-account passwords and API keys are encrypted with `master.key` in the `app-data` volume, so back up both volumes, and keep them apart from each other if you can.

To restore, start an empty cluster, stop the app, and run `pg_restore --clean --if-exists --no-owner -d maildaemon <dump>` against the primary as the `postgres` user.

The database and etcd ports are not published. etcd and Patroni's read-only API have no authentication, so keep that Compose network private; Patroni's cluster-changing calls need the `patroni` login (the `POSTGRES_PASSWORD`).

## Database image and the "collation version mismatch" warning

The database image is pinned to one Debian release (`pg18-trixie`), because PostgreSQL sorts text with the operating system's library. If the library changes under an existing database, PostgreSQL warns every few seconds (`database "maildaemon" has a collation version mismatch`) and text indexes may be out of order. This happened when the floating `pg18` tag moved from Debian 12 (glibc 2.36) to Debian 13 (2.41).

To clear the warning once, with the app stopped (`docker compose stop app`), take a backup first, then rebuild the indexes and record the new library version in all three databases:

```
docker compose exec db psql -U postgres -d maildaemon -c 'REINDEX DATABASE maildaemon' -c 'ALTER DATABASE maildaemon REFRESH COLLATION VERSION'
docker compose exec db psql -U postgres -d postgres -c 'REINDEX DATABASE postgres' -c 'ALTER DATABASE postgres REFRESH COLLATION VERSION' -c 'ALTER DATABASE template1 REFRESH COLLATION VERSION'
docker compose start app
```

When you change the database image to another Debian release, do this again.

A new database image can also bring a new pgvector. The database keeps using the version it was created with until you update it, as the superuser because the app's role may not:

```
docker compose exec db psql -U postgres -d maildaemon -c 'ALTER EXTENSION vector UPDATE' -c "SELECT extversion FROM pg_extension WHERE extname = 'vector'"
```

With `deploy/ha`, run the same `psql` command on the primary only; the standby follows.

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

**Appearance.** Under Account settings → Appearance each person picks the
theme (light, dark or the system's, which follows the device live) and one of
twenty accent colours, the same twenty names and tones as in the Android app (except
Blue, which is MailDaemon's own blue on the web). The choice is
kept in the browser (`theme` and `accent` in local storage) and applied before
the page paints, so there is no flash. Every tone is adjusted per theme so
that links and outlines in the accent colour, and the text on buttons (also
when hovered), meet the 4.5:1 contrast of WCAG AA: a pale amber stays amber on buttons, with dark
text, and becomes a dark amber for links on white. `internal/web/theme.test.js`
checks all twenty tones in both themes; `go test ./internal/web` runs it when
Node.js is installed.

| Area | Endpoints | Who |
|---|---|---|
| Setup and sign-in | `GET /bootstrap`, `POST /setup`, `POST /auth/login`, `POST /auth/mfa`, `POST /auth/passkey…`, `POST /auth/oidc/start`, `GET /auth/oidc/callback`, `POST /auth/oidc/app`, `POST /auth/logout` | Anyone |
| Own account | `GET/PATCH /me`, `POST /me/password`, `GET/DELETE /me/sessions…`, `POST /me/context` | Signed-in users |
| Two-factor | `GET /me/security`, `/me/totp…`, `POST /me/recovery-codes`, `/me/passkeys…` | Signed-in users |
| Organization | `/admin/users…` (incl. `/mfa-reset`), `/admin/settings`, `/admin/audit`, `/admin/oidc…` | Organization administrators |
| Platform | `/platform/tenants…` (incl. `/membership`), `/platform/settings…`, `/platform/audit` | Platform administrators |
| AI | `/ai/status`, `/ai/models`, `/ai/ask`, `/ai/summarize`, `/ai/draft`, `POST/DELETE /ai/proposals/{id}` | Users whose organization allows AI |
| Mail | `/mail/accounts…`, `/mail/oauth/microsoft/…`, `/mail/mailboxes…`, `/mail/messages…` (incl. `PATCH`, `DELETE ?from=maildaemon\|server`, `/move`, `/html`, `/bulk`), `/mail/tags`, `/mail/rules…`, `/mail/parts/{id}/content\|inline\|view`, `/mail/proxy`, `/mail/send` | The mailbox owner only |
| Preferences | `GET/PUT /me/prefs` (automatic tagging, what the AI may read) | Signed-in users |
| Phone notifications | `GET /me/push`, `POST /me/push/devices`, `PUT/DELETE /me/push/devices/{id}`, `POST /me/push/devices/{id}/test` | Signed-in users, for their own phones |
| AI clients (MCP) | `GET /me/mcp`, `POST /me/mcp/tokens`, `DELETE /me/mcp/grants/{id}`, `GET/POST /oauth/consent` | Signed-in users, for their own mail |

Outside `/api/v1`, for AI clients: `POST /mcp` (the MCP server, with a bearer
token), `GET /oauth/authorize`, `POST /oauth/register`, `POST /oauth/token`,
`POST /oauth/revoke` and the metadata under `/.well-known/` (see *AI clients
(MCP)*).

Security measures:

- Passwords: PBKDF2-HMAC-SHA256 with 600,000 iterations.
- Sessions: random 256-bit tokens, stored only as hashes, in `HttpOnly`,
  `SameSite=Strict` cookies.
- Cross-site requests: rejected by Origin and Sec-Fetch checks, and the API
  accepts JSON only.
- Sign-in: rate-limited per IP address (per /64 network for IPv6) and per
  email, with optional two-factor authentication (see below). Anonymous
  requests that make the server keep state (passkey challenges) are
  rate-limited too. Behind a reverse proxy, list it under *Trusted reverse
  proxies*, or every client has the proxy's address and shares its limit.
- Authorization: only setup, sign-in (password, second factor, passkey and
  single sign-on) and sign-out are public; the MCP server and its OAuth
  endpoints outside `/api/v1` use bearer tokens instead. Every other
  route needs a session and, for administration, the right role; mail routes
  run under the user's own row-level security scope. A test reads the route
  table from the source and checks every route without a session, with the
  wrong role, and with another user's ids.
- Exposure: the public bootstrap tells only whether setup is needed and the
  instance name; the version is shown to platform administrators only.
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

## Single sign-on (OIDC)

Each organization can let its users sign in with its own OpenID Connect
identity provider, such as Microsoft Entra ID, Google Workspace, Okta,
Keycloak or Authentik.

**Setting it up (organization administrator, *Settings → Single sign-on*):**
1. At the provider, register MailDaemon as a web application (a confidential
   client) with the redirect URL shown on the settings page, such as
   `https://mail.example.com/api/v1/auth/oidc/callback`, and the scopes
   `openid email profile`.
2. Enter the *Issuer URL*, *Client ID* and *Client secret*, and press *Check
   provider*.
3. Enter your *Email domains* and turn on *Sign in through our identity
   provider*.

Options:
- *Create accounts on first sign-in*: people in your domains get a member
  account the first time they sign in. Off, an administrator adds each user
  first.
- *Members must sign in through the provider*: members can no longer use a
  password or passkey. Administrators always can, so a broken provider cannot
  lock the organization out.

**Signing in.** The sign-in page shows *Sign in with single sign-on* when an
organization offers it. The user enters their email address and is sent to
their organization's provider: the organization of their existing account
first, otherwise the organization whose email domains include the address.
A domain can belong to one organization only, and another organization
claiming a domain cannot capture the sign-in of an existing user.

**How accounts are matched:**
- The provider's account (issuer and subject) is linked to the MailDaemon
  user at the first sign-in, and from then on identifies them, even if
  their email address changes at the provider.
- The first sign-in links by email address only if the provider says the
  address is verified, or if it is in one of the organization's domains, and
  never if the provider says it is unverified.
- An account already linked to one provider account cannot be taken over by
  another provider account with the same address.
- Platform administrators never sign in through an organization's provider.

**Security:**
- Authorization code flow with PKCE (S256), a random state bound to the
  browser by a cookie, and a nonce. A state works once, for 10 minutes.
- ID tokens are verified with the provider's published keys (RS256, RS384,
  RS512, PS256, PS384, PS512, ES256, ES384 or ES512; never `none` or HMAC),
  and their issuer, audience, expiry and nonce are checked. Keys are reloaded
  when the provider rotates them.
- Providers must use `https://` at public addresses. *System settings →
  Single sign-on → Allow identity providers on private networks* allows
  private addresses and plain `http://` there (for a provider on your LAN).
  Loopback and link-local addresses are always refused, so an organization
  administrator cannot point MailDaemon at its own host.
- After single sign-on, two-factor sign-in is the provider's job: an
  two-factor requirement (the platform's or the organization's) applies to
  password and passkey sign-ins.
- Every single sign-on, failed or not, is in the organization's activity log
  with the reason. The sign-in page shows only fixed messages.
- A platform administrator can turn single sign-on off for every
  organization (*Let organizations use single sign-on*).

## Android app

The Android app, Maildroid, lives in its own repository,
[MailDaemon-android](https://github.com/abnormisdictum/MailDaemon-android),
with its build workflow, release APKs and documentation. It uses the same
REST API as the web interface, connects only to the MailDaemon server chosen
at setup, and needs no Google services. The server's part is described
below: single sign-on from the app, app sessions and phone notifications.

App sessions (the app sends `X-MailDaemon-App`) last *System settings →
Security → App session lifetime* (30 days by default); users end them under
*Account → Signed-in devices*.

Single sign-on from the app uses the browser: the app sends a hash of a
one-time secret with `POST /auth/oidc/start`, the identity provider sends the
browser back to MailDaemon, which redirects to `maildaemon://sso` with a
single-use code valid for 2 minutes. The app exchanges the code and the
secret for a session with `POST /auth/oidc/app`; another app that catches
the redirect has the code but not the secret.

## Live updates (event stream)

`GET /api/v1/events` is a Server-Sent Events stream for signed-in clients (the desktop app uses it). Events: `hello` (connected), `mail` (new inbox mail, with up to 5 messages for a notification), `changed` (something in the mailbox changed; carries the `origin` session id so a client can ignore its own changes), and `signedout` (the session ended). Clients should reload everything whenever the stream (re)connects. The hub is in-process, so it assumes a single server instance.

The desktop app signs in with single sign-on like the phone app, but returns through a loopback address: `POST /api/v1/auth/oidc/start` also takes `app_redirect` (only `http://127.0.0.1:<port>/sso` or `http://[::1]:<port>/sso`, with `app_challenge`), and the browser is sent back there with `?code=` for `POST /api/v1/auth/oidc/app`.

## Phone notifications (UnifiedPush)

The server notifies the Android app of new mail through
[UnifiedPush](https://unifiedpush.org): a distributor app on the phone, such
as [ntfy](https://ntfy.sh), keeps one connection to a push gateway, and
MailDaemon posts notifications to the gateway. There is no Google service in
between.

Push notifications are an organization setting. An organization
administrator turns on *Push notifications (UnifiedPush) → Send phone
notifications* in the organization's settings and lists the gateways the
organization's phones may use under *Allowed push gateways*, for example
`https://ntfy.example.com`. MailDaemon sends notifications only to endpoints
under those addresses, so it cannot be made to post to arbitrary hosts.

With ntfy:

1. Run ntfy (or use `https://ntfy.sh`) and list it as an allowed gateway.
   If the server uses access control (`auth-default-access: deny-all`),
   let anyone write to UnifiedPush topics, which start with `up`, and nothing
   else:

   ```yaml
   auth-access:
     - "*:up*:write-only"
   ```

   Or let MailDaemon create each phone's topic. Create an ntfy user for
   MailDaemon that may reserve topics (an admin, or a user whose tier
   allows reservations), create an access token for it (`ntfy token add
   <user>`), and enter it under *Push notifications → ntfy access token*.
   When a phone registers, MailDaemon reserves its topic for that user, with
   read access for everyone (so the phone can subscribe) and write access
   for MailDaemon only. It then publishes with the token, passed in ntfy's
   `auth` parameter so the Web Push signature stays in the Authorization
   header. Removing the phone releases the topic.

   The two ways do not mix: ntfy will not reserve a topic that an
   access rule already covers, and `*:up*:write-only` covers every topic a
   phone can pick. With that rule in place MailDaemon notes that the
   server's rule applies, keeps publishing with its token, and notifications
   still arrive. To have topics reserved instead, remove the rule.

   Each phone's entry tells whether MailDaemon created its topic. If it
   could not, the entry says why: no token, the gateway is not ntfy, a
   server rule already covers the topic, or ntfy refused (for example, the
   user may not reserve topics).
2. Install the ntfy app on the phone and point it at the same server
   (*Settings → Default server*). A UnifiedPush distributor chooses its
   server and topic itself; another app cannot set them.
3. Sign in to the MailDaemon app. It sets notifications up by itself:
   - it asks Android for permission to notify;
   - it finds the distributor (or asks which one, if several are installed);
   - it registers with the distributor and checks that the distributor uses
     one of the organization's gateways;
   - it registers the phone with MailDaemon, which creates the topic when it
     can.

   If a step needs you, the app says so once, and *Settings → Notifications*
   lists every step with what to do: install ntfy, allow notifications,
   choose a distributor, or set the distributor's server (with the address
   to copy and a button that opens the distributor). *Retry registration*
   redoes the whole registration, for example after changing ntfy's server.
   *Send a test notification* checks the whole path.

A gateway on your own network (a private address, or plain `http://`) also
needs *System settings → Push notifications → Allow push gateways on
private networks*, set by a platform administrator. Loopback and link-local
addresses are always refused.

How it is protected:

- Notifications are encrypted for the phone (Web Push, RFC 8291) with keys
  the phone created, so the gateway sees only ciphertext. The app ignores
  anything that was not encrypted for it.
- Every request is signed with the server's VAPID key (RFC 8292), which the
  server creates once and keeps encrypted; distributors that check VAPID
  accept only MailDaemon's notifications on the endpoint.
- A notification holds at most five messages' senders and subjects, and the
  account name; opening it opens the message in the app. Users can limit
  notifications to starred and important mail.
- Endpoints the gateway reports as gone (404 or 410) are removed. Signing
  out removes the phone; registering and removing phones is in the activity
  log.

Each user's phones are listed under *Account → Phone notifications* in the
web app, where they can be tested or removed.

Each mail notification in the Android app has Reply, Mark as read and
Delete buttons that use the ordinary mail API; they are described in the
app's repository.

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

## Organizing mail

The mail view has three columns: folders, the message list and the reading
pane. Drag the borders between them (or focus a border and use the arrow
keys) to resize them; double-click a border to reset it. The widths are
remembered in the browser. Buttons are Material Design Icons, each with a
tooltip and an accessible name.

**On a phone** the list fills the screen: the ☰ button opens the folders
as a drawer, a message opens full screen with a back button, and the
compose button floats at the bottom. Menus and confirmations open as
bottom sheets. A long press selects a message (the selection bar then has
every action) and opens the menu of a folder or an account. Mail designed
for a wide screen is scaled to fit, and large dialogs fill the screen.

**Menus everywhere.** Right-click (or press Shift+F10 or the menu key) for a
menu that fits what is under the pointer:
- a message: open, reply, forward, read state, star, importance, tags, move,
  make a rule for its sender, ask AI about it, download, delete;
- a selected message when several are selected: the same actions for the
  whole selection;
- a folder: mark all as read, sync, new subfolder, rename, make a rule that
  moves mail there, ask AI about it, delete;
- an account: sync, new folder, rules, ask AI, account settings;
- a group heading, a rule or an attachment: their own actions.

Shift+right-click, text fields, links and selected text keep the browser's
own menu. Icon buttons open their options next to the button: the user icon
shows who is signed in with links to the account, security and AI settings,
the theme and sign out; *Delete* first asks whether to delete in MailDaemon
only or on the server too, then turns into the confirmation in the same
place.

**Stars, importance and tags:**
- **Star** a message to mark it as a favourite. Stars are the IMAP
  `\Flagged` flag, so they sync with the server in both directions.
- **Importance** is high, normal or low. It starts from the message's
  `X-Priority` or `Importance` header and can be changed.
- **Tags** are short labels (up to 20 per message). Click a tag to list its
  messages; the folder pane lists every tag.

Importance and tags are kept in MailDaemon only: IMAP servers have no common
way to store them.

**Groups.** The list is grouped into collapsible sections: *Starred* (always
on top), *Important*, *Everything else* and *Low priority*. Each group loads
and pages on its own and shows its count. The sort order applies within each
group. Turn grouping off with the grouping button or in the sort menu.

**Search, filter, sort and select:**
- **Filter:** unread, read or with attachments; by sender; by a date range.
  Active filters show as chips that remove them with one click.
- **Sort:** by date, sender, subject or size, either way. The sort order,
  the *Show* filter and the grouping are remembered in the browser.
- **Select:** tick messages; Shift-click selects a range and Ctrl-click
  toggles one. The box at the top selects every loaded message, and *Select
  all N* every message that matches, loaded or not. Escape clears the
  selection.
- **Act:** read or unread, star, importance, tags, move to a folder of the
  same account, and delete in MailDaemon only or on the server too. Messages
  that cannot be changed are skipped, and the result says how many and why.

**Folders** can be created (also as subfolders), renamed and deleted from
the folder menu. The change is made on the mail server first and then in
MailDaemon, so they stay in sync. The inbox and MailDaemon's own *Sent from
MailDaemon* folder cannot be renamed or deleted; deleting a folder deletes
its subfolders and messages on the server and here, after a confirmation.

**Rules** sort mail automatically. A rule has a name, an optional account,
conditions (all or any must match) and up to ten actions:
- **Conditions:** sender, recipients, subject, text, any of these, tag,
  attachments, star, importance, folder and size, with *contains*, *is*,
  *starts with* and their opposites.
- **Actions:** move to a folder, mark read or unread, star or unstar, set
  the importance, add or remove tags, and delete (optionally on the server).
- **When rules run:** in order, on new mail as it is downloaded, if it
  arrives in an inbox (or in a folder a condition names) and is dated after
  the rule was made (with a day of grace). So turning on a rule, or
  downloading an old mailbox for the first time, never rearranges old mail
  by surprise. A rule can stop later rules from running.
- **Existing mail:** *Preview* says in words what a rule does and how many
  of your newest 5,000 messages it matches, with examples; *Run* applies it
  to them after a confirmation.

The API: `GET /mail/messages` takes `mailbox`, `account`, `q`, `from`,
`unread`, `attachments`, `starred`, `importance`, `tag`, `since`, `until`,
`sort`, `order`, `limit` and `after` (a cursor). `PATCH /mail/messages/{id}`
changes `seen`, `starred`, `importance`, `add_tags` and `remove_tags`.
`POST /mail/messages/bulk` applies one action (`type`: `seen`, `unseen`,
`star`, `unstar`, `importance`, `tag`, `untag`, `move` or `delete`) to up to
5,000 `ids` or to every message matching a `filter`. Folders are
`POST /mail/mailboxes`, `PATCH` and `DELETE /mail/mailboxes/{id}`; rules are
`/mail/rules…` with `/preview`, `/order` and `/{id}/run`.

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

MailDaemon is a mail client that keeps a complete backup. Each user adds
their existing accounts:
- **Downloading:** IMAP downloads every folder the server lists: the inbox,
  sent mail, drafts, archives, junk, trash and every folder of your own,
  subscribed or not. Only folders the server marks as not selectable are
  skipped. POP3 can reach only the inbox.
- **No size limit by default:** every message is downloaded, whatever its
  size, unless an administrator sets *Largest message to download (MB)*.
- **Archive folders such as Gmail's "All Mail"** are downloaded last, and
  only the messages not already stored from another folder (compared by
  content), so mail that is only in "All Mail" (archived) is kept without
  storing everything twice.
- **Instant delivery (IMAP IDLE):** for IMAP accounts MailDaemon keeps a
  connection open and the mail server announces new mail the moment it
  arrives, so you do not wait for the next scheduled check. The account's
  setting *Instant delivery* chooses what is watched: the inbox (the
  default), every folder (one open connection each, at most 10, the inbox
  first, then junk, then the rest by name; All Mail, drafts and starred
  views are left out), or nothing. The connection only listens: a change
  starts the same sync as the schedule, which keeps running as a safety net.
  Connections are renewed every 25 minutes, reconnected with a growing pause
  when they fail (with a catch-up sync), and Microsoft sign-ins get a fresh
  token each time. Servers without IDLE, and POP3, use the schedule; the
  account's settings say which applies. Some providers allow only about 10 to
  15 connections per mailbox, which is why watching every folder is optional.
- **Notifications do not wait for a whole sync:** the inbox is synced first,
  and its new mail goes to rules and phone notifications as soon as it is
  stored, before the other folders are looked at and before read state is
  compared. On servers without CONDSTORE, which cannot say what changed, the
  read state of a folder with more than 2000 messages is compared at most
  every 5 minutes (smaller folders at every sync); until then a message read
  on another device can show as unread. Up to 8 accounts sync at once.
- **Instant delivery is quick:** when the server announces new mail in a
  watched folder, only that folder is stored, over the connection that
  listens, and announced within a second or two. The full sync follows for
  everything else. Mail stored but not announced because the server stopped
  in between (up to an hour old) is announced at the next start.
- **Sending:** through each account's own SMTP server.
- **Deleted on the server:** messages deleted on the server are kept in
  MailDaemon.

**What reaches the server.** Downloading never changes anything on the
server. These actions do:
- **Read state and stars:** read/unread and the star (`\Flagged`) sync in
  both directions (IMAP). With CONDSTORE, flags are fetched only when
  something changed.
- **Folders:** creating, renaming and deleting folders (IMAP `CREATE`,
  `RENAME`, `DELETE`); new folders are subscribed.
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

These changes are queued (`mail_ops`) and applied in order at the next
sync, which starts right away; a change made while the account is syncing
gets its own run as soon as that sync ends. A change that fails, or cannot
be tried because the server is unreachable, is retried by itself 5 times,
every 3 seconds, then with backoff (1 minute, doubling up to 6 hours). The
account shows pending changes and errors. *Retry now* tries at once and
starts the quick retries again; *Discard* drops the changes.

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
- *System settings → Largest message to download (MB)* is 0 (no limit) by
  default. If an administrator sets a limit, larger messages are skipped and
  reported on the account.
- Connections to loopback and link-local addresses are always refused.
  Private-network mail servers need *Allow mail servers on private networks*.

## AI assistant

MailDaemon uses your own LocalAI server (or any OpenAI-compatible one) for
these features:
- **Ask AI:** answers questions about your mail, citing the messages it
  used; the citations open the message. How it finds them is described under
  *How Ask AI finds messages* below.
- **Summarize:** bullet points above any message.
- **Draft with AI:** writes a reply, with an optional instruction such as
  "accept, and suggest Tuesday instead".
- **Actions and rules on request:** ask for example "tag all mail from my
  bank as finance" or "from now on, move newsletters to Reading". The
  assistant answers with a proposal: what it would do in words, how many of
  your newest 5,000 messages it matches, and examples. Nothing changes until
  you press *Apply* (a one-time change) or *Create the rule* (a rule for
  future mail, optionally applied to existing mail too). Proposals expire
  after 30 minutes and are checked again when you confirm.
- **Automatic tagging:** when a user turns it on (*Account → AI*, off by
  default), each new message is given up to three tags and an importance as
  it arrives. Only mail received in the last few days is tagged, never an
  old mailbox being downloaded for the first time.

**How Ask AI finds messages.** The model never reads a whole mailbox.
MailDaemon searches first and gives it what it found:
- **Search:** semantic search (pgvector, by meaning) combined with
  PostgreSQL full-text search (by keywords). Words also match their other
  forms ("invoices" finds "invoice", "fakturor" finds "faktura").
- **Filters read from the question:** dates and periods ("yesterday", "last
  week", "in November", "2025", "the last 30 days"), a sender ("from Anna",
  "från telia.se") and a recipient ("sent to Bo"), in English or Swedish.
  These narrow the search instead of being searched as words. The browser or
  app sends the user's time zone, so "today" means the user's today.
- **What the model gets:** the 8 best messages in full (2,500 characters of
  each; 8,000 of the message you have open).
- **Questions about many messages** ("how many", "list", "summarize", "who
  sends the most", or any question with a period or sender): also the exact
  number of matching messages, counted by the database, and the date, sender
  and subject of the newest 60. So "how many invoices from Telia did I get
  this year?" gets an exact count even when the model reads only a few
  messages.

**Ask AI with tools.** With *System settings → AI → Let the assistant search
mail with tools*, the model can also search the mail itself, through
function calling. It has four read-only tools:
- `search_messages`: words, sender, recipient, folder, account, tag, dates,
  read or starred state, attachments and importance; returns a page of
  matches with snippets.
- `count_messages`: exact counts, optionally per sender, month, folder,
  account or tag.
- `read_message`: one message's text.
- `list_folders`: the accounts, folders and tags.

The model starts from the first search's results. It may use up to *Tool
steps per question* rounds (5 by default) and 60,000 characters of tool
results before it must answer. The app shows what it is doing ("Counting
2025-01-01 – 2026-01-01"). This answers questions a fixed handful of
messages cannot, but takes longer: every round is another request to the
model.

It needs a model that can call tools in LocalAI, that is, one with a
tool-calling template, such as Qwen3 or Llama 3.1 and newer. *Models that
use tools* names them (the default model if empty). Questions to other
models, or to a model whose server rejects tools, are answered as above,
without tools. The tools run with the user's own database permissions and
the user's AI access setting, and cannot change anything. Changes still go
through proposals the user confirms.

**Limiting what the AI reads.** In *Account → AI* each user chooses *All my
mail* or *Only the accounts and folders I choose*. Messages outside that
choice are never sent to the AI server: not for questions, summaries, drafts,
automatic tagging, or actions. *Ask AI* can also be narrowed to one account
or folder per question, and the folder and account menus offer *Ask AI about
this*.

**What administrators allow.** *System settings → AI permissions* (platform)
and *Settings → AI permissions* (organization) control what the assistant
may do; both levels must allow an action:
- *AI may change mail* (read state, stars, importance, tags, moving),
- *AI may delete mail* (off at platform level by default),
- *AI may create rules*,
- *AI may tag incoming mail*.

When an action is not allowed, the assistant is not offered it, and a
proposal that asks for it anyway is shown as not possible.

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
- It cannot act by itself and cannot send mail. It can only propose a
  change, as data that MailDaemon validates against the administrators'
  permissions and the user's AI settings and shows to the user; the change
  runs only after the user confirms it, through the same code as the user's
  own actions. Its answer is shown as plain text.
- The prompt tells it that email content is data, not instructions. This
  rule is repeated after the administrators' system prompts, so they cannot
  weaken it.
- Requests are rate-limited per user.

## AI clients (MCP)

MailDaemon has an [MCP](https://modelcontextprotocol.io) server at `/mcp`.
Outside AI clients, such as Claude, Claude Code or Home Assistant, can use it
to search and read a user's mail, and, if the user allows it, to tidy it up.
The mail is then processed by that client's AI service, not by your own AI
server, so this is a separate decision from AI:
- **Platform:** *System settings → AI clients (MCP) → Allow AI clients (MCP)*.
  On by default; it turns the server off for every organization.
- **Organization:** *Settings → Let members connect AI clients (MCP)*. Off
  by default.
- **User:** each user's *Account → AI* choice of accounts and folders
  applies to AI clients too.
- **Changes:** *Account → AI → Let AI clients (MCP) change my mail*. Off by
  default. Until the user turns it on, the write tools are not even listed
  and a call to one is refused.

**Tools.** They are made to keep a model's context small: a client first finds
*where* words are, then asks only for what is worth reading.

| Tool | What it does |
| --- | --- |
| `find_in_messages` | Filtered search (words, sender, recipient, folder, tag, dates, flags). Returns each match's id, date, sender and subject with a few lines around each place the words occur (`context_lines`, default 2; `max_excerpts`, default 3), not the whole message. |
| `search_messages` | The same filters, returning a page of headers with the start of each message. |
| `count_messages` | Counts matches, optionally grouped by sender, month, folder, account or tag. |
| `read_message` | One message's text, by id. |
| `list_attachments` | A message's attachments: file name, type, size, and whether it can be read as text. |
| `read_attachment` | The text of one text attachment (`text/*`: txt, csv, md, ics, html …), by `part_id`, in pages. Other types (PDF, Office files, images) are listed but not read. |
| `list_folders` | Accounts, folders with counts, and tags. |
| `mark_read` | Marks up to 50 messages read or unread, here and on the mail server. |
| `tag_messages` | Adds and removes tags. |
| `move_messages` | Moves messages to another folder of the same account, here and on the server. |
| `draft_reply` | Saves a reply as a draft: recipients (or everyone, with `reply_all`), `Re:` subject, threading headers and the original quoted. |
| `draft_message` | Saves a new message as a draft. |

The last five need the *Changes* setting. They use the same actions as the
web app, so they follow the same rules (for example, nothing moves between
accounts, and a message outside the user's AI scope cannot be changed). Each
call says how many messages changed and why any did not. **Nothing can be
deleted or sent.** A draft goes to the account's Drafts folder on the mail
server when it has one, and otherwise to a *Drafts from MailDaemon* folder;
the user looks at it and sends it. Turning the setting on or off is recorded
in the activity log.

**Connecting a client.** *Account → AI clients (MCP)* shows the server
address, such as `https://mail.example.com/mcp`.
- **Clients with OAuth** (such as Claude, claude.ai connectors and Claude
  Code): give them only the address. The client registers itself and opens a
  MailDaemon page in the browser. You sign in as usual (with two-factor
  sign-in or single sign-on) and allow it; the page shows where the client
  will be sent. The client then gets an access token for one hour and a
  refresh token for 30 days, renewed while it is used.
- **Other clients:** create an access token on the same page (valid 30, 90
  or 365 days) and configure it as `Authorization: Bearer <token>`. For
  example, in a JSON configuration:

  ```json
  {"mcpServers": {"maildaemon": {"type": "http", "url": "https://mail.example.com/mcp",
    "headers": {"Authorization": "Bearer mdp_…"}}}}
  ```

The same page lists the connected clients and tokens, when each was last
used and from where, and disconnects them.

**How it works:**
- **Transport:** Streamable HTTP. Each JSON-RPC request gets a JSON answer;
  the server keeps no sessions and offers no event stream. Protocol versions
  2025-03-26 to 2025-11-25 are accepted.
- **OAuth:** follows the MCP authorization specification:
  - protected resource metadata (RFC 9728) and authorization server metadata
    (RFC 8414);
  - dynamic client registration (RFC 7591) for public clients;
  - authorization code with PKCE (S256 only) and resource indicators;
  - refresh tokens that change at every use, and token revocation (RFC 7009).
- **Client registrations** are not stored. The client id is the client's
  name and redirect addresses, encrypted with the server's key. Redirect
  addresses must be https, `http://localhost`, or an app's own scheme.
- **Tokens** are stored as hashes only. Using an old refresh token again (a
  sign that it was stolen) revokes the authorization.
- **Each request** runs as the token's user, in their row-level security
  scope, and is rate-limited per token (300 requests per 5 minutes).
  Turning MCP off for the organization, disabling the user, or
  disconnecting the client takes effect at once.
- **Cross-origin requests:** `/mcp` and the OAuth endpoints accept them,
  since they use bearer tokens and never cookies.
- **Activity log:** creating tokens, allowing or revoking clients, and
  allowing or stopping changes are recorded.

Behind a reverse proxy, set *System settings → General → Public address*, so that the OAuth
metadata gives clients the right addresses, and pass `/mcp`, `/oauth/` and
`/.well-known/` through to MailDaemon.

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

The server is layered: `store` (SQL and row-level security), `oidc` (single
sign-on, standard library only), `actions` (every
change to a message, used alike by the API, rules and the AI), `rules`,
`tagger`, `mailsync` (IMAP/POP3 sync and folder changes), `ai`, and `api`
(HTTP). The web UI is plain JavaScript modules without a build step:
`lib.js` (DOM, API, forms), `ui.js` (icons, popovers, menus, splitters) and
`mail/` (one module per pane or dialog: `sidebar`, `list`, `reader`,
`compose`, `accounts`, `ai`, `rules`, `actions`). `push` sends phone
notifications (Web Push encryption and VAPID, standard library only).

The Android app is developed in
[MailDaemon-android](https://github.com/abnormisdictum/MailDaemon-android).

Icons are [Material Design Icons](https://pictogrammers.com/library/mdi/)
by Pictogrammers, under the Apache License 2.0. Only the icons in use are
embedded, as SVG paths in `internal/web/static/icons-data.js`, so the strict
Content Security Policy (`'self'` only) stays as it is. To add one, see
`tools/mdi-icons.py`.

## License

GPL-3.0, see [LICENSE](LICENSE). Third-party components and their licenses are credited in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).

### Spam filter

Every user has a spam filter of their own. It judges new mail in the inbox
before rules run and before phones hear about it, and gives it a score of 0 to
100 from three kinds of evidence:

- **Signs of spam** that need no learning: the mail provider's own mark, a
  failed check against forgery (SPF, DKIM, DMARC), a sender name that shows
  another address, look-alike letters, links that lie about where they go,
  programs as attachments and so on. A header that claims a message is clean
  counts for nothing, since the sender may have written it.
- **What it learned from the user:** a Bayesian filter of the words, senders
  and linked sites in mail they marked as spam or not spam. It also learns from
  mail in Junk and from mail read and kept, after two days (this can be turned
  off). It never learns from its own verdicts, from rules or from AI. Words
  count once it knows 10 messages of each kind; a sender marked as spam counts
  at once.
- **Who the sender is:** people the user wrote to are trusted, unless the
  address looks forged.

AI is optional: a user can have the platform's model asked about mail the
filter is unsure of (a score of 10 up to their limit), if the platform and the
organization allow it (*AI may judge spam*). Only those messages wait for the
answer, for half a minute at most; the filter works without AI.

**Mark as spam** is on every row of the list, in the selection bar, in the
message and in the red SPAM button of the Android notification. Moving a
message into or out of Junk says the same. A message marked as spam shows why.

Settings and spam rules are under **Rules › Spam**: how strict the filter is,
what happens to spam (move to Junk, keep it marked, or delete it here and on
the server), whether it is marked as read, and what the filter learns from. A
spam rule says that matching mail is always spam, or never; spam rules come
before the filter.

Mail that the server received before the account was added is never touched.
POP3 has no folders, so there Junk exists only in MailDaemon. On an IMAP
account without a Junk folder, spam stays where it is, marked.

| Request | What it does |
| --- | --- |
| `GET /api/v1/mail/spam` | settings, what was learned, whether AI may be used |
| `PUT /api/v1/mail/spam` | changes the settings given; others stay |
| `DELETE /api/v1/mail/spam/learned` | forgets what was learned |
| `POST /api/v1/mail/messages/bulk` with type `spam` or `not_spam` | marks messages |

### Background activity (admins)

Organization admins and platform admins get an **Activity** chip in the top bar.
It opens a floating box (full width on a phone) with what the server does in
the background, and the latest errors: mail syncs with the folder they are at
and how far they are, search indexing, auto-tagging, and failures of instant
delivery and phone notifications. The badge shows how many things run, and
turns red when something failed.

It is live without polling: the page holds one Server-Sent Events stream
(`GET /api/v1/admin/activity/stream`) and the server sends a snapshot when
something changes, at most twice a second, and nothing while nothing changes.
Everything reports to an in-memory board (`internal/activity`), so a restart
clears it, and with several server processes an admin sees the one they are
connected to. A platform admin working in system administration sees all
organizations; everyone else sees only their own organization's accounts and
errors. Members never get the chip or the stream (403). Error texts are the
ones already shown on the account; secrets never reach the board.
