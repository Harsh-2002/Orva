package database

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// This is an opt-in, scratch only diagnostic for the trace list/detail read
// paths. It seeds synthetic histories in a temporary or explicitly supplied
// directory, then compares the production query against one candidate
// expression index on an identical database copy. It never touches a real
// instance and changes neither the shipping query nor its indexes:
//
//	ORVA_BENCH_TRACE_HISTORY=1 go test ./backend/internal/database \
//	  -run '^$' -bench '^BenchmarkTraceHistoryReads$' -benchtime=2x -timeout 45m -v
//
// Each case alternates baseline/candidate order every iteration, so use an
// even -benchtime to cancel first-order page-cache bias. ORVA_BENCH_TRACE_SIZES
// overrides the default 100000,500000,1000000 sizes. ORVA_BENCH_TRACE_DIR
// keeps the seeded copies (otherwise b.TempDir removes them); 1M needs about
// 2.3 GB, so point it at real disk when /tmp is tmpfs.
// ORVA_BENCH_TRACE_REPORT writes the plans and row checks as JSON.

const traceBenchCandidateIndex = `CREATE INDEX bench_executions_trace_started_jd
	ON executions(trace_id, julianday(replace(started_at, ' +0000 UTC', 'Z')), id)`

type traceBenchFixture struct {
	executions   int
	userSpans    int
	traces       int
	functions    int
	newest       time.Time
	deepestTrace string
	deepestCount int
	filterName   string
	multiRoot    int
	externalRoot int
	unparseable  int
}

type traceBenchCase struct {
	name    string
	params  ListTraceSummariesParams
	traceID string
}

type traceBenchPlan struct {
	Name               string   `json:"name"`
	BaselinePlan       []string `json:"baseline_plan"`
	CandidatePlan      []string `json:"candidate_plan,omitempty"`
	Rows               int      `json:"rows"`
	Equal              bool     `json:"equal"`
	CandidateMentioned bool     `json:"candidate_plan_mentions_index"`
}

type traceBenchSizeReport struct {
	Size           int              `json:"executions"`
	UserSpans      int              `json:"user_spans"`
	Traces         int              `json:"traces"`
	Functions      int              `json:"functions"`
	MultiRoot      int              `json:"multi_root_traces"`
	ExternalRoot   int              `json:"external_parent_roots"`
	BaselineBytes  int64            `json:"baseline_db_bytes"`
	CandidateBytes int64            `json:"candidate_db_bytes"`
	CandidateIdx   string           `json:"candidate_index"`
	Cases          []traceBenchPlan `json:"cases"`
	Formats        map[string]int   `json:"timestamp_formats"`
	Unparseable    int              `json:"unparseable_started_at"`
	DeepestTrace   string           `json:"deepest_trace_id"`
	DeepestCount   int              `json:"deepest_trace_executions"`
	SetupSeconds   float64          `json:"setup_seconds"`
}

func traceBenchID(prefix string, parts ...any) string {
	h := sha256.Sum256([]byte(fmt.Sprint(parts...)))
	return prefix + hex.EncodeToString(h[:16])
}

// traceBenchMixedTime returns one of the timestamp spellings historical rows
// can carry. Go's driver writes time.Time as "2006-01-02 15:04:05.999 -0700
// MST"; SQLite defaults wrote "2006-01-02 15:04:05"; API/older writers used
// RFC3339 and explicit offsets. All are UTC-normalised by production before
// insert, so every value here must still parse after the query's replace().
func traceBenchMixedTime(rng *rand.Rand, t time.Time) any {
	t = t.UTC()
	switch roll := rng.Intn(100); {
	case roll < 70:
		return t // driver-native Go time (space separated, +0000 UTC suffix)
	case roll < 80:
		return t.Format("2006-01-02 15:04:05.000") // SQLite datetime with millis
	case roll < 87:
		return t.Format(time.RFC3339Nano)
	case roll < 92:
		return t.Format("2006-01-02 15:04:05") // CURRENT_TIMESTAMP style
	default:
		return t.Format("2006-01-02 15:04:05-07:00") // explicit numeric offset
	}
}

func buildTraceBenchFixture(b testing.TB, path string, size int) *traceBenchFixture {
	b.Helper()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(path + suffix); err != nil && !os.IsNotExist(err) {
			b.Fatal(err)
		}
	}
	db, err := New(path)
	if err != nil {
		b.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		db.Close()
		b.Fatal(err)
	}

	rng := rand.New(rand.NewSource(0x5EED_2026))
	const functions = 64
	const filterIndex = 37
	fx := &traceBenchFixture{functions: functions, filterName: fmt.Sprintf("bench-function-%03d", filterIndex)}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	estimatedTraces := (size + 3) / 4
	step := (180 * 24 * time.Hour) / time.Duration(estimatedTraces)

	tx, err := db.write.Begin()
	if err != nil {
		db.Close()
		b.Fatal(err)
	}
	fnStmt, err := tx.Prepare(`INSERT INTO functions (id, name, runtime, entrypoint, timeout_ms, memory_mb, cpus, env_vars, network_mode, status)
		VALUES (?, ?, 'node', 'handler.js', 30000, 128, 0.5, '{}', 'none', 'active')`)
	if err != nil {
		db.Close()
		b.Fatal(err)
	}
	execStmt, err := tx.Prepare(`INSERT INTO executions (
		id, function_id, status, cold_start, duration_ms, status_code,
		container_id, error_message, started_at, finished_at,
		trace_id, span_id, parent_span_id, trigger, is_outlier)
		VALUES (?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		db.Close()
		b.Fatal(err)
	}
	spanStmt, err := tx.Prepare(`INSERT INTO user_spans (
		id, function_id, trace_id, parent_span_id, execution_id, name,
		started_at, duration_ms, attributes, status, error_message, offset_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?, ?)`)
	if err != nil {
		db.Close()
		b.Fatal(err)
	}

	for i := 0; i < functions; i++ {
		if _, err := fnStmt.Exec(fmt.Sprintf("fn-%03d", i), fmt.Sprintf("bench-function-%03d", i)); err != nil {
			db.Close()
			b.Fatal(err)
		}
	}

	remaining := size
	var previousStart time.Time
	for ordinal := 0; remaining > 0; ordinal++ {
		n := 1 + rng.Intn(7)
		if n > remaining {
			n = remaining
		}
		remaining -= n
		traceStart := base.Add(time.Duration(ordinal+1) * step)
		if ordinal%13 == 0 && ordinal > 0 {
			traceStart = previousStart // tied trace starts exercise the cursor
		}
		previousStart = traceStart
		traceID := traceBenchID("tr_", size, "/", ordinal)
		rootFn := ordinal % functions
		externalRoot := ordinal%7 == 0
		multiRoot := ordinal%11 == 0 && n >= 3
		errorTrace := ordinal%29 == 0
		outlierTrace := ordinal%97 == 0
		if traceStart.After(fx.newest) {
			fx.newest = traceStart
		}
		if externalRoot {
			fx.externalRoot++
		}
		if multiRoot {
			fx.multiRoot++
		}
		if n >= 6 && fx.deepestTrace == "" {
			fx.deepestTrace = traceID
			fx.deepestCount = n
		}
		spans := make([]string, n)
		starts := make([]time.Time, n)
		for i := 0; i < n; i++ {
			spans[i] = traceBenchID("sp_", size, "/", ordinal, "/", i)
			starts[i] = traceStart.Add(time.Duration(i) * time.Duration(1+rng.Intn(20)) * time.Millisecond)
		}

		for i := 0; i < n; i++ {
			fnIndex := rootFn
			if i > 0 {
				fnIndex = (rootFn + 1 + rng.Intn(functions-1)) % functions
				if ordinal%4 == 0 && i == 1 {
					fnIndex = filterIndex // guarantees a non-root function match
				}
			}
			status, statusCode := "success", 200
			if (errorTrace && i == ordinal%n) || rng.Intn(100) < 3 {
				status, statusCode = "error", 500
			}
			cold := 0
			if rng.Intn(100) < 8 {
				cold = 1
			}
			outlier := 0
			if outlierTrace && i == 0 {
				outlier = 1
			}
			duration := int64(5 + rng.Intn(500))
			var parent any
			if i == 0 {
				if externalRoot {
					parent = traceBenchID("ext_", size, "/", ordinal)
				}
			} else if i == 1 && multiRoot {
				parent = nil // second root-like row; earliest root still wins
			} else {
				parent = spans[i-1]
			}
			trigger := "http"
			if externalRoot && i == 0 {
				trigger = "inbound"
			} else if i > 0 {
				trigger = []string{"f2f", "job", "cron", "webhook"}[rng.Intn(4)]
			}
			finished := starts[i].Add(time.Duration(duration) * time.Millisecond)
			if _, err := execStmt.Exec(
				fmt.Sprintf("ex-%d-%d", ordinal, i), fmt.Sprintf("fn-%03d", fnIndex),
				status, cold, duration, statusCode, nil, traceBenchMixedTime(rng, starts[i]),
				finished, traceID, spans[i], parent, trigger, outlier,
			); err != nil {
				db.Close()
				b.Fatal(err)
			}
			fx.executions++

			// Roughly two thirds of executions carry one user span; every tenth
			// trace gets a second one on its root execution.
			if ordinal%3 != 0 {
				count := 1
				if ordinal%10 == 0 && i == 0 {
					count = 2
				}
				for j := 0; j < count; j++ {
					offset := time.Duration(rng.Intn(25)) * time.Millisecond
					spanStatus, spanErr := "ok", ""
					if ordinal%17 == 0 && j == 0 {
						spanStatus, spanErr = "error", "synthetic span failure"
					}
					if _, err := spanStmt.Exec(
						traceBenchID("us_", size, "/", ordinal, "/", i, "/", j),
						fmt.Sprintf("fn-%03d", fnIndex), traceID, spans[i],
						fmt.Sprintf("ex-%d-%d", ordinal, i), "stage",
						traceBenchMixedTime(rng, starts[i].Add(offset)),
						1+rng.Intn(50), spanStatus, spanErr, offset.Milliseconds(),
					); err != nil {
						db.Close()
						b.Fatal(err)
					}
					fx.userSpans++
				}
			}
		}
		fx.traces++
	}
	if err := spanStmt.Close(); err != nil {
		db.Close()
		b.Fatal(err)
	}
	if err := execStmt.Close(); err != nil {
		db.Close()
		b.Fatal(err)
	}
	if err := fnStmt.Close(); err != nil {
		db.Close()
		b.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		db.Close()
		b.Fatal(err)
	}

	for query, want := range map[string]int{
		"executions": fx.executions,
		"user_spans": fx.userSpans,
		"functions":  fx.functions,
	} {
		var got int
		if err := db.read.QueryRow("SELECT COUNT(*) FROM " + query).Scan(&got); err != nil {
			db.Close()
			b.Fatal(err)
		}
		if got != want {
			db.Close()
			b.Fatalf("seeded %s rows = %d, want %d", query, got, want)
		}
	}
	var unparseable int
	if err := db.read.QueryRow(`SELECT COUNT(*) FROM executions
		WHERE julianday(replace(started_at, ' +0000 UTC', 'Z')) IS NULL`).Scan(&unparseable); err != nil {
		db.Close()
		b.Fatal(err)
	}
	fx.unparseable = unparseable
	var spanUnparseable int
	if err := db.read.QueryRow(`SELECT COUNT(*) FROM user_spans
		WHERE julianday(replace(started_at, ' +0000 UTC', 'Z')) IS NULL`).Scan(&spanUnparseable); err != nil {
		db.Close()
		b.Fatal(err)
	}
	if spanUnparseable != 0 {
		db.Close()
		b.Fatalf("%d user spans have an unparseable started_at", spanUnparseable)
	}
	if unparseable != 0 {
		db.Close()
		b.Fatalf("%d executions have an unparseable started_at", unparseable)
	}
	if fx.deepestTrace == "" {
		db.Close()
		b.Fatal("fixture did not produce a trace with at least six executions")
	}
	if err := db.Close(); err != nil {
		b.Fatal(err)
	}
	return fx
}

func copyTraceBenchDB(b *testing.B, src, dst string) {
	b.Helper()
	if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
		b.Fatal(err)
	}
	in, err := os.Open(src)
	if err != nil {
		b.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		b.Fatal(err)
	}
	if err := out.Sync(); err != nil {
		out.Close()
		b.Fatal(err)
	}
	if err := out.Close(); err != nil {
		b.Fatal(err)
	}
}

func traceBenchQueryPlan(db *Database, q string, args []any) ([]string, error) {
	rows, err := db.read.Query("EXPLAIN QUERY PLAN "+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			return nil, err
		}
		plan = append(plan, fmt.Sprintf("%d:%d %s", id, parent, detail))
	}
	return plan, rows.Err()
}

func traceBenchSummariesEqual(a, b []TraceSummary) bool {
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return bytes.Equal(left, right)
}

func traceBenchExecutionsEqual(a, b []*Execution) bool {
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return bytes.Equal(left, right)
}

func traceBenchCases(b testing.TB, db *Database, fx *traceBenchFixture) []traceBenchCase {
	b.Helper()
	first, err := db.ListTraceSummaries(ListTraceSummariesParams{Limit: 50})
	if err != nil {
		b.Fatal(err)
	}
	if len(first) < 10 {
		b.Fatalf("first trace page has %d rows, need a cursor", len(first))
	}
	last := first[len(first)-1]
	before, beforeTrace, legacy, err := DecodeTraceCursor(EncodeTraceCursor(last.StartedAt, last.TraceID))
	if err != nil || legacy || beforeTrace == "" {
		b.Fatalf("cursor round-trip failed: %q %q %v %v", before, beforeTrace, legacy, err)
	}
	since := fx.newest.Add(-30 * 24 * time.Hour).Format(time.RFC3339Nano)
	until := fx.newest.Add(time.Hour).Format(time.RFC3339Nano)
	return []traceBenchCase{
		{name: "page_default", params: ListTraceSummariesParams{Limit: 50}},
		{name: "page_limit_one", params: ListTraceSummariesParams{Limit: 1}},
		{name: "page_limit_200", params: ListTraceSummariesParams{Limit: 200}},
		{name: "page_opaque_cursor", params: ListTraceSummariesParams{
			Limit: 50, BeforeStartedAt: before, BeforeTraceID: beforeTrace,
		}},
		{name: "page_legacy_cursor", params: ListTraceSummariesParams{
			Limit: 50, BeforeStartedAt: last.StartedAt.Format(time.RFC3339Nano), LegacyBefore: true,
		}},
		{name: "filter_function", params: ListTraceSummariesParams{Limit: 50, Function: fx.filterName}},
		{name: "filter_status_error", params: ListTraceSummariesParams{Limit: 50, Status: "error"}},
		{name: "filter_outlier", params: ListTraceSummariesParams{Limit: 50, OutlierOnly: true}},
		{name: "filter_window", params: ListTraceSummariesParams{Limit: 50, Since: since, Until: until}},
		{name: "detail_by_trace", traceID: fx.deepestTrace},
	}
}

func traceBenchRunSummaries(b testing.TB, db *Database, params ListTraceSummariesParams, want int) {
	b.Helper()
	rows, err := db.ListTraceSummaries(params)
	if err != nil {
		b.Fatal(err)
	}
	if len(rows) != want {
		b.Fatalf("got %d summaries, want %d", len(rows), want)
	}
}

func traceBenchRunDetail(b testing.TB, db *Database, traceID string, want int) {
	b.Helper()
	rows, err := db.ListByTraceID(traceID)
	if err != nil {
		b.Fatal(err)
	}
	if len(rows) != want {
		b.Fatalf("got %d executions for %s, want %d", len(rows), traceID, want)
	}
}

// TestTraceHistoryCursorContinuity is a diagnostic for the mixed-precision
// history the benchmark seeds. Production orders by MIN(timestamp) over all
// executions but hands the ROOT row's timestamp to the cursor; when a legacy
// second-precision child parses earlier than the root, consecutive pages can
// repeat or skip a trace. Run it with ORVA_BENCH_TRACE_HISTORY=1; set
// ORVA_BENCH_TRACE_CURSOR_STRICT=1 to make the finding a test failure.
func TestTraceHistoryCursorContinuity(t *testing.T) {
	if os.Getenv("ORVA_BENCH_TRACE_HISTORY") != "1" {
		t.Skip("set ORVA_BENCH_TRACE_HISTORY=1 to seed the mixed-precision fixture")
	}
	size := 5000
	if raw := os.Getenv("ORVA_BENCH_TRACE_CURSOR_SIZE"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1000 || value > 20000 {
			t.Fatalf("ORVA_BENCH_TRACE_CURSOR_SIZE must be 1000..20000")
		}
		size = value
	}
	path := filepath.Join(t.TempDir(), "cursor.db")
	fx := buildTraceBenchFixture(t, path, size)
	db, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const pageSize = 200
	seen := map[string]int{}
	totalRows := 0
	pages := 0
	page, err := db.ListTraceSummaries(ListTraceSummariesParams{Limit: pageSize})
	if err != nil {
		t.Fatal(err)
	}
	for len(page) > 0 {
		pages++
		totalRows += len(page)
		for _, row := range page {
			seen[row.TraceID]++
		}
		if len(page) < pageSize {
			break
		}
		last := page[len(page)-1]
		before, beforeTrace, legacy, err := DecodeTraceCursor(EncodeTraceCursor(last.StartedAt, last.TraceID))
		if err != nil || legacy || beforeTrace == "" {
			t.Fatalf("cursor round-trip failed: %q %q %v %v", before, beforeTrace, legacy, err)
		}
		page, err = db.ListTraceSummaries(ListTraceSummariesParams{
			Limit: pageSize, BeforeStartedAt: before, BeforeTraceID: beforeTrace,
		})
		if err != nil {
			t.Fatal(err)
		}
		if pages > fx.traces/pageSize+5 {
			t.Fatal("cursor pagination did not terminate")
		}
	}
	duplicates := totalRows - len(seen)
	missing := fx.traces - len(seen)
	t.Logf("cursor continuity: traces=%d pages=%d rows=%d unique=%d duplicates=%d missing=%d",
		fx.traces, pages, totalRows, len(seen), duplicates, missing)
	if duplicates != 0 || missing != 0 {
		message := fmt.Sprintf("mixed-precision cursor pagination duplicated %d and missed %d traces", duplicates, missing)
		if os.Getenv("ORVA_BENCH_TRACE_CURSOR_STRICT") == "1" {
			t.Error(message)
		} else {
			t.Log(message)
		}
	}
}

func parseTraceBenchSizes(raw string) ([]int, error) {
	if strings.TrimSpace(raw) == "" {
		return []int{100_000, 500_000, 1_000_000}, nil
	}
	var sizes []int
	seen := map[int]bool{}
	for _, field := range strings.Split(raw, ",") {
		value, err := strconv.Atoi(strings.TrimSpace(field))
		if err != nil || value < 1_000 || value > 5_000_000 {
			return nil, fmt.Errorf("ORVA_BENCH_TRACE_SIZES entries must be 1000..5000000, got %q", field)
		}
		if !seen[value] {
			seen[value] = true
			sizes = append(sizes, value)
		}
	}
	return sizes, nil
}

func wroteTraceBenchTimestampFormats(db *Database) (map[string]int, error) {
	counts := map[string]int{}
	checks := map[string]string{
		"go_time":        `started_at LIKE '% +0000 UTC'`,
		"space_millis":   `started_at GLOB '*-*-* *:*:*.*' AND started_at NOT LIKE '% +0000 UTC' AND started_at NOT LIKE '%+__:__'`,
		"rfc3339":        `started_at LIKE '%T%Z'`,
		"space_seconds":  `started_at GLOB '*-*-* *:*:*' AND started_at NOT GLOB '*-*-* *:*:*.*' AND started_at NOT LIKE '%T%' AND started_at NOT LIKE '% +0000 UTC' AND started_at NOT GLOB '*+[0-9][0-9]:[0-9][0-9]'`,
		"numeric_offset": `started_at GLOB '*+[0-9][0-9]:[0-9][0-9]'`,
	}
	for name, predicate := range checks {
		var count int
		if err := db.read.QueryRow(`SELECT COUNT(*) FROM executions WHERE ` + predicate).Scan(&count); err != nil {
			return nil, err
		}
		counts[name] = count
	}
	return counts, nil
}

func BenchmarkTraceHistoryReads(b *testing.B) {
	if os.Getenv("ORVA_BENCH_TRACE_HISTORY") != "1" {
		b.Skip("set ORVA_BENCH_TRACE_HISTORY=1 to seed synthetic 100k/500k/1M histories")
	}
	sizes, err := parseTraceBenchSizes(os.Getenv("ORVA_BENCH_TRACE_SIZES"))
	if err != nil {
		b.Fatal(err)
	}
	root := os.Getenv("ORVA_BENCH_TRACE_DIR")
	if root == "" {
		root = b.TempDir()
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		b.Fatal(err)
	}
	var reports []traceBenchSizeReport
	reportPath := os.Getenv("ORVA_BENCH_TRACE_REPORT")

	for _, size := range sizes {
		size := size
		b.Run(fmt.Sprintf("executions_%d", size), func(b *testing.B) {
			dir := filepath.Join(root, fmt.Sprintf("size-%d", size))
			if err := os.MkdirAll(dir, 0o755); err != nil {
				b.Fatal(err)
			}
			baselinePath := filepath.Join(dir, "baseline.db")
			candidatePath := filepath.Join(dir, "candidate.db")
			setupStart := time.Now()
			fx := buildTraceBenchFixture(b, baselinePath, size)
			checkpoint, err := New(baselinePath)
			if err != nil {
				b.Fatal(err)
			}
			if _, err := checkpoint.write.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
				checkpoint.Close()
				b.Fatal(err)
			}
			if err := checkpoint.Close(); err != nil {
				b.Fatal(err)
			}
			baselineBytes, _ := os.Stat(baselinePath)
			copyTraceBenchDB(b, baselinePath, candidatePath)
			baseline, err := New(baselinePath)
			if err != nil {
				b.Fatal(err)
			}
			defer baseline.Close()
			candidate, err := New(candidatePath)
			if err != nil {
				b.Fatal(err)
			}
			defer candidate.Close()
			setupSeconds := time.Since(setupStart).Seconds()
			formats, err := wroteTraceBenchTimestampFormats(baseline)
			if err != nil {
				b.Fatal(err)
			}
			formatTotal := 0
			for _, count := range formats {
				formatTotal += count
			}
			if formatTotal != fx.executions {
				b.Fatalf("timestamp format classification covered %d rows, want %d", formatTotal, fx.executions)
			}
			report := traceBenchSizeReport{
				Size: size, UserSpans: fx.userSpans, Traces: fx.traces,
				Functions: fx.functions, MultiRoot: fx.multiRoot,
				ExternalRoot: fx.externalRoot, CandidateIdx: traceBenchCandidateIndex,
				Formats: formats, Unparseable: fx.unparseable,
				DeepestTrace: fx.deepestTrace, DeepestCount: fx.deepestCount,
				SetupSeconds: setupSeconds,
			}
			if baselineBytes != nil {
				report.BaselineBytes = baselineBytes.Size()
			}
			b.Logf("fixture executions=%d user_spans=%d traces=%d functions=%d multi_root=%d external_root=%d db_bytes=%d setup=%.1fs",
				fx.executions, fx.userSpans, fx.traces, fx.functions, fx.multiRoot,
				fx.externalRoot, report.BaselineBytes, setupSeconds)
			b.Logf("timestamp formats=%v", formats)

			cases := traceBenchCases(b, baseline, fx)
			wantSummaries := make(map[string][]TraceSummary, len(cases))
			wantDetail := make(map[string][]*Execution)
			for _, c := range cases {
				if c.traceID != "" {
					rows, err := baseline.ListByTraceID(c.traceID)
					if err != nil {
						b.Fatal(err)
					}
					wantDetail[c.name] = rows
					q, args := listByTraceIDQuery(c.traceID)
					plan, err := traceBenchQueryPlan(baseline, q, args)
					if err != nil {
						b.Fatal(err)
					}
					report.Cases = append(report.Cases, traceBenchPlan{
						Name: c.name, BaselinePlan: plan, Rows: len(rows), Equal: true,
					})
					b.Logf("plan %s (%d rows): %v", c.name, len(rows), plan)
					continue
				}
				rows, err := baseline.ListTraceSummaries(c.params)
				if err != nil {
					b.Fatal(err)
				}
				wantSummaries[c.name] = rows
				q, args := traceSummariesQuery(c.params)
				plan, err := traceBenchQueryPlan(baseline, q, args)
				if err != nil {
					b.Fatal(err)
				}
				report.Cases = append(report.Cases, traceBenchPlan{
					Name: c.name, BaselinePlan: plan, Rows: len(rows), Equal: true,
				})
				b.Logf("plan %s (%d rows): %v", c.name, len(rows), plan)
			}

			if _, err := candidate.write.Exec(traceBenchCandidateIndex); err != nil {
				b.Fatal(err)
			}
			if _, err := candidate.write.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
				b.Fatal(err)
			}
			if info, err := os.Stat(candidatePath); err == nil {
				report.CandidateBytes = info.Size()
			}
			for i := range report.Cases {
				c := cases[i]
				if c.traceID != "" {
					q, args := listByTraceIDQuery(c.traceID)
					plan, err := traceBenchQueryPlan(candidate, q, args)
					if err != nil {
						b.Fatal(err)
					}
					report.Cases[i].CandidatePlan = plan
					report.Cases[i].CandidateMentioned = strings.Contains(strings.Join(plan, "\n"), "bench_executions_trace_started_jd")
					got, err := candidate.ListByTraceID(c.traceID)
					if err != nil {
						b.Fatal(err)
					}
					report.Cases[i].Equal = traceBenchExecutionsEqual(wantDetail[c.name], got)
					if !report.Cases[i].Equal {
						b.Fatalf("candidate changed %s output", c.name)
					}
					b.Logf("candidate plan %s: %v (used=%v)", c.name, plan, report.Cases[i].CandidateMentioned)
					continue
				}
				q, args := traceSummariesQuery(c.params)
				plan, err := traceBenchQueryPlan(candidate, q, args)
				if err != nil {
					b.Fatal(err)
				}
				report.Cases[i].CandidatePlan = plan
				report.Cases[i].CandidateMentioned = strings.Contains(strings.Join(plan, "\n"), "bench_executions_trace_started_jd")
				got, err := candidate.ListTraceSummaries(c.params)
				if err != nil {
					b.Fatal(err)
				}
				report.Cases[i].Equal = traceBenchSummariesEqual(wantSummaries[c.name], got)
				if !report.Cases[i].Equal {
					b.Fatalf("candidate changed %s output", c.name)
				}
				b.Logf("candidate plan %s: %v (used=%v)", c.name, plan, report.Cases[i].CandidateMentioned)
			}

			for _, c := range cases {
				c := c
				want := len(wantSummaries[c.name])
				if c.traceID != "" {
					want = len(wantDetail[c.name])
				}
				b.Run(c.name, func(b *testing.B) {
					var baselineNS, candidateNS int64
					for i := 0; i < b.N; i++ {
						order := [2]*Database{baseline, candidate}
						if i%2 == 1 {
							order = [2]*Database{candidate, baseline}
						}
						for _, db := range order {
							start := time.Now()
							if c.traceID != "" {
								traceBenchRunDetail(b, db, c.traceID, want)
							} else {
								traceBenchRunSummaries(b, db, c.params, want)
							}
							elapsed := time.Since(start).Nanoseconds()
							if db == baseline {
								baselineNS += elapsed
							} else {
								candidateNS += elapsed
							}
						}
					}
					base := float64(baselineNS) / float64(b.N)
					cand := float64(candidateNS) / float64(b.N)
					b.ReportMetric(base, "baseline_ns/op")
					b.ReportMetric(cand, "candidate_ns/op")
					if base > 0 {
						b.ReportMetric((cand-base)/base*100, "candidate_delta_pct")
					}
				})
			}
			reports = append(reports, report)
			if reportPath != "" {
				payload, err := json.MarshalIndent(reports, "", "  ")
				if err != nil {
					b.Fatal(err)
				}
				if err := os.WriteFile(reportPath, payload, 0o644); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
