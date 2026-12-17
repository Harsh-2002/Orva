package oidcrp

import (
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockOIDC struct {
	server *httptest.Server
	key    *rsa.PrivateKey
	mu     sync.Mutex
	issuer string

	discoveryOverride func(map[string]any)
	tokenHandler      func(w http.ResponseWriter, r *http.Request)
	tokenRequests     int
	lastTokenForm     url.Values
	lastBasicID       string
	lastBasicSecret   string
	idTokenToReturn   func() string
}

func newMockOIDC(t *testing.T, key *rsa.PrivateKey) *mockOIDC {
	t.Helper()
	m := &mockOIDC{key: key}
	mux := http.NewServeMux()
	m.server = httptest.NewServer(mux)
	m.issuer = m.server.URL
	t.Cleanup(m.server.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		doc := map[string]any{
			"issuer":                                m.issuer,
			"authorization_endpoint":                m.issuer + "/authorize",
			"token_endpoint":                        m.issuer + "/token",
			"jwks_uri":                              m.issuer + "/jwks",
			"end_session_endpoint":                  m.issuer + "/logout",
			"scopes_supported":                      []string{"openid", "profile", "email", "groups"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
		}
		m.mu.Lock()
		override := m.discoveryOverride
		m.mu.Unlock()
		if override != nil {
			override(doc)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(doc)
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		n := base64.RawURLEncoding.EncodeToString(m.key.PublicKey.N.Bytes())
		e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(m.key.PublicKey.E)).Bytes())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "RSA", "kid": "test-key", "use": "sig", "alg": "RS256", "n": n, "e": e,
			}},
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.tokenRequests++
		_ = r.ParseForm()
		m.lastTokenForm = r.PostForm
		m.lastBasicID, m.lastBasicSecret, _ = r.BasicAuth()
		handler := m.tokenHandler
		idTokenFn := m.idTokenToReturn
		m.mu.Unlock()
		if handler != nil {
			handler(w, r)
			return
		}
		token := ""
		if idTokenFn != nil {
			token = idTokenFn()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "access-token-value",
			"token_type":   "Bearer",
			"expires_in":   300,
			"id_token":     token,
		})
	})
	return m
}

func b64(data []byte) string { return base64.RawURLEncoding.EncodeToString(data) }

func signRSAJWT(t *testing.T, key *rsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	h, err := json.Marshal(header)
	if err != nil {
		t.Fatal(err)
	}
	c, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signingInput := b64(h) + "." + b64(c)
	sum := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return signingInput + "." + b64(sig)
}

func validClaims(issuer string) map[string]any {
	now := time.Now()
	return map[string]any{
		"iss":                issuer,
		"sub":                "subject-1",
		"aud":                "orva",
		"exp":                now.Add(time.Minute).Unix(),
		"iat":                now.Add(-time.Second).Unix(),
		"nonce":              "expected-nonce",
		"email":              "user@example.com",
		"preferred_username": "user",
		"groups":             []string{"admins"},
		"azp":                "orva",
	}
}

func TestValidateIssuer(t *testing.T) {
	for _, good := range []string{
		"https://auth.example.com",
		"https://auth.example.com/path",
		"http://localhost:8080",
		"http://127.0.0.1:8080",
		"http://[::1]:8080",
	} {
		if err := ValidateIssuer(good); err != nil {
			t.Errorf("ValidateIssuer(%q) = %v", good, err)
		}
	}
	for _, bad := range []string{
		"", "http://auth.example.com", "https://user:pass@auth.example.com",
		"https://auth.example.com?x=1", "https://auth.example.com#frag",
		"https://auth.example.com/\n", "auth.example.com", "javascript:alert(1)",
		"https://auth.example.com/" + strings.Repeat("a", 2100),
	} {
		if err := ValidateIssuer(bad); !errors.Is(err, ErrInvalidIssuer) {
			t.Errorf("ValidateIssuer(%q) = %v, want ErrInvalidIssuer", bad, err)
		}
	}
}

func TestDiscoverAndEndpointValidation(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	m := newMockOIDC(t, key)
	provider, err := Discover(t.Context(), m.issuer)
	if err != nil {
		t.Fatal(err)
	}
	meta := provider.Metadata()
	if meta.Issuer != m.issuer || meta.AuthorizationEndpoint != m.issuer+"/authorize" ||
		meta.TokenEndpoint != m.issuer+"/token" || meta.JWKSURI != m.issuer+"/jwks" ||
		meta.EndSessionEndpoint != m.issuer+"/logout" || len(meta.ScopesSupported) != 4 {
		t.Fatalf("unexpected metadata: %+v", meta)
	}

	cases := []struct {
		name   string
		change func(map[string]any)
	}{
		{"issuer mismatch", func(doc map[string]any) { doc["issuer"] = "https://other.example" }},
		{"http authorization endpoint", func(doc map[string]any) {
			doc["authorization_endpoint"] = "http://auth.example.com/authorize"
		}},
		{"http token endpoint", func(doc map[string]any) {
			doc["token_endpoint"] = "http://auth.example.com/token"
		}},
		{"http jwks uri", func(doc map[string]any) {
			doc["jwks_uri"] = "http://auth.example.com/jwks"
		}},
		{"relative jwks uri", func(doc map[string]any) { doc["jwks_uri"] = "/jwks" }},
		{"userinfo endpoint", func(doc map[string]any) {
			doc["authorization_endpoint"] = "https://user@auth.example.com/authorize"
		}},
		{"http end session endpoint", func(doc map[string]any) {
			doc["end_session_endpoint"] = "http://auth.example.com/logout"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m.mu.Lock()
			m.discoveryOverride = tc.change
			m.mu.Unlock()
			defer func() {
				m.mu.Lock()
				m.discoveryOverride = nil
				m.mu.Unlock()
			}()
			if _, err := Discover(t.Context(), m.issuer); err == nil {
				t.Fatal("Discover accepted invalid discovery metadata")
			}
		})
	}

	t.Run("redirect rejected", func(t *testing.T) {
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer": "http://127.0.0.1", "authorization_endpoint": "http://127.0.0.1/a",
				"token_endpoint": "http://127.0.0.1/t", "jwks_uri": "http://127.0.0.1/j",
			})
		}))
		defer target.Close()
		redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/.well-known/openid-configuration", http.StatusFound)
		}))
		defer redirecting.Close()
		if _, err := Discover(t.Context(), redirecting.URL); !errors.Is(err, ErrRedirectRejected) {
			t.Fatalf("Discover redirect error = %v, want ErrRedirectRejected", err)
		}
	})
}

func TestVerifyIDTokenStrictness(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	m := newMockOIDC(t, key)
	provider, err := Discover(t.Context(), m.issuer)
	if err != nil {
		t.Fatal(err)
	}
	header := map[string]any{"alg": "RS256", "typ": "JWT", "kid": "test-key"}
	valid := signRSAJWT(t, key, header, validClaims(m.issuer))
	claims, err := provider.VerifyIDToken(t.Context(), valid, "orva", "expected-nonce")
	if err != nil {
		t.Fatal(err)
	}
	if claims.Subject != "subject-1" || claims.Email != "user@example.com" ||
		claims.PreferredUsername != "user" || !claims.GroupsValid ||
		len(claims.Groups) != 1 || claims.Groups[0] != "admins" {
		t.Fatalf("unexpected claims: %+v", claims)
	}
	t.Run("small nbf clock skew accepted", func(t *testing.T) {
		payload := validClaims(m.issuer)
		payload["nbf"] = time.Now().Add(30 * time.Second).Unix()
		raw := signRSAJWT(t, key, header, payload)
		if _, err := provider.VerifyIDToken(t.Context(), raw, "orva", "expected-nonce"); err != nil {
			t.Fatalf("VerifyIDToken rejected token within clock-skew leeway: %v", err)
		}
	})

	cases := []struct {
		name   string
		mutate func(map[string]any)
		nonce  string
	}{
		{"nonce mismatch", func(map[string]any) {}, "wrong-nonce"},
		{"nonce claim mismatch", func(c map[string]any) { c["nonce"] = "other" }, "expected-nonce"},
		{"audience mismatch", func(c map[string]any) { c["aud"] = "other-client" }, "expected-nonce"},
		{"issuer mismatch", func(c map[string]any) { c["iss"] = "https://other.example" }, "expected-nonce"},
		{"expired", func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() }, "expected-nonce"},
		{"not before future", func(c map[string]any) { c["nbf"] = time.Now().Add(10 * time.Minute).Unix() }, "expected-nonce"},
		{"empty subject", func(c map[string]any) { c["sub"] = "" }, "expected-nonce"},
		{"azp mismatch", func(c map[string]any) { c["azp"] = "other-client" }, "expected-nonce"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := validClaims(m.issuer)
			tc.mutate(payload)
			raw := signRSAJWT(t, key, header, payload)
			if _, err := provider.VerifyIDToken(t.Context(), raw, "orva", tc.nonce); err == nil {
				t.Fatal("VerifyIDToken accepted invalid token")
			}
		})
	}

	t.Run("algorithm none and HMAC rejected", func(t *testing.T) {
		payload := validClaims(m.issuer)
		for _, alg := range []string{"none", "HS256"} {
			header := map[string]any{"alg": alg, "typ": "JWT"}
			h, _ := json.Marshal(header)
			c, _ := json.Marshal(payload)
			input := b64(h) + "." + b64(c)
			sig := ""
			if alg == "HS256" {
				mac := hmac.New(sha256.New, []byte("secret"))
				mac.Write([]byte(input))
				sig = b64(mac.Sum(nil))
			}
			if _, err := provider.VerifyIDToken(t.Context(), input+"."+sig, "orva", "expected-nonce"); err == nil {
				t.Fatalf("VerifyIDToken accepted alg %s", alg)
			}
		}
	})

	t.Run("bad signature rejected", func(t *testing.T) {
		otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		raw := signRSAJWT(t, otherKey, header, validClaims(m.issuer))
		if _, err := provider.VerifyIDToken(t.Context(), raw, "orva", "expected-nonce"); err == nil {
			t.Fatal("VerifyIDToken accepted token signed by wrong key")
		}
	})

	for _, tc := range []struct {
		name     string
		value    any
		present  bool
		wantGood bool
	}{
		{"missing groups", nil, false, false},
		{"null groups", nil, true, false},
		{"string groups", "admins", true, false},
		{"mixed groups", []any{"admins", 1}, true, false},
		{"empty groups", []string{}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := validClaims(m.issuer)
			delete(payload, "groups")
			if tc.present {
				payload["groups"] = tc.value
			}
			raw := signRSAJWT(t, key, header, payload)
			got, err := provider.VerifyIDToken(t.Context(), raw, "orva", "expected-nonce")
			if err != nil {
				t.Fatalf("VerifyIDToken failed token with %s groups: %v", tc.name, err)
			}
			if got.GroupsValid != tc.wantGood {
				t.Fatalf("GroupsValid = %v, want %v (present=%v)", got.GroupsValid, tc.wantGood, got.GroupsPresent)
			}
		})
	}
}

func TestExchangeCodeUsesBasicAuthPKCEAndExactRedirect(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	m := newMockOIDC(t, key)
	provider, err := Discover(t.Context(), m.issuer)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.idTokenToReturn = func() string {
		return signRSAJWT(t, key, map[string]any{"alg": "RS256", "kid": "test-key"}, validClaims(m.issuer))
	}
	m.mu.Unlock()
	token, err := provider.ExchangeCode(t.Context(), "orva", "client-secret", "https://orva.example/api/v1/auth/oidc/callback", "code-1", "verifier-1")
	if err != nil {
		t.Fatal(err)
	}
	if IDTokenFromToken(token) == "" {
		t.Fatal("ID token missing from exchange")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tokenRequests != 1 || m.lastBasicID != "orva" || m.lastBasicSecret != "client-secret" {
		t.Fatalf("basic auth = %q/%q requests=%d", m.lastBasicID, m.lastBasicSecret, m.tokenRequests)
	}
	if m.lastTokenForm.Get("code") != "code-1" || m.lastTokenForm.Get("code_verifier") != "verifier-1" ||
		m.lastTokenForm.Get("redirect_uri") != "https://orva.example/api/v1/auth/oidc/callback" ||
		m.lastTokenForm.Get("grant_type") != "authorization_code" {
		t.Fatalf("unexpected token form: %v", m.lastTokenForm)
	}
	if _, ok := m.lastTokenForm["client_secret"]; ok {
		t.Fatalf("client secret sent in form body instead of Basic auth: %v", m.lastTokenForm)
	}
}

func TestAuthCodeURL(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	m := newMockOIDC(t, key)
	provider, err := Discover(t.Context(), m.issuer)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := provider.AuthCodeURL("orva", "https://orva.example/api/v1/auth/oidc/callback",
		[]string{"openid", "groups"}, "state value", "nonce", "challenge")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := parsed.Query()
	for key, want := range map[string]string{
		"response_type": "code", "client_id": "orva",
		"redirect_uri": "https://orva.example/api/v1/auth/oidc/callback",
		"scope":        "openid groups", "state": "state value", "nonce": "nonce",
		"code_challenge": "challenge", "code_challenge_method": "S256",
	} {
		if got := q.Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if !strings.HasPrefix(raw, m.issuer+"/authorize?") {
		t.Fatalf("auth URL = %s", raw)
	}
}
