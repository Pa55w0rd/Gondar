package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/skill"
)

func TestSkillSearchIsRoleScopedAndDoesNotUnlock(t *testing.T) {
	reg := skill.NewRegistry(skill.Skill{Name: "auth-fixture", Description: "账户权限对照与证据复核", Instructions: "不应出现在目录中的完整正文", MCPs: []string{"secret-server"}})
	called := false
	reg.OnInvoke = func(skill.Skill) string { called = true; return "" }
	tool := searchVisibleSkills(reg)
	result, err := tool.Call(t.Context(), json.RawMessage(`{"query":"权限","limit":1}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(result)
	if !strings.Contains(string(b), "auth-fixture") || strings.Contains(string(b), "完整正文") || strings.Contains(string(b), "secret-server") || called {
		t.Fatal("检索越过了目录/正文/解锁边界")
	}
	result, err = tool.Call(t.Context(), json.RawMessage(`{"query":"不存在的主题"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(result)
	if strings.Contains(string(b), "auth-fixture") {
		t.Fatal("无匹配时退化成全量列表")
	}
}
