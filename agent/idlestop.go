package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/toolcall"
)

// 无增量保护观察真实工具回显与已保存成果，而不是把少量未落库调用
// 当作方向已被证伪。持续有不同成功回显的验证可继续；保存间隔只产生
// 软提醒，不能把还在推进的工作改成空转。
const (
	idleStopRounds        = 8
	idleStopMinElapsed    = 3 * time.Minute
	idleStopOutputHistory = 64
)

const WorkerReasonIdleStop harness.TerminalReason = "idle_stop"

type idleStopper struct {
	mu sync.Mutex

	writes             func() WriteCounts
	lastWrites         int
	start              time.Time
	lastWrite          time.Time
	lastChange         time.Time
	lastReminder       time.Time
	policy             WorkerProgressPolicy
	checkpointReads    int
	unsuccessfulWrites int
	now                func() time.Time
	rounds             int
	nudged             bool
	nudgedBatch        string
	reason             string
	seen               map[[32]byte]bool
	order              [][32]byte
	waiting            map[string]bool
	checkpointCleanup  map[string]bool
}

func newIdleStopper(writes func() WriteCounts) *idleStopper {
	now := time.Now()
	return &idleStopper{
		writes: writes, start: now, lastWrite: now, lastChange: now,
		now: time.Now, seen: make(map[[32]byte]bool), waiting: make(map[string]bool),
		policy: DefaultWorkerProgressPolicy(),
	}
}

func (s *idleStopper) refreshLocked() bool {
	total := s.totalLocked()
	if total <= s.lastWrites {
		return false
	}
	s.lastWrites = total
	s.rounds, s.nudged, s.reason = 0, false, ""
	s.nudgedBatch = ""
	s.checkpointReads = 0
	s.unsuccessfulWrites = 0
	s.lastWrite, s.lastChange = s.now(), s.now()
	s.lastReminder = time.Time{}
	return true
}

func (s *idleStopper) totalLocked() int {
	if s.writes == nil {
		return 0
	}
	return s.writes().Total()
}

func (s *idleStopper) neededLocked() (bool, string) {
	now := s.now()
	grace := time.Duration(s.policy.IdleSeconds) * time.Second
	if now.Sub(s.start) < grace {
		return false, ""
	}
	if s.rounds >= s.policy.IdleRounds && now.Sub(s.lastChange) >= grace {
		return true, fmt.Sprintf("连续%d次调用没有新的成功回显或已保存成果；需要保存检查点并核对阻塞", s.rounds)
	}
	return false, ""
}

func (s *idleStopper) peek() (bool, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshLocked()
	return s.neededLocked()
}

// check 只用于没有工具执行的 Stop 路径。
func (s *idleStopper) check() (bool, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.refreshLocked() {
		s.rounds++
	}
	return s.neededLocked()
}

func (s *idleStopper) advance() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.refreshLocked() {
		s.rounds++
	}
}

// observe 只把实际成功且不同的回显作为短期探索进展；不把模型的草稿、
// 工具参数改写、单纯时间戳变化或工具错误当成成果。
func (s *idleStopper) observe(name string, input, result []byte, failed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wrote := s.refreshLocked()
	var text string
	if json.Unmarshal(result, &text) != nil {
		text = string(result)
	}
	text = strings.TrimSpace(text)
	if !failed {
		if name == "Bash" {
			if match := idleBackgroundTask.FindStringSubmatch(text); len(match) == 2 {
				s.waiting[match[1]] = true
			}
		}
		if name == "Monitor" {
			if match := idleMonitorTask.FindStringSubmatch(text); len(match) == 4 && strings.TrimSpace(match[2]) != "" &&
				match[3] == fmt.Sprintf("Use TaskOutput{task_id:%q} or Read to inspect it; TaskStop{task_id:%q} to end it.", match[1], match[1]) {
				s.waiting[match[1]] = true
			}
		}
		if name == "TaskOutput" {
			var in struct {
				TaskID string `json:"task_id"`
			}
			if json.Unmarshal(input, &in) == nil && in.TaskID != "" {
				s.waiting[in.TaskID] = strings.HasPrefix(text, "[task "+in.TaskID+" | running]")
			}
		}
	}
	if wrote {
		return
	}
	if failed || text == "" || name == "TodoWrite" || strings.EqualFold(name, "sleep") {
		s.rounds++
		return
	}
	key := sha256.Sum256([]byte(name + "\x00" + idleProgressText(text)))
	if s.seen[key] {
		s.rounds++
		return
	}
	s.seen[key] = true
	s.order = append(s.order, key)
	if len(s.order) > idleStopOutputHistory {
		delete(s.seen, s.order[0])
		s.order = s.order[1:]
	}
	s.rounds = 0
	s.unsuccessfulWrites = 0
	s.nudged, s.reason, s.checkpointReads = false, "", 0
	s.nudgedBatch = ""
	s.lastChange = s.now()
}

// Existing-material reads remain available during a real no-progress checkpoint,
// but repeated reads still consume the configured no-progress allowance.
func (s *idleStopper) allowCheckpointRead(name string) bool {
	if !plannerCheckpointTools[name] || idleStopWriteTools[name] {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.checkpointReads >= s.policy.IdleRounds {
		return false
	}
	s.checkpointReads++
	return true
}

func (s *idleStopper) canSave() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshLocked()
	return s.unsuccessfulWrites < s.policy.IdleRounds
}

// Only stop background work actually observed in this session. The SDK's task
// manager independently checks ownership. No arbitrary shell cleanup is allowed.
func (s *idleStopper) allowCheckpointCleanup(name string, input []byte) bool {
	if name != "TaskStop" {
		return false
	}
	var args struct {
		TaskID string `json:"task_id"`
	}
	if json.Unmarshal(input, &args) != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.waiting[args.TaskID] || s.checkpointCleanup[args.TaskID] || len(s.checkpointCleanup) >= 2 {
		return false
	}
	if s.checkpointCleanup == nil {
		s.checkpointCleanup = map[string]bool{}
	}
	s.checkpointCleanup[args.TaskID] = true
	return true
}

var idleBackgroundTask = regexp.MustCompile(`(?:Running in background as |moved to background as )(task_[A-Za-z0-9_-]+)`)

// Match the SDK Monitor receipt, including both references to the same task.
// This only offers a bounded stop attempt; the SDK manager still owns the ID.
var idleMonitorTask = regexp.MustCompile(`^Started monitor (task_[A-Za-z0-9_-]+)\. Output file: ([^\r\n]+)\n(.+)$`)

var idleVolatileTime = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}[T ][0-2]\d:[0-5]\d:[0-5]\d(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?\b`)
var idleHTTPDate = regexp.MustCompile(`(?im)^date:\s*[^\r\n]+`)

func idleProgressText(text string) string {
	return idleVolatileTime.ReplaceAllString(idleHTTPDate.ReplaceAllString(text, "Date: <clock>"), "<clock>")
}

// A running task is real work, not a request to fabricate a fact. Poll it with
// a bounded blocking read; the configured run/task deadline remains effective.
func (s *idleStopper) waitInput(name string, input []byte) ([]byte, bool) {
	if name != "TaskOutput" {
		return nil, false
	}
	var args map[string]any
	if json.Unmarshal(input, &args) != nil {
		return nil, false
	}
	id, _ := args["task_id"].(string)
	s.mu.Lock()
	waiting := s.waiting[id]
	s.mu.Unlock()
	if !waiting {
		return nil, false
	}
	args["block"] = true
	args["timeout_ms"] = 30000
	updated, err := json.Marshal(args)
	return updated, err == nil
}

// request 返回是否已提醒过。计数独立于 PostToolUse：被 PreToolUse 拦截
// 的调用不会进入 PostToolUse，因此不能靠后置钩子推进取消阶段。
func (s *idleStopper) request(reason string, batches ...string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	batch := ""
	if len(batches) > 0 {
		batch = batches[0]
	}
	if s.nudged && batch != "" && batch == s.nudgedBatch {
		return false
	}
	already := s.nudged
	s.nudged, s.reason = true, reason
	s.nudgedBatch = batch
	return already
}

func idlePromptBatch(ctx context.Context) string {
	if id, ok := toolcall.IdentityFrom(ctx); ok && id.Valid() {
		return fmt.Sprintf("%s:%s:%d", id.RunID, id.PromptID, id.Turn)
	}
	return ""
}

func (s *idleStopper) pending() (bool, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshLocked()
	return s.nudged, s.reason
}

type idleStopHooks struct {
	inner  harness.HookRunner
	stop   *idleStopper
	onStop func(string)
	cancel func(error)
	once   sync.Once
}

func (h *idleStopHooks) finish(ctx context.Context, reason string) {
	// 父取消必须保留用户暂停、任务时限等真实原因。
	if ctx.Err() != nil {
		return
	}
	h.once.Do(func() {
		if h.onStop != nil {
			h.onStop(reason)
		}
		if h.cancel != nil {
			h.cancel(AbortIdleStop)
		}
	})
}

func (h *idleStopHooks) PreToolUse(ctx context.Context, name string, input []byte) (bool, string, []byte) {
	var updatedInput []byte
	if h.inner != nil {
		if block, msg, updated := h.inner.PreToolUse(ctx, name, input); block {
			return block, msg, updated
		} else {
			updatedInput = updated
		}
	}
	if ctx.Err() != nil || (idleStopWriteTools[name] && h.stop.canSave()) {
		return false, "", updatedInput
	}
	probeInput := input
	if len(updatedInput) > 0 {
		probeInput = updatedInput
	}
	if updated, waiting := h.stop.waitInput(name, probeInput); waiting {
		return false, "", updated
	}
	needed, reason := h.stop.peek()
	if !needed {
		return false, "", updatedInput
	}
	if h.stop.allowCheckpointRead(name) {
		return false, "", updatedInput
	}
	if h.stop.allowCheckpointCleanup(name, probeInput) {
		return false, "", updatedInput
	}
	if h.stop.request(reason, idlePromptBatch(ctx)) {
		h.finish(ctx, reason)
		return true, idleStopMessage + "（保护已停止本轮，已保存成果保留。）", nil
	}
	return true, idleStopMessage, nil
}

func (h *idleStopHooks) PostToolUse(ctx context.Context, name string, input, result []byte, isErr bool) {
	if h.inner != nil {
		h.inner.PostToolUse(ctx, name, input, result, isErr)
	}
	if name == "TaskStop" {
		// Cleanup is useful settlement, not fresh exploration progress.
		h.stop.advance()
		return
	}
	if idleStopWriteTools[name] {
		// 只有真实成功写入导致 WriteCounts 增长才会清除提醒。
		h.stop.mu.Lock()
		if !h.stop.refreshLocked() {
			h.stop.rounds++
			h.stop.unsuccessfulWrites++
		}
		h.stop.mu.Unlock()
		return
	}
	h.stop.observe(name, input, result, isErr)
}

func (h *idleStopHooks) Stop(ctx context.Context, messages []llm.Message) (bool, []string, string) {
	if h.inner != nil {
		if prevent, blocking, msg := h.inner.Stop(ctx, messages); prevent || len(blocking) > 0 {
			return prevent, blocking, msg
		}
	}
	if ctx.Err() != nil {
		return false, nil, ""
	}
	needed, reason := h.stop.check()
	if !needed {
		return false, nil, ""
	}
	if !h.stop.request(reason) {
		return false, []string{idleStopMessage}, ""
	}
	h.finish(ctx, reason)
	return true, nil, reason
}

func wrapIdleStop(inner harness.HookRunner, writes func() WriteCounts, onStop func(string), cancel ...func(error)) *idleStopHooks {
	h := &idleStopHooks{inner: inner, stop: newIdleStopper(writes), onStop: onStop}
	if len(cancel) > 0 {
		h.cancel = cancel[0]
	}
	return h
}

func workerIdleOutcome(parentCtx, runCtx context.Context, hooks *idleStopHooks, reason harness.TerminalReason, err error) (harness.TerminalReason, error) {
	if parentCtx.Err() != nil {
		return reason, parentCtx.Err()
	}
	// The SDK can naturally end after its first nudge without a second Stop call.
	if err == nil && reason == harness.ReasonCompleted {
		if pending, detail := hooks.stop.pending(); pending {
			hooks.finish(runCtx, detail)
		}
	}
	if errors.Is(context.Cause(runCtx), AbortIdleStop) {
		return WorkerReasonIdleStop, AbortIdleStop
	}
	return reason, err
}

var idleStopWriteTools = map[string]bool{
	"record_fact": true, "insert_assets": true, "report_finding": true,
	"save_evidence": true, "register_resource": true, "update_resource": true,
	"record_verification": true,
}

// IsSettlementTool identifies evidence/ledger writes and the session-owned
// background stop tool, not arbitrary filesystem or target operations.
func IsSettlementTool(name string) bool {
	return idleStopWriteTools[name] || name == "prove_goal" || name == "goal_met" || name == "TaskStop"
}

const idleStopMessage = "本轮触发防空转检查点：连续调用没有新的成功回显或已保存成果，这不表示该方向已安全或没有价值。请停止重复探测，读取已有材料并用 record_fact 保存真实观察，确认漏洞用 report_finding，已有文件直接用 save_evidence 登记；随后说明具体阻塞或可续探步骤。本会话实际登记的后台进程可用 TaskStop 有限收尾，其余资源记录清理责任，不开启通用 Bash 清理。不要为通过保护编造事实。保存真实新增后可继续本意图；没有新增则结束本轮，保留未验证范围。"

func logIdleStop(worker string, taskID, intentID int64, reason string) {
	log.Printf("[worker %s] task %d intent #%d 无增量检查点保护: %s", worker, taskID, intentID, reason)
}

func summarizeWriteDelta(cur, prev WriteCounts) string {
	return fmt.Sprintf("事实+%d 资产+%d 漏洞+%d 附件+%d",
		cur.Facts-prev.Facts, cur.Assets-prev.Assets, cur.Findings-prev.Findings, cur.Artifacts-prev.Artifacts)
}

func idleStopStateText(reason string) string { return strings.TrimSpace(reason) }
