package database

import (
	"database/sql"
	"math"
	"sync"
	"testing"
	"time"
)

func mustEnqueueAt(t *testing.T, db *Database, j *Job, at time.Time) {
	t.Helper()
	if err := db.enqueueJobAt(j, at); err != nil {
		t.Fatalf("enqueue at %s: %v", at.Format(time.RFC3339Nano), err)
	}
}

type jobIdempotencyRow struct {
	payload  []byte
	status   string
	key      sql.NullString
	released sql.NullString
	window   int
	created  time.Time
}

func readJobIdempotencyRow(t *testing.T, db *Database, id string) jobIdempotencyRow {
	t.Helper()
	var r jobIdempotencyRow
	if err := db.read.QueryRow(`
		SELECT payload, status, idempotency_key, released_idempotency_key,
		       idempotency_window_seconds, created_at
		FROM jobs WHERE id = ?`, id).
		Scan(&r.payload, &r.status, &r.key, &r.released, &r.window, &r.created); err != nil {
		t.Fatalf("read job %s: %v", id, err)
	}
	return r
}

func countJobs(t *testing.T, db *Database, fnID string) int {
	t.Helper()
	var n int
	if err := db.read.QueryRow(`SELECT count(*) FROM jobs WHERE function_id = ?`, fnID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func idempotentJob(fnID, key string, window int, payload string) *Job {
	return &Job{
		FunctionID:               fnID,
		Payload:                  []byte(payload),
		IdempotencyKey:           key,
		IdempotencyWindowSeconds: window,
	}
}

func TestIdempotencyWindowDefaultsAndSaturation(t *testing.T) {
	if got := idempotencyWindow(0); got != 24*time.Hour {
		t.Fatalf("omitted window = %v, want 24h", got)
	}
	if got := idempotencyWindow(-30); got != 24*time.Hour {
		t.Fatalf("negative window = %v, want 24h", got)
	}
	if got := idempotencyWindow(60); got != time.Minute {
		t.Fatalf("60s window = %v", got)
	}
	// The stored seconds are not capped; only the effective duration is.
	if got := idempotencyWindow(7 * 24 * 3600); got != 7*24*time.Hour {
		t.Fatalf("7d window = %v", got)
	}
	maxInt := int64(^uint(0) >> 1)
	if maxInt > int64(math.MaxInt64)/int64(time.Second) {
		if got := idempotencyWindow(int(maxInt)); got != time.Duration(math.MaxInt64) {
			t.Fatalf("oversized window = %v, want MaxInt64 duration", got)
		}
	}
}

// The dedupe cutoff is inclusive at the exact boundary and request-defined:
// the caller's window decides whether a stored reservation still counts.
// Once outside it, the historical row keeps its payload and terminal state,
// its key moves to released_idempotency_key, and the new enqueue inserts a
// fresh row under the same key.
func TestLegacyIdempotencyWindowBoundaryIsRequestDefined(t *testing.T) {
	db, fnID := legacyJobFixture(t)
	base := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

	first := idempotentJob(fnID, "welcome", 60, `{"n":1}`)
	mustEnqueueAt(t, db, first, base)
	if first.Replayed {
		t.Fatal("first enqueue reported a replay")
	}
	if _, err := db.write.Exec(`UPDATE jobs SET status='succeeded', attempts=1, last_error='done' WHERE id=?`, first.ID); err != nil {
		t.Fatal(err)
	}

	// Just inside the window: replay the existing row, including its payload
	// and state, and never insert.
	replay := idempotentJob(fnID, "welcome", 60, `{"n":2}`)
	mustEnqueueAt(t, db, replay, base.Add(59*time.Second))
	if !replay.Replayed || replay.ID != first.ID {
		t.Fatalf("inside window replay=%v sameID=%v", replay.Replayed, replay.ID == first.ID)
	}
	if string(replay.Payload) != `{"n":1}` || replay.Status != "succeeded" || !replay.CreatedAt.Equal(base) {
		t.Fatalf("replay did not mirror the stored row: %+v", replay)
	}
	if n := countJobs(t, db, fnID); n != 1 {
		t.Fatalf("inside-window replay stored %d rows", n)
	}

	// At exactly now-window the row is still inside the window (>= cutoff).
	boundary := idempotentJob(fnID, "welcome", 60, `{"n":3}`)
	mustEnqueueAt(t, db, boundary, base.Add(60*time.Second))
	if !boundary.Replayed || boundary.ID != first.ID {
		t.Fatalf("exact boundary replay=%v sameID=%v", boundary.Replayed, boundary.ID == first.ID)
	}

	// One nanosecond past it, the reservation is expired: release the key
	// and insert a new job in the same request.
	expires := base.Add(60*time.Second + time.Nanosecond)
	fresh := idempotentJob(fnID, "welcome", 60, `{"n":4}`)
	mustEnqueueAt(t, db, fresh, expires)
	if fresh.Replayed || fresh.ID == first.ID {
		t.Fatalf("expired window replay=%v sameID=%v", fresh.Replayed, fresh.ID == first.ID)
	}
	if !fresh.CreatedAt.Equal(expires) {
		t.Fatalf("fresh created_at = %v, want %v", fresh.CreatedAt, expires)
	}
	if n := countJobs(t, db, fnID); n != 2 {
		t.Fatalf("expired-window enqueue stored %d rows, want 2", n)
	}

	old := readJobIdempotencyRow(t, db, first.ID)
	if string(old.payload) != `{"n":1}` || old.status != "succeeded" {
		t.Fatalf("historical row lost payload/state: %+v", old)
	}
	if !old.created.Equal(base) {
		t.Fatalf("historical created_at = %v, want %v", old.created, base)
	}
	if old.key.Valid || !old.released.Valid || old.released.String != "welcome" || old.window != 60 {
		t.Fatalf("historical row key metadata: key=%v released=%v window=%d", old.key, old.released, old.window)
	}
	got, err := db.GetJob(first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Payload) != `{"n":1}` || got.Status != "succeeded" || got.LastError != "done" {
		t.Fatalf("GetJob historical row: %+v", got)
	}
	rows, err := db.ListJobs("", fnID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("ListJobs returned %d rows, want 2", len(rows))
	}

	newRow := readJobIdempotencyRow(t, db, fresh.ID)
	if !newRow.key.Valid || newRow.key.String != "welcome" || newRow.released.Valid {
		t.Fatalf("new row key metadata: key=%v released=%v", newRow.key, newRow.released)
	}
	if string(newRow.payload) != `{"n":4}` || newRow.status != "pending" || newRow.window != 60 {
		t.Fatalf("new row content: %+v", newRow)
	}
}

func TestLegacyIdempotencyShortLongAndDefaultWindows(t *testing.T) {
	base := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

	t.Run("short", func(t *testing.T) {
		db, fnID := legacyJobFixture(t)
		first := idempotentJob(fnID, "short", 30, `{"n":1}`)
		mustEnqueueAt(t, db, first, base)
		second := idempotentJob(fnID, "short", 30, `{"n":2}`)
		mustEnqueueAt(t, db, second, base.Add(31*time.Second))
		if second.Replayed || second.ID == first.ID || countJobs(t, db, fnID) != 2 {
			t.Fatalf("30s window at +31s: replay=%v sameID=%v rows=%d",
				second.Replayed, second.ID == first.ID, countJobs(t, db, fnID))
		}
	})

	t.Run("long", func(t *testing.T) {
		db, fnID := legacyJobFixture(t)
		window := 7 * 24 * 3600
		first := idempotentJob(fnID, "long", window, `{"n":1}`)
		mustEnqueueAt(t, db, first, base)
		inside := idempotentJob(fnID, "long", window, `{"n":2}`)
		mustEnqueueAt(t, db, inside, base.Add(6*24*time.Hour))
		if !inside.Replayed || inside.ID != first.ID {
			t.Fatalf("7d window at +6d: replay=%v sameID=%v", inside.Replayed, inside.ID == first.ID)
		}
		expired := idempotentJob(fnID, "long", window, `{"n":3}`)
		mustEnqueueAt(t, db, expired, base.Add(8*24*time.Hour))
		if expired.Replayed || expired.ID == first.ID || countJobs(t, db, fnID) != 2 {
			t.Fatalf("7d window at +8d: replay=%v sameID=%v rows=%d",
				expired.Replayed, expired.ID == first.ID, countJobs(t, db, fnID))
		}
	})

	t.Run("default", func(t *testing.T) {
		db, fnID := legacyJobFixture(t)
		first := idempotentJob(fnID, "default", 0, `{"n":1}`)
		mustEnqueueAt(t, db, first, base)
		inside := idempotentJob(fnID, "default", 0, `{"n":2}`)
		mustEnqueueAt(t, db, inside, base.Add(23*time.Hour))
		if !inside.Replayed || inside.ID != first.ID {
			t.Fatalf("default window at +23h: replay=%v sameID=%v", inside.Replayed, inside.ID == first.ID)
		}
		expired := idempotentJob(fnID, "default", 0, `{"n":3}`)
		mustEnqueueAt(t, db, expired, base.Add(25*time.Hour))
		if expired.Replayed || expired.ID == first.ID || countJobs(t, db, fnID) != 2 {
			t.Fatalf("default window at +25h: replay=%v sameID=%v rows=%d",
				expired.Replayed, expired.ID == first.ID, countJobs(t, db, fnID))
		}
		if row := readJobIdempotencyRow(t, db, expired.ID); row.window != 0 {
			t.Fatalf("default window stored as %d, want 0 (request omitted)", row.window)
		}
	})
}

// A positive window near the integer limit saturates the cutoff duration
// instead of wrapping it negative; the caller's stored/returned seconds are
// unchanged.
func TestLegacyIdempotencyOversizedWindow(t *testing.T) {
	db, fnID := legacyJobFixture(t)
	base := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	huge := int(^uint(0) >> 1)

	first := idempotentJob(fnID, "oversized", huge, `{"n":1}`)
	mustEnqueueAt(t, db, first, base)
	if row := readJobIdempotencyRow(t, db, first.ID); row.window != huge {
		t.Fatalf("stored window = %d, want %d", row.window, huge)
	}
	replay := idempotentJob(fnID, "oversized", huge, `{"n":2}`)
	mustEnqueueAt(t, db, replay, base.Add(time.Hour))
	if !replay.Replayed || replay.ID != first.ID || replay.IdempotencyWindowSeconds != huge {
		t.Fatalf("oversized window at +1h: replay=%v sameID=%v window=%d",
			replay.Replayed, replay.ID == first.ID, replay.IdempotencyWindowSeconds)
	}
	if n := countJobs(t, db, fnID); n != 1 {
		t.Fatalf("oversized window stored %d rows", n)
	}
}

// created_at can legitimately be written by another SQLite client in a
// different textual layout. The window decision must use the parsed instant,
// not SQL's lexical >= ordering (for example '...T12:00:00Z' sorts after
// '... 12:00:00 +0000 UTC' even at the same instant).
func TestLegacyIdempotencyMixedSQLiteTimestamps(t *testing.T) {
	base := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name       string
		stored     string
		now        time.Time
		wantReplay bool
	}{
		{"current_timestamp_exact_boundary", "2026-11-26 12:00:00", base.Add(time.Minute), true},
		{"current_timestamp_one_ns_late", "2026-11-26 12:00:00", base.Add(time.Minute + time.Nanosecond), false},
		{"rfc3339_exact_boundary", "2026-11-26T12:00:00Z", base.Add(time.Minute), true},
		{"rfc3339_one_ns_late", "2026-11-26T12:00:00Z", base.Add(time.Minute + time.Nanosecond), false},
		{"rfc3339_fractional_exact_boundary", "2026-11-26T12:00:00.000Z", base.Add(time.Minute), true},
		{"offset_exact_boundary", "2026-11-26 12:00:00+00:00", base.Add(time.Minute), true},
		{"offset_zone_exact_boundary", "2026-11-26 17:30:00+05:30", base.Add(time.Minute), true},
		{"offset_zone_one_ns_late", "2026-11-26 17:30:00+05:30", base.Add(time.Minute + time.Nanosecond), false},
		{"driver_string_exact_boundary", "2026-11-26 12:00:00 +0000 UTC", base.Add(time.Minute), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, fnID := legacyJobFixture(t)
			first := idempotentJob(fnID, "mixed", 60, `{"n":1}`)
			mustEnqueueAt(t, db, first, base)
			if _, err := db.write.Exec(`UPDATE jobs SET created_at = ? WHERE id = ?`, tc.stored, first.ID); err != nil {
				t.Fatal(err)
			}
			if row := readJobIdempotencyRow(t, db, first.ID); !row.created.Equal(base) {
				t.Fatalf("stored %q scanned as %v, want %v", tc.stored, row.created, base)
			}

			next := idempotentJob(fnID, "mixed", 60, `{"n":2}`)
			mustEnqueueAt(t, db, next, tc.now)
			if next.Replayed != tc.wantReplay {
				t.Fatalf("%q at %v: replay=%v, want %v", tc.stored, tc.now, next.Replayed, tc.wantReplay)
			}
			if tc.wantReplay {
				if next.ID != first.ID || countJobs(t, db, fnID) != 1 {
					t.Fatalf("boundary replay id=%v rows=%d", next.ID == first.ID, countJobs(t, db, fnID))
				}
				return
			}
			if next.ID == first.ID || countJobs(t, db, fnID) != 2 {
				t.Fatalf("expired mixed timestamp id=%v rows=%d", next.ID == first.ID, countJobs(t, db, fnID))
			}
			old := readJobIdempotencyRow(t, db, first.ID)
			if old.key.Valid || !old.released.Valid || old.released.String != "mixed" {
				t.Fatalf("expired mixed row not released: key=%v released=%v", old.key, old.released)
			}
		})
	}
}

// The request's window decides even when it differs from the window stored on
// the reservation. The historical row's own metadata is never rewritten.
func TestLegacyIdempotencyRequestWindowOverridesStoredMetadata(t *testing.T) {
	base := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

	t.Run("short request releases long reservation", func(t *testing.T) {
		db, fnID := legacyJobFixture(t)
		long := idempotentJob(fnID, "window", 7*24*3600, `{"n":1}`)
		mustEnqueueAt(t, db, long, base)
		short := idempotentJob(fnID, "window", 60, `{"n":2}`)
		mustEnqueueAt(t, db, short, base.Add(2*time.Minute))
		if short.Replayed || short.ID == long.ID {
			t.Fatalf("short request replay=%v sameID=%v", short.Replayed, short.ID == long.ID)
		}
		old := readJobIdempotencyRow(t, db, long.ID)
		if old.window != 7*24*3600 || old.key.Valid || !old.released.Valid {
			t.Fatalf("historical metadata rewritten: window=%d key=%v released=%v", old.window, old.key, old.released)
		}
		if row := readJobIdempotencyRow(t, db, short.ID); row.window != 60 {
			t.Fatalf("new row window = %d, want 60", row.window)
		}
	})

	t.Run("long request replays short reservation", func(t *testing.T) {
		db, fnID := legacyJobFixture(t)
		short := idempotentJob(fnID, "window", 60, `{"n":1}`)
		mustEnqueueAt(t, db, short, base)
		long := idempotentJob(fnID, "window", 7*24*3600, `{"n":2}`)
		mustEnqueueAt(t, db, long, base.Add(2*time.Minute))
		if !long.Replayed || long.ID != short.ID || long.IdempotencyWindowSeconds != 60 {
			t.Fatalf("long request replay=%v sameID=%v window=%d",
				long.Replayed, long.ID == short.ID, long.IdempotencyWindowSeconds)
		}
		if n := countJobs(t, db, fnID); n != 1 {
			t.Fatalf("long request stored %d rows", n)
		}
		row := readJobIdempotencyRow(t, db, short.ID)
		if row.window != 60 || !row.key.Valid || row.released.Valid {
			t.Fatalf("replayed reservation changed: window=%d key=%v released=%v", row.window, row.key, row.released)
		}
	})
}

// A failed insert must roll back the expired-key release with the rest of the
// transaction, leaving the old row as the active reservation.
func TestLegacyIdempotencyInsertFailureRollsBackRelease(t *testing.T) {
	db, fnID := legacyJobFixture(t)
	base := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	first := idempotentJob(fnID, "rollback", 60, `{"n":1}`)
	mustEnqueueAt(t, db, first, base)

	if _, err := db.write.Exec(`CREATE TRIGGER idempotency_fixture_fail
		BEFORE INSERT ON jobs
		WHEN NEW.idempotency_key = 'rollback'
		BEGIN SELECT RAISE(ABORT, 'fixture insert failure'); END`); err != nil {
		t.Fatal(err)
	}
	attempt := idempotentJob(fnID, "rollback", 60, `{"n":2}`)
	if err := db.enqueueJobAt(attempt, base.Add(2*time.Minute)); err == nil {
		t.Fatal("insert failure was swallowed")
	}
	old := readJobIdempotencyRow(t, db, first.ID)
	if !old.key.Valid || old.key.String != "rollback" || old.released.Valid {
		t.Fatalf("release survived failed insert: key=%v released=%v", old.key, old.released)
	}
	if n := countJobs(t, db, fnID); n != 1 {
		t.Fatalf("failed insert left %d rows", n)
	}

	if _, err := db.write.Exec(`DROP TRIGGER idempotency_fixture_fail`); err != nil {
		t.Fatal(err)
	}
	retry := idempotentJob(fnID, "rollback", 60, `{"n":3}`)
	mustEnqueueAt(t, db, retry, base.Add(2*time.Minute))
	if retry.Replayed || retry.ID == first.ID || countJobs(t, db, fnID) != 2 {
		t.Fatalf("retry after rollback replay=%v sameID=%v rows=%d",
			retry.Replayed, retry.ID == first.ID, countJobs(t, db, fnID))
	}
	old = readJobIdempotencyRow(t, db, first.ID)
	if old.key.Valid || !old.released.Valid || old.released.String != "rollback" {
		t.Fatalf("retry did not release the historical key: key=%v released=%v", old.key, old.released)
	}
}

// Concurrent enqueues of one key must commit exactly one reservation, and a
// concurrent wave after expiry must still commit exactly one new row while
// the historical row keeps its payload and released key.
func TestLegacyIdempotencyConcurrentEnqueuesShareOneReservation(t *testing.T) {
	db, fnID := legacyJobFixture(t)
	base := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

	runWave := func(at time.Time, payloadPrefix string) []*Job {
		t.Helper()
		const n = 16
		results := make([]*Job, n)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range n {
			wg.Go(func() {
				j := idempotentJob(fnID, "shared", 3600, payloadPrefix+string(rune('a'+i)))
				<-start
				results[i] = j
				if err := db.enqueueJobAt(j, at); err != nil {
					t.Errorf("enqueue %d: %v", i, err)
				}
			})
		}
		close(start)
		wg.Wait()
		return results
	}

	firstWave := runWave(base, "first-")
	ids := map[string]bool{}
	fresh := 0
	var winner *Job
	for _, j := range firstWave {
		if j == nil {
			t.Fatal("enqueue did not return a job")
		}
		ids[j.ID] = true
		if !j.Replayed {
			fresh++
			winner = j
		}
	}
	if len(ids) != 1 || fresh != 1 {
		t.Fatalf("first wave: ids=%d fresh=%d, want 1/1", len(ids), fresh)
	}
	for _, j := range firstWave {
		if j.Replayed && string(j.Payload) != string(winner.Payload) {
			t.Fatalf("replay mirrored payload %q, winner had %q", j.Payload, winner.Payload)
		}
	}
	if n := countJobs(t, db, fnID); n != 1 {
		t.Fatalf("first wave stored %d rows", n)
	}
	originalID := firstWave[0].ID
	original := readJobIdempotencyRow(t, db, originalID)

	secondWave := runWave(base.Add(2*time.Hour), "second-")
	ids = map[string]bool{}
	fresh = 0
	for _, j := range secondWave {
		if j == nil {
			t.Fatal("second wave enqueue did not return a job")
		}
		ids[j.ID] = true
		if !j.Replayed {
			fresh++
		}
	}
	if len(ids) != 1 || fresh != 1 {
		t.Fatalf("second wave: ids=%d fresh=%d, want 1/1", len(ids), fresh)
	}
	if n := countJobs(t, db, fnID); n != 2 {
		t.Fatalf("second wave stored %d rows, want 2", n)
	}
	if ids[originalID] {
		t.Fatal("second wave reused the expired reservation")
	}

	old := readJobIdempotencyRow(t, db, originalID)
	if string(old.payload) != string(original.payload) || old.status != original.status || old.key.Valid {
		t.Fatalf("historical row changed: payload=%q status=%q key=%v", old.payload, old.status, old.key)
	}
	if !old.released.Valid || old.released.String != "shared" {
		t.Fatalf("historical key not retained: %+v", old.released)
	}

	var v2 int
	if err := db.read.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='job_idempotency_v2'`).Scan(&v2); err != nil {
		t.Fatal(err)
	}
	if v2 != 0 {
		t.Fatal("legacy enqueue created the managed idempotency table")
	}
}
