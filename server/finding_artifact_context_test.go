package server

import (
	"fmt"
	"net/http"
	"os"
	"strconv"
	"testing"

	"gondar/db"
)

func TestFindingArtifactMutationsRejectInheritedContext(t *testing.T) {
	if os.Getenv("GONDAR_PG_DSN") == "" {
		t.Skip("附件回归需要显式指定独立 PostgreSQL 测试库")
	}
	s, recorded, request := trafficEvidenceServer(t)
	finding, err := s.m.pg.GetFinding(recorded.FindingID)
	if err != nil || finding == nil || finding.TaskID == nil {
		t.Fatalf("读取合成发现失败: %+v %v", finding, err)
	}
	owner := strconv.FormatInt(*finding.TaskID, 10)
	child, err := s.m.CreateTaskWithOptions("合成附件继承任务", "", db.TaskCreateOptions{SourceTaskIDs: []int64{*finding.TaskID}})
	if err != nil {
		t.Fatal(err)
	}
	childID, _ := strconv.ParseInt(child.ID, 10, 64)
	t.Cleanup(func() { _ = s.m.pg.DeleteTask(childID) })
	artifact := &db.TaskArtifact{TaskID: owner, Name: "fixture.pdf", Kind: "pdf", Storage: "synthetic-fixture.pdf", PreviewState: "ready"}
	if err := s.m.pg.InsertTaskArtifact(t.Context(), artifact); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec("DELETE FROM task_artifacts WHERE id=$1", artifact.ID) })

	base := fmt.Sprintf("/api/tasks/%s/artifacts/%d", owner, artifact.ID)
	body := fmt.Sprintf("{\"finding_id\":%d}", finding.ID)
	inherited := "?context_task=" + child.ID
	if w := request(http.MethodPatch, base+inherited, body); w.Code != http.StatusForbidden {
		t.Fatalf("继承上下文附件绑定返回 %d，预期 403", w.Code)
	}
	if w := request(http.MethodPost, base+"/preview"+inherited, "{}"); w.Code != http.StatusForbidden {
		t.Fatalf("继承上下文生成预览返回 %d，预期 403", w.Code)
	}
	current, err := s.m.pg.GetTaskArtifact(artifact.ID)
	if err != nil || current == nil || current.FindingID != 0 || current.PreviewState != "ready" {
		t.Fatalf("继承上下文改变了附件: %+v %v", current, err)
	}
	if w := request(http.MethodPatch, base+"?context_task="+owner, body); w.Code != http.StatusOK {
		t.Fatalf("来源任务的附件绑定返回 %d，预期 200: %s", w.Code, w.Body)
	}
	current, err = s.m.pg.GetTaskArtifact(artifact.ID)
	if err != nil || current == nil || current.FindingID != finding.ID {
		t.Fatalf("来源任务的合法绑定未保存: %+v %v", current, err)
	}
}
