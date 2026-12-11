package server

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	actool "github.com/Autumn-27/norma/tool"
	"gondar/agent"
	"gondar/db"
)

func TestVerificationObservationUpgradeAndResumedToolContract(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skip("需要专用PostgreSQL")
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.Close() })
	const key = "record_verification"
	var original json.RawMessage
	if err := pg.QueryRow(`SELECT coalesce((SELECT to_jsonb(t) FROM tools t WHERE key=$1),'null'::jsonb)`, key).Scan(&original); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM tools WHERE key=$1`, key)
		if string(original) != "null" {
			_, _ = pg.Exec(`INSERT INTO tools SELECT (jsonb_populate_record(NULL::tools,$1)).*`, original)
		}
	})
	var stale map[string]any
	for _, seed := range agent.BuiltinToolSeeds() {
		if seed.Key == key {
			raw, _ := json.Marshal(seed.Schema)
			_ = json.Unmarshal(raw, &stale)
		}
	}
	stale["required"] = []string{"target", "state", "summary"}
	props := stale["properties"].(map[string]any)
	props["summary"].(map[string]any)["description"] = "用户摘要说明"
	props["prerequisites_met"].(map[string]any)["default"] = false
	raw, _ := json.Marshal(stale)
	if _, err := pg.Exec(`INSERT INTO tools(key,system,description,schema,agents,enabled,deferred)
VALUES($1,true,'用户验证说明',$2,'["worker"]',false,true)
ON CONFLICT(key) DO UPDATE SET system=true,kind='builtin',description=excluded.description,schema=excluded.schema,agents=excluded.agents,enabled=false,deferred=true`, key, raw); err != nil {
		t.Fatal(err)
	}
	assertContract := func(schema map[string]any) {
		t.Helper()
		input := []byte(`{"target":{"endpoint":"https://owned.invalid","method":"GET","input":"none","identity":"anonymous","technique":"fixture"},"state":"not_tested","summary":"fixture"}`)
		if err := actool.ValidateInput(schema, input); err == nil || !strings.Contains(err.Error(), "observation") {
			t.Fatalf("missing observation accepted: %v", err)
		}
		fields := schema["properties"].(map[string]any)
		if fields["summary"].(map[string]any)["description"] != "用户摘要说明" || fields["prerequisites_met"].(map[string]any)["default"] != false {
			t.Fatal("user annotations lost")
		}
		if _, exists := fields["observation"].(map[string]any)["default"]; exists {
			t.Fatal("observation fabricated by default")
		}
	}
	if err := refreshExecutionToolContracts(pg); err != nil {
		t.Fatal(err)
	}
	row, err := pg.GetTool(key)
	if err != nil || row == nil {
		t.Fatal(err)
	}
	if row.Enabled || !row.Deferred || row.Description != "用户验证说明" || !reflect.DeepEqual(row.Agents, []string{"worker"}) {
		t.Fatal("user bindings or switches changed")
	}
	var current map[string]any
	_ = json.Unmarshal(row.Schema, &current)
	assertContract(current)
	var before, after time.Time
	if err := pg.QueryRow(`SELECT updated_at FROM tools WHERE key=$1`, key).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := refreshExecutionToolContracts(pg); err != nil {
		t.Fatal(err)
	}
	if err := pg.QueryRow(`SELECT updated_at FROM tools WHERE key=$1`, key).Scan(&after); err != nil || !before.Equal(after) {
		t.Fatal("repeated startup rewrote schema")
	}
	oldResolve, oldAugment := agent.ToolResolve, agent.ToolAugment
	t.Cleanup(func() { agent.ToolResolve, agent.ToolAugment = oldResolve, oldAugment })
	agent.ToolAugment = nil
	wireTools(pg, nil)
	// A stale editor can save old required fields after startup. The actual
	// runtime assembly must still overlay the current code contract.
	if err := pg.UpdateTool(key, row.Description, raw, mustJSON([]string{"worker"}), true); err != nil {
		t.Fatal(err)
	}
	registry := actool.NewRegistry(agent.ToolResolve(t.Context(), "worker", agent.NewToolSet(nil, "fixture").WorkerTools())...)
	tool, exists := registry.Get(key)
	if !exists {
		t.Fatal("resumed worker missing enabled verification tool")
	}
	assertContract(tool.InputSchema())
}
