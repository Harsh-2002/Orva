package database

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func TestMigrationAddsPasswordUsableAndPreservesLocalLogin(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	db, err := New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hash, err := bcrypt.GenerateFromPassword([]byte("legacy-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.WriteDB().Exec(`
		CREATE TABLE users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			username TEXT UNIQUE NOT NULL,
			password_hash TEXT NOT NULL,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			last_login DATETIME
		)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.WriteDB().Exec(
		`INSERT INTO users (username, password_hash) VALUES ('legacy', ?)`, string(hash)); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	user, err := db.GetUserByID(1)
	if err != nil {
		t.Fatal(err)
	}
	if !user.PasswordUsable {
		t.Fatal("existing user did not default to password_usable=1")
	}
	authUser, err := db.AuthenticateUser("legacy", "legacy-password")
	if err != nil || !authUser.PasswordUsable {
		t.Fatalf("local login after migration: %+v %v", authUser, err)
	}
	if err := db.UpdateUserPassword(user.ID, "legacy-password", "new-legacy-password"); err != nil {
		t.Fatalf("password change after migration: %v", err)
	}
	if _, err := db.AuthenticateUser("legacy", "new-legacy-password"); err != nil {
		t.Fatalf("login with changed password: %v", err)
	}

	cfg, err := db.GetOIDCProviderConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Enabled || cfg.Revision != 0 || cfg.DisplayName != DefaultOIDCDisplayName ||
		len(cfg.Scopes) != 4 || len(cfg.AllowedGroups) != 0 {
		t.Fatalf("unexpected default OIDC config: %+v", cfg)
	}
	for _, table := range []string{"oidc_provider_config", "oidc_identities", "oidc_auth_requests"} {
		var name string
		if err := db.ReadDB().QueryRow(
			`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name); err != nil {
			t.Fatalf("missing table %s: %v", table, err)
		}
	}
}

func TestOIDCConfigCASAndRevocation(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	user, err := db.CreateUser("admin", "local-admin-password")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := db.GetOIDCProviderConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled = true
	cfg.DisplayName = "Pocket ID"
	cfg.Issuer = "https://issuer.example"
	cfg.ClientID = "orva"
	cfg.ClientSecretEncrypted = "cipher-1"
	cfg.AllowedGroups = []string{"admins"}
	revoked, rev, err := db.SaveOIDCProviderConfig(ctx, 0, cfg)
	if err != nil || len(revoked) != 0 || rev != 1 {
		t.Fatalf("save initial: revoked=%v rev=%d err=%v", revoked, rev, err)
	}
	cfg.Revision = rev
	if _, _, err := db.SaveOIDCProviderConfig(ctx, 0, cfg); !errors.Is(err, ErrOIDCConfigConflict) {
		t.Fatalf("stale save error = %v, want conflict", err)
	}

	oidcUser, err := db.GetOrCreateOIDCUser(ctx, cfg.Issuer, "subject-1", "user@example.com", "oidcuser")
	if err != nil {
		t.Fatal(err)
	}
	if oidcUser.PasswordUsable || oidcUser.PasswordHash != OIDCPlaceholderHash {
		t.Fatalf("unexpected OIDC user: %+v", oidcUser)
	}
	sess, err := db.CreateSession(oidcUser.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	localSess, err := db.CreateSession(user.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	// Display-name-only edits must not revoke OIDC sessions.
	cfg.DisplayName = "Changed name"
	revoked, rev, err = db.SaveOIDCProviderConfig(ctx, cfg.Revision, cfg)
	if err != nil || len(revoked) != 0 || rev != 2 {
		t.Fatalf("display-only save: revoked=%v rev=%d err=%v", revoked, rev, err)
	}
	cfg.Revision = rev
	if _, err := db.GetSession(sess.Token); err != nil {
		t.Fatal("display-only edit revoked session")
	}

	// Auth-affecting change revokes OIDC sessions atomically and lists tokens.
	cfg.AllowedGroups = []string{"other-admins"}
	revoked, rev, err = db.SaveOIDCProviderConfig(ctx, cfg.Revision, cfg)
	if err != nil || len(revoked) != 1 || revoked[0] != sess.Token || rev != 3 {
		t.Fatalf("auth-affecting save: revoked=%v rev=%d err=%v", revoked, rev, err)
	}
	cfg.Revision = rev
	if _, err := db.GetSession(sess.Token); err == nil {
		t.Fatal("resolved session survived auth-affecting config change")
	}
	if _, err := db.GetSession(localSess.Token); err != nil {
		t.Fatal("local session was revoked by OIDC config change")
	}

	// A failed transaction rolls both config and session deletion back.
	sess2, err := db.CreateSession(oidcUser.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.WriteDB().Exec(`
		CREATE TRIGGER block_session_delete BEFORE DELETE ON sessions
		WHEN OLD.user_id IN (SELECT user_id FROM oidc_identities)
		BEGIN SELECT RAISE(ABORT, 'blocked'); END`); err != nil {
		t.Fatal(err)
	}
	cfg.Enabled = false
	if _, _, err := db.SaveOIDCProviderConfig(ctx, cfg.Revision, cfg); err == nil {
		t.Fatal("save succeeded despite session-delete failure")
	}
	after, err := db.GetOIDCProviderConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !after.Enabled || after.Revision != cfg.Revision || after.DisplayName != cfg.DisplayName ||
		len(after.AllowedGroups) != 1 || after.AllowedGroups[0] != "other-admins" {
		t.Fatalf("failed save partially changed config: %+v", after)
	}
	if _, err := db.GetSession(sess2.Token); err != nil {
		t.Fatal("failed save removed the session before rollback")
	}
	if _, err := db.WriteDB().Exec(`DROP TRIGGER block_session_delete`); err != nil {
		t.Fatal(err)
	}
	revoked, rev, err = db.SaveOIDCProviderConfig(ctx, cfg.Revision, cfg)
	if err != nil || len(revoked) != 1 || revoked[0] != sess2.Token || rev != cfg.Revision+1 {
		t.Fatalf("disable save: revoked=%v rev=%d err=%v", revoked, rev, err)
	}
	if _, err := db.GetSession(sess2.Token); err == nil {
		t.Fatal("disable did not revoke OIDC session")
	}
}

func TestOIDCAuthRequestsConsumeAndCleanup(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	req := &OIDCAuthRequest{
		StateHash:             "statehash",
		BrowserHash:           "browserhash",
		Nonce:                 "nonce",
		CodeVerifierEncrypted: "sealed",
		RedirectTo:            "/settings",
		RedirectURI:           "https://orva.example/api/v1/auth/oidc/callback",
		ConfigRevision:        3,
		ExpiresAt:             now.Add(time.Minute),
	}
	if err := db.InsertOIDCAuthRequest(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ConsumeOIDCAuthRequest(ctx, "statehash", "wrong-browser"); err == nil {
		t.Fatal("consumed request with wrong browser hash")
	}
	// Wrong browser attempt must not have deleted the row.
	got, err := db.ConsumeOIDCAuthRequest(ctx, "statehash", "browserhash")
	if err != nil {
		t.Fatal(err)
	}
	if got.Nonce != "nonce" || got.RedirectTo != "/settings" || got.RedirectURI != req.RedirectURI || got.ConfigRevision != 3 {
		t.Fatalf("unexpected consumed request: %+v", got)
	}
	if _, err := db.ConsumeOIDCAuthRequest(ctx, "statehash", "browserhash"); err == nil {
		t.Fatal("duplicate consume succeeded")
	}

	expired := &OIDCAuthRequest{
		StateHash: "expired", BrowserHash: "b", Nonce: "n", CodeVerifierEncrypted: "v",
		RedirectTo: "/", RedirectURI: req.RedirectURI, ConfigRevision: 3,
		ExpiresAt: now.Add(-time.Minute),
	}
	if err := db.InsertOIDCAuthRequest(ctx, expired); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ConsumeOIDCAuthRequest(ctx, "expired", "b"); err == nil {
		t.Fatal("consumed expired request")
	}
	expired.StateHash = "expired-2"
	if err := db.InsertOIDCAuthRequest(ctx, expired); err != nil {
		t.Fatal(err)
	}
	if n, err := db.DeleteExpiredOIDCAuthRequests(ctx); err != nil || n != 2 {
		t.Fatalf("cleanup deleted %d err=%v, want 2", n, err)
	}
}

func TestGetOrCreateOIDCUserBehavior(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	if _, err := db.GetOrCreateOIDCUser(ctx, "https://issuer.example", "sub-1", "x@example.com", "x"); !errors.Is(err, ErrOIDCNoUsableLocalUser) {
		t.Fatalf("provision without local admin error = %v", err)
	}
	local, err := db.CreateUser("alice", "local-password")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateUser("bob", "local-password"); err != nil {
		t.Fatal(err)
	}

	first, err := db.GetOrCreateOIDCUser(ctx, "https://issuer.example", "sub-1", "alice@example.com", "bob")
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == local.ID || first.Username != "bob-2" || first.PasswordUsable {
		t.Fatalf("unexpected provisioned collision user: %+v", first)
	}
	again, err := db.GetOrCreateOIDCUser(ctx, "https://issuer.example", "sub-1", "new@example.com", "ignored")
	if err != nil || again.ID != first.ID || again.Username != first.Username {
		t.Fatalf("identity reuse: %+v err=%v", again, err)
	}
	identity, err := db.GetOIDCIdentity("https://issuer.example", "sub-1")
	if err != nil || identity.UserID != first.ID || identity.Email != "new@example.com" || identity.LastLoginAt == nil {
		t.Fatalf("identity row: %+v err=%v", identity, err)
	}

	emailUser, err := db.GetOrCreateOIDCUser(ctx, "https://issuer.example", "sub-2", "carol@example.com", "!!")
	if err != nil || emailUser.Username != "carol" {
		t.Fatalf("email local-part username: %+v err=%v", emailUser, err)
	}
	subUser, err := db.GetOrCreateOIDCUser(ctx, "https://issuer.example", "abcdefghijk", "", "")
	if err != nil || subUser.Username != "oidc-abcdefgh" {
		t.Fatalf("subject-prefix username: %+v err=%v", subUser, err)
	}

	// Concurrent first logins converge on one transactionally created user.
	const workers = 8
	var wg sync.WaitGroup
	users := make([]*User, workers)
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			users[idx], errs[idx] = db.GetOrCreateOIDCUser(ctx, "https://issuer.example", "concurrent-subject", "c@example.com", "concurrent")
		}(i)
	}
	wg.Wait()
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d: %v", i, errs[i])
		}
		if users[i].ID != users[0].ID {
			t.Fatalf("worker %d got user %d, want %d", i, users[i].ID, users[0].ID)
		}
	}
}
