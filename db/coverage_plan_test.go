package db

import (
	"errors"
	"fmt"
	"sync"
	"testing"
)

func coverageTarget(identity string) VerificationTarget {
	return VerificationTarget{Endpoint: "https://owned.invalid/api/object%2F42", Method: "GET", Input: "query.id", Identity: identity, Technique: "object-access", Variant: "encoded-slash"}
}

func coverageRecord(t *testing.T, s *ExplorationStore, target VerificationTarget, state string) *VerificationRecord {
	t.Helper()
	in := VerificationUpdate{Target: target, State: state, Summary: "相同摘要不能合并不同条件", Observation: "仅当前格的合成观察"}
	if state != VerificationNotTested {
		id, err := s.AppendActivity(Activity{Kind: "tool_result", Summary: "合成基线、测试与对照原件", Detail: "离线测试材料"})
		if err != nil {
			t.Fatal(err)
		}
		roles := []string{"test"}
		if state == VerificationNegative {
			roles = []string{"baseline", "test", "control"}
			in.PrerequisitesMet = true
		}
		if state == VerificationConfirmed {
			roles = []string{"baseline", "test", "impact"}
			in.PrerequisitesMet = true
		}
		if state == VerificationBlocked {
			in.Blocker = "HTTP 403，仅当前身份与请求条件"
			roles = []string{"blocker"}
		}
		if state == VerificationMissingPrerequisite {
			in.MissingPrerequisites = []string{"受控账号"}
		}
		for _, role := range roles {
			in.Evidence = append(in.Evidence, VerificationEvidence{Role: role, Observation: role + "实际观察", ActivityID: id})
		}
	}
	r, err := s.UpsertVerification(t.Context(), in, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	return r.Record
}

func TestCoveragePlanVersionsDoNotCreateExecutionProgress(t *testing.T) {
	d, task, s := verificationTestStore(t)
	before, err := s.PlannerProgress(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	initialFacts, initialFindings, err := d.CountExplorationProgress(task.ExplorationID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.RecordTaskProgress(fmt.Sprint(task.ID), 1, initialFacts, initialFindings, 0); err != nil {
		t.Fatal(err)
	}
	in := CoveragePlanUpdate{Add: []VerificationTarget{coverageTarget("anonymous"), coverageTarget("user-a/object:42")}, ChangeReason: "发现两种身份条件"}
	p, changed, err := s.UpdateCoveragePlan(t.Context(), in, "planner")
	if err != nil || !changed || p.Revision != 1 || len(p.Cells) != 2 {
		t.Fatalf("first: %+v %v %v", p, changed, err)
	}
	again, changed, err := s.UpdateCoveragePlan(t.Context(), in, "planner")
	if err != nil || changed || again.NodeID != p.NodeID {
		t.Fatalf("retry: %+v %v %v", again, changed, err)
	}
	after, err := s.PlannerProgress(t.Context())
	if err != nil || after.AdvancedSince(before) {
		t.Fatalf("plan counted as execution: %+v %v", after, err)
	}
	facts, findings, err := d.CountExplorationProgress(task.ExplorationID)
	if err != nil || facts != initialFacts || findings != initialFindings {
		t.Fatalf("plan reset task progress: %d %d %v", facts, findings, err)
	}
	if idle, err := d.RecordTaskProgress(fmt.Sprint(task.ID), 2, facts, findings, 0); err != nil || idle != 1 {
		t.Fatalf("plan reset idle rounds: %d %v", idle, err)
	}
	update := CoveragePlanUpdate{Add: []VerificationTarget{coverageTarget("user-b/object:42")}, ChangeReason: "新发现身份"}
	if _, _, err := s.UpdateCoveragePlan(t.Context(), update, "planner"); !errors.Is(err, ErrCoveragePlanRevisionConflict) {
		t.Fatalf("missing CAS: %v", err)
	}
	update.ExpectedRevision = 1
	p2, _, err := s.UpdateCoveragePlan(t.Context(), update, "planner")
	if err != nil || p2.PreviousNodeID != p.NodeID || len(p2.Cells) != 3 {
		t.Fatalf("append: %+v %v", p2, err)
	}
	remove := CoveragePlanUpdate{Remove: []string{p.Cells[0].ID}, ExpectedRevision: 2, ChangeReason: "当前范围不适用，保留原计划"}
	p3, changed, err := s.UpdateCoveragePlan(t.Context(), remove, "planner")
	if err != nil || !changed || len(p3.Cells) != 2 || len(p3.RemovedIDs) != 1 {
		t.Fatalf("remove: %+v %v", p3, err)
	}
	facts, findings, err = d.CountExplorationProgress(task.ExplorationID)
	if err != nil || facts != initialFacts || findings != initialFindings {
		t.Fatalf("plan edits changed execution counts: %d %d %v", facts, findings, err)
	}
	if idle, err := d.RecordTaskProgress(fmt.Sprint(task.ID), 3, facts, findings, 0); err != nil || idle != 2 {
		t.Fatalf("plan edits reset idle rounds: %d %v", idle, err)
	}
	old, err := s.GetNode(p.NodeID)
	if err != nil || old == nil {
		t.Fatalf("old plan lost: %v", err)
	}
	if _, _, err := s.UpdateCoveragePlan(t.Context(), CoveragePlanUpdate{Remove: []string{p3.Cells[0].ID}, ExpectedRevision: 3}, "planner"); err == nil {
		t.Fatal("removed without explanation")
	}
	other, err := d.CreateTask("other plan", "synthetic", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.DeleteTask(other.ID) })
	q, err := d.Exploration(other.ExplorationID).ReconcileCoverage(t.Context(), 0, 10)
	if err != nil || q.PlanDeclared || q.Recorded != 0 || len(q.Cases) != 0 {
		t.Fatalf("cross-task plan: %+v %v", q, err)
	}
	if _, _, err := d.Exploration(other.ExplorationID).UpdateCoveragePlan(t.Context(), remove, "planner"); err == nil {
		t.Fatal("foreign plan id accepted")
	}
	if err := d.SetPaused(task.ID, true); err != nil {
		t.Fatal(err)
	}
	archive, err := d.QueueTaskArchive(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM task_archives WHERE id=$1`, archive.ID) })
	if _, _, err := s.UpdateCoveragePlan(t.Context(), CoveragePlanUpdate{Add: []VerificationTarget{coverageTarget("new")}, ExpectedRevision: 3, ChangeReason: "归档后不可写"}, "planner"); !errors.Is(err, ErrTaskExtensionFrozen) {
		t.Fatalf("archive fence: %v", err)
	}
}

func TestCoverageReconcilesLatestExactConditionsAndUnknowns(t *testing.T) {
	d, task, s := verificationTestStore(t)
	if err := d.EnsureTaskArtifactsTable(); err != nil {
		t.Fatal(err)
	}
	states := []string{VerificationNotTested, VerificationBlocked, VerificationMissingPrerequisite, VerificationInconclusive, VerificationNegative, VerificationConfirmed}
	var targets []VerificationTarget
	for _, state := range states {
		targets = append(targets, coverageTarget(state))
	}
	if _, _, err := s.UpdateCoveragePlan(t.Context(), CoveragePlanUpdate{Add: targets, ChangeReason: "明确本轮六格"}, "planner"); err != nil {
		t.Fatal(err)
	}
	var negative *VerificationRecord
	for i, state := range states {
		if state == VerificationNotTested {
			continue
		}
		r := coverageRecord(t, s, targets[i], state)
		if state == VerificationNegative {
			negative = r
		}
	}
	coverageRecord(t, s, coverageTarget("outside-plan"), VerificationNegative)
	q, err := s.ReconcileCoverage(t.Context(), 0, 2)
	if err != nil || !q.PlanDeclared || q.Planned != 6 || q.WithRecords != 5 || q.Verified != 2 || q.Gaps != 4 || q.Recorded != 6 || q.UnplannedRecorded != 1 || q.PlanSatisfied || q.UnrecordedCases != "unknown" {
		t.Fatalf("reconciliation: %+v %v", q, err)
	}
	for _, state := range states {
		if q.States[state] != 1 {
			t.Fatalf("state %s: %+v", state, q.States)
		}
	}
	seen := map[string]bool{}
	for {
		for _, c := range q.Cases {
			if seen[c.ID] {
				t.Fatal("duplicate page")
			}
			seen[c.ID] = true
		}
		if !q.HasMore {
			break
		}
		q, err = s.ReconcileCoverage(t.Context(), q.NextOffset, 2)
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 7 {
		t.Fatalf("lost plan-only or unplanned cells: %v", seen)
	}
	quality, err := d.TaskQuality(t.Context(), task.ID)
	if err != nil || quality.VerificationCoverage.Gaps != 4 || quality.VerificationCoverage.Verified != 2 {
		t.Fatalf("quality divergence: %+v %v", quality, err)
	}
	if err := s.SetNodeState(negative.NodeID, "dismissed"); err != nil {
		t.Fatal(err)
	}
	q, err = s.ReconcileCoverage(t.Context(), 0, 50)
	if err != nil || q.Verified != 1 || q.Gaps != 5 || q.States[VerificationNotTested] != 2 {
		t.Fatalf("dismissed evidence closed cell: %+v %v", q, err)
	}
	if _, err := s.ReconcileCoverage(t.Context(), int(^uint(0)>>1), 50); err != nil {
		t.Fatal(err)
	}
}

func TestCoverageCandidatesIncludeOldGapsBeyondRecentWindow(t *testing.T) {
	_, _, s := verificationTestStore(t)
	old := coverageRecord(t, s, coverageTarget("old-blocked"), VerificationBlocked)
	for i := 0; i < 28; i++ {
		coverageRecord(t, s, coverageTarget(fmt.Sprintf("new-negative-%d", i)), VerificationNegative)
	}
	page, err := s.ListVerifications(t.Context(), VerificationFilter{Limit: 24})
	if err != nil || !page.HasMore || len(page.Cases) != 24 {
		t.Fatalf("fixture: %+v %v", page, err)
	}
	for _, r := range page.Cases {
		if r.ID == old.ID {
			t.Fatal("fixture old case still in recent window")
		}
	}
	q, err := s.ReconcileCoverage(t.Context(), 0, 0)
	if err != nil || q.PlanDeclared || q.PlanSatisfied || len(q.FollowupCandidates) != 1 || q.FollowupCandidates[0].Record.NodeID != old.NodeID {
		t.Fatalf("old gap hidden: %+v %v", q, err)
	}
	if _, _, err := s.UpdateCoveragePlan(t.Context(), CoveragePlanUpdate{Add: []VerificationTarget{coverageTarget("planned-no-record")}, ChangeReason: "发现未测输入"}, "planner"); err != nil {
		t.Fatal(err)
	}
	q, err = s.ReconcileCoverage(t.Context(), 0, 0)
	if err != nil || q.Gaps != 1 || len(q.FollowupCandidates) != 2 || q.FollowupCandidates[0].Record != nil {
		t.Fatalf("unrecorded plan treated as tested: %+v %v", q, err)
	}
}

func TestCoveragePlanSerializesConcurrentRevisions(t *testing.T) {
	_, _, s := verificationTestStore(t)
	if _, _, err := s.UpdateCoveragePlan(t.Context(), CoveragePlanUpdate{Add: []VerificationTarget{coverageTarget("first")}, ChangeReason: "初始"}, "planner"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, identity := range []string{"second", "third"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := s.UpdateCoveragePlan(t.Context(), CoveragePlanUpdate{Add: []VerificationTarget{coverageTarget(identity)}, ExpectedRevision: 1, ChangeReason: "并发新增"}, "planner")
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	success, conflict := 0, 0
	for err := range errs {
		if err == nil {
			success++
		} else if errors.Is(err, ErrCoveragePlanRevisionConflict) {
			conflict++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("CAS: success=%d conflict=%d", success, conflict)
	}
}
