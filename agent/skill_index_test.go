package agent

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Autumn-27/norma/skill"
	actool "github.com/Autumn-27/norma/tool"
)

func TestSkillIndexIncludesNamesInTotalBudget(t *testing.T) {
	var entries []skill.Skill
	for i := 0; i < 300; i++ {
		entries = append(entries, skill.Skill{Name: strings.Repeat("a", 50) + string(rune('一'+i)), Description: strings.Repeat("资料简介", 100)})
	}
	index, states := RenderSkillIndex(entries, 1600)
	if utf8.RuneCountInString(index) > 1600 {
		t.Fatalf("技能名称绕过索引预算: %d", utf8.RuneCountInString(index))
	}
	absent := 0
	for _, s := range states {
		if s.State == "absent" {
			absent++
		}
		if s.State != "absent" && !strings.Contains(index, s.Name) {
			t.Fatal("索引状态与实际文字不同")
		}
	}
	if absent == 0 {
		t.Fatal("应存在未注入项")
	}
	if text, _ := RenderSkillIndex(entries, 1); text != "" {
		t.Fatal("过小预算未保持空索引")
	}
}

func TestSkillAssemblyReflectsFinalToolFilter(t *testing.T) {
	oldAugment, oldResolve := ToolAugment, ToolResolve
	t.Cleanup(func() { ToolAugment, ToolResolve = oldAugment, oldResolve })
	var got []SkillVisibility
	ToolAugment = func(context.Context, string) ([]actool.CoreTool, DeferredInfo, func()) {
		return []actool.CoreTool{skill.NewRegistry(skill.Skill{Name: "fixture", Description: "简介"}).Tool()}, DeferredInfo{SkillGuidance: "fixture：简介", SkillVisibility: []SkillVisibility{{Name: "fixture", State: "described"}}, RecordAssembly: func(s []SkillVisibility) { got = s }}, func() {}
	}
	ToolResolve = func(context.Context, string, []actool.CoreTool) []actool.CoreTool { return nil }
	_, _, cleanup := AugmentTools(t.Context(), "worker", nil)
	cleanup()
	if len(got) != 1 || got[0].State != "absent" {
		t.Fatal("工具已被禁用但仍记录已注入")
	}
}
