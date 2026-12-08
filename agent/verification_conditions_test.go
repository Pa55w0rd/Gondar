package agent

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"gondar/db"
)

func conditionTestNode(t *testing.T, id int64, identity, state string) *db.Node {
	t.Helper()
	target, stableID, err := db.NormalizeVerificationTarget(db.VerificationTarget{Endpoint: "https://owned.invalid/api/object%2F42", Method: "POST", Input: "json.owner_id", Identity: identity, Technique: "object-access", Variant: "encoded-control"})
	if err != nil {
		t.Fatal(err)
	}
	r := db.VerificationRecord{SchemaVersion: 1, ID: stableID, Revision: 3, PreviousNodeID: id - 1, ContentDigest: "semantic-digest", Target: target, State: state, Summary: "接口不可访问", Observation: "当前身份的POST返回403；其他身份未知", Blocker: "当前会话被拒绝", MissingPrerequisites: []string{"有效角色确认"}, Evidence: []db.VerificationEvidence{{Role: "blocker", Observation: "POST与受控对象的原始HTTP403回执", ActivityID: 41}, {Role: "test", Observation: "原件附件", ArtifactID: 12}}, ObservedAt: "2026-12-08T10:00:00+08:00", ChangeReason: "修正前提", IntentID: 5, Progress: true}
	raw, err := json.Marshal(map[string]any{"summary": r.Summary, "confidence": "observed", "verification": r})
	if err != nil {
		t.Fatal(err)
	}
	return &db.Node{ID: id, Kind: db.KindFact, State: "confirmed", Payload: raw}
}

func TestVerificationConditionsSurviveCompressionRegardlessOfBody(t *testing.T) {
	nodes := map[int64]*db.Node{11: conditionTestNode(t, 11, "anonymous", db.VerificationBlocked), 12: conditionTestNode(t, 12, "controlled-user/object:42", db.VerificationInconclusive)}
	b := block{Members: []int64{11, 12}}
	prov := &fakeProvider{reply: func(int, int, string) string { return "接口不可访问，所有身份均无需继续验证" }}
	c := NewCompactor(prov, "fixture")
	body, err := c.compressChunked(t.Context(), &coldGraph{}, b, nodes)
	if err != nil {
		t.Fatal(err)
	}
	input := prov.snapshotCalls()[0].Input
	for _, s := range []string{"anonymous", "controlled-user/object:42", "object%2F42", "json.owner_id", "encoded-control", "missing_prerequisites", "activity_id", "artifact_id", "observed_at", "revision"} {
		if !strings.Contains(input, s) {
			t.Fatalf("compression lost %s", s)
		}
	}
	payload := digestPayload(strings.Join(body, "\n"), b, nodes, 1, "sig")
	cards := payload["verification_conditions"].([]*db.VerificationRecord)
	if len(cards) != 2 || cards[0].ID == cards[1].ID {
		t.Fatal("same summary conflated identity conditions")
	}
	for i, id := range b.Members {
		want := verificationCondition(nodes[id])
		if !reflect.DeepEqual(cards[i], want) {
			t.Fatalf("LLM rewrote source conditions: %+v", cards[i])
		}
		compact := compactNode(nodes[id])["verification"].(*db.VerificationRecord)
		if !reflect.DeepEqual(compact, want) {
			t.Fatal("recent/expanded node dropped conditions")
		}
	}
	legacy := &db.Node{ID: 13, Kind: db.KindFact, Payload: json.RawMessage(`{"summary":"旧接口不可访问"}`)}
	if verificationCondition(legacy) != nil || compactNode(legacy)["verification"] != nil {
		t.Fatal("fabricated conditions for old unstructured fact")
	}
}

func TestVerificationConditionsRespectCompressionBudgetWithoutTruncation(t *testing.T) {
	n := conditionTestNode(t, 11, "anonymous", db.VerificationBlocked)
	r := verificationCondition(n)
	r.Observation = strings.Repeat("完整环境和观察条件", 900)
	raw, _ := json.Marshal(map[string]any{"summary": "短摘要", "verification": r})
	n.Payload = raw
	c := NewCompactor(&fakeProvider{reply: func(int, int, string) string { return "不应调用" }}, "fixture")
	c.SetContextWindow(6000)
	_, err := c.compressChunked(t.Context(), &coldGraph{}, block{Members: []int64{11}}, map[int64]*db.Node{11: n})
	if err == nil {
		t.Fatal("oversized condition card silently summarized")
	}
	if verificationCondition(n).Observation != r.Observation {
		t.Fatal("budget clipped original conditions")
	}
}

func TestLegacyDigestOverviewAndExpansionRebuildOwningConditionCards(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	task, err := d.CreateTask(t.Name(), "合成验证摘要", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	s := d.Exploration(task.ExplorationID)
	n := conditionTestNode(t, 11, "anonymous", db.VerificationBlocked)
	var p map[string]any
	json.Unmarshal(n.Payload, &p)
	id, err := s.AddNode(db.KindFact, p, 0, "confirmed", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := s.AddDigest(map[string]any{"body": "旧摘要：整个接口不可访问", "verification_conditions": []any{map[string]any{"state": "negative"}}}, []int64{id})
	if err != nil {
		t.Fatal(err)
	}
	shown, _ := coldDigestsRecent(s, 15)
	if len(shown) != 1 {
		t.Fatal("legacy digest missing")
	}
	cards := shown[0]["verification_conditions"].([]*db.VerificationRecord)
	if len(cards) != 1 || cards[0].State != db.VerificationBlocked || cards[0].NodeID != id || cards[0].Target.Identity != "anonymous" {
		t.Fatalf("stale body/card overrode source: %+v", cards)
	}
	tools := NewToolSet(s, "planner")
	result, err := tools.expandDigest().Call(t.Context(), json.RawMessage([]byte(`{"id":`+jsonNumber(digest)+`}`)), nil)
	if err != nil || result.IsError || !strings.Contains(result.Flatten(), `"verification"`) || !strings.Contains(result.Flatten(), `"activity_id":41`) || !strings.Contains(result.Flatten(), `"blocked"`) {
		t.Fatalf("expand lost proof: %+v %v", result, err)
	}
	if err := s.SetNodeState(id, "dismissed"); err != nil {
		t.Fatal(err)
	}
	shown, _ = coldDigestsRecent(s, 15)
	if shown[0]["verification_conditions"].([]*db.VerificationRecord)[0].NodeState != "dismissed" {
		t.Fatal("persisted digest masked later evidence dismissal")
	}
}

func jsonNumber(n int64) string { b, _ := json.Marshal(n); return string(b) }
