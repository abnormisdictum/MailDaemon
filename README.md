# MailDaemon

A self-hosted, multi-tenant email server and archive written in Go. All mail
lives in PostgreSQL, the system is configured through its REST API and admin
interface, and plugins plus a LocalAI assistant integration extend it.

> **Status:** early skeleton. The server currently exposes health endpoints
> only; the mail, API and plugin layers come next.

## Principles

- **KISS:** one static binary and one database. No Redis, no search cluster.
- **Least privilege:** the app runs as a non-root user on a read-only
  filesystem with no Linux capabilities. It holds only a restricted database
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
curl http://127.0.0.1:8080/readyz
```

Requires Docker Compose 2.23.1 or newer. The service binds to
`127.0.0.1:8080`; put a TLS reverse proxy in front of it to expose it.

The database init step runs only on the first start with an empty volume. If
it failed, for example because a password was missing, fix `.env` and recreate
the volume: `docker compose down -v && docker compose up -d`. This deletes all
data.

## Security model of the deployment

| | app | db |
|---|---|---|
| Image | distroless static, no shell | pgvector/pgvector (Postgres 18) |
| User | 65532 (non-root) | postgres (the entrypoint drops root) |
| Root filesystem | read-only | read-only |
| Capabilities | none | only those the entrypoint needs to drop privileges |
| Credentials | DB password as a secret file only | superuser + app role password (init only) |
| Network | internal backend + outbound egress | internal backend only, no internet |
| Published ports | 127.0.0.1:8080 | none |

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
