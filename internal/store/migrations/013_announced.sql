-- When rules and notifications were told about a downloaded message. A
-- message that is stored but never announced (the server stopped in between)
-- is announced at the next start. Messages that exist now count as announced;
-- the default is dropped afterwards so new ones start without it.
ALTER TABLE messages ADD COLUMN announced_at timestamptz DEFAULT now();
ALTER TABLE messages ALTER COLUMN announced_at SET DEFAULT NULL;
