package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/metrics"
)

func TestMetricsExposeSQLitePoolWaits(t *testing.T) {
	db := newTestDB(t)
	hold, err := db.WriteDB().Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close()
	before := db.WriteDB().Stats().WaitCount
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if conn, err := db.WriteDB().Conn(ctx); !errors.Is(err, context.DeadlineExceeded) {
		if conn != nil {
			conn.Close()
		}
		t.Fatalf("second writer acquire: %v", err)
	}

	h := &SystemHandler{DB: db, Metrics: metrics.New()}
	w := httptest.NewRecorder()
	h.GetMetrics(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("metrics status = %d", w.Code)
	}
	samples := make(map[string]string)
	types := make(map[string]string)
	for _, line := range strings.Split(w.Body.String(), "\n") {
		if strings.HasPrefix(line, "orva_sqlite_pool_") {
			key, value, _ := strings.Cut(line, " ")
			if _, exists := samples[key]; exists {
				t.Fatalf("duplicate series: %s", key)
			}
			samples[key] = value
		} else if decl, ok := strings.CutPrefix(line, "# TYPE orva_sqlite_pool_"); ok {
			name, kind, _ := strings.Cut(decl, " ")
			if _, exists := types[name]; exists {
				t.Fatalf("duplicate TYPE: %s", name)
			}
			types[name] = kind
		}
	}
	for name, want := range map[string]string{
		"max_open_connections": "gauge",
		"open_connections":     "gauge",
		"in_use_connections":   "gauge",
		"idle_connections":     "gauge",
		"waits_total":          "counter",
		"wait_seconds_total":   "counter",
	} {
		if got := types[name]; got != want {
			t.Errorf("TYPE %s = %q, want %q", name, got, want)
		}
	}
	for name, want := range map[string]string{
		`orva_sqlite_pool_max_open_connections{pool="write"}`: "1",
		`orva_sqlite_pool_in_use_connections{pool="write"}`:   "1",
		`orva_sqlite_pool_idle_connections{pool="write"}`:     "0",
		`orva_sqlite_pool_waits_total{pool="write"}`:          strconv.FormatInt(before+1, 10),
	} {
		if got := samples[name]; got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	wait, err := strconv.ParseFloat(samples[`orva_sqlite_pool_wait_seconds_total{pool="write"}`], 64)
	if err != nil || wait <= 0 {
		t.Errorf("expected positive writer pool wait: %v (%v)", wait, err)
	}
	if len(samples) != 12 {
		t.Errorf("expected six series for each pool: %v", samples)
	}
}

func TestMetricsExposeSQLiteStorage(t *testing.T) {
	db := newTestDB(t)
	if _, err := db.Vacuum(t.Context()); err != nil {
		t.Fatal(err)
	}
	h := &SystemHandler{DB: db, Metrics: metrics.New()}
	w := httptest.NewRecorder()
	h.GetMetrics(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, line := range []string{
		"# TYPE orva_sqlite_wal_bytes gauge",
		"# TYPE orva_sqlite_filesystem_available_bytes gauge",
		"# TYPE orva_sqlite_vacuum_checkpoint_seconds_total counter",
		`orva_sqlite_vacuum_checkpoint_total{result="success"} 1`,
		`orva_sqlite_vacuum_checkpoint_total{result="busy"} 0`,
		`orva_sqlite_vacuum_checkpoint_total{result="error"} 0`,
	} {
		if !strings.Contains(w.Body.String(), "\n"+line+"\n") {
			t.Errorf("missing %s", line)
		}
	}
}
