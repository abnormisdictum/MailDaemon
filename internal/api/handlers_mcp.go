package api

import (
	"net/http"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/store"
)

// The Account page's "AI clients (MCP)" card: the MCP address, the
// connected clients and personal access tokens, which a user can create
// and revoke.

// mcpStatus describes the MCP server for the signed-in user.
func (s *Server) mcpStatus(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	base, err := s.publicBase(r)
	if err != nil {
		return err
	}
	var reason string
	grants := []store.MCPGrant{}
	if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
		reason, err = s.mcpAvailable(tx, p.User.TenantID)
		return err
	}); err != nil {
		return err
	}
	if p.User.TenantID != "" {
		if err := s.withMail(r, func(tx *store.Tx) (err error) {
			grants, err = tx.MCPGrants(p.User.ID)
			return err
		}); err != nil {
			return err
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"available": reason == "", "reason": reason, "url": base + mcpPath, "grants": grants})
	return nil
}

func (s *Server) createMCPToken(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var req struct {
		Name string `json:"name"`
		Days int    `json:"days"`
	}
	if err := decode(w, r, &req); err != nil {
		return err
	}
	name, err := clean("name", "Name", req.Name, 1, 100)
	if err != nil {
		return err
	}
	if req.Days < 1 || req.Days > 365 {
		return badRequest("days", "A token can last 1 to 365 days.")
	}
	var reason string
	if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
		reason, err = s.mcpAvailable(tx, p.User.TenantID)
		return err
	}); err != nil {
		return err
	}
	if reason != "" {
		return forbidden(reason)
	}
	token, hash, err := newPrefixedToken(tokenPrefixToken)
	if err != nil {
		return err
	}
	g := store.MCPGrant{TenantID: p.User.TenantID, UserID: p.User.ID, Kind: "token", Name: name,
		AccessHash: hash, AccessExpires: time.Now().Add(time.Duration(req.Days) * 24 * time.Hour)}
	if err := s.withMail(r, func(tx *store.Tx) error { return tx.CreateMCPGrant(&g) }); err != nil {
		return err
	}
	g.Expires = g.AccessExpires
	if err := s.auditUser(r, "mcp.token_created", name); err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, map[string]any{"token": token, "grant": g})
	return nil
}

func (s *Server) deleteMCPGrant(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	var g []store.MCPGrant
	if err := s.withMail(r, func(tx *store.Tx) (err error) {
		if g, err = tx.MCPGrants(current(r).User.ID); err != nil {
			return err
		}
		return tx.DeleteMCPGrant(id)
	}); err != nil {
		return err
	}
	name := id
	for _, x := range g {
		if x.ID == id {
			name = x.Name
		}
	}
	if err := s.auditUser(r, "mcp.grant_revoked", name); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
