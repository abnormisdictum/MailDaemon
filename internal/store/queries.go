package store

import (
	"database/sql"
	"encoding/json"

	"github.com/lib/pq"
)

// ---- users ----

const userCols = `u.id, u.tenant_id, coalesce(t.name, ''), u.email, u.name, u.role, u.disabled,
	u.must_change_password, u.created_at, u.password_hash, coalesce(t.disabled, false),
	u.totp_enabled, (SELECT count(*) FROM passkeys pk WHERE pk.user_id = u.id), cardinality(u.recovery_codes),
	u.totp_secret, u.totp_last_step, u.recovery_codes`

const userFrom = ` FROM users u LEFT JOIN tenants t ON t.id = u.tenant_id `

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var tid sql.NullString
	err := row.Scan(&u.ID, &tid, &u.TenantName, &u.Email, &u.Name, &u.Role, &u.Disabled,
		&u.MustChangePassword, &u.CreatedAt, &u.PasswordHash, &u.TenantDisabled,
		&u.TOTPEnabled, &u.Passkeys, &u.RecoveryCodesLeft, &u.TOTPSecret, &u.TOTPLastStep, pq.Array(&u.RecoveryCodes))
	if err != nil {
		return nil, mapErr(err)
	}
	u.TenantID = str(tid)
	return &u, nil
}

// CountUsers counts users visible in the current scope.
func (t *Tx) CountUsers() (int, error) {
	var n int
	return n, mapErr(t.queryRow(`SELECT count(*) FROM users`).Scan(&n))
}

// CreateUser inserts u and fills in its id and creation time.
func (t *Tx) CreateUser(u *User) error {
	return mapErr(t.queryRow(`INSERT INTO users
		(tenant_id, email, name, role, password_hash, must_change_password)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING id, created_at`,
		nullable(u.TenantID), u.Email, u.Name, u.Role, u.PasswordHash, u.MustChangePassword,
	).Scan(&u.ID, &u.CreatedAt))
}

// UserByEmail finds a user by email, case-insensitively.
func (t *Tx) UserByEmail(email string) (*User, error) {
	return scanUser(t.queryRow(`SELECT `+userCols+userFrom+`WHERE lower(u.email) = lower($1)`, email))
}

// UserByID finds a user by id.
func (t *Tx) UserByID(id string) (*User, error) {
	return scanUser(t.queryRow(`SELECT `+userCols+userFrom+`WHERE u.id = $1`, id))
}

// ListUsers lists a tenant's users.
func (t *Tx) ListUsers(tenantID string) ([]User, error) {
	rows, err := t.query(`SELECT `+userCols+userFrom+`WHERE u.tenant_id = $1 ORDER BY lower(u.name)`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	users := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, *u)
	}
	return users, rows.Err()
}

// UpdateUser changes a user's name, role and disabled flag.
func (t *Tx) UpdateUser(id, name, role string, disabled bool) error {
	return mustAffect(t.exec(`UPDATE users SET name = $2, role = $3, disabled = $4, updated_at = now()
		WHERE id = $1`, id, name, role, disabled))
}

// UpdateUserName changes a user's display name.
func (t *Tx) UpdateUserName(id, name string) error {
	return mustAffect(t.exec(`UPDATE users SET name = $2, updated_at = now() WHERE id = $1`, id, name))
}

// SetPassword stores a new password hash.
func (t *Tx) SetPassword(id, hash string, mustChange bool) error {
	return mustAffect(t.exec(`UPDATE users SET password_hash = $2, must_change_password = $3, updated_at = now()
		WHERE id = $1`, id, hash, mustChange))
}

// DeleteUser removes a user and, by cascade, their sessions.
func (t *Tx) DeleteUser(id string) error {
	return mustAffect(t.exec(`DELETE FROM users WHERE id = $1`, id))
}

// CountActiveAdmins counts enabled tenant admins in a tenant, excluding one user.
func (t *Tx) CountActiveAdmins(tenantID, excludeUserID string) (int, error) {
	var n int
	err := t.queryRow(`SELECT count(*) FROM users WHERE tenant_id = $1 AND role = 'tenant_admin'
		AND NOT disabled AND id <> $2`, tenantID, excludeUserID).Scan(&n)
	return n, mapErr(err)
}

// ---- sessions ----

// CreateSession stores a session for a hashed token.
func (t *Tx) CreateSession(s *Session, tokenHash []byte) error {
	return mapErr(t.queryRow(`INSERT INTO sessions (user_id, tenant_id, token_hash, ip, user_agent, expires_at, sso)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id, created_at, last_seen_at`,
		s.UserID, nullable(s.TenantID), tokenHash, s.IP, s.UserAgent, s.ExpiresAt, s.SSO,
	).Scan(&s.ID, &s.CreatedAt, &s.LastSeenAt))
}

// SessionByToken returns the unexpired session for a token hash and its user.
func (t *Tx) SessionByToken(tokenHash []byte) (*Session, *User, error) {
	var s Session
	var tid, ctx sql.NullString
	err := t.queryRow(`SELECT id, user_id, tenant_id, context_tenant_id, ip, user_agent, created_at, last_seen_at, expires_at, sso
		FROM sessions WHERE token_hash = $1 AND expires_at > now()`, tokenHash).
		Scan(&s.ID, &s.UserID, &tid, &ctx, &s.IP, &s.UserAgent, &s.CreatedAt, &s.LastSeenAt, &s.ExpiresAt, &s.SSO)
	if err != nil {
		return nil, nil, mapErr(err)
	}
	s.TenantID, s.Context = str(tid), str(ctx)
	u, err := t.UserByID(s.UserID)
	if err != nil {
		return nil, nil, err
	}
	return &s, u, nil
}

// TouchSession records activity, at most once a minute.
func (t *Tx) TouchSession(id string) error {
	_, err := t.exec(`UPDATE sessions SET last_seen_at = now()
		WHERE id = $1 AND last_seen_at < now() - interval '1 minute'`, id)
	return err
}

// ListSessions lists a user's active sessions, newest first.
func (t *Tx) ListSessions(userID string) ([]Session, error) {
	rows, err := t.query(`SELECT id, ip, user_agent, created_at, last_seen_at, expires_at, sso FROM sessions
		WHERE user_id = $1 AND expires_at > now() ORDER BY last_seen_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Session{}
	for rows.Next() {
		var s Session
		if err := rows.Scan(&s.ID, &s.IP, &s.UserAgent, &s.CreatedAt, &s.LastSeenAt, &s.ExpiresAt, &s.SSO); err != nil {
			return nil, err
		}
		list = append(list, s)
	}
	return list, rows.Err()
}

// DeleteSession removes one of a user's sessions.
func (t *Tx) DeleteSession(id, userID string) error {
	return mustAffect(t.exec(`DELETE FROM sessions WHERE id = $1 AND user_id = $2`, id, userID))
}

// DeleteSessionByToken removes the session for a token hash.
func (t *Tx) DeleteSessionByToken(tokenHash []byte) error {
	_, err := t.exec(`DELETE FROM sessions WHERE token_hash = $1`, tokenHash)
	return err
}

// DeleteUserSessions removes all of a user's sessions except one ("" keeps none).
func (t *Tx) DeleteUserSessions(userID, exceptID string) error {
	_, err := t.exec(`DELETE FROM sessions WHERE user_id = $1 AND id::text <> $2`, userID, exceptID)
	return err
}

// DeleteExpiredSessions removes expired sessions.
func (t *Tx) DeleteExpiredSessions() error {
	_, err := t.exec(`DELETE FROM sessions WHERE expires_at <= now()`)
	return err
}

// ---- tenants ----

// ListTenants lists all tenants with their user counts.
func (t *Tx) ListTenants() ([]Tenant, error) {
	rows, err := t.query(`SELECT t.id, t.name, t.disabled, t.created_at,
		(SELECT count(*) FROM users u WHERE u.tenant_id = t.id)
		+ (SELECT count(*) FROM admin_memberships m WHERE m.tenant_id = t.id)
		FROM tenants t ORDER BY lower(t.name)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Tenant{}
	for rows.Next() {
		var tn Tenant
		if err := rows.Scan(&tn.ID, &tn.Name, &tn.Disabled, &tn.CreatedAt, &tn.Users); err != nil {
			return nil, err
		}
		list = append(list, tn)
	}
	return list, rows.Err()
}

// CreateTenant inserts a tenant.
func (t *Tx) CreateTenant(name string) (*Tenant, error) {
	tn := Tenant{Name: name}
	err := t.queryRow(`INSERT INTO tenants (name) VALUES ($1) RETURNING id, created_at`, name).
		Scan(&tn.ID, &tn.CreatedAt)
	return &tn, mapErr(err)
}

// TenantByID finds a tenant.
func (t *Tx) TenantByID(id string) (*Tenant, error) {
	var tn Tenant
	err := t.queryRow(`SELECT id, name, disabled, created_at FROM tenants WHERE id = $1`, id).
		Scan(&tn.ID, &tn.Name, &tn.Disabled, &tn.CreatedAt)
	return &tn, mapErr(err)
}

// UpdateTenant renames or disables a tenant.
func (t *Tx) UpdateTenant(id, name string, disabled bool) error {
	return mustAffect(t.exec(`UPDATE tenants SET name = $2, disabled = $3 WHERE id = $1`, id, name, disabled))
}

// DeleteTenant removes a tenant and, by cascade, all of its data.
func (t *Tx) DeleteTenant(id string) error {
	return mustAffect(t.exec(`DELETE FROM tenants WHERE id = $1`, id))
}

// ---- settings ----

// Settings returns stored settings for a tenant ("" for platform settings).
func (t *Tx) Settings(tenantID string) (map[string]json.RawMessage, error) {
	rows, err := t.query(`SELECT key, value FROM settings
		WHERE tenant_id IS NOT DISTINCT FROM $1::uuid`, nullable(tenantID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]json.RawMessage{}
	for rows.Next() {
		var k string
		var v []byte
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		m[k] = v
	}
	return m, rows.Err()
}

// PutSetting stores a setting.
func (t *Tx) PutSetting(tenantID, key string, value json.RawMessage, by string) error {
	_, err := t.exec(`INSERT INTO settings (tenant_id, key, value, updated_by) VALUES ($1, $2, $3, $4)
		ON CONFLICT (coalesce(tenant_id, '00000000-0000-0000-0000-000000000000'), key)
		DO UPDATE SET value = EXCLUDED.value, updated_by = EXCLUDED.updated_by, updated_at = now()`,
		nullable(tenantID), key, []byte(value), nullable(by))
	return err
}

// ---- audit ----

// Audit records an event.
func (t *Tx) Audit(e AuditEntry) error {
	_, err := t.exec(`INSERT INTO audit_log (tenant_id, actor_id, actor_email, action, detail, ip)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		nullable(e.TenantID), nullable(e.ActorID), e.ActorEmail, e.Action, e.Detail, e.IP)
	return err
}

// ListAudit returns up to limit events older than beforeID (0 for newest),
// for one tenant, or for all tenants and the platform when tenantID is "".
func (t *Tx) ListAudit(tenantID string, beforeID int64, limit int) ([]AuditEntry, error) {
	rows, err := t.query(`SELECT a.id, coalesce(tn.name, ''), a.actor_email, a.action, a.detail, a.ip, a.at
		FROM audit_log a LEFT JOIN tenants tn ON tn.id = a.tenant_id
		WHERE ($1::uuid IS NULL OR a.tenant_id = $1::uuid) AND ($2 = 0 OR a.id < $2)
		ORDER BY a.id DESC LIMIT $3`, nullable(tenantID), beforeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.ID, &e.TenantName, &e.ActorEmail, &e.Action, &e.Detail, &e.IP, &e.At); err != nil {
			return nil, err
		}
		list = append(list, e)
	}
	return list, rows.Err()
}
