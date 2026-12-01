package agent

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Autumn-27/norma/skill"
)

type SkillVisibility struct {
	Name  string `json:"name"`
	State string `json:"state"` // described | name_only | absent: actual prompt index
}

// RenderSkillIndex bounds the entire prompt index, including names and notices.
// Full skill instructions remain on demand through Skill; search never unlocks.
func RenderSkillIndex(entries []skill.Skill, budget int) (string, []SkillVisibility) {
	const heading = "\n\n本角色技能目录（资料索引，不表示已加载或执行）：用 SearchSkills 按当前问题检索，再用 Skill 按需加载正文。\n"
	const reserve = 60
	states := make([]SkillVisibility, 0, len(entries))
	if budget < utf8.RuneCountInString(heading)+reserve {
		budget = 0
	}
	var b strings.Builder
	if budget > 0 {
		b.WriteString(heading)
		budget -= utf8.RuneCountInString(heading) + reserve
	}
	absent := 0
	for _, entry := range entries {
		name := entry.Name
		state := SkillVisibility{Name: firstLine(name, 128), State: "absent"}
		if utf8.RuneCountInString(name) <= 128 && !strings.ContainsAny(name, "\r\n\t") {
			desc := strings.Join(strings.Fields(entry.Description), " ")
			if desc == "" {
				desc = strings.Join(strings.Fields(entry.WhenToUse), " ")
			}
			desc = firstLine(desc, 100)
			line := "- " + name
			full := line
			if desc != "" {
				full += "：" + desc
			}
			if n := utf8.RuneCountInString(full) + 1; desc != "" && n <= budget {
				b.WriteString(full + "\n")
				budget -= n
				state.State = "described"
			} else if n := utf8.RuneCountInString(line) + 1; n <= budget {
				b.WriteString(line + "\n")
				budget -= n
				state.State = "name_only"
			}
		}
		if state.State == "absent" {
			absent++
		}
		states = append(states, state)
	}
	if b.Len() > 0 && absent > 0 {
		fmt.Fprintf(&b, "（另有 %d 项未放入初始索引，可按需检索。）\n", absent)
	}
	return b.String(), states
}
