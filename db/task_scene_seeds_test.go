package db

import (
	"errors"
	"strings"
	"testing"
)

func TestBuiltinTaskSceneCatalog(t *testing.T) {
	if len(builtinTaskScenes) != 13 {
		t.Fatalf("scene count=%d", len(builtinTaskScenes))
	}
	keys := map[string]bool{}
	for _, scene := range builtinTaskScenes {
		if keys[scene.key] {
			t.Fatalf("duplicate key %s", scene.key)
		}
		keys[scene.key] = true
		if scene.key == "source_audit" {
			t.Fatal("retired source-audit scene was reintroduced")
		}
		if !strings.Contains(scene.description, "{{target}}") || !strings.Contains(scene.goal, "{{target}}") {
			t.Fatalf("scene %s has no target slot", scene.key)
		}
		if scene.preset.TimeoutSeconds <= 0 || scene.preset.MaxTargets < 1 {
			t.Fatalf("scene %s has invalid defaults", scene.key)
		}
		if _, _, err := normalizeTaskTemplateInput(TaskTemplateInput{Name: scene.name, Description: scene.description, Goal: scene.goal}); err != nil {
			t.Fatal(err)
		}
		if scene.preset.SeedFirstIntent != (scene.key == "ctf") {
			t.Fatalf("unexpected direct-start mode for %s", scene.key)
		}
		if scene.preset.InheritTimeout != (scene.preset.CompletionMode == CompletionContinuous) {
			t.Fatalf("scene %s would replace a continuous task's configured timeout", scene.key)
		}
	}
}

func TestSpecialistTaskSceneExecutionAndDeliveryContract(t *testing.T) {
	for _, key := range []string{"api_security", "mobile_app", "mini_program", "java_middleware", "cloud_k8s", "ai_application"} {
		t.Run(key, func(t *testing.T) {
			preset := taskScenePreset(key)
			if preset == nil || preset.CompletionMode != CompletionContinuous || !preset.InheritTimeout || !preset.CoverageEnabled || preset.SeedFirstIntent {
				t.Fatalf("specialist preset loses continuous planning/coverage/budget: %+v", preset)
			}
			for _, scene := range builtinTaskScenes {
				if scene.key != key {
					continue
				}
				for _, requirement := range []string{"AI复核与交付", "已有成果不因换轮", "防空转", "故障保护", "不编造凭据", "任务范围", "不是整体完成依据"} {
					if !strings.Contains(scene.description, requirement) {
						t.Fatalf("specialist %s omits execution contract %q", key, requirement)
					}
				}
			}
		})
	}
	if taskScenePreset("source_audit") != nil {
		t.Fatal("retired code-audit preset was restored")
	}
}

func TestBuiltinTaskSceneUpgradeIdempotentAndUserSafe(t *testing.T) {
	dsn := testDSN(t)
	d, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	list := func(db *DB) map[string]*TaskTemplate {
		t.Helper()
		rows, err := db.ListTaskTemplates()
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]*TaskTemplate{}
		for _, row := range rows {
			if row.BuiltinKey != "" {
				out[row.BuiltinKey] = row
			}
		}
		if len(out) != 13 {
			t.Fatalf("builtin count=%d", len(out))
		}
		return out
	}
	initial := list(d)
	old := initial["authenticated_business"]
	unlimited := 0
	task, err := d.CreateTaskWithOptions(old.Description, old.Goal, TaskCreateOptions{
		CompletionMode: CompletionContinuous, TimeoutSeconds: 0, MaxRounds: &unlimited,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	var taskBefore string
	if err := d.QueryRow(`SELECT to_jsonb(t)::text FROM tasks t WHERE id=$1`, task.ID).Scan(&taskBefore); err != nil {
		t.Fatal(err)
	}
	if err := d.seedBuiltinTaskScenes(); err != nil {
		t.Fatal(err)
	}
	for key, row := range list(d) {
		if row.ID != initial[key].ID || !row.UpdatedAt.Equal(initial[key].UpdatedAt) {
			t.Fatalf("restart changed %s", key)
		}
		if row.Scene == nil || row.Scene.TimeoutSeconds <= 0 {
			t.Fatalf("scene defaults missing for %s", key)
		}
	}
	goal := "attempted overwrite"
	if _, err := d.PatchTaskTemplate(initial["single_web"].ID, TaskTemplatePatch{Goal: &goal}); !errors.Is(err, ErrTaskTemplateBuiltin) {
		t.Fatalf("builtin update error=%v", err)
	}
	if _, err := d.DeleteTaskTemplate(initial["single_web"].ID); !errors.Is(err, ErrTaskTemplateBuiltin) {
		t.Fatalf("builtin delete error=%v", err)
	}

	// Simulate an older/partial installation plus a legacy custom-name collision.
	if _, err := d.Exec(`DELETE FROM task_templates WHERE builtin_key='ctf'`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM task_templates WHERE builtin_key IN ('api_security','mobile_app','mini_program','java_middleware','cloud_k8s','ai_application')`); err != nil {
		t.Fatal(err)
	}
	custom, err := d.CreateTaskTemplate(TaskTemplateInput{Name: "builtin:ctf", Description: "user description", Goal: "user goal"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = d.DeleteTaskTemplate(custom.ID) }()
	if _, err := d.Exec(`INSERT INTO task_templates(name,nkey,description,goal,intercept_rules,builtin_key) VALUES('源码审计','builtin:source_audit','retired builtin','retired goal','[]','source_audit')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE task_templates SET description='older builtin revision' WHERE builtin_key='finding_retest'`); err != nil {
		t.Fatal(err)
	}
	d2, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	after := list(d2)
	if after["ctf"].ID == initial["ctf"].ID || !after["ctf"].Scene.SeedFirstIntent {
		t.Fatal("missing CTF scene was not reseeded")
	}
	if after["single_web"].ID != initial["single_web"].ID || after["finding_retest"].Description == "older builtin revision" || after["source_audit"] != nil {
		t.Fatal("upgrade did not preserve identity/update managed prompt")
	}
	for _, key := range []string{"api_security", "mobile_app", "mini_program", "java_middleware", "cloud_k8s", "ai_application"} {
		if after[key] == nil || after[key].ID == initial[key].ID || !after[key].Scene.InheritTimeout {
			t.Fatalf("upgrade failed to add specialist %s with inherited budget", key)
		}
	}
	var taskAfter string
	if err := d2.QueryRow(`SELECT to_jsonb(t)::text FROM tasks t WHERE id=$1`, task.ID).Scan(&taskAfter); err != nil {
		t.Fatal(err)
	}
	if taskBefore != taskAfter {
		t.Fatal("scene upgrade changed an existing task snapshot or execution policy")
	}
	user, err := d2.GetTaskTemplate(custom.ID)
	if err != nil || user == nil || user.Description != "user description" || user.Goal != "user goal" || user.BuiltinKey != "" || user.Scene != nil {
		t.Fatalf("user template overwritten: %+v %v", user, err)
	}
}
