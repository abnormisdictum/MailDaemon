-- Two-factor authentication, passkeys, and organization memberships for
-- platform administrators.

-- Authenticator-app (TOTP) secret, encrypted; recovery codes, hashed.
ALTER TABLE users
  ADD COLUMN totp_secret     text NOT NULL DEFAULT '',
  ADD COLUMN totp_enabled    boolean NOT NULL DEFAULT false,
  ADD COLUMN totp_last_step  bigint NOT NULL DEFAULT 0, -- rejects reuse of a code
  ADD COLUMN recovery_codes  text[] NOT NULL DEFAULT '{}';

-- Passkeys (WebAuthn credentials). tenant_id copies the user's tenant for
-- row-level security; it is NULL for platform administrators.
CREATE TABLE passkeys (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id       uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  tenant_id     uuid REFERENCES tenants (id) ON DELETE CASCADE,
  credential_id bytea NOT NULL UNIQUE,
  public_key    bytea NOT NULL, -- COSE key
  sign_count    bigint NOT NULL DEFAULT 0,
  name          text NOT NULL,
  created_at    timestamptz NOT NULL DEFAULT now(),
  last_used_at  timestamptz
);
CREATE INDEX passkeys_user_idx ON passkeys (user_id);
ALTER TABLE passkeys ENABLE ROW LEVEL SECURITY;
ALTER TABLE passkeys FORCE ROW LEVEL SECURITY;
CREATE POLICY scope ON passkeys USING (app_scope_allows(tenant_id)) WITH CHECK (app_scope_allows(tenant_id));

-- A platform administrator can join organizations, as a member or as an
-- administrator, with their own mailboxes in each.
CREATE TABLE admin_memberships (
  user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  tenant_id  uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
  role       text NOT NULL CHECK (role IN ('tenant_admin', 'user')),
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, tenant_id)
);
ALTER TABLE admin_memberships ENABLE ROW LEVEL SECURITY;
ALTER TABLE admin_memberships FORCE ROW LEVEL SECURITY;
CREATE POLICY scope ON admin_memberships USING (app_scope_allows(tenant_id)) WITH CHECK (app_scope_allows(tenant_id));

-- The organization a platform administrator's session works in (NULL:
-- system administration). Separate from tenant_id, which row-level security
-- uses, so deleting an organization does not sign its visitors out.
ALTER TABLE sessions ADD COLUMN context_tenant_id uuid REFERENCES tenants (id) ON DELETE SET NULL;
