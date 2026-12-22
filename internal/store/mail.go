package store

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/lib/pq"

	"github.com/abnormisdictum/maildaemon/internal/mailparse"
)

// MailAccount is a user's external mail account.
type MailAccount struct {
	ID                  string     `json:"id"`
	TenantID            string     `json:"-"`
	UserID              string     `json:"-"`
	Name                string     `json:"name"`
	SenderName          string     `json:"sender_name"`
	Email               string     `json:"email"`
	InProtocol          string     `json:"in_protocol"`
	InHost              string     `json:"in_host"`
	InPort              int        `json:"in_port"`
	InSecurity          string     `json:"in_security"`
	InUsername          string     `json:"in_username"`
	InPassword          string     `json:"-"` // sealed
	SMTPHost            string     `json:"smtp_host"`
	SMTPPort            int        `json:"smtp_port"`
	SMTPSecurity        string     `json:"smtp_security"`
	SMTPUsername        string     `json:"smtp_username"`
	SMTPPassword        string     `json:"-"` // sealed
	SyncEnabled         bool       `json:"sync_enabled"`
	SyncIntervalMinutes int        `json:"sync_interval_minutes"`
	SyncRequested       bool       `json:"sync_requested"`
	IdleStatus          string     `json:"idle_status"` // whether mail arrives instantly, in words (filled in by the API)
	IdleMode            string     `json:"idle_mode"`   // "off", "inbox" or "all": which folders are kept open for instant delivery (IMAP IDLE)
	LastSyncAt          *time.Time `json:"last_sync_at"`
	LastSyncOKAt        *time.Time `json:"last_sync_ok_at"`
	LastSyncError       string     `json:"last_sync_error"`
	CreatedAt           time.Time  `json:"created_at"`
	AuthMethod          string     `json:"auth_method"` // "password" or "oauth_microsoft"
	OAuthRefreshToken   string     `json:"-"`           // sealed
	OAuthAccessToken    string     `json:"-"`           // sealed
	OAuthExpiresAt      *time.Time `json:"-"`
	SaveSentToServer    bool       `json:"save_sent_to_server"`
	PendingChanges      int        `json:"pending_changes"`       // queued changes not yet applied on the server
	PendingChangesError string     `json:"pending_changes_error"` // the latest failure, if any
	ChangesDueSoon      bool       `json:"changes_due_soon"`      // a queued change will be tried within a minute
}

// NewID returns a random UUID (version 4).
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

const accountCols = `a.id, a.tenant_id, a.user_id, a.name, a.sender_name, a.email, a.in_protocol, a.in_host, a.in_port,
	a.in_security, a.in_username, a.in_password, a.smtp_host, a.smtp_port, a.smtp_security, a.smtp_username,
	a.smtp_password, a.sync_enabled, a.sync_interval_minutes, a.sync_requested, a.last_sync_at, a.last_sync_ok_at,
	a.last_sync_error, a.created_at, a.auth_method, a.oauth_refresh_token, a.oauth_access_token, a.oauth_expires_at,
	a.save_sent_to_server, a.idle_mode,
	(SELECT count(*) FROM mail_ops o WHERE o.account_id = a.id),
	coalesce((SELECT o.last_error FROM mail_ops o WHERE o.account_id = a.id AND o.last_error <> '' ORDER BY o.id DESC LIMIT 1), ''),
	EXISTS (SELECT 1 FROM mail_ops o WHERE o.account_id = a.id AND o.next_attempt_at <= now() + interval '1 minute')`

func scanAccount(row interface{ Scan(...any) error }) (*MailAccount, error) {
	var a MailAccount
	err := row.Scan(&a.ID, &a.TenantID, &a.UserID, &a.Name, &a.SenderName, &a.Email, &a.InProtocol, &a.InHost,
		&a.InPort, &a.InSecurity, &a.InUsername, &a.InPassword, &a.SMTPHost, &a.SMTPPort, &a.SMTPSecurity,
		&a.SMTPUsername, &a.SMTPPassword, &a.SyncEnabled, &a.SyncIntervalMinutes, &a.SyncRequested,
		&a.LastSyncAt, &a.LastSyncOKAt, &a.LastSyncError, &a.CreatedAt, &a.AuthMethod, &a.OAuthRefreshToken,
		&a.OAuthAccessToken, &a.OAuthExpiresAt, &a.SaveSentToServer, &a.IdleMode, &a.PendingChanges, &a.PendingChangesError, &a.ChangesDueSoon)
	if err != nil {
		return nil, mapErr(err)
	}
	return &a, nil
}

// CreateMailAccount inserts a; a.ID must be set (passwords are sealed with it).
func (t *Tx) CreateMailAccount(a *MailAccount) error {
	if a.AuthMethod == "" {
		a.AuthMethod = "password"
	}
	if a.IdleMode == "" {
		a.IdleMode = "inbox"
	}
	return mapErr(t.queryRow(`INSERT INTO mail_accounts (id, tenant_id, user_id, name, sender_name, email,
		in_protocol, in_host, in_port, in_security, in_username, in_password,
		smtp_host, smtp_port, smtp_security, smtp_username, smtp_password, sync_enabled, sync_interval_minutes,
		auth_method, oauth_refresh_token, oauth_access_token, oauth_expires_at, save_sent_to_server, idle_mode)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25) RETURNING created_at`,
		a.ID, a.TenantID, a.UserID, a.Name, a.SenderName, a.Email, a.InProtocol, a.InHost, a.InPort, a.InSecurity,
		a.InUsername, a.InPassword, a.SMTPHost, a.SMTPPort, a.SMTPSecurity, a.SMTPUsername, a.SMTPPassword,
		a.SyncEnabled, a.SyncIntervalMinutes, a.AuthMethod, a.OAuthRefreshToken, a.OAuthAccessToken, a.OAuthExpiresAt,
		a.SaveSentToServer, a.IdleMode).Scan(&a.CreatedAt))
}

// UpdateMailAccount saves every editable field of a and requests a sync.
func (t *Tx) UpdateMailAccount(a *MailAccount) error {
	return mustAffect(t.exec(`UPDATE mail_accounts SET name=$2, sender_name=$3, email=$4, in_protocol=$5,
		in_host=$6, in_port=$7, in_security=$8, in_username=$9, in_password=$10, smtp_host=$11, smtp_port=$12,
		smtp_security=$13, smtp_username=$14, smtp_password=$15, sync_enabled=$16, sync_interval_minutes=$17,
		auth_method=$18, oauth_refresh_token=$19, oauth_access_token=$20, oauth_expires_at=$21, save_sent_to_server=$22, idle_mode=$23,
		sync_requested=true, last_sync_error='' WHERE id=$1`,
		a.ID, a.Name, a.SenderName, a.Email, a.InProtocol, a.InHost, a.InPort, a.InSecurity, a.InUsername,
		a.InPassword, a.SMTPHost, a.SMTPPort, a.SMTPSecurity, a.SMTPUsername, a.SMTPPassword,
		a.SyncEnabled, a.SyncIntervalMinutes, a.AuthMethod, a.OAuthRefreshToken, a.OAuthAccessToken, a.OAuthExpiresAt,
		a.SaveSentToServer, a.IdleMode))
}

// SetOAuthTokens stores refreshed (sealed) tokens.
func (t *Tx) SetOAuthTokens(id, refresh, access string, expires time.Time) error {
	_, err := t.exec(`UPDATE mail_accounts SET oauth_refresh_token = $2, oauth_access_token = $3, oauth_expires_at = $4
		WHERE id = $1`, id, refresh, access, expires)
	return err
}

// SetMicrosoftUsername switches a Microsoft account to the address Outlook
// knows its mailbox by; the SMTP username follows when it was the same.
func (t *Tx) SetMicrosoftUsername(id, username string) error {
	_, err := t.exec(`UPDATE mail_accounts SET
		smtp_username = CASE WHEN smtp_username = '' OR lower(smtp_username) = lower(in_username) THEN $2 ELSE smtp_username END,
		in_username = $2 WHERE id = $1`, id, username)
	return err
}

// MailAccountByID finds an account.
func (t *Tx) MailAccountByID(id string) (*MailAccount, error) {
	return scanAccount(t.queryRow(`SELECT `+accountCols+` FROM mail_accounts a WHERE a.id = $1`, id))
}

// ListMailAccounts lists a user's accounts.
func (t *Tx) ListMailAccounts(userID string) ([]MailAccount, error) {
	return t.accounts(`SELECT `+accountCols+` FROM mail_accounts a WHERE a.user_id = $1 ORDER BY lower(a.name)`, userID)
}

// DueMailAccounts lists accounts that should sync now.
func (t *Tx) DueMailAccounts() ([]MailAccount, error) {
	return t.accounts(`SELECT ` + accountCols + ` FROM mail_accounts a WHERE (a.sync_requested OR (a.sync_enabled AND
		(a.last_sync_at IS NULL OR a.last_sync_at < now() - make_interval(mins => a.sync_interval_minutes)))
		OR EXISTS (SELECT 1 FROM mail_ops o WHERE o.account_id = a.id AND o.next_attempt_at <= now()))
		AND EXISTS (SELECT 1 FROM users u JOIN tenants t ON t.id = a.tenant_id
			WHERE u.id = a.user_id AND NOT u.disabled AND NOT t.disabled
			AND (u.tenant_id = a.tenant_id OR EXISTS (SELECT 1 FROM admin_memberships m
				WHERE m.user_id = u.id AND m.tenant_id = a.tenant_id)))
		ORDER BY a.sync_requested DESC, a.last_sync_at NULLS FIRST LIMIT 50`)
}

// IdleMailAccounts lists the IMAP accounts that should be kept open for
// instant delivery: the same accounts that may sync at all.
func (t *Tx) IdleMailAccounts() ([]MailAccount, error) {
	return t.accounts(`SELECT ` + accountCols + ` FROM mail_accounts a WHERE a.sync_enabled AND a.idle_mode <> 'off'
		AND a.in_protocol = 'imap'
		AND EXISTS (SELECT 1 FROM users u JOIN tenants t ON t.id = a.tenant_id
			WHERE u.id = a.user_id AND NOT u.disabled AND NOT t.disabled
			AND (u.tenant_id = a.tenant_id OR EXISTS (SELECT 1 FROM admin_memberships m
				WHERE m.user_id = u.id AND m.tenant_id = a.tenant_id)))`)
}

func (t *Tx) accounts(q string, args ...any) ([]MailAccount, error) {
	rows, err := t.query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []MailAccount{}
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, *a)
	}
	return list, rows.Err()
}

// DeleteMailAccount removes an account and all of its stored mail.
func (t *Tx) DeleteMailAccount(id string) error {
	return mustAffect(t.exec(`DELETE FROM mail_accounts WHERE id = $1`, id))
}

// RequestSync marks an account for an immediate sync.
func (t *Tx) RequestSync(id string) error {
	return mustAffect(t.exec(`UPDATE mail_accounts SET sync_requested = true WHERE id = $1`, id))
}

// FinishSync records the outcome of a sync. errText "" means success.
func (t *Tx) FinishSync(id, errText string) error {
	_, err := t.exec(`UPDATE mail_accounts SET sync_requested = false, last_sync_at = now(),
		last_sync_ok_at = CASE WHEN $2 = '' THEN now() ELSE last_sync_ok_at END, last_sync_error = $2
		WHERE id = $1`, id, errText)
	return err
}

// ---- mailboxes ----

// Mailbox is a folder.
type Mailbox struct {
	ID          string   `json:"id"`
	AccountID   string   `json:"account_id"`
	RemoteName  string   `json:"-"`
	Name        string   `json:"name"`
	Delimiter   string   `json:"delimiter"`
	Attributes  []string `json:"attributes"`
	Role        string   `json:"role"`
	Local       bool     `json:"local"`
	UIDValidity int64    `json:"-"`
	LastUID     int64    `json:"-"`
	ModSeq      int64    `json:"-"`
	Total       int      `json:"total"`
	Unseen      int      `json:"unseen"`
}

// UpsertMailbox creates or updates a mailbox by account and remote name and
// returns it with its sync state.
func (t *Tx) UpsertMailbox(tenantID, userID string, mb *Mailbox) error {
	return mapErr(t.queryRow(`INSERT INTO mailboxes (tenant_id, user_id, account_id, remote_name, name, delimiter, attributes, role, local)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT (account_id, remote_name) DO UPDATE SET name = EXCLUDED.name, delimiter = EXCLUDED.delimiter,
			attributes = EXCLUDED.attributes, role = EXCLUDED.role
		RETURNING id, uidvalidity, last_uid, highest_modseq`,
		tenantID, userID, mb.AccountID, mb.RemoteName, mb.Name, mb.Delimiter, pq.Array(mb.Attributes), mb.Role, mb.Local,
	).Scan(&mb.ID, &mb.UIDValidity, &mb.LastUID, &mb.ModSeq))
}

// MailboxByRemote finds an account's mailbox by its name on the server, with
// its sync state. It is nil when the folder was not synced yet.
func (t *Tx) MailboxByRemote(accountID, remote string) (*Mailbox, error) {
	mb := Mailbox{AccountID: accountID, RemoteName: remote}
	err := t.queryRow(`SELECT id, name, delimiter, attributes, role, local, uidvalidity, last_uid, highest_modseq
		FROM mailboxes WHERE account_id = $1 AND remote_name = $2`, accountID, remote).
		Scan(&mb.ID, &mb.Name, &mb.Delimiter, pq.Array(&mb.Attributes), &mb.Role, &mb.Local, &mb.UIDValidity, &mb.LastUID, &mb.ModSeq)
	if errors.Is(mapErr(err), ErrNotFound) {
		return nil, nil
	}
	return &mb, mapErr(err)
}

// SetMailboxState stores IMAP sync progress.
func (t *Tx) SetMailboxState(id string, uidValidity, lastUID int64) error {
	_, err := t.exec(`UPDATE mailboxes SET uidvalidity = $2, last_uid = $3 WHERE id = $1`, id, uidValidity, lastUID)
	return err
}

// SetMailboxModSeq stores the HIGHESTMODSEQ whose flags are known.
func (t *Tx) SetMailboxModSeq(id string, modseq int64) error {
	_, err := t.exec(`UPDATE mailboxes SET highest_modseq = $2 WHERE id = $1`, id, modseq)
	return err
}

// MailboxByID finds a mailbox.
func (t *Tx) MailboxByID(id string) (*Mailbox, error) {
	var mb Mailbox
	err := t.queryRow(`SELECT id, account_id, remote_name, name, role, local FROM mailboxes WHERE id = $1`, id).
		Scan(&mb.ID, &mb.AccountID, &mb.RemoteName, &mb.Name, &mb.Role, &mb.Local)
	return &mb, mapErr(err)
}

// ServerSentMailbox returns the account's Sent folder on the server, if known.
func (t *Tx) ServerSentMailbox(accountID string) (*Mailbox, error) {
	return t.ServerMailboxByRole(accountID, "sent")
}

// ServerMailboxByRole returns the account's folder on the server with a role
// ("sent", "drafts" …), if known.
func (t *Tx) ServerMailboxByRole(accountID, role string) (*Mailbox, error) {
	var mb Mailbox
	err := t.queryRow(`SELECT id, account_id, remote_name, name, role, local FROM mailboxes
		WHERE account_id = $1 AND role = $2 AND NOT local ORDER BY created_at LIMIT 1`, accountID, role).
		Scan(&mb.ID, &mb.AccountID, &mb.RemoteName, &mb.Name, &mb.Role, &mb.Local)
	return &mb, mapErr(err)
}

// MessageTexts returns the text of messages by id, for finding words in it.
func (t *Tx) MessageTexts(ids []string) (map[string]string, error) {
	rows, err := t.query(`SELECT id, text_body FROM messages WHERE id = ANY ($1::uuid[])`, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, text string
		if err := rows.Scan(&id, &text); err != nil {
			return nil, err
		}
		out[id] = text
	}
	return out, rows.Err()
}

// ListMailboxes lists a user's mailboxes with message counts.
func (t *Tx) ListMailboxes(userID string) ([]Mailbox, error) {
	rows, err := t.query(`SELECT b.id, b.account_id, b.name, b.delimiter, b.attributes, CASE WHEN `+isJunkFolder+` THEN 'junk' ELSE b.role END, b.local,
		(SELECT count(*) FROM messages x WHERE x.mailbox_id = b.id),
		(SELECT count(*) FROM messages x WHERE x.mailbox_id = b.id AND NOT x.seen)
		FROM mailboxes b WHERE b.user_id = $1
		ORDER BY b.account_id, b.role <> 'inbox', lower(b.name)`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Mailbox{}
	for rows.Next() {
		var mb Mailbox
		if err := rows.Scan(&mb.ID, &mb.AccountID, &mb.Name, &mb.Delimiter, pq.Array(&mb.Attributes), &mb.Role,
			&mb.Local, &mb.Total, &mb.Unseen); err != nil {
			return nil, err
		}
		list = append(list, mb)
	}
	return list, rows.Err()
}

// ---- messages ----

// HasUID reports whether a message with this IMAP UID is stored.
func (t *Tx) HasUID(mailboxID string, uid int64) (bool, error) {
	var ok bool
	err := t.queryRow(`SELECT EXISTS (SELECT 1 FROM messages WHERE mailbox_id = $1 AND remote_uid = $2)`, mailboxID, uid).Scan(&ok)
	return ok, err
}

// AdoptBySHA gives an already stored identical message (same mailbox and
// bytes, without a UID) the new UID. That happens after a UIDVALIDITY change,
// a move, or an upload to the server's Sent folder. It reports whether such a
// message existed.
func (t *Tx) AdoptBySHA(mailboxID string, sum []byte, uid int64) (bool, error) {
	res, err := t.exec(`UPDATE messages SET remote_uid = $3 WHERE id = (
		SELECT id FROM messages WHERE mailbox_id = $1 AND sha256 = $2 AND remote_uid IS NULL LIMIT 1)
		AND NOT EXISTS (SELECT 1 FROM messages WHERE mailbox_id = $1 AND remote_uid = $3)`, mailboxID, sum, uid)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ClearUIDs forgets IMAP UIDs in a mailbox after a UIDVALIDITY change. The
// messages themselves are kept.
func (t *Tx) ClearUIDs(mailboxID string) error {
	_, err := t.exec(`UPDATE messages SET remote_uid = NULL WHERE mailbox_id = $1`, mailboxID)
	return err
}

// KnownUIDLs returns the POP3 unique ids already stored or deleted in an
// account (spam is stored in a folder of its own).
func (t *Tx) KnownUIDLs(accountID string) (map[string]bool, error) {
	rows, err := t.query(`SELECT pop3_uidl FROM messages WHERE account_id = $1 AND pop3_uidl IS NOT NULL
		UNION SELECT pop3_uidl FROM message_tombstones WHERE account_id = $1 AND pop3_uidl IS NOT NULL`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]bool{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		m[s] = true
	}
	return m, rows.Err()
}

// NewMessage describes a downloaded message to store.
type NewMessage struct {
	TenantID, UserID, AccountID, MailboxID string
	RemoteUID                              *int64
	POP3UIDL                               *string
	InternalDate                           *time.Time
	Flags                                  []string
	Seen                                   bool
}

// StoreMessage stores raw together with everything parsed from it, and
// returns the message id.
func (t *Tx) StoreMessage(n NewMessage, p *mailparse.Message) (string, error) {
	id := NewID()
	sum := sha256.Sum256(p.Raw)
	sortDate := time.Now().UTC()
	switch {
	case p.Date != nil && p.Date.Year() > 1970 && p.Date.Before(time.Now().Add(48*time.Hour)):
		sortDate = *p.Date
	case n.InternalDate != nil:
		sortDate = *n.InternalDate
	}
	var fromName, fromAddr string
	for _, a := range p.Addresses {
		if a.Field == "from" {
			fromName, fromAddr = a.Name, a.Address
			break
		}
	}
	flags := n.Flags
	if flags == nil {
		flags = []string{}
	}
	errs := p.Errors
	if errs == nil {
		errs = []string{}
	}
	if _, err := t.exec(`INSERT INTO messages (id, tenant_id, user_id, account_id, mailbox_id, remote_uid, pop3_uidl,
		raw, size, sha256, internal_date, flags, seen, message_id, in_reply_to, refs, subject, from_name, from_address,
		date, sort_date, snippet, text_body, has_attachments, parse_errors, starred, importance)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27)`,
		id, n.TenantID, n.UserID, n.AccountID, n.MailboxID, n.RemoteUID, n.POP3UIDL, p.Raw, len(p.Raw), sum[:],
		n.InternalDate, pq.Array(flags), n.Seen, p.MessageID, p.InReplyTo, p.References, p.Subject, fromName, fromAddr,
		p.Date, sortDate, p.Snippet, p.TextBody, p.HasAttachments, pq.Array(errs), hasFlag(flags, `\Flagged`), p.Importance); err != nil {
		return "", err
	}

	var partRows, headerRows [][]any
	var addPart func(part *mailparse.Part, parent any, position int)
	addPart = func(part *mailparse.Part, parent any, position int) {
		pid := NewID()
		ctp, _ := json.Marshal(part.Params)
		cdp, _ := json.Marshal(part.DispositionParams)
		var content, contentSum, text any
		if !part.Multipart {
			s := sha256.Sum256(part.Content)
			content, contentSum = nonNil(part.Content), s[:]
		}
		if part.IsText {
			text = part.Text
		}
		perrs := part.Errors
		if perrs == nil {
			perrs = []string{}
		}
		partRows = append(partRows, []any{pid, id, n.TenantID, n.UserID, parent, position, part.Path,
			part.ContentType, string(ctp), part.Disposition, string(cdp), part.Filename, part.ContentID,
			part.Description, part.TransferEncoding, part.Charset, part.RawStart, part.BodyStart, part.RawEnd,
			part.Multipart, part.Preamble, part.Epilogue, content, len(part.Content), contentSum, text, pq.Array(perrs)})
		for i, h := range part.Headers {
			headerRows = append(headerRows, []any{pid, i, id, n.TenantID, n.UserID, h.Name, h.Value, h.Raw})
		}
		for i, c := range part.Children {
			addPart(c, pid, i)
		}
	}
	addPart(p.Root, nil, 0)

	if err := t.insertRows("message_parts", []string{"id", "message_id", "tenant_id", "user_id", "parent_id",
		"position", "path", "content_type", "content_type_params", "disposition", "disposition_params", "filename",
		"content_id", "description", "transfer_encoding", "charset", "raw_start", "body_start", "raw_end",
		"multipart", "preamble", "epilogue", "content", "content_size", "content_sha256", "text", "errors"}, partRows); err != nil {
		return "", err
	}
	if err := t.insertRows("message_headers", []string{"part_id", "position", "message_id", "tenant_id",
		"user_id", "name", "value", "raw"}, headerRows); err != nil {
		return "", err
	}
	var addrRows [][]any
	pos := map[string]int{}
	for _, a := range p.Addresses {
		addrRows = append(addrRows, []any{id, a.Field, pos[a.Field], n.TenantID, n.UserID, a.Name, a.Address})
		pos[a.Field]++
	}
	if err := t.insertRows("message_addresses", []string{"message_id", "field", "position", "tenant_id",
		"user_id", "name", "address"}, addrRows); err != nil {
		return "", err
	}
	return id, nil
}

func nonNil(b []byte) []byte {
	if b == nil {
		return []byte{}
	}
	return b
}

// insertRows inserts rows with multi-row INSERT statements. (COPY is not
// available for tables with row-level security.)
func (t *Tx) insertRows(table string, cols []string, rows [][]any) error {
	batch := 60000 / len(cols)
	for len(rows) > 0 {
		n := min(batch, len(rows))
		var sb strings.Builder
		args := make([]any, 0, n*len(cols))
		fmt.Fprintf(&sb, "INSERT INTO %s (%s) VALUES ", table, strings.Join(cols, ", "))
		for i, row := range rows[:n] {
			if i > 0 {
				sb.WriteString(", ")
			}
			sb.WriteByte('(')
			for j := range row {
				if j > 0 {
					sb.WriteString(", ")
				}
				fmt.Fprintf(&sb, "$%d", len(args)+j+1)
			}
			sb.WriteByte(')')
			args = append(args, row...)
		}
		if _, err := t.exec(sb.String(), args...); err != nil {
			return fmt.Errorf("insert into %s: %w", table, err)
		}
		rows = rows[n:]
	}
	return nil
}

// MessageSummary is a row in a message list.
type MessageSummary struct {
	ID             string    `json:"id"`
	AccountID      string    `json:"account_id"`
	MailboxID      string    `json:"mailbox_id"`
	Subject        string    `json:"subject"`
	FromName       string    `json:"from_name"`
	FromAddress    string    `json:"from_address"`
	SortDate       time.Time `json:"date"`
	Snippet        string    `json:"snippet"`
	HasAttachments bool      `json:"has_attachments"`
	Seen           bool      `json:"seen"`
	Size           int       `json:"size"`
	Starred        bool      `json:"starred"`
	Importance     int       `json:"importance"` // 1 high, 0 normal, -1 low
	Tags           []string  `json:"tags"`
	Spam           bool      `json:"spam"`
	// The threading headers, filled in by ListMessages so clients can group a
	// conversation (a message detail carries its own copies).
	MessageID  string `json:"message_id,omitempty"`
	InReplyTo  string `json:"in_reply_to,omitempty"`
	References string `json:"references,omitempty"`
}

const summaryCols = `id, account_id, mailbox_id, subject, from_name, from_address, sort_date, snippet, has_attachments, seen, size,
	starred, importance, tags, spam`

// ListOptions selects, filters and sorts messages.
type ListOptions struct {
	MailboxID   string   // "" for every mailbox
	Query       string   // in subject, sender or text
	From        string   // in the sender's name or address
	To          string   // in a recipient's (To or Cc) name or address
	Words       []string // full-text: every word, as a word prefix (letters and digits only)
	Unread      *bool    // only unread (true) or only read (false) messages
	Attachments bool     // only messages with attachments
	Since       *time.Time
	Until       *time.Time // exclusive
	AccountID   string
	Starred     *bool
	Importance  *int       // exactly this importance
	Tag         string     // has this tag
	Scope       *MailScope // limit to these accounts and folders (AI access)
	Sort        string     // "date" (default), "from", "subject" or "size"
	Asc         bool
	After       string // cursor from the previous page: "<sort key>\x00<id>"
	Offset      int    // skip this many (instead of a cursor)
	Limit       int
}

// sortKeys are the sort expressions; their text form is the cursor.
var sortKeys = map[string]struct{ expr, typ string }{
	"date":    {"sort_date", "timestamptz"},
	"from":    {"lower(coalesce(nullif(from_name, ''), from_address))", "text"},
	"subject": {"lower(subject)", "text"},
	"size":    {"size", "bigint"},
}

func likePattern(s string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s) + "%"
}

// where builds the filter of o for messages of userID.
func (o ListOptions) where(userID string) (string, []any) {
	args := []any{userID}
	arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	conds := []string{"user_id = $1"}
	if o.MailboxID != "" {
		conds = append(conds, "mailbox_id = "+arg(o.MailboxID)+"::uuid")
	}
	if o.Query != "" {
		a := arg(likePattern(o.Query))
		conds = append(conds, "(subject ILIKE "+a+" OR from_name ILIKE "+a+" OR from_address ILIKE "+a+" OR text_body ILIKE "+a+")")
	}
	if o.From != "" {
		a := arg(likePattern(o.From))
		conds = append(conds, "(from_name ILIKE "+a+" OR from_address ILIKE "+a+")")
	}
	if o.To != "" {
		a := arg(likePattern(o.To))
		conds = append(conds, "EXISTS (SELECT 1 FROM message_addresses ma WHERE ma.message_id = messages.id AND ma.field IN ('to', 'cc')"+
			" AND (ma.name ILIKE "+a+" OR ma.address ILIKE "+a+"))")
	}
	if q := tsPrefixQuery(o.Words, " & "); q != "" {
		conds = append(conds, "search @@ to_tsquery('simple', "+arg(q)+")")
	}
	if o.Unread != nil {
		conds = append(conds, "seen = "+arg(!*o.Unread))
	}
	if o.Attachments {
		conds = append(conds, "has_attachments")
	}
	if o.Since != nil {
		conds = append(conds, "sort_date >= "+arg(*o.Since))
	}
	if o.Until != nil {
		conds = append(conds, "sort_date < "+arg(*o.Until))
	}
	if o.AccountID != "" {
		conds = append(conds, "account_id = "+arg(o.AccountID)+"::uuid")
	}
	if o.Starred != nil {
		conds = append(conds, "starred = "+arg(*o.Starred))
	}
	if o.Importance != nil {
		conds = append(conds, "importance = "+arg(*o.Importance))
	}
	if o.Tag != "" {
		conds = append(conds, arg(o.Tag)+" = ANY (tags)")
	}
	if c := o.Scope.clause("", arg); c != "" {
		conds = append(conds, c)
	}
	return strings.Join(conds, " AND "), args
}

// tsPrefixQuery joins words into a prefix tsquery with op (" & " or " | ").
// Only letters and digits are kept, so the query cannot be malformed.
func tsPrefixQuery(words []string, op string) string {
	var terms []string
	for _, w := range words {
		w = strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return unicode.ToLower(r)
			}
			return -1
		}, w)
		if w != "" {
			terms = append(terms, w+":*")
		}
	}
	return strings.Join(terms, op)
}

// GroupCount is one group of a CountBy result.
type GroupCount struct {
	Key   string `json:"key"`
	Count int    `json:"count"`
}

// CountBy counts the messages a filter matches by sender, month (in loc),
// folder, account or tag: the largest groups first, at most limit.
func (t *Tx) CountBy(userID string, o ListOptions, by string, loc *time.Location, limit int) ([]GroupCount, error) {
	where, args := o.where(userID)
	var key, from string
	switch by {
	case "sender":
		key = "lower(from_address)"
	case "month":
		args = append(args, loc.String())
		key = "to_char(sort_date AT TIME ZONE $" + strconv.Itoa(len(args)) + ", 'YYYY-MM')"
	case "folder":
		key = "mailbox_id::text"
	case "account":
		key = "account_id::text"
	case "tag":
		key, from = "tag", ", unnest(tags) AS tag"
	default:
		return nil, fmt.Errorf("cannot count by %q", by)
	}
	order := "count(*) DESC, 1"
	if by == "month" {
		order = "1 DESC"
	}
	args = append(args, limit)
	rows, err := t.query(`SELECT `+key+` AS k, count(*) FROM messages`+from+` WHERE `+where+
		` GROUP BY 1 ORDER BY `+order+` LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []GroupCount{}
	for rows.Next() {
		var g GroupCount
		if err := rows.Scan(&g.Key, &g.Count); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// ListMessages lists a user's messages. The second result is the cursor for
// the next page ("" at the end).
func (t *Tx) ListMessages(userID string, o ListOptions) ([]MessageSummary, string, error) {
	key, ok := sortKeys[o.Sort]
	if !ok {
		key = sortKeys["date"]
	}
	dir, cmp := "DESC", "<"
	if o.Asc {
		dir, cmp = "ASC", ">"
	}
	if o.Limit <= 0 || o.Limit > 200 {
		o.Limit = 50
	}
	where, args := o.where(userID)
	if o.After != "" {
		v, id, ok := strings.Cut(o.After, "\x00")
		if !ok {
			return nil, "", ErrBadCursor
		}
		args = append(args, v, id)
		n := len(args)
		where += fmt.Sprintf(" AND (%s, id) %s ($%d::%s, $%d::uuid)", key.expr, cmp, n-1, key.typ, n)
	}
	args = append(args, o.Limit)
	tail := ` LIMIT $` + strconv.Itoa(len(args))
	if o.Offset > 0 && o.After == "" {
		args = append(args, o.Offset)
		tail += ` OFFSET $` + strconv.Itoa(len(args))
	}
	rows, err := t.query(`SELECT `+summaryCols+`, coalesce(message_id, ''), coalesce(in_reply_to, ''), coalesce(refs, ''), (`+key.expr+`)::text AS sort_key FROM messages WHERE `+where+
		` ORDER BY `+key.expr+` `+dir+`, id `+dir+tail, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	list := []MessageSummary{}
	var last string
	for rows.Next() {
		var m MessageSummary
		if err := rows.Scan(&m.ID, &m.AccountID, &m.MailboxID, &m.Subject, &m.FromName, &m.FromAddress,
			&m.SortDate, &m.Snippet, &m.HasAttachments, &m.Seen, &m.Size, &m.Starred, &m.Importance, pq.Array(&m.Tags), &m.Spam, &m.MessageID, &m.InReplyTo, &m.References, &last); err != nil {
			return nil, "", err
		}
		list = append(list, m)
	}
	next := ""
	if len(list) == o.Limit {
		next = last + "\x00" + list[len(list)-1].ID
	}
	return list, next, rows.Err()
}

// CountMessages counts the messages a filter matches.
func (t *Tx) CountMessages(userID string, o ListOptions) (int, error) {
	where, args := o.where(userID)
	var n int
	err := t.queryRow(`SELECT count(*) FROM messages WHERE `+where, args...).Scan(&n)
	return n, err
}

// MessageIDs lists the ids a filter matches, in list order, at most limit.
func (t *Tx) MessageIDs(userID string, o ListOptions, limit int) ([]string, error) {
	where, args := o.where(userID)
	args = append(args, limit)
	rows, err := t.query(`SELECT id FROM messages WHERE `+where+` ORDER BY sort_date DESC, id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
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

// ErrBadCursor means a page cursor could not be read.
var ErrBadCursor = errors.New("invalid cursor")

// MessageDetail is everything about a message except raw bytes and part content.
type MessageDetail struct {
	MessageSummary
	MessageID    string       `json:"message_id"`
	InReplyTo    string       `json:"in_reply_to"`
	References   string       `json:"references"`
	Date         *time.Time   `json:"header_date"`
	InternalDate *time.Time   `json:"internal_date"`
	ReceivedAt   time.Time    `json:"received_at"`
	Flags        []string     `json:"flags"`
	TextBody     string       `json:"text_body"`
	ParseErrors  []string     `json:"parse_errors"`
	SpamBy       string       `json:"spam_by"`    // who decided that it is spam or not: filter, rule, user or ""
	SpamScore    *int         `json:"spam_score"` // 0 to 100, if the filter looked at it
	SpamReasons  []string     `json:"spam_reasons"`
	Addresses    []AddressRow `json:"addresses"`
	Headers      []HeaderRow  `json:"headers"`
	Parts        []PartRow    `json:"parts"`
}

// AddressRow is one stored address.
type AddressRow struct {
	Field   string `json:"field"`
	Name    string `json:"name"`
	Address string `json:"address"`
}

// HeaderRow is one stored header field.
type HeaderRow struct {
	PartPath string `json:"part_path"`
	Name     string `json:"name"`
	Value    string `json:"value"`
}

// PartRow describes a MIME part without its content.
type PartRow struct {
	ID                string            `json:"id"`
	Path              string            `json:"path"`
	ContentType       string            `json:"content_type"`
	Params            map[string]string `json:"content_type_params"`
	Disposition       string            `json:"disposition"`
	DispositionParams map[string]string `json:"disposition_params"`
	Filename          string            `json:"filename"`
	ContentID         string            `json:"content_id"`
	TransferEncoding  string            `json:"transfer_encoding"`
	Charset           string            `json:"charset"`
	Multipart         bool              `json:"multipart"`
	ContentSize       int               `json:"content_size"`
	Errors            []string          `json:"errors"`
}

// MessageByID loads a message's details.
func (t *Tx) MessageByID(id string) (*MessageDetail, error) {
	var d MessageDetail
	err := t.queryRow(`SELECT `+summaryCols+`, message_id, in_reply_to, refs, date, internal_date, received_at,
		flags, text_body, parse_errors, spam_by, spam_score, spam_reasons FROM messages WHERE id = $1`, id).Scan(
		&d.ID, &d.AccountID, &d.MailboxID, &d.Subject, &d.FromName, &d.FromAddress, &d.SortDate, &d.Snippet,
		&d.HasAttachments, &d.Seen, &d.Size, &d.Starred, &d.Importance, pq.Array(&d.Tags), &d.Spam, &d.MessageID, &d.InReplyTo, &d.References, &d.Date, &d.InternalDate,
		&d.ReceivedAt, pq.Array(&d.Flags), &d.TextBody, pq.Array(&d.ParseErrors), &d.SpamBy, &d.SpamScore, pq.Array(&d.SpamReasons))
	if err != nil {
		return nil, mapErr(err)
	}

	rows, err := t.query(`SELECT field, name, address FROM message_addresses WHERE message_id = $1 ORDER BY field, position`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var a AddressRow
		if err := rows.Scan(&a.Field, &a.Name, &a.Address); err != nil {
			rows.Close()
			return nil, err
		}
		d.Addresses = append(d.Addresses, a)
	}
	rows.Close()

	rows, err = t.query(`SELECT p.path, h.name, h.value FROM message_headers h JOIN message_parts p ON p.id = h.part_id
		WHERE h.message_id = $1 ORDER BY p.raw_start, p.path, h.position`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var h HeaderRow
		if err := rows.Scan(&h.PartPath, &h.Name, &h.Value); err != nil {
			rows.Close()
			return nil, err
		}
		d.Headers = append(d.Headers, h)
	}
	rows.Close()

	rows, err = t.query(`SELECT id, path, content_type, content_type_params, disposition, disposition_params, filename,
		content_id, transfer_encoding, charset, multipart, content_size, errors
		FROM message_parts WHERE message_id = $1 ORDER BY raw_start, path`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p PartRow
		var ctp, cdp []byte
		if err := rows.Scan(&p.ID, &p.Path, &p.ContentType, &ctp, &p.Disposition, &cdp, &p.Filename, &p.ContentID,
			&p.TransferEncoding, &p.Charset, &p.Multipart, &p.ContentSize, pq.Array(&p.Errors)); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(ctp, &p.Params)
		_ = json.Unmarshal(cdp, &p.DispositionParams)
		d.Parts = append(d.Parts, p)
	}
	return &d, rows.Err()
}

// PartContent returns a leaf part's decoded content.
func (t *Tx) PartContent(partID string) (content []byte, filename, contentType string, err error) {
	var c []byte
	err = t.queryRow(`SELECT coalesce(content, ''::bytea), filename, content_type FROM message_parts WHERE id = $1`, partID).
		Scan(&c, &filename, &contentType)
	return c, filename, contentType, mapErr(err)
}

// MessageByPart loads the message a part belongs to.
func (t *Tx) MessageByPart(partID string) (*MessageDetail, error) {
	var id string
	if err := t.queryRow(`SELECT message_id FROM message_parts WHERE id = $1`, partID).Scan(&id); err != nil {
		return nil, mapErr(err)
	}
	return t.MessageByID(id)
}

// PartText returns a text part's content as UTF-8.
func (t *Tx) PartText(partID string) (string, error) {
	var s string
	err := t.queryRow(`SELECT coalesce(text, '') FROM message_parts WHERE id = $1`, partID).Scan(&s)
	return s, mapErr(err)
}

// RawMessage returns a message's exact bytes and subject.
func (t *Tx) RawMessage(id string) (raw []byte, subject string, err error) {
	err = t.queryRow(`SELECT raw, subject FROM messages WHERE id = $1`, id).Scan(&raw, &subject)
	return raw, subject, mapErr(err)
}

// SetSeen marks a message read or unread in MailDaemon.
func (t *Tx) SetSeen(id string, seen bool) error {
	return mustAffect(t.exec(`UPDATE messages SET seen = $2 WHERE id = $1`, id, seen))
}

// ---- write-back and deletion ----

// MessageRef identifies a message on its server.
type MessageRef struct {
	ID, AccountID, MailboxID, RemoteName, Protocol string
	Local                                          bool
	RemoteUID                                      *int64
	POP3UIDL                                       *string
	SHA256                                         []byte
}

// MessageRef loads where a message lives.
func (t *Tx) MessageRef(id string) (*MessageRef, error) {
	var r MessageRef
	err := t.queryRow(`SELECT m.id, m.account_id, m.mailbox_id, b.remote_name, a.in_protocol, b.local, m.remote_uid,
		m.pop3_uidl, m.sha256 FROM messages m JOIN mailboxes b ON b.id = m.mailbox_id
		JOIN mail_accounts a ON a.id = m.account_id WHERE m.id = $1`, id).
		Scan(&r.ID, &r.AccountID, &r.MailboxID, &r.RemoteName, &r.Protocol, &r.Local, &r.RemoteUID, &r.POP3UIDL, &r.SHA256)
	return &r, mapErr(err)
}

// DeleteMessage removes a message and records a tombstone so that it is not
// downloaded again while it remains on the server.
func (t *Tx) DeleteMessage(r *MessageRef, tenantID, userID string) error {
	if !r.Local || r.POP3UIDL != nil {
		if _, err := t.exec(`INSERT INTO message_tombstones (account_id, mailbox_id, tenant_id, user_id, remote_uid, pop3_uidl, sha256)
			VALUES ($1,$2,$3,$4,$5,$6,$7)`, r.AccountID, r.MailboxID, tenantID, userID, r.RemoteUID, r.POP3UIDL, r.SHA256); err != nil {
			return err
		}
	}
	if _, err := t.exec(`DELETE FROM mail_ops WHERE message_id = $1 AND kind IN ('seen', 'unseen', 'flag', 'unflag')`, r.ID); err != nil {
		return err
	}
	return mustAffect(t.exec(`DELETE FROM messages WHERE id = $1`, r.ID))
}

// Tombstoned reports whether identical bytes were deleted from this account.
func (t *Tx) Tombstoned(accountID string, sum []byte) (bool, error) {
	var ok bool
	err := t.queryRow(`SELECT EXISTS (SELECT 1 FROM message_tombstones WHERE account_id = $1 AND sha256 = $2)`, accountID, sum).Scan(&ok)
	return ok, err
}

// MoveMessage moves a message to another mailbox locally. Its UID there is
// unknown until the server reports it or the next sync matches it.
func (t *Tx) MoveMessage(id, mailboxID string) error {
	return mustAffect(t.exec(`UPDATE messages SET mailbox_id = $2, remote_uid = NULL WHERE id = $1`, id, mailboxID))
}

// SetMessageUID records a message's UID after a move or upload.
func (t *Tx) SetMessageUID(id string, uid int64) error {
	_, err := t.exec(`UPDATE messages SET remote_uid = $2 WHERE id = $1
		AND NOT EXISTS (SELECT 1 FROM messages x WHERE x.mailbox_id = messages.mailbox_id AND x.remote_uid = $2)`, id, uid)
	return err
}

// ApplyServerFlags updates read state and stars from the server, except for
// messages with a change of their own still waiting to be applied.
func (t *Tx) ApplyServerFlags(mailboxID string, uids []int64, seen, flagged []bool) error {
	_, err := t.exec(`UPDATE messages m SET seen = v.seen, starred = v.flagged
		FROM unnest($2::bigint[], $3::boolean[], $4::boolean[]) AS v(uid, seen, flagged)
		WHERE m.mailbox_id = $1 AND m.remote_uid = v.uid AND (m.seen <> v.seen OR m.starred <> v.flagged)
		AND NOT EXISTS (SELECT 1 FROM mail_ops o WHERE o.message_id = m.id)`, mailboxID, pq.Array(uids), pq.Array(seen), pq.Array(flagged))
	return err
}

// MailOp is a change to apply on the server.
type MailOp struct {
	ID        int64
	TenantID  string
	UserID    string
	AccountID string
	Kind      string // seen, unseen, flag, unflag, delete, move, append
	MessageID string
	Mailbox   string
	RemoteUID *int64
	POP3UIDL  *string
	Target    string
	Raw       []byte
	Attempts  int
}

// QueueOp adds a change. A read-state change replaces any earlier pending
// read-state change of the same message.
func (t *Tx) QueueOp(op MailOp) error {
	// A flag change replaces an earlier, not yet tried change of the same flag.
	pair := map[string]string{"seen": "'seen', 'unseen'", "unseen": "'seen', 'unseen'", "flag": "'flag', 'unflag'", "unflag": "'flag', 'unflag'"}
	if kinds, ok := pair[op.Kind]; ok {
		if _, err := t.exec(`DELETE FROM mail_ops WHERE message_id = $1 AND kind IN (`+kinds+`) AND attempts = 0`,
			op.MessageID); err != nil {
			return err
		}
	}
	_, err := t.exec(`INSERT INTO mail_ops (tenant_id, user_id, account_id, kind, message_id, mailbox, remote_uid, pop3_uidl, target, raw)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, op.TenantID, op.UserID, op.AccountID, op.Kind, nullable(op.MessageID),
		op.Mailbox, op.RemoteUID, op.POP3UIDL, op.Target, op.Raw)
	return err
}

// DueOps lists an account's changes that are due, oldest first.
func (t *Tx) DueOps(accountID string) ([]MailOp, error) {
	rows, err := t.query(`SELECT id, tenant_id, user_id, account_id, kind, coalesce(message_id::text, ''), mailbox,
		remote_uid, pop3_uidl, target, raw, attempts FROM mail_ops
		WHERE account_id = $1 AND next_attempt_at <= now() ORDER BY id LIMIT 500`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []MailOp
	for rows.Next() {
		var o MailOp
		if err := rows.Scan(&o.ID, &o.TenantID, &o.UserID, &o.AccountID, &o.Kind, &o.MessageID, &o.Mailbox,
			&o.RemoteUID, &o.POP3UIDL, &o.Target, &o.Raw, &o.Attempts); err != nil {
			return nil, err
		}
		list = append(list, o)
	}
	return list, rows.Err()
}

// OpDone removes an applied change.
func (t *Tx) OpDone(id int64) error {
	_, err := t.exec(`DELETE FROM mail_ops WHERE id = $1`, id)
	return err
}

// FastRetries is how many times a failed change is retried quickly, every
// FastRetryDelay, before it waits longer.
const (
	FastRetries    = 5
	FastRetryDelay = 3 * time.Second
)

// OpFailed records a failure and schedules a retry: FastRetries times after
// FastRetryDelay, then with exponential backoff (1 minute doubling up to 6
// hours).
func (t *Tx) OpFailed(id int64, msg string) error {
	_, err := t.exec(`UPDATE mail_ops SET attempts = attempts + 1, last_error = $2,
		next_attempt_at = now() + CASE WHEN attempts < $3 THEN make_interval(secs => $4)
			ELSE least(interval '6 hours', interval '1 minute' * power(2, least(attempts - $3, 12))) END
		WHERE id = $1`, id, msg, FastRetries, FastRetryDelay.Seconds())
	return err
}

// FailDueOps records a failure for every due change of an account, when the
// server could not be reached to try them.
func (t *Tx) FailDueOps(accountID, msg string) error {
	_, err := t.exec(`UPDATE mail_ops SET attempts = attempts + 1, last_error = $2,
		next_attempt_at = now() + CASE WHEN attempts < $3 THEN make_interval(secs => $4)
			ELSE least(interval '6 hours', interval '1 minute' * power(2, least(attempts - $3, 12))) END
		WHERE account_id = $1 AND next_attempt_at <= now()`, accountID, msg, FastRetries, FastRetryDelay.Seconds())
	return err
}

// NextOpAt returns when an account's next queued change is due, if any.
func (t *Tx) NextOpAt(accountID string) (*time.Time, error) {
	var at sql.NullTime
	if err := t.queryRow(`SELECT min(next_attempt_at) FROM mail_ops WHERE account_id = $1`, accountID).Scan(&at); err != nil {
		return nil, err
	}
	if !at.Valid {
		return nil, nil
	}
	return &at.Time, nil
}

// DiscardOps drops every pending change of an account.
func (t *Tx) DiscardOps(accountID string) error {
	_, err := t.exec(`DELETE FROM mail_ops WHERE account_id = $1`, accountID)
	return err
}

// RetryOps makes every pending change of an account due now, with its
// quick retries again.
func (t *Tx) RetryOps(accountID string) error {
	_, err := t.exec(`UPDATE mail_ops SET next_attempt_at = now(), attempts = 0 WHERE account_id = $1`, accountID)
	return err
}

// ---- AI retrieval ----

// AIDoc is a message given to the AI assistant as context.
type AIDoc struct {
	ID          string    `json:"id"`
	Subject     string    `json:"subject"`
	FromName    string    `json:"from_name"`
	FromAddress string    `json:"from_address"`
	Date        time.Time `json:"date"`
	Text        string    `json:"-"`
}

// SearchForAI returns a user's messages that best match the words, most
// relevant first; with no words, the most recent ones. maxText limits the
// text returned per message.
func (t *Tx) SearchForAI(userID string, words []string, limit, maxText int, o ListOptions) ([]AIDoc, error) {
	where, args := o.where(userID)
	q := tsPrefixQuery(words, " | ")
	args = append(args, q, limit, maxText)
	n := len(args)
	qa, la, ma := "$"+strconv.Itoa(n-2), "$"+strconv.Itoa(n-1), "$"+strconv.Itoa(n)
	rows, err := t.query(`SELECT id, subject, from_name, from_address, sort_date, left(text_body, `+ma+`)
		FROM messages WHERE `+where+` AND (`+qa+` = '' OR search @@ to_tsquery('simple', `+qa+`))
		ORDER BY CASE WHEN `+qa+` = '' THEN 0 ELSE ts_rank_cd(search, to_tsquery('simple', `+qa+`)) END DESC, sort_date DESC
		LIMIT `+la, args...)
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

func hasFlag(flags []string, f string) bool {
	for _, x := range flags {
		if strings.EqualFold(x, f) {
			return true
		}
	}
	return false
}

// MarkAnnounced records that rules and notifications were told about messages.
func (t *Tx) MarkAnnounced(ids []string) error {
	_, err := t.exec(`UPDATE messages SET announced_at = now() WHERE id = ANY ($1::uuid[])`, pq.Array(ids))
	return err
}

// UnannouncedMail returns, by account, the messages downloaded within the
// last hour that rules and notifications were never told about.
func (t *Tx) UnannouncedMail() (map[string][]string, error) {
	rows, err := t.query(`SELECT account_id, id FROM messages WHERE announced_at IS NULL
		AND received_at > now() - interval '1 hour' AND (remote_uid IS NOT NULL OR pop3_uidl IS NOT NULL)
		ORDER BY received_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var account, id string
		if err := rows.Scan(&account, &id); err != nil {
			return nil, err
		}
		out[account] = append(out[account], id)
	}
	return out, rows.Err()
}
