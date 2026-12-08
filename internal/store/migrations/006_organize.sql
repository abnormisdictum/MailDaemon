-- Organizing mail: stars, importance, tags, rules and per-user preferences.

-- starred mirrors the IMAP \Flagged flag and is written back to the server.
-- importance (-1 low, 0 normal, 1 high) and tags are kept in MailDaemon.
-- ai_tagged records that automatic AI tagging has looked at the message.
ALTER TABLE messages
  ADD COLUMN starred    boolean  NOT NULL DEFAULT false,
  ADD COLUMN importance smallint NOT NULL DEFAULT 0 CHECK (importance BETWEEN -1 AND 1),
  ADD COLUMN tags       text[]   NOT NULL DEFAULT '{}',
  ADD COLUMN ai_tagged  boolean  NOT NULL DEFAULT false;
UPDATE messages SET starred = true WHERE '\Flagged' = ANY (flags);
-- Importance the sender set (X-Priority 1-2 high, 4-5 low; Importance: high/low).
UPDATE messages m SET importance = v.imp FROM (
  SELECT h.message_id, CASE
    WHEN lower(h.name) = 'x-priority' AND btrim(h.value) ~ '^[12]' THEN 1
    WHEN lower(h.name) = 'x-priority' AND btrim(h.value) ~ '^[45]' THEN -1
    WHEN lower(h.name) = 'importance' AND lower(btrim(h.value)) = 'high' THEN 1
    WHEN lower(h.name) = 'importance' AND lower(btrim(h.value)) = 'low' THEN -1 ELSE 0 END AS imp
  FROM message_headers h JOIN message_parts p ON p.id = h.part_id
  WHERE p.path = '' AND lower(h.name) IN ('x-priority', 'importance')) v
WHERE m.id = v.message_id AND v.imp <> 0;
CREATE INDEX messages_user_starred_idx ON messages (user_id, sort_date DESC) WHERE starred;
CREATE INDEX messages_tags_idx ON messages USING gin (tags);
CREATE INDEX messages_account_sha_idx ON messages (account_id, sha256); -- All Mail de-duplication
CREATE INDEX messages_ai_untagged_idx ON messages (user_id, received_at) WHERE NOT ai_tagged;

-- Star changes are written back like read state.
ALTER TABLE mail_ops DROP CONSTRAINT mail_ops_kind_check;
ALTER TABLE mail_ops ADD CONSTRAINT mail_ops_kind_check
  CHECK (kind IN ('seen', 'unseen', 'flag', 'unflag', 'delete', 'move', 'append'));

-- Per-user preferences, per organization (a platform administrator can
-- belong to several).
CREATE TABLE user_prefs (
  user_id            uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  tenant_id          uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
  ai_auto_tag        boolean NOT NULL DEFAULT false, -- tag and rate new mail with AI
  ai_scope_accounts  uuid[]  NOT NULL DEFAULT '{}',  -- AI may use these accounts...
  ai_scope_mailboxes uuid[]  NOT NULL DEFAULT '{}',  -- ...and these folders; both empty: all mail
  updated_at         timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, tenant_id)
);

-- Rules sort incoming mail, in position order. conditions and actions are
-- JSON arrays validated by the rules package.
CREATE TABLE rules (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  tenant_id   uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
  user_id     uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  account_id  uuid REFERENCES mail_accounts (id) ON DELETE CASCADE, -- NULL: every account
  name        text NOT NULL,
  enabled     boolean NOT NULL DEFAULT true,
  position    int NOT NULL DEFAULT 0,
  match_all   boolean NOT NULL DEFAULT true,   -- all conditions (true) or any (false)
  conditions  jsonb NOT NULL DEFAULT '[]',
  actions     jsonb NOT NULL DEFAULT '[]',
  stop        boolean NOT NULL DEFAULT false,  -- later rules are skipped after this one matches
  created_by  text NOT NULL DEFAULT 'user' CHECK (created_by IN ('user', 'ai')),
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX rules_user_idx ON rules (user_id, position);

ALTER TABLE user_prefs ENABLE ROW LEVEL SECURITY;
ALTER TABLE user_prefs FORCE ROW LEVEL SECURITY;
ALTER TABLE rules      ENABLE ROW LEVEL SECURITY;
ALTER TABLE rules      FORCE ROW LEVEL SECURITY;
CREATE POLICY owner ON user_prefs USING (app_owner_allows(tenant_id, user_id)) WITH CHECK (app_owner_allows(tenant_id, user_id));
CREATE POLICY owner ON rules      USING (app_owner_allows(tenant_id, user_id)) WITH CHECK (app_owner_allows(tenant_id, user_id));
