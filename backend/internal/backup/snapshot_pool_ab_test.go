package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/internal/ids"
)

func TestSnapshotPoolAB(t *testing.T) {
	if os.Getenv("ORVA_RUN_SNAPSHOT_POOL_AB") != "scratch" {
		t.Skip("opt-in scratch benchmark")
	}
	n, err := strconv.Atoi(os.Getenv("ORVA_SNAPSHOT_POOL_AB_ROWS"))
	if err != nil || n < 100_000 || n > 1_000_000 {
		t.Fatal("set ORVA_SNAPSHOT_POOL_AB_ROWS to a history size between 100000 and 1000000")
	}
	for i, pool := range []string{"writer", "reader", "reader", "writer"} {
		t.Run(fmt.Sprintf("%d-%s", i+1, pool), func(t *testing.T) {
			snapshotPoolTrial(t, n, pool)
		})
	}
}

func snapshotPoolTrial(t *testing.T, n int, pool string) {
	t.Helper()
	root := t.TempDir()
	dbPath := filepath.Join(root, "orva.db")
	db, err := database.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	fn := &database.Function{
		ID: ids.New(), Name: "snapshot-ab", Runtime: "node", Entrypoint: "handler.js",
		TimeoutMS: 5000, MemoryMB: 64, CPUs: 0.25, NetworkMode: "none", Status: "active",
	}
	if err := db.InsertFunction(fn); err != nil {
		t.Fatal(err)
	}
	if _, err := db.WriteDB().Exec(`WITH RECURSIVE seq(n) AS (
		VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n < ?
	) INSERT INTO executions (id, function_id, status, started_at, duration_ms, status_code)
	SELECT printf('fixture-%09d', n), ?, 'success', datetime('2025-01-01', '+' || n || ' seconds'), 10, 200 FROM seq`, n, fn.ID); err != nil {
		t.Fatal(err)
	}
	// Start each arm with the same checkpoint state.
	var busy, frames, backfilled int
	if err := db.WriteDB().QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &frames, &backfilled); err != nil || busy != 0 {
		t.Fatalf("seed checkpoint: busy=%d err=%v", busy, err)
	}
	// This value exists only in the source WAL when the copy starts.
	const baseline = 17
	if _, err := db.KVIncr(fn.ID, "writes", baseline, nil); err != nil {
		t.Fatal(err)
	}
	type writeSample struct {
		count     int
		latencies []time.Duration
		err       error
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	writerStarted := make(chan struct{})
	writerDone := make(chan writeSample, 1)
	go func() {
		var result writeSample
		defer func() { writerDone <- result }()
		tick := time.NewTicker(2 * time.Millisecond)
		defer tick.Stop()
		close(writerStarted)
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				started := time.Now()
				// Let an in-flight write finish so the live count is exact.
				if _, err := db.KVIncr(fn.ID, "writes", 1, nil); err != nil {
					result.err = err
					return
				}
				result.count++
				result.latencies = append(result.latencies, time.Since(started))
			}
		}
	}()
	<-writerStarted
	source := db.WriteDB()
	if pool == "reader" {
		source = db.ReadDB()
	}
	out := filepath.Join(root, "snapshot.db")
	started := time.Now()
	snapshotErr := SnapshotDB(source, out)
	elapsed := time.Since(started)
	cancel()
	result := <-writerDone
	if snapshotErr != nil || result.err != nil {
		t.Fatalf("snapshot=%v writer=%v", snapshotErr, result.err)
	}
	wal, err := os.Stat(dbPath + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	live := snapshotCounter(t, dbPath, fn.ID, n)
	captured := snapshotCounter(t, out, fn.ID, n)
	if live != baseline+result.count || captured < baseline || captured > live {
		t.Fatalf("invalid counters: live=%d captured=%d baseline=%d writes=%d", live, captured, baseline, result.count)
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(out + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected standalone snapshot without %s: %v", suffix, err)
		}
	}
	if err := validateStagedDB(out); err != nil {
		t.Fatalf("snapshot integrity: %v", err)
	}
	var maxWaitMS float64
	if len(result.latencies) > 0 {
		maxWaitMS = float64(slices.Max(result.latencies)) / float64(time.Millisecond)
	}
	ev, err := json.Marshal(map[string]any{
		"pool": pool, "rows": n, "snapshot_ms": float64(elapsed) / float64(time.Millisecond),
		"kv_commits_during_trial": result.count, "snapshot_kv_value": captured,
		"max_kv_ms": maxWaitMS, "wal_bytes_after_snapshot": wal.Size(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("SNAPSHOT_AB %s", ev)
}

func snapshotCounter(t *testing.T, dbPath, fnID string, expectedRows int) int {
	t.Helper()
	db, err := database.OpenReadOnly(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var rows int
	if err := db.QueryRow(`SELECT count(*) FROM executions WHERE function_id=?`, fnID).Scan(&rows); err != nil || rows != expectedRows {
		t.Fatalf("snapshot history rows=%d want=%d err=%v", rows, expectedRows, err)
	}
	var counter int
	if err := db.QueryRow(`SELECT COALESCE((SELECT CAST(value AS INTEGER) FROM kv_store WHERE function_id=? AND key='writes'),0)`, fnID).Scan(&counter); err != nil {
		t.Fatal(err)
	}
	return counter
}
