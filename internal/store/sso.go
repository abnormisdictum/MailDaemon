package store

import "encoding/json"

// Single sign-on (OIDC).

// UserByOIDC finds the user of a tenant linked to an identity provider
// account.
func (t *Tx) UserByOIDC(tenantID, issuer, subject string) (*User, error) {
	return scanUser(t.queryRow(`SELECT `+userCols+userFrom+`WHERE u.tenant_id = $1 AND u.oidc_issuer = $2 AND u.oidc_subject = $3`,
		tenantID, issuer, subject))
}

// LinkOIDC links a user to an identity provider account. A user already
// linked to another account at the same provider is not relinked: that
// returns ErrNotFound.
func (t *Tx) LinkOIDC(userID, issuer, subject string) error {
	return mapErr(mustAffect(t.exec(`UPDATE users SET oidc_issuer = $2, oidc_subject = $3, updated_at = now()
		WHERE id = $1 AND (oidc_subject IS NULL OR oidc_issuer <> $2 OR oidc_subject = $3)`,
		userID, issuer, subject)))
}

// SettingByTenant returns one setting's value for every tenant that has it.
func (t *Tx) SettingByTenant(key string) (map[string]json.RawMessage, error) {
	rows, err := t.query(`SELECT tenant_id, value FROM settings WHERE key = $1 AND tenant_id IS NOT NULL`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]json.RawMessage{}
	for rows.Next() {
		var id string
		var v []byte
		if err := rows.Scan(&id, &v); err != nil {
			return nil, err
		}
		out[id] = v
	}
	return out, rows.Err()
}
