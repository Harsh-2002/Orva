package database

import (
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Harsh-2002/Orva/internal/ids"
)

// Job is a queued background invocation. Status transitions:
//
//	pending → running → succeeded | failed (terminal)
//
// A failed run with attempts < max_attempts is reset to pending with
// scheduled_at advanced by the worker's exponential backoff.
type Job struct {
	ID          string     `json:"id"`
	FunctionID  string     `json:"function_id"`
	Payload     []byte     `json:"payload"`
	Status      string     `json:"status"`
	ScheduledAt time.Time  `json:"scheduled_at"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
	Attempts    int        `json:"attempts"`
	MaxAttempts int        `json:"max_attempts"`
	LastError   string     `json:"last_error,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`

	// FunctionName is filled by the LIST endpoint via JOIN — not stored
	// on the row itself. Empty if the join couldn't find a match (deleted
	// function with FK still cascading).
	FunctionName string `json:"function_name,omitempty"`

	// v0.5 tracing: jobs preserve the trace + parent span of whatever
	// enqueued them so the eventual execution lands in the same trace
	// as the caller. EnqueuedByFunctionID is denormalised so list views
	// can show "enqueued by send-summary" without a join.
	TraceID              string `json:"trace_id,omitempty"`
	ParentSpanID         string `json:"parent_span_id,omitempty"`
	EnqueuedByFunctionID string `json:"enqueued_by_function_id,omitempty"`

	// v0.6 idempotency: when set, the enqueue path dedupes against any
	// row with the same (function_id, idempotency_key) created within the
	// window. Cleared on the resulting Job rows for already-replayed
	// requests so callers can branch on Replayed.
	IdempotencyKey           string `json:"idempotency_key,omitempty"`
	IdempotencyWindowSeconds int    `json:"idempotency_window_seconds,omitempty"`
	Replayed                 bool   `json:"replayed,omitempty"`

	// ClaimToken fences completion to one legacy claim. It is never returned
	// in an operator response; managed jobs leave it empty. It fences the
	// outcome write, not execution itself — jobs remain at-least-once.
	ClaimToken string `json:"-"`
}

// NewJobID returns a fresh UUIDv7. Replaces the legacy job_<hex> form.
func NewJobID() string { return ids.New() }

// idempotencyWindow converts a caller's window seconds into a duration. A
// non-positive value is the 24h default; an oversized positive value
// saturates instead of wrapping. The caller's stored/returned seconds are
// never rewritten.
func idempotencyWindow(seconds int) time.Duration {
	if seconds <= 0 {
		return 24 * time.Hour
	}
	if int64(seconds) > int64(math.MaxInt64)/int64(time.Second) {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(seconds) * time.Second
}

// EnqueueJob inserts a pending job. scheduledAt zero defaults to "now".
// When j.IdempotencyKey is set, dedupes against any existing row with the
// same (function_id, idempotency_key) created within this request's window
// (default 24h). On a hit, j is mutated to mirror the existing row (ID,
// ScheduledAt, etc.) and Replayed is set to true.
func (db *Database) EnqueueJob(j *Job) error {
	return db.enqueueJobAt(j, time.Now().UTC())
}

func (db *Database) enqueueJobAt(j *Job, now time.Time) error {
	if j.ID == "" {
		j.ID = NewJobID()
	}
	if j.Status == "" {
		j.Status = "pending"
	}
	if j.MaxAttempts <= 0 {
		j.MaxAttempts = 3
	}
	if j.ScheduledAt.IsZero() {
		j.ScheduledAt = now
	}
	j.CreatedAt = now

	// Unkeyed enqueues keep the original single autocommit INSERT.
	if j.IdempotencyKey == "" {
		return insertJob(db.write, j)
	}

	// The window belongs to this request, matching the pre-existing lookup
	// semantics: a short window may release a reservation an earlier
	// caller made for longer.
	cutoff := now.Add(-idempotencyWindow(j.IdempotencyWindowSeconds))

	// The one writer connection serializes lookup through insert. External
	// contention is returned as an error, not converted into a replay.
	tx, err := db.write.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	hit, err := getJobByIdempotency(tx, j.FunctionID, j.IdempotencyKey)
	if err != nil {
		return err
	}
	if hit != nil {
		// Compare in Go: valid SQLite timestamps can use different textual
		// layouts, so a SQL >= boundary is not chronological.
		if !hit.CreatedAt.Before(cutoff) {
			if err := tx.Commit(); err != nil {
				return err
			}
			*j = *hit
			j.Replayed = true
			return nil
		}
		// Release the exact row that held the key (the unique index allows
		// one), preserving its key in released_idempotency_key.
		if _, err := tx.Exec(`
			UPDATE jobs SET released_idempotency_key = idempotency_key, idempotency_key = NULL
			WHERE id = ? AND function_id = ? AND idempotency_key = ?`,
			hit.ID, hit.FunctionID, hit.IdempotencyKey); err != nil {
			return err
		}
	}
	if err := insertJob(tx, j); err != nil {
		return err
	}
	return tx.Commit()
}

// jobExecer is satisfied by *sql.DB (unkeyed autocommit insert) and *sql.Tx
// (keyed transaction), so both paths share one INSERT statement.
type jobExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func insertJob(q jobExecer, j *Job) error {
	_, err := q.Exec(`
		INSERT INTO jobs (id, function_id, payload, status, scheduled_at,
		                  attempts, max_attempts, last_error, created_at,
		                  trace_id, parent_span_id, enqueued_by_function_id,
		                  idempotency_key, idempotency_window_seconds)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.ID, j.FunctionID, j.Payload, j.Status, j.ScheduledAt,
		j.Attempts, j.MaxAttempts, j.LastError, j.CreatedAt,
		nullableString(j.TraceID), nullableString(j.ParentSpanID),
		nullableString(j.EnqueuedByFunctionID),
		nullableString(j.IdempotencyKey), j.IdempotencyWindowSeconds)
	return err
}

// getJobByIdempotency returns the row that currently holds
// (function_id, idempotency_key). The partial unique index allows at most
// one. The caller compares CreatedAt to its window in Go.
func getJobByIdempotency(tx *sql.Tx, functionID, key string) (*Job, error) {
	var j Job
	var started, finished sql.NullTime
	var lastErr, traceID, parentSpanID, enqBy, idemKey sql.NullString
	var idemWindow sql.NullInt64
	err := tx.QueryRow(`
		SELECT id, function_id, payload, status, scheduled_at, started_at, finished_at,
		       attempts, max_attempts, last_error, created_at,
		       trace_id, parent_span_id, enqueued_by_function_id,
		       idempotency_key, idempotency_window_seconds
		FROM jobs
		WHERE function_id = ? AND idempotency_key = ?
		LIMIT 1`,
		functionID, key,
	).Scan(&j.ID, &j.FunctionID, &j.Payload, &j.Status, &j.ScheduledAt,
		&started, &finished, &j.Attempts, &j.MaxAttempts, &lastErr, &j.CreatedAt,
		&traceID, &parentSpanID, &enqBy, &idemKey, &idemWindow)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if started.Valid {
		t := started.Time
		j.StartedAt = &t
	}
	if finished.Valid {
		t := finished.Time
		j.FinishedAt = &t
	}
	j.LastError = lastErr.String
	j.TraceID = traceID.String
	j.ParentSpanID = parentSpanID.String
	j.EnqueuedByFunctionID = enqBy.String
	j.IdempotencyKey = idemKey.String
	j.IdempotencyWindowSeconds = int(idemWindow.Int64)
	return &j, nil
}

// GetJob returns a single job by id (without function_name JOIN).
func (db *Database) GetJob(id string) (*Job, error) {
	var j Job
	var started, finished sql.NullTime
	var lastErr, traceID, parentSpanID, enqBy sql.NullString
	err := db.read.QueryRow(`
		SELECT id, function_id, payload, status, scheduled_at, started_at, finished_at,
		       attempts, max_attempts, last_error, created_at,
		       trace_id, parent_span_id, enqueued_by_function_id
		FROM jobs WHERE id = ?`, id,
	).Scan(&j.ID, &j.FunctionID, &j.Payload, &j.Status, &j.ScheduledAt,
		&started, &finished, &j.Attempts, &j.MaxAttempts, &lastErr, &j.CreatedAt,
		&traceID, &parentSpanID, &enqBy)
	if err != nil {
		return nil, err
	}
	j.TraceID = traceID.String
	j.ParentSpanID = parentSpanID.String
	j.EnqueuedByFunctionID = enqBy.String
	if started.Valid {
		t := started.Time
		j.StartedAt = &t
	}
	if finished.Valid {
		t := finished.Time
		j.FinishedAt = &t
	}
	j.LastError = lastErr.String
	return &j, nil
}

// ListJobs returns recent jobs joined with function_name. Optional
// status / function filters; default limit 50.
func (db *Database) ListJobs(status, functionID string, limit int) ([]*Job, error) {
	// Clamp, do not reset: an over-cap request returning the DEFAULT gives
	// the caller fewer rows than asking for nothing would have.
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	q := `
		SELECT j.id, j.function_id, j.payload, j.status, j.scheduled_at,
		       j.started_at, j.finished_at, j.attempts, j.max_attempts,
		       j.last_error, j.created_at, COALESCE(f.name, ''),
		       j.trace_id, j.parent_span_id, j.enqueued_by_function_id
		FROM jobs j
		LEFT JOIN functions f ON f.id = j.function_id
		WHERE 1=1`
	args := []any{}
	if status != "" {
		q += " AND j.status = ?"
		args = append(args, status)
	}
	if functionID != "" {
		q += " AND j.function_id = ?"
		args = append(args, functionID)
	}
	q += " ORDER BY j.created_at DESC LIMIT ?"
	args = append(args, limit)

	rows, err := db.read.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*Job
	for rows.Next() {
		var j Job
		var started, finished sql.NullTime
		var lastErr, traceID, parentSpanID, enqBy sql.NullString
		if err := rows.Scan(&j.ID, &j.FunctionID, &j.Payload, &j.Status, &j.ScheduledAt,
			&started, &finished, &j.Attempts, &j.MaxAttempts, &lastErr, &j.CreatedAt, &j.FunctionName,
			&traceID, &parentSpanID, &enqBy); err != nil {
			return nil, err
		}
		if started.Valid {
			t := started.Time
			j.StartedAt = &t
		}
		if finished.Valid {
			t := finished.Time
			j.FinishedAt = &t
		}
		j.LastError = lastErr.String
		j.TraceID = traceID.String
		j.ParentSpanID = parentSpanID.String
		j.EnqueuedByFunctionID = enqBy.String
		out = append(out, &j)
	}
	return out, rows.Err()
}

// ClaimDueJobs atomically marks up to `limit` pending jobs as running
// and returns them. Uses a single UPDATE...RETURNING so two scheduler
// ticks racing don't claim the same row. Each claim mints its own token;
// completion must present it, so a late worker cannot finish a newer claim.
func (db *Database) ClaimDueJobs(now time.Time, limit int) ([]*Job, error) {
	if limit <= 0 {
		limit = 10
	}
	rows, err := db.write.Query(`
		UPDATE jobs
		SET status = 'running',
		    started_at = ?,
		    attempts = attempts + 1,
		    claim_token = lower(hex(randomblob(16)))
		WHERE id IN (
			SELECT id FROM jobs
			WHERE status = 'pending' AND scheduled_at <= ?
			ORDER BY scheduled_at ASC LIMIT ?
		)
		RETURNING id, function_id, payload, status, scheduled_at, started_at, finished_at,
		          attempts, max_attempts, COALESCE(last_error, ''), created_at,
		          COALESCE(trace_id, ''), COALESCE(parent_span_id, ''),
		          COALESCE(enqueued_by_function_id, ''), COALESCE(claim_token, '')`,
		now.UTC(), now.UTC(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*Job
	for rows.Next() {
		var j Job
		var started, finished sql.NullTime
		if err := rows.Scan(&j.ID, &j.FunctionID, &j.Payload, &j.Status, &j.ScheduledAt,
			&started, &finished, &j.Attempts, &j.MaxAttempts, &j.LastError, &j.CreatedAt,
			&j.TraceID, &j.ParentSpanID, &j.EnqueuedByFunctionID, &j.ClaimToken); err != nil {
			return nil, err
		}
		if started.Valid {
			t := started.Time
			j.StartedAt = &t
		}
		if finished.Valid {
			t := finished.Time
			j.FinishedAt = &t
		}
		out = append(out, &j)
	}
	return out, rows.Err()
}

// MarkJobSuccess records a successful completion. Idempotent — calling
// twice for the same id keeps the row at 'succeeded'.
//
// Unfenced by claim token: this is the opt-in managed-jobs completion path.
// Legacy work uses MarkLegacyJobSuccess, which requires the current claim.
func (db *Database) MarkJobSuccess(id string) error {
	_, err := db.write.Exec(`
		UPDATE jobs SET status = 'succeeded', finished_at = ?, last_error = NULL
		WHERE id = ?`, time.Now().UTC(), id)
	return err
}

// MarkJobFailure either retries (status=pending with backoff) or marks
// the job permanently failed depending on attempts vs max_attempts.
//
// Unfenced by claim token: this is the opt-in managed-jobs completion path.
// Legacy work uses MarkLegacyJobFailure.
func (db *Database) MarkJobFailure(id string, errMsg string, attempts, maxAttempts int) error {
	now := time.Now().UTC()
	if attempts >= maxAttempts {
		_, err := db.write.Exec(`
			UPDATE jobs SET status = 'failed', finished_at = ?, last_error = ?
			WHERE id = ?`, now, errMsg, id)
		return err
	}
	// Exponential backoff capped at 1h. attempt=1 → 2s, 2 → 4s, 3 → 8s, ...
	// Clamp the shift before shifting. attempts is caller-controlled through
	// max_attempts, and at 63 the shift goes negative, skips the > 3600 cap,
	// and lands scheduled_at in the past -- so a failing job is re-claimed
	// every scheduler tick with zero backoff, spawning a sandbox each time.
	shift := attempts
	if shift > 12 {
		shift = 12
	}
	delaySec := 1 << shift
	if delaySec > 3600 {
		delaySec = 3600
	}
	next := now.Add(time.Duration(delaySec) * time.Second)
	_, err := db.write.Exec(`
		UPDATE jobs SET status = 'pending', started_at = NULL, last_error = ?, scheduled_at = ?
		WHERE id = ?`, errMsg, next, id)
	return err
}

// asyncApplied reports whether a completion CAS matched the current row. A
// zero-row result is an expected stale/duplicate completion, not an error.
func asyncApplied(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// MarkLegacyJobSuccess completes the exact running claim that owns
// claimToken. A stale attempt, duplicate completion, or reclaimed row reports
// changed=false and is left untouched.
func (db *Database) MarkLegacyJobSuccess(id, claimToken string) (changed bool, err error) {
	if claimToken == "" {
		return false, nil
	}
	res, err := db.write.Exec(`
		UPDATE jobs SET status = 'succeeded', finished_at = ?, last_error = NULL, claim_token = NULL
		WHERE id = ? AND status = 'running' AND claim_token = ?`,
		time.Now().UTC(), id, claimToken)
	return asyncApplied(res, err)
}

// MarkLegacyJobFailure retries or terminates the exact running claim that owns
// claimToken. terminal is true only when this call committed status='failed'.
func (db *Database) MarkLegacyJobFailure(id, claimToken, errMsg string, attempts, maxAttempts int) (terminal, changed bool, err error) {
	if claimToken == "" {
		return false, false, nil
	}
	now := time.Now().UTC()
	if attempts >= maxAttempts {
		res, err := db.write.Exec(`
			UPDATE jobs SET status = 'failed', finished_at = ?, last_error = ?, claim_token = NULL
			WHERE id = ? AND status = 'running' AND claim_token = ?`,
			now, errMsg, id, claimToken)
		changed, err = asyncApplied(res, err)
		return changed, changed, err
	}
	// Same clamped exponential backoff as MarkJobFailure. The token is cleared
	// so a late write from this attempt cannot land after the row is reclaimed.
	shift := attempts
	if shift > 12 {
		shift = 12
	}
	delaySec := 1 << shift
	if delaySec > 3600 {
		delaySec = 3600
	}
	next := now.Add(time.Duration(delaySec) * time.Second)
	res, err := db.write.Exec(`
		UPDATE jobs SET status = 'pending', started_at = NULL, last_error = ?, scheduled_at = ?, claim_token = NULL
		WHERE id = ? AND status = 'running' AND claim_token = ?`,
		errMsg, next, id, claimToken)
	changed, err = asyncApplied(res, err)
	return false, changed, err
}

// RetryJob conditionally reopens a failed job. It never resets running,
// succeeded, or already-pending work: pending is an idempotent no-op for
// older clients, and the other states are racing a live attempt or history.
// The returned status is the row's state after the call.
func (db *Database) RetryJob(id string) (status string, changed bool, err error) {
	tx, err := db.write.Begin()
	if err != nil {
		return "", false, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`
		UPDATE jobs SET status = 'pending', scheduled_at = ?, attempts = 0,
		                started_at = NULL, finished_at = NULL, last_error = NULL, claim_token = NULL
		WHERE id = ? AND status = 'failed'`, time.Now().UTC(), id)
	changed, err = asyncApplied(res, err)
	if err != nil {
		return "", false, err
	}
	if changed {
		if err := tx.Commit(); err != nil {
			return "", false, err
		}
		return "pending", true, nil
	}
	// Classify the same state the CAS observed, not a later completion.
	if err := tx.QueryRow(`SELECT status FROM jobs WHERE id = ?`, id).Scan(&status); err != nil {
		return "", false, err
	}
	return status, false, nil
}

// DeleteJob removes a single job row.
func (db *Database) DeleteJob(id string) error {
	_, err := db.write.Exec(`DELETE FROM jobs WHERE id = ?`, id)
	return err
}

// StuckLease is how long a row may sit in 'running' before RequeueStuck
// treats its worker as gone. Generous relative to any real job, because
// requeueing a job that is actually still running would double-execute it.
// The scheduler separately protects claims this process still owns; the lease
// is the recovery policy for rows left by a previous process.
const StuckLease = 30 * time.Minute

// RequeueStuck returns jobs and webhook deliveries abandoned in 'running'
// back to 'pending'.
//
// Claiming flips a row to 'running', and only 'pending' rows are ever
// claimed again. There was no lease, no visibility timeout, and no boot
// reconcile, so a restart mid-job -- a deploy, an OOM kill, or simply a
// shutdown where Scheduler.Stop's grace period expires while work is still
// running, which it logs as happening -- stranded that row forever. It was
// never retried despite max_attempts, never marked failed, and invisible in
// failed lists; the only recovery was retrying each one by hand.
//
// Rows that have already exhausted max_attempts are failed rather than
// requeued, so an unrunnable job cannot cycle forever.
func (db *Database) RequeueStuck(now time.Time) (jobs int64, deliveries int64, err error) {
	return db.RequeueStuckExcept(now, nil)
}

// RequeueStuckExcept is RequeueStuck with an explicit set of legacy job ids
// that this process currently owns. Those rows are skipped in both the requeue
// and exhausted branches, so legitimate work that outlives the lease is never
// yanked from under its running attempt. Webhook deliveries have no in-process
// ownership set and keep their existing age-based recovery.
func (db *Database) RequeueStuckExcept(now time.Time, protectedJobIDs []string) (jobs int64, deliveries int64, err error) {
	cutoff := now.UTC().Add(-StuckLease)

	protectedSQL := ""
	protectedArgs := make([]any, 0, len(protectedJobIDs))
	if len(protectedJobIDs) > 0 {
		marks := make([]string, len(protectedJobIDs))
		for i, id := range protectedJobIDs {
			marks[i] = "?"
			protectedArgs = append(protectedArgs, id)
		}
		protectedSQL = " AND id NOT IN (" + strings.Join(marks, ",") + ")"
	}

	requeueArgs := append([]any{cutoff}, protectedArgs...)
	res, err := db.write.Exec(`
		UPDATE jobs SET status = 'pending', started_at = NULL, claim_token = NULL
		WHERE status = 'running'
		  AND (started_at IS NULL OR started_at < ?)
		  AND attempts < max_attempts`+protectedSQL, requeueArgs...)
	if err != nil {
		return 0, 0, fmt.Errorf("requeue stuck jobs: %w", err)
	}
	jobs, _ = res.RowsAffected()

	failArgs := append([]any{now.UTC(), cutoff}, protectedArgs...)
	if _, err := db.write.Exec(`
		UPDATE jobs SET status = 'failed', finished_at = ?, claim_token = NULL,
		    last_error = COALESCE(NULLIF(last_error, ''), 'abandoned: worker did not report a result')
		WHERE status = 'running'
		  AND (started_at IS NULL OR started_at < ?)
		  AND attempts >= max_attempts`+protectedSQL, failArgs...); err != nil {
		return jobs, 0, fmt.Errorf("fail exhausted stuck jobs: %w", err)
	}

	res, err = db.write.Exec(`
		UPDATE webhook_deliveries SET status = 'pending', started_at = NULL
		WHERE status = 'running'
		  AND (started_at IS NULL OR started_at < ?)
		  AND attempts < max_attempts`, cutoff)
	if err != nil {
		return jobs, 0, fmt.Errorf("requeue stuck deliveries: %w", err)
	}
	deliveries, _ = res.RowsAffected()

	if _, err := db.write.Exec(`
		UPDATE webhook_deliveries SET status = 'failed', finished_at = ?,
		    last_error = COALESCE(NULLIF(last_error, ''), 'abandoned: worker did not report a result')
		WHERE status = 'running'
		  AND (started_at IS NULL OR started_at < ?)
		  AND attempts >= max_attempts`, now.UTC(), cutoff); err != nil {
		return jobs, deliveries, fmt.Errorf("fail exhausted stuck deliveries: %w", err)
	}

	return jobs, deliveries, nil
}
