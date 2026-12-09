-- Whether MailDaemon created (reserved) a phone's topic on its push gateway,
-- and why not, in words for the user.
ALTER TABLE push_devices
  ADD COLUMN topic_status text NOT NULL DEFAULT '',
  ADD COLUMN topic_note   text NOT NULL DEFAULT '';
