package store

import (
	"encoding/json"
	"strconv"
	"time"

	"github.com/lib/pq"
)

// ---- stars, importance and tags ----

// SetStarred stars or unstars a message in MailDaemon.
func (t *Tx) SetStarred(id string, starred bool) error {
	return mustAffect(t.exec(`UPDATE messages SET starred = $2 WHERE id = $1`, id, starred))
}

// SetImportance sets a message's importance (-1, 0 or 1).
func (t *Tx) SetImportance(id string, importance int) error {
	return mustAffect(t.exec(`UPDATE messages SET importance = $2 WHERE id = $1`, id, importance))
}

// AddTags adds tags to a message, keeping them unique and sorted.
func (t *Tx) AddTags(id string, tags []string) error {
	return mustAffect(t.exec(`UPDATE messages SET tags = ARRAY(SELECT DISTINCT x FROM unnest(tags || $2::text[]) x ORDER BY x)
		WHERE id = $1`, id, pq.Array(tags)))
}

// RemoveTags removes tags from a message.
func (t *Tx) RemoveTags(id string, tags []string) error {
	return mustAffect(t.exec(`UPDATE messages SET tags = ARRAY(SELECT x FROM unnest(tags) x WHERE x <> ALL ($2::text[]) ORDER BY x)
		WHERE id = $1`, id, pq.Array(tags)))
}

// TagCount is a tag and how many messages carry it.
type TagCount struct {
	Tag   string `json:"tag"`
	Count int    `json:"count"`
}

// UserTags lists a user's tags, most used first.
func (t *Tx) UserTags(userID string) ([]TagCount, error) {
	rows, err := t.query(`SELECT tag, count(*) FROM messages, unnest(tags) tag WHERE user_id = $1
		GROUP BY tag ORDER BY count(*) DESC, tag LIMIT 500`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []TagCount{}
	for rows.Next() {
		var tc TagCount
		if err := rows.Scan(&tc.Tag, &tc.Count); err != nil {
			return nil, err
		}
		list = append(list, tc)
	}
	return list, rows.Err()
}

// MarkAITagged records that automatic tagging has seen a message.
func (t *Tx) MarkAITagged(id string) error {
	_, err := t.exec(`UPDATE messages SET ai_tagged = true WHERE id = $1`, id)
	return err
}

// ---- AI access scope ----

// MailScope limits which mail something may use: messages in the accounts or
// in the folders listed. A nil or empty MailScope allows all mail.
type MailScope struct {
	Accounts  []string `json:"accounts"`
	Mailboxes []string `json:"mailboxes"`
}

// All reports whether the scope allows all mail.
func (s *MailScope) All() bool { return s == nil || len(s.Accounts) == 0 && len(s.Mailboxes) == 0 }

// Allows reports whether a message in this account and folder is in scope.
func (s *MailScope) Allows(accountID, mailboxID string) bool {
	if s.All() {
		return true
	}
	for _, a := range s.Accounts {
		if a == accountID {
			return true
		}
	}
	for _, m := range s.Mailboxes {
		if m == mailboxID {
			return true
		}
	}
	return false
}

// clause is the SQL condition for the scope ("" for all mail). alias
// qualifies the columns (such as "m."); arg adds a parameter.
func (s *MailScope) clause(alias string, arg func(any) string) string {
	if s.All() {
		return ""
	}
	return "(" + alias + "account_id = ANY (" + arg(pq.Array(s.Accounts)) + "::uuid[]) OR " +
		alias + "mailbox_id = ANY (" + arg(pq.Array(s.Mailboxes)) + "::uuid[]))"
}

// ---- preferences ----

// Prefs are a user's settings in one organization.
type Prefs struct {
	AIAutoTag bool      `json:"ai_auto_tag"`
	AIScope   MailScope `json:"ai_scope"`
	// MCPWrite lets outside AI clients (MCP) change mail, not only read it.
	MCPWrite bool `json:"mcp_write"`
}

// UserPrefs returns a user's preferences (defaults if never saved).
func (t *Tx) UserPrefs(userID, tenantID string) (*Prefs, error) {
	p := Prefs{AIScope: MailScope{Accounts: []string{}, Mailboxes: []string{}}}
	err := t.queryRow(`SELECT ai_auto_tag, ai_scope_accounts::text[], ai_scope_mailboxes::text[], mcp_write FROM user_prefs
		WHERE user_id = $1 AND tenant_id = $2`, userID, tenantID).
		Scan(&p.AIAutoTag, pq.Array(&p.AIScope.Accounts), pq.Array(&p.AIScope.Mailboxes), &p.MCPWrite)
	if err := mapErr(err); err != nil && err != ErrNotFound {
		return nil, err
	}
	return &p, nil
}

// SaveUserPrefs stores a user's preferences.
func (t *Tx) SaveUserPrefs(userID, tenantID string, p *Prefs) error {
	acc, mbx := p.AIScope.Accounts, p.AIScope.Mailboxes
	if acc == nil {
		acc = []string{}
	}
	if mbx == nil {
		mbx = []string{}
	}
	_, err := t.exec(`INSERT INTO user_prefs (user_id, tenant_id, ai_auto_tag, ai_scope_accounts, ai_scope_mailboxes, mcp_write)
		VALUES ($1, $2, $3, $4::uuid[], $5::uuid[], $6)
		ON CONFLICT (user_id, tenant_id) DO UPDATE SET ai_auto_tag = EXCLUDED.ai_auto_tag,
			ai_scope_accounts = EXCLUDED.ai_scope_accounts, ai_scope_mailboxes = EXCLUDED.ai_scope_mailboxes,
			mcp_write = EXCLUDED.mcp_write, updated_at = now()`,
		userID, tenantID, p.AIAutoTag, pq.Array(acc), pq.Array(mbx), p.MCPWrite)
	return mapErr(err)
}

// AutoTagUsers lists users with automatic AI tagging on (system scope).
func (t *Tx) AutoTagUsers() ([]struct{ UserID, TenantID string }, error) {
	rows, err := t.query(`SELECT user_id, tenant_id FROM user_prefs WHERE ai_auto_tag`)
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

// UntaggedMessages returns a user's messages that automatic tagging has not
// seen yet, oldest first: received and dated within the last days, so the
// first download of an old mailbox is not sent to the AI.
func (t *Tx) UntaggedMessages(userID string, scope *MailScope, days, limit, maxText int) ([]AIDoc, error) {
	args := []any{userID, days, limit, maxText}
	arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	where := ""
	if c := scope.clause("", arg); c != "" {
		where = " AND " + c
	}
	rows, err := t.query(`SELECT id, subject, from_name, from_address, sort_date, left(text_body, $4) FROM messages
		WHERE user_id = $1 AND NOT ai_tagged AND received_at > now() - make_interval(days => $2)
		AND sort_date BETWEEN now() - make_interval(days => $2) AND now() + interval '1 day'`+where+`
		ORDER BY received_at LIMIT $3`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AIDoc
	for rows.Next() {
		var d AIDoc
		if err := rows.Scan(&d.ID, &d.Subject, &d.FromName, &d.FromAddress, &d.Date, &d.Text); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ---- rules ----

// Rule is a stored rule; the rules package gives Conditions and Actions
// their meaning.
type Rule struct {
	ID         string          `json:"id"`
	TenantID   string          `json:"-"`
	UserID     string          `json:"-"`
	AccountID  string          `json:"account_id"` // "" for every account
	Name       string          `json:"name"`
	Enabled    bool            `json:"enabled"`
	Position   int             `json:"position"`
	MatchAll   bool            `json:"match_all"`
	Conditions json.RawMessage `json:"conditions"`
	Actions    json.RawMessage `json:"actions"`
	Stop       bool            `json:"stop"`
	CreatedBy  string          `json:"created_by"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

const ruleCols = `id, tenant_id, user_id, coalesce(account_id::text, ''), name, enabled, position, match_all,
	conditions, actions, stop, created_by, created_at, updated_at`

func scanRule(row interface{ Scan(...any) error }) (*Rule, error) {
	var r Rule
	err := row.Scan(&r.ID, &r.TenantID, &r.UserID, &r.AccountID, &r.Name, &r.Enabled, &r.Position, &r.MatchAll,
		&r.Conditions, &r.Actions, &r.Stop, &r.CreatedBy, &r.CreatedAt, &r.UpdatedAt)
	return &r, mapErr(err)
}

// ListRules lists a user's rules in order.
func (t *Tx) ListRules(userID string) ([]Rule, error) {
	rows, err := t.query(`SELECT `+ruleCols+` FROM rules WHERE user_id = $1 ORDER BY position, created_at`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Rule{}
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, *r)
	}
	return list, rows.Err()
}

// RuleByID loads a rule.
func (t *Tx) RuleByID(id string) (*Rule, error) {
	return scanRule(t.queryRow(`SELECT `+ruleCols+` FROM rules WHERE id = $1`, id))
}

// CreateRule stores a new rule after the user's other rules.
func (t *Tx) CreateRule(r *Rule) error {
	return mapErr(t.queryRow(`INSERT INTO rules (tenant_id, user_id, account_id, name, enabled, position, match_all,
		conditions, actions, stop, created_by)
		VALUES ($1, $2, $3, $4, $5, (SELECT coalesce(max(position), 0) + 1 FROM rules WHERE user_id = $2), $6, $7, $8, $9, $10)
		RETURNING id, position, created_at, updated_at`,
		r.TenantID, r.UserID, nullable(r.AccountID), r.Name, r.Enabled, r.MatchAll, r.Conditions, r.Actions, r.Stop, r.CreatedBy).
		Scan(&r.ID, &r.Position, &r.CreatedAt, &r.UpdatedAt))
}

// UpdateRule saves a rule's settings (not its position).
func (t *Tx) UpdateRule(r *Rule) error {
	return mustAffect(t.exec(`UPDATE rules SET account_id = $2, name = $3, enabled = $4, match_all = $5, conditions = $6,
		actions = $7, stop = $8, updated_at = now() WHERE id = $1`,
		r.ID, nullable(r.AccountID), r.Name, r.Enabled, r.MatchAll, r.Conditions, r.Actions, r.Stop))
}

// DeleteRule removes a rule.
func (t *Tx) DeleteRule(id string) error {
	return mustAffect(t.exec(`DELETE FROM rules WHERE id = $1`, id))
}

// OrderRules sets the order of a user's rules; ids not listed keep theirs.
func (t *Tx) OrderRules(userID string, ids []string) error {
	_, err := t.exec(`UPDATE rules r SET position = v.pos FROM unnest($2::uuid[]) WITH ORDINALITY AS v(id, pos)
		WHERE r.id = v.id AND r.user_id = $1`, userID, pq.Array(ids))
	return err
}

// RuleMessage is what rules look at in a message.
type RuleMessage struct {
	ID, AccountID, MailboxID, Subject, FromName, FromAddress, Body string
	To, Cc                                                         []string // "Name <address>"
	HasAttachments, Seen, Starred                                  bool
	Importance, Size                                               int
	Tags                                                           []string
	Date                                                           time.Time
}

// RuleMessages loads messages for rule matching, by id or (ids nil) all of
// a user's messages, newest first, at most limit.
func (t *Tx) RuleMessages(userID string, ids []string, limit int) ([]RuleMessage, error) {
	args := []any{userID, limit}
	where := ""
	if ids != nil {
		args = append(args, pq.Array(ids))
		where = " AND m.id = ANY ($3::uuid[])"
	}
	rows, err := t.query(`SELECT m.id, m.account_id, m.mailbox_id, m.subject, m.from_name, m.from_address, left(m.text_body, 20000),
		coalesce(array_agg(trim(a.name || ' <' || a.address || '>')) FILTER (WHERE a.field = 'to'), '{}'),
		coalesce(array_agg(trim(a.name || ' <' || a.address || '>')) FILTER (WHERE a.field = 'cc'), '{}'),
		m.has_attachments, m.seen, m.starred, m.importance, m.size, m.tags, m.sort_date
		FROM messages m LEFT JOIN message_addresses a ON a.message_id = m.id AND a.field IN ('to', 'cc')
		WHERE m.user_id = $1`+where+` GROUP BY m.id ORDER BY m.sort_date DESC LIMIT $2`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RuleMessage
	for rows.Next() {
		var m RuleMessage
		if err := rows.Scan(&m.ID, &m.AccountID, &m.MailboxID, &m.Subject, &m.FromName, &m.FromAddress, &m.Body,
			pq.Array(&m.To), pq.Array(&m.Cc), &m.HasAttachments, &m.Seen, &m.Starred, &m.Importance, &m.Size,
			pq.Array(&m.Tags), &m.Date); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ---- folders ----

// HasSHAElsewhere reports whether the account holds identical bytes in
// another folder.
func (t *Tx) HasSHAElsewhere(accountID, mailboxID string, sum []byte) (bool, error) {
	var ok bool
	err := t.queryRow(`SELECT EXISTS (SELECT 1 FROM messages WHERE account_id = $1 AND mailbox_id <> $2 AND sha256 = $3)`,
		accountID, mailboxID, sum).Scan(&ok)
	return ok, err
}

// CreateMailbox records a folder created on the server (or locally).
func (t *Tx) CreateMailbox(tenantID, userID string, mb *Mailbox) error {
	return mapErr(t.queryRow(`INSERT INTO mailboxes (tenant_id, user_id, account_id, remote_name, name, delimiter, attributes, role, local)
		VALUES ($1, $2, $3, $4, $5, $6, '{}', $7, $8) RETURNING id`,
		tenantID, userID, mb.AccountID, mb.RemoteName, mb.Name, mb.Delimiter, mb.Role, mb.Local).Scan(&mb.ID))
}

// RenameMailbox renames a folder and its subfolders after the server did.
func (t *Tx) RenameMailbox(accountID, oldRemote, newRemote, oldName, newName, delim string) error {
	_, err := t.exec(`UPDATE mailboxes SET remote_name = $3 || substr(remote_name, length($2) + 1),
		name = $5 || substr(name, length($4) + 1)
		WHERE account_id = $1 AND (remote_name = $2 OR ($6 <> '' AND starts_with(remote_name, $2 || $6)))`,
		accountID, oldRemote, newRemote, oldName, newName, delim)
	return mapErr(err)
}

// DeleteMailbox removes a folder, its subfolders and their messages after
// the server deleted them.
func (t *Tx) DeleteMailbox(accountID, remote, delim string) error {
	_, err := t.exec(`DELETE FROM mailboxes WHERE account_id = $1 AND (remote_name = $2 OR ($3 <> '' AND starts_with(remote_name, $2 || $3)))`,
		accountID, remote, delim)
	return err
}

// MailboxFull loads a folder with its delimiter and attributes.
func (t *Tx) MailboxFull(id string) (*Mailbox, error) {
	var mb Mailbox
	err := t.queryRow(`SELECT id, account_id, remote_name, name, delimiter, attributes, role, local FROM mailboxes WHERE id = $1`, id).
		Scan(&mb.ID, &mb.AccountID, &mb.RemoteName, &mb.Name, &mb.Delimiter, pq.Array(&mb.Attributes), &mb.Role, &mb.Local)
	return &mb, mapErr(err)
}
