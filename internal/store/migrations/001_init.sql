-- Tenants, users, sessions, settings and audit log, with row-level security.
--
-- Every request runs in a transaction that sets two variables:
--   app.scope     'system' (platform-wide work) or 'tenant'
--   app.tenant_id the tenant's id when app.scope = 'tenant'
-- The policies below hide every row outside the current tenant, so a query
-- that forgets a tenant filter returns nothing instead of another tenant's data.

CREATE FUNCTION app_scope_allows(row_tenant uuid) RETURNS boolean
LANGUAGE sql STABLE AS $$
  SELECT current_setting('app.scope', true) = 'system'
      OR (row_tenant IS NOT NULL
          AND current_setting('app.scope', true) = 'tenant'
          AND row_tenant = nullif(current_setting('app.tenant_id', true), '')::uuid)
$$;

CREATE TABLE tenants (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name       text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  disabled   boolean NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX tenants_name_key ON tenants (lower(name));

CREATE TABLE users (
  id                   uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  tenant_id            uuid REFERENCES tenants (id) ON DELETE CASCADE,
  email                text NOT NULL CHECK (length(email) BETWEEN 3 AND 254),
  name                 text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  role                 text NOT NULL CHECK (role IN ('platform_admin', 'tenant_admin', 'user')),
  password_hash        text NOT NULL,
  disabled             boolean NOT NULL DEFAULT false,
  must_change_password boolean NOT NULL DEFAULT false,
  created_at           timestamptz NOT NULL DEFAULT now(),
  updated_at           timestamptz NOT NULL DEFAULT now(),
  -- Platform admins belong to no tenant; everyone else belongs to exactly one.
  CHECK ((role = 'platform_admin') = (tenant_id IS NULL))
);
CREATE UNIQUE INDEX users_email_key ON users (lower(email));
CREATE INDEX users_tenant_idx ON users (tenant_id);

CREATE TABLE sessions (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id      uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  tenant_id    uuid REFERENCES tenants (id) ON DELETE CASCADE,
  token_hash   bytea NOT NULL UNIQUE,
  ip           text NOT NULL DEFAULT '',
  user_agent   text NOT NULL DEFAULT '',
  created_at   timestamptz NOT NULL DEFAULT now(),
  last_seen_at timestamptz NOT NULL DEFAULT now(),
  expires_at   timestamptz NOT NULL
);
CREATE INDEX sessions_user_idx ON sessions (user_id);

CREATE TABLE settings (
  tenant_id  uuid REFERENCES tenants (id) ON DELETE CASCADE, -- NULL: platform setting
  key        text NOT NULL,
  value      jsonb NOT NULL,
  updated_by uuid REFERENCES users (id) ON DELETE SET NULL,
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX settings_key ON settings (coalesce(tenant_id, '00000000-0000-0000-0000-000000000000'), key);

CREATE TABLE audit_log (
  id          bigserial PRIMARY KEY,
  tenant_id   uuid REFERENCES tenants (id) ON DELETE CASCADE, -- NULL: platform event
  actor_id    uuid,
  actor_email text NOT NULL DEFAULT '',
  action      text NOT NULL,
  detail      text NOT NULL DEFAULT '',
  ip          text NOT NULL DEFAULT '',
  at          timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX audit_log_tenant_at_idx ON audit_log (tenant_id, at DESC);

ALTER TABLE tenants   ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenants   FORCE ROW LEVEL SECURITY;
ALTER TABLE users     ENABLE ROW LEVEL SECURITY;
ALTER TABLE users     FORCE ROW LEVEL SECURITY;
ALTER TABLE sessions  ENABLE ROW LEVEL SECURITY;
ALTER TABLE sessions  FORCE ROW LEVEL SECURITY;
ALTER TABLE settings  ENABLE ROW LEVEL SECURITY;
ALTER TABLE settings  FORCE ROW LEVEL SECURITY;
ALTER TABLE audit_log ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit_log FORCE ROW LEVEL SECURITY;

CREATE POLICY scope ON tenants   USING (app_scope_allows(id))        WITH CHECK (app_scope_allows(id));
CREATE POLICY scope ON users     USING (app_scope_allows(tenant_id)) WITH CHECK (app_scope_allows(tenant_id));
CREATE POLICY scope ON sessions  USING (app_scope_allows(tenant_id)) WITH CHECK (app_scope_allows(tenant_id));
CREATE POLICY scope ON settings  USING (app_scope_allows(tenant_id)) WITH CHECK (app_scope_allows(tenant_id));
CREATE POLICY scope ON audit_log USING (app_scope_allows(tenant_id)) WITH CHECK (app_scope_allows(tenant_id));
