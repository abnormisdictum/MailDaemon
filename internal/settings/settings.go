// Package settings defines every runtime setting in one registry. The API,
// validation and admin forms are all generated from it: adding a setting
// means adding one entry to Registry.
package settings

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/abnormisdictum/maildaemon/internal/seal"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// Scope says who owns a setting.
type Scope string

const (
	Platform Scope = "platform" // edited by platform admins
	Tenant   Scope = "tenant"   // edited by each organization's admins
)

// Type is a setting's value type.
type Type string

const (
	String Type = "string"
	Int    Type = "int"
	Bool   Type = "bool"
	URL    Type = "url"
	Secret Type = "secret" // write-only, stored encrypted
	Text   Type = "text"   // multi-line string
	Choice Type = "choice" // one of Options
)

// Option is one allowed value of a Choice setting.
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Def describes one setting.
type Def struct {
	Key     string   `json:"key"`
	Scope   Scope    `json:"-"`
	Group   string   `json:"group"`
	Label   string   `json:"label"`
	Help    string   `json:"help"`
	Type    Type     `json:"type"`
	Default any      `json:"default,omitempty"`
	Min     int      `json:"min,omitempty"` // int: minimum value; string: minimum length
	Max     int      `json:"max,omitempty"` // int: maximum value; string: maximum length
	Options []Option `json:"options,omitempty"`
}

// Registry lists every setting.
var Registry = []Def{
	{Key: "instance.name", Scope: Platform, Group: "General", Label: "Instance name",
		Help: "Shown in the header, the browser tab and on the sign-in page.",
		Type: String, Default: "MailDaemon", Min: 1, Max: 60},
	{Key: "instance.public_url", Scope: Platform, Group: "General", Label: "Public address",
		Help: "The address users open MailDaemon at, for example https://mail.example.com. Passkeys are tied to this address, so set it when MailDaemon runs behind a reverse proxy. Leave empty to use the address shown in the browser. Changing the domain makes existing passkeys stop working.",
		Type: URL, Max: 2048},
	{Key: "auth.require_mfa", Scope: Platform, Group: "Security", Label: "Require two-factor authentication",
		Help: "Users who must use two-factor authentication are asked to add an authenticator app or a passkey the next time they sign in, and can do nothing else until they have. Organizations can also require it for all their users.",
		Type: Choice, Default: "off", Options: []Option{
			{"off", "Not required (users can turn it on themselves)"},
			{"admins", "Required for administrators (platform and organization)"},
			{"everyone", "Required for everyone"}}},
	{Key: "auth.session_hours", Scope: Platform, Group: "Security", Label: "Session lifetime (hours)",
		Help: "How long a sign-in lasts before the user must sign in again. Applies to new sign-ins.",
		Type: Int, Default: 12, Min: 1, Max: 720},
	{Key: "auth.min_password_length", Scope: Platform, Group: "Security", Label: "Minimum password length",
		Help: "Applies whenever a password is set or changed. Existing passwords keep working.",
		Type: Int, Default: 12, Min: 8, Max: 128},
	{Key: "mail.max_message_mb", Scope: Platform, Group: "Mail", Label: "Largest message to download (MB)",
		Help: "0 downloads every message whatever its size, for a complete backup. With a limit, larger messages are not downloaded and the account reports how many were skipped.",
		Type: Int, Default: 0, Min: 0, Max: 1000},
	{Key: "mail.allow_private_hosts", Scope: Platform, Group: "Mail", Label: "Allow mail servers on private networks",
		Help: "Lets users connect to mail servers at private addresses (10.x, 172.16-31.x, 192.168.x). Loopback and link-local addresses are always refused.",
		Type: Bool, Default: false},
	{Key: "microsoft.client_id", Scope: Platform, Group: "Microsoft sign-in", Label: "Application (client) ID",
		Help: "Lets users add Microsoft 365 and Outlook.com accounts. In the Azure portal, register an app under Microsoft Entra ID > App registrations, set Allow public client flows to Yes, and add the delegated permissions IMAP.AccessAsUser.All, POP.AccessAsUser.All, SMTP.Send and offline_access. Paste its Application (client) ID here. Leave empty to turn Microsoft sign-in off.",
		Type: String, Max: 100},
	{Key: "microsoft.tenant", Scope: Platform, Group: "Microsoft sign-in", Label: "Tenant",
		Help: "common allows work, school and personal accounts; organizations allows only work and school accounts; consumers allows only personal accounts. You can also enter one directory's ID or domain.",
		Type: String, Default: "common", Min: 1, Max: 100},
	{Key: "ai.localai_url", Scope: Platform, Group: "AI", Label: "LocalAI URL",
		Help: "Base URL of your LocalAI (or other OpenAI-compatible) server, for example http://192.168.1.20:8080. Mail text is sent to this server when users use the assistant, summaries or AI drafts.",
		Type: URL, Max: 2048},
	{Key: "ai.localai_api_key", Scope: Platform, Group: "AI", Label: "LocalAI API key",
		Help: "Only needed if your LocalAI server requires one. Stored encrypted; it cannot be viewed after saving.",
		Type: Secret, Max: 512},
	{Key: "ai.chat_model", Scope: Platform, Group: "AI", Label: "Default model",
		Help: "Used for the assistant, summaries and reply drafts. Press Test connection to list the server's models. Users can pick another model in the assistant.",
		Type: String, Max: 200},

	{Key: "ai.system_prompt", Scope: Platform, Group: "AI", Label: "System prompt",
		Help: "Instructions sent to the model with every AI request (assistant, summaries and drafts), for example \"Answer in British English. Be brief.\" Organizations can add their own instructions after these. Leave empty for none.",
		Type: Text, Max: 4000},

	{Key: "ai.allow_actions", Scope: Platform, Group: "AI permissions", Label: "AI may change mail",
		Help: "Lets the AI assistant, when a user asks, mark mail read or unread, star it, set importance and tags, and move it. The assistant always shows what it will do and asks for confirmation first.",
		Type: Bool, Default: true},
	{Key: "ai.allow_delete", Scope: Platform, Group: "AI permissions", Label: "AI may delete mail",
		Help: "Lets the AI assistant delete mail (after confirmation), including from the mail server if asked. Off by default.",
		Type: Bool, Default: false},
	{Key: "ai.allow_rules", Scope: Platform, Group: "AI permissions", Label: "AI may create rules",
		Help: "Lets the AI assistant create rules that sort incoming mail, after the user confirmed a preview.",
		Type: Bool, Default: true},
	{Key: "ai.allow_auto_tag", Scope: Platform, Group: "AI permissions", Label: "AI may tag incoming mail",
		Help: "Lets users turn on automatic tagging: the AI reads new mail and sets tags and importance. Each user turns it on in their own AI settings; it is off by default.",
		Type: Bool, Default: true},

	{Key: "ai.embedding_model", Scope: Platform, Group: "AI", Label: "Embedding model",
		Help: "Used for semantic search, so Ask AI finds messages by meaning, not only by matching words. For example all-MiniLM-L6-v2, which produces 384 dimensions. Leave empty to search by words only. Changing it re-indexes all mail in the background.",
		Type: String, Max: 200},
	{Key: "ai.embedding_dimensions", Scope: Platform, Group: "AI", Label: "Embedding dimensions",
		Help: "How many numbers (dimensions) the embedding model produces per text, such as 384, 768 or 1024. It must match the model; Test connection reports the model's actual size. Models that support shortening their output return this many. Changing it re-indexes all mail in the background.",
		Type: Int, Default: 384, Min: 16, Max: 2000},
	{Key: "ai.embedding_max_chars", Scope: Platform, Group: "AI", Label: "Text per message for embeddings (characters)",
		Help: "How much of each message (subject, sender and the start of the text) is sent to the embedding model. Small models such as all-MiniLM-L6-v2 read only about 256 tokens (roughly 1,000 characters of English, less for other languages), so longer text is wasted. If the server rejects a message as too long, MailDaemon retries it with shorter text automatically. Changing this re-indexes all mail.",
		Type: Int, Default: 1000, Min: 100, Max: 8000},

	{Key: "ai.enabled", Scope: Tenant, Group: "AI", Label: "Allow the AI assistant",
		Help: "Lets this organization's users ask questions about their mail, summarize messages and draft replies with AI. Their mail text is then sent to the platform's AI server. Off by default.",
		Type: Bool, Default: false},
	{Key: "ai.allow_actions", Scope: Tenant, Group: "AI permissions", Label: "AI may change mail",
		Help: "Lets the AI assistant, when a user asks, mark mail read or unread, star it, set importance and tags, and move it. The assistant always shows what it will do and asks for confirmation first. The platform may already forbid it.",
		Type: Bool, Default: true},
	{Key: "ai.allow_delete", Scope: Tenant, Group: "AI permissions", Label: "AI may delete mail",
		Help: "Lets the AI assistant delete mail (after confirmation), including from the mail server if asked. Off by default. The platform may already forbid it.",
		Type: Bool, Default: true},
	{Key: "ai.allow_rules", Scope: Tenant, Group: "AI permissions", Label: "AI may create rules",
		Help: "Lets the AI assistant create rules that sort incoming mail, after the user confirmed a preview. The platform may already forbid it.",
		Type: Bool, Default: true},
	{Key: "ai.allow_auto_tag", Scope: Tenant, Group: "AI permissions", Label: "AI may tag incoming mail",
		Help: "Lets users turn on automatic tagging: the AI reads new mail and sets tags and importance. Each user turns it on in their own AI settings; it is off by default. The platform may already forbid it.",
		Type: Bool, Default: true},
	{Key: "ai.system_prompt", Scope: Tenant, Group: "AI", Label: "System prompt",
		Help: "Instructions sent to the model with every AI request from this organization, after the platform's own instructions, for example \"We are a law firm; use formal language.\" Leave empty for none.",
		Type: Text, Max: 4000},
	{Key: "auth.require_mfa", Scope: Tenant, Group: "Security", Label: "Require two-factor authentication for everyone",
		Help: "Every user in this organization must add an authenticator app or a passkey the next time they sign in, and can do nothing else until they have. The platform may already require it for administrators or for everyone.",
		Type: Bool, Default: false},
}

// Defs returns the definitions for a scope, in registry order.
func Defs(scope Scope) []Def {
	var out []Def
	for _, d := range Registry {
		if d.Scope == scope {
			out = append(out, d)
		}
	}
	return out
}

func lookup(scope Scope, key string) (Def, bool) {
	for _, d := range Registry {
		if d.Scope == scope && d.Key == key {
			return d, true
		}
	}
	return Def{}, false
}

// FieldError reports an invalid value for one setting.
type FieldError struct {
	Key     string
	Message string
}

func (e *FieldError) Error() string { return e.Key + ": " + e.Message }

// Service reads and writes settings.
type Service struct{ Sealer *seal.Sealer }

// Values returns every setting in scope with defaults applied. Secrets are
// reported only as true (set) or false (not set).
func (s *Service) Values(tx *store.Tx, scope Scope, tenantID string) (map[string]any, error) {
	stored, err := tx.Settings(tenantID)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	for _, d := range Defs(scope) {
		raw, ok := stored[d.Key]
		switch {
		case d.Type == Secret:
			out[d.Key] = ok && string(raw) != `""`
		case !ok:
			out[d.Key] = zero(d)
		default:
			var v any
			if err := json.Unmarshal(raw, &v); err != nil {
				return nil, err
			}
			if d.Type == Int {
				if f, ok := v.(float64); ok {
					v = int(f)
				}
			}
			out[d.Key] = v
		}
	}
	return out, nil
}

func zero(d Def) any {
	if d.Default != nil {
		return d.Default
	}
	switch d.Type {
	case Int:
		return 0
	case Bool:
		return false
	}
	return ""
}

// Secret returns a decrypted secret setting, or "" if it is not set.
func (s *Service) Secret(tx *store.Tx, scope Scope, tenantID, key string) (string, error) {
	stored, err := tx.Settings(tenantID)
	if err != nil {
		return "", err
	}
	raw, ok := stored[key]
	if !ok {
		return "", nil
	}
	var sealed string
	if err := json.Unmarshal(raw, &sealed); err != nil || sealed == "" {
		return "", err
	}
	return s.Sealer.Open(sealed, string(scope)+":"+key)
}

// Bool returns a bool setting with its default applied.
func (s *Service) Bool(tx *store.Tx, scope Scope, tenantID, key string) (bool, error) {
	v, err := s.Values(tx, scope, tenantID)
	if err != nil {
		return false, err
	}
	b, _ := v[key].(bool)
	return b, nil
}

// Int returns an int setting with its default applied.
func (s *Service) Int(tx *store.Tx, scope Scope, tenantID, key string) (int, error) {
	v, err := s.Values(tx, scope, tenantID)
	if err != nil {
		return 0, err
	}
	n, _ := v[key].(int)
	return n, nil
}

// Str returns a string setting with its default applied.
func (s *Service) Str(tx *store.Tx, scope Scope, tenantID, key string) (string, error) {
	v, err := s.Values(tx, scope, tenantID)
	if err != nil {
		return "", err
	}
	str, _ := v[key].(string)
	return str, nil
}

// Apply validates and stores changes. For a secret, a string sets it and null
// clears it. It returns the keys that were written, for the audit log.
func (s *Service) Apply(tx *store.Tx, scope Scope, tenantID string, changes map[string]json.RawMessage, by string) ([]string, error) {
	type write struct {
		key   string
		value json.RawMessage
	}
	var writes []write
	for key, raw := range changes {
		d, ok := lookup(scope, key)
		if !ok {
			return nil, &FieldError{key, "Unknown setting."}
		}
		v, err := s.validate(d, raw)
		if err != nil {
			return nil, &FieldError{key, err.Error()}
		}
		writes = append(writes, write{key, v})
	}
	var keys []string
	for _, w := range writes {
		if err := tx.PutSetting(tenantID, w.key, w.value, by); err != nil {
			return nil, err
		}
		keys = append(keys, w.key)
	}
	return keys, nil
}

func (s *Service) validate(d Def, raw json.RawMessage) (json.RawMessage, error) {
	switch d.Type {
	case Bool:
		var b bool
		if err := json.Unmarshal(raw, &b); err != nil {
			return nil, fmt.Errorf("Must be on or off.")
		}
		return json.Marshal(b)
	case Int:
		var n int
		if err := json.Unmarshal(raw, &n); err != nil {
			return nil, fmt.Errorf("Must be a whole number.")
		}
		if n < d.Min || n > d.Max {
			return nil, fmt.Errorf("Must be between %d and %d.", d.Min, d.Max)
		}
		return json.Marshal(n)
	case Secret:
		if string(raw) == "null" {
			return json.Marshal("") // cleared
		}
		var v string
		if err := json.Unmarshal(raw, &v); err != nil || v == "" {
			return nil, fmt.Errorf("Must be text.")
		}
		if len(v) > d.Max {
			return nil, fmt.Errorf("Must be at most %d characters.", d.Max)
		}
		sealed, err := s.Sealer.Seal(v, string(d.Scope)+":"+d.Key)
		if err != nil {
			return nil, err
		}
		return json.Marshal(sealed)
	case Choice:
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, fmt.Errorf("Must be text.")
		}
		for _, o := range d.Options {
			if o.Value == v {
				return json.Marshal(v)
			}
		}
		return nil, fmt.Errorf("Choose one of the listed options.")
	default: // String, URL, Text
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, fmt.Errorf("Must be text.")
		}
		v = strings.TrimSpace(v)
		if n := len([]rune(v)); n < d.Min || (d.Max > 0 && n > d.Max) {
			return nil, fmt.Errorf("Must be %d to %d characters.", d.Min, d.Max)
		}
		if d.Type == URL && v != "" {
			u, err := url.Parse(v)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return nil, fmt.Errorf("Must be a full http:// or https:// URL.")
			}
			v = strings.TrimRight(v, "/")
		}
		return json.Marshal(v)
	}
}
