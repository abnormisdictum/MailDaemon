package store

import (
	"database/sql"
	"time"
)

// MCPGrant is an outside AI client's access to a user's mail through the
// MCP server: a personal access token or an OAuth authorization.
type MCPGrant struct {
	ID             string     `json:"id"`
	TenantID       string     `json:"-"`
	UserID         string     `json:"-"`
	Kind           string     `json:"kind"` // "token" or "oauth"
	Name           string     `json:"name"`
	ClientKey      string     `json:"-"`
	RedirectURI    string     `json:"redirect_uri,omitempty"`
	AccessHash     []byte     `json:"-"`
	AccessExpires  time.Time  `json:"-"`
	RefreshHash    []byte     `json:"-"`
	RefreshExpires *time.Time `json:"-"`
	CreatedAt      time.Time  `json:"created_at"`
	LastUsedAt     *time.Time `json:"last_used_at"`
	LastIP         string     `json:"last_ip"`
	// Expires is when the grant ends unless used: the token's expiry, or
	// for OAuth the refresh token's.
	Expires time.Time `json:"expires_at"`
}

const mcpCols = `id, tenant_id, user_id, kind, name, client_key, redirect_uri, access_hash, access_expires,
	refresh_hash, refresh_expires, created_at, last_used_at, last_ip`

func scanMCPGrants(rows *sql.Rows, err error) ([]MCPGrant, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MCPGrant{}
	for rows.Next() {
		var g MCPGrant
		var rexp, used sql.NullTime
		if err := rows.Scan(&g.ID, &g.TenantID, &g.UserID, &g.Kind, &g.Name, &g.ClientKey, &g.RedirectURI, &g.AccessHash,
			&g.AccessExpires, &g.RefreshHash, &rexp, &g.CreatedAt, &used, &g.LastIP); err != nil {
			return nil, err
		}
		g.Expires = g.AccessExpires
		if rexp.Valid {
			g.RefreshExpires = &rexp.Time
			g.Expires = rexp.Time
		}
		if used.Valid {
			g.LastUsedAt = &used.Time
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func oneGrant(list []MCPGrant, err error) (*MCPGrant, error) {
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, ErrNotFound
	}
	return &list[0], nil
}

// CreateMCPGrant stores a new grant and sets its id.
func (t *Tx) CreateMCPGrant(g *MCPGrant) error {
	return t.queryRow(`INSERT INTO mcp_grants (tenant_id, user_id, kind, name, client_key, redirect_uri, access_hash, access_expires,
		refresh_hash, refresh_expires) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id, created_at`,
		g.TenantID, g.UserID, g.Kind, g.Name, g.ClientKey, g.RedirectURI, g.AccessHash, g.AccessExpires,
		nullBytes(g.RefreshHash), g.RefreshExpires).Scan(&g.ID, &g.CreatedAt)
}

func nullBytes(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

// MCPGrants lists a user's grants that have not ended, newest first.
func (t *Tx) MCPGrants(userID string) ([]MCPGrant, error) {
	return scanMCPGrants(t.query(`SELECT `+mcpCols+` FROM mcp_grants
		WHERE user_id = $1 AND coalesce(refresh_expires, access_expires) > now() ORDER BY created_at DESC`, userID))
}

// DeleteMCPGrant revokes a grant.
func (t *Tx) DeleteMCPGrant(id string) error {
	res, err := t.exec(`DELETE FROM mcp_grants WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// MCPGrantByAccess finds the grant of a live access token (system scope).
func (t *Tx) MCPGrantByAccess(hash []byte) (*MCPGrant, error) {
	return oneGrant(scanMCPGrants(t.query(`SELECT `+mcpCols+` FROM mcp_grants WHERE access_hash = $1 AND access_expires > now()`, hash)))
}

// MCPGrantByRefresh finds the grant of a live refresh token (system scope).
func (t *Tx) MCPGrantByRefresh(hash []byte) (*MCPGrant, error) {
	return oneGrant(scanMCPGrants(t.query(`SELECT `+mcpCols+` FROM mcp_grants WHERE refresh_hash = $1 AND refresh_expires > now()`, hash)))
}

// RevokeReusedRefresh deletes the grant whose previous refresh token this
// is: an old refresh token used again was probably stolen. It reports
// whether there was one.
func (t *Tx) RevokeReusedRefresh(hash []byte) (*MCPGrant, error) {
	return oneGrant(scanMCPGrants(t.query(`DELETE FROM mcp_grants WHERE prev_refresh_hash = $1 RETURNING `+mcpCols, hash)))
}

// RotateMCPGrant gives a grant new tokens, keeping the old refresh token's
// hash to detect its reuse.
func (t *Tx) RotateMCPGrant(id string, access []byte, accessExp time.Time, refresh []byte, refreshExp time.Time) error {
	_, err := t.exec(`UPDATE mcp_grants SET prev_refresh_hash = refresh_hash, access_hash = $2, access_expires = $3,
		refresh_hash = $4, refresh_expires = $5 WHERE id = $1`, id, access, accessExp, refresh, refreshExp)
	return err
}

// TouchMCPGrant records a use, at most once a minute.
func (t *Tx) TouchMCPGrant(id, ip string) error {
	_, err := t.exec(`UPDATE mcp_grants SET last_used_at = now(), last_ip = $2
		WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < now() - interval '1 minute' OR last_ip <> $2)`, id, ip)
	return err
}

// RevokeMCPToken deletes the grant an access or refresh token belongs to
// (OAuth token revocation, RFC 7009). It returns the grant, if any.
func (t *Tx) RevokeMCPToken(hash []byte) (*MCPGrant, error) {
	return oneGrant(scanMCPGrants(t.query(`DELETE FROM mcp_grants WHERE access_hash = $1 OR refresh_hash = $1 RETURNING `+mcpCols, hash)))
}

// PurgeMCPGrants deletes grants that ended more than a week ago.
func (t *Tx) PurgeMCPGrants() error {
	_, err := t.exec(`DELETE FROM mcp_grants WHERE coalesce(refresh_expires, access_expires) < now() - interval '7 days'`)
	return err
}
