package store

import (
	"time"

	"github.com/lib/pq"
)

// ---- two-factor authentication ----

// SetTOTP stores a user's sealed authenticator secret and whether it is on.
func (t *Tx) SetTOTP(userID, sealedSecret string, enabled bool) error {
	return mustAffect(t.exec(`UPDATE users SET totp_secret = $2, totp_enabled = $3, totp_last_step = 0, updated_at = now()
		WHERE id = $1`, userID, sealedSecret, enabled))
}

// EnableTOTP turns on the stored authenticator secret.
func (t *Tx) EnableTOTP(userID string) error {
	return mustAffect(t.exec(`UPDATE users SET totp_enabled = true, updated_at = now() WHERE id = $1 AND totp_secret <> ''`, userID))
}

// UseTOTPStep records a used code's time step. It fails (false) if that step
// or a later one was already used, so a code cannot be replayed.
func (t *Tx) UseTOTPStep(userID string, step int64) (bool, error) {
	res, err := t.exec(`UPDATE users SET totp_last_step = $2 WHERE id = $1 AND totp_last_step < $2`, userID, step)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// SetRecoveryCodes replaces a user's recovery code hashes.
func (t *Tx) SetRecoveryCodes(userID string, hashes []string) error {
	if hashes == nil {
		hashes = []string{}
	}
	return mustAffect(t.exec(`UPDATE users SET recovery_codes = $2 WHERE id = $1`, userID, pq.Array(hashes)))
}

// UseRecoveryCode removes a recovery code hash, reporting whether it existed.
func (t *Tx) UseRecoveryCode(userID, hash string) (bool, error) {
	res, err := t.exec(`UPDATE users SET recovery_codes = array_remove(recovery_codes, $2)
		WHERE id = $1 AND $2 = ANY (recovery_codes)`, userID, hash)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// Passkey is a registered WebAuthn credential.
type Passkey struct {
	ID           string     `json:"id"`
	UserID       string     `json:"-"`
	TenantID     string     `json:"-"`
	CredentialID []byte     `json:"-"`
	PublicKey    []byte     `json:"-"`
	SignCount    int64      `json:"-"`
	Name         string     `json:"name"`
	CreatedAt    time.Time  `json:"created_at"`
	LastUsedAt   *time.Time `json:"last_used_at"`
}

// CreatePasskey stores a credential.
func (t *Tx) CreatePasskey(p *Passkey) error {
	return mapErr(t.queryRow(`INSERT INTO passkeys (user_id, tenant_id, credential_id, public_key, sign_count, name)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING id, created_at`,
		p.UserID, nullable(p.TenantID), p.CredentialID, p.PublicKey, p.SignCount, p.Name).Scan(&p.ID, &p.CreatedAt))
}

func scanPasskeys(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
	Close() error
}) ([]Passkey, error) {
	defer rows.Close()
	list := []Passkey{}
	for rows.Next() {
		var p Passkey
		var tid *string
		if err := rows.Scan(&p.ID, &p.UserID, &tid, &p.CredentialID, &p.PublicKey, &p.SignCount, &p.Name, &p.CreatedAt, &p.LastUsedAt); err != nil {
			return nil, err
		}
		if tid != nil {
			p.TenantID = *tid
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

const passkeyCols = `id, user_id, tenant_id, credential_id, public_key, sign_count, name, created_at, last_used_at`

// ListPasskeys lists a user's passkeys.
func (t *Tx) ListPasskeys(userID string) ([]Passkey, error) {
	rows, err := t.query(`SELECT `+passkeyCols+` FROM passkeys WHERE user_id = $1 ORDER BY created_at`, userID)
	if err != nil {
		return nil, err
	}
	return scanPasskeys(rows)
}

// PasskeyByCredential finds a passkey by its credential id.
func (t *Tx) PasskeyByCredential(credID []byte) (*Passkey, error) {
	rows, err := t.query(`SELECT `+passkeyCols+` FROM passkeys WHERE credential_id = $1`, credID)
	if err != nil {
		return nil, err
	}
	list, err := scanPasskeys(rows)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, ErrNotFound
	}
	return &list[0], nil
}

// UsePasskey records a successful use and the new signature counter.
func (t *Tx) UsePasskey(id string, signCount int64) error {
	_, err := t.exec(`UPDATE passkeys SET sign_count = $2, last_used_at = now() WHERE id = $1`, id, signCount)
	return err
}

// DeletePasskey removes one of a user's passkeys.
func (t *Tx) DeletePasskey(id, userID string) error {
	return mustAffect(t.exec(`DELETE FROM passkeys WHERE id = $1 AND user_id = $2`, id, userID))
}

// ---- platform administrators' memberships ----

// Membership is a platform administrator's place in an organization.
type Membership struct {
	TenantID       string `json:"tenant_id"`
	TenantName     string `json:"tenant_name"`
	Role           string `json:"role"`
	TenantDisabled bool   `json:"tenant_disabled"`
}

// AdminMemberships lists the organizations a platform administrator joined.
func (t *Tx) AdminMemberships(userID string) ([]Membership, error) {
	rows, err := t.query(`SELECT m.tenant_id, t.name, m.role, t.disabled FROM admin_memberships m
		JOIN tenants t ON t.id = m.tenant_id WHERE m.user_id = $1 ORDER BY lower(t.name)`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Membership{}
	for rows.Next() {
		var m Membership
		if err := rows.Scan(&m.TenantID, &m.TenantName, &m.Role, &m.TenantDisabled); err != nil {
			return nil, err
		}
		list = append(list, m)
	}
	return list, rows.Err()
}

// SetAdminMembership adds or changes a membership.
func (t *Tx) SetAdminMembership(userID, tenantID, role string) error {
	_, err := t.exec(`INSERT INTO admin_memberships (user_id, tenant_id, role) VALUES ($1, $2, $3)
		ON CONFLICT (user_id, tenant_id) DO UPDATE SET role = EXCLUDED.role`, userID, tenantID, role)
	return mapErr(err)
}

// DeleteAdminMembership removes a membership. The mail stays until the
// administrator's accounts in that organization are removed.
func (t *Tx) DeleteAdminMembership(userID, tenantID string) error {
	return mustAffect(t.exec(`DELETE FROM admin_memberships WHERE user_id = $1 AND tenant_id = $2`, userID, tenantID))
}

// PlatformMembers lists the platform administrators who joined an
// organization, with their role there. Needs system scope.
func (t *Tx) PlatformMembers(tenantID string) ([]User, error) {
	rows, err := t.query(`SELECT `+userCols+`, m.role FROM admin_memberships m JOIN users u ON u.id = m.user_id
		LEFT JOIN tenants t ON t.id = u.tenant_id WHERE m.tenant_id = $1 ORDER BY lower(u.name)`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []User{}
	for rows.Next() {
		var role string
		u, err := scanUser(scanWithExtra{rows, &role})
		if err != nil {
			return nil, err
		}
		u.Role, u.TenantID, u.PlatformMember = role, tenantID, true
		list = append(list, *u)
	}
	return list, rows.Err()
}

// scanWithExtra appends one destination to a row scan.
type scanWithExtra struct {
	row   interface{ Scan(...any) error }
	extra any
}

func (s scanWithExtra) Scan(dest ...any) error { return s.row.Scan(append(dest, s.extra)...) }

// SetSessionTenant sets the organization a platform administrator's session
// works in ("" for system administration).
func (t *Tx) SetSessionTenant(sessionID, tenantID string) error {
	return mustAffect(t.exec(`UPDATE sessions SET context_tenant_id = $2 WHERE id = $1`, sessionID, nullable(tenantID)))
}

// DeleteUserMailIn removes a user's mail accounts (and with them all their
// mail) in one organization. Used when a platform administrator leaves it.
func (t *Tx) DeleteUserMailIn(userID, tenantID string) error {
	_, err := t.exec(`DELETE FROM mail_accounts WHERE user_id = $1 AND tenant_id = $2`, userID, tenantID)
	return err
}

// DeletePasskeys removes all of a user's passkeys.
func (t *Tx) DeletePasskeys(userID string) error {
	_, err := t.exec(`DELETE FROM passkeys WHERE user_id = $1`, userID)
	return err
}
