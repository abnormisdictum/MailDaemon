package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/ai"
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
	JoinAs        string `json:"join_as"` // "", "tenant_admin" or "user": add the signed-in platform admin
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
	if req.JoinAs != "" {
		if _, err := cleanTenantRole(req.JoinAs); err != nil {
			return badRequest("join_as", "Choose how to join: Member or Administrator.")
		}
	}
	// The first administrator is optional when the platform admin joins as one.
	withAdmin := req.JoinAs != store.RoleTenantAdmin || strings.TrimSpace(req.AdminEmail) != ""
	var adminName, email, hash string
	if withAdmin {
		if adminName, err = clean("admin_name", "Administrator name", req.AdminName, 1, 100); err != nil {
			return err
		}
		if email, err = cleanEmail("admin_email", req.AdminEmail); err != nil {
			return err
		}
		if hash, err = s.newPasswordHash(r.Context(), "admin_password", req.AdminPassword); err != nil {
			return err
		}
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
		if req.JoinAs != "" {
			if err := tx.SetAdminMembership(p.Real.ID, t.ID, req.JoinAs); err != nil {
				return err
			}
			t.Users++
			if err := s.audit(tx, r, p.Real, t.ID, "membership.joined", p.Real.Email+" as "+req.JoinAs); err != nil {
				return err
			}
		}
		if !withAdmin {
			return s.audit(tx, r, p.Real, "", "tenant.created", name)
		}
		u := store.User{TenantID: t.ID, Email: email, Name: adminName, Role: store.RoleTenantAdmin,
			PasswordHash: hash, MustChangePassword: true}
		if err := tx.CreateUser(&u); err != nil {
			if errors.Is(err, store.ErrConflict) {
				return conflict("admin_email", "A user with this email address already exists.")
			}
			return err
		}
		t.Users++
		if err := s.audit(tx, r, p.Real, "", "tenant.created", name+" with administrator "+email); err != nil {
			return err
		}
		return s.audit(tx, r, p.Real, t.ID, "user.created", email+" as tenant_admin")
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
	defer s.forgetTrustedProxies()
	return s.putSettings(w, r, store.SystemScope(), settings.Platform, "")
}

func (s *Server) platformAudit(w http.ResponseWriter, r *http.Request) error {
	return s.writeAudit(w, r, store.SystemScope(), "")
}

type testLocalAIRequest struct {
	URL            string  `json:"url"`
	APIKey         *string `json:"api_key"` // nil: use the stored key
	EmbeddingModel string  `json:"embedding_model"`
	EmbeddingDims  int     `json:"embedding_dimensions"`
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

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	models, err := ai.Client{BaseURL: u.String(), APIKey: key, HTTP: &http.Client{Timeout: 10 * time.Second}}.Models(ctx)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "detail": err.Error(), "models": []string{}})
		return nil
	}
	detail := fmt.Sprintf("Connected. The server offers %d model(s).", len(models))
	if len(models) == 0 {
		detail = "Connected, but the server offers no models. Install a model in LocalAI first."
	}
	resp := map[string]any{"ok": len(models) > 0, "detail": detail, "models": models}
	if req.EmbeddingModel != "" {
		ectx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		_, err := ai.Client{BaseURL: u.String(), APIKey: key}.Embed(ectx, req.EmbeddingModel, req.EmbeddingDims, []string{"MailDaemon embedding test"})
		var dimErr *ai.DimensionError
		switch {
		case !s.embed.Available():
			resp["embedding_ok"], resp["embedding_detail"] = false, "The database has no pgvector extension, so semantic search is off. Run the database with the pgvector/pgvector image."
		case err == nil:
			resp["embedding_ok"], resp["embedding_detail"] = true, fmt.Sprintf("The embedding model works and returns %d dimensions.", req.EmbeddingDims)
		case errors.As(err, &dimErr):
			resp["embedding_ok"], resp["embedding_detail"], resp["embedding_dims"] = false, err.Error(), dimErr.Got
		default:
			resp["embedding_ok"], resp["embedding_detail"] = false, "Embedding test failed: "+err.Error()
		}
	}
	writeJSON(w, http.StatusOK, resp)
	return nil
}
