package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/config"
)

func TestManagedLoginCookieThroughHTTPSProxyAndHTTP(t *testing.T) {
	for _, https := range []bool{false, true} {
		name := "plain HTTP"
		if https {
			name = "HTTPS reverse proxy"
		}
		t.Run(name, func(t *testing.T) {
			f := newManagedOpsFixture(t)
			_, err := f.db.CreateUser("proxy-fixture", "test-password")
			managedMust(t, err)
			jar, err := cookiejar.New(nil)
			managedMust(t, err)
			mux := http.NewServeMux()
			mountManagedWebAuth(mux, f.db, &managedRouteDeps{})
			backend := httptest.NewServer(mux)
			defer backend.Close()
			origin, client := backend.URL, backend.Client()
			if https {
				target, err := url.Parse(backend.URL)
				managedMust(t, err)
				proxy := httptest.NewTLSServer(&httputil.ReverseProxy{Rewrite: func(req *httputil.ProxyRequest) {
					req.SetURL(target)
					req.Out.Host = req.In.Host
					req.SetXForwarded()
				}})
				defer proxy.Close()
				origin, client = proxy.URL, proxy.Client()
			}
			client.Jar = jar
			resp, err := client.Post(origin+"/api/v1/auth/login", "application/json",
				strings.NewReader(`{"username":"proxy-fixture","password":"test-password"}`))
			managedMust(t, err)
			_ = resp.Body.Close()
			cookies := resp.Cookies()
			if resp.StatusCode != http.StatusOK || len(cookies) != 1 || cookies[0].Secure != https ||
				!cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode {
				t.Fatalf("login did not return the expected session cookie attributes (status %d)", resp.StatusCode)
			}
			resp, err = client.Get(origin + "/api/v1/auth/me")
			managedMust(t, err)
			defer resp.Body.Close()
			_, err = io.Copy(io.Discard, resp.Body)
			managedMust(t, err)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("session cookie did not authenticate: status %d", resp.StatusCode)
			}
		})
	}
}

func TestManagedSessionLifetime(t *testing.T) {
	f := newManagedOpsFixture(t)
	_, err := f.db.WriteDB().Exec(`ALTER TABLE sessions ADD COLUMN id TEXT; CREATE UNIQUE INDEX idx_sessions_identity ON sessions(id)`)
	managedMust(t, err)
	user, err := f.db.CreateUser("lifetime-fixture", "test-password")
	managedMust(t, err)
	current, err := f.db.CreateSession(user.ID, time.Hour)
	managedMust(t, err)
	ops := &managedRouteDeps{Security: config.SecurityConfig{SessionDays: 30}}
	mux := http.NewServeMux()
	mountManagedWebAuth(mux, f.db, ops)
	const route = "/api/v1/auth/session-lifetime"
	send := func(method, path, origin, body string, useSession bool, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Origin", origin)
		if useSession {
			req.AddCookie(&http.Cookie{Name: "session_token", Value: current.Token})
		}
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, req)
		if resp.Code != want {
			t.Fatalf("%s %s returned %d, want %d", method, path, resp.Code, want)
		}
		return resp
	}
	const sameOrigin = "http://example.com"
	send("GET", route, "", "", false, 401)
	if resp := send("GET", route, "", "", true, 200); strings.TrimSpace(resp.Body.String()) != `{"days":30}` {
		t.Fatal("legacy fallback not reported")
	}
	send("PUT", route, "https://elsewhere.invalid", `{"days":3}`, true, 401)
	for _, invalid := range []string{`{"days":0}`, `{"days":106752}`, `{"days":1.5}`, `{"days":3} {}`} {
		send("PUT", route, sameOrigin, invalid, true, 400)
	}
	send("PUT", route, sameOrigin, `{"days":3}`, true, 200)
	managedMust(t, seedSessionLifetime(t.Context(), f.db, ops.Security.SessionDays))
	mux = http.NewServeMux()
	mountManagedWebAuth(mux, f.db, ops)
	if resp := send("GET", route, "", "", true, 200); strings.TrimSpace(resp.Body.String()) != `{"days":3}` {
		t.Fatal("saved lifetime did not win after remount")
	}
	unchanged, err := f.db.GetSession(current.Token)
	managedMust(t, err)
	if !unchanged.ExpiresAt.Equal(current.ExpiresAt) {
		t.Fatal("saving policy changed an existing expiration")
	}
	resp := send("POST", "/api/v1/auth/refresh", sameOrigin, "", true, 200)
	cookies := resp.Result().Cookies()
	if len(cookies) != 1 || cookies[0].MaxAge != 3*24*60*60 {
		t.Fatal("refreshed cookie did not use the saved lifetime")
	}
	refreshed, err := f.db.GetSession(cookies[0].Value)
	managedMust(t, err)
	if remaining := time.Until(refreshed.ExpiresAt); remaining < 3*day-time.Minute || remaining > 3*day {
		t.Fatalf("unexpected refreshed TTL %s", remaining)
	}
}

func TestSeedSessionLifetimePreservesLegacySetting(t *testing.T) {
	f := newManagedOpsFixture(t)
	managedMust(t, seedSessionLifetime(t.Context(), f.db, 30))
	managedMust(t, seedSessionLifetime(t.Context(), f.db, 7))
	if got := f.db.GetSystemConfigInt(sessionLifetimeKey, 0); got != 30 {
		t.Fatalf("stored lifetime = %d, want imported value 30", got)
	}
}

func TestManagedChangePassword(t *testing.T) {
	f := newManagedOpsFixture(t)
	_, err := f.db.WriteDB().Exec(`ALTER TABLE sessions ADD COLUMN id TEXT; CREATE UNIQUE INDEX idx_sessions_identity ON sessions(id)`)
	managedMust(t, err)
	const username, previous, replacement = "password-fixture", "old-test-password", "new-test-password"
	user, err := f.db.CreateUser(username, previous)
	managedMust(t, err)
	current, err := f.db.CreateSession(user.ID, time.Hour)
	managedMust(t, err)
	other, err := f.db.CreateSession(user.ID, time.Hour)
	managedMust(t, err)
	cache := map[string]bool{current.Token: true, other.Token: true}
	mux := http.NewServeMux()
	mountManagedWebAuth(mux, f.db, &managedRouteDeps{InvalidateSession: func(token string) {
		delete(cache, token)
	}})
	send := func(method, path, token, origin, bearer string, body any, want int) {
		t.Helper()
		raw, err := json.Marshal(body)
		managedMust(t, err)
		req := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.AddCookie(&http.Cookie{Name: "session_token", Value: token})
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if bearer != "" {
			req.Header.Set("X-Orva-API-Key", bearer)
		}
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, req)
		if resp.Code != want {
			t.Fatalf("%s %s: status %d, want %d", method, path, resp.Code, want)
		}
	}
	const change, origin, me = "/api/v1/auth/change-password", "http://example.com", "/api/v1/auth/me"
	changeBody := map[string]string{"old_password": previous, "new_password": replacement}
	admin, _ := f.key("password-test-admin", `["admin","write"]`)
	send("GET", me, other.Token, "", "", nil, 200)
	send("POST", change, "", origin, admin, changeBody, 401)
	send("POST", change, current.Token, "http://unrelated.invalid", "", changeBody, 401)
	send("POST", change, current.Token, origin, "", map[string]string{"old_password": "incorrect-password", "new_password": replacement}, 400)
	send("GET", me, other.Token, "", "", nil, 200)
	send("POST", change, current.Token, origin, "", changeBody, 200)
	send("GET", me, current.Token, "", "", nil, 200)
	send("GET", me, other.Token, "", "", nil, 401)
	if !cache[current.Token] || cache[other.Token] {
		t.Fatal("password change did not evict exactly the other session")
	}
	const login = "/api/v1/auth/login"
	send("POST", login, "", origin, "", map[string]string{"username": username, "password": previous}, 401)
	send("POST", login, "", origin, "", map[string]string{"username": username, "password": replacement}, 200)
}
