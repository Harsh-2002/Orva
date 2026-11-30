package database

import (
	"context"
	"errors"
	"os"
	"time"
)

// ErrVacuumInProgress reports that this instance is already compacting.
var ErrVacuumInProgress = errors.New("vacuum already in progress")

// ErrCheckpointBusy reports that PRAGMA wal_checkpoint(TRUNCATE) could not
// finish because another connection held a read mark. The pass stops there;
// VACUUM is not run against the uncheckpointed WAL.
var ErrCheckpointBusy = errors.New("another connection is holding a read lock")

// Vacuum step labels carried by VacuumError.
const (
	VacuumStepCheckpoint = "checkpoint"
	VacuumStepVacuum     = "vacuum"
)

// VacuumError identifies which step of the maintenance pass failed.
type VacuumError struct {
	Step string
	Err  error
}

func (e *VacuumError) Error() string {
	switch e.Step {
	case VacuumStepCheckpoint:
		return "wal_checkpoint: " + e.Err.Error()
	case VacuumStepVacuum:
		return "vacuum: " + e.Err.Error()
	}
	return e.Err.Error()
}

func (e *VacuumError) Unwrap() error { return e.Err }

// VacuumResult reports what a completed compaction pass changed on disk.
type VacuumResult struct {
	BeforeBytes int64
	AfterBytes  int64
	FreedBytes  int64
	DurationMS  int64
}

// Vacuum runs the instance-wide compaction pass: one TRUNCATE WAL checkpoint,
// then VACUUM, both on a single connection so the second step inherits the
// session settings the first ran with. A busy checkpoint returns
// ErrCheckpointBusy before VACUUM, and the try-lock is shared by every surface
// so only one pass runs at a time.
func (db *Database) Vacuum(ctx context.Context) (VacuumResult, error) {
	if !db.vacuumMu.TryLock() {
		return VacuumResult{}, ErrVacuumInProgress
	}
	defer db.vacuumMu.Unlock()

	if err := ctx.Err(); err != nil {
		return VacuumResult{}, &VacuumError{Step: VacuumStepCheckpoint, Err: err}
	}

	before := db.fileSize()
	started := time.Now()

	conn, err := db.write.Conn(ctx)
	if err != nil {
		return VacuumResult{}, &VacuumError{Step: VacuumStepCheckpoint, Err: err}
	}
	defer conn.Close()

	// wal_checkpoint reports contention through busy=1, not through an error.
	// Exec would discard the row and read a blocked checkpoint as success.
	var busy, logPages, checkpointed int
	checkpointStarted := time.Now()
	err = conn.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).
		Scan(&busy, &logPages, &checkpointed)
	db.checkpoint.elapsed.Add(int64(time.Since(checkpointStarted)))
	if err != nil {
		db.checkpoint.failed.Add(1)
		return VacuumResult{}, &VacuumError{Step: VacuumStepCheckpoint, Err: err}
	}
	if busy != 0 {
		db.checkpoint.busy.Add(1)
		return VacuumResult{}, ErrCheckpointBusy
	}
	db.checkpoint.success.Add(1)

	if _, err := conn.ExecContext(ctx, `VACUUM`); err != nil {
		return VacuumResult{}, &VacuumError{Step: VacuumStepVacuum, Err: err}
	}

	after := db.fileSize()
	freed := before - after
	if freed < 0 {
		// VACUUM can grow a tightly packed file slightly; report 0, not a
		// confusing negative.
		freed = 0
	}
	return VacuumResult{
		BeforeBytes: before,
		AfterBytes:  after,
		FreedBytes:  freed,
		DurationMS:  time.Since(started).Milliseconds(),
	}, nil
}

func (db *Database) fileSize() int64 {
	st, err := os.Stat(db.path)
	if err != nil {
		return 0
	}
	return st.Size()
}
