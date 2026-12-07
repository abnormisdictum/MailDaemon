-- Microsoft sign-in, changes written back to the server, and deletion tombstones.

ALTER TABLE mail_accounts
  ADD COLUMN auth_method text NOT NULL DEFAULT 'password' CHECK (auth_method IN ('password', 'oauth_microsoft')),
  ADD COLUMN oauth_refresh_token text NOT NULL DEFAULT '', -- encrypted
  ADD COLUMN oauth_access_token  text NOT NULL DEFAULT '', -- encrypted
  ADD COLUMN oauth_expires_at    timestamptz,
  ADD COLUMN save_sent_to_server boolean NOT NULL DEFAULT false;

-- IMAP CONDSTORE: when the mailbox's HIGHESTMODSEQ is unchanged, no flag changed.
ALTER TABLE mailboxes ADD COLUMN highest_modseq bigint NOT NULL DEFAULT 0;

-- Changes made in MailDaemon that must be applied on the server. The sync
-- worker applies them in order and retries failures with backoff.
CREATE TABLE mail_ops (
  id               bigserial PRIMARY KEY,
  tenant_id        uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
  user_id          uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  account_id       uuid NOT NULL REFERENCES mail_accounts (id) ON DELETE CASCADE,
  kind             text NOT NULL CHECK (kind IN ('seen', 'unseen', 'delete', 'move', 'append')),
  message_id       uuid,           -- the local message, if it still exists
  mailbox          text NOT NULL,  -- remote mailbox the operation acts in
  remote_uid       bigint,         -- IMAP UID in that mailbox
  pop3_uidl        text,           -- POP3 unique id (delete only)
  target           text NOT NULL DEFAULT '', -- move: destination mailbox
  raw              bytea,          -- append: the message to upload
  attempts         int NOT NULL DEFAULT 0,
  last_error       text NOT NULL DEFAULT '',
  next_attempt_at  timestamptz NOT NULL DEFAULT now(),
  created_at       timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX mail_ops_account_idx ON mail_ops (account_id, id);
CREATE INDEX mail_ops_message_idx ON mail_ops (message_id);

-- Messages deleted in MailDaemon. Identifiers only, no content: they stop a
-- message that is still on the server from being downloaded again.
CREATE TABLE message_tombstones (
  account_id uuid NOT NULL REFERENCES mail_accounts (id) ON DELETE CASCADE,
  mailbox_id uuid NOT NULL REFERENCES mailboxes (id) ON DELETE CASCADE,
  tenant_id  uuid NOT NULL,
  user_id    uuid NOT NULL,
  remote_uid bigint,
  pop3_uidl  text,
  sha256     bytea NOT NULL,
  deleted_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX message_tombstones_sha_idx  ON message_tombstones (account_id, sha256);
CREATE INDEX message_tombstones_uidl_idx ON message_tombstones (mailbox_id, pop3_uidl);

ALTER TABLE mail_ops           ENABLE ROW LEVEL SECURITY;
ALTER TABLE mail_ops           FORCE ROW LEVEL SECURITY;
ALTER TABLE message_tombstones ENABLE ROW LEVEL SECURITY;
ALTER TABLE message_tombstones FORCE ROW LEVEL SECURITY;
CREATE POLICY owner ON mail_ops           USING (app_owner_allows(tenant_id, user_id)) WITH CHECK (app_owner_allows(tenant_id, user_id));
CREATE POLICY owner ON message_tombstones USING (app_owner_allows(tenant_id, user_id)) WITH CHECK (app_owner_allows(tenant_id, user_id));
