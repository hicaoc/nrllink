package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestVirtualOIDCUserFromInfo(t *testing.T) {
	u := newVirtualOIDCUserFromInfo(&oidcUserInfo{
		Sub:  "bg1abc",
		Name: "Test User",
	})

	if u.CallSign != "BG1ABC" {
		t.Fatalf("callsign = %q, want BG1ABC", u.CallSign)
	}
	if !u.OIDCVirtual || u.ID != 0 || u.Status != 1 {
		t.Fatalf("unexpected virtual user: %+v", u)
	}
	if len(u.Roles) != 1 || u.Roles[0] != "ham" {
		t.Fatalf("roles = %v, want [ham]", u.Roles)
	}
	if u.Groups == nil || u.Groups[1] == nil || u.Groups[2] == nil || u.Groups[3] == nil {
		t.Fatal("virtual user private groups are not initialized")
	}
}

func TestTokenFromRequest(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if tokenFromRequest(req) != "" {
		t.Fatal("empty request should have no token")
	}

	req.Header.Set("Authorization", "Bearer hamid_pat_abc")
	if got := tokenFromRequest(req); got != "hamid_pat_abc" {
		t.Fatalf("bearer token = %q", got)
	}

	req.Header.Del("Authorization")
	req.Header.Set("x-token", "hamid_pat_xyz")
	if got := tokenFromRequest(req); got != "hamid_pat_xyz" {
		t.Fatalf("x-token = %q", got)
	}
}

func TestVerifyLongToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/introspect" {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		if r.Form.Get("client_id") != "nrl" || r.Form.Get("client_secret") != "secret" {
			http.Error(w, "invalid client", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"active":true,"sub":"bg1abc","username":"BG1ABC","kind":"user","scope":"api"}`))
	}))
	defer server.Close()

	oldConf := conf.OIDC
	conf.OIDC.Enabled = true
	conf.OIDC.TokenLogin = true
	conf.OIDC.Issuer = server.URL
	conf.OIDC.ClientID = "nrl"
	conf.OIDC.ClientSecret = "secret"
	t.Cleanup(func() { conf.OIDC = oldConf })

	claims, err := verifyLongToken(context.Background(), "hamid_pat_test")
	if err != nil {
		t.Fatal(err)
	}
	if claims.Username != "BG1ABC" || !claims.OIDCVirtual || len(claims.Roles) != 1 || claims.Roles[0] != "ham" {
		t.Fatalf("unexpected claims: %+v", claims)
	}

	cached, err := verifyLongToken(context.Background(), "hamid_pat_test")
	if err != nil {
		t.Fatal(err)
	}
	if cached != claims {
		t.Fatal("cached claims should be reused")
	}
	_ = time.Now
}

func TestGenerateAndValidateOIDCVirtualToken(t *testing.T) {
	oldTokenKey := TokenKey
	TokenKey = []byte("oidc-virtual-token-test-signing-key-32bytes")
	t.Cleanup(func() { TokenKey = oldTokenKey })

	token, err := GenerateOIDCToken("BG1ABC", "Test User", []string{"ham"}, "460001", "AB12")
	if err != nil {
		t.Fatal(err)
	}
	claims, err := ValidateToken(token)
	if err != nil {
		t.Fatal(err)
	}
	if !claims.OIDCVirtual || !strings.EqualFold(claims.Username, "BG1ABC") || claims.Name != "Test User" {
		t.Fatalf("unexpected claims: %+v", claims)
	}
	if claims.DMRID != "460001" || claims.MDCID != "AB12" {
		t.Fatalf("claims lost radio ids: %+v", claims)
	}

	u := virtualOIDCUserFromClaims(claims)
	if !u.OIDCVirtual || u.CallSign != "BG1ABC" || u.Name != "Test User" {
		t.Fatalf("unexpected virtual user: %+v", u)
	}
	if u.DMRID != "460001" || u.MDCID != "AB12" {
		t.Fatalf("virtual user lost radio ids: %+v", u)
	}
}

func TestHttpOIDCConfigExposesTokenLoginAndIssuer(t *testing.T) {
	oldConf := conf.OIDC
	oldDisableRegister := conf.System.DisableRegister
	t.Cleanup(func() {
		conf.OIDC = oldConf
		conf.System.DisableRegister = oldDisableRegister
	})

	query := func() map[string]any {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/user/oidc/config", nil)
		(&jsonapi{}).httpOIDCConfig(rec, req)
		var resp struct {
			Code int            `json:"code"`
			Data map[string]any `json:"data"`
		}
		if err := jsonextra.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal response: %v (%s)", err, rec.Body.String())
		}
		if resp.Code != 20000 {
			t.Fatalf("code = %d, want 20000", resp.Code)
		}
		return resp.Data
	}

	// Both OIDC and token_login enabled, along with disable_register
	conf.OIDC.Enabled = true
	conf.OIDC.TokenLogin = true
	conf.OIDC.Issuer = "https://www.hamptt.com/"
	conf.OIDC.ClientID = "nrl"
	conf.OIDC.ClientSecret = "secret"
	conf.OIDC.RedirectURL = "https://nrl.example/user/oidc/callback"
	conf.OIDC.ButtonName = "HAM ID"
	conf.System.DisableRegister = true
	data := query()
	if data["enabled"] != true || data["token_login"] != true || data["issuer"] != "https://www.hamptt.com" || data["button_name"] != "HAM ID" || data["disable_register"] != true {
		t.Fatalf("unexpected enabled config: %+v", data)
	}

	// Token login requires client_secret; missing secret disables token_login while OIDC can remain enabled
	conf.OIDC.ClientSecret = ""
	conf.System.DisableRegister = false
	data = query()
	if data["enabled"] != true || data["token_login"] != false || data["issuer"] != "https://www.hamptt.com" || data["disable_register"] != false {
		t.Fatalf("missing client_secret should disable token_login: %+v", data)
	}

	// Token-only mode (no redirect_url) keeps enabled=false, token_login=true, and exposes issuer
	conf.OIDC.ClientSecret = "secret"
	conf.OIDC.RedirectURL = ""
	data = query()
	if data["enabled"] != false || data["token_login"] != true || data["issuer"] != "https://www.hamptt.com" {
		t.Fatalf("token-only config mismatch: %+v", data)
	}

	// Disabled completely: neither enabled nor token_login, issuer omitted
	conf.OIDC.Enabled = false
	data = query()
	if data["enabled"] != false || data["token_login"] != false {
		t.Fatalf("disabled config mismatch: %+v", data)
	}
	if _, hasIssuer := data["issuer"]; hasIssuer {
		t.Fatalf("disabled config should not expose issuer: %+v", data)
	}
}
