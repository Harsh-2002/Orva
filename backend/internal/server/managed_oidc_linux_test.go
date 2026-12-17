//go:build linux

package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/builder"
	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/backend/internal/workloadconfig"
)

func TestManagedOIDCWiringCleanupFlowRevocationAndFailClosed(t *testing.T) {
	f := newManagedOpsFixture(t)
	mock := newServerOIDCMock(t)
	if _, err := f.db.CreateUser("managed-local-admin", "correct-horse-battery"); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var invalidated []string
	ops := f.runtime.routeDeps("/usr/local/bin/nsjail")
	ops.InvalidateSession = func(token string) {
		mu.Lock()
		invalidated = append(invalidated, token)
		mu.Unlock()
	}
	router, err := managedRoutesWithAsync(f.db, f.reg, f.authority, f.runtime.pool,
		new(workloadconfig.Service), new(builder.PublicationQueue), t.TempDir(), f.runtime.invoke,
		nil, nil, nil, ops)
	managedMust(t, err)

	// Missing secrets must fail closed rather than mounting unusable OIDC routes.
	noSecrets := f.runtime.routeDeps("/usr/local/bin/nsjail")
	noSecrets.Secrets = nil
	if _, err := managedRoutesWithAsync(f.db, f.reg, f.authority, f.runtime.pool,
		nil, nil, t.TempDir(), f.runtime.invoke, nil, nil, nil, noSecrets); err == nil {
		t.Fatal("managed router accepted nil secrets")
	}

	// Expired flow rows are cleaned on managed login start too.
	expiredState := strings.Repeat("a", 64)
	managedMust(t, f.db.InsertOIDCAuthRequest(context.Background(), &database.OIDCAuthRequest{
		StateHash: expiredState, BrowserHash: "b", Nonce: "n", CodeVerifierEncrypted: "v",
		RedirectTo: "/x", RedirectURI: "https://orva.example/api/v1/auth/oidc/callback",
		ConfigRevision: 0, ExpiresAt: time.Now().UTC().Add(-time.Hour),
	}))
	loginStart := routerRequest(t, router, http.MethodGet,
		"/api/v1/auth/oidc/login?redirect=/x", "",
		map[string]string{"X-Forwarded-Proto": "https"})
	if loginStart.Code != http.StatusFound {
		t.Fatalf("managed login start: %d %s", loginStart.Code, loginStart.Body.String())
	}
	loc, err := url.Parse(loginStart.Header().Get("Location"))
	if err != nil || loc.Path != "/web/login" || loc.Query().Get("oidc_error") != "not_configured" ||
		loc.Query().Get("redirect") != "/x" {
		t.Fatalf("managed disabled login redirect: %q", loginStart.Header().Get("Location"))
	}
	var rows int
	if err := f.db.ReadDB().QueryRow(`SELECT COUNT(*) FROM oidc_auth_requests`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("managed cleanup left %d expired rows err=%v", rows, err)
	}

	// Configure via the managed admin settings route (API key, no Origin).
	admin, _ := f.key("managed-oidc-admin", `["admin"]`)
	putBody := fmt.Sprintf(`{"enabled":true,"display_name":"Pocket ID","issuer":%q,"client_id":"orva","client_secret":"managed-secret","scopes":["openid","profile","email","groups"],"allowed_groups":["admins"],"expected_revision":0}`, mock.issuer)
	put := routerRequest(t, router, http.MethodPut, "/api/v1/settings/oidc", putBody,
		map[string]string{"X-Orva-API-Key": admin, "X-Forwarded-Proto": "https"})
	if put.Code != http.StatusOK || put.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("managed settings PUT: %d %s", put.Code, put.Body.String())
	}
	managedMust(t, f.db.SetSystemConfig("browser_session_days", "3"))

	state, nonce, flowCookie := beginOIDCRouteFlow(t, router, "/settings")
	mock.setNonce(nonce)
	callback := completeOIDCRouteFlow(t, router, state, flowCookie)
	if callback.Code != http.StatusFound || callback.Header().Get("Location") != "/web/settings" {
		t.Fatalf("managed OIDC callback: %d %q", callback.Code, callback.Header().Get("Location"))
	}
	var oidcSession *http.Cookie
	for _, c := range callback.Result().Cookies() {
		if c.Name == "session_token" && c.Value != "" {
			oidcSession = c
		}
	}
	if oidcSession == nil || !oidcSession.Secure || !oidcSession.HttpOnly ||
		oidcSession.SameSite != http.SameSiteLaxMode || oidcSession.MaxAge != 3*24*3600 {
		t.Fatalf("managed session cookie attributes: %+v", oidcSession)
	}
	me := routerRequest(t, router, http.MethodGet, "/api/v1/auth/me", "",
		map[string]string{"X-Forwarded-Proto": "https"}, oidcSession)
	if me.Code != http.StatusOK || !strings.Contains(me.Body.String(), `"password_usable":false`) {
		t.Fatalf("managed /auth/me: %d %s", me.Code, me.Body.String())
	}

	// Auth-affecting settings edit revokes the managed OIDC session immediately.
	updateBody := fmt.Sprintf(`{"enabled":true,"display_name":"Pocket ID","issuer":%q,"client_id":"orva","client_secret":"","scopes":["openid","profile","email","groups"],"allowed_groups":["other-admins"],"expected_revision":1}`, mock.issuer)
	update := routerRequest(t, router, http.MethodPut, "/api/v1/settings/oidc", updateBody,
		map[string]string{"X-Orva-API-Key": admin, "X-Forwarded-Proto": "https"})
	if update.Code != http.StatusOK {
		t.Fatalf("managed settings update: %d %s", update.Code, update.Body.String())
	}
	if _, err := f.db.GetSession(oidcSession.Value); err == nil {
		t.Fatal("managed OIDC session survived auth-affecting settings change")
	}
	mu.Lock()
	if len(invalidated) != 1 || invalidated[0] != oidcSession.Value {
		t.Fatalf("managed session cache invalidation = %v", invalidated)
	}
	mu.Unlock()

	// Managed session-cookie settings mutation requires exact same-origin.
	// Give the local session a session-identity row as managed auth requires.
	if _, err := f.db.WriteDB().Exec(`ALTER TABLE sessions ADD COLUMN id TEXT; CREATE UNIQUE INDEX idx_sessions_identity ON sessions(id)`); err != nil {
		t.Fatal(err)
	}
	localAdmin, err := f.db.AuthenticateUser("managed-local-admin", "correct-horse-battery")
	managedMust(t, err)
	localSession, err := f.db.CreateSession(localAdmin.ID, time.Hour)
	managedMust(t, err)
	sessionCookie := &http.Cookie{Name: "session_token", Value: localSession.Token}
	noOrigin := routerRequest(t, router, http.MethodGet, "/api/v1/settings/oidc", "",
		nil, sessionCookie)
	if noOrigin.Code != http.StatusOK {
		t.Fatalf("managed session GET settings: %d %s", noOrigin.Code, noOrigin.Body.String())
	}
	badMutation := routerRequest(t, router, http.MethodPut, "/api/v1/settings/oidc", updateBody,
		nil, sessionCookie)
	if badMutation.Code != http.StatusUnauthorized && badMutation.Code != http.StatusForbidden {
		t.Fatalf("managed session settings PUT without Origin: %d %s", badMutation.Code, badMutation.Body.String())
	}
	goodMutationBody := fmt.Sprintf(`{"enabled":true,"display_name":"Pocket ID","issuer":%q,"client_id":"orva","client_secret":"","scopes":["openid","profile","email","groups"],"allowed_groups":["other-admins"],"expected_revision":2}`, mock.issuer)
	goodMutation := routerRequest(t, router, http.MethodPut, "/api/v1/settings/oidc", goodMutationBody,
		map[string]string{"Origin": "https://orva.example", "X-Forwarded-Proto": "https"}, sessionCookie)
	if goodMutation.Code != http.StatusOK {
		t.Fatalf("managed session settings PUT with exact Origin: %d %s", goodMutation.Code, goodMutation.Body.String())
	}
}
