package database

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func kvTestFn(t *testing.T, db *Database, id string) {
	t.Helper()
	fn := &Function{
		ID: id, Name: id, Runtime: "node", Entrypoint: "handler.js",
		TimeoutMS: 30000, MemoryMB: 64, CPUs: 0.5,
		EnvVars: map[string]string{}, NetworkMode: "none", Status: "active",
	}
	if err := db.InsertFunction(fn); err != nil {
		t.Fatal(err)
	}
}

// TestKVIncr covers the atomic counter the CLI `kv incr` and MCP kv_incr both
// drive: create-at-delta, accumulate (incl. negative), and the not-an-integer
// guard.
func TestKVIncr(t *testing.T) {
	db := newTestDB(t)
	kvTestFn(t, db, "fn_kvincr12345")

	// Fresh key is created at the delta.
	if v, err := db.KVIncr("fn_kvincr12345", "n", 1, nil); err != nil || v != 1 {
		t.Fatalf("first incr: v=%d err=%v (want 1, nil)", v, err)
	}
	if v, err := db.KVIncr("fn_kvincr12345", "n", 5, nil); err != nil || v != 6 {
		t.Fatalf("second incr: v=%d err=%v (want 6, nil)", v, err)
	}
	if v, err := db.KVIncr("fn_kvincr12345", "n", -2, nil); err != nil || v != 4 {
		t.Fatalf("negative incr: v=%d err=%v (want 4, nil)", v, err)
	}

	// A non-integer value cannot be incremented.
	if err := db.KVPut("fn_kvincr12345", "s", []byte(`"abc"`), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.KVIncr("fn_kvincr12345", "s", 1, nil); err == nil {
		t.Error("expected incr on a non-integer value to error")
	}
}

// kvStoredRow is the full on-disk shape, so a rejected increment can be shown
// to change nothing at all — not just the value bytes.
type kvStoredRow struct {
	value     string
	expiresAt sql.NullTime
	createdAt time.Time
	updatedAt time.Time
}

func readKVStoredRow(t *testing.T, db *Database, functionID, key string) kvStoredRow {
	t.Helper()
	var row kvStoredRow
	err := db.read.QueryRow(
		`SELECT value, expires_at, created_at, updated_at FROM kv_store WHERE function_id = ? AND key = ?`,
		functionID, key).Scan(&row.value, &row.expiresAt, &row.createdAt, &row.updatedAt)
	if err != nil {
		t.Fatalf("read stored row %q: %v", key, err)
	}
	return row
}

func sameKVStoredRow(a, b kvStoredRow) bool {
	if a.value != b.value || a.expiresAt.Valid != b.expiresAt.Valid ||
		!a.createdAt.Equal(b.createdAt) || !a.updatedAt.Equal(b.updatedAt) {
		return false
	}
	return !a.expiresAt.Valid || a.expiresAt.Time.Equal(b.expiresAt.Time)
}

func assertKVStoredValue(t *testing.T, db *Database, functionID, key, want string) {
	t.Helper()
	entry, err := db.KVGet(functionID, key)
	if err != nil {
		t.Fatalf("get %q: %v", key, err)
	}
	if string(entry.Value) != want {
		t.Fatalf("stored %q = %q, want %q", key, entry.Value, want)
	}
}

// assertKVIncrRejected requires the typed rejection and pins that value, TTL
// and both timestamps survive it untouched.
func assertKVIncrRejected(t *testing.T, db *Database, functionID, key string, delta int64, want error) {
	t.Helper()
	before := readKVStoredRow(t, db, functionID, key)
	if _, err := db.KVIncr(functionID, key, delta, nil); !errors.Is(err, want) {
		t.Fatalf("incr by %d on %q: err=%v, want %v", delta, key, err, want)
	}
	after := readKVStoredRow(t, db, functionID, key)
	if !sameKVStoredRow(before, after) {
		t.Fatalf("rejected incr by %d on %q changed the row: before=%+v after=%+v", delta, key, before, after)
	}
}

// TestKVIncrRejectsUnparseableStoredValue covers the values a counter cannot
// consume: syntax the decimal parser refuses and integers beyond int64 (both
// bare and JSON-string forms). The old hand-rolled parser wrapped these.
func TestKVIncrRejectsUnparseableStoredValue(t *testing.T) {
	db := newTestDB(t)
	const fn = "fn_kvparseguard"
	kvTestFn(t, db, fn)
	ttl := 3600
	for _, tc := range []struct{ name, stored string }{
		{"bare above max", `9223372036854775808`},
		{"bare below min", `-9223372036854775809`},
		{"quoted above max", `"9223372036854775808"`},
		{"quoted below min", `"-9223372036854775809"`},
		{"bare far above max", `1` + strings.Repeat("0", 30)},
		{"quoted far above max", `"1` + strings.Repeat("0", 30) + `"`},
		{"quoted whitespace", `" 42"`},
		{"bare exponent", `4e2`},
		{"quoted decimal", `"4.0"`},
		{"quoted empty", `""`},
		{"quoted sign only", `"-"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := "k-" + tc.name
			if err := db.KVPut(fn, key, []byte(tc.stored), &ttl); err != nil {
				t.Fatalf("seed %q: %v", tc.stored, err)
			}
			assertKVIncrRejected(t, db, fn, key, 1, ErrKVNotInteger)
			assertKVIncrRejected(t, db, fn, key, -1, ErrKVNotInteger)
		})
	}
}

func TestKVIncrRejectsAdditionOverflow(t *testing.T) {
	db := newTestDB(t)
	const fn = "fn_kvoverflow12"
	kvTestFn(t, db, fn)
	ttl := 3600

	t.Run("positive", func(t *testing.T) {
		if err := db.KVPut(fn, "max", []byte(`9223372036854775807`), &ttl); err != nil {
			t.Fatal(err)
		}
		assertKVIncrRejected(t, db, fn, "max", 1, ErrKVIncrOverflow)
		assertKVIncrRejected(t, db, fn, "max", math.MaxInt64, ErrKVIncrOverflow)
	})
	t.Run("negative", func(t *testing.T) {
		if err := db.KVPut(fn, "min", []byte(`-9223372036854775808`), &ttl); err != nil {
			t.Fatal(err)
		}
		assertKVIncrRejected(t, db, fn, "min", -1, ErrKVIncrOverflow)
		assertKVIncrRejected(t, db, fn, "min", math.MinInt64, ErrKVIncrOverflow)
	})
}

func TestKVIncrInt64Boundaries(t *testing.T) {
	db := newTestDB(t)
	const fn = "fn_kvboundary12"
	kvTestFn(t, db, fn)

	if v, err := db.KVIncr(fn, "max", math.MaxInt64, nil); err != nil || v != math.MaxInt64 {
		t.Fatalf("create at max: v=%d err=%v", v, err)
	}
	assertKVStoredValue(t, db, fn, "max", `9223372036854775807`)
	if v, err := db.KVIncr(fn, "max", 0, nil); err != nil || v != math.MaxInt64 {
		t.Fatalf("re-read stored max: v=%d err=%v", v, err)
	}
	if v, err := db.KVIncr(fn, "max", -1, nil); err != nil || v != math.MaxInt64-1 {
		t.Fatalf("max-1: v=%d err=%v", v, err)
	}

	if v, err := db.KVIncr(fn, "min", math.MinInt64, nil); err != nil || v != math.MinInt64 {
		t.Fatalf("create at min: v=%d err=%v", v, err)
	}
	assertKVStoredValue(t, db, fn, "min", `-9223372036854775808`)
	if v, err := db.KVIncr(fn, "min", 0, nil); err != nil || v != math.MinInt64 {
		t.Fatalf("re-read stored min: v=%d err=%v", v, err)
	}
	if v, err := db.KVIncr(fn, "min", 1, nil); err != nil || v != math.MinInt64+1 {
		t.Fatalf("min+1: v=%d err=%v", v, err)
	}

	if v, err := db.KVIncr(fn, "zero", math.MinInt64, nil); err != nil || v != math.MinInt64 {
		t.Fatalf("delta min from missing: v=%d err=%v", v, err)
	}
	assertKVStoredValue(t, db, fn, "zero", `-9223372036854775808`)

	// Opposite extremes still fit; the guard must not reject them.
	if v, err := db.KVIncr(fn, "mix-high", math.MaxInt64, nil); err != nil || v != math.MaxInt64 {
		t.Fatalf("seed mix-high: v=%d err=%v", v, err)
	}
	if v, err := db.KVIncr(fn, "mix-high", math.MinInt64, nil); err != nil || v != -1 {
		t.Fatalf("max + min: v=%d err=%v", v, err)
	}
	if v, err := db.KVIncr(fn, "mix-low", math.MinInt64, nil); err != nil || v != math.MinInt64 {
		t.Fatalf("seed mix-low: v=%d err=%v", v, err)
	}
	if v, err := db.KVIncr(fn, "mix-low", math.MaxInt64, nil); err != nil || v != -1 {
		t.Fatalf("min + max: v=%d err=%v", v, err)
	}
}

// TestKVIncrAcceptsInRangeIntegerSyntax keeps the forms the old parser already
// accepted: a JSON string or a bare number, an explicit plus sign, leading
// zeros and negative zero. The rewrite must not narrow that set.
func TestKVIncrAcceptsInRangeIntegerSyntax(t *testing.T) {
	db := newTestDB(t)
	const fn = "fn_kvsyntax12345"
	kvTestFn(t, db, fn)
	for _, tc := range []struct {
		name   string
		stored string
		delta  int64
		want   int64
	}{
		{"bare", `42`, 1, 43},
		{"quoted", `"42"`, 1, 43},
		{"quoted plus", `"+42"`, 1, 43},
		{"quoted leading zeros", `"0042"`, 1, 43},
		{"quoted long leading zeros", `"` + strings.Repeat("0", 40) + `42"`, 1, 43},
		{"bare negative zero", `-0`, 1, 1},
		{"quoted negative", `"-7"`, 1, -6},
		{"bare max", `9223372036854775807`, 0, math.MaxInt64},
		{"quoted min", `"-9223372036854775808"`, 0, math.MinInt64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := "k-" + tc.name
			if err := db.KVPut(fn, key, []byte(tc.stored), nil); err != nil {
				t.Fatalf("seed %q: %v", tc.stored, err)
			}
			v, err := db.KVIncr(fn, key, tc.delta, nil)
			if err != nil || v != tc.want {
				t.Fatalf("incr by %d on %q: v=%d err=%v, want %d", tc.delta, tc.stored, v, err, tc.want)
			}
			assertKVStoredValue(t, db, fn, key, strconv.FormatInt(tc.want, 10))
		})
	}
}

// TestKVCAS covers compare-and-swap: insert-if-absent (expected=nil), match,
// and the precondition-miss path that returns the current value (the lock /
// optimistic-concurrency primitive the CLI `kv cas` exposes).
func TestKVCAS(t *testing.T) {
	db := newTestDB(t)
	kvTestFn(t, db, "fn_kvcas123456")

	// Insert-if-absent: expected=nil on a missing key swaps.
	if ok, _, err := db.KVCAS("fn_kvcas123456", "lock", nil, []byte(`"held"`), nil); err != nil || !ok {
		t.Fatalf("insert-if-absent: ok=%v err=%v (want true, nil)", ok, err)
	}
	// expected=nil on an existing key fails (already held), returns current.
	ok, current, err := db.KVCAS("fn_kvcas123456", "lock", nil, []byte(`"other"`), nil)
	if err != nil || ok {
		t.Fatalf("insert-if-absent on existing: ok=%v err=%v (want false, nil)", ok, err)
	}
	if string(current) != `"held"` {
		t.Errorf("expected current=%q, got %q", `"held"`, string(current))
	}
	// Matching expected swaps.
	if ok, _, err := db.KVCAS("fn_kvcas123456", "lock", []byte(`"held"`), []byte(`"taken"`), nil); err != nil || !ok {
		t.Fatalf("matching cas: ok=%v err=%v (want true, nil)", ok, err)
	}
	// Stale expected fails and returns the new current.
	ok, current, err = db.KVCAS("fn_kvcas123456", "lock", []byte(`"held"`), []byte(`"z"`), nil)
	if err != nil || ok {
		t.Fatalf("stale cas: ok=%v err=%v (want false, nil)", ok, err)
	}
	if string(current) != `"taken"` {
		t.Errorf("expected current=%q, got %q", `"taken"`, string(current))
	}
}

func TestKVValidationBoundaries(t *testing.T) {
	db := newTestDB(t)
	kvTestFn(t, db, "fn_kvlimits123")

	key256 := strings.Repeat("界", 256)
	if err := db.KVPut("fn_kvlimits123", key256, []byte(`null`), nil); err != nil {
		t.Fatalf("256-character key rejected: %v", err)
	}
	if err := db.KVPut("fn_kvlimits123", key256+"x", []byte(`null`), nil); err == nil {
		t.Fatal("257-character key accepted")
	}
	value64KiB := []byte(`"` + strings.Repeat("x", KVMaxValueBytes-2) + `"`)
	if err := db.KVPut("fn_kvlimits123", "max", value64KiB, nil); err != nil {
		t.Fatalf("64 KiB value rejected: %v", err)
	}
	if err := db.KVPut("fn_kvlimits123", "too-big", append(value64KiB, ' '), nil); err == nil {
		t.Fatal("value larger than 64 KiB accepted")
	}
	if err := db.KVPut("fn_kvlimits123", "bad-json", []byte(`{"broken"`), nil); err == nil {
		t.Fatal("malformed JSON accepted")
	}
}

func TestKVTTLOmitClearAndRefresh(t *testing.T) {
	db := newTestDB(t)
	kvTestFn(t, db, "fn_kvttl123456")
	ttl100 := 100
	if err := db.KVPut("fn_kvttl123456", "key", []byte(`1`), &ttl100); err != nil {
		t.Fatal(err)
	}
	first, err := db.KVGet("fn_kvttl123456", "key")
	if err != nil || first.ExpiresAt == nil {
		t.Fatalf("initial expiry missing: entry=%v err=%v", first, err)
	}
	if err := db.KVPut("fn_kvttl123456", "key", []byte(`2`), nil); err != nil {
		t.Fatal(err)
	}
	preserved, _ := db.KVGet("fn_kvttl123456", "key")
	if preserved.ExpiresAt == nil || !preserved.ExpiresAt.Equal(*first.ExpiresAt) {
		t.Fatalf("omitted TTL did not preserve expiry: first=%v next=%v", first.ExpiresAt, preserved.ExpiresAt)
	}
	ttl200 := 200
	if err := db.KVPut("fn_kvttl123456", "key", []byte(`3`), &ttl200); err != nil {
		t.Fatal(err)
	}
	refreshed, _ := db.KVGet("fn_kvttl123456", "key")
	if refreshed.ExpiresAt == nil || !refreshed.ExpiresAt.After(*preserved.ExpiresAt) {
		t.Fatalf("positive TTL did not refresh expiry: old=%v new=%v", preserved.ExpiresAt, refreshed.ExpiresAt)
	}
	zero := 0
	if err := db.KVPut("fn_kvttl123456", "key", []byte(`4`), &zero); err != nil {
		t.Fatal(err)
	}
	cleared, _ := db.KVGet("fn_kvttl123456", "key")
	if cleared.ExpiresAt != nil {
		t.Fatalf("explicit zero did not clear expiry: %v", cleared.ExpiresAt)
	}
	negative := -1
	if err := db.KVPut("fn_kvttl123456", "key", []byte(`5`), &negative); err == nil {
		t.Fatal("negative TTL accepted")
	}
}

func TestKVBatchRollsBackDatabaseFailure(t *testing.T) {
	db := newTestDB(t)
	kvTestFn(t, db, "fn_kvbatch1234")
	if _, err := db.write.Exec(`CREATE TRIGGER reject_boom BEFORE INSERT ON kv_store WHEN NEW.key = 'boom' BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
		t.Fatal(err)
	}
	ops := []KVBatchOp{
		{Op: "put", Key: "first", Value: []byte(`1`)},
		{Op: "put", Key: "boom", Value: []byte(`2`)},
	}
	if _, err := db.KVBatch("fn_kvbatch1234", ops); err == nil {
		t.Fatal("batch database failure was not returned")
	}
	if _, err := db.KVGet("fn_kvbatch1234", "first"); !errors.Is(err, ErrKVNotFound) {
		t.Fatalf("first write survived rollback: %v", err)
	}
	if got := db.KVMetrics().Rollbacks; got != 1 {
		t.Fatalf("rollback metric=%d, want 1", got)
	}
}

func TestKVCommitMetrics(t *testing.T) {
	db := newTestDB(t)
	const fn = "fn_kvcommit"
	kvTestFn(t, db, fn)
	if _, err := db.KVIncr(fn, "count", 1, nil); err != nil {
		t.Fatal(err)
	}
	if ok, _, err := db.KVCAS(fn, "count", []byte(`0`), []byte(`2`), nil); err != nil || ok {
		t.Fatalf("CAS precondition: swapped=%v err=%v", ok, err)
	}
	if _, err := db.write.Exec(`
		CREATE TABLE commit_guard (
			function_id TEXT REFERENCES functions(id) DEFERRABLE INITIALLY DEFERRED
		);
		CREATE TRIGGER reject_at_commit AFTER INSERT ON kv_store
		WHEN NEW.key = 'reject' BEGIN
			INSERT INTO commit_guard VALUES ('absent');
		END;`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.KVBatch(fn, []KVBatchOp{{Op: "put", Key: "reject", Value: []byte(`1`)}}); err == nil {
		t.Fatal("deferred constraint did not fail commit")
	}
	if _, err := db.KVGet(fn, "reject"); !errors.Is(err, ErrKVNotFound) {
		t.Fatalf("failed commit left a visible row: %v", err)
	}
	want := map[string][2]uint64{"incr": {1, 0}, "cas": {0, 0}, "batch": {1, 1}}
	for _, got := range db.KVMetrics().Commits {
		counts, ok := want[got.Operation]
		if !ok || counts != [2]uint64{got.Attempts, got.Errors} ||
			(got.Attempts > 0) != (got.ElapsedNS > 0) {
			t.Errorf("unexpected commit metrics: %+v", got)
		}
		delete(want, got.Operation)
	}
	if len(want) != 0 {
		t.Errorf("missing commit metrics: %v", want)
	}
}

func TestKVConcurrentIncrements(t *testing.T) {
	db := newTestDB(t)
	kvTestFn(t, db, "fn_kvconcurrent")
	const increments = 1000
	errs := make(chan error, increments)
	var wg sync.WaitGroup
	for i := 0; i < increments; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := db.KVIncr("fn_kvconcurrent", "counter", 1, nil)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	entry, err := db.KVGet("fn_kvconcurrent", "counter")
	if err != nil {
		t.Fatal(err)
	}
	if string(entry.Value) != "1000" {
		t.Fatalf("counter=%s, want 1000", entry.Value)
	}
}

func TestKVContextCancellation(t *testing.T) {
	db := newTestDB(t)
	kvTestFn(t, db, "fn_kvcancel1234")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := db.KVPutContext(ctx, "fn_kvcancel1234", "key", []byte(`1`), nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("KVPutContext err=%v, want context.Canceled", err)
	}
	stats := db.KVMetrics()
	if stats.Operations[1].Timeouts != 1 {
		t.Fatalf("put timeouts=%d, want 1", stats.Operations[1].Timeouts)
	}
}

func TestKVPersistsAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "persist.db")
	db, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	fn := &Function{
		ID: "fn_kvpersist123", Name: "fn-kv-persist", Runtime: "node", Entrypoint: "handler.js",
		TimeoutMS: 30000, MemoryMB: 64, CPUs: 0.5, EnvVars: map[string]string{},
		NetworkMode: "none", Status: "active",
	}
	if err := db.InsertFunction(fn); err != nil {
		t.Fatal(err)
	}
	if err := db.KVPut("fn_kvpersist123", "key", []byte(`{"ok":true}`), nil); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	entry, err := db.KVGet("fn_kvpersist123", "key")
	if err != nil {
		t.Fatal(err)
	}
	if string(entry.Value) != `{"ok":true}` {
		t.Fatalf("persisted entry=%s", entry.Value)
	}
}

// TestCountDeploymentsForFunction pins the COUNT(*) added so the deployments
// list response can carry a truncation signal.
func TestCountDeploymentsForFunction(t *testing.T) {
	db := newTestDB(t)
	kvTestFn(t, db, "fn_depcount123")

	if n, err := db.CountDeploymentsForFunction("fn_depcount123"); err != nil || n != 0 {
		t.Fatalf("empty count: n=%d err=%v (want 0, nil)", n, err)
	}

	now := time.Now().UTC()
	for i, id := range []string{"dep_count00001", "dep_count00002", "dep_count00003"} {
		d := &Deployment{
			ID: id, FunctionID: "fn_depcount123", Version: int64(i + 1),
			Status: "succeeded", Phase: "done", SubmittedAt: now.Add(time.Duration(i) * time.Second),
		}
		if err := db.InsertDeployment(d); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := db.CountDeploymentsForFunction("fn_depcount123"); err != nil || n != 3 {
		t.Fatalf("count: n=%d err=%v (want 3, nil)", n, err)
	}
}
