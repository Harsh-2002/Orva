package database

import (
	"database/sql"
	"errors"
	"time"

	"github.com/Harsh-2002/Orva/internal/ids"
	"strings"
)

// CronSchedule is a persisted cron job that fires a function on a schedule.
// The default scheduler consumes DueCronSchedules(), claims a due occurrence
// with ClaimLegacyCronRun, and records the outcome with FinishLegacyCronRun.
type CronSchedule struct {
	ID         string `json:"id"`
	FunctionID string `json:"function_id"`
	CronExpr   string `json:"cron_expr"`
	// Timezone is the IANA name (e.g. "Asia/Kolkata", "America/Los_Angeles",
	// "UTC") that the cron expression is interpreted against. A row with
	// CronExpr "0 9 * * *" and Timezone "Asia/Kolkata" fires at 9 AM IST,
	// regardless of the orvad process timezone. Defaults to "UTC".
	Timezone   string     `json:"timezone"`
	Enabled    bool       `json:"enabled"`
	LastRunAt  *time.Time `json:"last_run_at,omitempty"`
	NextRunAt  *time.Time `json:"next_run_at,omitempty"`
	LastStatus string     `json:"last_status,omitempty"`
	LastError  string     `json:"last_error,omitempty"`
	Payload    string     `json:"payload"` // JSON string sent as the invoke body
	// Name is an optional label that lets the SDK's crons.upsert(name, ...)
	// idempotently identify a schedule across deploys. Empty for legacy
	// dashboard-created rows; non-empty for SDK-created rows.
	Name      string    `json:"name,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	// ObservedNextRunAt and ObservedNextRunAtSet are the exact stored
	// next_run_at from the read that produced this row. The default
	// scheduler's claim compares them verbatim, so an edit that keeps the
	// same instant still fences the stale read and old datetime spellings
	// are never rewritten just to compare them.
	ObservedNextRunAt    string `json:"-"`
	ObservedNextRunAtSet bool   `json:"-"`
	// LegacyConfigRevision is the default scheduler's own config counter,
	// independent of the managed config_revision.
	LegacyConfigRevision int64 `json:"-"`
}

// NewCronID returns a fresh UUIDv7. Replaces the legacy cron_<hex> form.
func NewCronID() string { return ids.New() }

func (db *Database) InsertCronSchedule(s *CronSchedule) error {
	if s.ID == "" {
		s.ID = NewCronID()
	}
	if s.Payload == "" {
		s.Payload = "{}"
	}
	if s.Timezone == "" {
		s.Timezone = "UTC"
	}
	now := time.Now().UTC()
	s.CreatedAt = now
	s.UpdatedAt = now
	_, err := db.write.Exec(`
		INSERT INTO cron_schedules
			(id, function_id, cron_expr, timezone, enabled, last_run_at, next_run_at, last_status, last_error, payload, name, created_at, updated_at, legacy_config_revision)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1)`,
		s.ID, s.FunctionID, s.CronExpr, s.Timezone, boolToInt(s.Enabled),
		nullTime(s.LastRunAt), nullTime(s.NextRunAt),
		nullString(s.LastStatus), nullString(s.LastError),
		s.Payload, s.Name, s.CreatedAt, s.UpdatedAt,
	)
	if err == nil {
		s.LegacyConfigRevision = 1
	}
	return err
}

// UpsertCronScheduleByName creates a schedule or updates an existing one
// for (function_id, name). On update, a payload-only re-registration of the
// same enabled timetable preserves the current next_run_at, so it cannot
// re-arm an occurrence a scheduler claim already consumed. A changed
// expression/timezone, a re-enable, or an enabled row with no next occurrence
// uses the caller-computed next_run_at as a deliberate replacement.
func (db *Database) UpsertCronScheduleByName(s *CronSchedule) (string, error) {
	if s.Name == "" {
		return "", sql.ErrNoRows // caller validates; this is a guard
	}
	if s.Payload == "" {
		s.Payload = "{}"
	}
	if s.Timezone == "" {
		s.Timezone = "UTC"
	}
	now := time.Now().UTC()

	// Look up the existing row first. Two paths:
	//   - exists: UPDATE in place; return the existing id
	//   - absent: INSERT a new row
	// NOTE: this is a read-then-write, not an atomic upsert -- the doc
	// comment above used to claim the unique index made it atomic, which it
	// does not; the index is what DETECTS the collision, and without a
	// recovery path the loser just gets a raw UNIQUE constraint error. Two
	// instances of the same function booting together and both calling
	// orva.crons.upsert() is the realistic case. EnqueueJob already handles
	// the identical race correctly; the recovery below copies it.
	var existingID string
	err := db.read.QueryRow(
		`SELECT id FROM cron_schedules WHERE function_id = ? AND name = ?`,
		s.FunctionID, s.Name,
	).Scan(&existingID)
	if err == sql.ErrNoRows {
		if s.ID == "" {
			s.ID = NewCronID()
		}
		s.CreatedAt = now
		s.UpdatedAt = now
		_, err = db.write.Exec(`
			INSERT INTO cron_schedules
				(id, function_id, cron_expr, timezone, enabled, last_run_at, next_run_at, last_status, last_error, payload, name, created_at, updated_at, legacy_config_revision)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1)`,
			s.ID, s.FunctionID, s.CronExpr, s.Timezone, boolToInt(s.Enabled),
			nullTime(s.LastRunAt), nullTime(s.NextRunAt),
			nullString(s.LastStatus), nullString(s.LastError),
			s.Payload, s.Name, s.CreatedAt, s.UpdatedAt,
		)
		if err != nil {
			// Lost the race: another caller inserted the same
			// (function_id, name) between our SELECT and this INSERT. Recover
			// by re-reading and updating in place, which is what an upsert is
			// supposed to do -- returning the raw constraint error surfaced
			// to SDK callers as a 500.
			if isUniqueConstraintErr(err) {
				var raced string
				if e := db.read.QueryRow(
					`SELECT id FROM cron_schedules WHERE function_id = ? AND name = ?`,
					s.FunctionID, s.Name).Scan(&raced); e == nil && raced != "" {
					return raced, db.updateExistingCronSchedule(s, raced)
				}
			}
			return "", err
		}
		s.LegacyConfigRevision = 1
		return s.ID, nil
	}
	if err != nil {
		return "", err
	}
	// Update path. Preserve last_run_at / last_status — those are
	// scheduler-owned and shouldn't be reset by a re-upsert.
	if err := db.updateExistingCronSchedule(s, existingID); err != nil {
		return "", err
	}
	return existingID, nil
}

// updateExistingCronSchedule applies a named upsert to an already-existing row.
// The decision is made from the row as read here: preserving next_run_at when
// the request merely re-registers the same enabled timetable, so a claim that
// landed between the caller's read and this write is not re-armed.
func (db *Database) updateExistingCronSchedule(s *CronSchedule, id string) error {
	existing, err := db.GetCronSchedule(id)
	if err != nil {
		return err
	}
	s.ID = id
	reschedule := s.Enabled && (existing.NextRunAt == nil || !existing.Enabled ||
		s.CronExpr != existing.CronExpr || s.Timezone != existing.Timezone)
	if reschedule {
		if s.NextRunAt == nil {
			return errors.New("cron reschedule requires next_run_at")
		}
		_, err = db.UpdateCronSchedule(s)
	} else {
		_, err = db.UpdateCronSchedulePreservingNext(s)
	}
	return err
}

// isUniqueConstraintErr reports whether err is SQLite's UNIQUE violation.
func isUniqueConstraintErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func (db *Database) GetCronSchedule(id string) (*CronSchedule, error) {
	var s CronSchedule
	var enabled int
	var last, next sql.NullTime
	var lastStatus, lastErr sql.NullString
	var observed sql.NullString
	var observedSet int
	err := db.read.QueryRow(`
		SELECT id, function_id, name, cron_expr, timezone, enabled, last_run_at, next_run_at, last_status, last_error, payload, created_at, updated_at,
		       CAST(next_run_at AS TEXT), next_run_at IS NOT NULL, legacy_config_revision
		FROM cron_schedules WHERE id = ?`, id,
	).Scan(&s.ID, &s.FunctionID, &s.Name, &s.CronExpr, &s.Timezone, &enabled, &last, &next, &lastStatus, &lastErr, &s.Payload, &s.CreatedAt, &s.UpdatedAt,
		&observed, &observedSet, &s.LegacyConfigRevision)
	if err != nil {
		return nil, err
	}
	s.Enabled = enabled == 1
	if last.Valid {
		t := last.Time
		s.LastRunAt = &t
	}
	if next.Valid {
		t := next.Time
		s.NextRunAt = &t
	}
	s.LastStatus = lastStatus.String
	s.LastError = lastErr.String
	s.ObservedNextRunAt = observed.String
	s.ObservedNextRunAtSet = observedSet == 1
	return &s, nil
}

// cronSelectColumns is shared by every plain cron_schedules read so its order
// cannot drift from scanCronRows. The last three values are the exact stored
// occurrence (raw text), whether it is present, and the legacy config revision.
const cronSelectColumns = `id, function_id, name, cron_expr, timezone, enabled, last_run_at, next_run_at, last_status, last_error, payload, created_at, updated_at,
	       CAST(next_run_at AS TEXT), next_run_at IS NOT NULL, legacy_config_revision`

// ListCronSchedulesForFunction returns every schedule attached to a single
// function, newest first.
func (db *Database) ListCronSchedulesForFunction(functionID string) ([]*CronSchedule, error) {
	rows, err := db.read.Query(`SELECT `+cronSelectColumns+`
		FROM cron_schedules WHERE function_id = ? ORDER BY created_at DESC`, functionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCronRows(rows)
}

// ListAllCronSchedules returns every schedule across the system. Used by
// the dashboard.
func (db *Database) ListAllCronSchedules() ([]*CronSchedule, error) {
	rows, err := db.read.Query(`SELECT ` + cronSelectColumns + `
		FROM cron_schedules ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCronRows(rows)
}

// CronScheduleWithFunction is a CronSchedule joined with the function's
// friendly name, used by the dashboard listing so the UI doesn't need a
// second roundtrip per row.
type CronScheduleWithFunction struct {
	*CronSchedule
	FunctionName string `json:"function_name"`
}

// ListAllCronSchedulesWithFunction joins cron_schedules with functions so
// the dashboard can render rows with the friendly name without a second
// query per row.
func (db *Database) ListAllCronSchedulesWithFunction() ([]*CronScheduleWithFunction, error) {
	rows, err := db.read.Query(`
		SELECT c.id, c.function_id, c.name, c.cron_expr, c.timezone, c.enabled, c.last_run_at, c.next_run_at, c.last_status, c.last_error, c.payload, c.created_at, c.updated_at,
		       CAST(c.next_run_at AS TEXT), c.next_run_at IS NOT NULL, c.legacy_config_revision,
		       COALESCE(f.name, '')
		FROM cron_schedules c
		LEFT JOIN functions f ON f.id = c.function_id
		ORDER BY c.created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*CronScheduleWithFunction
	for rows.Next() {
		var s CronSchedule
		var enabled int
		var last, next sql.NullTime
		var lastStatus, lastErr sql.NullString
		var observed sql.NullString
		var observedSet int
		var fnName string
		if err := rows.Scan(&s.ID, &s.FunctionID, &s.Name, &s.CronExpr, &s.Timezone, &enabled, &last, &next, &lastStatus, &lastErr, &s.Payload, &s.CreatedAt, &s.UpdatedAt,
			&observed, &observedSet, &s.LegacyConfigRevision, &fnName); err != nil {
			return nil, err
		}
		s.Enabled = enabled == 1
		if last.Valid {
			t := last.Time
			s.LastRunAt = &t
		}
		if next.Valid {
			t := next.Time
			s.NextRunAt = &t
		}
		s.LastStatus = lastStatus.String
		s.LastError = lastErr.String
		s.ObservedNextRunAt = observed.String
		s.ObservedNextRunAtSet = observedSet == 1
		out = append(out, &CronScheduleWithFunction{CronSchedule: &s, FunctionName: fnName})
	}
	return out, rows.Err()
}

// DueCronSchedules returns enabled schedules whose next_run_at is <= now.
// Limits to a batch so a backlog can't starve the tick loop.
func (db *Database) DueCronSchedules(now time.Time, limit int) ([]*CronSchedule, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := db.read.Query(`SELECT `+cronSelectColumns+`
		FROM cron_schedules
		WHERE enabled = 1 AND next_run_at IS NOT NULL AND next_run_at <= ?
		ORDER BY next_run_at ASC
		LIMIT ?`, now.UTC(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCronRows(rows)
}

// UpdateCronSchedule applies the editable fields and a deliberately computed
// next_run_at. Use it only for a real reschedule (expression/timezone change or
// re-enable). It returns the next_run_at actually stored.
func (db *Database) UpdateCronSchedule(s *CronSchedule) (*time.Time, error) {
	if s.Timezone == "" {
		s.Timezone = "UTC"
	}
	s.UpdatedAt = time.Now().UTC()
	return scanCronNext(db.write.QueryRow(`
		UPDATE cron_schedules
		SET cron_expr = ?, timezone = ?, enabled = ?, payload = ?, next_run_at = ?, updated_at = ?,
		    legacy_config_revision = legacy_config_revision + 1
		WHERE id = ?
		RETURNING next_run_at`,
		s.CronExpr, s.Timezone, boolToInt(s.Enabled), s.Payload, nullTime(s.NextRunAt), s.UpdatedAt, s.ID))
}

// UpdateCronSchedulePreservingNext applies the editable fields without touching
// next_run_at, so a payload-only edit or disable cannot re-arm an occurrence a
// scheduler claim already consumed. It returns the current stored next_run_at.
func (db *Database) UpdateCronSchedulePreservingNext(s *CronSchedule) (*time.Time, error) {
	if s.Timezone == "" {
		s.Timezone = "UTC"
	}
	s.UpdatedAt = time.Now().UTC()
	return scanCronNext(db.write.QueryRow(`
		UPDATE cron_schedules
		SET cron_expr = ?, timezone = ?, enabled = ?, payload = ?, updated_at = ?,
		    legacy_config_revision = legacy_config_revision + 1
		WHERE id = ?
		RETURNING next_run_at`,
		s.CronExpr, s.Timezone, boolToInt(s.Enabled), s.Payload, s.UpdatedAt, s.ID))
}

func scanCronNext(row interface{ Scan(...any) error }) (*time.Time, error) {
	var next sql.NullTime
	if err := row.Scan(&next); err != nil {
		return nil, err
	}
	if !next.Valid {
		return nil, nil
	}
	t := next.Time
	return &t, nil
}

// ClaimLegacyCronRun advances exactly the occurrence in observed and records a
// claim token in one committed statement, before user code is dispatched. The
// raw stored next_run_at and config revision must still match, so a
// payload-only edit that keeps the due instant also loses the claim.
func (db *Database) ClaimLegacyCronRun(s *CronSchedule, token string, next time.Time) (bool, error) {
	if s == nil || s.ID == "" || token == "" || s.LegacyConfigRevision <= 0 {
		return false, nil
	}
	now := time.Now().UTC()
	var res sql.Result
	var err error
	if s.ObservedNextRunAtSet {
		res, err = db.write.Exec(`
			UPDATE cron_schedules
			   SET next_run_at = ?, legacy_claim_token = ?, updated_at = ?
			 WHERE id = ? AND enabled = 1
			   AND legacy_config_revision = ?
			   AND next_run_at IS NOT NULL AND next_run_at = ?
			   AND next_run_at <= ?`,
			next.UTC(), token, now, s.ID, s.LegacyConfigRevision, s.ObservedNextRunAt, now)
	} else {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// FixupLegacyCronNextRun moves only next_run_at for the exact row state the
// boot pass observed. It never touches configuration or outcome columns; an
// edit or scheduler claim in between makes the predicate miss.
func (db *Database) FixupLegacyCronNextRun(s *CronSchedule, next time.Time) (bool, error) {
	if s == nil || s.ID == "" || s.LegacyConfigRevision <= 0 {
		return false, nil
	}
	var res sql.Result
	var err error
	if s.ObservedNextRunAtSet {
		res, err = db.write.Exec(`
			UPDATE cron_schedules
			   SET next_run_at = ?, updated_at = ?
			 WHERE id = ? AND enabled = 1
			   AND legacy_config_revision = ?
			   AND next_run_at IS NOT NULL AND next_run_at = ?`,
			next.UTC(), time.Now().UTC(), s.ID, s.LegacyConfigRevision, s.ObservedNextRunAt)
	} else {
		res, err = db.write.Exec(`
			UPDATE cron_schedules
			   SET next_run_at = ?, updated_at = ?
			 WHERE id = ? AND enabled = 1
			   AND legacy_config_revision = ?
			   AND next_run_at IS NULL`,
			next.UTC(), time.Now().UTC(), s.ID, s.LegacyConfigRevision)
	}
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// FinishLegacyCronRun records only the outcome of the matching claim. It
// leaves next_run_at and every configuration field as the claim advanced them;
// a stale token (an older run, or a later claim) is refused.
func (db *Database) FinishLegacyCronRun(id, token string, ranAt time.Time, status, errMsg string) (bool, error) {
	if id == "" || token == "" {
		return false, nil
	}
	res, err := db.write.Exec(`
		UPDATE cron_schedules
		SET last_run_at = ?, last_status = ?, last_error = ?, updated_at = ?, legacy_claim_token = ''
		WHERE id = ? AND legacy_claim_token = ?`,
		ranAt.UTC(), status, errMsg, time.Now().UTC(), id, token)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (db *Database) DeleteCronSchedule(id string) error {
	_, err := db.write.Exec(`DELETE FROM cron_schedules WHERE id = ?`, id)
	return err
}

// ── helpers ────────────────────────────────────────────────────────

// scanCronRows is shared by every list path, so its column list and each
// caller's SELECT move together. Adding a column here and missing one SELECT
// still compiles and then fails at runtime -- and one of those callers is
// DueCronSchedules, where the failure is the scheduler quietly firing nothing
// at all.
func scanCronRows(rows *sql.Rows) ([]*CronSchedule, error) {
	var out []*CronSchedule
	for rows.Next() {
		var s CronSchedule
		var enabled int
		var last, next sql.NullTime
		var lastStatus, lastErr sql.NullString
		var observed sql.NullString
		var observedSet int
		if err := rows.Scan(&s.ID, &s.FunctionID, &s.Name, &s.CronExpr, &s.Timezone, &enabled, &last, &next, &lastStatus, &lastErr, &s.Payload, &s.CreatedAt, &s.UpdatedAt,
			&observed, &observedSet, &s.LegacyConfigRevision); err != nil {
			return nil, err
		}
		s.Enabled = enabled == 1
		if last.Valid {
			t := last.Time
			s.LastRunAt = &t
		}
		if next.Valid {
			t := next.Time
			s.NextRunAt = &t
		}
		s.LastStatus = lastStatus.String
		s.LastError = lastErr.String
		s.ObservedNextRunAt = observed.String
		s.ObservedNextRunAtSet = observedSet == 1
		out = append(out, &s)
	}
	return out, rows.Err()
}

// boolToInt is shared with blocklist.go (defined there).

func nullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC()
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}
