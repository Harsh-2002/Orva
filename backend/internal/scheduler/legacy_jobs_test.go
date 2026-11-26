package scheduler

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/internal/ids"
)

func legacySchedulerFixture(t *testing.T) (*database.Database, *Scheduler, string) {
	t.Helper()
	db, err := database.New(filepath.Join(t.TempDir(), "orva.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	fn := &database.Function{
		ID: ids.New(), Name: "scheduler-job-" + ids.New(), Runtime: "node",
		Entrypoint: "handler.js", TimeoutMS: 30000, MemoryMB: 64, CPUs: 0.5,
		EnvVars: map[string]string{}, NetworkMode: "none", Status: "active",
	}
	if err := db.InsertFunction(fn); err != nil {
		t.Fatal(err)
	}
	return db, New(db, nil, t.TempDir(), nil), fn.ID
}

func enqueueLegacyJob(t *testing.T, db *database.Database, fnID string, max int) *database.Job {
	t.Helper()
	j := &database.Job{FunctionID: fnID, Payload: []byte("{}"), MaxAttempts: max}
	if err := db.EnqueueJob(j); err != nil {
		t.Fatal(err)
	}
	return j
}

func claimOwned(t *testing.T, s *Scheduler, now time.Time) []*database.Job {
	t.Helper()
	jobs, err := s.jobOwn.claim(func() ([]*database.Job, error) {
		return s.db.ClaimDueJobs(now, 10)
	})
	if err != nil {
		t.Fatal(err)
	}
	return jobs
}

func TestLegacyStaleReleaseKeepsCurrentOwner(t *testing.T) {
	o := newJobOwnership()
	old := &database.Job{ID: "job", ClaimToken: "old"}
	current := &database.Job{ID: old.ID, ClaimToken: "current"}
	for _, job := range []*database.Job{old, current} {
		if _, err := o.claim(func() ([]*database.Job, error) { return []*database.Job{job}, nil }); err != nil {
			t.Fatal(err)
		}
	}
	o.release(old)
	if got := o.active[old.ID]; got != current.ClaimToken {
		t.Fatalf("stale release changed current owner to %q", got)
	}
	o.release(current)
	if len(o.active) != 0 {
		t.Fatal("current release did not remove ownership")
	}
}

// Claiming and registering a row is one critical section with the sweep, so a
// sweep that runs concurrently with a claim cannot reclaim a row that was just
// handed to a worker.
func TestLegacyClaimRegistrationCannotRaceSweep(t *testing.T) {
	db, s, fnID := legacySchedulerFixture(t)
	for range 30 {
		enqueueLegacyJob(t, db, fnID, 3)
	}
	now := time.Now().UTC().Add(time.Second)
	future := now.Add(31 * time.Minute)

	claimed := make(chan []*database.Job, 1)
	errCh := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Go(func() {
		jobs, err := s.jobOwn.claim(func() ([]*database.Job, error) {
			return db.ClaimDueJobs(now, 30)
		})
		if err != nil {
			errCh <- err
			return
		}
		claimed <- jobs
	})
	wg.Go(func() {
		for range 20 {
			if _, _, err := s.requeueStuckAt(future); err != nil {
				errCh <- err
				return
			}
		}
	})
	wg.Wait()
	close(claimed)
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	jobs := <-claimed
	if len(jobs) != 30 {
		t.Fatalf("claimed %d jobs, want 30", len(jobs))
	}
	for _, j := range jobs {
		got, err := db.GetJob(j.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != "running" {
			t.Fatalf("sweep reclaimed a registered claim %s: %s", j.ID, got.Status)
		}
	}
	for _, j := range jobs {
		s.jobOwn.release(j)
	}
	if requeued, _, err := s.requeueStuckAt(future); err != nil || requeued != int64(len(jobs)) {
		t.Fatalf("release sweep requeued=%d err=%v", requeued, err)
	}
}

// A legitimate long run must not be reclaimed by the age sweep while this
// process still owns it, and must be reclaimable once it is released.
func TestLegacyOwnedJobSurvivesLeaseExpiryUntilReleased(t *testing.T) {
	db, s, fnID := legacySchedulerFixture(t)
	job := enqueueLegacyJob(t, db, fnID, 3)
	now := time.Now().UTC()
	claimed := claimOwned(t, s, now)
	if len(claimed) != 1 {
		t.Fatalf("claimed %d jobs", len(claimed))
	}

	future := now.Add(31 * time.Minute)
	if jobs, _, err := s.requeueStuckAt(future); err != nil || jobs != 0 {
		t.Fatalf("owned requeue jobs=%d err=%v", jobs, err)
	}
	got, err := db.GetJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "running" {
		t.Fatalf("owned job was reclaimed: %s", got.Status)
	}

	s.jobOwn.release(claimed[0])
	if jobs, _, err := s.requeueStuckAt(future); err != nil || jobs != 1 {
		t.Fatalf("released requeue jobs=%d err=%v", jobs, err)
	}
	got, _ = db.GetJob(job.ID)
	if got.Status != "pending" {
		t.Fatalf("released job was not reclaimed: %s", got.Status)
	}
}

// A restart cannot prove the old owner is dead. Rows left running are held to
// the existing 30-minute lease; a fresh row is never replayed eagerly.
func TestLegacyRestartDoesNotReplayFreshRunningRows(t *testing.T) {
	db, first, fnID := legacySchedulerFixture(t)
	job := enqueueLegacyJob(t, db, fnID, 3)
	now := time.Now().UTC()
	if claimed := claimOwned(t, first, now); len(claimed) != 1 {
		t.Fatalf("claimed %d jobs", len(claimed))
	}

	restarted := New(db, nil, t.TempDir(), nil)
	if jobs, _, err := restarted.requeueStuckAt(now.Add(29 * time.Minute)); err != nil || jobs != 0 {
		t.Fatalf("fresh restart requeue jobs=%d err=%v", jobs, err)
	}
	got, err := db.GetJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "running" {
		t.Fatalf("fresh running row replayed after restart: %s", got.Status)
	}
	if jobs, _, err := restarted.requeueStuckAt(now.Add(31 * time.Minute)); err != nil || jobs != 1 {
		t.Fatalf("expired restart requeue jobs=%d err=%v", jobs, err)
	}
	got, _ = db.GetJob(job.ID)
	if got.Status != "pending" {
		t.Fatalf("expired running row was not reclaimed: %s", got.Status)
	}
}

// Terminal job events must follow a committed transition. A stale attempt, a
// retry, or a failed completion write must not announce a terminal outcome.
func TestLegacyCompletionEventsOnlyFollowCommittedTransition(t *testing.T) {
	db, s, fnID := legacySchedulerFixture(t)
	var published []string
	s.publishJobHook = func(status string, _ *database.Job, _, _ string, _ int64) {
		published = append(published, status)
	}
	nextTick := func() time.Time { return time.Now().UTC().Add(time.Second) }

	successJob := enqueueLegacyJob(t, db, fnID, 3)
	successClaim := claimOwned(t, s, nextTick())[0]
	s.finalizeLegacyJob(successClaim, "success-fn", "", true, 1)
	if len(published) != 1 || published[0] != "succeeded" {
		t.Fatalf("success events = %v", published)
	}
	s.finalizeLegacyJob(successClaim, "success-fn", "", true, 1)
	if len(published) != 1 {
		t.Fatalf("stale success emitted a terminal event: %v", published)
	}
	if got, _ := db.GetJob(successJob.ID); got.Status != "succeeded" {
		t.Fatalf("success row = %s", got.Status)
	}

	failJob := enqueueLegacyJob(t, db, fnID, 1)
	failClaim := claimOwned(t, s, time.Now().UTC().Add(time.Minute))[0]
	s.finalizeLegacyJob(failClaim, "fail-fn", "boom", false, 2)
	if len(published) != 2 || published[1] != "failed" {
		t.Fatalf("failure events = %v", published)
	}
	s.finalizeLegacyJob(failClaim, "fail-fn", "late", false, 2)
	if len(published) != 2 {
		t.Fatalf("stale failure emitted a terminal event: %v", published)
	}
	if got, _ := db.GetJob(failJob.ID); got.Status != "failed" {
		t.Fatalf("failure row = %s", got.Status)
	}

	retryJob := enqueueLegacyJob(t, db, fnID, 2)
	retryFirst := claimOwned(t, s, time.Now().UTC().Add(2*time.Minute))[0]
	s.finalizeLegacyJob(retryFirst, "retry-fn", "again", false, 3)
	if len(published) != 2 {
		t.Fatalf("retry emitted a terminal event: %v", published)
	}
	if got, _ := db.GetJob(retryJob.ID); got.Status != "pending" {
		t.Fatalf("retry row = %s", got.Status)
	}
	retrySecond := claimOwned(t, s, time.Now().UTC().Add(2*time.Hour))[0]
	s.finalizeLegacyJob(retryFirst, "retry-fn", "stale", false, 3)
	if len(published) != 2 {
		t.Fatalf("stale first attempt emitted a terminal event: %v", published)
	}
	if got, _ := db.GetJob(retryJob.ID); got.Status != "running" {
		t.Fatalf("stale attempt mutated retry row: %s", got.Status)
	}
	s.finalizeLegacyJob(retrySecond, "retry-fn", "final", false, 3)
	if len(published) != 3 || published[2] != "failed" {
		t.Fatalf("terminal retry events = %v", published)
	}
}

func TestLegacyCompletionWriteFailureDoesNotAnnounceTerminalEvent(t *testing.T) {
	db, s, fnID := legacySchedulerFixture(t)
	var published []string
	s.publishJobHook = func(status string, _ *database.Job, _, _ string, _ int64) {
		published = append(published, status)
	}
	enqueueLegacyJob(t, db, fnID, 3)
	claimed := claimOwned(t, s, time.Now().UTC())
	if len(claimed) != 1 {
		t.Fatalf("claimed %d jobs", len(claimed))
	}

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if status, err := s.completeLegacyJob(claimed[0], "", true); err == nil || status != "" {
		t.Fatalf("completion on closed DB status=%q err=%v", status, err)
	}
	s.finalizeLegacyJob(claimed[0], "closed-fn", "", true, 1)
	if len(published) != 0 {
		t.Fatalf("closed DB emitted a terminal event: %v", published)
	}
}
