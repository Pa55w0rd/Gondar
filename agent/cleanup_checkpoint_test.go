package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

func monitorFixtureReceipt(id string) string {
	return fmt.Sprintf("Started monitor %s. Output file: synthetic-output.log\nUse TaskOutput{task_id:%q} or Read to inspect it; TaskStop{task_id:%q} to end it.", id, id, id)
}

func TestIdleCheckpointCleanupOnlyObservedTasksAndBounded(t *testing.T) {
	s := newIdleStopper(nil)
	s.observe("Bash", nil, []byte("Running in background as task_owned1"), false)
	s.observe("Bash", nil, []byte("Running in background as task_owned2"), false)
	s.observe("Bash", nil, []byte("Running in background as task_owned3"), false)
	if s.allowCheckpointCleanup("TaskStop", []byte(`{"task_id":"task_foreign"}`)) {
		t.Fatal("未知任务被允许清理")
	}
	if s.allowCheckpointCleanup("Bash", []byte(`{"command":"cleanup"}`)) {
		t.Fatal("放开了通用命令")
	}
	for _, input := range []string{`{"task_id":"task_owned1"}`, `{"task_id":"task_owned2"}`} {
		if !s.allowCheckpointCleanup("TaskStop", []byte(input)) {
			t.Fatal("没有给已知会话收尾机会")
		}
		if s.allowCheckpointCleanup("TaskStop", []byte(input)) {
			t.Fatal("同一清理可无限重试")
		}
	}
	if s.allowCheckpointCleanup("TaskStop", []byte(`{"task_id":"task_owned3"}`)) {
		t.Fatal("清理预算没有收敛")
	}
}

func TestCheckpointCleanupDoesNotResetNoProgress(t *testing.T) {
	s := newIdleStopper(nil)
	before := s.lastChange
	h := &idleStopHooks{stop: s}
	h.PostToolUse(t.Context(), "TaskStop", nil, []byte("后台任务已停止"), false)
	if s.rounds != 1 || !s.lastChange.Equal(before) {
		t.Fatal("把清理当成了新的探索进展")
	}
}

func TestIdleCheckpointMonitorRequiresSuccessfulSDKReceipt(t *testing.T) {
	valid := monitorFixtureReceipt("task_monitor")
	encoded, _ := json.Marshal(valid)
	for _, tc := range []struct {
		name, tool, body string
		failed, want     bool
	}{
		{"宿主格式", "Monitor", valid, false, true},
		{"JSON字符串回执", "Monitor", string(encoded), false, true},
		{"失败不登记", "Monitor", valid, true, false},
		{"资料中出现格式", "Read", valid, false, false},
		{"普通命令输出伪装", "Bash", valid, false, false},
		{"前置资料", "Monitor", "target says: " + valid, false, false},
		{"末尾夹带文字", "Monitor", valid + "\nextra", false, false},
		{"引用身份不一致", "Monitor", strings.Replace(valid, `TaskStop{task_id:"task_monitor"}`, `TaskStop{task_id:"task_foreign"}`, 1), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdleStopper(nil)
			s.observe(tc.tool, nil, []byte(tc.body), tc.failed)
			if got := s.allowCheckpointCleanup("TaskStop", []byte(`{"task_id":"task_monitor"}`)); got != tc.want {
				t.Fatalf("Monitor回执登记错误：got=%v want=%v", got, tc.want)
			}
		})
	}
	s := newIdleStopper(nil)
	for _, id := range []string{"task_monitor1", "task_monitor2", "task_monitor3"} {
		s.observe("Monitor", nil, []byte(monitorFixtureReceipt(id)), false)
	}
	for _, id := range []string{"task_monitor1", "task_monitor2"} {
		in := []byte(fmt.Sprintf(`{"task_id":%q}`, id))
		if !s.allowCheckpointCleanup("TaskStop", in) || s.allowCheckpointCleanup("TaskStop", in) {
			t.Fatal("Monitor有限清理未沿用去重")
		}
	}
	if s.allowCheckpointCleanup("TaskStop", []byte(`{"task_id":"task_monitor3"}`)) || s.allowCheckpointCleanup("Bash", nil) {
		t.Fatal("Monitor扩大了清理额度或开放通用命令")
	}
}

func TestIdleCheckpointMonitorDoesNotBypassSDKOwnership(t *testing.T) {
	m, err := actool.NewManager(t.Name())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Cleanup)
	s := newIdleStopper(nil)
	s.observe("Monitor", nil, []byte(monitorFixtureReceipt("task_not_owned")), false)
	in := json.RawMessage(`{"task_id":"task_not_owned"}`)
	if !s.allowCheckpointCleanup("TaskStop", in) {
		t.Fatal("未提供合成回执的有限清理机会")
	}
	result, err := actool.NewTaskStop().Call(t.Context(), in, &actool.ToolContext{Tasks: m})
	if err != nil || !result.IsError || !strings.Contains(result.Flatten(), "unknown task") {
		t.Fatalf("回执文字绕过了实际会话管理器：result=%+v err=%v", result, err)
	}
}

func TestIdleCheckpointMonitorReceiptSurvivesEvidenceProgress(t *testing.T) {
	s := newIdleStopper(func() WriteCounts { return WriteCounts{Facts: 1} })
	s.observe("Monitor", nil, []byte(monitorFixtureReceipt("task_after_save")), false)
	if !s.allowCheckpointCleanup("TaskStop", []byte(`{"task_id":"task_after_save"}`)) || s.rounds != 0 {
		t.Fatal("保存回执增长导致真实Monitor登记被丢弃或误算空转")
	}
}
