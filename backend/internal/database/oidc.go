package database

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultOIDCDisplayName = "Single sign-on"
	OIDCPlaceholderHash    = "!oidc"
)

var DefaultOIDCScopes = []string{"openid", "profile", "email", "groups"}

var (
	ErrOIDCConfigConflict      = errors.New("oidc provider configuration revision conflict")
	ErrInvalidStoredOIDCConfig = errors.New("stored OIDC provider configuration is malformed")
	ErrOIDCNoUsableLocalUser   = errors.New("OIDC provisioning requires a usable local password administrator")
)

type OIDCProviderConfig struct {
	Enabled               bool
	DisplayName           string
	Issuer                string
	ClientID              string
	ClientSecretEncrypted string
	Scopes                []string
	AllowedGroups         []string
	Revision              int64
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

type OIDCIdentity struct {
	Issuer      string
	Subject     string
	UserID      int64
	Email       string
	CreatedAt   time.Time
	LastLoginAt *time.Time
}

type OIDCAuthRequest struct {
	StateHash             string
	BrowserHash           string
	Nonce                 string
	CodeVerifierEncrypted string
	RedirectTo            string
	RedirectURI           string
	ConfigRevision        int64
	ExpiresAt             time.Time
	CreatedAt             time.Time
}

func defaultOIDCProviderConfig() *OIDCProviderConfig {
	return &OIDCProviderConfig{
		DisplayName:   DefaultOIDCDisplayName,
		Scopes:        append([]string(nil), DefaultOIDCScopes...),
		AllowedGroups: []string{},
	}
}

func decodeStoredStringList(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" || strings.TrimSpace(raw) == "null" {
		return nil, errors.New("not a JSON string array")
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	var list []string
	if err := dec.Decode(&list); err != nil {
		return nil, err
	}
	if list == nil {
		return nil, errors.New("not a JSON string array")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("trailing data")
	}
	for _, item := range list {
		if strings.TrimSpace(item) == "" {
			return nil, errors.New("empty string in stored array")
		}
	}
	return list, nil
}

func (db *Database) GetOIDCProviderConfig() (*OIDCProviderConfig, error) {
	var cfg OIDCProviderConfig
	var enabled int
	var scopesRaw, groupsRaw string
	err := db.read.QueryRow(`
		SELECT enabled, display_name, issuer, client_id, client_secret_encrypted,
		       scopes, allowed_groups, revision, created_at, updated_at
		FROM oidc_provider_config WHERE id = 1`).
		Scan(&enabled, &cfg.DisplayName, &cfg.Issuer, &cfg.ClientID, &cfg.ClientSecretEncrypted,
			&scopesRaw, &groupsRaw, &cfg.Revision, &cfg.CreatedAt, &cfg.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultOIDCProviderConfig(), nil
	}
	if err != nil {
		return nil, err
	}
	cfg.Enabled = enabled != 0
	cfg.Scopes, err = decodeStoredStringList(scopesRaw)
	if err != nil {
		return nil, fmt.Errorf("%w: scopes", ErrInvalidStoredOIDCConfig)
	}
	cfg.AllowedGroups, err = decodeStoredStringList(groupsRaw)
	if err != nil {
		return nil, fmt.Errorf("%w: allowed_groups", ErrInvalidStoredOIDCConfig)
	}
	return &cfg, nil
}

// SaveOIDCProviderConfig performs an optimistic-concurrency update. When OIDC
// auth-affecting fields change, every session belonging to an OIDC identity is
// deleted in the same transaction and its token returned so the caller can
// evict any in-memory cache after commit.
func (db *Database) SaveOIDCProviderConfig(ctx context.Context, expectedRevision int64, next *OIDCProviderConfig) ([]string, int64, error) {
	if next == nil {
		return nil, 0, errors.New("OIDC provider config required")
	}
	scopes := next.Scopes
	if scopes == nil {
		scopes = DefaultOIDCScopes
	}
	groups := next.AllowedGroups
	if groups == nil {
		groups = []string{}
	}
	scopesJSON, err := json.Marshal(scopes)
	if err != nil {
		return nil, 0, err
	}
	groupsJSON, err := json.Marshal(groups)
	if err != nil {
		return nil, 0, err
	}
	ctx = nonNilContext(ctx)
	tx, err := db.write.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()

	var (
		curEnabled  int
		curDisplay  string
		curIssuer   string
		curClientID string
		curSecret   string
		curScopes   string
		curGroups   string
		curRev      int64
	)
	missing := false
	err = tx.QueryRowContext(ctx, `
		SELECT enabled, display_name, issuer, client_id, client_secret_encrypted,
		       scopes, allowed_groups, revision
		FROM oidc_provider_config WHERE id = 1`).
		Scan(&curEnabled, &curDisplay, &curIssuer, &curClientID, &curSecret, &curScopes, &curGroups, &curRev)
	if errors.Is(err, sql.ErrNoRows) {
		missing = true
		curEnabled = 0
		curDisplay = DefaultOIDCDisplayName
		curScopes = `["openid","profile","email","groups"]`
		curGroups = `[]`
		curRev = 0
	} else if err != nil {
		return nil, 0, err
	}
	if curRev != expectedRevision {
		return nil, 0, ErrOIDCConfigConflict
	}
	oldScopes, err := decodeStoredStringList(curScopes)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: scopes", ErrInvalidStoredOIDCConfig)
	}
	oldGroups, err := decodeStoredStringList(curGroups)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: allowed_groups", ErrInvalidStoredOIDCConfig)
	}
	authImpact := (curEnabled != 0) != next.Enabled ||
		curIssuer != next.Issuer ||
		curClientID != next.ClientID ||
		curSecret != next.ClientSecretEncrypted ||
		!slices.Equal(oldScopes, scopes) ||
		!slices.Equal(oldGroups, groups)

	newRevision := curRev + 1
	enabled := 0
	if next.Enabled {
		enabled = 1
	}
	if missing {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO oidc_provider_config
				(id, enabled, display_name, issuer, client_id, client_secret_encrypted,
				 scopes, allowed_groups, revision, created_at, updated_at)
			VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
			enabled, next.DisplayName, next.Issuer, next.ClientID, next.ClientSecretEncrypted,
			string(scopesJSON), string(groupsJSON), newRevision)
	} else {
		var res sql.Result
		res, err = tx.ExecContext(ctx, `
			UPDATE oidc_provider_config SET
				enabled = ?, display_name = ?, issuer = ?, client_id = ?,
				client_secret_encrypted = ?, scopes = ?, allowed_groups = ?,
				revision = ?, updated_at = CURRENT_TIMESTAMP
			WHERE id = 1 AND revision = ?`,
			enabled, next.DisplayName, next.Issuer, next.ClientID, next.ClientSecretEncrypted,
			string(scopesJSON), string(groupsJSON), newRevision, expectedRevision)
		if err == nil {
			if n, _ := res.RowsAffected(); n != 1 {
				return nil, 0, ErrOIDCConfigConflict
			}
		}
	}
	if err != nil {
		return nil, 0, err
	}

	var revoked []string
	if authImpact {
		rows, err := tx.QueryContext(ctx, `
			DELETE FROM sessions
			WHERE user_id IN (SELECT DISTINCT user_id FROM oidc_identities)
			RETURNING token`)
		if err != nil {
			return nil, 0, err
		}
		for rows.Next() {
			var token string
			if err := rows.Scan(&token); err != nil {
				rows.Close()
				return nil, 0, err
			}
			revoked = append(revoked, token)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, 0, err
		}
		if err := rows.Close(); err != nil {
			return nil, 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, err
	}
	return revoked, newRevision, nil
}

func nonNilContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (db *Database) HasUsableLocalPasswordUser(ctx context.Context) (bool, error) {
	var exists int
	err := db.read.QueryRowContext(nonNilContext(ctx),
		`SELECT EXISTS(SELECT 1 FROM users WHERE password_usable = 1)`).Scan(&exists)
	return exists == 1, err
}

func (db *Database) InsertOIDCAuthRequest(ctx context.Context, req *OIDCAuthRequest) error {
	if req == nil {
		return errors.New("OIDC auth request required")
	}
	_, err := db.write.ExecContext(nonNilContext(ctx), `
		INSERT INTO oidc_auth_requests
			(state_hash, browser_hash, nonce, code_verifier_encrypted, redirect_to,
			 redirect_uri, config_revision, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		req.StateHash, req.BrowserHash, req.Nonce, req.CodeVerifierEncrypted,
		req.RedirectTo, req.RedirectURI, req.ConfigRevision, req.ExpiresAt.UTC())
	return err
}

func (db *Database) ConsumeOIDCAuthRequest(ctx context.Context, stateHash, browserHash string) (*OIDCAuthRequest, error) {
	rows, err := db.write.QueryContext(nonNilContext(ctx), `
		DELETE FROM oidc_auth_requests
		WHERE state_hash = ? AND browser_hash = ? AND expires_at > CURRENT_TIMESTAMP
		RETURNING state_hash, browser_hash, nonce, code_verifier_encrypted, redirect_to,
		          redirect_uri, config_revision, expires_at, created_at`,
		stateHash, browserHash)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, sql.ErrNoRows
	}
	var req OIDCAuthRequest
	if err := rows.Scan(&req.StateHash, &req.BrowserHash, &req.Nonce, &req.CodeVerifierEncrypted,
		&req.RedirectTo, &req.RedirectURI, &req.ConfigRevision, &req.ExpiresAt, &req.CreatedAt); err != nil {
		return nil, err
	}
	if rows.Next() {
		return nil, errors.New("multiple OIDC auth requests returned")
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &req, nil
}

func (db *Database) DeleteExpiredOIDCAuthRequests(ctx context.Context) (int64, error) {
	res, err := db.write.ExecContext(nonNilContext(ctx), `
		DELETE FROM oidc_auth_requests
		WHERE rowid IN (
			SELECT rowid FROM oidc_auth_requests
			WHERE expires_at <= CURRENT_TIMESTAMP LIMIT 1000
		)`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (db *Database) GetOIDCIdentity(issuer, subject string) (*OIDCIdentity, error) {
	var identity OIDCIdentity
	err := db.read.QueryRow(`
		SELECT issuer, subject, user_id, email, created_at, last_login_at
		FROM oidc_identities WHERE issuer = ? AND subject = ?`,
		issuer, subject).
		Scan(&identity.Issuer, &identity.Subject, &identity.UserID, &identity.Email,
			&identity.CreatedAt, &identity.LastLoginAt)
	if err != nil {
		return nil, err
	}
	return &identity, nil
}

// GetOrCreateOIDCUser resolves an existing (issuer, subject) identity or
// provisions an OIDC-only local user and identity in one transaction. Unique
// conflicts from concurrent first logins are retried against the now-existing
// identity or a fresh numeric username suffix.
func (db *Database) GetOrCreateOIDCUser(ctx context.Context, issuer, subject, email, preferredUsername string) (*User, error) {
	ctx = nonNilContext(ctx)
	if issuer == "" || subject == "" {
		return nil, errors.New("issuer and subject required")
	}
	var lastErr error
	for attempt := 0; attempt < 10; attempt++ {
		user, err := db.getOrCreateOIDCUserTx(ctx, issuer, subject, email, preferredUsername)
		if err == nil {
			return user, nil
		}
		lastErr = err
		if !isUniqueConstraintError(err) {
			return nil, err
		}
		timer := time.NewTimer(5 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	return nil, lastErr
}

func (db *Database) getOrCreateOIDCUserTx(ctx context.Context, issuer, subject, email, preferredUsername string) (*User, error) {
	tx, err := db.write.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	user, err := queryOIDCIdentityUser(ctx, tx, issuer, subject)
	switch {
	case err == nil:
		if _, err := tx.ExecContext(ctx, `
			UPDATE oidc_identities
			SET email = CASE WHEN ? <> '' THEN ? ELSE email END,
			    last_login_at = CURRENT_TIMESTAMP
			WHERE issuer = ? AND subject = ?`,
			email, email, issuer, subject); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE users SET last_login = CURRENT_TIMESTAMP WHERE id = ?`, user.ID); err != nil {
			return nil, err
		}
		updated, err := queryOIDCIdentityUser(ctx, tx, issuer, subject)
		if err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return updated, nil
	case !errors.Is(err, sql.ErrNoRows):
		return nil, err
	}

	var usable int
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM users WHERE password_usable = 1)`).Scan(&usable); err != nil {
		return nil, err
	}
	if usable == 0 {
		return nil, ErrOIDCNoUsableLocalUser
	}

	base := oidcUsernameBase(preferredUsername, email, subject)
	username, err := uniqueOIDCUsername(ctx, tx, base)
	if err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO users (username, password_hash, password_usable)
		VALUES (?, ?, 0)`, username, OIDCPlaceholderHash)
	if err != nil {
		return nil, err
	}
	userID, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO oidc_identities (issuer, subject, user_id, email, last_login_at)
		VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP)`,
		issuer, subject, userID, email); err != nil {
		return nil, err
	}
	var created User
	err = tx.QueryRowContext(ctx, `
		SELECT id, username, password_hash, password_usable, created_at, last_login
		FROM users WHERE id = ?`, userID).
		Scan(&created.ID, &created.Username, &created.PasswordHash, &created.PasswordUsable,
			&created.CreatedAt, &created.LastLogin)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &created, nil
}

func queryOIDCIdentityUser(ctx context.Context, tx *sql.Tx, issuer, subject string) (*User, error) {
	var user User
	err := tx.QueryRowContext(ctx, `
		SELECT u.id, u.username, u.password_hash, u.password_usable, u.created_at, u.last_login
		FROM oidc_identities i JOIN users u ON u.id = i.user_id
		WHERE i.issuer = ? AND i.subject = ?`,
		issuer, subject).
		Scan(&user.ID, &user.Username, &user.PasswordHash, &user.PasswordUsable,
			&user.CreatedAt, &user.LastLogin)
	if err != nil {
		return nil, err
	}
	return &user, nil
}

func isUniqueConstraintError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToUpper(err.Error())
	return strings.Contains(msg, "UNIQUE CONSTRAINT FAILED") ||
		strings.Contains(msg, "PRIMARY KEY")
}

func oidcUsernameBase(preferredUsername, email, subject string) string {
	if name := sanitizeOIDCUsername(preferredUsername); name != "" {
		return name
	}
	local := email
	if i := strings.IndexByte(local, '@'); i >= 0 {
		local = local[:i]
	}
	if name := sanitizeOIDCUsername(local); name != "" {
		return name
	}
	prefix := sanitizeOIDCUsername(subject)
	if len(prefix) > 8 {
		prefix = strings.Trim(prefix[:8], "-._")
	}
	if prefix == "" {
		sum := sha256.Sum256([]byte(subject))
		prefix = hex.EncodeToString(sum[:4])
	}
	return "oidc-" + prefix
}

func sanitizeOIDCUsername(raw string) string {
	raw = strings.TrimSpace(raw)
	var b strings.Builder
	lastDash := false
	for _, r := range raw {
		allowed := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-'
		if allowed {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := strings.Trim(b.String(), "-._")
	if len(out) > 48 {
		out = strings.TrimRight(out[:48], "-._")
	}
	return out
}

func uniqueOIDCUsername(ctx context.Context, tx *sql.Tx, base string) (string, error) {
	if base == "" {
		base = "oidc-user"
	}
	candidate := base
	for attempt := 2; attempt < 10000; attempt++ {
		var exists int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM users WHERE username = ?`, candidate).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return candidate, nil
		}
		if err != nil {
			return "", err
		}
		suffix := "-" + strconv.Itoa(attempt)
		prefix := base
		if len(prefix)+len(suffix) > 64 {
			cut := 64 - len(suffix)
			if cut < 0 {
				cut = 0
			}
			prefix = strings.TrimRight(prefix[:cut], "-._")
		}
		candidate = prefix + suffix
	}
	return "", errors.New("could not allocate unique OIDC username")
}
