-- Single sign-on (OIDC) per organization.

-- A user's account at the organization's identity provider, linked at
-- their first sign-in there. The pair identifies them even if their email
-- address changes at the provider.
ALTER TABLE users
  ADD COLUMN oidc_issuer  text,
  ADD COLUMN oidc_subject text,
  ADD CONSTRAINT users_oidc_pair CHECK ((oidc_issuer IS NULL) = (oidc_subject IS NULL));
CREATE UNIQUE INDEX users_oidc_key ON users (tenant_id, oidc_issuer, oidc_subject) WHERE oidc_subject IS NOT NULL;

-- Sessions started through the identity provider, whose two-factor sign-in
-- is up to the provider.
ALTER TABLE sessions ADD COLUMN sso boolean NOT NULL DEFAULT false;
