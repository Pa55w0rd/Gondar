package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"gondar/db"
)

func TestReportQualityEnrichmentFailurePreservesSavedDelivery(t *testing.T) {
	const original = "# 已保存的报告\n\n详细报告已交付。\n证据复核：材料不足，原因是缺少对照原件。\n"
	for _, err := range []error{nil, errors.New("synthetic auxiliary query failure")} {
		text := reportWithTaskQuality(t.Context(), 7, original, func(context.Context, int64) (*db.TaskQuality, error) {
			return nil, err
		})
		if !strings.HasPrefix(text, original) || !strings.Contains(text, "附加统计暂不可用") || !strings.Contains(text, "未据此判定覆盖完成") {
			t.Fatal("附加统计故障丢失或误述已有报告")
		}
		if strings.Contains(text, "synthetic auxiliary query failure") {
			t.Fatal("内部数据库错误泄露至交付内容")
		}
	}
	text := reportWithTaskQuality(t.Context(), 7, original, func(context.Context, int64) (*db.TaskQuality, error) {
		return &db.TaskQuality{TaskID: "7"}, nil
	})
	if text != original+taskQualityMarkdown(&db.TaskQuality{TaskID: "7"}) {
		t.Fatal("正常摘要未保留完整的原报告")
	}
}

func TestTaskQualityAuthenticatedRouteAndReportExport(t *testing.T) {
	dsn := os.Getenv("GONDAR_PG_DSN")
	if dsn == "" {
		t.Skip("任务交付聚合路由需要显式专用 GONDAR_PG_DSN")
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Close() })
	if err := pg.EnsureTaskArtifactsTable(); err != nil {
		t.Fatal(err)
	}
	task, err := pg.CreateTask("合成质量视图", "只汇总已存证据", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.DeleteTaskCascade(task.ID, true, true) })
	id := strconv.FormatInt(task.ID, 10)
	mt := &Task{ID: id, Description: task.Description, Goal: task.Goal, Store: pg.Exploration(task.ExplorationID)}
	m := &Manager{pg: pg, assets: pg.Assets(), tasks: map[string]*Task{id: mt}, dir: t.TempDir()}
	s := &Server{m: m, ctx: context.Background()}
	s.jwtKey.Store(bytes.Repeat([]byte("fixture-key-only-"), 2))
	h := s.Handler()
	token, err := signJWT(s.currentJWTKey())
	if err != nil {
		t.Fatal(err)
	}
	request := func(path, bearer string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	path := "/api/tasks/" + id + "/quality"
	for _, bearer := range []string{"", "invalid-fixture-token"} {
		if w := request(path, bearer); w.Code != http.StatusUnauthorized {
			t.Fatalf("未授权读取质量摘要：%d %s", w.Code, w.Body.String())
		}
	}
	w := request(path, token)
	var quality db.TaskQuality
	if err := json.Unmarshal(w.Body.Bytes(), &quality); w.Code != http.StatusOK || err != nil || quality.TaskID != id || quality.Findings.Total != 0 {
		t.Fatalf("已授权任务摘要错误：%d %s %v", w.Code, w.Body.String(), err)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("摘要未继承现有认证响应缓存控制")
	}
	for _, missing := range []string{"missing", "-1", "999999999"} {
		if w := request("/api/tasks/"+missing+"/quality", token); w.Code != http.StatusNotFound {
			t.Fatalf("缺失任务错误：%d %s", w.Code, w.Body.String())
		}
	}
	w = request("/api/report?task="+id, token)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), taskQualityMarkdown(&quality)) {
		t.Fatalf("既有报告未复用同一摘要：%d %s", w.Code, w.Body.String())
	}
}

func TestTaskQualityMarkdownPreservesUnknownScopeAndEscapesBlockers(t *testing.T) {
	text := taskQualityMarkdown(&db.TaskQuality{BlockerTotal: 1, Blockers: []db.TaskQualityBlocker{{Kind: "intent", ID: "1", Summary: "合成输出\n# 伪造标题 <script> [伪造](https://fixture.invalid)"}}})
	for _, want := range []string{"零发现不代表低质量或已证明安全", "未登记范围仍未知", "意图 #1", "&lt;script&gt;", `\[伪造\]`} {
		if !strings.Contains(text, want) {
			t.Fatalf("报告摘要缺少合同 %q：%s", want, text)
		}
	}
	if strings.Contains(text, "\n# 伪造标题") || strings.Contains(text, "<script>") {
		t.Fatal("阻塞文本改变了报告结构")
	}
}
