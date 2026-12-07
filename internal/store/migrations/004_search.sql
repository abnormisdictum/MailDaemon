-- Full-text search over subject, sender and text, used by the AI assistant
-- to find the messages relevant to a question. The 'simple' configuration
-- does no language-specific stemming, so it works for any language.
ALTER TABLE messages ADD COLUMN search tsvector GENERATED ALWAYS AS (
  setweight(to_tsvector('simple'::regconfig, coalesce(subject, '')), 'A') ||
  setweight(to_tsvector('simple'::regconfig, coalesce(from_name, '') || ' ' || coalesce(from_address, '')), 'B') ||
  setweight(to_tsvector('simple'::regconfig, left(coalesce(text_body, ''), 100000)), 'C')
) STORED;
CREATE INDEX messages_search_idx ON messages USING gin (search);
