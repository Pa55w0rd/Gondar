package server

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"gondar/agent"
	"gondar/db"
)

func TestCoverageDeliveryDistinguishesPlanGapsAndUnknownUniverse(t *testing.T) {
	q := &db.TaskQuality{VerificationCoverage: &db.CoverageReconciliation{PlanDeclared: true, PlanRevision: 4, Planned: 5, WithRecords: 4, Verified: 1, Gaps: 4, UnplannedRecorded: 2, States: map[string]int{db.VerificationNotTested: 1, db.VerificationBlocked: 1, db.VerificationMissingPrerequisite: 1, db.VerificationInconclusive: 1}}}
	text := taskQualityMarkdown(q)
	for _, want := range []string{"计划修订 4，共 5 格", "剩余缺口 4", "未测 1、受阻 1、缺前提 1、不确定 1", "计划外已登记 2", "未规划范围仍未知"} {
		if !strings.Contains(text, want) {
			t.Fatalf("delivery omitted %q: %s", want, text)
		}
	}
	q.VerificationCoverage = &db.CoverageReconciliation{Recorded: 8}
	text = taskQualityMarkdown(q)
	if !strings.Contains(text, "尚未声明有效覆盖计划，已登记验证格 8") || !strings.Contains(text, "不能据此声称覆盖完成") {
		t.Fatal("no plan became complete coverage")
	}
}

func TestCoverageToolSchemaUpgradePreservesUserSettings(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skip("需要本轮专用PostgreSQL")
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Close() })
	const key = "list_verifications"
	var original json.RawMessage
	if err := pg.QueryRow(`SELECT coalesce((SELECT to_jsonb(t) FROM tools t WHERE key=$1),'null'::jsonb)`, key).Scan(&original); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pg.Exec(`DELETE FROM tools WHERE key=$1`, key)
		if string(original) != "null" {
			pg.Exec(`INSERT INTO tools SELECT (jsonb_populate_record(NULL::tools,$1)).*`, original)
		}
	})
	var schema map[string]any
	for _, seed := range agent.BuiltinToolSeeds() {
		if seed.Key == key {
			raw, _ := json.Marshal(seed.Schema)
			json.Unmarshal(raw, &schema)
		}
	}
	props := schema["properties"].(map[string]any)
	delete(props, "coverage_offset")
	props["limit"].(map[string]any)["default"] = float64(13)
	props["limit"].(map[string]any)["description"] = "保留我的分页说明"
	raw, _ := json.Marshal(schema)
	if _, err := pg.Exec(`INSERT INTO tools(key,system,description,schema,agents,enabled,deferred)
VALUES($1,true,'自定义验证说明',$2,'["worker"]',false,true)
ON CONFLICT(key) DO UPDATE SET system=true,kind='builtin',description=excluded.description,schema=excluded.schema,agents=excluded.agents,enabled=false,deferred=true`, key, raw); err != nil {
		t.Fatal(err)
	}
	if err := refreshExecutionToolContracts(pg); err != nil {
		t.Fatal(err)
	}
	row, err := pg.GetTool(key)
	if err != nil || row == nil {
		t.Fatal(err)
	}
	json.Unmarshal(row.Schema, &schema)
	props = schema["properties"].(map[string]any)
	limit := props["limit"].(map[string]any)
	if props["coverage_offset"] == nil || row.Enabled || !row.Deferred || row.Description != "自定义验证说明" || !reflect.DeepEqual(row.Agents, []string{"worker"}) || limit["default"] != float64(13) || limit["description"] != "保留我的分页说明" {
		t.Fatalf("upgrade lost compatibility: %+v %+v", row, schema)
	}
}
