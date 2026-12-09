-- Access for outside AI clients to MailDaemon's MCP server: personal access
-- tokens, and OAuth authorizations of clients such as Claude. Tokens are
-- stored as SHA-256 hashes only. An OAuth grant has a short-lived access
-- token and a refresh token that changes at every use; the previous one is
-- kept so that its reuse (a sign of theft) revokes the grant.
CREATE TABLE mcp_grants (
  id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  tenant_id        uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  user_id          uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  kind             text NOT NULL CHECK (kind IN ('token', 'oauth')),
  name             text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  client_key       text NOT NULL DEFAULT '',  -- SHA-256 of the OAuth client id
  redirect_uri     text NOT NULL DEFAULT '',
  access_hash      bytea NOT NULL UNIQUE,
  access_expires   timestamptz NOT NULL,
  refresh_hash     bytea UNIQUE,
  refresh_expires  timestamptz,
  prev_refresh_hash bytea,
  created_at       timestamptz NOT NULL DEFAULT now(),
  last_used_at     timestamptz,
  last_ip          text NOT NULL DEFAULT ''
);
CREATE INDEX mcp_grants_user_idx ON mcp_grants (user_id);
CREATE INDEX mcp_grants_prev_idx ON mcp_grants (prev_refresh_hash) WHERE prev_refresh_hash IS NOT NULL;
ALTER TABLE mcp_grants ENABLE ROW LEVEL SECURITY;
ALTER TABLE mcp_grants FORCE ROW LEVEL SECURITY;
CREATE POLICY owner ON mcp_grants USING (app_owner_allows(tenant_id, user_id)) WITH CHECK (app_owner_allows(tenant_id, user_id));
