-- Mail accounts and losslessly stored messages.
--
-- Losslessness: messages.raw holds the exact bytes received from the server.
-- Every other mail table is derived from it:
--   message_headers   every header field of every MIME part, in order,
--                     duplicates included, with its exact raw bytes
--   message_parts     every MIME entity with byte offsets into raw, all
--                     Content-Type / Content-Disposition parameters, and the
--                     transfer-decoded content (attachments live here)
--   message_addresses parsed address headers, for search
-- Problems found while parsing are stored in parse_errors / errors next to
-- the data; a malformed message is never rejected or dropped.
--
-- Mail is private to its owner: these tables are visible only in the owner's
-- 'user' scope (or 'system' scope for the background sync), not to
-- organization administrators.

CREATE FUNCTION app_owner_allows(row_tenant uuid, row_user uuid) RETURNS boolean
LANGUAGE sql STABLE AS $$
  SELECT current_setting('app.scope', true) = 'system'
      OR (current_setting('app.scope', true) = 'user'
          AND row_tenant = nullif(current_setting('app.tenant_id', true), '')::uuid
          AND row_user = nullif(current_setting('app.user_id', true), '')::uuid)
$$;

CREATE TABLE mail_accounts (
  id                    uuid PRIMARY KEY,
  tenant_id             uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
  user_id               uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  name                  text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  sender_name           text NOT NULL DEFAULT '',
  email                 text NOT NULL,
  in_protocol           text NOT NULL CHECK (in_protocol IN ('imap', 'pop3')),
  in_host               text NOT NULL,
  in_port               int  NOT NULL CHECK (in_port BETWEEN 1 AND 65535),
  in_security           text NOT NULL CHECK (in_security IN ('tls', 'starttls', 'none')),
  in_username           text NOT NULL,
  in_password           text NOT NULL, -- encrypted (seal package)
  smtp_host             text NOT NULL,
  smtp_port             int  NOT NULL CHECK (smtp_port BETWEEN 1 AND 65535),
  smtp_security         text NOT NULL CHECK (smtp_security IN ('tls', 'starttls', 'none')),
  smtp_username         text NOT NULL,
  smtp_password         text NOT NULL, -- encrypted (seal package)
  sync_enabled          boolean NOT NULL DEFAULT true,
  sync_interval_minutes int NOT NULL DEFAULT 5 CHECK (sync_interval_minutes BETWEEN 1 AND 1440),
  sync_requested        boolean NOT NULL DEFAULT true,
  last_sync_at          timestamptz,
  last_sync_ok_at       timestamptz,
  last_sync_error       text NOT NULL DEFAULT '',
  created_at            timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX mail_accounts_user_idx ON mail_accounts (user_id);

CREATE TABLE mailboxes (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  tenant_id   uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
  user_id     uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  account_id  uuid NOT NULL REFERENCES mail_accounts (id) ON DELETE CASCADE,
  remote_name text NOT NULL,             -- the name the server uses (IMAP: modified UTF-7)
  name        text NOT NULL,             -- decoded for display
  delimiter   text NOT NULL DEFAULT '',
  attributes  text[] NOT NULL DEFAULT '{}',
  role        text NOT NULL DEFAULT '',  -- inbox, sent, drafts, trash, junk, archive
  local       boolean NOT NULL DEFAULT false, -- exists only in MailDaemon
  uidvalidity bigint NOT NULL DEFAULT 0,
  last_uid    bigint NOT NULL DEFAULT 0,
  created_at  timestamptz NOT NULL DEFAULT now(),
  UNIQUE (account_id, remote_name)
);

CREATE TABLE messages (
  id              uuid PRIMARY KEY,
  tenant_id       uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
  user_id         uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  account_id      uuid NOT NULL REFERENCES mail_accounts (id) ON DELETE CASCADE,
  mailbox_id      uuid NOT NULL REFERENCES mailboxes (id) ON DELETE CASCADE,
  remote_uid      bigint,  -- IMAP UID
  pop3_uidl       text,    -- POP3 unique id
  raw             bytea NOT NULL,  -- the exact message bytes: the source of truth
  size            int NOT NULL,
  sha256          bytea NOT NULL,
  internal_date   timestamptz,     -- IMAP INTERNALDATE
  received_at     timestamptz NOT NULL DEFAULT now(),
  flags           text[] NOT NULL DEFAULT '{}', -- IMAP flags at download time
  seen            boolean NOT NULL DEFAULT false,
  -- Derived for listing and search.
  message_id      text NOT NULL DEFAULT '',
  in_reply_to     text NOT NULL DEFAULT '',
  refs            text NOT NULL DEFAULT '',
  subject         text NOT NULL DEFAULT '',
  from_name       text NOT NULL DEFAULT '',
  from_address    text NOT NULL DEFAULT '',
  date            timestamptz,     -- Date header; NULL if absent or unparsable
  sort_date       timestamptz NOT NULL,
  snippet         text NOT NULL DEFAULT '',
  text_body       text NOT NULL DEFAULT '',
  has_attachments boolean NOT NULL DEFAULT false,
  parse_errors    text[] NOT NULL DEFAULT '{}'
);
CREATE UNIQUE INDEX messages_uid_key  ON messages (mailbox_id, remote_uid) WHERE remote_uid IS NOT NULL;
CREATE UNIQUE INDEX messages_uidl_key ON messages (mailbox_id, pop3_uidl)  WHERE pop3_uidl IS NOT NULL;
CREATE INDEX messages_mailbox_sort_idx ON messages (mailbox_id, sort_date DESC, id DESC);
CREATE INDEX messages_user_sort_idx    ON messages (user_id, sort_date DESC, id DESC);
CREATE INDEX messages_sha_idx          ON messages (mailbox_id, sha256);

CREATE TABLE message_parts (
  id                 uuid PRIMARY KEY,
  message_id         uuid NOT NULL REFERENCES messages (id) ON DELETE CASCADE,
  tenant_id          uuid NOT NULL,
  user_id            uuid NOT NULL,
  parent_id          uuid REFERENCES message_parts (id) ON DELETE CASCADE,
  position           int NOT NULL,   -- order among siblings, from 0
  path               text NOT NULL,  -- '' for the message itself, then '1', '1.2', ...
  content_type       text NOT NULL,
  content_type_params jsonb NOT NULL DEFAULT '{}',
  disposition        text NOT NULL DEFAULT '',
  disposition_params jsonb NOT NULL DEFAULT '{}',
  filename           text NOT NULL DEFAULT '',
  content_id         text NOT NULL DEFAULT '',
  description        text NOT NULL DEFAULT '',
  transfer_encoding  text NOT NULL DEFAULT '',
  charset            text NOT NULL DEFAULT '',
  raw_start          int NOT NULL,   -- byte offsets into messages.raw
  body_start         int NOT NULL,
  raw_end            int NOT NULL,
  multipart          boolean NOT NULL DEFAULT false,
  preamble           bytea,
  epilogue           bytea,
  content            bytea,          -- leaf parts: body after transfer decoding
  content_size       int NOT NULL DEFAULT 0,
  content_sha256     bytea,
  text               text,           -- text parts: content as UTF-8
  errors             text[] NOT NULL DEFAULT '{}'
);
CREATE INDEX message_parts_message_idx ON message_parts (message_id, path);

CREATE TABLE message_headers (
  part_id    uuid NOT NULL REFERENCES message_parts (id) ON DELETE CASCADE,
  position   int NOT NULL,  -- order within the part's header, from 0
  message_id uuid NOT NULL REFERENCES messages (id) ON DELETE CASCADE,
  tenant_id  uuid NOT NULL,
  user_id    uuid NOT NULL,
  name       text NOT NULL, -- as written
  value      text NOT NULL, -- unfolded and decoded
  raw        bytea NOT NULL, -- the complete field exactly as received
  PRIMARY KEY (part_id, position)
);
CREATE INDEX message_headers_name_idx ON message_headers (message_id, lower(name));

CREATE TABLE message_addresses (
  message_id uuid NOT NULL REFERENCES messages (id) ON DELETE CASCADE,
  field      text NOT NULL,  -- from, sender, reply-to, to, cc, bcc
  position   int NOT NULL,
  tenant_id  uuid NOT NULL,
  user_id    uuid NOT NULL,
  name       text NOT NULL DEFAULT '',
  address    text NOT NULL DEFAULT '',
  PRIMARY KEY (message_id, field, position)
);
CREATE INDEX message_addresses_addr_idx ON message_addresses (user_id, lower(address));

ALTER TABLE mail_accounts     ENABLE ROW LEVEL SECURITY;
ALTER TABLE mail_accounts     FORCE ROW LEVEL SECURITY;
ALTER TABLE mailboxes         ENABLE ROW LEVEL SECURITY;
ALTER TABLE mailboxes         FORCE ROW LEVEL SECURITY;
ALTER TABLE messages          ENABLE ROW LEVEL SECURITY;
ALTER TABLE messages          FORCE ROW LEVEL SECURITY;
ALTER TABLE message_parts     ENABLE ROW LEVEL SECURITY;
ALTER TABLE message_parts     FORCE ROW LEVEL SECURITY;
ALTER TABLE message_headers   ENABLE ROW LEVEL SECURITY;
ALTER TABLE message_headers   FORCE ROW LEVEL SECURITY;
ALTER TABLE message_addresses ENABLE ROW LEVEL SECURITY;
ALTER TABLE message_addresses FORCE ROW LEVEL SECURITY;

CREATE POLICY owner ON mail_accounts     USING (app_owner_allows(tenant_id, user_id)) WITH CHECK (app_owner_allows(tenant_id, user_id));
CREATE POLICY owner ON mailboxes         USING (app_owner_allows(tenant_id, user_id)) WITH CHECK (app_owner_allows(tenant_id, user_id));
CREATE POLICY owner ON messages          USING (app_owner_allows(tenant_id, user_id)) WITH CHECK (app_owner_allows(tenant_id, user_id));
CREATE POLICY owner ON message_parts     USING (app_owner_allows(tenant_id, user_id)) WITH CHECK (app_owner_allows(tenant_id, user_id));
CREATE POLICY owner ON message_headers   USING (app_owner_allows(tenant_id, user_id)) WITH CHECK (app_owner_allows(tenant_id, user_id));
CREATE POLICY owner ON message_addresses USING (app_owner_allows(tenant_id, user_id)) WITH CHECK (app_owner_allows(tenant_id, user_id));
