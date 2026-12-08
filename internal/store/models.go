package store

import (
	"database/sql"
	"encoding/json"
	"time"
)

// Roles.
const (
	RolePlatformAdmin = "platform_admin"
	RoleTenantAdmin   = "tenant_admin"
	RoleUser          = "user"
)

// Tenant is an organization with its own users and settings.
type Tenant struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Disabled  bool      `json:"disabled"`
	CreatedAt time.Time `json:"created_at"`
	Users     int       `json:"users"`
}

// User is a person who can sign in.
type User struct {
	ID                 string    `json:"id"`
	TenantID           string    `json:"tenant_id,omitempty"`
	TenantName         string    `json:"tenant_name,omitempty"`
	Email              string    `json:"email"`
	Name               string    `json:"name"`
	Role               string    `json:"role"`
	Disabled           bool      `json:"disabled"`
	MustChangePassword bool      `json:"must_change_password"`
	CreatedAt          time.Time `json:"created_at"`

	PasswordHash   string `json:"-"`
	TenantDisabled bool   `json:"-"`

	TOTPEnabled       bool     `json:"totp_enabled"`
	Passkeys          int      `json:"passkeys"`
	RecoveryCodesLeft int      `json:"recovery_codes_left"`
	TOTPSecret        string   `json:"-"` // sealed
	TOTPLastStep      int64    `json:"-"`
	RecoveryCodes     []string `json:"-"`                         // SHA-256 hashes
	PlatformMember    bool     `json:"platform_member,omitempty"` // a platform administrator who joined this organization
}

// HasMFA reports whether the user has a second factor.
func (u *User) HasMFA() bool { return u.TOTPEnabled || u.Passkeys > 0 }

// Session is a signed-in browser.
type Session struct {
	ID         string    `json:"id"`
	UserID     string    `json:"-"`
	TenantID   string    `json:"-"`
	Context    string    `json:"-"`   // organization a platform administrator works in
	SSO        bool      `json:"sso"` // signed in through the organization's identity provider
	IP         string    `json:"ip"`
	UserAgent  string    `json:"user_agent"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// AuditEntry records who did what.
type AuditEntry struct {
	ID         int64     `json:"id"`
	TenantID   string    `json:"-"`
	TenantName string    `json:"tenant_name,omitempty"`
	ActorID    string    `json:"-"`
	ActorEmail string    `json:"actor_email"`
	Action     string    `json:"action"`
	Detail     string    `json:"detail"`
	IP         string    `json:"ip"`
	At         time.Time `json:"at"`
}

// Setting is one stored value.
type Setting struct {
	Key   string
	Value json.RawMessage
}

// nullable converts "" to SQL NULL.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func str(ns sql.NullString) string { return ns.String }
