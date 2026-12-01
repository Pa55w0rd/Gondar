package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"gondar/db"
)

func TestBuiltinTaskScenesHTTPListProtectionAndCopy(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); _ = m.Close() })
	s := New(ctx, m, t.TempDir(), t.TempDir(), t.TempDir())
	token, err := signJWT(s.currentJWTKey())
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path string, body any) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(b))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	w := do("GET", "/api/task-templates", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("list %d: %s", w.Code, w.Body.String())
	}
	var list struct {
		Templates []db.TaskTemplate `json:"templates"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	var ctf db.TaskTemplate
	var apiScene db.TaskTemplate
	count := 0
	for _, row := range list.Templates {
		if row.BuiltinKey == "" {
			continue
		}
		count++
		if row.BuiltinKey == "source_audit" {
			t.Fatal("retired source-audit template remains available")
		}
		if row.Scene == nil || row.Scene.TimeoutSeconds <= 0 {
			t.Fatalf("missing real defaults: %+v", row)
		}
		if row.BuiltinKey == "ctf" {
			ctf = row
		}
		if row.BuiltinKey == "api_security" {
			apiScene = row
		}
	}
	if count != 13 || ctf.ID == 0 || !ctf.Scene.SeedFirstIntent || ctf.Scene.CoverageEnabled {
		t.Fatalf("scene defaults incorrect: count=%d CTF=%+v", count, ctf)
	}
	if apiScene.ID == 0 || apiScene.Scene == nil || !apiScene.Scene.InheritTimeout || apiScene.Scene.CompletionMode != db.CompletionContinuous {
		t.Fatalf("specialist defaults are missing from actual API response: %+v", apiScene)
	}
	for _, method := range []string{"PATCH", "DELETE"} {
		w = do(method, fmt.Sprintf("/api/task-templates/%d", ctf.ID), map[string]any{"goal": "overwrite"})
		if w.Code != http.StatusForbidden {
			t.Fatalf("builtin %s status=%d body=%s", method, w.Code, w.Body.String())
		}
	}
	w = do("POST", "/api/task-templates", map[string]any{
		"name": fmt.Sprintf("场景自定义-%d", time.Now().UnixNano()), "description": ctf.Description, "goal": ctf.Goal,
		"builtin_key": "ctf", // read-only metadata from clients must not be persisted
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("copy %d: %s", w.Code, w.Body.String())
	}
	var copy db.TaskTemplate
	if err := json.Unmarshal(w.Body.Bytes(), &copy); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.DeleteTaskTemplate(copy.ID) })
	if copy.BuiltinKey != "" || copy.Scene != nil {
		t.Fatalf("client forged builtin identity: %+v", copy)
	}
	w = do("PATCH", fmt.Sprintf("/api/task-templates/%d", copy.ID), map[string]any{"goal": "custom goal"})
	if w.Code != http.StatusOK {
		t.Fatalf("custom copy is not editable: %d %s", w.Code, w.Body.String())
	}
}

func TestSpecialistSceneTaskCreationPreservesContinuousBudgetAndReview(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	// The cancelled server context prevents model execution. Inputs below contain
	// only synthetic local material, so creation cannot seed an external target.
	s := newAdmissionTestServer(m, nil)
	reviewBefore, reviewPresent, err := m.pg.GetSetting("report_recovery_enabled")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := m.pg.ListTaskTemplates()
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{"api_security", "mobile_app", "mini_program", "java_middleware", "cloud_k8s", "ai_application"}
	for index, key := range keys {
		t.Run(key, func(t *testing.T) {
			var template *db.TaskTemplate
			for _, row := range rows {
				if row.BuiltinKey == key {
					template = row
				}
			}
			if template == nil || template.Scene == nil || !template.Scene.InheritTimeout {
				t.Fatalf("specialist %s is unavailable", key)
			}
			timeout := 0
			if index%2 != 0 {
				timeout = 7200
			}
			var maxRounds *int
			if index%3 != 2 {
				limit := 0
				if index%3 == 1 {
					limit = 9
				}
				maxRounds = &limit
			}
			body, _ := json.Marshal(map[string]any{
				"description":     strings.ReplaceAll(template.Description, "{{target}}", "本地合成资料，无在线入口"),
				"goal":            strings.ReplaceAll(template.Goal, "{{target}}", "本地合成资料，无在线入口"),
				"timeout_seconds": timeout, "max_rounds": maxRounds,
				"completion_mode":  template.Scene.CompletionMode,
				"coverage_enabled": template.Scene.CoverageEnabled, "seed_first_intent": false,
			})
			w := httptest.NewRecorder()
			s.createTask(w, httptest.NewRequest(http.MethodPost, "/api/tasks", bytes.NewReader(body)))
			if w.Code != http.StatusCreated {
				t.Fatalf("create %s: %d %s", key, w.Code, w.Body.String())
			}
			var response struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			id, err := strconv.ParseInt(response.ID, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			defer m.pg.DeleteTask(id)
			stored, err := m.pg.GetTask(id)
			if err != nil || stored == nil {
				t.Fatalf("persisted task unavailable: %v", err)
			}
			if stored.CompletionMode != db.CompletionContinuous || !stored.CoverageEnabled || stored.TimeoutSeconds != timeout {
				t.Fatalf("creation changed continuous mode, coverage or timeout: %+v", stored)
			}
			if (stored.MaxRounds == nil) != (maxRounds == nil) || maxRounds != nil && *stored.MaxRounds != *maxRounds {
				t.Fatal("creation changed inherited/unlimited/explicit planner rounds")
			}
			if s.engine.ActiveLLMCalls(response.ID) != 0 {
				t.Fatal("local creation fixture executed a model")
			}
		})
	}
	if value, present, err := m.pg.GetSetting("report_recovery_enabled"); err != nil || present != reviewPresent || value != reviewBefore {
		t.Fatal("scene application changed the existing automatic report-review configuration")
	}
}
