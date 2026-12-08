package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"gondar/db"
)

func TestCoveragePlanToolBindingsAndProgressProtection(t *testing.T) {
	var seed *ToolSeed
	for _, s := range BuiltinToolSeeds() {
		if s.Key == "record_coverage_plan" {
			copy := s
			seed = &copy
		}
	}
	if seed == nil || strings.Join(seed.Agents, ",") != "mainagent,planner" {
		t.Fatalf("planning ownership: %+v", seed)
	}
	tools := NewToolSet(nil, "planner")
	r, err := tools.recordCoveragePlan().Call(t.Context(), json.RawMessage(`{}`), nil)
	if err != nil || !r.IsError {
		t.Fatal("plan accepted outside task")
	}
	_, task, s, wait, _ := autonomyFixture(t)
	tools = NewToolSet(s, "planner")
	tools.SetTaskID(task.ID)
	notifications := 0
	tools.SetNotifyProgress(func() { notifications++ })
	before, err := s.PlannerProgress(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	r, err = tools.recordCoveragePlan().Call(t.Context(), json.RawMessage(`{"expected_revision":0,"change_reason":"新发现另一身份的输入格","add":[{"endpoint":"https://owned.invalid/independent","method":"POST","input":"json.id","identity":"anonymous","technique":"object-access"}]}`), nil)
	if err != nil || r.IsError || !strings.Contains(r.Flatten(), `"progress":false`) || notifications != 0 || tools.Writes().Facts != 0 {
		t.Fatalf("plan fabricated execution: %+v %v", r, err)
	}
	after, err := s.PlannerProgress(t.Context())
	if err != nil || after.AdvancedSince(before) {
		t.Fatalf("plan reset no-progress: %+v %v", after, err)
	}
	if err := wait.Validate(t.Context(), s); err == nil || !strings.Contains(err.Error(), "覆盖计划仍有未测格") {
		t.Fatalf("waiting skipped declared gap: %v", err)
	}
	view := tools.graphOverviewData()
	c, ok := view["verification_coverage"].(*db.CoverageReconciliation)
	if !ok || c.Gaps != 1 || c.WithRecords != 0 || c.PlanSatisfied {
		t.Fatalf("overview gap: %+v", view["verification_coverage"])
	}
	r, err = tools.listVerifications().Call(t.Context(), json.RawMessage(`{"limit":1}`), nil)
	if err != nil || r.IsError || !strings.Contains(r.Flatten(), `"coverage"`) || !strings.Contains(r.Flatten(), `"state":"not_tested"`) {
		t.Fatalf("plan not readable: %+v %v", r, err)
	}
	if tools.GoalMet {
		t.Fatal("coverage changed completion mode")
	}
}

func TestSatisfiedCoverageDoesNotCloseContinuousTaskOrSurviveNewBlocker(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	task, err := d.CreateTaskWithOptions(t.Name(), "仅合成证据", db.TaskCreateOptions{CompletionMode: db.CompletionContinuous})
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	s := d.Exploration(task.ExplorationID)
	target := db.VerificationTarget{Endpoint: "https://owned.invalid/api/object", Method: "POST", Input: "json.id", Identity: "controlled-user/object:42", Technique: "object-access"}
	if _, _, err := s.UpdateCoveragePlan(t.Context(), db.CoveragePlanUpdate{Add: []db.VerificationTarget{target}, ChangeReason: "已知具体格"}, "planner"); err != nil {
		t.Fatal(err)
	}
	activity, err := s.AppendActivity(db.Activity{Kind: "tool_result", Summary: "合成正常基线、测试和阴性对照原件"})
	if err != nil {
		t.Fatal(err)
	}
	in := db.VerificationUpdate{Target: target, State: db.VerificationNegative, Summary: "当前格有效阴性", Observation: "当前受控对象与对照均正常", PrerequisitesMet: true}
	for _, role := range []string{"baseline", "test", "control"} {
		in.Evidence = append(in.Evidence, db.VerificationEvidence{Role: role, Observation: role + "合成观察", ActivityID: activity})
	}
	write, err := s.UpsertVerification(t.Context(), in, "worker")
	if err != nil {
		t.Fatal(err)
	}
	q, err := s.ReconcileCoverage(t.Context(), 0, 10)
	if err != nil || !q.PlanSatisfied || q.Verified != 1 || q.Gaps != 0 {
		t.Fatalf("declared plan: %+v %v", q, err)
	}
	tools := NewToolSet(s, "planner")
	tools.SetTaskID(task.ID)
	r, err := tools.goalMet().Call(t.Context(), json.RawMessage(`{"reason":"计划内全部验证格已有结果"}`), nil)
	if err != nil || !r.IsError || tools.GoalMet {
		t.Fatalf("plan completed continuous task: %+v %v", r, err)
	}
	in.State, in.Summary, in.Observation = db.VerificationBlocked, "新会话失效", "新观察返回403，不再沿用旧阴性"
	in.PrerequisitesMet, in.Blocker, in.ChangeReason = false, "新会话被拒绝", "环境与会话状态已变化"
	in.ExpectedRevision = &write.Record.Revision
	activity, err = s.AppendActivity(db.Activity{Kind: "tool_result", Summary: "合成新会话HTTP403原件"})
	if err != nil {
		t.Fatal(err)
	}
	in.Evidence = []db.VerificationEvidence{{Role: "blocker", Observation: "合成新回执403", ActivityID: activity}}
	if _, err := s.UpsertVerification(t.Context(), in, "worker"); err != nil {
		t.Fatal(err)
	}
	q, err = s.ReconcileCoverage(t.Context(), 0, 10)
	if err != nil || q.PlanSatisfied || q.Recorded != 1 || q.Verified != 0 || q.Gaps != 1 || q.States[db.VerificationBlocked] != 1 {
		t.Fatalf("old negative masked new blocker: %+v %v", q, err)
	}
}
