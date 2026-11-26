package scheduler

import (
	"sort"
	"sync"

	"github.com/Harsh-2002/Orva/backend/internal/database"
)

// jobOwnership tracks the legacy job claims this process is currently
// executing. It exists because the database lease is age-based: without an
// in-process owner, a job that legitimately runs longer than StuckLease would
// be reclaimed and double-executed by the periodic sweep.
//
// The mutex is only held around the claim/sweep bookkeeping and the short
// database claim/requeue statements. It is never held across user code, pool
// waits, or dispatch. Claiming and snapshotting the protected set happen in the
// same critical section, so a claimed row cannot be visible to the requeue
// sweep before it is registered here.
type jobOwnership struct {
	mu     sync.Mutex
	active map[string]string // job id -> the claim token it is executing
}

func newJobOwnership() *jobOwnership {
	return &jobOwnership{active: make(map[string]string)}
}

// claim runs the database claim and registers every returned row before
// releasing the lock.
func (o *jobOwnership) claim(claim func() ([]*database.Job, error)) ([]*database.Job, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	jobs, err := claim()
	if err != nil {
		return nil, err
	}
	for _, j := range jobs {
		if j == nil || j.ID == "" {
			continue
		}
		o.active[j.ID] = j.ClaimToken
	}
	return jobs, nil
}

// release removes the registration only if it belongs to this claim. A stale
// goroutine that finishes after the row was reclaimed and claimed again must
// not unprotect the new owner.
func (o *jobOwnership) release(j *database.Job) {
	if j == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if token, ok := o.active[j.ID]; ok && token == j.ClaimToken {
		delete(o.active, j.ID)
	}
}

// requeue snapshots the owned ids and runs the age-based sweep under the same
// lock that claim uses.
func (o *jobOwnership) requeue(requeue func(protected []string) (int64, int64, error)) (int64, int64, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	protected := make([]string, 0, len(o.active))
	for id := range o.active {
		protected = append(protected, id)
	}
	sort.Strings(protected)
	return requeue(protected)
}
