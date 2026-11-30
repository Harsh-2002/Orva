package mcp

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/database"
)

func newVacuumMCP(t *testing.T, perms permSet) (*Registry, *database.Database) {
	t.Helper()
	dir := t.TempDir()
	db, err := database.New(filepath.Join(dir, "orva.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return BuildAgentRegistry(Deps{DB: db, DataDir: dir}, perms), db
}

func seedMCPFreePages(t *testing.T, db *database.Database) {
	t.Helper()
	if _, err := db.WriteDB().Exec(`CREATE TABLE vacuum_probe (id INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.WriteDB().Begin()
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
	if _, err := db.WriteDB().Exec(`DELETE FROM vacuum_probe`); err != nil {
		t.Fatal(err)
	}
	if got := mcpFreePages(t, db); got == 0 {
		t.Fatal("seed produced no free pages; the test cannot detect a VACUUM")
	}
}

func mcpFreePages(t *testing.T, db *database.Database) int {
	t.Helper()
	var n int
	if err := db.ReadDB().QueryRow(`PRAGMA freelist_count`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// pinMCPReader holds a read transaction so a TRUNCATE checkpoint reports
// busy. The release function is idempotent.
func pinMCPReader(t *testing.T, db *database.Database) func() {
	t.Helper()
	ctx := context.Background()
	conn, err := db.ReadDB().Conn(ctx)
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

func zeroMCPBusyTimeout(t *testing.T, db *database.Database) {
	t.Helper()
	if _, err := db.WriteDB().Exec(`PRAGMA busy_timeout=0`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.WriteDB().Exec(`PRAGMA busy_timeout=10000`) })
}

func dispatchMCPVacuum(t *testing.T, reg *Registry, confirm bool) (SystemVacuumOutput, error) {
	t.Helper()
	args, err := json.Marshal(SystemVacuumInput{Confirm: confirm})
	if err != nil {
		t.Fatal(err)
	}
	out, err := reg.Dispatch(context.Background(), "system_vacuum", args)
	if err != nil {
		return SystemVacuumOutput{}, err
	}
	got, ok := out.(SystemVacuumOutput)
	if !ok {
		t.Fatalf("dispatch returned %T, want SystemVacuumOutput", out)
	}
	return got, nil
}

func TestSystemVacuumDryRunLeavesDatabaseAlone(t *testing.T) {
	reg, db := newVacuumMCP(t, permSet{permAdmin: true})
	seedMCPFreePages(t, db)
	pinned := mcpFreePages(t, db)

	got, err := dispatchMCPVacuum(t, reg, false)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !got.DryRun || got.BeforeBytes <= 0 || got.ReclaimableBytes <= 0 {
		t.Fatalf("unexpected dry-run output: %+v", got)
	}
	if after := mcpFreePages(t, db); after != pinned {
		t.Fatalf("free pages = %d after dry run, want %d: the tool touched the DB", after, pinned)
	}
}

// The regression: system_vacuum used Exec for the checkpoint, discarded its
// busy row, and compacted an uncheckpointed WAL. A held reader must produce
// an error that says VACUUM did not run, and the freelist must be untouched.
func TestSystemVacuumStopsWhenCheckpointIsBusy(t *testing.T) {
	reg, db := newVacuumMCP(t, permSet{permAdmin: true})
	seedMCPFreePages(t, db)
	pinned := mcpFreePages(t, db)

	release := pinMCPReader(t, db)
	defer release()
	zeroMCPBusyTimeout(t, db)

	_, err := dispatchMCPVacuum(t, reg, true)
	if err == nil {
		t.Fatal("confirmed vacuum reported success after a busy checkpoint")
	}
	if !strings.Contains(err.Error(), "wal_checkpoint") || !strings.Contains(err.Error(), "no VACUUM was run") {
		t.Fatalf("error = %q, want wal_checkpoint busy and no-VACUUM notice", err)
	}
	if after := mcpFreePages(t, db); after != pinned {
		t.Fatalf("free pages = %d after a busy checkpoint, want %d: VACUUM ran anyway", after, pinned)
	}
}

// The MCP tool and the REST route must share one instance-wide lock.
func TestSystemVacuumSharesInstanceExclusion(t *testing.T) {
	reg, db := newVacuumMCP(t, permSet{permAdmin: true})

	holder, err := db.WriteDB().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	waits := db.WriteDB().Stats().WaitCount
	done := make(chan error, 1)
	go func() {
		_, err := db.Vacuum(context.Background())
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for db.WriteDB().Stats().WaitCount <= waits {
		if time.Now().After(deadline) {
			t.Fatal("the running pass never reached the write connection")
		}
		time.Sleep(5 * time.Millisecond)
	}

	_, err = dispatchMCPVacuum(t, reg, true)
	if err == nil || !strings.Contains(err.Error(), "another VACUUM is already running") {
		t.Fatalf("confirmed vacuum during a running pass: %v", err)
	}

	if err := holder.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("running pass: %v", err)
	}
}

func TestSystemVacuumConfirmRunsPass(t *testing.T) {
	reg, db := newVacuumMCP(t, permSet{permAdmin: true})
	seedMCPFreePages(t, db)

	got, err := dispatchMCPVacuum(t, reg, true)
	if err != nil {
		t.Fatalf("confirmed vacuum: %v", err)
	}
	if got.DryRun || got.BeforeBytes <= 0 || got.AfterBytes <= 0 || got.FreedBytes < 0 || got.DurationMS < 0 {
		t.Fatalf("unexpected success output: %+v", got)
	}
	if after := mcpFreePages(t, db); after != 0 {
		t.Fatalf("free pages = %d after VACUUM, want 0", after)
	}
}

func TestSystemVacuumRequiresAdmin(t *testing.T) {
	reg, _ := newVacuumMCP(t, permSet{"read": true})
	if reg.Get("system_vacuum") != nil {
		t.Fatal("read-only principal can see system_vacuum")
	}
	if _, err := reg.Dispatch(context.Background(), "system_vacuum", json.RawMessage(`{"confirm":true}`)); err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Fatalf("read-only principal dispatch error = %v, want unknown tool", err)
	}
}
