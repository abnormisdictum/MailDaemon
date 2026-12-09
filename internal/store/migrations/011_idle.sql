-- Instant delivery: whether MailDaemon keeps IMAP connections open (IDLE) so
-- that new mail arrives at once, and which folders it watches.
ALTER TABLE mail_accounts
  ADD COLUMN idle_mode text NOT NULL DEFAULT 'inbox' CHECK (idle_mode IN ('off', 'inbox', 'all'));
