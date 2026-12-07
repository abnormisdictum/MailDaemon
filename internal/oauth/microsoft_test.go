package oauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDeviceCodeFlow(t *testing.T) {
	polls := 0
	idToken := "x." + base64.RawURLEncoding.EncodeToString([]byte(`{"preferred_username":"alice@contoso.com"}`)) + ".y"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Form.Get("client_id") != "app" {
			t.Errorf("client id %q", r.Form.Get("client_id"))
		}
		switch r.URL.Path {
		case "/common/oauth2/v2.0/devicecode":
			json.NewEncoder(w).Encode(map[string]any{"device_code": "dc", "user_code": "ABCD", "verification_uri": "https://microsoft.com/devicelogin", "interval": 1})
		case "/common/oauth2/v2.0/token":
			switch r.Form.Get("grant_type") {
			case "urn:ietf:params:oauth:grant-type:device_code":
				polls++
				if polls == 1 {
					w.WriteHeader(400)
					w.Write([]byte(`{"error":"authorization_pending"}`))
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "refresh_token": "rt", "expires_in": 3600, "id_token": idToken})
			case "refresh_token":
				if r.Form.Get("refresh_token") == "revoked" {
					w.WriteHeader(400)
					w.Write([]byte(`{"error":"invalid_grant","error_description":"AADSTS70000: revoked\nTrace"}`))
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"access_token": "at2", "expires_in": 3600})
			}
		}
	}))
	defer srv.Close()

	m := Microsoft{ClientID: "app", Authority: srv.URL}
	ctx := context.Background()
	dc, err := m.StartDeviceCode(ctx)
	if err != nil || dc.UserCode != "ABCD" {
		t.Fatalf("device code %v %+v", err, dc)
	}
	if _, err := m.PollDeviceCode(ctx, dc.DeviceCode); !errors.Is(err, ErrPending) {
		t.Fatalf("want pending, got %v", err)
	}
	tok, err := m.PollDeviceCode(ctx, dc.DeviceCode)
	if err != nil || tok.AccessToken != "at" || tok.RefreshToken != "rt" || tok.Email != "alice@contoso.com" {
		t.Fatalf("token %v %+v", err, tok)
	}
	tok, err = m.Refresh(ctx, "rt")
	if err != nil || tok.AccessToken != "at2" || tok.RefreshToken != "rt" {
		t.Fatalf("refresh must keep the old refresh token when none is returned: %v %+v", err, tok)
	}
	if _, err := m.Refresh(ctx, "revoked"); !errors.Is(err, ErrExpiredGrant) {
		t.Fatalf("want expired grant, got %v", err)
	}
	if _, err := (Microsoft{}).StartDeviceCode(ctx); err == nil {
		t.Fatal("missing client id must fail")
	}
	if _, err := (Microsoft{ClientID: "x", Tenant: "../evil"}).StartDeviceCode(ctx); err == nil {
		t.Fatal("bad tenant must fail")
	}
}
