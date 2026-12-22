package store

import (
	"database/sql"
	"errors"
	"time"

	"github.com/lib/pq"
)

// PushDevice is a phone that receives notifications through UnifiedPush.
type PushDevice struct {
	ID            string     `json:"id"`
	TenantID      string     `json:"-"`
	UserID        string     `json:"-"`
	Name          string     `json:"name"`
	Endpoint      string     `json:"endpoint"`
	P256dh        string     `json:"-"`
	Auth          string     `json:"-"`
	OnlyImportant bool       `json:"only_important"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	LastSentAt    *time.Time `json:"last_sent_at"`
	LastError     string     `json:"last_error"`
	Failures      int        `json:"failures"`
	// TopicStatus says whether MailDaemon created the phone's topic on the
	// gateway: "reserved", "open" (no credentials; the gateway must accept
	// anyone's messages), "shared" (a rule on the gateway covers it),
	// "unsupported" (not ntfy) or "failed".
	TopicStatus string `json:"topic_status"`
	TopicNote   string `json:"topic_note"`
}

const pushCols = `id, tenant_id, user_id, name, endpoint, p256dh, auth, only_important, created_at, updated_at, last_sent_at, last_error, failures,
	topic_status, topic_note`

func scanPushDevices(rows *sql.Rows, err error) ([]PushDevice, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PushDevice{}
	for rows.Next() {
		var d PushDevice
		var sent sql.NullTime
		if err := rows.Scan(&d.ID, &d.TenantID, &d.UserID, &d.Name, &d.Endpoint, &d.P256dh, &d.Auth, &d.OnlyImportant,
			&d.CreatedAt, &d.UpdatedAt, &sent, &d.LastError, &d.Failures, &d.TopicStatus, &d.TopicNote); err != nil {
			return nil, err
		}
		if sent.Valid {
			d.LastSentAt = &sent.Time
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// PushDevices lists a user's phones.
func (t *Tx) PushDevices(userID string) ([]PushDevice, error) {
	return scanPushDevices(t.query(`SELECT `+pushCols+` FROM push_devices WHERE user_id = $1 ORDER BY created_at`, userID))
}

// PushDevice returns one phone.
func (t *Tx) PushDevice(id string) (*PushDevice, error) {
	list, err := scanPushDevices(t.query(`SELECT `+pushCols+` FROM push_devices WHERE id = $1`, id))
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, ErrNotFound
	}
	return &list[0], nil
}

// SavePushDevice registers a phone, or updates it: by id when set (a new
// endpoint for the same phone), else by endpoint.
func (t *Tx) SavePushDevice(d *PushDevice) error {
	if d.ID != "" {
		err := t.queryRow(`UPDATE push_devices SET name = $2, endpoint = $3, p256dh = $4, auth = $5, only_important = $6,
			updated_at = now(), failures = 0, last_error = '' WHERE id = $1 RETURNING created_at, updated_at`,
			d.ID, d.Name, d.Endpoint, d.P256dh, d.Auth, d.OnlyImportant).Scan(&d.CreatedAt, &d.UpdatedAt)
		return mapErr(err)
	}
	d.ID = NewID()
	return mapErr(t.queryRow(`INSERT INTO push_devices (id, tenant_id, user_id, name, endpoint, p256dh, auth, only_important)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (user_id, endpoint) DO UPDATE SET name = EXCLUDED.name, p256dh = EXCLUDED.p256dh, auth = EXCLUDED.auth,
			only_important = EXCLUDED.only_important, updated_at = now(), failures = 0, last_error = ''
		RETURNING id, created_at, updated_at`,
		d.ID, d.TenantID, d.UserID, d.Name, d.Endpoint, d.P256dh, d.Auth, d.OnlyImportant).Scan(&d.ID, &d.CreatedAt, &d.UpdatedAt))
}

// SetPushTopic records whether the phone's topic was created on the gateway.
func (t *Tx) SetPushTopic(id, status, note string) error {
	if len(note) > 500 {
		note = note[:500]
	}
	_, err := t.exec(`UPDATE push_devices SET topic_status = $2, topic_note = $3 WHERE id = $1`, id, status, note)
	return err
}

// DeletePushDevice removes a phone.
func (t *Tx) DeletePushDevice(id string) error {
	return mapErr(mustAffect(t.exec(`DELETE FROM push_devices WHERE id = $1`, id)))
}

// PushResult records the outcome of sending to a phone.
func (t *Tx) PushResult(id string, problem string) error {
	if problem == "" {
		_, err := t.exec(`UPDATE push_devices SET last_sent_at = now(), failures = 0, last_error = '' WHERE id = $1`, id)
		return err
	}
	if len(problem) > 500 {
		problem = problem[:500]
	}
	_, err := t.exec(`UPDATE push_devices SET failures = failures + 1, last_error = $2 WHERE id = $1`, id, problem)
	return err
}

// PushMessage is what a new-mail notification shows.
type PushMessage struct {
	ID        string
	AccountID string
	Account   string
	FromName  string
	FromAddr  string
	Subject   string
	Important bool
}

// NewInboxMail returns, of the given messages, those a phone should hear
// about: still in an inbox (rules may have moved them), unread, not spam, and
// received in the last day, so downloading an old mailbox notifies nothing.
// Newest first.
func (t *Tx) NewInboxMail(userID string, ids []string) ([]PushMessage, error) {
	rows, err := t.query(`SELECT m.id, m.account_id, a.name, m.from_name, m.from_address, m.subject, m.importance > 0 OR m.starred
		FROM messages m JOIN mailboxes b ON b.id = m.mailbox_id JOIN mail_accounts a ON a.id = m.account_id
		WHERE m.user_id = $1 AND m.id = ANY($2) AND b.role = 'inbox' AND NOT m.seen AND NOT m.spam
			AND m.sort_date BETWEEN now() - interval '1 day' AND now() + interval '1 day'
		ORDER BY m.sort_date DESC`, userID, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PushMessage
	for rows.Next() {
		var m PushMessage
		if err := rows.Scan(&m.ID, &m.AccountID, &m.Account, &m.FromName, &m.FromAddr, &m.Subject, &m.Important); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// InstanceKey returns a sealed instance key, creating it with make the
// first time (by whichever process gets there first).
func (t *Tx) InstanceKey(name string, make func() (string, error)) (string, error) {
	var sealed string
	err := t.queryRow(`SELECT sealed FROM instance_keys WHERE name = $1`, name).Scan(&sealed)
	if err == nil {
		return sealed, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if sealed, err = make(); err != nil {
		return "", err
	}
	if _, err := t.exec(`INSERT INTO instance_keys (name, sealed) VALUES ($1, $2) ON CONFLICT (name) DO NOTHING`, name, sealed); err != nil {
		return "", err
	}
	err = t.queryRow(`SELECT sealed FROM instance_keys WHERE name = $1`, name).Scan(&sealed)
	return sealed, err
}
