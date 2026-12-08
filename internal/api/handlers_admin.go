package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// Organization admin endpoints. Every query runs in the admin's tenant scope,
// so row-level security confines them to their own organization.

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var users []store.User
	if err := s.store.Tx(r.Context(), p.scope(), func(tx *store.Tx) (err error) {
		users, err = tx.ListUsers(p.User.TenantID)
		return err
	}); err != nil {
		return err
	}
	// Platform administrators who joined are listed too, read-only: only
	// they can change or end their membership.
	var members []store.User
	if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
		members, err = tx.PlatformMembers(p.User.TenantID)
		return err
	}); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, append(users, members...))
	return nil
}

func cleanTenantRole(role string) (string, error) {
	if role != store.RoleTenantAdmin && role != store.RoleUser {
		return "", badRequest("role", "Choose a role: Member or Administrator.")
	}
	return role, nil
}

type createUserRequest struct {
	Email    string `json:"email"`
	Name     string `json:"name"`
	Role     string `json:"role"`
	Password string `json:"password"`
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var req createUserRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	email, err := cleanEmail("email", req.Email)
	if err != nil {
		return err
	}
	name, err := clean("name", "Name", req.Name, 1, 100)
	if err != nil {
		return err
	}
	role, err := cleanTenantRole(req.Role)
	if err != nil {
		return err
	}
	hash, err := s.newPasswordHash(r.Context(), "password", req.Password)
	if err != nil {
		return err
	}
	u := store.User{TenantID: p.User.TenantID, Email: email, Name: name, Role: role,
		PasswordHash: hash, MustChangePassword: true}
	err = s.store.Tx(r.Context(), p.scope(), func(tx *store.Tx) error {
		if err := tx.CreateUser(&u); err != nil {
			return err
		}
		return s.audit(tx, r, p.User, p.User.TenantID, "user.created", email+" as "+role)
	})
	if errors.Is(err, store.ErrConflict) {
		return conflict("email", "A user with this email address already exists.")
	}
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, u)
	return nil
}

type updateUserRequest struct {
	Name     string `json:"name"`
	Role     string `json:"role"`
	Disabled bool   `json:"disabled"`
}

func (s *Server) updateUser(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	id := r.PathValue("id")
	var req updateUserRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	name, err := clean("name", "Name", req.Name, 1, 100)
	if err != nil {
		return err
	}
	role, err := cleanTenantRole(req.Role)
	if err != nil {
		return err
	}
	var updated *store.User
	err = s.store.Tx(r.Context(), p.scope(), func(tx *store.Tx) error {
		u, err := tx.UserByID(id)
		if err != nil {
			return err
		}
		if u.ID == p.User.ID && (role != u.Role || req.Disabled) {
			return forbidden("You cannot change your own role or disable yourself. Ask another administrator.")
		}
		if u.Role == store.RoleTenantAdmin && (role != store.RoleTenantAdmin || req.Disabled) {
			if err := requireOtherAdmin(tx, u); err != nil {
				return err
			}
		}
		if err := tx.UpdateUser(id, name, role, req.Disabled); err != nil {
			return err
		}
		if req.Disabled && !u.Disabled {
			if err := tx.DeleteUserSessions(id, ""); err != nil {
				return err
			}
		}
		detail := u.Email + ": name " + strconv.Quote(name) + ", role " + role
		if req.Disabled {
			detail += ", disabled"
		}
		if err := s.audit(tx, r, p.User, p.User.TenantID, "user.updated", detail); err != nil {
			return err
		}
		updated, err = tx.UserByID(id)
		return err
	})
	if errors.Is(err, store.ErrNotFound) || isBadUUID(err) {
		return notFound()
	}
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, updated)
	return nil
}

// requireOtherAdmin refuses changes that would leave an organization without
// an enabled administrator.
func requireOtherAdmin(tx *store.Tx, u *store.User) error {
	n, err := tx.CountActiveAdmins(u.TenantID, u.ID)
	if err != nil {
		return err
	}
	if n == 0 {
		return forbidden("This is the organization's only active administrator. Make someone else an administrator first.")
	}
	return nil
}

type resetPasswordRequest struct {
	Password string `json:"password"`
}

func (s *Server) resetPassword(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	id := r.PathValue("id")
	var req resetPasswordRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	if id == p.User.ID {
		return forbidden("Change your own password on the Account page.")
	}
	hash, err := s.newPasswordHash(r.Context(), "password", req.Password)
	if err != nil {
		return err
	}
	err = s.store.Tx(r.Context(), p.scope(), func(tx *store.Tx) error {
		u, err := tx.UserByID(id)
		if err != nil {
			return err
		}
		if err := tx.SetPassword(id, hash, true); err != nil {
			return err
		}
		if err := tx.DeleteUserSessions(id, ""); err != nil {
			return err
		}
		return s.audit(tx, r, p.User, p.User.TenantID, "user.password_reset", u.Email)
	})
	if errors.Is(err, store.ErrNotFound) || isBadUUID(err) {
		return notFound()
	}
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	id := r.PathValue("id")
	if id == p.User.ID {
		return forbidden("You cannot delete your own account. Ask another administrator.")
	}
	err := s.store.Tx(r.Context(), p.scope(), func(tx *store.Tx) error {
		u, err := tx.UserByID(id)
		if err != nil {
			return err
		}
		if u.Role == store.RoleTenantAdmin && !u.Disabled {
			if err := requireOtherAdmin(tx, u); err != nil {
				return err
			}
		}
		if err := tx.DeleteUser(id); err != nil {
			return err
		}
		return s.audit(tx, r, p.User, p.User.TenantID, "user.deleted", u.Email)
	})
	if errors.Is(err, store.ErrNotFound) || isBadUUID(err) {
		return notFound()
	}
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---- settings ----

type settingsView struct {
	Defs   []settings.Def `json:"defs"`
	Values map[string]any `json:"values"`
}

func (s *Server) writeSettings(w http.ResponseWriter, r *http.Request, scope store.Scope, sc settings.Scope, tenantID string) error {
	var v settingsView
	v.Defs = settings.Defs(sc)
	if err := s.store.Tx(r.Context(), scope, func(tx *store.Tx) (err error) {
		v.Values, err = s.settings.Values(tx, sc, tenantID)
		return err
	}); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, v)
	return nil
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request, scope store.Scope, sc settings.Scope, tenantID string) error {
	p := current(r)
	var changes map[string]json.RawMessage
	if err := decode(w, r, &changes); err != nil {
		return err
	}
	if raw, ok := changes["oidc.domains"]; ok && sc == settings.Tenant {
		if err := s.checkDomainsFree(r, tenantID, raw); err != nil {
			return err
		}
	}
	defer s.oidcCache.Forget() // a provider's settings may have changed
	err := s.store.Tx(r.Context(), scope, func(tx *store.Tx) error {
		keys, err := s.settings.Apply(tx, sc, tenantID, changes, p.User.ID)
		if err != nil {
			return err
		}
		if len(keys) == 0 {
			return nil
		}
		detail := ""
		for i, k := range keys {
			if i > 0 {
				detail += ", "
			}
			detail += k
		}
		return s.audit(tx, r, p.User, tenantID, "settings.updated", detail)
	})
	var fe *settings.FieldError
	if errors.As(err, &fe) {
		return badRequest(fe.Key, fe.Message)
	}
	if err != nil {
		return err
	}
	return s.writeSettings(w, r, scope, sc, tenantID)
}

func (s *Server) tenantSettings(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	return s.writeSettings(w, r, p.scope(), settings.Tenant, p.User.TenantID)
}

func (s *Server) putTenantSettings(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	return s.putSettings(w, r, p.scope(), settings.Tenant, p.User.TenantID)
}

// ---- audit ----

func (s *Server) writeAudit(w http.ResponseWriter, r *http.Request, scope store.Scope, tenantID string) error {
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	var list []store.AuditEntry
	if err := s.store.Tx(r.Context(), scope, func(tx *store.Tx) (err error) {
		list, err = tx.ListAudit(tenantID, before, 50)
		return err
	}); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, list)
	return nil
}

func (s *Server) tenantAudit(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	return s.writeAudit(w, r, p.scope(), p.User.TenantID)
}
