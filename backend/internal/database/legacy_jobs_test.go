package database

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Harsh-2002/Orva/internal/ids"
)

func legacyJobFixture(t *testing.T) (*Database, string) {
	t.Helper()
	db := newTestDB(t)
	fn := &Function{
		ID: ids.New(), Name: "legacy-job-" + ids.New(), Runtime: "node",
		Entrypoint: "handler.js", TimeoutMS: 30000, MemoryMB: 64, CPUs: 0.5,
		EnvVars: map[string]string{}, NetworkMode: "none", Status: "active",
	}
	if err := db.InsertFunction(fn); err != nil {
		t.Fatal(err)
	}
	return db, fn.ID
}

func legacyClaim(t *testing.T, db *Database, now time.Time, limit int) []*Job {
	t.Helper()
	jobs, err := db.ClaimDueJobs(now, limit)
	if err != nil {
		t.Fatal(err)
	}
	return jobs
}

// A claim token is the only durable proof that a completion belongs to the
// attempt that is finishing. It must be unique per claim and must never reach
// an operator response.
func TestLegacyClaimTokenIsUniqueAndNeverSerialized(t *testing.T) {
	db, fnID := legacyJobFixture(t)
	for range 2 {
		if err := db.EnqueueJob(&Job{FunctionID: fnID, Payload: []byte("{}")}); err != nil {
			t.Fatal(err)
		}
	}
	claimed := legacyClaim(t, db, time.Now().UTC(), 10)
	if len(claimed) != 2 {
		t.Fatalf("claimed %d jobs, want 2", len(claimed))
	}
	seen := map[string]bool{}
	for _, j := range claimed {
		if j.ClaimToken == "" {
			t.Fatal("claim did not carry a token")
		}
		if seen[j.ClaimToken] {
			t.Fatalf("claim token reused across attempts: %q", j.ClaimToken)
		}
		seen[j.ClaimToken] = true
		raw, err := json.Marshal(j)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), j.ClaimToken) || strings.Contains(string(raw), "claim_token") {
			t.Fatalf("claim token leaked into JSON: %s", raw)
		}
	}
}

// A stale attempt must not overwrite the outcome of a retry or a reclaimed
// claim. This is the ID/token ABA case: the same job id is live again under a
// different claim, and the old worker finishes late.
func TestLegacyStaleClaimCannotCompleteReclaimedJob(t *testing.T) {
	db, fnID := legacyJobFixture(t)
	if err := db.EnqueueJob(&Job{FunctionID: fnID, Payload: []byte("{}"), MaxAttempts: 3}); err != nil {
		t.Fatal(err)
	}
	first := legacyClaim(t, db, time.Now().UTC(), 10)
	if len(first) != 1 {
		t.Fatalf("first claim: %d jobs", len(first))
	}
	oldJob, oldToken := first[0], first[0].ClaimToken

	now := time.Now().UTC().Add(31 * time.Minute)
	if jobs, _, err := db.RequeueStuck(now); err != nil || jobs != 1 {
		t.Fatalf("requeue expired claim: jobs=%d err=%v", jobs, err)
	}
	second := legacyClaim(t, db, now, 10)
	if len(second) != 1 {
		t.Fatalf("second claim: %d jobs", len(second))
	}
	newJob, newToken := second[0], second[0].ClaimToken
	if newToken == oldToken {
		t.Fatal("reclaimed job reused the stale token")
	}
	if newJob.Attempts != 2 {
		t.Fatalf("reclaimed attempt = %d, want 2", newJob.Attempts)
	}

	if changed, err := db.MarkLegacyJobSuccess(oldJob.ID, oldToken); err != nil || changed {
		t.Fatalf("stale success changed=%v err=%v", changed, err)
	}
	if terminal, changed, err := db.MarkLegacyJobFailure(oldJob.ID, oldToken, "stale", oldJob.Attempts, oldJob.MaxAttempts); err != nil || terminal || changed {
		t.Fatalf("stale failure terminal=%v changed=%v err=%v", terminal, changed, err)
	}
	got, err := db.GetJob(oldJob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "running" || got.Attempts != 2 {
		t.Fatalf("stale completion mutated reclaimed row: status=%s attempts=%d", got.Status, got.Attempts)
	}

	if changed, err := db.MarkLegacyJobSuccess(newJob.ID, newToken); err != nil || !changed {
		t.Fatalf("current success changed=%v err=%v", changed, err)
	}
	got, _ = db.GetJob(newJob.ID)
	if got.Status != "succeeded" {
		t.Fatalf("current attempt did not complete: %s", got.Status)
	}
	var token any
	if err := db.read.QueryRow(`SELECT claim_token FROM jobs WHERE id=?`, newJob.ID).Scan(&token); err != nil {
		t.Fatal(err)
	}
	if token != nil {
		t.Fatalf("completed row retained claim token: %v", token)
	}
	if changed, err := db.MarkLegacyJobSuccess(newJob.ID, newToken); err != nil || changed {
		t.Fatalf("duplicate terminal success changed=%v err=%v", changed, err)
	}
}

func TestLegacyFailureFencesRetryAndTerminalTransitions(t *testing.T) {
	db, fnID := legacyJobFixture(t)
	if err := db.EnqueueJob(&Job{FunctionID: fnID, Payload: []byte("{}"), MaxAttempts: 1}); err != nil {
		t.Fatal(err)
	}
	first := legacyClaim(t, db, time.Now().UTC(), 10)[0]
	terminal, changed, err := db.MarkLegacyJobFailure(first.ID, first.ClaimToken, "boom", first.Attempts, first.MaxAttempts)
	if err != nil || !terminal || !changed {
		t.Fatalf("terminal failure terminal=%v changed=%v err=%v", terminal, changed, err)
	}
	if terminal, changed, err := db.MarkLegacyJobFailure(first.ID, first.ClaimToken, "late", first.Attempts, first.MaxAttempts); err != nil || terminal || changed {
		t.Fatalf("duplicate failure terminal=%v changed=%v err=%v", terminal, changed, err)
	}

	// A retry that still has budget returns to pending without a terminal
	// event, and the next claim gets a fresh token.
	if err := db.EnqueueJob(&Job{FunctionID: fnID, Payload: []byte("{}"), MaxAttempts: 3}); err != nil {
		t.Fatal(err)
	}
	var retryJobID string
	if err := db.read.QueryRow(`SELECT id FROM jobs WHERE function_id=? AND status='pending'`, fnID).Scan(&retryJobID); err != nil {
		t.Fatal(err)
	}
	claimed := legacyClaim(t, db, time.Now().UTC(), 10)
	var attempt *Job
	for _, j := range claimed {
		if j.ID == retryJobID {
			attempt = j
		}
	}
	if attempt == nil {
		t.Fatal("retry job not claimed")
	}
	terminal, changed, err = db.MarkLegacyJobFailure(attempt.ID, attempt.ClaimToken, "retry me", attempt.Attempts, attempt.MaxAttempts)
	if err != nil || terminal || !changed {
		t.Fatalf("retryable failure terminal=%v changed=%v err=%v", terminal, changed, err)
	}
	got, _ := db.GetJob(attempt.ID)
	if got.Status != "pending" || got.StartedAt != nil {
		t.Fatalf("retryable failure status=%s started=%v", got.Status, got.StartedAt)
	}
}

func TestRetryJobOnlyReopensFailedWork(t *testing.T) {
	db, fnID := legacyJobFixture(t)
	newJob := func() *Job {
		j := &Job{FunctionID: fnID, Payload: []byte("{}")}
		if err := db.EnqueueJob(j); err != nil {
			t.Fatal(err)
		}
		return j
	}

	pending := newJob()
	if _, err := db.write.Exec(`UPDATE jobs SET attempts=5,last_error='still queued' WHERE id=?`, pending.ID); err != nil {
		t.Fatal(err)
	}
	if status, changed, err := db.RetryJob(pending.ID); err != nil || changed || status != "pending" {
		t.Fatalf("pending retry status=%q changed=%v err=%v", status, changed, err)
	}
	got, _ := db.GetJob(pending.ID)
	if got.Status != "pending" || got.Attempts != 5 || got.LastError != "still queued" {
		t.Fatalf("pending no-op mutated row: status=%s attempts=%d last=%q", got.Status, got.Attempts, got.LastError)
	}
	// Keep the no-op row out of the claim below.
	if _, err := db.write.Exec(`UPDATE jobs SET scheduled_at=? WHERE id=?`, time.Now().UTC().Add(time.Hour), pending.ID); err != nil {
		t.Fatal(err)
	}

	running := newJob()
	claimed := legacyClaim(t, db, time.Now().UTC(), 10)
	var runningClaim *Job
	for _, j := range claimed {
		if j.ID == running.ID {
			runningClaim = j
		}
	}
	if runningClaim == nil {
		t.Fatal("running job not claimed")
	}
	if status, changed, err := db.RetryJob(running.ID); err != nil || changed || status != "running" {
		t.Fatalf("running retry status=%q changed=%v err=%v", status, changed, err)
	}

	succeeded := newJob()
	if _, err := db.write.Exec(`UPDATE jobs SET status='succeeded' WHERE id=?`, succeeded.ID); err != nil {
		t.Fatal(err)
	}
	if status, changed, err := db.RetryJob(succeeded.ID); err != nil || changed || status != "succeeded" {
		t.Fatalf("succeeded retry status=%q changed=%v err=%v", status, changed, err)
	}

	failed := newJob()
	if _, err := db.write.Exec(`UPDATE jobs SET status='failed',attempts=2,finished_at=? WHERE id=?`, time.Now().UTC(), failed.ID); err != nil {
		t.Fatal(err)
	}
	if status, changed, err := db.RetryJob(failed.ID); err != nil || !changed || status != "pending" {
		t.Fatalf("failed retry status=%q changed=%v err=%v", status, changed, err)
	}
	got, _ = db.GetJob(failed.ID)
	if got.Status != "pending" || got.Attempts != 0 || got.FinishedAt != nil {
		t.Fatalf("failed retry did not reset: status=%s attempts=%d finished=%v", got.Status, got.Attempts, got.FinishedAt)
	}
	if status, changed, err := db.RetryJob(failed.ID); err != nil || changed || status != "pending" {
		t.Fatalf("repeat failed retry status=%q changed=%v err=%v", status, changed, err)
	}

	// Two concurrent retries must produce exactly one failed→pending
	// transition; the loser observes pending and reports no change.
	racing := newJob()
	if _, err := db.write.Exec(`UPDATE jobs SET status='failed',attempts=1 WHERE id=?`, racing.ID); err != nil {
		t.Fatal(err)
	}
	type retryResult struct {
		status  string
		changed bool
		err     error
	}
	results := make(chan retryResult, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			status, changed, err := db.RetryJob(racing.ID)
			results <- retryResult{status, changed, err}
		})
	}
	wg.Wait()
	close(results)
	transitions := 0
	for res := range results {
		if res.err != nil || res.status != "pending" {
			t.Fatalf("concurrent retry status=%q changed=%v err=%v", res.status, res.changed, res.err)
		}
		if res.changed {
			transitions++
		}
	}
	if transitions != 1 {
		t.Fatalf("concurrent retries committed %d transitions, want 1", transitions)
	}

	if _, _, err := db.RetryJob("00000000-0000-7000-8000-000000000000"); err == nil {
		t.Fatal("missing job retry returned no error")
	}
}

// Active owned work must survive an age-based sweep; unowned work keeps the
// existing 30-minute lease, and webhook delivery recovery is unchanged.
func TestRequeueStuckProtectsOwnedJobsButNotDeliveries(t *testing.T) {
	db, fnID := legacyJobFixture(t)
	mk := func(max int) *Job {
		j := &Job{FunctionID: fnID, Payload: []byte("{}"), MaxAttempts: max}
		if err := db.EnqueueJob(j); err != nil {
			t.Fatal(err)
		}
		return j
	}
	normalA, normalB, exhausted := mk(3), mk(3), mk(1)
	now := time.Now().UTC().Add(time.Second)
	claimed := legacyClaim(t, db, now, 10)
	if len(claimed) != 3 {
		t.Fatalf("claimed %d, want 3", len(claimed))
	}

	sub := &EventSubscription{Name: "requeue", URL: "https://example.invalid/hook", Secret: "not-a-real-secret", Events: []string{"*"}, Enabled: true}
	if err := db.InsertEventSubscription(sub); err != nil {
		t.Fatal(err)
	}
	delivery := &WebhookDelivery{SubscriptionID: sub.ID, EventName: "job.failed", Payload: []byte("{}"), ScheduledAt: now}
	if err := db.InsertDelivery(delivery); err != nil {
		t.Fatal(err)
	}
	if claimedDeliveries, err := db.ClaimDueDeliveries(now, 10); err != nil || len(claimedDeliveries) != 1 {
		t.Fatalf("claim delivery: %d %v", len(claimedDeliveries), err)
	}

	future := now.Add(31 * time.Minute)
	protected := []string{normalA.ID, exhausted.ID}
	jobs, deliveries, err := db.RequeueStuckExcept(future, protected)
	if err != nil {
		t.Fatal(err)
	}
	if jobs != 1 || deliveries != 1 {
		t.Fatalf("requeue protected jobs=%d deliveries=%d, want 1/1", jobs, deliveries)
	}
	for _, id := range protected {
		owned, err := db.GetJob(id)
		if err != nil {
			t.Fatal(err)
		}
		if owned.Status != "running" {
			t.Fatalf("protected job %s requeued or failed: %s", id, owned.Status)
		}
	}
	if got, _ := db.GetJob(normalB.ID); got.Status != "pending" {
		t.Fatalf("unprotected job was not requeued: %s", got.Status)
	}
	del, err := db.GetDelivery(delivery.ID)
	if err != nil {
		t.Fatal(err)
	}
	if del.Status != "pending" {
		t.Fatalf("delivery was not requeued: %s", del.Status)
	}

	// Once released, the same old rows follow the ordinary age policy: a
	// job with budget returns to pending, an exhausted one is failed.
	if jobs, _, err := db.RequeueStuckExcept(future, nil); err != nil || jobs != 1 {
		t.Fatalf("unprotect requeue: jobs=%d err=%v", jobs, err)
	}
	if got, _ := db.GetJob(normalA.ID); got.Status != "pending" {
		t.Fatalf("released job not requeued: %s", got.Status)
	}
	if got, _ := db.GetJob(exhausted.ID); got.Status != "failed" {
		t.Fatalf("released exhausted job not failed: %s", got.Status)
	}
}

// The managed slice is intentionally untouched in this change: its claim does
// not mint a legacy token, and its completion still uses the unfenced by-id
// helpers. Extending fencing to managed work is a separate review item.
func TestManagedClaimDoesNotUseLegacyCompletionFence(t *testing.T) {
	db := asyncDB(t)
	job := asyncJob(iamTestOwner, "")
	if err := db.EnqueueAsyncJob(t.Context(), job, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.ClaimAsyncJob(t.Context(), job, time.Now()); err != nil {
		t.Fatal(err)
	}
	var token any
	if err := db.read.QueryRow(`SELECT claim_token FROM jobs WHERE id=?`, job.ID).Scan(&token); err != nil {
		t.Fatal(err)
	}
	if token != nil {
		t.Fatalf("managed claim minted a legacy token: %v", token)
	}
	if err := db.MarkJobSuccess(job.ID); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetAsyncJob(t.Context(), job.ID)
	if err != nil || got.Status != "succeeded" {
		t.Fatalf("managed completion status=%v err=%v", got, err)
	}
}
