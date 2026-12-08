package server

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"gondar/db"
)

func TestTaskReportExportsRespectAssetVisibility(t *testing.T) {
	dsn := os.Getenv("GONDAR_PG_DSN")
	if dsn == "" {
		t.Skip("任务报告范围测试需要独立 PostgreSQL 测试库")
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Close() })
	if err := pg.EnsureTaskArtifactsTable(); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{pg: pg, assets: pg.Assets(), tasks: map[string]*Task{}, dir: t.TempDir()}
	s := &Server{m: manager, ctx: context.Background()}
	s.jwtKey.Store(bytes.Repeat([]byte("fixture-only-"), 3))
	token, err := signJWT(s.currentJWTKey())
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler()
	request := func(t *testing.T, path string, taskID int64) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path+"?task="+strconv.FormatInt(taskID, 10), nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("任务报告 %s 返回 %d，响应为 %s", path, w.Code, w.Body.String())
		}
		return w
	}
	newTask := func(label, mode string, sources ...int64) *db.Task {
		t.Helper()
		task, err := pg.CreateTaskWithOptions(label, "合成报告范围验证", db.TaskCreateOptions{
			AssetContextMode: mode, SourceTaskIDs: sources,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := pg.DeleteTaskCascade(task.ID, true, true); err != nil {
				t.Errorf("清理合成任务 %d：%v", task.ID, err)
			}
		})
		id := strconv.FormatInt(task.ID, 10)
		manager.tasks[id] = &Task{ID: id, Description: task.Description, Goal: task.Goal, Store: pg.Exploration(task.ExplorationID)}
		return task
	}
	ordinary := newTask("普通报告", db.AssetContextDeclaredScope)
	source := newTask("直接来源", db.AssetContextDeclaredScope)
	narrow := newTask("按资料来源报告", db.AssetContextTaskSources, source.ID)
	peer := newTask("无关报告", db.AssetContextDeclaredScope)
	root := fmt.Sprintf("scope-report-%d.invalid", narrow.ID)
	if _, err := manager.assets.AddAgentScope(narrow.ID, "root_domain", root, "合成声明范围", "manual"); err != nil {
		t.Fatal(err)
	}
	addAsset := func(label, domain string, owner *db.Task) string {
		t.Helper()
		host := label + "." + domain
		value := "https://" + host
		var id int64
		if err := pg.QueryRow(`INSERT INTO assets(type,url,domain,root_domain,task_ids) VALUES('service',$1,$2,$3,$4) RETURNING id`, value, host, domain, []int64{owner.ID}).Scan(&id); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := manager.assets.DeleteByIDs([]int64{id}); err != nil {
				t.Errorf("清理合成资产 %d：%v", id, err)
			}
		})
		return value
	}
	linked := addAsset("ordinary", root, ordinary)
	owned := addAsset("current", root, narrow)
	inherited := addAsset("direct", root, source)
	unrelated := addAsset("peer", root, peer)
	outside := addAsset("outside", "not-"+root, narrow)

	for _, tc := range []struct {
		name string
		id   int64
		show []string
		hide []string
	}{
		{"普通任务仅显示本任务资产", ordinary.ID, []string{linked}, []string{owned, inherited, unrelated, outside}},
		{"资料来源模式同时校验来源与声明范围", narrow.ID, []string{owned, inherited}, []string{linked, unrelated, outside}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			word := request(t, "/api/report/export", tc.id)
			archive, err := zip.NewReader(bytes.NewReader(word.Body.Bytes()), int64(word.Body.Len()))
			if err != nil {
				t.Fatal(err)
			}
			document, err := fs.ReadFile(archive, "word/document.xml")
			if err != nil {
				t.Fatal(err)
			}
			xml := string(document)
			if !strings.Contains(xml, "附录 A 资产清单") || !strings.Contains(xml, fmt.Sprintf("服务 ×%d", len(tc.show))) {
				t.Fatal("Word 报告的范围计数或附录不正确")
			}
			for _, name := range tc.show {
				if !strings.Contains(xml, name) {
					t.Errorf("Word 附录漏了范围内资产 %q", name)
				}
			}
			for _, name := range tc.hide {
				if strings.Contains(xml, name) {
					t.Errorf("Word 附录带出范围外资产 %q", name)
				}
			}
			markdown := request(t, "/api/report", tc.id).Body.String()
			if want := fmt.Sprintf("- 资产：service %d\n", len(tc.show)); !strings.Contains(markdown, want) {
				t.Errorf("Markdown 资产计数不匹配 %q", want)
			}
		})
	}
}
