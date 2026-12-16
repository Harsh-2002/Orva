package database

import "testing"

func TestReadWorkloadSourceReadsLegacySucceededDeployment(t *testing.T) {
	db, ref, owner := deploymentFixture(t, "api_key")
	plan := captureDeployment(t, db, ref, owner)
	output := deploymentOutput()
	if err := db.RecordWorkloadBuildOutput(t.Context(), plan.ID, output); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PublishWorkloadDeployment(t.Context(), plan.ID, output); err != nil {
		t.Fatal(err)
	}
	// Legacy deployments remain active on disk with status=succeeded and
	// phase=done after enrollment; source display must not require a managed
	// install or promotion record.
	operatorExec(t, db, `UPDATE deployments SET phase='done' WHERE id=?`, plan.ID)

	source, err := db.ReadWorkloadSource(t.Context(), owner)
	if err != nil {
		t.Fatalf("ReadWorkloadSource: %v", err)
	}
	if source.Output != output {
		t.Fatalf("source output = %+v, want %+v", source.Output, output)
	}
}
