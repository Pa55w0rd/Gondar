package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/skill"
	actool "github.com/Autumn-27/norma/tool"
	"gondar/agent"
	"gondar/db"
)

func searchVisibleSkills(reg *skill.Registry) actool.CoreTool {
	return actool.Build(actool.Spec{
		Name: "SearchSkills", Description: "按当前角色可见的技能名称和简介检索（最多20项）。只发现目录，不加载正文、不解锁MCP，不表示步骤已经执行；找到合适项后再用Skill加载。",
		Schema:   map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string", "description": "当前需要的知识主题，120字以内；留空列目录摘要"}, "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 20}}},
		ReadOnly: func(json.RawMessage) bool { return true }, Concurrent: func(json.RawMessage) bool { return true },
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(ctx context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var args struct {
				Query string `json:"query"`
				Limit int    `json:"limit"`
			}
			if json.Unmarshal(in, &args) != nil || utf8.RuneCountInString(args.Query) > 120 {
				return actool.Errorf("技能检索参数无效"), nil
			}
			if args.Limit <= 0 {
				args.Limit = 10
			}
			args.Limit = min(args.Limit, 20)
			type match struct {
				Name        string `json:"name"`
				Description string `json:"description,omitempty"`
				score       int
			}
			var found []match
			terms := strings.Fields(strings.ToLower(args.Query))
			for _, s := range reg.List() {
				if utf8.RuneCountInString(s.Name) > 128 || strings.ContainsAny(s.Name, "\r\n\t") {
					continue
				}
				text := strings.ToLower(s.Name + " " + s.Description + " " + s.WhenToUse)
				score := 0
				for _, term := range terms {
					if strings.Contains(text, term) {
						score++
					}
				}
				if len(terms) > 0 && score == 0 {
					continue
				}
				desc := strings.Join(strings.Fields(s.Description), " ")
				runes := []rune(desc)
				if len(runes) > 100 {
					desc = string(runes[:100]) + "…"
				}
				found = append(found, match{Name: s.Name, Description: desc, score: score})
			}
			sort.SliceStable(found, func(i, j int) bool {
				if found[i].score != found[j].score {
					return found[i].score > found[j].score
				}
				return found[i].Name < found[j].Name
			})
			total := len(found)
			items := []match{}
			budget := 2000
			for _, v := range found {
				n := utf8.RuneCountInString(v.Name+v.Description) + 16
				if n > budget || len(items) >= args.Limit {
					break
				}
				items = append(items, v)
				budget -= n
			}
			payload, _ := json.Marshal(map[string]any{"items": items, "total": total, "loaded": false, "unlocked": false, "truncated": len(items) < total})
			return actool.Text(string(payload)), nil
		},
	})
}

func skillAssemblyRecorder(parent context.Context, pg *db.DB, info agent.RunInfo, role string) func([]agent.SkillVisibility) {
	if pg == nil || info.ExplorationID <= 0 {
		return nil
	}
	return func(states []agent.SkillVisibility) {
		ctx, cancel := context.WithTimeout(parent, 2*time.Second)
		defer cancel()
		counts := map[string]int{"described": 0, "name_only": 0, "absent": 0}
		for _, state := range states {
			counts[state.State]++
		}
		metadata, _ := json.Marshal(map[string]any{"prompt_assembly": map[string]any{"role": role, "skills": states, "counts": counts, "static_only": true}})
		var nodeID *int64
		if info.IntentID > 0 {
			v := info.IntentID
			nodeID = &v
		}
		_, err := pg.Exploration(info.ExplorationID).AppendActivityContext(ctx, db.Activity{NodeID: nodeID, Worker: role, Kind: "assembly", Summary: fmt.Sprintf("技能索引装配：简介%d项、仅名称%d项、未注入%d项；正文按需加载，未代表执行。", counts["described"], counts["name_only"], counts["absent"]), Metadata: metadata})
		if err != nil {
			log.Printf("[assembly] 记录技能索引状态失败: %v", err)
		}
	}
}
