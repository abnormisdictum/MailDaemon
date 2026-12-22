// Package api implements MailDaemon's REST API (/api/v1) and serves the web UI.
package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"github.com/abnormisdictum/maildaemon/internal/activity"
	"github.com/abnormisdictum/maildaemon/internal/events"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/auth"
	"github.com/abnormisdictum/maildaemon/internal/embedder"
	"github.com/abnormisdictum/maildaemon/internal/mailsync"
	"github.com/abnormisdictum/maildaemon/internal/oidc"
	"github.com/abnormisdictum/maildaemon/internal/push"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
	"github.com/abnormisdictum/maildaemon/internal/tagger"
)

// Server holds the API's dependencies.
type Server struct {
	log       *slog.Logger
	store     *store.Store
	settings  *settings.Service
	version   string
	web       http.Handler
	limiter   *auth.Limiter
	aiLimiter *auth.Limiter
	// openLimiter counts every anonymous request that makes the server
	// keep state (a passkey challenge), so nobody can fill that memory.
	openLimiter *auth.Limiter
	sync        *mailsync.Worker
	embed       *embedder.Embedder
	flowOnce    sync.Once
	flows       *flowStore

	proxyKey           []byte // signs proxied URLs in HTML mail
	proxyOnce          sync.Once
	proxyHTTP          *http.Client
	proxyAllowLoopback bool // tests only

	noStreamMu sync.Mutex
	noStream   map[string]time.Time // AI server+model pairs that cannot stream, until when

	proposals ttlStore[proposal] // AI proposals waiting for confirmation
	tagger    *tagger.Tagger     // automatic AI tagging (may be nil)

	mfaSteps   ttlStore[mfaStep]   // sign-ins waiting for a second factor
	challenges ttlStore[challenge] // passkey challenges

	proxyMu     sync.Mutex
	proxyNets   []*net.IPNet // trusted reverse proxies
	proxyLoaded time.Time

	push              *push.Notifier
	hub               *events.Hub          // changes announced to open event streams
	board             *activity.Board      // what runs in the background, for admins
	oidcHandoffs      ttlStore[ssoHandoff] // single sign-ins finished for the phone app
	oauthCodes        ttlStore[oauthCode]  // OAuth authorization codes for AI clients (MCP)
	mcpLimiter        *auth.Limiter        // MCP requests per grant
	oidcCache         oidc.Cache
	oidcFlows         ttlStore[oidcFlow] // single sign-ins waiting for the provider
	oidcAllowLoopback bool               // tests only

	setupMu    sync.Mutex
	setupToken string // empty once setup is complete
}

// New creates the API server. web serves the embedded UI.
func New(log *slog.Logger, st *store.Store, set *settings.Service, worker *mailsync.Worker, emb *embedder.Embedder, tag *tagger.Tagger, version string, web http.Handler) *Server {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic(err)
	}
	return &Server{
		log: log, store: st, settings: set, version: version, web: web, sync: worker, embed: emb,
		limiter: auth.NewLimiter(10, 15*time.Minute), aiLimiter: auth.NewLimiter(60, 15*time.Minute),
		openLimiter: auth.NewLimiter(60, 15*time.Minute), proxyKey: key, tagger: tag,
		mcpLimiter: auth.NewLimiter(300, 5*time.Minute),
		push:       push.New(log, st, set, set.Sealer),
		hub:        &events.Hub{},
		board:      activity.New(),
	}
}

// PrepareSetup generates a one-time setup token if no user exists yet, and
// returns it ("" when setup is already done). The token is printed to the
// server log so only someone with access to the host can claim the instance.
func (s *Server) PrepareSetup(ctx context.Context) (string, error) {
	var n int
	if err := s.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
		n, err = tx.CountUsers()
		return err
	}); err != nil {
		return "", err
	}
	if n > 0 {
		return "", nil
	}
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // no 0/O, 1/I
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	var sb strings.Builder
	for i, c := range b {
		if i > 0 && i%4 == 0 {
			sb.WriteByte('-')
		}
		sb.WriteByte(alphabet[int(c)%len(alphabet)])
	}
	s.setupMu.Lock()
	s.setupToken = sb.String()
	s.setupMu.Unlock()
	return s.setupToken, nil
}

func (s *Server) setupRequired() bool {
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	return s.setupToken != ""
}

func (s *Server) checkSetupToken(t string) bool {
	t = strings.ToUpper(strings.TrimSpace(t))
	return subtle.ConstantTimeCompare([]byte(t), []byte(s.setupToken)) == 1
}

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.store.Ping(ctx); err != nil {
			s.log.Warn("readiness check failed", "err", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	// Public.
	mux.HandleFunc("GET /api/v1/bootstrap", s.handle(s.bootstrap))
	mux.HandleFunc("POST /api/v1/setup", s.handle(s.setup))
	mux.HandleFunc("POST /api/v1/auth/login", s.handle(s.login))
	mux.HandleFunc("POST /api/v1/auth/logout", s.handle(s.logout))
	mux.HandleFunc("POST /api/v1/auth/mfa", s.handle(s.loginMFA))
	mux.HandleFunc("POST /api/v1/auth/passkey/options", s.handle(s.passkeyLoginOptions))
	mux.HandleFunc("POST /api/v1/auth/passkey", s.handle(s.passkeyLogin))
	mux.HandleFunc("POST /api/v1/auth/oidc/start", s.handle(s.oidcStart))
	mux.HandleFunc("GET /api/v1/auth/oidc/callback", s.handle(s.oidcCallback))
	mux.HandleFunc("POST /api/v1/auth/oidc/app", s.handle(s.oidcAppExchange))

	// Every signed-in user.
	mux.HandleFunc("GET /api/v1/me", s.authed(pendingPassword, s.me))
	mux.HandleFunc("PATCH /api/v1/me", s.authed(anyUser, s.updateMe))
	mux.HandleFunc("POST /api/v1/me/password", s.authed(pendingPassword, s.changePassword))
	mux.HandleFunc("GET /api/v1/me/sessions", s.authed(anyUser, s.listSessions))
	mux.HandleFunc("DELETE /api/v1/me/sessions/{id}", s.authed(anyUser, s.deleteSession))
	mux.HandleFunc("POST /api/v1/me/sessions/revoke-others", s.authed(anyUser, s.revokeOtherSessions))
	mux.HandleFunc("POST /api/v1/me/context", s.authed(mfaSetup, s.switchContext))

	// Two-factor authentication (also while setting it up is required).
	mux.HandleFunc("GET /api/v1/me/security", s.authed(mfaSetup, s.security))
	mux.HandleFunc("POST /api/v1/me/totp/setup", s.authed(mfaSetup, s.totpSetup))
	mux.HandleFunc("POST /api/v1/me/totp/enable", s.authed(mfaSetup, s.totpEnable))
	mux.HandleFunc("DELETE /api/v1/me/totp", s.authed(mfaSetup, s.totpDisable))
	mux.HandleFunc("POST /api/v1/me/recovery-codes", s.authed(mfaSetup, s.newRecoveryCodes))
	mux.HandleFunc("POST /api/v1/me/passkeys/options", s.authed(mfaSetup, s.passkeyRegisterOptions))
	mux.HandleFunc("POST /api/v1/me/passkeys", s.authed(mfaSetup, s.passkeyRegister))
	mux.HandleFunc("DELETE /api/v1/me/passkeys/{id}", s.authed(mfaSetup, s.passkeyDelete))

	// Mail (each user's own accounts and messages).
	mux.HandleFunc("GET /api/v1/mail/accounts", s.authed(anyUser, s.listAccounts))
	mux.HandleFunc("POST /api/v1/mail/accounts", s.authed(anyUser, s.slow(time.Minute, s.createAccount)))
	mux.HandleFunc("POST /api/v1/mail/accounts/test", s.authed(anyUser, s.slow(time.Minute, s.testAccount)))
	mux.HandleFunc("PUT /api/v1/mail/accounts/{id}", s.authed(anyUser, s.slow(time.Minute, s.updateAccount)))
	mux.HandleFunc("DELETE /api/v1/mail/accounts/{id}", s.authed(anyUser, s.deleteAccount))
	mux.HandleFunc("POST /api/v1/mail/accounts/{id}/sync", s.authed(anyUser, s.syncAccountNow))
	mux.HandleFunc("GET /api/v1/mail/mailboxes", s.authed(anyUser, s.listMailboxes))
	mux.HandleFunc("GET /api/v1/mail/messages", s.authed(anyUser, s.listMessages))
	mux.HandleFunc("GET /api/v1/mail/messages/{id}", s.authed(anyUser, s.getMessage))
	mux.HandleFunc("PATCH /api/v1/mail/messages/{id}", s.authed(anyUser, s.updateMessage))
	mux.HandleFunc("GET /api/v1/mail/messages/{id}/raw", s.authed(anyUser, s.rawMessage))
	mux.HandleFunc("GET /api/v1/mail/parts/{id}/content", s.authed(anyUser, s.partContent))
	mux.HandleFunc("GET /api/v1/mail/parts/{id}/inline", s.authed(anyUser, s.partInline))
	mux.HandleFunc("GET /api/v1/mail/parts/{id}/view", s.authed(anyUser, s.viewPart))
	mux.HandleFunc("GET /api/v1/mail/messages/{id}/html", s.authed(anyUser, s.messageHTML))
	mux.HandleFunc("GET /api/v1/mail/proxy", s.authed(anyUser, s.mailProxy))
	mux.HandleFunc("POST /api/v1/mail/send", s.authed(anyUser, s.slow(4*time.Minute, s.sendMessage)))
	mux.HandleFunc("DELETE /api/v1/mail/messages/{id}", s.authed(anyUser, s.deleteMessage))
	mux.HandleFunc("POST /api/v1/mail/messages/{id}/move", s.authed(anyUser, s.moveMessage))
	mux.HandleFunc("POST /api/v1/mail/messages/bulk", s.authed(anyUser, s.slow(5*time.Minute, s.bulkMessages)))
	mux.HandleFunc("GET /api/v1/mail/tags", s.authed(anyUser, s.listTags))
	mux.HandleFunc("POST /api/v1/mail/mailboxes", s.authed(anyUser, s.slow(2*time.Minute, s.createFolder)))
	mux.HandleFunc("PATCH /api/v1/mail/mailboxes/{id}", s.authed(anyUser, s.slow(2*time.Minute, s.renameFolder)))
	mux.HandleFunc("DELETE /api/v1/mail/mailboxes/{id}", s.authed(anyUser, s.slow(3*time.Minute, s.deleteFolder)))
	mux.HandleFunc("GET /api/v1/mail/rules", s.authed(anyUser, s.listRules))
	mux.HandleFunc("POST /api/v1/mail/rules", s.authed(anyUser, s.createRule))
	mux.HandleFunc("POST /api/v1/mail/rules/preview", s.authed(anyUser, s.slow(time.Minute, s.previewRuleHandler)))
	mux.HandleFunc("POST /api/v1/mail/rules/order", s.authed(anyUser, s.orderRules))
	mux.HandleFunc("PUT /api/v1/mail/rules/{id}", s.authed(anyUser, s.updateRule))
	mux.HandleFunc("DELETE /api/v1/mail/rules/{id}", s.authed(anyUser, s.deleteRule))
	mux.HandleFunc("POST /api/v1/mail/rules/{id}/run", s.authed(anyUser, s.slow(5*time.Minute, s.runRule)))
	mux.HandleFunc("GET /api/v1/events", s.authed(anyUser, s.eventStream))
	mux.HandleFunc("GET /api/v1/admin/activity/stream", s.authed(eitherAdmin, s.activityStream))
	mux.HandleFunc("GET /api/v1/mail/spam", s.authed(anyUser, s.getSpam))
	mux.HandleFunc("PUT /api/v1/mail/spam", s.authed(anyUser, s.saveSpam))
	mux.HandleFunc("DELETE /api/v1/mail/spam/learned", s.authed(anyUser, s.forgetSpam))
	mux.HandleFunc("GET /api/v1/me/prefs", s.authed(anyUser, s.getPrefs))
	mux.HandleFunc("GET /api/v1/me/push", s.authed(anyUser, s.pushStatus))
	mux.HandleFunc("POST /api/v1/me/push/devices", s.authed(anyUser, s.savePushDevice))
	mux.HandleFunc("PUT /api/v1/me/push/devices/{id}", s.authed(anyUser, s.savePushDevice))
	mux.HandleFunc("DELETE /api/v1/me/push/devices/{id}", s.authed(anyUser, s.deletePushDevice))
	mux.HandleFunc("POST /api/v1/me/push/devices/{id}/test", s.authed(anyUser, s.slow(time.Minute, s.testPushDevice)))
	mux.HandleFunc("PUT /api/v1/me/prefs", s.authed(anyUser, s.savePrefs))
	mux.HandleFunc("POST /api/v1/ai/proposals/{id}", s.authed(anyUser, s.slow(5*time.Minute, s.executeProposal)))
	mux.HandleFunc("DELETE /api/v1/ai/proposals/{id}", s.authed(anyUser, s.discardProposal))
	mux.HandleFunc("POST /api/v1/mail/accounts/{id}/changes", s.authed(anyUser, s.accountChanges))
	mux.HandleFunc("GET /api/v1/mail/providers", s.authed(anyUser, s.providers))
	mux.HandleFunc("POST /api/v1/mail/oauth/microsoft/start", s.authed(anyUser, s.startMicrosoft))
	mux.HandleFunc("POST /api/v1/mail/oauth/microsoft/poll", s.authed(anyUser, s.pollMicrosoft))

	// AI (each user's own mail, when their organization allows it).
	mux.HandleFunc("GET /api/v1/ai/status", s.authed(anyUser, s.aiStatus))
	mux.HandleFunc("GET /api/v1/ai/models", s.authed(anyUser, s.aiModels))
	mux.HandleFunc("POST /api/v1/ai/ask", s.authed(anyUser, s.slow(aiTimeout+time.Minute, s.aiAsk)))
	mux.HandleFunc("POST /api/v1/ai/summarize", s.authed(anyUser, s.slow(aiTimeout+time.Minute, s.aiSummarize)))
	mux.HandleFunc("POST /api/v1/ai/draft", s.authed(anyUser, s.slow(aiTimeout+time.Minute, s.aiDraft)))

	// Organization (tenant) admins.
	mux.HandleFunc("GET /api/v1/admin/users", s.authed(tenantAdmin, s.listUsers))
	mux.HandleFunc("POST /api/v1/admin/users", s.authed(tenantAdmin, s.createUser))
	mux.HandleFunc("PATCH /api/v1/admin/users/{id}", s.authed(tenantAdmin, s.updateUser))
	mux.HandleFunc("POST /api/v1/admin/users/{id}/password", s.authed(tenantAdmin, s.resetPassword))
	mux.HandleFunc("DELETE /api/v1/admin/users/{id}", s.authed(tenantAdmin, s.deleteUser))
	mux.HandleFunc("POST /api/v1/admin/users/{id}/mfa-reset", s.authed(tenantAdmin, s.resetUserMFA))
	mux.HandleFunc("GET /api/v1/admin/settings", s.authed(tenantAdmin, s.tenantSettings))
	mux.HandleFunc("PUT /api/v1/admin/settings", s.authed(tenantAdmin, s.putTenantSettings))
	mux.HandleFunc("GET /api/v1/admin/audit", s.authed(tenantAdmin, s.tenantAudit))
	mux.HandleFunc("GET /api/v1/admin/oidc", s.authed(tenantAdmin, s.oidcInfo))
	mux.HandleFunc("POST /api/v1/admin/oidc/test", s.authed(tenantAdmin, s.slow(time.Minute, s.oidcTest)))

	// Platform admins.
	mux.HandleFunc("GET /api/v1/platform/tenants", s.authed(platformAdmin, s.listTenants))
	mux.HandleFunc("POST /api/v1/platform/tenants", s.authed(platformAdmin, s.createTenant))
	mux.HandleFunc("PATCH /api/v1/platform/tenants/{id}", s.authed(platformAdmin, s.updateTenant))
	mux.HandleFunc("DELETE /api/v1/platform/tenants/{id}", s.authed(platformAdmin, s.deleteTenant))
	mux.HandleFunc("PUT /api/v1/platform/tenants/{id}/membership", s.authed(platformAdmin, s.joinTenant))
	mux.HandleFunc("DELETE /api/v1/platform/tenants/{id}/membership", s.authed(platformAdmin, s.leaveTenant))
	mux.HandleFunc("GET /api/v1/platform/settings", s.authed(platformAdmin, s.platformSettings))
	mux.HandleFunc("PUT /api/v1/platform/settings", s.authed(platformAdmin, s.putPlatformSettings))
	mux.HandleFunc("POST /api/v1/platform/settings/test-localai", s.authed(platformAdmin, s.slow(time.Minute, s.testLocalAI)))
	mux.HandleFunc("GET /api/v1/platform/audit", s.authed(platformAdmin, s.platformAudit))
	mux.HandleFunc("GET /api/v1/platform/ai/index", s.authed(platformAdmin, s.aiIndexStatus))

	// AI clients (MCP): OAuth consent and personal access tokens. The MCP
	// server and the OAuth endpoints clients call are in tokenRoutes.
	mux.HandleFunc("GET /oauth/authorize", s.handle(s.oauthAuthorize))
	mux.HandleFunc("GET /api/v1/oauth/consent", s.authed(anyUser, s.describeConsent))
	mux.HandleFunc("POST /api/v1/oauth/consent", s.authed(anyUser, s.consent))
	mux.HandleFunc("GET /api/v1/me/mcp", s.authed(anyUser, s.mcpStatus))
	mux.HandleFunc("POST /api/v1/me/mcp/tokens", s.authed(anyUser, s.createMCPToken))
	mux.HandleFunc("DELETE /api/v1/me/mcp/grants/{id}", s.authed(anyUser, s.deleteMCPGrant))

	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeProblem(w, &problem{Status: http.StatusNotFound, Title: "Not found", Detail: "No such API endpoint."})
	})
	mux.Handle("/", s.web)

	return s.realClient(s.logAndRecover(securityHeaders(s.tokenRoutes(sameOrigin(mux)))))
}

// audit records an event; tenantID "" records a platform event.
func (s *Server) audit(tx *store.Tx, r *http.Request, actor *store.User, tenantID, action, detail string) error {
	e := store.AuditEntry{TenantID: tenantID, Action: action, Detail: detail, IP: clientIP(r)}
	if actor != nil {
		e.ActorID, e.ActorEmail = actor.ID, actor.Email
	}
	return tx.Audit(e)
}

// Notifier sends phone notifications; the sync worker calls it for new mail.
func (s *Server) Notifier() *push.Notifier { return s.push }

// SetActivity sets the board that parts of the server report their
// background work to, and that admins watch live. Call it before serving.
func (s *Server) SetActivity(b *activity.Board) { s.board = b }

// Events is where changes are announced to clients with an open event stream.
func (s *Server) Events() *events.Hub { return s.hub }
