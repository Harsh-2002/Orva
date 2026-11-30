package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/config"
	"github.com/Harsh-2002/Orva/backend/internal/database"
)

func TestVacuumErrorResponsePreservesContract(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		status  int
		code    string
		message string
	}{
		{
			name:    "another pass running",
			err:     database.ErrVacuumInProgress,
			status:  http.StatusConflict,
			code:    "VACUUM_IN_PROGRESS",
			message: "another VACUUM is already running; retry shortly",
		},
		{
			name:    "checkpoint busy",
			err:     database.ErrCheckpointBusy,
			status:  http.StatusConflict,
			code:    "CHECKPOINT_BUSY",
			message: "could not checkpoint the WAL: another connection is holding a read lock; retry shortly",
		},
		{
			name:    "checkpoint driver error",
			err:     &database.VacuumError{Step: database.VacuumStepCheckpoint, Err: errors.New("disk I/O error")},
			status:  http.StatusInternalServerError,
			code:    "VACUUM_FAILED",
			message: "wal_checkpoint: disk I/O error",
		},
		{
			name:    "vacuum driver error",
			err:     &database.VacuumError{Step: database.VacuumStepVacuum, Err: errors.New("database or disk is full")},
			status:  http.StatusInternalServerError,
			code:    "VACUUM_FAILED",
			message: "database or disk is full",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			writeVacuumError(w, tc.err, "")
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d", w.Code, tc.status)
			}
			if got := errCode(t, w.Body.Bytes()); got != tc.code {
				t.Fatalf("code = %q, want %q", got, tc.code)
			}
			var env struct {
				Error struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode envelope: %v", err)
			}
			if env.Error.Message != tc.message {
				t.Fatalf("message = %q, want %q", env.Error.Message, tc.message)
			}
		})
	}
}

// The REST route and the MCP tool must share one instance-wide compaction
// lock. Park this handler's pass while it waits for the single write
// connection, then ask the coordinator for a second pass: it must be
// refused, not queued. Releasing the connection lets the first pass finish
// and preserves the success response shape.
func TestVacuumSharesInstanceExclusion(t *testing.T) {
	db, err := database.New(filepath.Join(t.TempDir(), "orva.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h := &SystemStorageHandler{DB: db, Cfg: &config.Config{}}

	holder, err := db.WriteDB().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	waits := db.WriteDB().Stats().WaitCount
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		h.Vacuum(w, httptest.NewRequest(http.MethodPost, "/api/v1/system/vacuum", nil))
		done <- w
	}()
	deadline := time.Now().Add(5 * time.Second)
	for db.WriteDB().Stats().WaitCount <= waits {
		if time.Now().After(deadline) {
			t.Fatal("the HTTP pass never reached the write connection")
		}
		time.Sleep(5 * time.Millisecond)
	}

	if _, err := db.Vacuum(context.Background()); !errors.Is(err, database.ErrVacuumInProgress) {
		t.Fatalf("coordinator allowed a second pass: %v", err)
	}

	if err := holder.Close(); err != nil {
		t.Fatal(err)
	}
	var w *httptest.ResponseRecorder
	select {
	case w = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the HTTP pass did not finish after the connection was released")
	}
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	var got VacuumResult
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode success body: %v (%s)", err, w.Body.String())
	}
	if got.BeforeBytes <= 0 || got.AfterBytes <= 0 || got.FreedBytes < 0 || got.DurationMS < 0 {
		t.Fatalf("unexpected success payload: %+v", got)
	}
}

// The nil-wiring guard still fails closed on the normal response envelope
// rather than panicking.
func TestVacuumWithoutDatabaseReturnsInternal(t *testing.T) {
	h := &SystemStorageHandler{}
	w := httptest.NewRecorder()
	h.Vacuum(w, httptest.NewRequest(http.MethodPost, "/api/v1/system/vacuum", nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
	if got := errCode(t, w.Body.Bytes()); got != "INTERNAL" {
		t.Fatalf("error code = %q, want INTERNAL (%s)", got, w.Body.String())
	}
}
