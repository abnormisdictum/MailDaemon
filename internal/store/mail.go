package store

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"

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
	LastSyncAt          *time.Time `json:"last_sync_at"`
	LastSyncOKAt        *time.Time `json:"last_sync_ok_at"`
	LastSyncError       string     `json:"last_sync_error"`
	CreatedAt           time.Time  `json:"created_at"`
}

// NewID returns a random UUID (version 4).
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

const accountCols = `id, tenant_id, user_id, name, sender_name, email, in_protocol, in_host, in_port, in_security,
	in_username, in_password, smtp_host, smtp_port, smtp_security, smtp_username, smtp_password,
	sync_enabled, sync_interval_minutes, sync_requested, last_sync_at, last_sync_ok_at, last_sync_error, created_at`

func scanAccount(row interface{ Scan(...any) error }) (*MailAccount, error) {
	var a MailAccount
	err := row.Scan(&a.ID, &a.TenantID, &a.UserID, &a.Name, &a.SenderName, &a.Email, &a.InProtocol, &a.InHost,
		&a.InPort, &a.InSecurity, &a.InUsername, &a.InPassword, &a.SMTPHost, &a.SMTPPort, &a.SMTPSecurity,
		&a.SMTPUsername, &a.SMTPPassword, &a.SyncEnabled, &a.SyncIntervalMinutes, &a.SyncRequested,
		&a.LastSyncAt, &a.LastSyncOKAt, &a.LastSyncError, &a.CreatedAt)
	if err != nil {
		return nil, mapErr(err)
	}
	return &a, nil
}

// CreateMailAccount inserts a; a.ID must be set (passwords are sealed with it).
func (t *Tx) CreateMailAccount(a *MailAccount) error {
	return mapErr(t.queryRow(`INSERT INTO mail_accounts (id, tenant_id, user_id, name, sender_name, email,
		in_protocol, in_host, in_port, in_security, in_username, in_password,
		smtp_host, smtp_port, smtp_security, smtp_username, smtp_password, sync_enabled, sync_interval_minutes)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19) RETURNING created_at`,
		a.ID, a.TenantID, a.UserID, a.Name, a.SenderName, a.Email, a.InProtocol, a.InHost, a.InPort, a.InSecurity,
		a.InUsername, a.InPassword, a.SMTPHost, a.SMTPPort, a.SMTPSecurity, a.SMTPUsername, a.SMTPPassword,
		a.SyncEnabled, a.SyncIntervalMinutes).Scan(&a.CreatedAt))
}

// UpdateMailAccount saves every editable field of a and requests a sync.
func (t *Tx) UpdateMailAccount(a *MailAccount) error {
	return mustAffect(t.exec(`UPDATE mail_accounts SET name=$2, sender_name=$3, email=$4, in_protocol=$5,
		in_host=$6, in_port=$7, in_security=$8, in_username=$9, in_password=$10, smtp_host=$11, smtp_port=$12,
		smtp_security=$13, smtp_username=$14, smtp_password=$15, sync_enabled=$16, sync_interval_minutes=$17,
		sync_requested=true, last_sync_error='' WHERE id=$1`,
		a.ID, a.Name, a.SenderName, a.Email, a.InProtocol, a.InHost, a.InPort, a.InSecurity, a.InUsername,
		a.InPassword, a.SMTPHost, a.SMTPPort, a.SMTPSecurity, a.SMTPUsername, a.SMTPPassword,
		a.SyncEnabled, a.SyncIntervalMinutes))
}

// MailAccountByID finds an account.
func (t *Tx) MailAccountByID(id string) (*MailAccount, error) {
	return scanAccount(t.queryRow(`SELECT `+accountCols+` FROM mail_accounts WHERE id = $1`, id))
}

// ListMailAccounts lists a user's accounts.
func (t *Tx) ListMailAccounts(userID string) ([]MailAccount, error) {
	return t.accounts(`SELECT `+accountCols+` FROM mail_accounts WHERE user_id = $1 ORDER BY lower(name)`, userID)
}

// DueMailAccounts lists accounts that should sync now.
func (t *Tx) DueMailAccounts() ([]MailAccount, error) {
	return t.accounts(`SELECT ` + accountCols + ` FROM mail_accounts a WHERE sync_enabled AND (sync_requested
		OR last_sync_at IS NULL OR last_sync_at < now() - make_interval(mins => sync_interval_minutes))
		AND EXISTS (SELECT 1 FROM users u JOIN tenants t ON t.id = u.tenant_id
			WHERE u.id = a.user_id AND NOT u.disabled AND NOT t.disabled)
		ORDER BY sync_requested DESC, last_sync_at NULLS FIRST LIMIT 50`)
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
		RETURNING id, uidvalidity, last_uid`,
		tenantID, userID, mb.AccountID, mb.RemoteName, mb.Name, mb.Delimiter, pq.Array(mb.Attributes), mb.Role, mb.Local,
	).Scan(&mb.ID, &mb.UIDValidity, &mb.LastUID))
}

// SetMailboxState stores IMAP sync progress.
func (t *Tx) SetMailboxState(id string, uidValidity, lastUID int64) error {
	_, err := t.exec(`UPDATE mailboxes SET uidvalidity = $2, last_uid = $3 WHERE id = $1`, id, uidValidity, lastUID)
	return err
}

// ListMailboxes lists a user's mailboxes with message counts.
func (t *Tx) ListMailboxes(userID string) ([]Mailbox, error) {
	rows, err := t.query(`SELECT m.id, m.account_id, m.name, m.delimiter, m.attributes, m.role, m.local,
		(SELECT count(*) FROM messages x WHERE x.mailbox_id = m.id),
		(SELECT count(*) FROM messages x WHERE x.mailbox_id = m.id AND NOT x.seen)
		FROM mailboxes m WHERE m.user_id = $1
		ORDER BY m.account_id, m.role <> 'inbox', lower(m.name)`, userID)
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
// bytes, without a UID) the new UID, after a UIDVALIDITY change. It reports
// whether such a message existed.
func (t *Tx) AdoptBySHA(mailboxID string, sum []byte, uid int64) (bool, error) {
	res, err := t.exec(`UPDATE messages SET remote_uid = $3 WHERE id = (
		SELECT id FROM messages WHERE mailbox_id = $1 AND sha256 = $2 AND (remote_uid IS NULL OR remote_uid <> $3) LIMIT 1)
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

// KnownUIDLs returns the POP3 unique ids already stored in a mailbox.
func (t *Tx) KnownUIDLs(mailboxID string) (map[string]bool, error) {
	rows, err := t.query(`SELECT pop3_uidl FROM messages WHERE mailbox_id = $1 AND pop3_uidl IS NOT NULL`, mailboxID)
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
		date, sort_date, snippet, text_body, has_attachments, parse_errors)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25)`,
		id, n.TenantID, n.UserID, n.AccountID, n.MailboxID, n.RemoteUID, n.POP3UIDL, p.Raw, len(p.Raw), sum[:],
		n.InternalDate, pq.Array(flags), n.Seen, p.MessageID, p.InReplyTo, p.References, p.Subject, fromName, fromAddr,
		p.Date, sortDate, p.Snippet, p.TextBody, p.HasAttachments, pq.Array(errs)); err != nil {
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
}

const summaryCols = `id, account_id, mailbox_id, subject, from_name, from_address, sort_date, snippet, has_attachments, seen, size`

// ListMessages lists a user's messages, newest first. mailboxID "" lists all
// mailboxes; q filters by subject, sender or text; the cursor continues
// after (beforeDate, beforeID).
func (t *Tx) ListMessages(userID, mailboxID, q string, beforeDate *time.Time, beforeID string, limit int) ([]MessageSummary, error) {
	like := ""
	if q != "" {
		like = "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q) + "%"
	}
	rows, err := t.query(`SELECT `+summaryCols+` FROM messages
		WHERE user_id = $1 AND ($2 = '' OR mailbox_id = nullif($2, '')::uuid)
		AND ($3 = '' OR subject ILIKE $3 OR from_name ILIKE $3 OR from_address ILIKE $3 OR text_body ILIKE $3)
		AND ($4::timestamptz IS NULL OR (sort_date, id) < ($4, nullif($5, '')::uuid))
		ORDER BY sort_date DESC, id DESC LIMIT $6`, userID, mailboxID, like, beforeDate, beforeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []MessageSummary{}
	for rows.Next() {
		var m MessageSummary
		if err := rows.Scan(&m.ID, &m.AccountID, &m.MailboxID, &m.Subject, &m.FromName, &m.FromAddress,
			&m.SortDate, &m.Snippet, &m.HasAttachments, &m.Seen, &m.Size); err != nil {
			return nil, err
		}
		list = append(list, m)
	}
	return list, rows.Err()
}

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
		flags, text_body, parse_errors FROM messages WHERE id = $1`, id).Scan(
		&d.ID, &d.AccountID, &d.MailboxID, &d.Subject, &d.FromName, &d.FromAddress, &d.SortDate, &d.Snippet,
		&d.HasAttachments, &d.Seen, &d.Size, &d.MessageID, &d.InReplyTo, &d.References, &d.Date, &d.InternalDate,
		&d.ReceivedAt, pq.Array(&d.Flags), &d.TextBody, pq.Array(&d.ParseErrors))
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

// RawMessage returns a message's exact bytes and subject.
func (t *Tx) RawMessage(id string) (raw []byte, subject string, err error) {
	err = t.queryRow(`SELECT raw, subject FROM messages WHERE id = $1`, id).Scan(&raw, &subject)
	return raw, subject, mapErr(err)
}

// SetSeen marks a message read or unread in MailDaemon.
func (t *Tx) SetSeen(id string, seen bool) error {
	return mustAffect(t.exec(`UPDATE messages SET seen = $2 WHERE id = $1`, id, seen))
}
