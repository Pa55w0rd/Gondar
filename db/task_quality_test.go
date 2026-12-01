package db

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func qualityFixture(t *testing.T) (*DB, *Task) {
	t.Helper()
	dsn := os.Getenv("GONDAR_PG_DSN")
	if dsn == "" {
		t.Skip("覆盖与交付聚合需要显式专用 GONDAR_PG_DSN")
	}
	d, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if err := d.EnsureTaskArtifactsTable(); err != nil {
		t.Fatal(err)
	}
	task, err := d.CreateTask("覆盖交付合成夹具", "仅使用已保存的合成材料", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.DeleteTaskCascade(task.ID, true, true) })
	return d, task
}

func qualityExec(t *testing.T, d *DB, query string, args ...any) {
	t.Helper()
	if _, err := d.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func TestTaskQualityCurrentEvidenceIsolationAndReadOnly(t *testing.T) {
	d, task := qualityFixture(t)
	other, err := d.CreateTask("无关合成任务", "不应混入聚合", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.DeleteTaskCascade(other.ID, true, true) })
	linked, err := d.CreateTask("直接关联的合成来源", "允许只读引用已有证明", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.DeleteTaskCascade(linked.ID, true, true) })
	qualityExec(t, d, `INSERT INTO task_relations(task_id,source_task_id) VALUES($1,$2)`, task.ID, linked.ID)
	es, foreign := d.Exploration(task.ExplorationID), d.Exploration(other.ExplorationID)
	node := func(store *ExplorationStore, kind, state string, payload map[string]any) int64 {
		t.Helper()
		id, err := store.AddNode(kind, payload, 5, state, "fixture", nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	fact := node(es, KindFact, "confirmed", map[string]any{"evidence": "合成原件"})
	foreignFact := node(foreign, KindFact, "confirmed", map[string]any{"evidence": "foreign-only-content"})
	linkedFact := node(d.Exploration(linked.ExplorationID), KindFact, "confirmed", map[string]any{"evidence": "直接来源合成原件"})
	dismissed := node(es, KindFact, "dismissed", map[string]any{"evidence": "已撤销原件"})
	for _, goal := range []struct {
		text, state string
		proof       int64
	}{
		{"有当前原件的目标", "met", fact}, {"引用直接来源的目标", "met", linkedFact}, {"尚未证明的目标", "open", 0},
		{"旧完成标志没有证明", "met", 0}, {"错误引用其他任务", "met", foreignFact},
		{"原件已经撤销", "met", dismissed},
	} {
		payload := map[string]any{"text": goal.text}
		if goal.proof > 0 {
			payload["proof_evidence_id"] = goal.proof
		}
		id := node(es, KindGoal, goal.state, payload)
		if goal.proof > 0 {
			qualityExec(t, d, `INSERT INTO exploration_edges(exploration_id,src_id,rel,dst_id) VALUES($1,$2,'proves',$3)`, task.ExplorationID, goal.proof, id)
		}
	}

	for _, state := range []string{ReportReviewSupported, ReportReviewInsufficient, ReportReviewConflicting, ReportReviewUnavailable, "stale", "pending", "failed", "excluded"} {
		fid, err := d.AddFinding(task.ID, 0, "fixture", state, "low", "合成摘要", "合成原件", "fixture", nil)
		if err != nil {
			t.Fatal(err)
		}
		qualityExec(t, d, `UPDATE findings SET report='合成详细报告',evidence_version=1,report_evidence_version=1 WHERE id=$1`, fid)
		switch state {
		case "pending":
			qualityExec(t, d, `UPDATE findings SET evidence='',report=E' \n\t' WHERE id=$1`, fid)
		case "failed":
			qualityExec(t, d, `UPDATE findings SET report_recovery_error='fixture_provider_unavailable' WHERE id=$1`, fid)
		case "excluded":
			qualityExec(t, d, `UPDATE findings SET status='false_positive',evidence='',report='' WHERE id=$1`, fid)
		default:
			reviewState := state
			if state == "stale" {
				reviewState = ReportReviewSupported
			}
			qualityExec(t, d, `UPDATE findings f SET report_review=jsonb_build_object('snapshot',(`+reportReviewSnapshotSQL+`),'result',jsonb_build_object('state',$2::text,'reason','合成复核原因')) WHERE f.id=$1`, fid, reviewState)
			if state == "stale" {
				qualityExec(t, d, `UPDATE findings SET evidence_version=2 WHERE id=$1`, fid)
			}
		}
	}
	if _, err := d.AddFinding(other.ID, 0, "fixture", "foreign-only-content", "high", "", "", "fixture", nil); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"planned", "active", "failed", "cleaned"} {
		qualityExec(t, d, `INSERT INTO task_resources(task_id,kind,name,state,cleanup,origin,expires_at) VALUES($1,'local_file',$2,$2,'合成清理计划','fixture',now())`, task.ID, state)
	}
	intent := node(es, KindIntent, "blocked", map[string]any{"summary": "合成登录验证"})
	qualityExec(t, d, `UPDATE exploration_nodes SET blocked_reason='缺少合成登录身份' WHERE id=$1`, intent)
	for i, state := range []string{VerificationBlocked, VerificationNegative} {
		node(es, KindFact, "confirmed", map[string]any{"verification": VerificationRecord{
			SchemaVersion: 1, ID: "fixture-revised", Revision: int64(i + 1), State: state,
			Summary: "旧阻塞已经解决", Blocker: "不可复活的旧阻塞", Target: VerificationTarget{Endpoint: "https://quality.fixture.invalid", Method: "GET", Input: "none", Identity: "anonymous", Technique: "fixture", Variant: "default"},
		}})
	}
	node(es, KindFact, "confirmed", map[string]any{"verification": VerificationRecord{
		SchemaVersion: 1, ID: "fixture-missing", Revision: 1, State: VerificationMissingPrerequisite,
		Summary: "合成前置条件不齐", MissingPrerequisites: []string{"需提供测试身份"},
	}})
	node(foreign, KindIntent, "blocked", map[string]any{"summary": "foreign-only-content"})
	if _, err := es.AppendActivity(Activity{Worker: "system", Kind: "text", Metadata: json.RawMessage(`{"planner_wait":{"reason":"等待合成条件"}}`)}); err != nil {
		t.Fatal(err)
	}
	var before, after string
	if err := d.QueryRow(`SELECT to_jsonb(t)::text FROM tasks t WHERE id=$1`, task.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	q, err := d.TaskQuality(t.Context(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if q.Goals != (TaskQualityGoals{Total: 6, WithEvidence: 2, Unproven: 4}) {
		t.Fatalf("目标证明归属错误：%+v", q.Goals)
	}
	if q.Findings != (TaskQualityFindings{Total: 8, Active: 7, Excluded: 1, MissingEvidence: 1, MissingReport: 1, StaleReport: 1}) {
		t.Fatalf("发现或报告缺口错误：%+v", q.Findings)
	}
	if q.Reviews != (TaskQualityReviews{Confirmed: 1, Insufficient: 1, Conflicting: 1, Error: 2, Pending: 1, Stale: 1}) {
		t.Fatalf("当前版本复核分布错误：%+v", q.Reviews)
	}
	if q.Resources != (TaskQualityResources{Total: 4, Planned: 1, Uncleaned: 2, Cleaned: 1}) {
		t.Fatalf("把计划误算为残留：%+v", q.Resources)
	}
	raw, _ := json.Marshal(q)
	for _, want := range []string{"缺少合成登录身份", "合成前置条件不齐", "等待合成条件", "fixture_provider_unavailable"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("缺少具体阻塞 %q：%s", want, raw)
		}
	}
	for _, absent := range []string{"foreign-only-content", "不可复活的旧阻塞"} {
		if strings.Contains(string(raw), absent) {
			t.Fatalf("混入其他任务或旧修订：%s", raw)
		}
	}
	if err := d.QueryRow(`SELECT to_jsonb(t)::text FROM tasks t WHERE id=$1`, task.ID).Scan(&after); err != nil || before != after {
		t.Fatalf("读取聚合改变了任务：%v", err)
	}
	if _, err := es.AppendActivity(Activity{Worker: "system", Kind: "text", Metadata: json.RawMessage(`{"human_continue":true}`)}); err != nil {
		t.Fatal(err)
	}
	q, err = d.TaskQuality(t.Context(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range q.Blockers {
		if item.Kind == "wait" {
			t.Fatal("显式继续后仍显示旧等待条件")
		}
	}
}

func TestTaskQualityZeroFindingsAndExactBoundedGaps(t *testing.T) {
	d, task := qualityFixture(t)
	q, err := d.TaskQuality(t.Context(), task.ID)
	if err != nil || q == nil || q.Findings.Total != 0 || q.BlockerTotal != 0 || len(q.Blockers) != 0 {
		t.Fatalf("空任务应只展示事实：%+v %v", q, err)
	}
	for i := 0; i < 25; i++ {
		if _, err := d.Exploration(task.ExplorationID).AddGoal(map[string]any{"text": "尚未证明的合成目标"}, "fixture"); err != nil {
			t.Fatal(err)
		}
	}
	q, err = d.TaskQuality(t.Context(), task.ID)
	if err != nil || q.Goals.Total != 25 || q.Goals.Unproven != 25 || q.BlockerTotal != 25 || len(q.Blockers) != 20 || q.Findings.Total != 0 {
		t.Fatalf("分页样本不应截断总数：%+v %v", q, err)
	}
	if q, err := d.TaskQuality(t.Context(), -1); err != nil || q != nil {
		t.Fatalf("缺失任务不能伪装成零值：%+v %v", q, err)
	}
}
