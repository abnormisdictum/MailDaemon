package store

import (
	"time"

	"github.com/lib/pq"
)

// What the spam filter keeps: each user's settings, what their filter
// learned, and the verdict on each message. The spam package decides.

// What happens to spam (SpamSettings.Action).
const (
	SpamToJunk = "junk"   // moved to the Junk folder
	SpamKeep   = "keep"   // stays where it is, marked as spam
	SpamDelete = "delete" // deleted here and on the mail server
)

// SpamSettings are a user's spam filter settings in one organization.
type SpamSettings struct {
	Enabled      bool   `json:"enabled"`
	Threshold    int    `json:"threshold"` // 50 to 99: this score or more is spam
	Action       string `json:"action"`
	MarkRead     bool   `json:"mark_read"`
	TrustKnown   bool   `json:"trust_known"`
	LearnFolders bool   `json:"learn_folders"`
	UseAI        bool   `json:"use_ai"`
}

// SpamLearned is how many messages a user's filter learned from.
type SpamLearned struct {
	Spam int `json:"spam"`
	Good int `json:"good"`
}

// SpamSettings returns a user's settings (defaults if never saved) and how
// much their filter learned.
func (t *Tx) SpamSettings(userID, tenantID string) (SpamSettings, SpamLearned, error) {
	s := SpamSettings{Enabled: true, Threshold: 90, Action: SpamToJunk, TrustKnown: true, LearnFolders: true}
	var n SpamLearned
	err := mapErr(t.queryRow(`SELECT enabled, threshold, action, mark_read, trust_known, learn_folders, use_ai, learned_spam, learned_good
		FROM spam_settings WHERE user_id = $1 AND tenant_id = $2`, userID, tenantID).
		Scan(&s.Enabled, &s.Threshold, &s.Action, &s.MarkRead, &s.TrustKnown, &s.LearnFolders, &s.UseAI, &n.Spam, &n.Good))
	if err == ErrNotFound {
		err = nil
	}
	return s, n, err
}

// SaveSpamSettings stores a user's settings.
func (t *Tx) SaveSpamSettings(userID, tenantID string, s SpamSettings) error {
	_, err := t.exec(`INSERT INTO spam_settings (user_id, tenant_id, enabled, threshold, action, mark_read, trust_known, learn_folders, use_ai)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (user_id, tenant_id) DO UPDATE SET enabled = EXCLUDED.enabled, threshold = EXCLUDED.threshold,
			action = EXCLUDED.action, mark_read = EXCLUDED.mark_read, trust_known = EXCLUDED.trust_known,
			learn_folders = EXCLUDED.learn_folders, use_ai = EXCLUDED.use_ai, updated_at = now()`,
		userID, tenantID, s.Enabled, s.Threshold, s.Action, s.MarkRead, s.TrustKnown, s.LearnFolders, s.UseAI)
	return mapErr(err)
}

// TokenCount is in how many spam and good messages a token was seen.
type TokenCount struct{ Spam, Good int }

// SpamTokens returns what a user's filter knows about tokens.
func (t *Tx) SpamTokens(userID, tenantID string, tokens []string) (map[string]TokenCount, error) {
	rows, err := t.query(`SELECT token, spam, good FROM spam_tokens WHERE user_id = $1 AND tenant_id = $2 AND token = ANY ($3)`,
		userID, tenantID, pq.Array(tokens))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]TokenCount{}
	for rows.Next() {
		var token string
		var c TokenCount
		if err := rows.Scan(&token, &c.Spam, &c.Good); err != nil {
			return nil, err
		}
		out[token] = c
	}
	return out, rows.Err()
}

// AddSpamTokens adds (or, with negative numbers, takes back) what one
// message taught a user's filter. Tokens must be unique.
func (t *Tx) AddSpamTokens(userID, tenantID string, tokens []string, spam, good int) error {
	// The settings row first: it serializes changes to one user's filter.
	if _, err := t.exec(`INSERT INTO spam_settings (user_id, tenant_id, learned_spam, learned_good)
		VALUES ($1, $2, greatest(0, $3::int), greatest(0, $4::int))
		ON CONFLICT (user_id, tenant_id) DO UPDATE SET learned_spam = greatest(0, spam_settings.learned_spam + $3::int),
			learned_good = greatest(0, spam_settings.learned_good + $4::int)`, userID, tenantID, spam, good); err != nil {
		return mapErr(err)
	}
	_, err := t.exec(`INSERT INTO spam_tokens (user_id, tenant_id, token, spam, good)
		SELECT $1, $2, x, greatest(0, $4::int), greatest(0, $5::int) FROM unnest($3::text[]) x
		ON CONFLICT (user_id, tenant_id, token) DO UPDATE SET spam = greatest(0, spam_tokens.spam + $4::int),
			good = greatest(0, spam_tokens.good + $5::int), updated_at = now()`, userID, tenantID, pq.Array(tokens), spam, good)
	return mapErr(err)
}

// ForgetSpam clears what a user's filter learned. Messages it learned from
// count as used, so only decisions made from now on teach it again.
func (t *Tx) ForgetSpam(userID, tenantID string) error {
	if _, err := t.exec(`DELETE FROM spam_tokens WHERE user_id = $1 AND tenant_id = $2`, userID, tenantID); err != nil {
		return err
	}
	_, err := t.exec(`UPDATE spam_settings SET learned_spam = 0, learned_good = 0 WHERE user_id = $1 AND tenant_id = $2`, userID, tenantID)
	return err
}

// PruneSpamTokens drops tokens seen once long ago: they say nothing (system scope).
func (t *Tx) PruneSpamTokens() error {
	_, err := t.exec(`DELETE FROM spam_tokens WHERE spam + good <= 1 AND updated_at < now() - interval '90 days'`)
	return err
}

// SpamMessage is what the spam filter looks at in a message.
type SpamMessage struct {
	ID, AccountID, MailboxID, AccountEmail string
	Subject, FromName, FromAddress, Text   string
	HTML                                   string // the HTML part, if any
	MessageID                              string
	HasDate                                bool
	Recipients, Files                      []string // To and Cc addresses; attachment names
	Headers                                []HeaderRow
	Spam                                   bool
	Learned                                int // 1 spam, -1 good, 0 nothing yet
}

// SpamMessage loads a message for the spam filter.
func (t *Tx) SpamMessage(id string) (*SpamMessage, error) {
	m := SpamMessage{ID: id}
	err := mapErr(t.queryRow(`SELECT m.account_id, m.mailbox_id, a.email, m.subject, m.from_name, m.from_address, left(m.text_body, 20000),
		m.message_id, m.date IS NOT NULL, m.spam, m.spam_learned,
		ARRAY(SELECT lower(x.address) FROM message_addresses x WHERE x.message_id = m.id AND x.field IN ('to', 'cc')),
		ARRAY(SELECT lower(p.filename) FROM message_parts p WHERE p.message_id = m.id AND p.filename <> ''),
		coalesce((SELECT left(p.text, 200000) FROM message_parts p WHERE p.message_id = m.id AND p.content_type = 'text/html'
			AND p.disposition <> 'attachment' ORDER BY p.raw_start LIMIT 1), '')
		FROM messages m JOIN mail_accounts a ON a.id = m.account_id WHERE m.id = $1`, id).
		Scan(&m.AccountID, &m.MailboxID, &m.AccountEmail, &m.Subject, &m.FromName, &m.FromAddress, &m.Text,
			&m.MessageID, &m.HasDate, &m.Spam, &m.Learned, pq.Array(&m.Recipients), pq.Array(&m.Files), &m.HTML))
	if err != nil {
		return nil, err
	}
	rows, err := t.query(`SELECT h.name, h.value FROM message_headers h JOIN message_parts p ON p.id = h.part_id
		WHERE h.message_id = $1 AND p.path = '' ORDER BY h.position`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var h HeaderRow
		if err := rows.Scan(&h.Name, &h.Value); err != nil {
			return nil, err
		}
		m.Headers = append(m.Headers, h)
	}
	return &m, rows.Err()
}

// WroteTo reports whether a user sent mail to an address.
func (t *Tx) WroteTo(userID, address string) (bool, error) {
	var ok bool
	err := t.queryRow(`SELECT EXISTS (SELECT 1 FROM message_addresses x JOIN messages m ON m.id = x.message_id
		JOIN mailboxes b ON b.id = m.mailbox_id
		WHERE x.user_id = $1 AND lower(x.address) = lower($2) AND x.field IN ('to', 'cc', 'bcc') AND b.role = 'sent')`, userID, address).Scan(&ok)
	return ok, err
}

// SetSpam records whether a message is spam and who decided.
func (t *Tx) SetSpam(id string, spam bool, by string) error {
	return mustAffect(t.exec(`UPDATE messages SET spam = $2, spam_by = $3 WHERE id = $1`, id, spam, by))
}

// SetSpamScore records the filter's score of a message and its reasons.
func (t *Tx) SetSpamScore(id string, score int, reasons []string) error {
	return mustAffect(t.exec(`UPDATE messages SET spam_score = $2, spam_reasons = $3 WHERE id = $1`, id, score, pq.Array(reasons)))
}

// SetSpamLearned records what a message taught the filter (1, -1 or 0).
func (t *Tx) SetSpamLearned(id string, learned int) error {
	return mustAffect(t.exec(`UPDATE messages SET spam_learned = $2 WHERE id = $1`, id, learned))
}

// isJunkFolder is true for a Junk folder: servers that do not say which
// folder is Junk still name it so. b is the mailboxes table.
const isJunkFolder = `(b.role = 'junk' OR b.role = '' AND lower(b.name) ~ '(^|[./])(junk|junk e-?mail|spam|bulk mail|skräppost)$')`

// JunkMailbox returns the account's Junk folder.
func (t *Tx) JunkMailbox(accountID string) (*Mailbox, error) {
	var mb Mailbox
	err := t.queryRow(`SELECT b.id, b.account_id, b.remote_name, b.name, b.role, b.local FROM mailboxes b
		WHERE b.account_id = $1 AND `+isJunkFolder+` ORDER BY b.role = 'junk' DESC, b.created_at LIMIT 1`, accountID).
		Scan(&mb.ID, &mb.AccountID, &mb.RemoteName, &mb.Name, &mb.Role, &mb.Local)
	return &mb, mapErr(err)
}

// IsJunkMailbox reports whether a folder is a Junk folder.
func (t *Tx) IsJunkMailbox(id string) (bool, error) {
	var ok bool
	err := t.queryRow(`SELECT `+isJunkFolder+` FROM mailboxes b WHERE b.id = $1`, id).Scan(&ok)
	return ok, mapErr(err)
}

// NewMailToFilter returns, of newly downloaded messages, those the spam
// filter judges: in an inbox, and received by the mail server after the
// account was added, so downloading an old mailbox rearranges nothing.
func (t *Tx) NewMailToFilter(userID string, ids []string) (map[string]bool, error) {
	return t.idSet(`SELECT m.id FROM messages m JOIN mailboxes b ON b.id = m.mailbox_id JOIN mail_accounts a ON a.id = m.account_id
		WHERE m.user_id = $1 AND m.id = ANY ($2::uuid[]) AND b.role = 'inbox' AND m.spam_by = ''
		AND coalesce(m.internal_date, m.sort_date) > a.created_at - interval '1 day'`, userID, pq.Array(ids))
}

func (t *Tx) idSet(q string, args ...any) (map[string]bool, error) {
	rows, err := t.query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// SpamToLearn returns messages in a user's Junk folders (spam true), or
// messages they read and kept elsewhere (spam false), that taught the filter
// nothing yet and were received before a time, newest first. What the filter
// itself decided is left out: it must not learn from its own guesses.
func (t *Tx) SpamToLearn(userID string, spam bool, before time.Time, limit int) ([]string, error) {
	where := isJunkFolder
	if !spam {
		where = `m.seen AND NOT ` + isJunkFolder + ` AND b.role NOT IN ('trash', 'drafts', 'sent') AND NOT EXISTS (
			SELECT 1 FROM messages x JOIN mailboxes b ON b.id = x.mailbox_id
			WHERE x.account_id = m.account_id AND x.sha256 = m.sha256 AND ` + isJunkFolder + `)`
	}
	rows, err := t.query(`SELECT m.id FROM messages m JOIN mailboxes b ON b.id = m.mailbox_id
		WHERE m.user_id = $1 AND m.spam_learned = 0 AND m.spam_by = '' AND m.received_at < $2 AND `+where+`
		ORDER BY m.received_at DESC LIMIT $3`, userID, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// MailUsers lists who has mail accounts, and in which organization (system scope).
func (t *Tx) MailUsers() ([]struct{ UserID, TenantID string }, error) {
	rows, err := t.query(`SELECT DISTINCT a.user_id, a.tenant_id FROM mail_accounts a
		JOIN users u ON u.id = a.user_id JOIN tenants t ON t.id = a.tenant_id WHERE NOT u.disabled AND NOT t.disabled`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []struct{ UserID, TenantID string }
	for rows.Next() {
		var u struct{ UserID, TenantID string }
		if err := rows.Scan(&u.UserID, &u.TenantID); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}
