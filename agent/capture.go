package agent

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/toolcall"
	"gondar/db"
	"gondar/intercept"
	"gondar/sidequestion"
)

// captureRun drives one agent turn-to-completion over Session.Prompt and emits a
// coalesced ActivityRecord per execution step (tool_use / tool_result / text /
// thinking / result). It is shared by every LLM agent in the system (worker,
// planner, …) so their execution is visible instead of a black box — the old
// agentcore.Run discarded every event. The emitted records carry only
// Kind/Tool/ToolUseID/IsError/Summary/Detail; the caller's emit fills in
// IntentID/Worker. Returns the final assistant text + terminal error.
//
// KindText/KindThinking arrive as streaming deltas (one event per fragment); a
// contiguous run is coalesced into a single record so the trace shows whole
// messages, not dozens of fragments.
func captureRun(ctx context.Context, opts agentcore.Options, input string, emit func(db.Activity)) (string, harness.TerminalReason, error) {
	ctx = withModelCallLimit(ctx, opts.MaxDuration)
	s := agentcore.NewSession(withMaterialBoundary(opts))
	defer s.Close() // release the session's background-task manager (temp dir + processes)
	return captureRunSession(ctx, s, input, emit)
}

// captureRunSession is captureRun over an existing session, so a caller can run
// multiple prompts on the SAME conversation (e.g. a settlement round that reuses
// the worker's accumulated context after the main run hit max_turns).
func captureRunSession(ctx context.Context, s *agentcore.Session, input string, emit func(db.Activity)) (string, harness.TerminalReason, error) {
	runCtx, stopRun := context.WithCancelCause(ctx)
	defer stopRun(nil)
	ctx = runCtx
	ctx, auditTrace := intercept.WithTrace(ctx, input, approvalHistory(s.Messages()))
	ctx = toolcall.WithRunID(ctx, auditTrace.RunID())
	ctx = toolcall.WithPromptID(ctx, toolcall.FreshID())
	ctx = withScalarCompatibility(ctx)
	defer auditTrace.Finish()
	var reason harness.TerminalReason
	ctx = harness.WithLateToolObserver(ctx, func(ev harness.Event) {
		if ev.ToolResult == nil || ev.ToolOutcome == nil || ev.ToolOutcome.Phase != "late_receipt" {
			return
		}
		out := blocksText(ev.ToolResult.Content)
		if ev.ToolCall != nil {
			auditTrace.CompleteLate(ev.ToolCall.Key(), out, ev.ToolResult.IsError, ev.ToolOutcome)
		}
		if emit != nil {
			emit(db.Activity{Kind: "tool_late_result", Tool: ev.ToolOutcome.ToolName, ToolUseID: ev.ToolResult.ToolUseID, IsError: ev.ToolResult.IsError, Summary: firstLine(out, 200), Detail: out, Metadata: toolCallMetadata(ev.ToolCall, ev.ToolOutcome)})
		}
	})
	rec := func(r db.Activity) {
		if r.Kind == "text" || r.Kind == "tool_result" {
			auditTrace.Append(db.InterceptContextEntry{Kind: r.Kind, Tool: r.Tool, ToolUseID: r.ToolUseID, Text: r.Detail, IsError: r.IsError})
		}
		if emit != nil {
			emit(r)
		}
	}
	toolNames := map[string]string{} // tool_use id -> name, to label results
	var failures toolFailureLoop
	var reads plannerReadLoop
	watchReads := RunInfoFrom(ctx).Kind == KindPlanner
	failures.planner = watchReads
	var loopErr error

	var tbuf strings.Builder
	var tkind string
	flush := func() {
		if tbuf.Len() == 0 {
			return
		}
		s := strings.TrimSpace(tbuf.String())
		k := tkind
		tbuf.Reset()
		tkind = ""
		if s != "" {
			rec(db.Activity{Kind: k, Summary: firstLine(s, 200), Detail: s})
		}
	}
	addDelta := func(kind, text string) {
		if text == "" {
			return
		}
		if tkind != "" && tkind != kind {
			flush()
		}
		tkind = kind
		tbuf.WriteString(text)
	}
	lastTool := &runTrace{startedAt: time.Now()}
	var lastUsage *llm.Usage

	var finalText string
	var rerr error
	for ev, err := range s.Prompt(ctx, input) {
		if err != nil {
			flush()
			if loopErr != nil {
				rec(activityWithUsage(db.Activity{Kind: "result", IsError: true, Summary: loopErr.Error(), Detail: loopErr.Error()}, lastUsage))
				return finalText, reason, loopErr
			}
			if errors.Is(err, ErrTaskBudgetExpired) {
				reason = harness.ReasonTimeout
				sum, detail := terminalText(ctx, &harness.Terminal{Reason: reason, Err: err}, lastTool)
				rec(activityWithUsage(db.Activity{Kind: "result", Summary: firstLine(sum, 400), Detail: detail}, lastUsage))
				return finalText, reason, err
			}
			if ctx.Err() != nil { // engine/user cancellation, not a provider failure
				sum, detail := terminalText(ctx, &harness.Terminal{Reason: reason, Err: ctx.Err()}, lastTool)
				rec(activityWithUsage(db.Activity{Kind: "result", Summary: firstLine(sum, 400), Detail: detail}, lastUsage))
				return finalText, reason, ctx.Err()
			}
			rec(activityWithUsage(db.Activity{Kind: "result", IsError: true, Summary: "执行出错: " + err.Error(), Detail: err.Error()}, lastUsage))
			return finalText, reason, err
		}
		switch ev.Kind {
		case harness.KindToolUse:
			if ev.ToolUse == nil {
				continue
			}
			flush()
			key := ev.ToolUse.ID
			if ev.ToolCall != nil && ev.ToolCall.Valid() {
				key = ev.ToolCall.Key()
			}
			toolNames[key] = ev.ToolUse.Name
			failures.start(key, ev.ToolUse.Name, ev.ToolUse.Input)
			if watchReads {
				reads.start(key, ev.ToolUse.Name, ev.ToolUse.Input)
			}
			in := string(ev.ToolUse.Input)
			lastTool.start(key, ev.ToolUse.Name, in)
			if ev.ToolCall != nil && ev.ToolCall.Valid() {
				auditTrace.StartInvocation(*ev.ToolCall, ev.ToolUse.Name, ev.ToolUse.Input)
			} else {
				auditTrace.Start(ev.ToolUse.ID, ev.ToolUse.Name, ev.ToolUse.Input)
			}
			rec(db.Activity{Kind: "tool_use", Tool: ev.ToolUse.Name, ToolUseID: ev.ToolUse.ID,
				Summary: ev.ToolUse.Name + " " + firstLine(in, 200), Detail: in, Metadata: toolCallMetadata(ev.ToolCall, nil)})
		case harness.KindToolResult:
			if ev.ToolResult == nil {
				continue
			}
			flush()
			out := blocksText(ev.ToolResult.Content)
			key := ev.ToolResult.ToolUseID
			if ev.ToolCall != nil && ev.ToolCall.Valid() {
				key = ev.ToolCall.Key()
			}
			lastTool.done(key)
			auditTrace.CompleteOutcome(key, out, ev.ToolResult.IsError, ev.ToolOutcome)
			rec(db.Activity{Kind: "tool_result", Tool: toolNames[key], ToolUseID: ev.ToolResult.ToolUseID,
				IsError: ev.ToolResult.IsError, Summary: firstLine(out, 200), Detail: out, Metadata: toolCallMetadata(ev.ToolCall, ev.ToolOutcome)})
			if loopErr == nil {
				if failure := failures.resultWithOutcome(key, ev.ToolResult.IsError, out, ev.ToolOutcome); failure != nil {
					loopErr = failure
					stopRun(failure)
					// Drain the SDK terminal event so the session retains the paired
					// tool history and final usage; do not abandon the iterator here.
				}
			}
			if loopErr == nil && watchReads {
				if spin := reads.result(key, ev.ToolResult.IsError, out); spin != nil {
					loopErr = spin
					stopRun(spin)
				}
			}
		case harness.KindText:
			addDelta("text", ev.Text)
		case harness.KindThinking:
			addDelta("thinking", ev.Text)
		case harness.KindUsage:
			// live cumulative token usage (per model turn). Emitted as a non-rendered
			// "usage" activity carrying only the token fields; the UI uses the latest
			// one for a running session's live token count. Don't flush() here — the
			// buffered final-answer text must stay for the KindResult de-dup.
			if ev.Usage != nil {
				u := *ev.Usage
				lastUsage = &u
				rec(db.Activity{Kind: "usage",
					InputTokens: &u.InputTokens, OutputTokens: &u.OutputTokens,
					CacheReadTokens: &u.CacheReadTokens, CacheWriteTokens: &u.CacheWriteTokens})
			}
		case harness.KindResult:
			if ev.Terminal != nil {
				budgetExpired := errors.Is(ev.Terminal.Err, ErrTaskBudgetExpired)
				if budgetExpired {
					terminal := *ev.Terminal
					terminal.Reason = harness.ReasonTimeout
					ev.Terminal = &terminal
				}
				if ev.Terminal.Reason != harness.ReasonAbortedStreaming {
					sidequestion.Finish(ctx, ev.Terminal.Messages)
				}
				finalText = ev.Terminal.Text
				reason = ev.Terminal.Reason
				// the buffered tail text usually equals Terminal.Text (final answer);
				// drop it to avoid a duplicate record, the result row carries it.
				if tkind == "text" && strings.TrimSpace(tbuf.String()) == strings.TrimSpace(ev.Terminal.Text) {
					tbuf.Reset()
					tkind = ""
				}
				flush() // flush any trailing thinking / non-final text
				sum, detail := ev.Terminal.Text, ev.Terminal.Text
				if sum == "" || ev.Terminal.Reason == harness.ReasonAbortedTools || ev.Terminal.Reason == harness.ReasonAbortedStreaming {
					sum, detail = terminalText(ctx, ev.Terminal, lastTool)
				}
				u := ev.Terminal.Usage // cumulative token usage for this session
				if loopErr != nil {
					sum, detail = loopErr.Error(), loopErr.Error()
				}
				rec(db.Activity{Kind: "result", IsError: ev.Terminal.Err != nil && !budgetExpired || loopErr != nil,
					Summary: firstLine(sum, 400), Detail: detail,
					InputTokens: &u.InputTokens, OutputTokens: &u.OutputTokens,
					CacheReadTokens: &u.CacheReadTokens, CacheWriteTokens: &u.CacheWriteTokens})
				if loopErr != nil {
					rerr = loopErr
				} else if ev.Terminal.Err != nil {
					rerr = ev.Terminal.Err
				}
			}
		}
	}
	flush() // safety: any unflushed text if the stream ended without KindResult
	return finalText, reason, rerr
}

func activityWithUsage(activity db.Activity, usage *llm.Usage) db.Activity {
	if usage == nil {
		return activity
	}
	u := *usage
	activity.InputTokens = &u.InputTokens
	activity.OutputTokens = &u.OutputTokens
	activity.CacheReadTokens = &u.CacheReadTokens
	activity.CacheWriteTokens = &u.CacheWriteTokens
	return activity
}

// blocksText concatenates the text of a tool-result's content blocks.
func blocksText(blocks []llm.ContentBlock) string {
	var b strings.Builder
	for _, bl := range blocks {
		if bl.Type == llm.BlockText && bl.Text != "" {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(bl.Text)
		}
	}
	return b.String()
}

// firstLine returns a single-line, rune-capped preview for the summary column.
func firstLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if before, _, found := strings.Cut(s, "\n"); found {
		s = before
	}
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max]) + "…"
	}
	return s
}

// Preserve the recorded session's visible messages, excluding thinking blocks.
// This is audit context; the judge receives only bounded, paired execution
// evidence selected from it, never assistant prose or thinking blocks.
func approvalHistory(messages []llm.Message) []db.InterceptContextEntry {
	var entries []db.InterceptContextEntry
	for _, message := range messages {
		for _, block := range message.Content {
			entry := db.InterceptContextEntry{Kind: string(message.Role)}
			switch block.Type {
			case llm.BlockText:
				entry.Text = block.Text
			case llm.BlockToolUse:
				entry.Kind, entry.Tool, entry.ToolUseID, entry.Text = "tool_use", block.Name, block.ID, string(block.Input)
			case llm.BlockToolResult:
				entry.Kind, entry.ToolUseID, entry.Text, entry.IsError = "tool_result", block.ToolUseID, blocksText(block.Content), block.IsError
			default:
				continue
			}
			entries = append(entries, entry)
		}
	}
	return entries
}
