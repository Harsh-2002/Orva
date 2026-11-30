package database

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func newVacuumDB(t *testing.T) *Database {
	t.Helper()
	db, err := New(filepath.Join(t.TempDir(), "vacuum.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// seedFreePages fills pages, then frees them, so VACUUM has something to
// repack. freelist_count witnesses the difference: a checkpoint leaves it
// alone, VACUUM clears it.
func seedFreePages(t *testing.T, db *Database) {
	t.Helper()
	if _, err := db.write.Exec(`CREATE TABLE vacuum_probe (id INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.write.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 400; i++ {
		if _, err := tx.Exec(`INSERT INTO vacuum_probe (v) VALUES (hex(randomblob(64)))`); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.write.Exec(`DELETE FROM vacuum_probe`); err != nil {
		t.Fatal(err)
	}
	if got := freePages(t, db); got == 0 {
		t.Fatal("seed produced no free pages; the test cannot detect a VACUUM")
	}
}

func freePages(t *testing.T, db *Database) int {
	t.Helper()
	var n int
	if err := db.read.QueryRow(`PRAGMA freelist_count`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// pinReader holds a read transaction, which blocks a TRUNCATE checkpoint.
// The release function is idempotent.
func pinReader(t *testing.T, db *Database) func() {
	t.Helper()
	ctx := context.Background()
	conn, err := db.read.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `BEGIN`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM vacuum_probe`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	released := false
	return func() {
		if released {
			return
		}
		released = true
		_, _ = conn.ExecContext(ctx, `COMMIT`)
		_ = conn.Close()
	}
}

// zeroBusyTimeout keeps the busy-checkpoint test immediate instead of
// waiting out the DSN's 10 s busy handler. The value is restored before the
// database closes.
func zeroBusyTimeout(t *testing.T, db *Database) {
	t.Helper()
	if _, err := db.write.Exec(`PRAGMA busy_timeout=0`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.write.Exec(`PRAGMA busy_timeout=10000`)
	})
}

// The regression: wal_checkpoint reports contention through its busy row, not
// an error. The MCP tool discarded the row with Exec and then ran VACUUM
// against an uncheckpointed WAL. The coordinator must stop at busy.
func TestVacuumStopsWhenCheckpointIsBusy(t *testing.T) {
	db := newVacuumDB(t)
	seedFreePages(t, db)
	pinned := freePages(t, db)

	release := pinReader(t, db)
	defer release()
	zeroBusyTimeout(t, db)

	if _, err := db.Vacuum(context.Background()); !errors.Is(err, ErrCheckpointBusy) {
		t.Fatalf("Vacuum() error = %v, want ErrCheckpointBusy", err)
	}
	if got := freePages(t, db); got != pinned {
		t.Fatalf("free pages = %d after a busy checkpoint, want %d: VACUUM ran anyway", got, pinned)
	}

	// A failed pass must not leak the instance lock.
	release()
	if _, err := db.Vacuum(context.Background()); err != nil {
		t.Fatalf("Vacuum() after releasing the reader: %v", err)
	}
	if got := freePages(t, db); got != 0 {
		t.Fatalf("free pages = %d after VACUUM, want 0", got)
	}
	if stats := db.CheckpointStats(); stats.Busy != 1 || stats.Success != 1 || stats.Failed != 0 || stats.Elapsed <= 0 {
		t.Fatalf("checkpoint stats = %+v, want one busy, one success, and positive elapsed time", stats)
	}
}

// Both HTTP and MCP go through Database.Vacuum. While one pass is parked
// waiting for the single write connection, a second caller must be refused
// rather than queued behind it.
func TestVacuumIsExclusivePerInstance(t *testing.T) {
	db := newVacuumDB(t)
	seedFreePages(t, db)

	holder, err := db.write.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	waits := db.write.Stats().WaitCount
	done := make(chan error, 1)
	go func() {
		_, err := db.Vacuum(context.Background())
		done <- err
	}()
	if !waitFor(t, 5*time.Second, func() bool { return db.write.Stats().WaitCount > waits }) {
		t.Fatal("the running pass never waited for the write connection")
	}

	if _, err := db.Vacuum(context.Background()); !errors.Is(err, ErrVacuumInProgress) {
		t.Fatalf("concurrent Vacuum() error = %v, want ErrVacuumInProgress", err)
	}

	if err := holder.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("running Vacuum(): %v", err)
	}
	if got := freePages(t, db); got != 0 {
		t.Fatalf("free pages = %d after VACUUM, want 0", got)
	}
}

func TestVacuumHonoursCancelledContext(t *testing.T) {
	db := newVacuumDB(t)
	seedFreePages(t, db)
	pinned := freePages(t, db)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := db.Vacuum(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Vacuum() error = %v, want context.Canceled", err)
	}
	if got := freePages(t, db); got != pinned {
		t.Fatalf("free pages = %d after a cancelled pass, want %d: VACUUM ran anyway", got, pinned)
	}
}
