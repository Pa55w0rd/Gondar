package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"gondar/agent"
	"gondar/db"
	"gondar/llmerrors"
	"gondar/llmrec"
)

func TestTaskRouterTerminalUsageSurvivesWithoutContent(t *testing.T) {
	want := llm.Usage{InputTokens: 17, OutputTokens: 1, CacheReadTokens: 4, CacheWriteTokens: 2}
	for _, cause := range []error{&agent.ModelCallTimeoutError{Limit: time.Second}, context.Canceled, &llm.HTTPError{StatusCode: 503}} {
		p := &scriptedLLMProvider{events: []llm.StreamEvent{{Type: llm.SEMessageStart, Usage: want}}, err: cause}
		hooks := taskLLMStreamHooks{current: func() (taskLLMSelection, error) {
			return taskLLMSelection{provider: p, profileID: 1, errorRules: llmerrors.Rules{{Status: 503, Action: llmerrors.Reject}}}, nil
		}}
		acc, receipts := llm.NewAccumulator(), 0
		var returned error
		for event, err := range streamTaskLLM(t.Context(), "synthetic", llm.CompletionRequest{}, hooks) {
			if err != nil {
				returned = err
				continue
			}
			if event.Type == llm.SEMessageStop || event.Type == llm.SEMessageDelta {
				receipts++
			}
			acc.Add(event)
		}
		if !errors.Is(returned, cause) || acc.Usage != want || p.calls != 1 || receipts != 0 || len(acc.Message().Content) != 0 {
			t.Fatalf("terminal accounting changed: cause=%v err=%v usage=%+v calls=%d receipts=%d", cause, returned, acc.Usage, p.calls, receipts)
		}
	}
}

func TestTaskRouterTerminalCompleteKeepsReturnedValues(t *testing.T) {
	want := llm.Usage{InputTokens: 19, OutputTokens: 3, CacheReadTokens: 2}
	for _, cause := range []error{&agent.ModelCallTimeoutError{Limit: time.Second}, &llm.HTTPError{StatusCode: 503}} {
		calls := 0
		p := retestProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			calls++
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("partial")}}, "partial", want, cause
		}}
		msg, stop, usage, err := completeTaskLLM(t.Context(), "synthetic", llm.CompletionRequest{}, taskLLMStreamHooks{current: func() (taskLLMSelection, error) {
			return taskLLMSelection{provider: p, profileID: 1, errorRules: llmerrors.Rules{{Status: 503, Action: llmerrors.Reject}}}, nil
		}})
		if !errors.Is(err, cause) || msg.Text() != "partial" || stop != "partial" || usage != want || calls != 1 {
			t.Fatalf("terminal Complete erased fields: msg=%+v stop=%s usage=%+v err=%v calls=%d", msg, stop, usage, err, calls)
		}
	}
}

func TestTaskRouterCommittedFailureKeepsUsageWithoutReplay(t *testing.T) {
	for _, tool := range []bool{false, true} {
		events := []llm.StreamEvent{{Type: llm.SEMessageStart, Usage: llm.Usage{InputTokens: 31, CacheReadTokens: 2}}}
		if tool {
			events = append(events, llm.StreamEvent{Type: llm.SEToolUseStart, ToolID: "a", ToolName: "probe"}, llm.StreamEvent{Type: llm.SEToolInputJSON, Text: `{}`})
		} else {
			events = append(events, llm.StreamEvent{Type: llm.SETextDelta, Text: "once"})
		}
		events = append(events, llm.StreamEvent{Type: llm.SEMessageDelta, Usage: llm.Usage{InputTokens: 31, OutputTokens: 7, CacheReadTokens: 2}})
		p := &scriptedLLMProvider{events: events, err: &llm.HTTPError{StatusCode: 503}}
		fallbacks := 0
		hooks := taskLLMStreamHooks{
			current: func() (taskLLMSelection, error) {
				return taskLLMSelection{profileID: 1, provider: p, errorRules: llmerrors.Rules{{Status: 503, Action: llmerrors.Failover}}}, nil
			},
			fallback: func(taskLLMSelection, map[int64]bool) (taskLLMSelection, bool, error) {
				fallbacks++
				return taskLLMSelection{}, false, nil
			},
		}
		acc := llm.NewAccumulator()
		var returned error
		for event, err := range streamTaskLLM(t.Context(), "synthetic", llm.CompletionRequest{}, hooks) {
			if err != nil {
				returned = err
			} else {
				acc.Add(event)
			}
		}
		if p.calls != 1 || fallbacks != 0 || acc.Usage != (llm.Usage{InputTokens: 31, OutputTokens: 7, CacheReadTokens: 2}) || !isTaskLLMRuntimeError(returned) || retryableWorkerModelError(harness.ReasonModelError, returned) {
			t.Fatalf("committed output/usage replayed: tool=%v calls=%d fallbacks=%d usage=%+v err=%v", tool, p.calls, fallbacks, acc.Usage, returned)
		}
		if tool && len(acc.Message().ToolUses()) != 1 {
			t.Fatal("tool was duplicated or dropped")
		}
		if !tool && acc.Message().Text() != "once" {
			t.Fatal("text was duplicated or dropped")
		}
	}
}

func TestTaskRouterFailoverUsageHasPerAttemptMetering(t *testing.T) {
	dsn := os.Getenv("GONDAR_PG_DSN")
	if dsn == "" {
		t.Skip("requires isolated GONDAR_PG_DSN")
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	if err := pg.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}
	usages := []llm.Usage{{InputTokens: 17, OutputTokens: 1, CacheReadTokens: 4, CacheWriteTokens: 2}, {InputTokens: 29, OutputTokens: 2, CacheReadTokens: 7, CacheWriteTokens: 3}, {InputTokens: 23, OutputTokens: 5, CacheReadTokens: 6, CacheWriteTokens: 1}}
	profiles := []string{}
	selections := []taskLLMSelection{}
	providers := []*scriptedLLMProvider{}
	stamp := time.Now().UnixNano()
	for i, usage := range usages {
		start := usage
		if i == 2 {
			start.OutputTokens = 0
		}
		p := &scriptedLLMProvider{events: []llm.StreamEvent{{Type: llm.SEMessageStart, Usage: start}}, err: &llm.HTTPError{StatusCode: 503}}
		if i == 2 {
			p.err = nil
			p.events = append(p.events, llm.StreamEvent{Type: llm.SETextDelta, Text: "winner"}, llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: "end_turn", Usage: usage}, llm.StreamEvent{Type: llm.SEMessageStop})
		}
		profile := fmt.Sprintf("router-meter-%d-%d", stamp, i)
		profiles = append(profiles, profile)
		providers = append(providers, p)
		selections = append(selections, taskLLMSelection{profileID: int64(i + 1), provider: llmrec.Wrap(p, pg, "fixture", profile, "", "", func() bool { return false }), errorRules: llmerrors.Rules{{Status: 503, Action: llmerrors.Failover}}})
	}
	defer func() {
		for _, profile := range profiles {
			pg.Exec(`DELETE FROM llm_usage WHERE profile_name=$1`, profile)
		}
	}()
	fallbacks := 0
	hooks := taskLLMStreamHooks{
		current: func() (taskLLMSelection, error) { return selections[0], nil },
		fallback: func(current taskLLMSelection, tried map[int64]bool) (taskLLMSelection, bool, error) {
			fallbacks++
			return selections[int(current.profileID)], true, nil
		},
	}
	acc, starts := llm.NewAccumulator(), 0
	for event, err := range streamTaskLLM(t.Context(), "synthetic", llm.CompletionRequest{}, hooks) {
		if err != nil {
			t.Fatal(err)
		}
		if event.Type == llm.SEMessageStart {
			starts++
		}
		acc.Add(event)
	}
	if acc.Usage != usages[2] || acc.Message().Text() != "winner" || starts != 1 || fallbacks != 2 {
		t.Fatalf("successful assistant mixed failed attempts: usage=%+v starts=%d fallbacks=%d", acc.Usage, starts, fallbacks)
	}
	for i, profile := range profiles {
		var count int
		var got llm.Usage
		var status string
		err := pg.QueryRow(`SELECT count(*),max(input_tokens),max(output_tokens),max(cache_read),max(cache_write),max(status) FROM llm_usage WHERE profile_name=$1`, profile).Scan(&count, &got.InputTokens, &got.OutputTokens, &got.CacheReadTokens, &got.CacheWriteTokens, &status)
		wantStatus := "error"
		if i == 2 {
			wantStatus = "ok"
		}
		if err != nil || count != 1 || got != usages[i] || status != wantStatus || providers[i].calls != 1 {
			t.Fatalf("attempt %d metering lost/doubled: count=%d usage=%+v status=%s calls=%d err=%v", i, count, got, status, providers[i].calls, err)
		}
	}
}
