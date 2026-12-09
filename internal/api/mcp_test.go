package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// mcpCall posts a JSON-RPC message to /mcp and returns the status, the
// decoded body and the response.
func mcpCall(t *testing.T, base, token string, msg any) (int, map[string]any, *http.Response) {
	t.Helper()
	b, _ := json.Marshal(msg)
	req, _ := http.NewRequest("POST", base+"/mcp", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Origin", "https://claude.ai") // bearer-token requests may come from anywhere
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	data, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(data, &out)
	return resp.StatusCode, out, resp
}

func rpc(id int, method string, params any) map[string]any {
	m := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		m["params"] = params
	}
	return m
}

// toolText calls a tool and returns its text and whether it is an error.
func toolText(t *testing.T, base, token, name string, args any) (string, bool) {
	t.Helper()
	code, out, _ := mcpCall(t, base, token, rpc(9, "tools/call", map[string]any{"name": name, "arguments": args}))
	if code != 200 || out["result"] == nil {
		t.Fatalf("tools/call %s: %d %v", name, code, out)
	}
	res := out["result"].(map[string]any)
	isErr, _ := res["isError"].(bool)
	return res["content"].([]any)[0].(map[string]any)["text"].(string), isErr
}

func TestMCP(t *testing.T) {
	o := setupOrgMail(t)
	c := o.user
	base := c.srv.URL

	var st struct {
		Available bool
		Reason    string
		URL       string
	}
	c.expect(200, "GET", "/me/mcp", nil, &st)
	if st.Available || !strings.Contains(st.Reason, "organization does not allow") || st.URL != base+"/mcp" {
		t.Fatalf("status before the organization allows MCP: %+v", st)
	}
	c.expect(403, "POST", "/me/mcp/tokens", map[string]any{"name": "HA", "days": 30}, nil)
	c.expect(200, "PUT", "/admin/settings", map[string]any{"mcp.enabled": true}, nil)
	c.expect(400, "POST", "/me/mcp/tokens", map[string]any{"name": "HA", "days": 400}, nil)
	var created struct {
		Token string
		Grant struct{ ID, Kind string }
	}
	c.expect(201, "POST", "/me/mcp/tokens", map[string]any{"name": "Home Assistant", "days": 30}, &created)
	tok := created.Token
	if !strings.HasPrefix(tok, "mdp_") || created.Grant.Kind != "token" {
		t.Fatalf("token: %+v", created)
	}

	// Without a token: 401 pointing at the OAuth metadata.
	code, _, resp := mcpCall(t, base, "", rpc(1, "initialize", nil))
	if code != 401 || !strings.Contains(resp.Header.Get("WWW-Authenticate"), `resource_metadata="`+base+`/.well-known/oauth-protected-resource/mcp"`) {
		t.Fatalf("unauthenticated: %d %q", code, resp.Header.Get("WWW-Authenticate"))
	}
	if code, _, resp = mcpCall(t, base, "mdp_wrong", rpc(1, "ping", nil)); code != 401 || !strings.Contains(resp.Header.Get("WWW-Authenticate"), `error="invalid_token"`) {
		t.Fatalf("wrong token: %d", code)
	}
	if resp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatal("MCP responses must allow any origin")
	}

	code, out, _ := mcpCall(t, base, tok, rpc(1, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "test", "version": "1"}}))
	res, _ := out["result"].(map[string]any)
	if code != 200 || res["protocolVersion"] != "2025-06-18" || res["capabilities"].(map[string]any)["tools"] == nil {
		t.Fatalf("initialize: %d %v", code, out)
	}
	if code, _, _ = mcpCall(t, base, tok, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}); code != 202 {
		t.Fatalf("notification: %d", code)
	}
	_, out, _ = mcpCall(t, base, tok, rpc(2, "tools/list", nil))
	tools := out["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 4 || tools[0].(map[string]any)["annotations"].(map[string]any)["readOnlyHint"] != true {
		t.Fatalf("tools: %v", tools)
	}
	if _, out, _ = mcpCall(t, base, tok, rpc(3, "resources/list", nil)); out["error"].(map[string]any)["code"] != float64(-32601) {
		t.Fatalf("unknown method: %v", out)
	}

	text, isErr := toolText(t, base, tok, "count_messages", map[string]any{"group_by": "folder"})
	if isErr || !strings.Contains(text, `"total":5`) || !strings.Contains(text, `{"key":"INBOX (Work@x.test)","count":3}`) {
		t.Fatalf("count: %s", text)
	}
	text, _ = toolText(t, base, tok, "search_messages", map[string]any{"query": "invoices", "account": "work@x.test", "folder": "INBOX"})
	if !strings.Contains(text, `"total":2`) || !strings.Contains(text, "Invoice 1") || strings.Contains(text, "Dinner") {
		t.Fatalf("search: %s", text)
	}
	text, _ = toolText(t, base, tok, "search_messages", map[string]any{"to": "pat@", "after": "2020-12-03", "before": "2020-12-05", "oldest_first": true})
	if !strings.Contains(text, `"total":2`) || strings.Index(text, "Weekly news") > strings.Index(text, "Old trip") {
		t.Fatalf("search by recipient and date: %s", text)
	}
	if text, isErr = toolText(t, base, tok, "search_messages", map[string]any{"folder": "INBOX"}); !isErr || !strings.Contains(text, "give the account") {
		t.Fatalf("ambiguous folder: %s", text)
	}
	if text, isErr = toolText(t, base, tok, "search_messages", map[string]any{"bogus": 1}); !isErr || !strings.Contains(text, "unknown field") {
		t.Fatalf("unknown argument: %s", text)
	}
	text, _ = toolText(t, base, tok, "read_message", map[string]any{"id": o.ids["Invoice 2"]})
	if !strings.Contains(text, "Pay 200 SEK") || !strings.Contains(text, "pat@x.test") {
		t.Fatalf("read: %s", text)
	}
	text, _ = toolText(t, base, tok, "list_folders", map[string]any{})
	if !strings.Contains(text, "Bills") || !strings.Contains(text, "Home@x.test") {
		t.Fatalf("folders: %s", text)
	}
	if _, out, _ = mcpCall(t, base, tok, rpc(4, "tools/call", map[string]any{"name": "delete_everything"})); out["error"] == nil {
		t.Fatal("an unknown tool must be an error")
	}

	// The user's AI access setting limits what the client sees.
	c.expect(200, "PUT", "/me/prefs", map[string]any{"ai_scope": map[string]any{"accounts": []string{o.home.ID}, "mailboxes": []string{}}}, nil)
	if text, _ = toolText(t, base, tok, "count_messages", map[string]any{}); !strings.Contains(text, `"total":1`) {
		t.Fatalf("scoped count: %s", text)
	}
	if text, isErr = toolText(t, base, tok, "read_message", map[string]any{"id": o.ids["Invoice 2"]}); !isErr || strings.Contains(text, "200 SEK") {
		t.Fatalf("read outside the scope: %s", text)
	}
	c.expect(200, "PUT", "/me/prefs", map[string]any{"ai_scope": map[string]any{}}, nil)

	// Another user cannot see or revoke the grant, and their token sees only their mail.
	c.expect(201, "POST", "/admin/users", map[string]string{"email": "eve@org.test", "name": "Eve", "role": "user", "password": "temporary password"}, nil)
	eve := newClient(t, c.srv)
	eve.expect(200, "POST", "/auth/login", map[string]string{"email": "eve@org.test", "password": "temporary password"}, nil)
	eve.expect(200, "POST", "/me/password", map[string]string{"current_password": "temporary password", "new_password": "eve's own password"}, nil)
	eve.expect(404, "DELETE", "/me/mcp/grants/"+created.Grant.ID, nil, nil)
	var eveTok struct{ Token string }
	eve.expect(201, "POST", "/me/mcp/tokens", map[string]any{"name": "Eve's", "days": 1}, &eveTok)
	if text, _ = toolText(t, base, eveTok.Token, "count_messages", map[string]any{}); !strings.Contains(text, `"total":0`) {
		t.Fatalf("another user's token: %s", text)
	}
	if text, isErr = toolText(t, base, eveTok.Token, "read_message", map[string]any{"id": o.ids["Invoice 2"]}); !isErr {
		t.Fatalf("another user's message: %s", text)
	}

	// Protocol details.
	req, _ := http.NewRequest("GET", base+"/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	if r, _ := http.DefaultClient.Do(req); r.StatusCode != 405 {
		t.Fatalf("GET /mcp: %d", r.StatusCode)
	}
	req, _ = http.NewRequest("POST", base+"/mcp", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("MCP-Protocol-Version", "1999-01-01")
	if r, _ := http.DefaultClient.Do(req); r.StatusCode != 400 {
		t.Fatalf("unsupported version: %d", r.StatusCode)
	}
	req, _ = http.NewRequest("OPTIONS", base+"/mcp", nil)
	req.Header.Set("Origin", "https://inspector.example")
	req.Header.Set("Access-Control-Request-Method", "POST")
	if r, _ := http.DefaultClient.Do(req); r.StatusCode != 204 || !strings.Contains(r.Header.Get("Access-Control-Allow-Headers"), "Authorization") {
		t.Fatalf("preflight: %d", r.StatusCode)
	}

	// Disconnecting the token, or the organization turning MCP off, ends access.
	c.expect(200, "PUT", "/admin/settings", map[string]any{"mcp.enabled": false}, nil)
	if code, _, _ = mcpCall(t, base, tok, rpc(5, "ping", nil)); code != 403 {
		t.Fatalf("organization turned MCP off: %d", code)
	}
	c.expect(200, "PUT", "/admin/settings", map[string]any{"mcp.enabled": true}, nil)
	c.expect(204, "DELETE", "/me/mcp/grants/"+created.Grant.ID, nil, nil)
	if code, _, _ = mcpCall(t, base, tok, rpc(6, "ping", nil)); code != 401 {
		t.Fatalf("revoked token: %d", code)
	}
}

func pkce() (verifier, challenge string) {
	verifier = "a-verifier-that-is-long-enough-for-pkce-0123456789"
	h := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(h[:])
}

func postForm(t *testing.T, u string, v url.Values) (int, map[string]any) {
	t.Helper()
	resp, err := http.PostForm(u, v)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestMCPOAuth(t *testing.T) {
	o := setupOrgMail(t)
	c := o.user
	base := c.srv.URL
	c.expect(200, "PUT", "/admin/settings", map[string]any{"mcp.enabled": true}, nil)

	getJSON := func(path string) map[string]any {
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		return out
	}
	prm := getJSON("/.well-known/oauth-protected-resource/mcp")
	asm := getJSON("/.well-known/oauth-authorization-server")
	if prm["resource"] != base+"/mcp" || prm["authorization_servers"].([]any)[0] != base || asm["token_endpoint"] != base+"/oauth/token" ||
		asm["code_challenge_methods_supported"].([]any)[0] != "S256" {
		t.Fatalf("metadata: %v %v", prm, asm)
	}

	register := func(body string) (int, map[string]any) {
		resp, err := http.Post(base+"/oauth/register", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	if code, _ := register(`{"client_name":"Bad","redirect_uris":["http://evil.example/cb"]}`); code != 400 {
		t.Fatalf("http redirect to another host: %d", code)
	}
	if code, _ := register(`{"client_name":"Bad","redirect_uris":["javascript:alert(1)"]}`); code != 400 {
		t.Fatalf("javascript redirect: %d", code)
	}
	code, client := register(`{"client_name":"Claude","redirect_uris":["https://claude.example/callback","http://127.0.0.1:33418/cb"],"token_endpoint_auth_method":"none"}`)
	clientID, _ := client["client_id"].(string)
	if code != 201 || !strings.HasPrefix(clientID, "mdc_") {
		t.Fatalf("register: %d %v", code, client)
	}

	// The authorization request goes to the consent page; the browser
	// follows no redirects here, so each step can be checked.
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	verifier, challenge := pkce()
	auth := func(redirect string, extra url.Values) *http.Response {
		v := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirect}, "code_challenge": {challenge},
			"code_challenge_method": {"S256"}, "state": {"xyz"}, "resource": {base + "/mcp"}, "scope": {"mail:read"}}
		for k, x := range extra {
			v[k] = x
		}
		resp, err := noFollow.Get(base + "/oauth/authorize?" + v.Encode())
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	if r := auth("https://evil.example/cb", nil); r.StatusCode != 400 {
		t.Fatalf("unregistered redirect: %d", r.StatusCode)
	}
	if r := auth("https://claude.example/callback", url.Values{"code_challenge_method": {"plain"}}); r.StatusCode != 302 ||
		!strings.HasPrefix(r.Header.Get("Location"), "https://claude.example/callback?") || !strings.Contains(r.Header.Get("Location"), "error=invalid_request") {
		t.Fatalf("plain PKCE: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	r := auth("https://claude.example/callback", nil)
	loc, _ := url.Parse(r.Header.Get("Location"))
	if r.StatusCode != 302 || loc.Path != "/oauth/consent" {
		t.Fatalf("authorize: %d %s", r.StatusCode, loc)
	}
	request := loc.Query().Get("request")

	anon := newClient(t, c.srv)
	anon.expect(401, "GET", "/oauth/consent?request="+url.QueryEscape(request), nil, nil)
	var desc struct {
		ClientName   string `json:"client_name"`
		RedirectHost string `json:"redirect_host"`
		Available    bool
	}
	c.expect(200, "GET", "/oauth/consent?request="+url.QueryEscape(request), nil, &desc)
	if desc.ClientName != "Claude" || desc.RedirectHost != "claude.example" || !desc.Available {
		t.Fatalf("consent: %+v", desc)
	}
	c.expect(400, "GET", "/oauth/consent?request="+url.QueryEscape(request+"x"), nil, nil)

	var denied struct{ Redirect string }
	c.expect(200, "POST", "/oauth/consent", map[string]any{"request": request, "allow": false}, &denied)
	if !strings.Contains(denied.Redirect, "error=access_denied") || !strings.Contains(denied.Redirect, "state=xyz") {
		t.Fatalf("denied: %s", denied.Redirect)
	}
	var allowed struct{ Redirect string }
	c.expect(200, "POST", "/oauth/consent", map[string]any{"request": request, "allow": true}, &allowed)
	back, _ := url.Parse(allowed.Redirect)
	codeV := back.Query().Get("code")
	if back.Host != "claude.example" || codeV == "" || back.Query().Get("state") != "xyz" || back.Query().Get("iss") != base {
		t.Fatalf("allowed: %s", allowed.Redirect)
	}

	tokenURL := base + "/oauth/token"
	exchange := url.Values{"grant_type": {"authorization_code"}, "code": {codeV}, "client_id": {clientID},
		"redirect_uri": {"https://claude.example/callback"}, "resource": {base + "/mcp"}}
	wrong := url.Values{}
	for k, v := range exchange {
		wrong[k] = v
	}
	wrong.Set("code_verifier", "not-the-verifier")
	if code, out := postForm(t, tokenURL, wrong); code != 400 || out["error"] != "invalid_grant" {
		t.Fatalf("wrong verifier: %d %v", code, out)
	}
	// The code was used up by the failed attempt; get a new one.
	c.expect(200, "POST", "/oauth/consent", map[string]any{"request": request, "allow": true}, &allowed)
	back, _ = url.Parse(allowed.Redirect)
	exchange.Set("code", back.Query().Get("code"))
	exchange.Set("code_verifier", verifier)
	code, tok := postForm(t, tokenURL, exchange)
	access, _ := tok["access_token"].(string)
	refresh, _ := tok["refresh_token"].(string)
	if code != 200 || !strings.HasPrefix(access, "mda_") || !strings.HasPrefix(refresh, "mdr_") || tok["token_type"] != "Bearer" {
		t.Fatalf("token: %d %v", code, tok)
	}
	if code, _ := postForm(t, tokenURL, exchange); code != 400 {
		t.Fatal("a code works only once")
	}
	if text, _ := toolText(t, base, access, "count_messages", map[string]any{}); !strings.Contains(text, `"total":5`) {
		t.Fatalf("OAuth access: %s", text)
	}
	var st struct{ Grants []struct{ Kind, Name string } }
	c.expect(200, "GET", "/me/mcp", nil, &st)
	if len(st.Grants) != 1 || st.Grants[0].Kind != "oauth" || st.Grants[0].Name != "Claude" {
		t.Fatalf("grants: %+v", st.Grants)
	}

	// Refreshing gives new tokens; the old access token stops working, and
	// using the old refresh token again revokes everything.
	code, tok2 := postForm(t, tokenURL, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {clientID}})
	if code != 200 || tok2["refresh_token"] == refresh {
		t.Fatalf("refresh: %d %v", code, tok2)
	}
	if code, _, _ := mcpCall(t, base, access, rpc(1, "ping", nil)); code != 401 {
		t.Fatalf("old access token: %d", code)
	}
	if code, _, _ := mcpCall(t, base, tok2["access_token"].(string), rpc(1, "ping", nil)); code != 200 {
		t.Fatalf("new access token: %d", code)
	}
	if code, out := postForm(t, tokenURL, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {clientID}}); code != 400 || out["error"] != "invalid_grant" {
		t.Fatalf("reused refresh token: %d %v", code, out)
	}
	if code, _, _ := mcpCall(t, base, tok2["access_token"].(string), rpc(1, "ping", nil)); code != 401 {
		t.Fatalf("after reuse the grant must be revoked: %d", code)
	}

	// Revocation (RFC 7009).
	c.expect(200, "POST", "/oauth/consent", map[string]any{"request": request, "allow": true}, &allowed)
	back, _ = url.Parse(allowed.Redirect)
	exchange.Set("code", back.Query().Get("code"))
	_, tok3 := postForm(t, tokenURL, exchange)
	if code, _ := postForm(t, base+"/oauth/revoke", url.Values{"token": {tok3["refresh_token"].(string)}}); code != 200 {
		t.Fatalf("revoke: %d", code)
	}
	if code, _, _ := mcpCall(t, base, tok3["access_token"].(string), rpc(1, "ping", nil)); code != 401 {
		t.Fatalf("revoked: %d", code)
	}
	// The consent page refuses when the organization does not allow MCP.
	c.expect(200, "PUT", "/admin/settings", map[string]any{"mcp.enabled": false}, nil)
	c.expect(403, "POST", "/oauth/consent", map[string]any{"request": request, "allow": true}, nil)
}
