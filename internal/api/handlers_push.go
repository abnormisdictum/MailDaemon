package api

// Phone notifications through UnifiedPush: the phone app registers the
// endpoint its distributor (such as ntfy) gave it, with its Web Push keys.
// Organizations choose which gateways may be used.

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/push"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

type pushDeviceRequest struct {
	Name          string `json:"name"`
	Endpoint      string `json:"endpoint"`
	P256dh        string `json:"p256dh"`
	Auth          string `json:"auth"`
	OnlyImportant bool   `json:"only_important"`
}

// pushConfig reads the organization's push settings.
func (s *Server) pushConfig(r *http.Request) (push.Config, error) {
	var cfg push.Config
	err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
		cfg, err = s.push.Config(tx, current(r).User.TenantID)
		return err
	})
	return cfg, err
}

// pushStatus tells the app whether notifications are available, which
// gateways it may use, the key to register with, and the user's phones.
func (s *Server) pushStatus(w http.ResponseWriter, r *http.Request) error {
	cfg, err := s.pushConfig(r)
	if err != nil {
		return err
	}
	gateways := []string{}
	for _, g := range cfg.Gateways {
		gateways = append(gateways, strings.TrimSuffix(g.String(), "/"))
	}
	out := map[string]any{"available": cfg.Enabled && len(gateways) > 0, "gateways": gateways, "topics": cfg.TopicSummary()}
	switch {
	case !cfg.Enabled:
		out["reason"] = "Your organization does not send phone notifications. An administrator can turn them on under Settings."
	case len(gateways) == 0:
		out["reason"] = "Your organization has not chosen a push gateway yet. An administrator can set one under Settings."
	}
	v, err := s.push.VAPID(r.Context())
	if err != nil {
		return err
	}
	out["vapid_public_key"] = v.PublicKey()
	var devices []store.PushDevice
	if err := s.withMail(r, func(tx *store.Tx) (err error) {
		devices, err = tx.PushDevices(current(r).User.ID)
		return err
	}); err != nil {
		return err
	}
	out["devices"] = devices
	writeJSON(w, http.StatusOK, out)
	return nil
}

// checkDevice validates a registration.
func (s *Server) checkDevice(r *http.Request, req *pushDeviceRequest) error {
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		req.Name = "Android phone"
	}
	if r := []rune(req.Name); len(r) > 100 {
		req.Name = string(r[:100])
	}
	req.Endpoint = strings.TrimSpace(req.Endpoint)
	if len(req.Endpoint) > 2048 {
		return badRequest("endpoint", "The push endpoint is too long.")
	}
	cfg, err := s.pushConfig(r)
	if err != nil {
		return err
	}
	if err := cfg.Allows(req.Endpoint); err != nil {
		return badRequest("endpoint", err.Error())
	}
	if _, err := push.ParseKeys(req.P256dh, req.Auth); err != nil {
		return badRequest("p256dh", "The phone's encryption keys are invalid: "+err.Error()+".")
	}
	return nil
}

func (s *Server) savePushDevice(w http.ResponseWriter, r *http.Request) error {
	var req pushDeviceRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	if err := s.checkDevice(r, &req); err != nil {
		return err
	}
	p := current(r)
	d := store.PushDevice{ID: r.PathValue("id"), TenantID: p.User.TenantID, UserID: p.User.ID, Name: req.Name,
		Endpoint: req.Endpoint, P256dh: req.P256dh, Auth: req.Auth, OnlyImportant: req.OnlyImportant}
	status := http.StatusCreated
	if d.ID != "" {
		status = http.StatusOK
	}
	var old *store.PushDevice
	if err := s.withMail(r, func(tx *store.Tx) error {
		if d.ID != "" {
			if prev, err := tx.PushDevice(d.ID); err == nil && prev.Endpoint != d.Endpoint {
				old = prev
			}
		}
		return tx.SavePushDevice(&d)
	}); err != nil {
		return err
	}
	// Create the phone's topic on the gateway, if MailDaemon can.
	cfg, err := s.pushConfig(r)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if old != nil && old.TopicStatus == push.TopicReserved {
		cfg.Unprovision(ctx, old.Endpoint)
	}
	d.TopicStatus, d.TopicNote = cfg.Provision(ctx, d.Endpoint)
	if err := s.withMail(r, func(tx *store.Tx) error { return tx.SetPushTopic(d.ID, d.TopicStatus, d.TopicNote) }); err != nil {
		return err
	}
	if status == http.StatusCreated {
		if err := s.auditUser(r, "push.device_added", d.Name+" ("+gatewayOf(d.Endpoint)+")"); err != nil {
			return err
		}
	}
	writeJSON(w, status, d)
	return nil
}

func (s *Server) deletePushDevice(w http.ResponseWriter, r *http.Request) error {
	var gone *store.PushDevice
	if err := s.withMail(r, func(tx *store.Tx) (err error) {
		if gone, err = tx.PushDevice(r.PathValue("id")); err != nil {
			return err
		}
		return tx.DeletePushDevice(gone.ID)
	}); err != nil {
		return err
	}
	name := gone.Name
	if gone.TopicStatus == push.TopicReserved {
		if cfg, err := s.pushConfig(r); err == nil {
			ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
			cfg.Unprovision(ctx, gone.Endpoint)
			cancel()
		}
	}
	if err := s.auditUser(r, "push.device_removed", name); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) testPushDevice(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	key := "pushtest:" + p.User.ID
	if !s.limiter.Allow(key) {
		return &problem{Status: http.StatusTooManyRequests, Title: "Too many tests", Detail: "Wait a few minutes before testing again."}
	}
	s.limiter.Fail(key)
	var d *store.PushDevice
	if err := s.withMail(r, func(tx *store.Tx) (err error) {
		d, err = tx.PushDevice(r.PathValue("id"))
		return err
	}); err != nil {
		return err
	}
	if err := s.push.Test(r.Context(), p.User.TenantID, *d); err != nil {
		return &problem{Status: http.StatusBadGateway, Title: "Notification not sent", Detail: err.Error()}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

// auditUser logs a user's own action in their organization's activity log
// (which user scope cannot write).
func (s *Server) auditUser(r *http.Request, action, detail string) error {
	p := current(r)
	return s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
		return s.audit(tx, r, p.User, p.User.TenantID, action, detail)
	})
}

// gatewayOf names an endpoint's gateway without its secret topic.
func gatewayOf(endpoint string) string {
	if u, err := url.Parse(endpoint); err == nil {
		return u.Scheme + "://" + u.Host
	}
	return "?"
}
