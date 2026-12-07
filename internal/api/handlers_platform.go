package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// Platform admin endpoints. They run in system scope.

func (s *Server) listTenants(w http.ResponseWriter, r *http.Request) error {
	var list []store.Tenant
	if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
		list, err = tx.ListTenants()
		return err
	}); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, list)
	return nil
}

type createTenantRequest struct {
	Name          string `json:"name"`
	AdminName     string `json:"admin_name"`
	AdminEmail    string `json:"admin_email"`
	AdminPassword string `json:"admin_password"`
}

// createTenant creates an organization together with its first administrator.
func (s *Server) createTenant(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var req createTenantRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	name, err := clean("name", "Organization name", req.Name, 1, 100)
	if err != nil {
		return err
	}
	adminName, err := clean("admin_name", "Administrator name", req.AdminName, 1, 100)
	if err != nil {
		return err
	}
	email, err := cleanEmail("admin_email", req.AdminEmail)
	if err != nil {
		return err
	}
	hash, err := s.newPasswordHash(r.Context(), "admin_password", req.AdminPassword)
	if err != nil {
		return err
	}
	var t *store.Tenant
	err = s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
		var err error
		if t, err = tx.CreateTenant(name); err != nil {
			if errors.Is(err, store.ErrConflict) {
				return conflict("name", "An organization with this name already exists.")
			}
			return err
		}
		u := store.User{TenantID: t.ID, Email: email, Name: adminName, Role: store.RoleTenantAdmin,
			PasswordHash: hash, MustChangePassword: true}
		if err := tx.CreateUser(&u); err != nil {
			if errors.Is(err, store.ErrConflict) {
				return conflict("admin_email", "A user with this email address already exists.")
			}
			return err
		}
		t.Users = 1
		if err := s.audit(tx, r, p.User, "", "tenant.created", name+" with administrator "+email); err != nil {
			return err
		}
		return s.audit(tx, r, p.User, t.ID, "user.created", email+" as tenant_admin")
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, t)
	return nil
}

type updateTenantRequest struct {
	Name     string `json:"name"`
	Disabled bool   `json:"disabled"`
}

func (s *Server) updateTenant(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	id := r.PathValue("id")
	var req updateTenantRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	name, err := clean("name", "Organization name", req.Name, 1, 100)
	if err != nil {
		return err
	}
	var t *store.Tenant
	err = s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
		if err := tx.UpdateTenant(id, name, req.Disabled); err != nil {
			return err
		}
		state := "enabled"
		if req.Disabled {
			state = "disabled"
		}
		if err := s.audit(tx, r, p.User, "", "tenant.updated", name+" ("+state+")"); err != nil {
			return err
		}
		t, err = tx.TenantByID(id)
		return err
	})
	switch {
	case errors.Is(err, store.ErrConflict):
		return conflict("name", "An organization with this name already exists.")
	case errors.Is(err, store.ErrNotFound) || isBadUUID(err):
		return notFound()
	case err != nil:
		return err
	}
	writeJSON(w, http.StatusOK, t)
	return nil
}

func (s *Server) deleteTenant(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	id := r.PathValue("id")
	err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
		t, err := tx.TenantByID(id)
		if err != nil {
			return err
		}
		if err := tx.DeleteTenant(id); err != nil {
			return err
		}
		return s.audit(tx, r, p.User, "", "tenant.deleted", t.Name+" and all of its data")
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

func (s *Server) platformSettings(w http.ResponseWriter, r *http.Request) error {
	return s.writeSettings(w, r, store.SystemScope(), settings.Platform, "")
}

func (s *Server) putPlatformSettings(w http.ResponseWriter, r *http.Request) error {
	return s.putSettings(w, r, store.SystemScope(), settings.Platform, "")
}

func (s *Server) platformAudit(w http.ResponseWriter, r *http.Request) error {
	return s.writeAudit(w, r, store.SystemScope(), "")
}

type testLocalAIRequest struct {
	URL    string  `json:"url"`
	APIKey *string `json:"api_key"` // nil: use the stored key
}

// testLocalAI checks that a LocalAI server answers GET /v1/models, using the
// values in the form (before they are saved).
func (s *Server) testLocalAI(w http.ResponseWriter, r *http.Request) error {
	var req testLocalAIRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(req.URL), "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return badRequest("ai.localai_url", "Enter a full http:// or https:// URL first.")
	}
	key := ""
	if req.APIKey != nil {
		key = *req.APIKey
	} else if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
		key, err = s.settings.Secret(tx, settings.Platform, "", "ai.localai_api_key")
		return err
	}); err != nil {
		return err
	}

	ok, detail := probeLocalAI(r.Context(), u.String()+"/v1/models", key)
	writeJSON(w, http.StatusOK, map[string]any{"ok": ok, "detail": detail})
	return nil
}

func probeLocalAI(ctx context.Context, endpoint, key string) (bool, string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false, "The URL is not valid."
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return false, "Could not connect: " + err.Error()
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return false, "The server rejected the API key (HTTP " + fmt.Sprint(resp.StatusCode) + ")."
	case resp.StatusCode != http.StatusOK:
		return false, "Unexpected response: HTTP " + fmt.Sprint(resp.StatusCode) + ". Is this a LocalAI server?"
	}
	var body struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return false, "The server answered, but not with a LocalAI model list."
	}
	return true, fmt.Sprintf("Connected. The server reports %d model(s).", len(body.Data))
}
