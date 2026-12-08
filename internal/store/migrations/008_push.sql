-- Push notifications to phones through UnifiedPush.

-- A phone (app installation) that receives notifications. The endpoint is
-- the push gateway URL its UnifiedPush distributor (such as ntfy) gave it;
-- p256dh and auth are its Web Push keys (RFC 8291), so the gateway cannot
-- read the notifications.
CREATE TABLE push_devices (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  tenant_id     uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  user_id       uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name          text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  endpoint      text NOT NULL CHECK (length(endpoint) BETWEEN 1 AND 2048),
  p256dh        text NOT NULL CHECK (length(p256dh) BETWEEN 1 AND 200),
  auth          text NOT NULL CHECK (length(auth) BETWEEN 1 AND 100),
  only_important boolean NOT NULL DEFAULT false,
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now(),
  last_sent_at  timestamptz,
  last_error    text NOT NULL DEFAULT '',
  failures      int NOT NULL DEFAULT 0,
  UNIQUE (user_id, endpoint)
);
CREATE INDEX push_devices_user_idx ON push_devices (user_id);
ALTER TABLE push_devices ENABLE ROW LEVEL SECURITY;
ALTER TABLE push_devices FORCE ROW LEVEL SECURITY;
CREATE POLICY owner ON push_devices USING (app_owner_allows(tenant_id, user_id)) WITH CHECK (app_owner_allows(tenant_id, user_id));

-- Keys of this MailDaemon instance, sealed with the data directory's key
-- (the VAPID key that signs push messages). System scope only.
CREATE TABLE instance_keys (
  name       text PRIMARY KEY,
  sealed     text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE instance_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE instance_keys FORCE ROW LEVEL SECURITY;
CREATE POLICY system ON instance_keys USING (app_scope_allows(NULL)) WITH CHECK (app_scope_allows(NULL));
