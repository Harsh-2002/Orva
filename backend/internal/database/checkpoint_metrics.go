package database

import (
	"sync/atomic"
	"time"
)

type checkpointMetrics struct {
	success atomic.Uint64
	busy    atomic.Uint64
	failed  atomic.Uint64
	elapsed atomic.Int64
}

type CheckpointStats struct {
	Success, Busy, Failed uint64
	Elapsed               time.Duration
}

// CheckpointStats counts explicit VACUUM checkpoints, not SQLite autocheckpoints.
func (db *Database) CheckpointStats() CheckpointStats {
	return CheckpointStats{
		Success: db.checkpoint.success.Load(),
		Busy:    db.checkpoint.busy.Load(),
		Failed:  db.checkpoint.failed.Load(),
		Elapsed: time.Duration(db.checkpoint.elapsed.Load()),
	}
}
