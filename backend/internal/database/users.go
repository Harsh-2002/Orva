package database

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"github.com/Harsh-2002/Orva/internal/ids"
	"golang.org/x/crypto/bcrypt"
)

type User struct {
	ID             int64      `json:"id"`
	Username       string     `json:"username"`
	PasswordHash   string     `json:"-"`
	PasswordUsable bool       `json:"password_usable"`
	CreatedAt      time.Time  `json:"created_at"`
	LastLogin      *time.Time `json:"last_login"`
}

// dummyPasswordHash gives unusable and unknown accounts the same bcrypt work
// as a wrong password, so local login does not become a fast enumeration
// oracle.
var dummyPasswordHash = []byte("$2a$10$7aRBD.3Cg6Di12CBcMnpoup1Eo6i9V8E4RcHVK.IjD6U5VVAaRxEi")

type Session struct {
	ID        string    `json:"-"`
	Token     string    `json:"token"`
	UserID    int64     `json:"user_id"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// CountUsers returns the number of registered users.
func (db *Database) CountUsers() (int, error) {
	var count int
	err := db.read.QueryRow("SELECT COUNT(*) FROM users").Scan(&count)
	return count, err
}

// CreateUser creates a new user with a bcrypt password hash.
func (db *Database) CreateUser(username, password string) (*User, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}

	result, err := db.write.Exec(
		"INSERT INTO users (username, password_hash) VALUES (?, ?)",
		username, string(hash),
	)
	if err != nil {
		return nil, err
	}

	id, _ := result.LastInsertId()
	return &User{ID: id, Username: username, PasswordUsable: true, CreatedAt: time.Now()}, nil
}

// AuthenticateUser checks username/password and returns the user if valid.
func (db *Database) AuthenticateUser(username, password string) (*User, error) {
	var user User
	err := db.read.QueryRow(
		"SELECT id, username, password_hash, password_usable, created_at FROM users WHERE username = ?",
		username,
	).Scan(&user.ID, &user.Username, &user.PasswordHash, &user.PasswordUsable, &user.CreatedAt)
	if err != nil {
		_ = bcrypt.CompareHashAndPassword(dummyPasswordHash, []byte(password))
		return nil, err
	}
	if !user.PasswordUsable {
		_ = bcrypt.CompareHashAndPassword(dummyPasswordHash, []byte(password))
		return nil, bcrypt.ErrMismatchedHashAndPassword
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		return nil, err
	}

	// Update last login.
	db.write.Exec("UPDATE users SET last_login = CURRENT_TIMESTAMP WHERE id = ?", user.ID)

	return &user, nil
}

// GetUserByID returns a user row, including its password usability.
func (db *Database) GetUserByID(id int64) (*User, error) {
	var user User
	err := db.read.QueryRow(
		"SELECT id, username, password_hash, password_usable, created_at, last_login FROM users WHERE id = ?",
		id,
	).Scan(&user.ID, &user.Username, &user.PasswordHash, &user.PasswordUsable, &user.CreatedAt, &user.LastLogin)
	return &user, err
}

// CreateSession creates a session token for a user. ttl controls expiry;
// pass 0 to use the default of 7 days. The HTTP cookie MaxAge in
// handlers/auth.go is derived from the same configured value.
func (db *Database) CreateSession(userID int64, ttl time.Duration) (*Session, error) {
	if ttl <= 0 {
		ttl = 7 * 24 * time.Hour
	}
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(tokenBytes)

	session := &Session{
		Token:  token,
		UserID: userID,
		// UTC, because every validity check compares this against SQLite's
		// CURRENT_TIMESTAMP, which is UTC. Storing local time made the
		// effective TTL wrong by the server's offset: a configured 24h
		// expired after 17h under TZ=America/Los_Angeles (logging users out
		// while the browser still held a live cookie) and survived 29.5h
		// under Asia/Kolkata. The OAuth tables already do this correctly.
		CreatedAt: time.Now().UTC(),
		ExpiresAt: time.Now().UTC().Add(ttl),
	}

	ctx := context.Background()
	tx, err := db.write.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	hasIdentity, err := sessionIdentityColumn(ctx, tx)
	if err != nil {
		return nil, sessionIdentityError(ctx)
	}
	if hasIdentity {
		session.ID = ids.New()
		_, err = tx.ExecContext(ctx,
			"INSERT INTO sessions (id, token, user_id, created_at, expires_at) VALUES (?, ?, ?, ?, ?)",
			session.ID, session.Token, session.UserID, session.CreatedAt, session.ExpiresAt)
	} else {
		_, err = tx.ExecContext(ctx,
			"INSERT INTO sessions (token, user_id, created_at, expires_at) VALUES (?, ?, ?, ?)",
			session.Token, session.UserID, session.CreatedAt, session.ExpiresAt)
	}
	if err != nil {
		return nil, sessionIdentityError(ctx)
	}
	if err := tx.Commit(); err != nil {
		return nil, sessionIdentityError(ctx)
	}
	return session, nil
}

// GetSessionUser returns the user for a valid session token.
func (db *Database) GetSessionUser(token string) (*User, error) {
	var user User
	err := db.read.QueryRow(`
		SELECT u.id, u.username, u.password_usable, u.created_at
		FROM sessions s JOIN users u ON s.user_id = u.id
		WHERE s.token = ? AND s.expires_at > CURRENT_TIMESTAMP`,
		token,
	).Scan(&user.ID, &user.Username, &user.PasswordUsable, &user.CreatedAt)
	return &user, err
}

// GetSession returns the raw session row (token, user_id, created_at,
// expires_at) for a valid session. Used by /auth/me + /auth/refresh so
// the UI can show "session expires in X" without a second roundtrip.
func (db *Database) GetSession(token string) (*Session, error) {
	var s Session
	err := db.read.QueryRow(`
		SELECT token, user_id, created_at, expires_at
		FROM sessions
		WHERE token = ? AND expires_at > CURRENT_TIMESTAMP`,
		token,
	).Scan(&s.Token, &s.UserID, &s.CreatedAt, &s.ExpiresAt)
	return &s, err
}

// ListSessionsForUser returns every active session for a user, newest
// first. Used by Settings → Active sessions to show "this device + N
// other browsers signed in." Expired rows are filtered server-side so
// the UI doesn't have to.
func (db *Database) ListSessionsForUser(userID int64) ([]*Session, error) {
	rows, err := db.read.Query(`
		SELECT token, user_id, created_at, expires_at
		FROM sessions
		WHERE user_id = ? AND expires_at > CURRENT_TIMESTAMP
		ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Session
	for rows.Next() {
		var s Session
		if err := rows.Scan(&s.Token, &s.UserID, &s.CreatedAt, &s.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, &s)
	}
	return out, rows.Err()
}

// DeleteSessionByPrefix matches the first 16 hex chars of a session
// token and deletes the unique row that hash-prefixes to it. The
// dashboard never sees the full token (only its prefix), so this is
// the safe identifier to expose in URLs without re-creating the
// session-fixation vulnerability the prefix is designed to avoid.
//
// We also accept user_id for the ownership guard — even a leaked
// prefix only lets the legitimate owner act on it.
//
// Returns sql.ErrNoRows if the prefix doesn't match (or matches a
// session belonging to a different user). Returns ErrAmbiguousPrefix
// if more than one row matches — should never happen with 16 hex
// chars (~64 bits of entropy) but the loop is cheap insurance.
// It returns the full token it deleted. Deleting the row is only half of a
// revocation -- the auth middleware memoises validated sessions by token, so
// the caller has to evict that entry too, and it cannot do so from a prefix.
func (db *Database) DeleteSessionByPrefix(prefix string, userID int64) (string, error) {
	rows, err := db.read.Query(`
		SELECT token FROM sessions
		WHERE user_id = ? AND token LIKE ? || '%'`, userID, prefix)
	if err != nil {
		return "", err
	}
	var matches []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			rows.Close()
			return "", err
		}
		matches = append(matches, t)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return "", err
	}
	switch len(matches) {
	case 0:
		return "", sql.ErrNoRows
	case 1:
		if _, err := db.write.Exec("DELETE FROM sessions WHERE token = ?", matches[0]); err != nil {
			return "", err
		}
		return matches[0], nil
	default:
		return "", ErrAmbiguousSessionPrefix
	}
}

// ErrAmbiguousSessionPrefix is the (unreachable in practice) signal
// that more than one session shares the supplied prefix.
var ErrAmbiguousSessionPrefix = errors.New("session prefix matches multiple rows")

// DeleteSession removes a session.
func (db *Database) DeleteSession(token string) error {
	_, err := db.write.Exec("DELETE FROM sessions WHERE token = ?", token)
	return err
}

// DeleteUserSessionsExcept revokes every session for the user except the one
// identified by keepToken (pass "" to revoke all). Used after a password change
// so a compromised credential's stolen sessions are invalidated immediately
// while the operator performing the change stays logged in.
//
// Returns the tokens it revoked. "Immediately" is the whole point of this
// call, and deleting the rows does not achieve it on its own: the auth
// middleware memoises validated sessions by token, so a stolen cookie goes on
// working until its memo ages out unless the caller evicts these.
func (db *Database) DeleteUserSessionsExcept(userID int64, keepToken string) ([]string, error) {
	// DELETE ... RETURNING rather than SELECT-then-DELETE: the read pool and
	// the write pool are different connections, so a session created between
	// the two statements would be deleted without ever being returned, and its
	// memo would then survive the revocation this call exists to perform.
	rows, err := db.write.Query(
		"DELETE FROM sessions WHERE user_id = ? AND token != ? RETURNING token", userID, keepToken)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var revoked []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		revoked = append(revoked, t)
	}
	// A scan that stops on a driver error would otherwise hand back a partial
	// list of a complete delete -- some sessions revoked, their memos kept.
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return revoked, nil
}

// ErrWrongPassword is returned by UpdateUserPassword when the supplied
// current password does not match the stored hash.
var ErrWrongPassword = errors.New("wrong password")

// ErrPasswordNotUsable is returned when a password change targets an
// OIDC-only account without a usable local password.
var ErrPasswordNotUsable = errors.New("password is not usable for this account")

// UpdateUserPassword verifies oldPassword against the stored bcrypt hash,
// then replaces it with a new hash derived from newPassword.
func (db *Database) UpdateUserPassword(userID int64, oldPassword, newPassword string) error {
	var hash string
	var usable bool
	err := db.read.QueryRow("SELECT password_hash, password_usable FROM users WHERE id = ?", userID).Scan(&hash, &usable)
	if err != nil {
		return err
	}
	if !usable {
		_ = bcrypt.CompareHashAndPassword(dummyPasswordHash, []byte(oldPassword))
		return ErrPasswordNotUsable
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(oldPassword)); err != nil {
		return ErrWrongPassword
	}
	newHash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	_, err = db.write.Exec("UPDATE users SET password_hash = ? WHERE id = ?", string(newHash), userID)
	return err
}
