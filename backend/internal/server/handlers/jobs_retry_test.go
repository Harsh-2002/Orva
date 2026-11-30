package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/internal/ids"
)

func retryTestJob(t *testing.T, db *database.Database, fnID string, max int) *database.Job {
	t.Helper()
	j := &database.Job{FunctionID: fnID, Payload: []byte("{}"), MaxAttempts: max}
	if err := db.EnqueueJob(j); err != nil {
		t.Fatal(err)
	}
	return j
}

func claimRetryTestJob(t *testing.T, db *database.Database, id string, now time.Time) *database.Job {
	t.Helper()
	claimed, err := db.ClaimDueJobs(now, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range claimed {
		if j.ID == id {
			return j
		}
	}
	t.Fatalf("job %s was not claimed", id)
	return nil
}

func callRetryJob(t *testing.T, h *JobsHandler, id string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/"+id+"/retry", nil)
	req.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	h.Retry(rec, req)
	return rec
}

// A retry request is a conditional state transition, not a blind reset. A
// pending job stays pending with its attempts and error intact (the dashboard
// and older clients rely on the 200 no-op); running and succeeded jobs are
// refused because reopening them would race the live worker or rewrite history.
func TestRetryJobIsConditionalAndIdempotentForPending(t *testing.T) {
	db := newTestDB(t)
	fn := &database.Function{
		ID: ids.New(), Name: "retry-job-fn", Runtime: "node", Entrypoint: "handler.js",
		TimeoutMS: 30000, MemoryMB: 64, CPUs: 0.5, EnvVars: map[string]string{},
		NetworkMode: "none", Status: "active",
	}
	if err := db.InsertFunction(fn); err != nil {
		t.Fatal(err)
	}
	h := &JobsHandler{DB: db}
	nextTick := func() time.Time { return time.Now().UTC().Add(time.Second) }

	running := retryTestJob(t, db, fn.ID, 3)
	runningClaim := claimRetryTestJob(t, db, running.ID, nextTick())
	if runningClaim.ClaimToken == "" {
		t.Fatal("running claim has no token")
	}
	rec := callRetryJob(t, h, running.ID)
	if rec.Code != http.StatusConflict {
		t.Fatalf("running retry = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "CONFLICT") || !strings.Contains(rec.Body.String(), "running") {
		t.Fatalf("running retry body lacks a clear conflict: %s", rec.Body.String())
	}
	if got, _ := db.GetJob(running.ID); got.Status != "running" {
		t.Fatalf("running retry changed state: %s", got.Status)
	}

	succeeded := retryTestJob(t, db, fn.ID, 3)
	succeededClaim := claimRetryTestJob(t, db, succeeded.ID, nextTick())
	if changed, err := db.MarkLegacyJobSuccess(succeeded.ID, succeededClaim.ClaimToken); err != nil || !changed {
		t.Fatalf("seed succeeded job: changed=%v err=%v", changed, err)
	}
	if rec := callRetryJob(t, h, succeeded.ID); rec.Code != http.StatusConflict {
		t.Fatalf("succeeded retry = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if got, _ := db.GetJob(succeeded.ID); got.Status != "succeeded" {
		t.Fatalf("succeeded retry changed state: %s", got.Status)
	}

	failed := retryTestJob(t, db, fn.ID, 1)
	failedClaim := claimRetryTestJob(t, db, failed.ID, nextTick())
	terminal, changed, err := db.MarkLegacyJobFailure(failed.ID, failedClaim.ClaimToken, "boom", failedClaim.Attempts, failedClaim.MaxAttempts)
	if err != nil || !terminal || !changed {
		t.Fatalf("seed failed job: terminal=%v changed=%v err=%v", terminal, changed, err)
	}
	if rec := callRetryJob(t, h, failed.ID); rec.Code != http.StatusOK {
		t.Fatalf("failed retry = %d: %s", rec.Code, rec.Body.String())
	}
	got, _ := db.GetJob(failed.ID)
	if got.Status != "pending" || got.Attempts != 0 {
		t.Fatalf("failed retry did not reopen: status=%s attempts=%d", got.Status, got.Attempts)
	}

	// A pending row produced by a retryable failure carries the last error and
	// the spent attempt. Re-requesting retry must not spend another attempt or
	// clear the diagnostic.
	pending := retryTestJob(t, db, fn.ID, 3)
	pendingClaim := claimRetryTestJob(t, db, pending.ID, nextTick())
	terminal, changed, err = db.MarkLegacyJobFailure(pending.ID, pendingClaim.ClaimToken, "waiting", pendingClaim.Attempts, pendingClaim.MaxAttempts)
	if err != nil || terminal || !changed {
		t.Fatalf("seed pending retry: terminal=%v changed=%v err=%v", terminal, changed, err)
	}
	for range 2 {
		if rec := callRetryJob(t, h, pending.ID); rec.Code != http.StatusOK {
			t.Fatalf("pending retry = %d: %s", rec.Code, rec.Body.String())
		}
	}
	got, _ = db.GetJob(pending.ID)
	if got.Status != "pending" || got.Attempts != 1 || got.LastError != "waiting" {
		t.Fatalf("pending no-op mutated row: status=%s attempts=%d last=%q", got.Status, got.Attempts, got.LastError)
	}

	if rec := callRetryJob(t, h, ids.New()); rec.Code != http.StatusNotFound {
		t.Fatalf("missing retry = %d, want 404: %s", rec.Code, rec.Body.String())
	}
}
