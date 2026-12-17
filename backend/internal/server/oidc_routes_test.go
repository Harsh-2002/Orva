package server

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/database"
)

var (
	serverOIDCKeyOnce sync.Once
	serverOIDCKey     *rsa.PrivateKey
	serverOIDCIPs     atomic.Int64
)

func serverOIDCIP() string {
	n := serverOIDCIPs.Add(1)
	return fmt.Sprintf("203.0.113.%d:%d", (n/250)%250+1, 1000+n%50000)
}

func serverOIDCJWT(t *testing.T, key *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	h, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": "test-key"})
	c, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	input := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(c)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

type serverOIDCMock struct {
	server *httptest.Server
	issuer string
	key    *rsa.PrivateKey

	mu    sync.Mutex
	nonce string
}

func newServerOIDCMock(t *testing.T) *serverOIDCMock {
	t.Helper()
	serverOIDCKeyOnce.Do(func() {
		var err error
		serverOIDCKey, err = rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
	})
	m := &serverOIDCMock{key: serverOIDCKey}
	mux := http.NewServeMux()
	m.server = httptest.NewServer(mux)
	m.issuer = m.server.URL
	t.Cleanup(m.server.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                m.issuer,
			"authorization_endpoint":                m.issuer + "/authorize",
			"token_endpoint":                        m.issuer + "/token",
			"jwks_uri":                              m.issuer + "/jwks",
			"scopes_supported":                      []string{"openid", "profile", "email", "groups"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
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
		_ = r.ParseForm()
		m.mu.Lock()
		nonce := m.nonce
		m.mu.Unlock()
		now := time.Now()
		claims := map[string]any{
			"iss":                m.issuer,
			"sub":                "server-subject",
			"aud":                "orva",
			"exp":                now.Add(time.Minute).Unix(),
			"iat":                now.Add(-time.Second).Unix(),
			"nonce":              nonce,
			"email":              "server-user@example.com",
			"preferred_username": "server-user",
			"groups":             []string{"admins"},
			"azp":                "orva",
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "access-token",
			"token_type":   "Bearer",
			"expires_in":   300,
			"id_token":     serverOIDCJWT(t, m.key, claims),
		})
	})
	return m
}

func (m *serverOIDCMock) setNonce(nonce string) {
	m.mu.Lock()
	m.nonce = nonce
	m.mu.Unlock()
}

func routerRequest(t *testing.T, router http.Handler, method, target string, body string, headers map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Host = "orva.example"
	req.RemoteAddr = serverOIDCIP()
	if target != "" && (strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://")) {
		parsed, err := url.Parse(target)
		if err != nil {
			t.Fatal(err)
		}
		req.URL = parsed
		req.Host = parsed.Host
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func beginOIDCRouteFlow(t *testing.T, router http.Handler, redirect string) (string, string, *http.Cookie) {
	t.Helper()
	w := routerRequest(t, router, http.MethodGet,
		"/api/v1/auth/oidc/login?redirect="+url.QueryEscape(redirect), "",
		map[string]string{"X-Forwarded-Proto": "https"})
	if w.Code != http.StatusFound {
		t.Fatalf("login start: %d %s", w.Code, w.Body.String())
	}
	location, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	q := location.Query()
	var flowCookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if strings.HasPrefix(c.Name, "orva_oidc_") && c.Value != "" {
			flowCookie = c
		}
	}
	if q.Get("state") == "" || q.Get("nonce") == "" || flowCookie == nil {
		t.Fatalf("incomplete login start: %s cookies=%v", location.String(), w.Result().Cookies())
	}
	return q.Get("state"), q.Get("nonce"), flowCookie
}

func completeOIDCRouteFlow(t *testing.T, router http.Handler, state string, flowCookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	return routerRequest(t, router, http.MethodGet,
		"/api/v1/auth/oidc/callback?"+url.Values{"state": {state}, "code": {"code-1"}}.Encode(), "",
		map[string]string{"X-Forwarded-Proto": "https"}, flowCookie)
}

func TestLegacyOIDCRouteWiringAndOAuthAuthorizeResume(t *testing.T) {
	tc := newTestServer(t)
	router := tc.srv.router
	mock := newServerOIDCMock(t)
	if _, err := tc.srv.db.CreateUser("local-admin", "correct-horse-battery"); err != nil {
		t.Fatal(err)
	}

	// Register an MCP OAuth client so /oauth/authorize redirects an
	// unauthenticated browser to /web/login?redirect=<original>.
	verifier := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRST0123456789-_"
	challengeSum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(challengeSum[:])
	reg := routerRequest(t, router, http.MethodPost, "/register",
		`{"client_name":"OIDC Resume Client","redirect_uris":["http://127.0.0.1:54321/cb"],"token_endpoint_auth_method":"none","scope":"read invoke"}`,
		map[string]string{"Content-Type": "application/json"})
	if reg.Code != http.StatusCreated {
		t.Fatalf("register: %d %s", reg.Code, reg.Body.String())
	}
	var registered struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(reg.Body.Bytes(), &registered); err != nil {
		t.Fatal(err)
	}
	original := "/oauth/authorize?response_type=code&client_id=" + url.QueryEscape(registered.ClientID) +
		"&redirect_uri=" + url.QueryEscape("http://127.0.0.1:54321/cb") +
		"&code_challenge=" + url.QueryEscape(challenge) + "&code_challenge_method=S256&state=xyz&scope=" +
		url.QueryEscape("read invoke") + "&resource=" + url.QueryEscape("http://example.com/mcp")
	unauth := routerRequest(t, router, http.MethodGet, original, "", nil)
	if unauth.Code != http.StatusFound {
		t.Fatalf("unauthenticated authorize: %d %s", unauth.Code, unauth.Body.String())
	}
	loginLoc, err := url.Parse(unauth.Header().Get("Location"))
	if err != nil || loginLoc.Path != "/web/login" || loginLoc.Query().Get("redirect") != original {
		t.Fatalf("authorize login bounce: %q", unauth.Header().Get("Location"))
	}

	// Configure OIDC through the admin settings route using an admin API key.
	putBody := fmt.Sprintf(`{"enabled":true,"display_name":"Pocket ID","issuer":%q,"client_id":"orva","client_secret":"client-secret","scopes":["openid","profile","email","groups"],"allowed_groups":["admins"],"expected_revision":0}`, mock.issuer)
	put := routerRequest(t, router, http.MethodPut, "/api/v1/settings/oidc", putBody,
		map[string]string{"X-Orva-API-Key": tc.apiKey})
	if put.Code != http.StatusOK || put.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("settings PUT: %d %s", put.Code, put.Body.String())
	}
	if strings.Contains(put.Body.String(), "client-secret") || strings.Contains(put.Body.String(), "encrypted") {
		t.Fatalf("settings leaked secret: %s", put.Body.String())
	}
	get := routerRequest(t, router, http.MethodGet, "/api/v1/settings/oidc", "",
		map[string]string{"X-Orva-API-Key": tc.apiKey})
	if get.Code != http.StatusOK || !strings.Contains(get.Body.String(), `"has_client_secret":true`) {
		t.Fatalf("settings GET: %d %s", get.Code, get.Body.String())
	}

	// Session-authenticated OIDC settings mutations require exact same-origin.
	localUser, err := tc.srv.db.AuthenticateUser("local-admin", "correct-horse-battery")
	if err != nil {
		t.Fatal(err)
	}
	localSession, err := tc.srv.db.CreateSession(localUser.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	sessionCookie := &http.Cookie{Name: "session_token", Value: localSession.Token}
	testNoOrigin := routerRequest(t, router, http.MethodPost, "/api/v1/settings/oidc/test",
		`{"issuer":"`+mock.issuer+`"}`, nil, sessionCookie)
	if testNoOrigin.Code != http.StatusForbidden {
		t.Fatalf("session settings test without Origin: %d %s", testNoOrigin.Code, testNoOrigin.Body.String())
	}
	testWrongOrigin := routerRequest(t, router, http.MethodPost, "/api/v1/settings/oidc/test",
		`{"issuer":"`+mock.issuer+`"}`, map[string]string{"Origin": "https://evil.example"}, sessionCookie)
	if testWrongOrigin.Code != http.StatusForbidden {
		t.Fatalf("session settings test with wrong Origin: %d", testWrongOrigin.Code)
	}
	testGoodOrigin := routerRequest(t, router, http.MethodPost, "/api/v1/settings/oidc/test",
		`{"issuer":"`+mock.issuer+`"}`, map[string]string{"Origin": "http://orva.example"}, sessionCookie)
	if testGoodOrigin.Code != http.StatusOK {
		t.Fatalf("session settings test with exact Origin: %d %s", testGoodOrigin.Code, testGoodOrigin.Body.String())
	}

	// OIDC login preserves the /oauth/authorize redirect and resumes there.
	state, nonce, flowCookie := beginOIDCRouteFlow(t, router, original)
	mock.setNonce(nonce)
	callback := completeOIDCRouteFlow(t, router, state, flowCookie)
	if callback.Code != http.StatusFound || callback.Header().Get("Location") != original {
		t.Fatalf("OIDC callback did not resume authorize: %d %q", callback.Code, callback.Header().Get("Location"))
	}
	var oidcSession *http.Cookie
	for _, c := range callback.Result().Cookies() {
		if c.Name == "session_token" && c.Value != "" {
			oidcSession = c
		}
	}
	if oidcSession == nil || !oidcSession.Secure || !oidcSession.HttpOnly || oidcSession.SameSite != http.SameSiteLaxMode {
		t.Fatalf("OIDC session cookie attributes: %+v", oidcSession)
	}
	resumed := routerRequest(t, router, http.MethodGet, original, "",
		map[string]string{"X-Forwarded-Proto": "https"}, oidcSession)
	if resumed.Code != http.StatusOK || !strings.Contains(resumed.Body.String(), "OIDC Resume Client") {
		t.Fatalf("resumed authorize: %d %s", resumed.Code, resumed.Body.String())
	}
}

func TestLegacyOIDCSettingsRouteTierAndSessionContext(t *testing.T) {
	tc := newTestServer(t)
	router := tc.srv.router
	mock := newServerOIDCMock(t)
	if _, err := tc.srv.db.CreateUser("local-admin2", "correct-horse-battery"); err != nil {
		t.Fatal(err)
	}
	// Read/write-only keys cannot touch OIDC settings.
	writeOnly := "orva_oidc_write_only_fixture_key_1234567890"
	hash := sha256.Sum256([]byte(writeOnly))
	if err := tc.srv.db.InsertAPIKey(&database.APIKey{
		ID: "key_oidc_write_only", Name: "write-only", KeyHash: hexEncode(hash[:]), Permissions: `["read","write"]`,
	}); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodPost} {
		target := "/api/v1/settings/oidc"
		body := `{}`
		if method == http.MethodPost {
			target += "/test"
		}
		w := routerRequest(t, router, method, target, body, map[string]string{"X-Orva-API-Key": writeOnly})
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s %s with non-admin key: %d", method, target, w.Code)
		}
	}
	if got := requiredPermission(http.MethodGet, "/api/v1/settings/oidc"); got != "admin" {
		t.Fatalf("legacy tier = %q", got)
	}
	if got := requiredPermission(http.MethodPost, "/api/v1/settings/oidc/test"); got != "admin" {
		t.Fatalf("legacy test tier = %q", got)
	}
	// Admin API key succeeds without Origin; body valid disabled config.
	body := fmt.Sprintf(`{"enabled":false,"display_name":"SSO","issuer":%q,"client_id":"orva","client_secret":"s3cret","scopes":["openid","profile","email","groups"],"allowed_groups":[],"expected_revision":0}`, mock.issuer)
	w := routerRequest(t, router, http.MethodPut, "/api/v1/settings/oidc", body,
		map[string]string{"X-Orva-API-Key": tc.apiKey})
	if w.Code != http.StatusOK {
		t.Fatalf("admin key put: %d %s", w.Code, w.Body.String())
	}
}

func hexEncode(data []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, len(data)*2)
	for i, b := range data {
		out[i*2] = digits[b>>4]
		out[i*2+1] = digits[b&0xf]
	}
	return string(out)
}
