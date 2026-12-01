package reviewqueue

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestResultStrictIdentitySchemaAndCost(t *testing.T) {
	id := Identity{Nonce: strings.Repeat("a", 64), Attempt: 2, Snapshot: strings.Repeat("b", 64)}
	base := CLIResult{Version: 1, Identity: id, Review: Review{State: "insufficient", Reason: "合成材料缺失"}}
	raw, _ := json.Marshal(base)
	if got, err := validResult(raw, id); err != nil || got.CostUSD != nil {
		t.Fatalf("未知费用被当作0或合法结果拒绝: %+v %v", got, err)
	}
	for name, mutate := range map[string]func(*CLIResult){"旧nonce": func(r *CLIResult) { r.Nonce = strings.Repeat("c", 64) }, "旧快照": func(r *CLIResult) { r.Snapshot = strings.Repeat("c", 64) }, "旧attempt": func(r *CLIResult) { r.Attempt-- }, "非法状态": func(r *CLIResult) { r.Review.State = "done" }, "负费用": func(r *CLIResult) { n := -1.0; r.CostUSD = &n }} {
		t.Run(name, func(t *testing.T) {
			r := base
			mutate(&r)
			b, _ := json.Marshal(r)
			if _, err := validResult(b, id); err == nil {
				t.Fatal("无效结果被接纳")
			}
		})
	}
	for _, b := range [][]byte{append(raw, raw...), []byte(`[]`), []byte(strings.Replace(string(raw), `"version":1`, `"version":1,"version":1`, 1)), []byte(strings.Replace(string(raw), `"version":1`, `"version":1,"task_id":99`, 1)), []byte(strings.Repeat("x", MaxResult+1))} {
		if _, err := validResult(b, id); err == nil {
			t.Fatal("非单一严格JSON被接纳")
		}
	}
}
