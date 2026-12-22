-- The spam filter.

-- spam: the message counts as spam. spam_by says who decided: 'filter',
-- 'rule' or 'user' ('' when nobody did). spam_score is the filter's score
-- (0 to 100; NULL when it did not look) and spam_reasons why, for the user.
-- spam_learned is what the message taught the filter: 1 spam, -1 good mail.
ALTER TABLE messages
  ADD COLUMN spam         boolean  NOT NULL DEFAULT false,
  ADD COLUMN spam_by      text     NOT NULL DEFAULT '' CHECK (spam_by IN ('', 'filter', 'rule', 'user')),
  ADD COLUMN spam_score   smallint,
  ADD COLUMN spam_reasons text[]   NOT NULL DEFAULT '{}',
  ADD COLUMN spam_learned smallint NOT NULL DEFAULT 0 CHECK (spam_learned BETWEEN -1 AND 1);
CREATE INDEX messages_spam_unlearned_idx ON messages (user_id, received_at DESC) WHERE spam_learned = 0;

-- Each user's own filter settings, and how many messages theirs learned.
CREATE TABLE spam_settings (
  user_id       uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  tenant_id     uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
  enabled       boolean NOT NULL DEFAULT true,
  threshold     int     NOT NULL DEFAULT 90 CHECK (threshold BETWEEN 50 AND 99), -- this score or more is spam
  action        text    NOT NULL DEFAULT 'junk' CHECK (action IN ('junk', 'keep', 'delete')),
  mark_read     boolean NOT NULL DEFAULT false,
  trust_known   boolean NOT NULL DEFAULT true,   -- people the user wrote to are trusted
  learn_folders boolean NOT NULL DEFAULT true,   -- also learn from the Junk folder and from mail read and kept
  use_ai        boolean NOT NULL DEFAULT false,
  learned_spam  int     NOT NULL DEFAULT 0,
  learned_good  int     NOT NULL DEFAULT 0,
  updated_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, tenant_id)
);

-- In how many spam and good messages of a user each feature (a word, a
-- sender, a linked site) was seen.
CREATE TABLE spam_tokens (
  user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  tenant_id  uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
  token      text NOT NULL,
  spam       int  NOT NULL DEFAULT 0,
  good       int  NOT NULL DEFAULT 0,
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, tenant_id, token)
);

ALTER TABLE spam_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE spam_settings FORCE ROW LEVEL SECURITY;
ALTER TABLE spam_tokens   ENABLE ROW LEVEL SECURITY;
ALTER TABLE spam_tokens   FORCE ROW LEVEL SECURITY;
CREATE POLICY owner ON spam_settings USING (app_owner_allows(tenant_id, user_id)) WITH CHECK (app_owner_allows(tenant_id, user_id));
CREATE POLICY owner ON spam_tokens   USING (app_owner_allows(tenant_id, user_id)) WITH CHECK (app_owner_allows(tenant_id, user_id));
