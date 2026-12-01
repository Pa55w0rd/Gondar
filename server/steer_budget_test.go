package server

import (
	"context"
	"github.com/Autumn-27/norma/llm"
	"strings"
	"testing"
)

type rejectingEvidenceHooks struct{}

func (rejectingEvidenceHooks) PreToolUse(context.Context, string, []byte) (bool, string, []byte) {
	return true, "现有范围拒绝", nil
}
func (rejectingEvidenceHooks) PostToolUse(context.Context, string, []byte, []byte, bool) {}
func (rejectingEvidenceHooks) Stop(context.Context, []llm.Message) (bool, []string, string) {
	return false, nil, ""
}

func TestBudgetSteerPreservesEvidenceAndHumanPriority(t *testing.T) {
	e := &Engine{steerBox: map[int64][]workSteerMessage{7: {{text: "软预算", budget: true}}}}
	h := steerHooks{drainForTool: func(name string) (workSteerMessage, bool) { return e.drainSteerForTool(7, name) }}
	for _, name := range []string{"save_evidence", "report_finding", "record_verification", "update_resource", "prove_goal"} {
		if blocked, msg, _ := h.PreToolUse(t.Context(), name, nil); blocked {
			t.Fatalf("软预算挡住了%s: %s", name, msg)
		}
	}
	if len(e.steerBox[7]) != 1 {
		t.Fatal("保存阶段丢掉了提醒")
	}
	e.steerBox[7] = append(e.steerBox[7], workSteerMessage{text: "人工纠偏"})
	if blocked, msg, _ := h.PreToolUse(t.Context(), "save_evidence", nil); !blocked || !strings.Contains(msg, "人工纠偏") {
		t.Fatal("人工指令被软提醒饿死")
	}
	if blocked, msg, _ := h.PreToolUse(t.Context(), "Bash", nil); !blocked || !strings.Contains(msg, "软预算") {
		t.Fatal("预算提醒应在探索工具前交付")
	}
	if len(e.steerBox[7]) != 0 {
		t.Fatal("提醒没有出队")
	}
}

func TestBudgetSteerStillRunsInnerGuard(t *testing.T) {
	e := &Engine{steerBox: map[int64][]workSteerMessage{7: {{text: "预算", budget: true}}}}
	h := steerHooks{inner: rejectingEvidenceHooks{}, drainForTool: func(name string) (workSteerMessage, bool) { return e.drainSteerForTool(7, name) }}
	for _, name := range []string{"save_evidence", "TaskStop"} {
		if blocked, msg, _ := h.PreToolUse(t.Context(), name, nil); !blocked || msg != "现有范围拒绝" {
			t.Fatal("绕过了内层范围/证据校验")
		}
	}
}

func TestBudgetSteerHumanPriorityAndPerClassFIFO(t *testing.T) {
	for _, name := range []string{"Bash", "save_evidence", "TaskStop"} {
		t.Run(name, func(t *testing.T) {
			e := &Engine{steerBox: map[int64][]workSteerMessage{7: {
				{text: "预算一", budget: true}, {text: "人工一"},
				{text: "预算二", budget: true}, {text: "人工二"},
			}}}
			h := steerHooks{drainForTool: func(tool string) (workSteerMessage, bool) { return e.drainSteerForTool(7, tool) }}
			for _, want := range []string{"人工一", "人工二"} {
				if blocked, message, _ := h.PreToolUse(t.Context(), name, nil); !blocked || !strings.Contains(message, want) {
					t.Fatalf("人工/规划者消息未先交付：want=%s got=%s", want, message)
				}
			}
			if name != "Bash" {
				if blocked, message, _ := h.PreToolUse(t.Context(), name, nil); blocked {
					t.Fatalf("软预算阻挡保存或有限清理：%s", message)
				}
			}
			for _, want := range []string{"预算一", "预算二"} {
				if blocked, message, _ := h.PreToolUse(t.Context(), "Bash", nil); !blocked || !strings.Contains(message, want) {
					t.Fatalf("预算类FIFO失序：want=%s got=%s", want, message)
				}
			}
		})
	}
}
