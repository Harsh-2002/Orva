package database

import (
	"errors"
	"testing"
)

func publishedWorkloadSourceFixture(t *testing.T) (*Database, OperatorCredentialReference, string, WorkloadBuildOutput) {
	t.Helper()
	db, ref, owner := deploymentFixture(t, "api_key")
	plan := captureDeployment(t, db, ref, owner)
	output := deploymentOutput()
	if err := db.RecordWorkloadBuildOutput(t.Context(), plan.ID, output); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PublishWorkloadDeployment(t.Context(), plan.ID, output); err != nil {
		t.Fatal(err)
	}
	return db, ref, owner, output
}

func assertWorkloadSource(t *testing.T, db *Database, owner string, want WorkloadBuildOutput) {
	t.Helper()
	fn, err := db.GetFunction(owner)
	if err != nil {
		t.Fatal(err)
	}
	source, err := db.ReadWorkloadSource(t.Context(), owner)
	if err != nil {
		t.Fatalf("ReadWorkloadSource: %v", err)
	}
	if source.Owner != owner || source.Runtime != fn.Runtime || source.Entrypoint != fn.Entrypoint || source.Output != want {
		t.Fatalf("source = %+v, want owner=%s runtime=%s entrypoint=%s output=%+v",
			source, owner, fn.Runtime, fn.Entrypoint, want)
	}
}

func TestReadWorkloadSourceReadsLegacySucceededDeployment(t *testing.T) {
	db, _, owner, output := publishedWorkloadSourceFixture(t)
	// Legacy deployments remain active on disk with status=succeeded and
	// phase=done after enrollment; source display must not require a managed
	// install or promotion record.
	operatorExec(t, db, `UPDATE deployments SET phase='done' WHERE function_id=?`, owner)
	assertWorkloadSource(t, db, owner, output)
}

func TestReadWorkloadSourceReadsPendingInactiveFunction(t *testing.T) {
	db, _, owner, output := publishedWorkloadSourceFixture(t)
	// Publication leaves review_required; a pending/inactive function still has
	// its active deployment source available for display.
	operatorExec(t, db, `UPDATE functions SET status='inactive' WHERE id=?`, owner)
	assertWorkloadSource(t, db, owner, output)
}

func TestReadWorkloadSourceRejectsAssociationMismatch(t *testing.T) {
	db, _, owner, _ := publishedWorkloadSourceFixture(t)
	operatorExec(t, db, `UPDATE deployments SET phase='done' WHERE function_id=?`, owner)
	operatorExec(t, db, `UPDATE functions SET entrypoint='other.js' WHERE id=?`, owner)
	if _, err := db.ReadWorkloadSource(t.Context(), owner); !errors.Is(err, ErrWorkloadResumeAssociation) {
		t.Fatalf("ReadWorkloadSource error = %v, want %v", err, ErrWorkloadResumeAssociation)
	}
}
