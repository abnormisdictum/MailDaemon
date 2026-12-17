-- Whether outside AI clients (MCP) may change the user's mail: mark as read,
-- tag, move, and save drafts. Off until the user turns it on.
ALTER TABLE user_prefs ADD COLUMN mcp_write boolean NOT NULL DEFAULT false;
