// Package instancefiles names host-owned control files that are shared by
// packages which must not import one another.
package instancefiles

const (
	// LegacyRestoreControlVersion versions the candidate intent record.
	LegacyRestoreControlVersion = 1
	// LegacyPromotionPlanVersion versions the boot-time promotion plan and its
	// committed/finished markers. Version 2 added DisplacedFunctions; an older
	// pending plan must be rejected rather than completed with un-displaced
	// live function trees.
	LegacyPromotionPlanVersion = 2

	// LegacyRestoreIntentName is the durable pending pointer for a legacy
	// HTTP restore. It is written once and never updated. This is the shared
	// value; servingmode should alias it rather than repeat the literal.
	LegacyRestoreIntentName = ".orva-legacy-restore-intent"

	legacyRestoreStagePrefix     = ".orva-legacy-restore-stage-"
	legacyRestorePlanPrefix      = ".orva-legacy-restore-plan-"
	legacyRestoreCommittedPrefix = ".orva-legacy-restore-committed-"
	legacyRestoreFinishedPrefix  = ".orva-legacy-restore-finished-"
	legacyRestoreRollbackPrefix  = ".orva-legacy-restore-rollback-"
	legacyRestoreFailedPrefix    = ".orva-legacy-restore-failed-"
)

func LegacyRestoreStageName(id string) string {
	return legacyRestoreStagePrefix + id
}

func LegacyRestorePlanName(id string) string {
	return legacyRestorePlanPrefix + id
}

func LegacyRestoreCommittedName(id string) string {
	return legacyRestoreCommittedPrefix + id
}

func LegacyRestoreFinishedName(id string) string {
	return legacyRestoreFinishedPrefix + id
}

// LegacyRestoreRollbackName names the displaced old-state evidence directory.
// It contains the old database set, replaced keys, and function trees the new
// database no longer references; unchanged live paths must be combined with it
// for a manual rollback.
func LegacyRestoreRollbackName(id string) string {
	return legacyRestoreRollbackPrefix + id
}
func LegacyRestoreFailedName(id string) string {
	return legacyRestoreFailedPrefix + id
}

// LegacyRestoreStagePrefix lets a sweeper recognize only this generation of
// staging directories. Older restore-stage-* directories are never touched.
func LegacyRestoreStagePrefix() string { return legacyRestoreStagePrefix }

func LegacyRestorePlanPrefix() string { return legacyRestorePlanPrefix }

func LegacyRestoreCommittedPrefix() string { return legacyRestoreCommittedPrefix }

func LegacyRestoreFinishedPrefix() string { return legacyRestoreFinishedPrefix }

func LegacyRestoreRollbackPrefix() string { return legacyRestoreRollbackPrefix }

func LegacyRestoreFailedPrefix() string { return legacyRestoreFailedPrefix }
