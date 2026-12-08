package db

import (
	"encoding/json"
	"testing"
)

func TestCoveragePlanAndVerificationSurviveArchiveRestore(t *testing.T) {
	d, task, s := verificationTestStore(t)
	for _, ensure := range []func() error{d.EnsureTaskArtifactsTable, d.EnsureLLMRecordsTable, d.EnsureLLMUsageTable} {
		if err := ensure(); err != nil {
			t.Fatal(err)
		}
	}
	target := coverageTarget("controlled-user")
	plan, _, err := s.UpdateCoveragePlan(t.Context(), CoveragePlanUpdate{Add: []VerificationTarget{target}, ChangeReason: "初始范围"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = s.UpdateCoveragePlan(t.Context(), CoveragePlanUpdate{Add: []VerificationTarget{coverageTarget("anonymous")}, ExpectedRevision: plan.Revision, ChangeReason: "新增身份"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	proof := coverageRecord(t, s, target, VerificationBlocked)
	if err := d.SetPaused(task.ID, true); err != nil {
		t.Fatal(err)
	}
	archive, err := d.QueueTaskArchive(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM task_archives WHERE id=$1`, archive.ID) })
	if _, err := d.ClaimTaskArchiveJob(t.Context()); err != nil {
		t.Fatal(err)
	}
	snapshot, err := d.SnapshotTaskArchive(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var restored TaskArchiveSnapshot
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if err := d.CompleteTaskArchive(archive.ID, &restored, "synthetic-coverage.tar.zst", "fixture-digest", 1, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := d.QueueTaskArchiveRestore(archive.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ClaimTaskArchiveJob(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.RestoreTaskArchive(archive.ID, &restored, 0); err != nil {
		t.Fatal(err)
	}
	if err := d.CompleteTaskArchiveRestore(archive.ID); err != nil {
		t.Fatal(err)
	}
	q, err := s.ReconcileCoverage(t.Context(), 0, 50)
	if err != nil || q.PlanRevision != 2 || q.Planned != 2 || q.Gaps != 2 || q.WithRecords != 1 {
		t.Fatalf("restored reconciliation: %+v %v", q, err)
	}
	page, err := s.ListVerifications(t.Context(), VerificationFilter{ID: proof.ID})
	if err != nil || len(page.Cases) != 1 || page.Cases[0].Target != target || page.Cases[0].Evidence[0].ActivityID != proof.Evidence[0].ActivityID || page.Cases[0].Blocker != proof.Blocker {
		t.Fatalf("restored source conditions: %+v %v", page, err)
	}
	if n, err := s.GetNode(plan.NodeID); err != nil || n == nil {
		t.Fatalf("plan history missing: %v", err)
	}
	restoredTask, err := d.GetTask(task.ID)
	if err != nil || !restoredTask.Paused {
		t.Fatalf("restore resumed task: %+v %v", restoredTask, err)
	}
}
