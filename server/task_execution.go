package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"gondar/agent"
	"gondar/db"
)

func (m *Manager) updateTaskExecution(id string, patch db.TaskExecutionPatch) (*Task, error) {
	m.taskStateMu.Lock()
	defer m.taskStateMu.Unlock()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil, err
	}
	pt, err := m.pg.UpdateTaskExecution(n, patch)
	if err != nil || pt == nil {
		return nil, err
	}
	t, ok := m.Task(id)
	if !ok {
		return nil, nil
	}
	t.updateLifecycle(func(state *taskLifecycleState) {
		state.CompletionMode = pt.CompletionMode
		state.TimeoutSeconds = pt.TimeoutSeconds
		state.MaxRounds = cloneIntPtr(pt.MaxRounds)
		state.FirstRunAt = unixOrZero(pt.FirstRunAt)
		state.DeadlineAt = unixOrZero(pt.DeadlineAt)
	})
	return t, nil
}

func (s *Server) updateTaskExecution(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var request struct {
		CompletionMode *string         `json:"completion_mode"`
		TimeoutSeconds *int            `json:"timeout_seconds"`
		MaxRounds      json.RawMessage `json:"max_rounds"`
	}
	if err := decode(r, &request); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	maxRounds, maxRoundsSet, err := parseTaskMaxRoundsPatch(request.MaxRounds)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if request.CompletionMode == nil && request.TimeoutSeconds == nil && !maxRoundsSet {
		writeErr(w, 400, "至少提供完成策略、时限或规划轮数")
		return
	}
	if request.CompletionMode != nil {
		mode, err := db.NormalizeCompletionMode(*request.CompletionMode)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		request.CompletionMode = &mode
	}
	if request.TimeoutSeconds != nil && (*request.TimeoutSeconds < 0 || *request.TimeoutSeconds > 2147483647) {
		writeErr(w, 400, "任务时限必须为0至2147483647秒，0表示不限时")
		return
	}
	s.concMu.Lock()
	defer s.concMu.Unlock()
	if _, ok := s.m.Task(id); !ok {
		writeErr(w, 404, "task not found")
		return
	}
	if s.engine.IsDeleting(id) || !s.engine.beginTaskOperation(id) {
		writeErr(w, 409, "任务正在删除")
		return
	}
	defer s.engine.decInflight(id)
	// This handler owns one operation; other executions must have drained before
	// mutable budgets/config can change under a live agent.
	if s.engine.inflightCount(id) > 1 {
		writeErr(w, 409, "当前执行仍在收尾，请等待停止后保存")
		return
	}
	t, err := s.m.updateTaskExecution(id, db.TaskExecutionPatch{CompletionMode: request.CompletionMode, TimeoutSeconds: request.TimeoutSeconds, MaxRounds: maxRounds, MaxRoundsSet: maxRoundsSet})
	if errors.Is(err, db.ErrTaskExecutionActive) {
		writeErr(w, 409, err.Error())
		return
	}
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if t == nil {
		writeErr(w, 404, "task not found")
		return
	}
	if request.TimeoutSeconds != nil {
		s.engine.deadline.Delete(id)
		s.engine.stamped.Delete(id)
	}
	s.engine.emitActivity(t, db.Activity{Worker: "system", Kind: "text", Summary: "已保存任务执行设置，未启动任务"})
	writeJSON(w, 200, taskDTO(t, s.resolvedTaskStatus(t)))
}

func parseTaskMaxRoundsPatch(raw json.RawMessage) (*int, bool, error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	var limit *int
	if err := json.Unmarshal(raw, &limit); err != nil {
		return nil, true, errors.New("规划轮数必须为整数或null")
	}
	return limit, true, db.ValidateTaskMaxRounds(limit)
}

// resumeTimeoutTask preserves the existing exploration and accepts a fresh run
// only through the same atomic admission transaction used by terminal followups.
func (s *Server) resumeTimeoutTask(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var request struct {
		TimeoutSeconds *int            `json:"timeout_seconds"`
		MaxRounds      json.RawMessage `json:"max_rounds"`
	}
	if err := decode(r, &request); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, 400, err.Error())
		return
	}
	if request.TimeoutSeconds != nil && (*request.TimeoutSeconds < 0 || *request.TimeoutSeconds > 2147483647) {
		writeErr(w, 400, "任务时限必须为0至2147483647秒，0表示不限时")
		return
	}
	maxRounds, maxRoundsSet, err := parseTaskMaxRoundsPatch(request.MaxRounds)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	patch := db.TaskExecutionPatch{TimeoutSeconds: request.TimeoutSeconds, MaxRounds: maxRounds, MaxRoundsSet: maxRoundsSet}
	queued, err := s.admitTaskWithRequirements(t, s.resumeAdmissionMode(t), false, false, &patch)
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	t.NotifyHint([]string{"人工要求在超时后继续本轮工作：保留已有图、事实、漏洞、附件与证明，严格遵守原授权范围；核对历史执行与未完成方向，不批量重跑旧意图。"})
	lifecycle := t.lifecycleSnapshot()
	metadata, _ := json.Marshal(map[string]any{"timeout_resume": map[string]any{"previous_status": "timeout", "queued": queued, "timeout_seconds": lifecycle.TimeoutSeconds, "max_rounds": lifecycle.MaxRounds}})
	s.engine.emitActivity(t, db.Activity{Worker: "system", Kind: "text", Summary: "超时任务已受理，已有成果保留", Detail: "本次时限从实际执行开始重新计算，规划轮数从本轮开始计数；历史执行与证据记录保留。", Metadata: metadata})
	writeJSON(w, 200, map[string]any{"id": t.ID, "queued": queued, "status": map[bool]string{true: "queued", false: "running"}[queued]})
}

// continueTask starts a human-requested follow-up in the same exploration. It
// retains all proven goals and never reopens completed/blocked intents en masse.
func (s *Server) continueTask(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	previous := t.lifecycleSnapshot().Status
	queued, err := s.admitTaskWhen(t, s.resumeAdmissionMode(t), false, true)
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	t.NotifyHint([]string{"人工要求继续持续挖掘：保留既有事实、漏洞、附件与单项目标证明；严格沿用原授权范围和操作约束。旧目标met不代表新一轮探索完成。先核对未验证面与已执行记录，真实派发少量不重复的可执行方向；缺账号或环境的部分如实记录，不伪造漏洞或时间，不批量重放旧操作。"})
	metadata, _ := json.Marshal(map[string]any{"human_continue": map[string]any{"previous_status": previous, "completion_mode": db.CompletionContinuous, "queued": queued}})
	s.engine.emitActivity(t, db.Activity{Worker: "system", Kind: "text", Summary: "已保留已有成果并继续持续挖掘", Metadata: metadata})
	writeJSON(w, 200, map[string]any{"id": t.ID, "queued": queued, "status": map[bool]string{true: "queued", false: "running"}[queued]})
}

func (e *Engine) pauseContinuousRun(t *Task, reason, detail string, failures ...string) {
	n, err := strconv.ParseInt(t.ID, 10, 64)
	if err != nil {
		return
	}
	e.m.taskStateMu.Lock()
	won, err := e.m.pg.PauseContinuousTask(n)
	if won {
		t.updateLifecycle(func(state *taskLifecycleState) { state.Paused = true; state.CompletedAt = 0 })
	}
	e.m.taskStateMu.Unlock()
	if err != nil || !won {
		return
	}
	t.clearSettle()
	e.Pause(t.ID, agent.AbortContinuousPause)
	metadata, _ := json.Marshal(map[string]any{"continuous_pause": map[string]any{"reason": reason, "detail": detail, "consecutive_reasons": failures, "resumable": true}})
	e.emitActivity(t, db.Activity{Worker: "system", Kind: "text", Summary: "持续挖掘触发保护，已暂停并保留成果", Detail: detail + "；暂停不代表授权范围已测完。检查阻塞后可人工继续。", Metadata: metadata})
}
