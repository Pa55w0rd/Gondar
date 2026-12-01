package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
)

func TestPlannerSkillSearchCannotLaunderStableReads(t *testing.T) {
	for _, alternate := range []bool{false, true} {
		t.Run(fmt.Sprintf("alternate_graph=%t", alternate), func(t *testing.T) {
			calls := 0
			p := captureUsageProvider{stream: func(_ context.Context, yield func(llm.StreamEvent, error) bool) {
				calls++
				if calls > 10 {
					yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "合成结束"}, nil)
					return
				}
				name, input := "SearchSkills", fmt.Sprintf(`{"query":"主题%d"}`, calls)
				if alternate && calls%2 == 0 {
					name, input = "graph_overview", `{}`
				}
				for _, event := range []llm.StreamEvent{{Type: llm.SEToolUseStart, ToolID: fmt.Sprint(calls), ToolName: name}, {Type: llm.SEToolInputJSON, Text: input}, {Type: llm.SEMessageDelta, StopReason: "tool_use"}} {
					if !yield(event, nil) {
						return
					}
				}
			}}
			search := readTool("SearchSkills", "合成目录", obj(map[string]any{"query": str("主题")}), func(context.Context, json.RawMessage) (actool.Result, error) {
				return actool.Text(`{"items":[],"total":0,"loaded":false,"unlocked":false}`), nil
			})
			graph := readTool("graph_overview", "合成状态", obj(nil), func(context.Context, json.RawMessage) (actool.Result, error) {
				return actool.Text(`{"frontier_open":0}`), nil
			})
			_, _, err := captureRun(WithRunInfo(t.Context(), RunInfo{Kind: KindPlanner}), agentcore.Options{Provider: p, Tools: []actool.CoreTool{search, graph}, PermissionMode: permission.ModeBypass, WorkingDir: t.TempDir(), MaxTurns: 20}, "只使用合成目录和图状态", nil)
			wantCalls := 6
			if alternate {
				wantCalls = 8
			}
			if !errors.Is(err, ErrPlannerReadLoop) || calls != wantCalls {
				t.Fatalf("换查询词或夹入目录读取逃过防空转：calls=%d want=%d err=%v", calls, wantCalls, err)
			}
		})
	}
}
