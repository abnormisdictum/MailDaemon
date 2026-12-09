package push

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"time"
)

// Creating phones' topics on an ntfy gateway. A UnifiedPush distributor
// (such as the ntfy app) picks its own topic when an app registers, and the
// gateway accepts messages for it only if it lets anyone publish to
// UnifiedPush topics. With an access token of an ntfy user, MailDaemon
// instead reserves the topic for that user when the phone registers: only
// MailDaemon can then publish to it, while the phone can still read it.

// Topic states, stored on the device.
const (
	TopicReserved    = "reserved"    // MailDaemon reserved it; it publishes with its token
	TopicOpen        = "open"        // no token: the gateway must accept anyone's messages
	TopicUnsupported = "unsupported" // not an ntfy server
	TopicFailed      = "failed"      // reserving failed
	// TopicShared: the gateway already has an access rule covering the topic
	// (typically its administrator's auth-access rule for UnifiedPush topics,
	// such as "*:up*:write-only"), so ntfy will not reserve it. MailDaemon
	// still publishes with its token; the rule decides.
	TopicShared = "shared"
)

var ntfyTopicRE = regexp.MustCompile(`^/([-_A-Za-z0-9]{1,64})$`)

// ntfyTopic splits an endpoint such as https://ntfy.example.com/upAbC123?up=1
// into the server's address and the topic.
func ntfyTopic(endpoint string) (base, topic string, ok bool) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", "", false
	}
	m := ntfyTopicRE.FindStringSubmatch(u.EscapedPath())
	if m == nil {
		return "", "", false
	}
	return u.Scheme + "://" + u.Host, m[1], true
}

func (c Config) client() *http.Client {
	return &http.Client{Timeout: 10 * time.Second, Transport: c.Policy.Transport(),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// isNtfy reports whether a server answers ntfy's health check.
func (c Config) isNtfy(ctx context.Context, base string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/health", nil)
	if err != nil {
		return false
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var h struct {
		Healthy *bool `json:"healthy"`
	}
	return resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&h) == nil && h.Healthy != nil
}

// ntfyError reads ntfy's error answer.
func ntfyError(resp *http.Response) string {
	var e struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&e)
	if e.Error != "" {
		return fmt.Sprintf("%s (%s)", e.Error, resp.Status)
	}
	return "the server answered " + resp.Status
}

// Provision creates a phone's topic on the gateway if it can, and says in
// words what it did or why it could not.
func (c Config) Provision(ctx context.Context, endpoint string) (status, note string) {
	host := endpoint
	if u, err := url.Parse(endpoint); err == nil {
		host = u.Host
	}
	base, topic, ok := ntfyTopic(endpoint)
	if !ok || !c.isNtfy(ctx, base) {
		return TopicUnsupported, host + " is not an ntfy server, so MailDaemon cannot create topics on it. " +
			"It sends to the address the phone's distributor app chose."
	}
	if c.NtfyToken == "" {
		return TopicOpen, "MailDaemon has no ntfy access token for " + host + ", so it could not create the topic. " +
			`Notifications arrive only if the server lets anyone publish to UnifiedPush topics (auth-access: "*:up*:write-only"). ` +
			"An organization administrator can enter a token under Settings."
	}
	body, _ := json.Marshal(map[string]string{"topic": topic, "everyone": "read-only"})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/account/reservation", bytes.NewReader(body))
	if err != nil {
		return TopicFailed, err.Error()
	}
	req.Header.Set("Authorization", "Bearer "+c.NtfyToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client().Do(req)
	if err != nil {
		return TopicFailed, "MailDaemon could not reach " + host + " to create the topic: " + err.Error()
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return TopicReserved, "MailDaemon created this phone's topic on " + host + ": only MailDaemon can publish to it."
	case http.StatusUnauthorized, http.StatusForbidden:
		return TopicFailed, "The ntfy access token was refused by " + host + ", or its user may not reserve topics: " + ntfyError(resp)
	case http.StatusConflict:
		// ntfy refuses a reservation when any other access rule matches the
		// topic, and most often that is the server's own rule for UnifiedPush
		// topics, which matches every topic the phone could pick. Registering
		// again would not help, and notifications work under that rule.
		return TopicShared, "An access rule on " + host + " already covers this topic (often the server's UnifiedPush rule, " +
			`such as auth-access "*:up*:write-only"), so ntfy does not let MailDaemon reserve it. ` +
			"MailDaemon sends to it with its token, and the server's rule decides whether it is accepted. " +
			"To have topics reserved instead, remove that rule and give the token's user permission to reserve topics."
	case http.StatusTooManyRequests:
		return TopicFailed, "The ntfy user has reached its limit of reserved topics on " + host + ": " + ntfyError(resp)
	default:
		return TopicFailed, "MailDaemon could not create the topic on " + host + ": " + ntfyError(resp)
	}
}

// Unprovision removes a topic reservation, when a phone is removed.
func (c Config) Unprovision(ctx context.Context, endpoint string) {
	base, topic, ok := ntfyTopic(endpoint)
	if !ok || c.NtfyToken == "" {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, base+"/v1/account/reservation/"+topic, nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+c.NtfyToken)
	if resp, err := c.client().Do(req); err == nil {
		resp.Body.Close()
	}
}

// withToken adds the ntfy token to a reserved topic's address (ntfy reads
// it from the auth parameter), so the Authorization header still carries
// the VAPID signature.
func (c Config) withToken(endpoint, status string) string {
	if (status != TopicReserved && status != TopicShared) || c.NtfyToken == "" {
		return endpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return endpoint
	}
	q := u.Query()
	q.Set("auth", base64.RawURLEncoding.EncodeToString([]byte("Bearer "+c.NtfyToken)))
	u.RawQuery = q.Encode()
	return u.String()
}

// TopicSummary describes how the organization's gateways get topics, for
// the phone app.
func (c Config) TopicSummary() string {
	if c.NtfyToken != "" {
		return "automatic"
	}
	return "manual"
}
