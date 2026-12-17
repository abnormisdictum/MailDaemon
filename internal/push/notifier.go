package push

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/activity"
	"github.com/abnormisdictum/maildaemon/internal/netpolicy"
	"github.com/abnormisdictum/maildaemon/internal/seal"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// Payload is the JSON a phone receives (decrypted).
type Payload struct {
	V        int              `json:"v"`
	Type     string           `json:"type"` // "mail" or "test"
	Count    int              `json:"count,omitempty"`
	Messages []PayloadMessage `json:"messages,omitempty"`
	Text     string           `json:"text,omitempty"`
}

// PayloadMessage is one new message in a notification.
type PayloadMessage struct {
	ID        string `json:"id"`
	Account   string `json:"account"`
	From      string `json:"from"`
	Subject   string `json:"subject"`
	Important bool   `json:"important,omitempty"`
}

// Notifier sends notifications to users' phones.
type Notifier struct {
	Store    *store.Store
	Settings *settings.Service
	Sealer   *seal.Sealer
	Log      *slog.Logger
	// AllowLoopback lets tests use gateways on 127.0.0.1.
	AllowLoopback bool
	// Activity, if set, gets the failures, for admins to see.
	Activity *activity.Board

	sem   chan struct{}
	mu    sync.Mutex
	vapid *VAPID
}

// New returns a notifier that sends for at most 8 users at once.
func New(log *slog.Logger, st *store.Store, set *settings.Service, sealer *seal.Sealer) *Notifier {
	return &Notifier{Store: st, Settings: set, Sealer: sealer, Log: log, sem: make(chan struct{}, 8)}
}

// ---- the instance's VAPID key ----

// VAPID returns this instance's key, made the first time it is needed and
// kept sealed in the database.
func (n *Notifier) VAPID(ctx context.Context) (*VAPID, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.vapid != nil {
		return n.vapid, nil
	}
	var sealed string
	err := n.Store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
		sealed, err = tx.InstanceKey("vapid", func() (string, error) {
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil {
				return "", err
			}
			der, err := x509.MarshalECPrivateKey(key)
			if err != nil {
				return "", err
			}
			return n.Sealer.Seal(base64.StdEncoding.EncodeToString(der), "instance:vapid")
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	plain, err := n.Sealer.Open(sealed, "instance:vapid")
	if err != nil {
		return nil, fmt.Errorf("open VAPID key: %w", err)
	}
	der, err := base64.StdEncoding.DecodeString(plain)
	if err != nil {
		return nil, err
	}
	key, err := x509.ParseECPrivateKey(der)
	if err != nil {
		return nil, err
	}
	if n.vapid, err = NewVAPID(key); err != nil {
		return nil, err
	}
	return n.vapid, nil
}

// ---- an organization's settings ----

// Config is an organization's push settings and the platform's policy.
type Config struct {
	Enabled  bool
	Gateways []*url.URL
	Policy   netpolicy.Policy
	Subject  string // the VAPID contact: the instance's public address
	// NtfyToken is an ntfy user's access token: with it, phones' topics are
	// reserved on the gateway and published to with it (see ntfy.go).
	NtfyToken string
}

// Config reads the settings; it needs system scope.
func (n *Notifier) Config(tx *store.Tx, tenantID string) (Config, error) {
	var c Config
	var err error
	if c.Enabled, err = n.Settings.Bool(tx, settings.Tenant, tenantID, "push.enabled"); err != nil {
		return c, err
	}
	raw, err := n.Settings.Str(tx, settings.Tenant, tenantID, "push.gateways")
	if err != nil {
		return c, err
	}
	c.Gateways, _ = settings.ParseGateways(raw)
	if c.Policy.AllowPrivate, err = n.Settings.Bool(tx, settings.Platform, "", "push.allow_private"); err != nil {
		return c, err
	}
	c.Policy.AllowLoopback = n.AllowLoopback
	if c.NtfyToken, err = n.Settings.Secret(tx, settings.Tenant, tenantID, "push.ntfy_token"); err != nil {
		return c, err
	}
	c.Subject, err = n.Settings.Str(tx, settings.Platform, "", "instance.public_url")
	return c, err
}

// Allows checks an endpoint against the gateways; the error is for users.
func (c Config) Allows(endpoint string) error {
	if !c.Enabled {
		return errors.New("Your organization does not send phone notifications.")
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return errors.New("The push endpoint is not a valid URL.")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (c.Policy.AllowPrivate || c.Policy.AllowLoopback)) {
		return errors.New("The push endpoint must use https://.")
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	for _, g := range c.Gateways {
		if u.Scheme == g.Scheme && strings.EqualFold(u.Host, g.Host) && strings.HasPrefix(path, g.EscapedPath()) {
			return nil
		}
	}
	return fmt.Errorf("Your organization does not allow the push gateway %s. Use one of: %s.", u.Scheme+"://"+u.Host, c.gatewayList())
}

func (c Config) gatewayList() string {
	if len(c.Gateways) == 0 {
		return "(none set)"
	}
	list := make([]string, len(c.Gateways))
	for i, g := range c.Gateways {
		list[i] = strings.TrimSuffix(g.String(), "/")
	}
	return strings.Join(list, ", ")
}

// ---- sending ----

// ErrGone means the gateway no longer knows the endpoint: the phone
// unregistered or the app was removed. The device is then deleted.
var ErrGone = errors.New("the push gateway no longer knows this phone")

// NewMail notifies a user's phones about new messages, in the background.
// It is called after rules ran, so mail they moved or deleted is left out.
func (n *Notifier) NewMail(tenantID, userID string, ids []string) {
	if len(ids) == 0 {
		return
	}
	go func() {
		n.sem <- struct{}{}
		defer func() { <-n.sem }()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := n.newMail(ctx, tenantID, userID, ids); err != nil {
			n.Log.Warn("push notification failed", "user", userID, "err", err)
			n.Activity.Fail(tenantID, "Phone notifications", err.Error())
		}
	}()
}

func (n *Notifier) newMail(ctx context.Context, tenantID, userID string, ids []string) error {
	var cfg Config
	var devices []store.PushDevice
	var msgs []store.PushMessage
	err := n.Store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
		var err error
		if cfg, err = n.Config(tx, tenantID); err != nil || !cfg.Enabled {
			return err
		}
		u, err := tx.UserByID(userID)
		if err != nil || u.Disabled || u.TenantDisabled {
			return err
		}
		if devices, err = tx.PushDevices(userID); err != nil || len(devices) == 0 {
			return err
		}
		msgs, err = tx.NewInboxMail(userID, ids)
		return err
	})
	if err != nil || !cfg.Enabled || len(devices) == 0 || len(msgs) == 0 {
		return err
	}
	for _, d := range devices {
		list := msgs
		if d.OnlyImportant {
			list = nil
			for _, m := range msgs {
				if m.Important {
					list = append(list, m)
				}
			}
		}
		if len(list) == 0 {
			continue
		}
		urgency := "normal"
		for _, m := range list {
			if m.Important {
				urgency = "high"
			}
		}
		n.deliver(ctx, cfg, d, mailPayload(list), urgency)
	}
	return nil
}

// Test sends a test notification to one of the user's phones.
func (n *Notifier) Test(ctx context.Context, tenantID string, d store.PushDevice) error {
	var cfg Config
	if err := n.Store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
		cfg, err = n.Config(tx, tenantID)
		return err
	}); err != nil {
		return err
	}
	body, _ := json.Marshal(Payload{V: 1, Type: "test", Text: "Notifications from MailDaemon work on this phone."})
	return n.deliver(ctx, cfg, d, body, "normal")
}

// deliver sends one message and records the outcome on the device.
func (n *Notifier) deliver(ctx context.Context, cfg Config, d store.PushDevice, payload []byte, urgency string) error {
	err := n.send(ctx, cfg, d, payload, urgency)
	problem := ""
	if err != nil {
		problem = err.Error()
	}
	_ = n.Store.Tx(context.WithoutCancel(ctx), store.SystemScope(), func(tx *store.Tx) error {
		if errors.Is(err, ErrGone) {
			n.Log.Info("push endpoint gone; phone removed", "device", d.ID, "user", d.UserID)
			if d.TopicStatus == TopicReserved {
				cfg.Unprovision(context.WithoutCancel(ctx), d.Endpoint)
			}
			return tx.DeletePushDevice(d.ID)
		}
		return tx.PushResult(d.ID, problem)
	})
	return err
}

func (n *Notifier) send(ctx context.Context, cfg Config, d store.PushDevice, payload []byte, urgency string) error {
	// The settings may have changed since the phone registered.
	if err := cfg.Allows(d.Endpoint); err != nil {
		return err
	}
	keys, err := ParseKeys(d.P256dh, d.Auth)
	if err != nil {
		return err
	}
	body, err := Encrypt(keys, payload, nil, nil)
	if err != nil {
		return err
	}
	v, err := n.VAPID(ctx)
	if err != nil {
		return err
	}
	auth, err := v.Authorization(d.Endpoint, cfg.Subject, time.Now())
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.withToken(d.Endpoint, d.TopicStatus), strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("TTL", "86400")
	req.Header.Set("Urgency", urgency)
	req.Header.Set("Authorization", auth)
	hc := &http.Client{Timeout: 15 * time.Second, Transport: cfg.Policy.Transport(),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach the push gateway: %v", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return ErrGone
	default:
		return fmt.Errorf("the push gateway answered %s", resp.Status)
	}
}

// mailPayload describes up to five new messages, newest first, cut to fit
// one push message.
func mailPayload(msgs []store.PushMessage) []byte {
	cut := func(s string, n int) string {
		if r := []rune(strings.TrimSpace(s)); len(r) > n {
			return string(r[:n-1]) + "…"
		}
		return strings.TrimSpace(s)
	}
	p := Payload{V: 1, Type: "mail", Count: len(msgs)}
	for i, m := range msgs {
		if i == 5 {
			break
		}
		from := m.FromName
		if from == "" {
			from = m.FromAddr
		}
		p.Messages = append(p.Messages, PayloadMessage{ID: m.ID, Account: cut(m.Account, 60), From: cut(from, 80),
			Subject: cut(m.Subject, 150), Important: m.Important})
	}
	for {
		body, _ := json.Marshal(p)
		if len(body) <= MaxPayload || len(p.Messages) == 0 {
			return body
		}
		p.Messages = p.Messages[:len(p.Messages)-1]
	}
}
