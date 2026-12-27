package handlers

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	authpkg "github.com/Harsh-2002/Orva/backend/internal/auth"
	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/backend/internal/secrets"
)

var (
	oidcTestKeysOnce sync.Once
	oidcTestKeyA     *rsa.PrivateKey
	oidcTestKeyB     *rsa.PrivateKey
	testIPCounter    atomic.Int64
)

func oidcTestKeys(t *testing.T) (*rsa.PrivateKey, *rsa.PrivateKey) {
	t.Helper()
	oidcTestKeysOnce.Do(func() {
		var err error
		oidcTestKeyA, err = rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		oidcTestKeyB, err = rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
	})
	return oidcTestKeyA, oidcTestKeyB
}

func oidcTestIP() string {
	n := testIPCounter.Add(1)
	return fmt.Sprintf("198.51.%d.%d:1234", (n/250)%250+1, n%250+1)
}

func oidcTestJWT(t *testing.T, key *rsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	h, err := json.Marshal(header)
	if err != nil {
		t.Fatal(err)
	}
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

type oidcMockProvider struct {
	t      *testing.T
	server *httptest.Server
	issuer string
	key    *rsa.PrivateKey
	altKey *rsa.PrivateKey

	mu            sync.Mutex
	discoveryDown bool
	tokenStatus   int
	omitIDToken   bool
	signKey       *rsa.PrivateKey
	claims        map[string]any
	tokenDelay    time.Duration
	tokenRequests int
	lastBasicID   string
	lastBasicPass string
	lastForm      url.Values
}

func newOIDCMockProvider(t *testing.T) *oidcMockProvider {
	t.Helper()
	keyA, keyB := oidcTestKeys(t)
	m := &oidcMockProvider{t: t, key: keyA, altKey: keyB}
	mux := http.NewServeMux()
	m.server = httptest.NewServer(mux)
	m.issuer = m.server.URL
	t.Cleanup(m.server.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		down := m.discoveryDown
		m.mu.Unlock()
		if down {
			http.Error(w, "discovery unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                m.issuer,
			"authorization_endpoint":                m.issuer + "/authorize",
			"token_endpoint":                        m.issuer + "/token",
			"jwks_uri":                              m.issuer + "/jwks",
			"end_session_endpoint":                  m.issuer + "/logout",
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
		basicID, basicPass, _ := r.BasicAuth()
		m.mu.Lock()
		m.tokenRequests++
		m.lastBasicID = basicID
		m.lastBasicPass = basicPass
		m.lastForm = cloneValues(r.PostForm)
		status := m.tokenStatus
		omit := m.omitIDToken
		signKey := m.signKey
		claims := m.claims
		delay := m.tokenDelay
		m.mu.Unlock()
		if delay > 0 {
			time.Sleep(delay)
		}
		if status != 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant"})
			return
		}
		if signKey == nil {
			signKey = m.key
		}
		body := map[string]any{
			"access_token": "access-token",
			"token_type":   "Bearer",
			"expires_in":   300,
		}
		if !omit {
			copied := make(map[string]any, len(claims))
			for k, v := range claims {
				copied[k] = v
			}
			body["id_token"] = oidcTestJWT(m.t, signKey, map[string]any{"alg": "RS256", "typ": "JWT", "kid": "test-key"}, copied)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	})
	return m
}

func cloneValues(v url.Values) url.Values {
	out := make(url.Values, len(v))
	for key, vals := range v {
		out[key] = append([]string(nil), vals...)
	}
	return out
}

func (m *oidcMockProvider) setDiscoveryDown(down bool) {
	m.mu.Lock()
	m.discoveryDown = down
	m.mu.Unlock()
}

func (m *oidcMockProvider) setClaims(claims map[string]any) {
	m.mu.Lock()
	m.claims = claims
	m.mu.Unlock()
}

func (m *oidcMockProvider) setTokenStatus(status int) {
	m.mu.Lock()
	m.tokenStatus = status
	m.mu.Unlock()
}

func (m *oidcMockProvider) setOmitIDToken(omit bool) {
	m.mu.Lock()
	m.omitIDToken = omit
	m.mu.Unlock()
}

func (m *oidcMockProvider) setSignKey(key *rsa.PrivateKey) {
	m.mu.Lock()
	m.signKey = key
	m.mu.Unlock()
}

func (m *oidcMockProvider) setTokenDelay(delay time.Duration) {
	m.mu.Lock()
	m.tokenDelay = delay
	m.mu.Unlock()
}

func (m *oidcMockProvider) exchangeSnapshot() (int, string, string, url.Values) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tokenRequests, m.lastBasicID, m.lastBasicPass, cloneValues(m.lastForm)
}

func saveOIDCProviderConfig(t *testing.T, db *database.Database, sm *secrets.Manager, enabled bool, issuer, secret string, groups []string) *database.OIDCProviderConfig {
	t.Helper()
	cfg, err := db.GetOIDCProviderConfig()
	if err != nil {
		t.Fatal(err)
	}
	encrypted := cfg.ClientSecretEncrypted
	if secret != "" {
		encrypted, err = sm.EncryptValue(secret)
		if err != nil {
			t.Fatal(err)
		}
	}
	cfg.Enabled = enabled
	cfg.DisplayName = "Pocket ID"
	cfg.Issuer = issuer
	cfg.ClientID = "orva"
	cfg.ClientSecretEncrypted = encrypted
	cfg.Scopes = append([]string(nil), database.DefaultOIDCScopes...)
	cfg.AllowedGroups = append([]string{}, groups...)
	_, rev, err := db.SaveOIDCProviderConfig(context.Background(), cfg.Revision, cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Revision = rev
	return cfg
}

func newOIDCTestEnv(t *testing.T, createAdmin bool) (*database.Database, *secrets.Manager, *OIDCHandler, *oidcMockProvider) {
	t.Helper()
	db := newTestDB(t)
	sm := secrets.New(db, t.TempDir())
	authH := &AuthHandler{DB: db}
	h := &OIDCHandler{AuthHandler: authH, Secrets: sm}
	if createAdmin {
		if _, err := db.CreateUser("admin", "correct-horse-battery"); err != nil {
			t.Fatal(err)
		}
	}
	return db, sm, h, newOIDCMockProvider(t)
}

type startedOIDCFlow struct {
	state       string
	nonce       string
	binding     string
	cookieName  string
	cookieValue string
	redirectURI string
	verifier    string
	challenge   string
	revision    int64
	location    *url.URL
}

func startOIDCFlow(t *testing.T, h *OIDCHandler, sm *secrets.Manager, redirect string) startedOIDCFlow {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/login?redirect="+url.QueryEscape(redirect), nil)
	req.Host = "orva.example"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.RemoteAddr = oidcTestIP()
	w := httptest.NewRecorder()
	h.Login(w, req)
	if w.Code != http.StatusFound {
		t.Fatalf("login start status=%d body=%s", w.Code, w.Body.String())
	}
	location, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	q := location.Query()
	state := q.Get("state")
	if state == "" || q.Get("nonce") == "" || q.Get("code_challenge") == "" {
		t.Fatalf("login redirect missing params: %s", location.String())
	}
	if q.Get("response_type") != "code" || q.Get("client_id") != "orva" ||
		q.Get("code_challenge_method") != "S256" ||
		q.Get("redirect_uri") != "https://orva.example/api/v1/auth/oidc/callback" ||
		q.Get("scope") != "openid profile email groups" {
		t.Fatalf("unexpected authorization request params: %v", q)
	}
	stateHash := sha256HexString(state)
	cookieName := oidcFlowCookieName(stateHash)
	if len(cookieName) != len("orva_oidc_")+16 {
		t.Fatalf("flow cookie name = %q", cookieName)
	}
	var flowCookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieName {
			flowCookie = c
			break
		}
	}
	if flowCookie == nil || flowCookie.Value == "" || !flowCookie.HttpOnly || !flowCookie.Secure ||
		flowCookie.SameSite != http.SameSiteLaxMode || flowCookie.Path != "/api/v1/auth/oidc/callback" ||
		flowCookie.MaxAge != 600 {
		t.Fatalf("unexpected flow cookie: %+v", flowCookie)
	}
	var (
		browserHash, nonce, encryptedVerifier, redirectTo, redirectURI string
		revision                                                       int64
	)
	if err := h.DB.ReadDB().QueryRow(`
		SELECT browser_hash, nonce, code_verifier_encrypted, redirect_to, redirect_uri, config_revision
		FROM oidc_auth_requests WHERE state_hash = ?`, stateHash).
		Scan(&browserHash, &nonce, &encryptedVerifier, &redirectTo, &redirectURI, &revision); err != nil {
		t.Fatalf("stored flow row: %v", err)
	}
	if browserHash != sha256HexString(flowCookie.Value) || nonce != q.Get("nonce") ||
		redirectURI != q.Get("redirect_uri") || redirectTo != redirect {
		t.Fatalf("stored flow mismatch: browser=%q nonce=%q redirect=%q uri=%q", browserHash, nonce, redirectTo, redirectURI)
	}
	verifier, err := sm.DecryptValue(encryptedVerifier)
	if err != nil {
		t.Fatal(err)
	}
	if pkceS256Challenge(verifier) != q.Get("code_challenge") {
		t.Fatal("PKCE challenge does not match encrypted verifier")
	}
	return startedOIDCFlow{
		state: state, nonce: nonce, binding: flowCookie.Value, cookieName: cookieName,
		cookieValue: flowCookie.Value, redirectURI: redirectURI, verifier: verifier,
		challenge: q.Get("code_challenge"), revision: revision, location: location,
	}
}

func oidcCallbackRequest(t *testing.T, h *OIDCHandler, flow *startedOIDCFlow, params url.Values) *httptest.ResponseRecorder {
	t.Helper()
	if params == nil {
		params = url.Values{}
	}
	if flow != nil {
		if params.Get("state") == "" {
			params.Set("state", flow.state)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?"+params.Encode(), nil)
	req.Host = "orva.example"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.RemoteAddr = oidcTestIP()
	if flow != nil && flow.cookieName != "" && flow.cookieValue != "" {
		req.AddCookie(&http.Cookie{Name: flow.cookieName, Value: flow.cookieValue})
	}
	w := httptest.NewRecorder()
	h.Callback(w, req)
	return w
}

func oidcClaims(issuer, nonce string) map[string]any {
	now := time.Now()
	return map[string]any{
		"iss":                issuer,
		"sub":                "subject-1",
		"aud":                "orva",
		"exp":                now.Add(time.Minute).Unix(),
		"iat":                now.Add(-time.Second).Unix(),
		"nonce":              nonce,
		"email":              "user@example.com",
		"preferred_username": "user",
		"groups":             []string{"admins"},
		"azp":                "orva",
	}
}

func hasCookieNamed(cookies []*http.Cookie, name string, empty bool) bool {
	for _, c := range cookies {
		if c.Name == name && (!empty || c.Value == "") {
			return true
		}
	}
	return false
}

func TestOIDCLoginCallbackFlowAndProvisioning(t *testing.T) {
	db, sm, h, mock := newOIDCTestEnv(t, true)
	saveOIDCProviderConfig(t, db, sm, true, mock.issuer, "client-secret", []string{"admins"})
	flow := startOIDCFlow(t, h, sm, "/functions/foo")
	mock.setClaims(oidcClaims(mock.issuer, flow.nonce))
	w := oidcCallbackRequest(t, h, &flow, url.Values{"code": {"auth-code-1"}})
	if w.Code != http.StatusFound {
		t.Fatalf("callback status=%d body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Location"); got != "/web/functions/foo" {
		t.Fatalf("callback redirect = %q", got)
	}
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("callback headers = %v", w.Header())
	}
	cookies := w.Result().Cookies()
	if !hasCookieNamed(cookies, flow.cookieName, true) {
		t.Fatalf("flow cookie was not cleared: %+v", cookies)
	}
	var session *http.Cookie
	for _, c := range cookies {
		if c.Name == "session_token" {
			session = c
		}
	}
	if session == nil || session.Value == "" || !session.Secure || !session.HttpOnly ||
		session.SameSite != http.SameSiteLaxMode || session.Path != "/" {
		t.Fatalf("session cookie = %+v", session)
	}
	user, err := db.GetSessionUser(session.Value)
	if err != nil {
		t.Fatal(err)
	}
	if user.PasswordUsable || user.Username != "user" {
		t.Fatalf("unexpected OIDC session user: %+v", user)
	}
	identity, err := db.GetOIDCIdentity(mock.issuer, "subject-1")
	if err != nil || identity.UserID != user.ID || identity.Email != "user@example.com" {
		t.Fatalf("identity: %+v err=%v", identity, err)
	}
	requests, basicID, basicPass, form := mock.exchangeSnapshot()
	if requests != 1 || basicID != "orva" || basicPass != "client-secret" {
		t.Fatalf("token exchange auth: requests=%d id=%q secret=%q", requests, basicID, basicPass)
	}
	if form.Get("code") != "auth-code-1" || form.Get("redirect_uri") != flow.redirectURI ||
		form.Get("grant_type") != "authorization_code" || pkceS256Challenge(form.Get("code_verifier")) != flow.challenge {
		t.Fatalf("unexpected token form: %v", form)
	}
	if _, ok := form["client_secret"]; ok {
		t.Fatalf("client secret leaked into form body: %v", form)
	}
	var count int
	if err := db.ReadDB().QueryRow(`SELECT COUNT(*) FROM oidc_auth_requests`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("flow row count = %d err=%v", count, err)
	}

	// Duplicate callback is rejected without a second token exchange or session.
	dup := oidcCallbackRequest(t, h, &flow, url.Values{"code": {"auth-code-1"}})
	if dup.Code != http.StatusFound || !strings.Contains(dup.Header().Get("Location"), "oidc_error=state_invalid") {
		t.Fatalf("duplicate callback: %d %s", dup.Code, dup.Header().Get("Location"))
	}
	if !hasCookieNamed(dup.Result().Cookies(), flow.cookieName, true) {
		t.Fatalf("duplicate callback did not clear its flow cookie: %+v", dup.Result().Cookies())
	}
	if requestsAfter, _, _, _ := mock.exchangeSnapshot(); requestsAfter != 1 {
		t.Fatalf("duplicate callback reached token endpoint: %d calls", requestsAfter)
	}
	for _, c := range dup.Result().Cookies() {
		if c.Name == "session_token" {
			t.Fatal("duplicate callback set a session cookie")
		}
	}
	var sessions int
	if err := db.ReadDB().QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&sessions); err != nil || sessions != 1 {
		t.Fatalf("session count = %d err=%v", sessions, err)
	}
}

func TestOIDCCallbackReusesStoredRedirectURI(t *testing.T) {
	db, sm, h, mock := newOIDCTestEnv(t, true)
	saveOIDCProviderConfig(t, db, sm, true, mock.issuer, "client-secret", []string{"admins"})
	flow := startOIDCFlow(t, h, sm, "/settings")
	mock.setClaims(oidcClaims(mock.issuer, flow.nonce))
	params := url.Values{"state": {flow.state}, "code": {"code-from-callback-host"}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?"+params.Encode(), nil)
	req.Host = "internal.example:8443"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.RemoteAddr = oidcTestIP()
	req.AddCookie(&http.Cookie{Name: flow.cookieName, Value: flow.cookieValue})
	w := httptest.NewRecorder()
	h.Callback(w, req)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/web/settings" {
		t.Fatalf("callback with different request host: %d %q", w.Code, w.Header().Get("Location"))
	}
	_, _, _, form := mock.exchangeSnapshot()
	if form.Get("redirect_uri") != flow.redirectURI || flow.redirectURI != "https://orva.example/api/v1/auth/oidc/callback" {
		t.Fatalf("token exchange redirect_uri=%q stored=%q", form.Get("redirect_uri"), flow.redirectURI)
	}
}

func TestOIDCParallelIndependentFlows(t *testing.T) {
	db, sm, h, mock := newOIDCTestEnv(t, true)
	saveOIDCProviderConfig(t, db, sm, true, mock.issuer, "client-secret", []string{"admins"})
	flowA := startOIDCFlow(t, h, sm, "/functions/a")
	flowB := startOIDCFlow(t, h, sm, "/functions/b")
	if flowA.cookieName == flowB.cookieName || flowA.state == flowB.state || flowA.nonce == flowB.nonce {
		t.Fatal("parallel flows reused state, nonce, or flow cookie name")
	}
	mock.setClaims(oidcClaims(mock.issuer, flowA.nonce))
	w := oidcCallbackRequest(t, h, &flowA, url.Values{"code": {"code-a"}})
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/web/functions/a" {
		t.Fatalf("flow A callback: %d %q", w.Code, w.Header().Get("Location"))
	}
	mock.setClaims(oidcClaims(mock.issuer, flowB.nonce))
	w = oidcCallbackRequest(t, h, &flowB, url.Values{"code": {"code-b"}})
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/web/functions/b" {
		t.Fatalf("flow B callback: %d %q", w.Code, w.Header().Get("Location"))
	}
	var remaining int
	if err := db.ReadDB().QueryRow(`SELECT COUNT(*) FROM oidc_auth_requests`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("remaining flow rows = %d err=%v", remaining, err)
	}
}

func TestOIDCLoginStartErrorsSanitizeAndRateLimit(t *testing.T) {
	db, sm, h, mock := newOIDCTestEnv(t, false)
	// Unconfigured config redirects safely and preserves safe redirect.
	req := httptest.NewRequest(http.MethodGet, "https://orva.example/api/v1/auth/oidc/login?redirect="+url.QueryEscape("/oauth/authorize?client_id=x&state=y"), nil)
	req.RemoteAddr = oidcTestIP()
	w := httptest.NewRecorder()
	h.Login(w, req)
	if w.Code != http.StatusFound {
		t.Fatalf("status=%d", w.Code)
	}
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if loc.Path != "/web/login" || loc.Query().Get("oidc_error") != "not_configured" ||
		loc.Query().Get("redirect") != "/oauth/authorize?client_id=x&state=y" {
		t.Fatalf("unexpected disabled login redirect: %s", loc.String())
	}
	if len(w.Result().Cookies()) != 0 {
		t.Fatalf("disabled login set cookies: %+v", w.Result().Cookies())
	}

	// Malicious redirect is replaced with '/', never echoed.
	req = httptest.NewRequest(http.MethodGet, "https://orva.example/api/v1/auth/oidc/login?redirect="+url.QueryEscape("//evil.example/x"), nil)
	req.RemoteAddr = oidcTestIP()
	w = httptest.NewRecorder()
	h.Login(w, req)
	loc, _ = url.Parse(w.Header().Get("Location"))
	if strings.Contains(loc.String(), "evil") || loc.Query().Get("redirect") != "/" {
		t.Fatalf("malicious redirect not sanitized: %s", loc.String())
	}

	// Enabled config still requires a usable local password administrator.
	saveOIDCProviderConfig(t, db, sm, true, mock.issuer, "client-secret", []string{"admins"})
	req = httptest.NewRequest(http.MethodGet, "https://orva.example/api/v1/auth/oidc/login?redirect=/settings", nil)
	req.RemoteAddr = oidcTestIP()
	w = httptest.NewRecorder()
	h.Login(w, req)
	loc, _ = url.Parse(w.Header().Get("Location"))
	if loc.Query().Get("oidc_error") != "not_configured" || loc.Query().Get("redirect") != "/settings" {
		t.Fatalf("missing local admin redirect: %s", loc.String())
	}

	// With a local admin, discovery failure redirects unavailable and cleans the flow row.
	if _, err := db.CreateUser("admin", "correct-horse-battery"); err != nil {
		t.Fatal(err)
	}
	mock.setDiscoveryDown(true)
	req = httptest.NewRequest(http.MethodGet, "https://orva.example/api/v1/auth/oidc/login?redirect=/settings", nil)
	req.RemoteAddr = oidcTestIP()
	w = httptest.NewRecorder()
	h.Login(w, req)
	loc, _ = url.Parse(w.Header().Get("Location"))
	if loc.Query().Get("oidc_error") != "unavailable" || loc.Query().Get("redirect") != "/settings" {
		t.Fatalf("discovery failure redirect: %s", loc.String())
	}
	var rows int
	if err := db.ReadDB().QueryRow(`SELECT COUNT(*) FROM oidc_auth_requests`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("flow rows after discovery failure = %d err=%v", rows, err)
	}

	// Separate limiter throttles start attempts per client IP.
	req = httptest.NewRequest(http.MethodGet, "https://orva.example/api/v1/auth/oidc/login", nil)
	req.RemoteAddr = "203.0.113.77:4321"
	got429 := false
	for i := 0; i < 20; i++ {
		w = httptest.NewRecorder()
		h.Login(w, req)
		if w.Code == http.StatusTooManyRequests {
			got429 = true
			break
		}
	}
	if !got429 {
		t.Fatal("OIDC login start was never rate limited")
	}
}

func TestOIDCBrowserFlowRequiresHTTPS(t *testing.T) {
	h := &OIDCHandler{}
	for _, tc := range []struct {
		name   string
		path   string
		handle http.HandlerFunc
		want   string
	}{
		{"start", "/api/v1/auth/oidc/login?redirect=/settings", h.Login, "/web/login?oidc_error=https_required&redirect=%2Fsettings"},
		{"callback", "/api/v1/auth/oidc/callback?state=example", h.Callback, "/web/login?oidc_error=https_required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			tc.handle(w, httptest.NewRequest(http.MethodGet, "http://orva.example"+tc.path, nil))
			if w.Code != http.StatusFound || w.Header().Get("Location") != tc.want || len(w.Result().Cookies()) != 0 {
				t.Fatalf("unexpected plaintext response: status=%d, location=%q, cookies=%d",
					w.Code, w.Header().Get("Location"), len(w.Result().Cookies()))
			}
		})
	}
}

func TestOIDCCallbackStateCookieExpiryProviderErrors(t *testing.T) {
	db, sm, h, mock := newOIDCTestEnv(t, true)
	saveOIDCProviderConfig(t, db, sm, true, mock.issuer, "client-secret", []string{"admins"})
	mock.setClaims(oidcClaims(mock.issuer, "placeholder"))

	// Wrong cookie value does not consume the row; correct callback still works.
	flow := startOIDCFlow(t, h, sm, "/settings")
	mock.setClaims(oidcClaims(mock.issuer, flow.nonce))
	wrong := flow
	wrong.cookieValue = "wrong-binding"
	w := oidcCallbackRequest(t, h, &wrong, url.Values{"code": {"c1"}})
	if !strings.Contains(w.Header().Get("Location"), "oidc_error=state_invalid") {
		t.Fatalf("wrong cookie redirect: %s", w.Header().Get("Location"))
	}
	if !hasCookieNamed(w.Result().Cookies(), flow.cookieName, true) {
		t.Fatalf("wrong-cookie callback did not clear its flow cookie: %+v", w.Result().Cookies())
	}
	w = oidcCallbackRequest(t, h, &flow, url.Values{"code": {"c1"}})
	if got := w.Header().Get("Location"); got != "/web/settings" {
		t.Fatalf("correct callback after wrong cookie: %q", got)
	}

	// Expired flow fails and is deleted by the next login start cleanup.
	expired := startOIDCFlow(t, h, sm, "/settings")
	if _, err := db.WriteDB().Exec(`UPDATE oidc_auth_requests SET expires_at = ? WHERE state_hash = ?`,
		time.Now().Add(-time.Hour).UTC(), sha256HexString(expired.state)); err != nil {
		t.Fatal(err)
	}
	w = oidcCallbackRequest(t, h, &expired, url.Values{"code": {"c2"}})
	if !strings.Contains(w.Header().Get("Location"), "oidc_error=state_invalid") {
		t.Fatalf("expired callback redirect: %s", w.Header().Get("Location"))
	}
	cleanupReq := httptest.NewRequest(http.MethodGet, "https://orva.example/api/v1/auth/oidc/login?redirect=/settings", nil)
	cleanupReq.RemoteAddr = oidcTestIP()
	cleanupW := httptest.NewRecorder()
	h.Login(cleanupW, cleanupReq)
	if cleanupW.Code != http.StatusFound || strings.Contains(cleanupW.Header().Get("Location"), "oidc_error=") {
		t.Fatalf("cleanup login start: %d %s", cleanupW.Code, cleanupW.Header().Get("Location"))
	}
	var oldRows int
	if err := db.ReadDB().QueryRow(`SELECT COUNT(*) FROM oidc_auth_requests WHERE state_hash = ?`,
		sha256HexString(expired.state)).Scan(&oldRows); err != nil || oldRows != 0 {
		t.Fatalf("expired row was not cleaned on login start: %d err=%v", oldRows, err)
	}

	// Provider errors consume the flow and preserve safe redirect.
	deniedFlow := startOIDCFlow(t, h, sm, "/functions/bar")
	w = oidcCallbackRequest(t, h, &deniedFlow, url.Values{"error": {"access_denied"}})
	loc, _ := url.Parse(w.Header().Get("Location"))
	if loc.Query().Get("oidc_error") != "denied" || loc.Query().Get("redirect") != "/functions/bar" {
		t.Fatalf("denied redirect: %s", loc.String())
	}
	errorFlow := startOIDCFlow(t, h, sm, "/functions/baz")
	w = oidcCallbackRequest(t, h, &errorFlow, url.Values{"error": {"server_error"}})
	loc, _ = url.Parse(w.Header().Get("Location"))
	if loc.Query().Get("oidc_error") != "provider_error" || loc.Query().Get("redirect") != "/functions/baz" {
		t.Fatalf("provider error redirect: %s", loc.String())
	}
	noCookieFlow := startOIDCFlow(t, h, sm, "/x")
	noCookieFlow.cookieValue = ""
	w = oidcCallbackRequest(t, h, &noCookieFlow, url.Values{"error": {"access_denied"}})
	if !strings.Contains(w.Header().Get("Location"), "oidc_error=state_invalid") {
		t.Fatalf("provider error without cookie redirect: %s", w.Header().Get("Location"))
	}
}

func TestOIDCCallbackParallelDuplicate(t *testing.T) {
	db, sm, h, mock := newOIDCTestEnv(t, true)
	saveOIDCProviderConfig(t, db, sm, true, mock.issuer, "client-secret", []string{"admins"})
	flow := startOIDCFlow(t, h, sm, "/settings")
	mock.setClaims(oidcClaims(mock.issuer, flow.nonce))
	mock.setTokenDelay(100 * time.Millisecond)

	start := make(chan struct{})
	results := make([]*httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			results[idx] = oidcCallbackRequest(t, h, &flow, url.Values{"code": {"parallel-code"}})
		}(i)
	}
	close(start)
	wg.Wait()
	successes, invalid := 0, 0
	for _, rec := range results {
		loc := rec.Header().Get("Location")
		if loc == "/web/settings" {
			successes++
		} else if strings.Contains(loc, "oidc_error=state_invalid") {
			invalid++
		} else {
			t.Fatalf("unexpected callback redirect: %d %q", rec.Code, loc)
		}
	}
	if successes != 1 || invalid != 1 {
		t.Fatalf("parallel callbacks successes=%d invalid=%d", successes, invalid)
	}
	if exchanges, _, _, _ := mock.exchangeSnapshot(); exchanges != 1 {
		t.Fatalf("parallel callbacks reached token endpoint %d times, want 1", exchanges)
	}
	var sessions, identities int
	if err := db.ReadDB().QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if err := db.ReadDB().QueryRow(`SELECT COUNT(*) FROM oidc_identities`).Scan(&identities); err != nil {
		t.Fatal(err)
	}
	if sessions != 1 || identities != 1 {
		t.Fatalf("sessions=%d identities=%d, want 1/1", sessions, identities)
	}
}

func TestOIDCCallbackVerificationAndPolicyMatrix(t *testing.T) {
	cases := []struct {
		name     string
		setup    func(t *testing.T, db *database.Database, sm *secrets.Manager, mock *oidcMockProvider, flow startedOIDCFlow, adminID int64)
		params   func(flow startedOIDCFlow) url.Values
		wantCode string
	}{
		{
			name: "nonce",
			setup: func(t *testing.T, _ *database.Database, _ *secrets.Manager, mock *oidcMockProvider, flow startedOIDCFlow, _ int64) {
				c := oidcClaims(mock.issuer, "wrong-nonce")
				mock.setClaims(c)
			},
			wantCode: "token_invalid",
		},
		{
			name: "audience",
			setup: func(t *testing.T, _ *database.Database, _ *secrets.Manager, mock *oidcMockProvider, flow startedOIDCFlow, _ int64) {
				c := oidcClaims(mock.issuer, flow.nonce)
				c["aud"] = "another-client"
				mock.setClaims(c)
			},
			wantCode: "token_invalid",
		},
		{
			name: "issuer",
			setup: func(t *testing.T, _ *database.Database, _ *secrets.Manager, mock *oidcMockProvider, flow startedOIDCFlow, _ int64) {
				c := oidcClaims("https://evil.example", flow.nonce)
				mock.setClaims(c)
			},
			wantCode: "token_invalid",
		},
		{
			name: "expired",
			setup: func(t *testing.T, _ *database.Database, _ *secrets.Manager, mock *oidcMockProvider, flow startedOIDCFlow, _ int64) {
				c := oidcClaims(mock.issuer, flow.nonce)
				c["exp"] = time.Now().Add(-time.Minute).Unix()
				mock.setClaims(c)
			},
			wantCode: "token_invalid",
		},
		{
			name: "not before",
			setup: func(t *testing.T, _ *database.Database, _ *secrets.Manager, mock *oidcMockProvider, flow startedOIDCFlow, _ int64) {
				c := oidcClaims(mock.issuer, flow.nonce)
				c["nbf"] = time.Now().Add(10 * time.Minute).Unix()
				mock.setClaims(c)
			},
			wantCode: "token_invalid",
		},
		{
			name: "azp",
			setup: func(t *testing.T, _ *database.Database, _ *secrets.Manager, mock *oidcMockProvider, flow startedOIDCFlow, _ int64) {
				c := oidcClaims(mock.issuer, flow.nonce)
				c["azp"] = "other-client"
				mock.setClaims(c)
			},
			wantCode: "token_invalid",
		},
		{
			name: "signature",
			setup: func(t *testing.T, _ *database.Database, _ *secrets.Manager, mock *oidcMockProvider, flow startedOIDCFlow, _ int64) {
				mock.setClaims(oidcClaims(mock.issuer, flow.nonce))
				mock.setSignKey(mock.altKey)
			},
			wantCode: "token_invalid",
		},
		{
			name: "missing id token",
			setup: func(t *testing.T, _ *database.Database, _ *secrets.Manager, mock *oidcMockProvider, flow startedOIDCFlow, _ int64) {
				mock.setClaims(oidcClaims(mock.issuer, flow.nonce))
				mock.setOmitIDToken(true)
			},
			wantCode: "token_invalid",
		},
		{
			name: "exchange failure",
			setup: func(t *testing.T, _ *database.Database, _ *secrets.Manager, mock *oidcMockProvider, flow startedOIDCFlow, _ int64) {
				mock.setClaims(oidcClaims(mock.issuer, flow.nonce))
				mock.setTokenStatus(http.StatusBadRequest)
			},
			wantCode: "exchange_failed",
		},
		{
			name: "groups missing",
			setup: func(t *testing.T, _ *database.Database, _ *secrets.Manager, mock *oidcMockProvider, flow startedOIDCFlow, _ int64) {
				c := oidcClaims(mock.issuer, flow.nonce)
				delete(c, "groups")
				mock.setClaims(c)
			},
			wantCode: "not_allowed",
		},
		{
			name: "groups malformed",
			setup: func(t *testing.T, _ *database.Database, _ *secrets.Manager, mock *oidcMockProvider, flow startedOIDCFlow, _ int64) {
				c := oidcClaims(mock.issuer, flow.nonce)
				c["groups"] = "admins"
				mock.setClaims(c)
			},
			wantCode: "not_allowed",
		},
		{
			name: "groups mismatch",
			setup: func(t *testing.T, _ *database.Database, _ *secrets.Manager, mock *oidcMockProvider, flow startedOIDCFlow, _ int64) {
				c := oidcClaims(mock.issuer, flow.nonce)
				c["groups"] = []string{"other-group"}
				mock.setClaims(c)
			},
			wantCode: "not_allowed",
		},
		{
			name: "config disabled after start",
			setup: func(t *testing.T, db *database.Database, sm *secrets.Manager, mock *oidcMockProvider, flow startedOIDCFlow, _ int64) {
				cfg, err := db.GetOIDCProviderConfig()
				if err != nil {
					t.Fatal(err)
				}
				cfg.Enabled = false
				if _, rev, err := db.SaveOIDCProviderConfig(context.Background(), cfg.Revision, cfg); err != nil {
					t.Fatal(err)
				} else {
					cfg.Revision = rev
				}
				mock.setClaims(oidcClaims(mock.issuer, flow.nonce))
			},
			wantCode: "state_invalid",
		},
		{
			name: "config revision changed after start",
			setup: func(t *testing.T, db *database.Database, _ *secrets.Manager, mock *oidcMockProvider, flow startedOIDCFlow, _ int64) {
				cfg, err := db.GetOIDCProviderConfig()
				if err != nil {
					t.Fatal(err)
				}
				cfg.DisplayName = "Renamed"
				if _, rev, err := db.SaveOIDCProviderConfig(context.Background(), cfg.Revision, cfg); err != nil {
					t.Fatal(err)
				} else {
					cfg.Revision = rev
				}
				mock.setClaims(oidcClaims(mock.issuer, flow.nonce))
			},
			wantCode: "state_invalid",
		},
		{
			name: "discovery unavailable at callback",
			setup: func(t *testing.T, _ *database.Database, _ *secrets.Manager, mock *oidcMockProvider, flow startedOIDCFlow, _ int64) {
				mock.setClaims(oidcClaims(mock.issuer, flow.nonce))
				mock.setDiscoveryDown(true)
			},
			wantCode: "unavailable",
		},
		{
			name: "local admin prerequisite before provisioning",
			setup: func(t *testing.T, db *database.Database, _ *secrets.Manager, mock *oidcMockProvider, flow startedOIDCFlow, _ int64) {
				if _, err := db.WriteDB().Exec(`UPDATE users SET password_usable = 0`); err != nil {
					t.Fatal(err)
				}
				mock.setClaims(oidcClaims(mock.issuer, flow.nonce))
			},
			wantCode: "not_configured",
		},
		{
			name: "issuer query mismatch",
			setup: func(t *testing.T, _ *database.Database, _ *secrets.Manager, mock *oidcMockProvider, flow startedOIDCFlow, _ int64) {
				mock.setClaims(oidcClaims(mock.issuer, flow.nonce))
			},
			params: func(flow startedOIDCFlow) url.Values {
				return url.Values{"code": {"c"}, "iss": {"https://other.example"}}
			},
			wantCode: "state_invalid",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, sm, h, mock := newOIDCTestEnv(t, true)
			saveOIDCProviderConfig(t, db, sm, true, mock.issuer, "client-secret", []string{"admins"})
			flow := startOIDCFlow(t, h, sm, "/settings")
			mock.setClaims(oidcClaims(mock.issuer, flow.nonce))
			adminID := int64(1)
			if tc.setup != nil {
				tc.setup(t, db, sm, mock, flow, adminID)
			}
			params := url.Values{"code": {"test-code"}}
			if tc.params != nil {
				params = tc.params(flow)
				if params.Get("state") == "" {
					params.Set("state", flow.state)
				}
			}
			w := oidcCallbackRequest(t, h, &flow, params)
			if w.Code != http.StatusFound {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			loc, err := url.Parse(w.Header().Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			if got := loc.Query().Get("oidc_error"); got != tc.wantCode {
				t.Fatalf("oidc_error = %q, want %q (location %s)", got, tc.wantCode, loc.String())
			}
			if loc.Query().Get("redirect") != "/settings" {
				t.Fatalf("safe redirect not preserved: %s", loc.String())
			}
			for _, c := range w.Result().Cookies() {
				if c.Name == "session_token" {
					t.Fatal("failed callback set a session cookie")
				}
			}
			var identities int
			if err := db.ReadDB().QueryRow(`SELECT COUNT(*) FROM oidc_identities`).Scan(&identities); err != nil {
				t.Fatal(err)
			}
			if identities != 0 {
				t.Fatalf("failed callback provisioned %d identities", identities)
			}
		})
	}

	// Existing identities can log in even if no usable local admin remains.
	t.Run("existing identity with no usable local admin", func(t *testing.T) {
		db, sm, h, mock := newOIDCTestEnv(t, true)
		saveOIDCProviderConfig(t, db, sm, true, mock.issuer, "client-secret", []string{"admins"})
		flow1 := startOIDCFlow(t, h, sm, "/settings")
		mock.setClaims(oidcClaims(mock.issuer, flow1.nonce))
		w := oidcCallbackRequest(t, h, &flow1, url.Values{"code": {"first"}})
		if w.Header().Get("Location") != "/web/settings" {
			t.Fatalf("first login redirect: %q", w.Header().Get("Location"))
		}
		if _, err := db.WriteDB().Exec(`UPDATE users SET password_usable = 0`); err != nil {
			t.Fatal(err)
		}
		flow2 := startOIDCFlowExistingWithoutAdmin(t, h, sm, mock)
		mock.setClaims(oidcClaims(mock.issuer, flow2.nonce))
		w = oidcCallbackRequest(t, h, &flow2, url.Values{"code": {"second"}})
		if w.Header().Get("Location") != "/web/settings" {
			t.Fatalf("existing identity login with no local admin: %q", w.Header().Get("Location"))
		}
	})
}

// startOIDCFlowExistingWithoutAdmin bypasses the login-start local-admin gate
// by inserting a flow directly so the callback path for an existing identity
// can be exercised after all password users become unusable.
func startOIDCFlowExistingWithoutAdmin(t *testing.T, h *OIDCHandler, sm *secrets.Manager, mock *oidcMockProvider) startedOIDCFlow {
	t.Helper()
	cfg, err := h.DB.GetOIDCProviderConfig()
	if err != nil {
		t.Fatal(err)
	}
	state, _ := randomURLToken(32)
	nonce, _ := randomURLToken(32)
	verifier, _ := randomURLToken(32)
	binding, _ := randomURLToken(32)
	encrypted, err := sm.EncryptValue(verifier)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.DB.InsertOIDCAuthRequest(context.Background(), &database.OIDCAuthRequest{
		StateHash: sha256HexString(state), BrowserHash: sha256HexString(binding), Nonce: nonce,
		CodeVerifierEncrypted: encrypted, RedirectTo: "/settings",
		RedirectURI:    "https://orva.example/api/v1/auth/oidc/callback",
		ConfigRevision: cfg.Revision, ExpiresAt: time.Now().UTC().Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	return startedOIDCFlow{
		state: state, nonce: nonce, binding: binding,
		cookieName: oidcFlowCookieName(sha256HexString(state)), cookieValue: binding,
		redirectURI: "https://orva.example/api/v1/auth/oidc/callback", verifier: verifier,
	}
}

func apiKeyContextRequest(method, target string, body io.Reader) *http.Request {
	req := httptest.NewRequest(method, target, body)
	ctx := authpkg.WithAuthSource(req.Context(), authpkg.AuthSourceAPIKey)
	return req.WithContext(ctx)
}

func sessionContextRequest(method, target string, body io.Reader, origin string) *http.Request {
	req := httptest.NewRequest(method, target, body)
	req.Host = "orva.example"
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	ctx := authpkg.WithAuthSource(req.Context(), authpkg.AuthSourceSession)
	return req.WithContext(ctx)
}

func TestOIDCSettingsAPI(t *testing.T) {
	t.Run("get defaults and validation", func(t *testing.T) {
		_, _, h, mock := newOIDCTestEnv(t, true)
		invalidated := 0
		h.InvalidateSession = func(string) { invalidated++ }
		req := apiKeyContextRequest(http.MethodGet, "/api/v1/settings/oidc", nil)
		req.Host = "orva.example"
		req.Header.Set("X-Forwarded-Proto", "https")
		w := httptest.NewRecorder()
		h.GetSettings(w, req)
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("GET settings: %d %v", w.Code, w.Header())
		}
		var resp map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp["enabled"] != false || resp["display_name"] != database.DefaultOIDCDisplayName ||
			resp["has_client_secret"] != false || resp["revision"] != float64(0) ||
			resp["callback_url"] != "https://orva.example/api/v1/auth/oidc/callback" {
			t.Fatalf("unexpected default settings: %v", resp)
		}
		if _, ok := resp["client_secret"]; ok {
			t.Fatal("GET returned client_secret")
		}

		// Missing/mismatched trusted auth source or session origin is denied.
		noSource := httptest.NewRequest(http.MethodPut, "/api/v1/settings/oidc", strings.NewReader(`{}`))
		w = httptest.NewRecorder()
		h.PutSettings(w, noSource)
		if w.Code != http.StatusForbidden {
			t.Fatalf("PUT without auth source: %d", w.Code)
		}
		for _, origin := range []string{"", "https://evil.example"} {
			bad := sessionContextRequest(http.MethodPut, "/api/v1/settings/oidc", strings.NewReader(`{}`), origin)
			w = httptest.NewRecorder()
			h.PutSettings(w, bad)
			if w.Code != http.StatusForbidden || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("PUT session origin %q: %d %v", origin, w.Code, w.Header())
			}
		}

		// Strict JSON and business validation never mutate stored config.
		badBodies := []struct {
			body string
			want int
		}{
			{`{"enabled":false,"unknown":1}`, 400},
			{`{} {}`, 400},
			{`{"enabled":false,"display_name":"X","issuer":"` + mock.issuer + `","client_id":"orva","client_secret":"s","expected_revision":1}`, 409},
			{`{"enabled":false,"display_name":"X","issuer":"` + mock.issuer + `","client_id":"orva","client_secret":"s"}`, 400},
			{`{"enabled":false,"display_name":"X","issuer":"http://plain.example","client_id":"orva","client_secret":"s","expected_revision":0}`, 400},
			{`{"enabled":false,"display_name":"` + strings.Repeat("a", 65) + `","issuer":"` + mock.issuer + `","client_id":"orva","client_secret":"s","expected_revision":0}`, 400},
			{`{"enabled":false,"display_name":"X","issuer":"` + mock.issuer + `","client_id":"orva","client_secret":"s","scopes":["profile"],"expected_revision":0}`, 400},
			{`{"enabled":false,"display_name":"X","issuer":"` + mock.issuer + `","client_id":"orva","client_secret":"s","scopes":["openid"],"allowed_groups":["admins"],"expected_revision":0}`, 400},
			{`{"enabled":true,"display_name":"X","issuer":"` + mock.issuer + `","client_id":"orva","client_secret":"s","scopes":["openid","groups"],"expected_revision":0}`, 400},
			{`{"enabled":true,"display_name":"X","issuer":"` + mock.issuer + `","client_id":"orva","client_secret":"s","scopes":["openid","groups"],"allowed_groups":["admins"],"expected_revision":0}`, 502},
			{`{"enabled":false,"display_name":"X","issuer":"` + mock.issuer + `","client_id":"orva","scopes":["openid"],"expected_revision":0}`, 400},
		}
		mock.setDiscoveryDown(true)
		for i, tc := range badBodies {
			req := apiKeyContextRequest(http.MethodPut, "/api/v1/settings/oidc", strings.NewReader(tc.body))
			w := httptest.NewRecorder()
			h.PutSettings(w, req)
			if w.Code != tc.want {
				t.Fatalf("bad body %d: status %d want %d body=%s", i, w.Code, tc.want, w.Body.String())
			}
			if tc.want == 502 && !strings.Contains(w.Body.String(), "OIDC_DISCOVERY_FAILED") {
				t.Fatalf("discovery failure code missing: %s", w.Body.String())
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("bad body %d missing no-store", i)
			}
		}
		mock.setDiscoveryDown(false)
		if invalidated != 0 {
			t.Fatal("invalid settings request revoked sessions")
		}
	})

	t.Run("enable secret preservation conflict and revocation", func(t *testing.T) {
		db, sm, h, mock := newOIDCTestEnv(t, true)
		var mu sync.Mutex
		var invalidated []string
		h.InvalidateSession = func(token string) {
			mu.Lock()
			invalidated = append(invalidated, token)
			mu.Unlock()
		}
		req := sessionContextRequest(http.MethodPut, "/api/v1/settings/oidc", strings.NewReader(
			`{"enabled":true,"display_name":"Pocket ID","issuer":"`+mock.issuer+`","client_id":"orva","client_secret":"super-secret","scopes":["openid","profile","email","groups"],"allowed_groups":["admins"],"expected_revision":0}`),
			"https://orva.example")
		req.Host = "orva.example"
		req.Header.Set("X-Forwarded-Proto", "https")
		w := httptest.NewRecorder()
		h.PutSettings(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("enable PUT: %d %s", w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "super-secret") || strings.Contains(w.Body.String(), "encrypted") {
			t.Fatalf("response leaked secret material: %s", w.Body.String())
		}
		var resp oidcSettingsResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if !resp.Enabled || resp.Revision != 1 || !resp.HasClientSecret || resp.DisplayName != "Pocket ID" ||
			resp.CallbackURL != "https://orva.example/api/v1/auth/oidc/callback" || len(resp.AllowedGroups) != 1 {
			t.Fatalf("unexpected PUT response: %+v", resp)
		}
		cfg, err := db.GetOIDCProviderConfig()
		if err != nil {
			t.Fatal(err)
		}
		plain, err := sm.DecryptValue(cfg.ClientSecretEncrypted)
		if err != nil || plain != "super-secret" {
			t.Fatalf("stored secret does not decrypt: %q %v", plain, err)
		}
		firstCiphertext := cfg.ClientSecretEncrypted

		oidcUser, err := db.GetOrCreateOIDCUser(context.Background(), cfg.Issuer, "settings-sub", "s@example.com", "settings-user")
		if err != nil {
			t.Fatal(err)
		}
		oidcSession, err := db.CreateSession(oidcUser.ID, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		admin, err := db.AuthenticateUser("admin", "correct-horse-battery")
		if err != nil {
			t.Fatal(err)
		}
		localSession, err := db.CreateSession(admin.ID, time.Hour)
		if err != nil {
			t.Fatal(err)
		}

		// Display-name-only edit preserves secret bytes and does not revoke.
		req = apiKeyContextRequest(http.MethodPut, "/api/v1/settings/oidc", strings.NewReader(
			`{"enabled":true,"display_name":"Renamed","issuer":"`+mock.issuer+`","client_id":"orva","client_secret":"","scopes":["openid","profile","email","groups"],"allowed_groups":["admins"],"expected_revision":1}`))
		w = httptest.NewRecorder()
		h.PutSettings(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("display-only PUT: %d %s", w.Code, w.Body.String())
		}
		cfg, _ = db.GetOIDCProviderConfig()
		if cfg.ClientSecretEncrypted != firstCiphertext || cfg.Revision != 2 || cfg.DisplayName != "Renamed" {
			t.Fatalf("display-only edit changed secret or revision: %+v", cfg)
		}
		if _, err := db.GetSession(oidcSession.Token); err != nil {
			t.Fatal("display-only edit revoked OIDC session")
		}
		if len(invalidated) != 0 {
			t.Fatalf("display-only edit invalidated cache: %v", invalidated)
		}

		// Auth-affecting edit revokes OIDC sessions and evicts cache entries.
		req = apiKeyContextRequest(http.MethodPut, "/api/v1/settings/oidc", strings.NewReader(
			`{"enabled":true,"display_name":"Renamed","issuer":"`+mock.issuer+`","client_id":"orva","client_secret":"","scopes":["openid","profile","email","groups"],"allowed_groups":["different-admins"],"expected_revision":2}`))
		w = httptest.NewRecorder()
		h.PutSettings(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("auth-affecting PUT: %d %s", w.Code, w.Body.String())
		}
		if _, err := db.GetSession(oidcSession.Token); err == nil {
			t.Fatal("auth-affecting edit did not revoke OIDC session")
		}
		if _, err := db.GetSession(localSession.Token); err != nil {
			t.Fatal("auth-affecting edit revoked local session")
		}
		mu.Lock()
		if len(invalidated) != 1 || invalidated[0] != oidcSession.Token {
			t.Fatalf("cache eviction tokens = %v", invalidated)
		}
		mu.Unlock()

		// Stale expected_revision conflicts with no partial write.
		req = apiKeyContextRequest(http.MethodPut, "/api/v1/settings/oidc", strings.NewReader(
			`{"enabled":true,"display_name":"Stale","issuer":"`+mock.issuer+`","client_id":"orva","client_secret":"","scopes":["openid","profile","email","groups"],"allowed_groups":["different-admins"],"expected_revision":2}`))
		w = httptest.NewRecorder()
		h.PutSettings(w, req)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "CONFLICT") {
			t.Fatalf("stale PUT: %d %s", w.Code, w.Body.String())
		}
		cfg, _ = db.GetOIDCProviderConfig()
		if cfg.DisplayName != "Renamed" || cfg.Revision != 3 {
			t.Fatalf("stale PUT changed config: %+v", cfg)
		}

		// Disabling requires no network availability and revokes OIDC sessions.
		oidcSession2, err := db.CreateSession(oidcUser.ID, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		req = apiKeyContextRequest(http.MethodPut, "/api/v1/settings/oidc", strings.NewReader(
			`{"enabled":false,"display_name":"Renamed","issuer":"https://unreachable.invalid","client_id":"orva","client_secret":"","scopes":["openid","profile","email","groups"],"allowed_groups":["different-admins"],"expected_revision":3}`))
		w = httptest.NewRecorder()
		h.PutSettings(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("disable PUT: %d %s", w.Code, w.Body.String())
		}
		if _, err := db.GetSession(oidcSession2.Token); err == nil {
			t.Fatal("disable did not revoke OIDC session")
		}
		// GET never exposes the stored secret or ciphertext.
		getReq := apiKeyContextRequest(http.MethodGet, "/api/v1/settings/oidc", nil)
		getW := httptest.NewRecorder()
		h.GetSettings(getW, getReq)
		if strings.Contains(getW.Body.String(), "super-secret") || strings.Contains(getW.Body.String(), "encrypted") {
			t.Fatalf("GET leaked secret material: %s", getW.Body.String())
		}
	})

	t.Run("discovery test endpoint", func(t *testing.T) {
		db, sm, h, mock := newOIDCTestEnv(t, true)
		saveOIDCProviderConfig(t, db, sm, false, mock.issuer, "stored-secret", nil)
		// Valid explicit issuer.
		req := sessionContextRequest(http.MethodPost, "/api/v1/settings/oidc/test",
			strings.NewReader(`{"issuer":"`+mock.issuer+`"}`), "https://orva.example")
		req.Header.Set("X-Forwarded-Proto", "https")
		w := httptest.NewRecorder()
		h.TestDiscovery(w, req)
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("test discovery: %d %s", w.Code, w.Body.String())
		}
		var meta map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &meta); err != nil {
			t.Fatal(err)
		}
		if meta["issuer"] != mock.issuer || meta["authorization_endpoint"] != mock.issuer+"/authorize" ||
			meta["token_endpoint"] != mock.issuer+"/token" || meta["jwks_uri"] != mock.issuer+"/jwks" ||
			meta["end_session_endpoint"] != mock.issuer+"/logout" {
			t.Fatalf("unexpected discovery metadata: %v", meta)
		}
		// Fallback to stored issuer when omitted.
		req = apiKeyContextRequest(http.MethodPost, "/api/v1/settings/oidc/test", strings.NewReader(`{}`))
		w = httptest.NewRecorder()
		h.TestDiscovery(w, req)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), mock.issuer) {
			t.Fatalf("stored issuer fallback: %d %s", w.Code, w.Body.String())
		}
		// Same-origin rule for session source.
		bad := sessionContextRequest(http.MethodPost, "/api/v1/settings/oidc/test", strings.NewReader(`{"issuer":"`+mock.issuer+`"}`), "")
		bad.Host = "orva.example"
		w = httptest.NewRecorder()
		h.TestDiscovery(w, bad)
		if w.Code != http.StatusForbidden {
			t.Fatalf("test discovery without origin: %d", w.Code)
		}
		// Validation and discovery failure mapping.
		for _, tc := range []struct {
			body string
			code int
		}{
			{`{"issuer":"http://plain.example"}`, http.StatusBadRequest},
			{`{"issuer":1}`, http.StatusBadRequest},
			{`{"unknown":true}`, http.StatusBadRequest},
		} {
			req := apiKeyContextRequest(http.MethodPost, "/api/v1/settings/oidc/test", strings.NewReader(tc.body))
			w := httptest.NewRecorder()
			h.TestDiscovery(w, req)
			if w.Code != tc.code {
				t.Fatalf("test discovery body %s: %d", tc.body, w.Code)
			}
		}
		mock.setDiscoveryDown(true)
		req = apiKeyContextRequest(http.MethodPost, "/api/v1/settings/oidc/test", strings.NewReader(`{"issuer":"`+mock.issuer+`"}`))
		w = httptest.NewRecorder()
		h.TestDiscovery(w, req)
		if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "OIDC_DISCOVERY_FAILED") {
			t.Fatalf("discovery failure: %d %s", w.Code, w.Body.String())
		}
	})
}

func TestLocalPasswordUsabilityBehavior(t *testing.T) {
	db, sm, h, mock := newOIDCTestEnv(t, true)
	admin, err := db.AuthenticateUser("admin", "correct-horse-battery")
	if err != nil {
		t.Fatal(err)
	}
	cfg := saveOIDCProviderConfig(t, db, sm, true, mock.issuer, "client-secret", []string{"admins"})
	oidcUser, err := db.GetOrCreateOIDCUser(context.Background(), cfg.Issuer, "sub-usability", "u@example.com", "oidc-only")
	if err != nil {
		t.Fatal(err)
	}
	oidcSession, err := db.CreateSession(oidcUser.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	adminSession, err := db.CreateSession(admin.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	// Status advertises enabled config; local login stays available.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/status", nil)
	w := httptest.NewRecorder()
	h.Status(w, req)
	var status map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status["oidc_enabled"] != true || status["oidc_display_name"] != "Pocket ID" || status["has_user"] != true {
		t.Fatalf("unexpected status: %v", status)
	}

	// Unusable account uses the same generic login path/response as unknown user.
	login := func(username, password string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login",
			strings.NewReader(`{"username":"`+username+`","password":"`+password+`"}`))
		req.RemoteAddr = oidcTestIP()
		w := httptest.NewRecorder()
		h.AuthHandler.Login(w, req)
		return w
	}
	badOIDC := login(oidcUser.Username, "anything-at-all")
	badUnknown := login("does-not-exist", "anything-at-all")
	if badOIDC.Code != http.StatusUnauthorized || badUnknown.Code != http.StatusUnauthorized ||
		badOIDC.Body.String() != badUnknown.Body.String() ||
		!strings.Contains(badOIDC.Body.String(), "INVALID_CREDENTIALS") {
		t.Fatalf("generic login mismatch: oidc=%d %s unknown=%d %s",
			badOIDC.Code, badOIDC.Body.String(), badUnknown.Code, badUnknown.Body.String())
	}
	if ok := login("admin", "correct-horse-battery"); ok.Code != http.StatusOK ||
		!strings.Contains(ok.Body.String(), `"password_usable":true`) {
		t.Fatalf("local login: %d %s", ok.Code, ok.Body.String())
	}

	// /auth/me exposes password_usable.
	me := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
		req.AddCookie(&http.Cookie{Name: "session_token", Value: token})
		w := httptest.NewRecorder()
		h.Me(w, req)
		return w
	}
	oidcMe := me(oidcSession.Token)
	adminMe := me(adminSession.Token)
	if oidcMe.Code != http.StatusOK || !strings.Contains(oidcMe.Body.String(), `"password_usable":false`) ||
		adminMe.Code != http.StatusOK || !strings.Contains(adminMe.Body.String(), `"password_usable":true`) {
		t.Fatalf("/auth/me usability: oidc=%s admin=%s", oidcMe.Body.String(), adminMe.Body.String())
	}

	// Change-password rejects unusable accounts with VALIDATION_ERROR.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/change-password",
		strings.NewReader(`{"old_password":"x","new_password":"long-enough-password"}`))
	req.AddCookie(&http.Cookie{Name: "session_token", Value: oidcSession.Token})
	w = httptest.NewRecorder()
	h.ChangePassword(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "VALIDATION_ERROR") {
		t.Fatalf("change-password OIDC: %d %s", w.Code, w.Body.String())
	}

	// Refresh rejects OIDC users and keeps their session untouched.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", nil)
	req.AddCookie(&http.Cookie{Name: "session_token", Value: oidcSession.Token})
	w = httptest.NewRecorder()
	h.Refresh(w, req)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "UNAUTHORIZED") {
		t.Fatalf("refresh OIDC: %d %s", w.Code, w.Body.String())
	}
	if _, err := db.GetSessionUser(oidcSession.Token); err != nil {
		t.Fatal("rejected refresh invalidated the OIDC session")
	}

	// If CreateSession fails, refresh leaves the old session valid and sets no new cookie.
	if _, err := db.WriteDB().Exec(`
		CREATE TRIGGER block_session_insert BEFORE INSERT ON sessions
		BEGIN SELECT RAISE(ABORT, 'blocked'); END`); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", nil)
	req.AddCookie(&http.Cookie{Name: "session_token", Value: adminSession.Token})
	w = httptest.NewRecorder()
	h.Refresh(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("refresh with create failure: %d %s", w.Code, w.Body.String())
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == "session_token" {
			t.Fatal("failed refresh set a session cookie")
		}
	}
	if _, err := db.GetSessionUser(adminSession.Token); err != nil {
		t.Fatal("failed refresh invalidated the old session")
	}
	if _, err := db.WriteDB().Exec(`DROP TRIGGER block_session_insert`); err != nil {
		t.Fatal(err)
	}
}

func TestOIDCRedirectHelpers(t *testing.T) {
	for _, good := range []string{"/", "/settings", "/oauth/authorize?client_id=x&state=y", "/web/settings#tab"} {
		if got := sanitizeOIDCRedirect(good); got != good {
			t.Errorf("sanitizeOIDCRedirect(%q) = %q", good, got)
		}
	}
	for _, bad := range []string{
		"", "https://evil.example", "//evil.example/x", "/\\evil", "/foo//bar",
		"/%2Fexample.test", "/%5Cexample.test", "/web/../settings", "/oauth/%2e%2e/settings",
		"/foo\x00bar", "/foo\nbar", "/" + strings.Repeat("a", 1025),
	} {
		if got := sanitizeOIDCRedirect(bad); got != "/" {
			t.Errorf("sanitizeOIDCRedirect(%q) = %q, want /", bad, got)
		}
	}
	for target, want := range map[string]string{
		"/":                    "/web/",
		"/settings":            "/web/settings",
		"/web":                 "/web",
		"/web/settings":        "/web/settings",
		"/oauth/authorize?x=1": "/oauth/authorize?x=1",
		"//evil.example":       "/web/",
		"/web/../settings":     "/web/",
		"/%6fauth/authorize":   "/web/%6fauth/authorize",
	} {
		if got := normalizeOIDCPostLoginRedirect(target); got != want {
			t.Errorf("normalizeOIDCPostLoginRedirect(%q) = %q, want %q", target, got, want)
		}
	}
}

func TestOIDCSettingsRequiresSecretsAndSessionOrigin(t *testing.T) {
	_, _, h, mock := newOIDCTestEnv(t, true)
	// A valid body under API key context is allowed without Origin.
	req := apiKeyContextRequest(http.MethodPut, "/api/v1/settings/oidc", strings.NewReader(
		`{"enabled":false,"display_name":"Pocket ID","issuer":"`+mock.issuer+`","client_id":"orva","client_secret":"client-secret","scopes":["openid","profile","email","groups"],"allowed_groups":[],"expected_revision":0}`))
	req.Host = "orva.example"
	w := httptest.NewRecorder()
	h.PutSettings(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("API key PUT without Origin: %d %s", w.Code, w.Body.String())
	}
	// Session context with exact BaseURL Origin succeeds.
	req = sessionContextRequest(http.MethodPut, "/api/v1/settings/oidc", strings.NewReader(
		`{"enabled":false,"display_name":"Pocket ID","issuer":"`+mock.issuer+`","client_id":"orva","client_secret":"","scopes":["openid","profile","email","groups"],"allowed_groups":[],"expected_revision":1}`),
		"http://orva.example")
	w = httptest.NewRecorder()
	h.PutSettings(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("session PUT with exact origin: %d %s", w.Code, w.Body.String())
	}
}

func TestOIDCSecretsRequiredForSettingsHandler(t *testing.T) {
	db := newTestDB(t)
	h := &OIDCHandler{AuthHandler: &AuthHandler{DB: db}, Secrets: nil}
	req := apiKeyContextRequest(http.MethodPut, "/api/v1/settings/oidc", strings.NewReader(`{}`))
	w := httptest.NewRecorder()
	h.PutSettings(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("PUT without secrets: %d", w.Code)
	}
}

func TestOIDCSettingsEnableRequiresUsableLocalPasswordAdmin(t *testing.T) {
	db, _, h, mock := newOIDCTestEnv(t, true)
	if _, err := db.WriteDB().Exec(`UPDATE users SET password_usable = 0`); err != nil {
		t.Fatal(err)
	}
	body := `{"enabled":true,"display_name":"Pocket ID","issuer":"` + mock.issuer +
		`","client_id":"orva","client_secret":"client-secret","scopes":["openid","profile","email","groups"],"allowed_groups":["admins"],"expected_revision":0}`
	req := apiKeyContextRequest(http.MethodPut, "/api/v1/settings/oidc", strings.NewReader(body))
	w := httptest.NewRecorder()
	h.PutSettings(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "local password administrator") {
		t.Fatalf("enable without usable local admin: %d %s", w.Code, w.Body.String())
	}
	cfg, err := db.GetOIDCProviderConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Enabled || cfg.Revision != 0 || cfg.ClientSecretEncrypted != "" {
		t.Fatalf("rejected enable mutated config: %+v", cfg)
	}
}

func TestOIDCStatusFailsClosedOnMalformedStoredConfig(t *testing.T) {
	db, _, h, _ := newOIDCTestEnv(t, true)
	if _, err := db.WriteDB().Exec(`UPDATE oidc_provider_config SET enabled=1, issuer='https://id.example', client_id='orva', client_secret_encrypted='x', scopes='not-json' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/status", nil)
	w := httptest.NewRecorder()
	h.Status(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"oidc_enabled":false`) {
		t.Fatalf("malformed config status: %d %s", w.Code, w.Body.String())
	}
}
