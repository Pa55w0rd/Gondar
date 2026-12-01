package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOpenAIStreamNegotiatesJSONAndKeepsCompletion(t *testing.T) {
	for _, format := range []Format{FormatOpenAI, FormatOpenAIResponses} {
		t.Run(string(format), func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if accept := r.Header.Get("Accept"); !strings.Contains(accept, "text/event-stream") || !strings.Contains(accept, "application/json") {
					t.Errorf("Accept=%q", accept)
				}
				request, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(request), `"stream":true`) {
					t.Errorf("stream request changed: %s", request)
				}
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				if format == FormatOpenAI {
					_, _ = io.WriteString(w, `{"choices":[{"index":1,"message":{"content":"wrong candidate"},"finish_reason":"stop"},{"index":0,"message":{"role":"assistant","content":"观察🧭","reasoning_content":"核对","tool_calls":[{"id":"a","type":"function","function":{"name":"save_a","arguments":"{\"label\":\"a\"}"},"extra_content":{"google":{"thought_signature":"signed-a"}}},{"id":"b","type":"function","function":{"name":"save_b","arguments":"{\"label\":\"b\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":3}}}`)
				} else {
					_, _ = io.WriteString(w, `{"status":"completed","output":[{"type":"reasoning","summary":[{"text":"核对"}]},{"type":"message","content":[{"type":"output_text","text":"观察🧭"}]},{"type":"function_call","call_id":"a","name":"save_a","arguments":"{\"label\":\"a\"}"},{"type":"function_call","call_id":"b","name":"save_b","arguments":"{\"label\":\"b\"}"}],"usage":{"input_tokens":11,"output_tokens":7,"input_tokens_details":{"cached_tokens":3}}}`)
				}
			}))
			defer srv.Close()
			provider, err := NewProvider(Config{Format: format, BaseURL: srv.URL, APIKey: "fixture", Model: "fixture", HTTPClient: srv.Client()})
			if err != nil {
				t.Fatal(err)
			}
			acc := NewAccumulator()
			stops := 0
			for event, err := range provider.Stream(t.Context(), CompletionRequest{Messages: []Message{UserText("fixture")}}) {
				if err != nil {
					t.Fatal(err)
				}
				if event.Type == SEMessageStop {
					stops++
				}
				acc.Add(event)
			}
			msg := acc.Message()
			tools := msg.ToolUses()
			if msg.Text() != "观察🧭" || len(tools) != 2 || tools[0].ID != "a" || tools[1].ID != "b" || string(tools[0].Input) != `{"label":"a"}` || string(tools[1].Input) != `{"label":"b"}` {
				t.Fatalf("message=%+v", msg)
			}
			if format == FormatOpenAI && tools[0].ThoughtSignature != "signed-a" {
				t.Fatal("tool thought signature was lost")
			}
			if acc.StopReason != "tool_use" || acc.Usage.InputTokens != 11 || acc.Usage.OutputTokens != 7 || acc.Usage.CacheReadTokens != 3 || stops != 1 || calls.Load() != 1 {
				t.Fatalf("stop=%s usage=%+v messageStops=%d calls=%d", acc.StopReason, acc.Usage, stops, calls.Load())
			}
		})
	}
}

func TestJSONStreamNeverAcknowledgesInvalidCompletion(t *testing.T) {
	for _, tc := range []struct {
		name   string
		format Format
		body   string
	}{
		{"chat error", FormatOpenAI, `{"error":{"message":"fixture error"}}`},
		{"chat truncated JSON", FormatOpenAI, `{"choices":[{"message":{"content":"partial"}`},
		{"chat invalid UTF-8", FormatOpenAI, "{\"choices\":[{\"message\":{\"content\":\"" + string([]byte{0xff}) + "\"},\"finish_reason\":\"stop\"}]}"},
		{"chat missing finish", FormatOpenAI, `{"choices":[{"message":{"content":"partial"}}]}`},
		{"chat missing message", FormatOpenAI, `{"choices":[{"finish_reason":"stop"}]}`},
		{"chat missing primary", FormatOpenAI, `{"choices":[{"index":1,"message":{"content":"alternative"},"finish_reason":"stop"}]}`},
		{"chat duplicate primary", FormatOpenAI, `{"choices":[{"index":0,"message":{},"finish_reason":"stop"},{"index":0,"message":{},"finish_reason":"stop"}]}`},
		{"chat invalid tool JSON", FormatOpenAI, chatJSONTool(`{"x":`, "tool_calls", "a", "save")},
		{"chat array arguments", FormatOpenAI, chatJSONTool(`[]`, "tool_calls", "a", "save")},
		{"chat empty arguments", FormatOpenAI, chatJSONTool(``, "tool_calls", "a", "save")},
		{"chat missing ID", FormatOpenAI, chatJSONTool(`{}`, "tool_calls", "", "save")},
		{"chat missing name", FormatOpenAI, chatJSONTool(`{}`, "tool_calls", "a", "")},
		{"chat truncated tool", FormatOpenAI, chatJSONTool(`{}`, "length", "a", "save")},
		{"chat duplicate tool ID", FormatOpenAI, `{"choices":[{"message":{"tool_calls":[{"id":"a","function":{"name":"one","arguments":"{}"}},{"id":"a","function":{"name":"two","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`},
		{"responses error", FormatOpenAIResponses, `{"error":{"message":"fixture error"}}`},
		{"responses failed", FormatOpenAIResponses, `{"status":"failed","output":[]}`},
		{"responses pending", FormatOpenAIResponses, `{"status":"in_progress","output":[]}`},
		{"responses missing status", FormatOpenAIResponses, `{"output":[]}`},
		{"responses missing output", FormatOpenAIResponses, `{"status":"completed"}`},
		{"responses null output", FormatOpenAIResponses, `{"status":"completed","output":null}`},
		{"responses partial tool", FormatOpenAIResponses, `{"status":"completed","output":[{"type":"function_call","status":"in_progress","call_id":"a","name":"save","arguments":"{}"}]}`},
		{"responses invalid arguments", FormatOpenAIResponses, `{"status":"completed","output":[{"type":"function_call","call_id":"a","name":"save","arguments":"[1]"}]}`},
		{"responses duplicate tool ID", FormatOpenAIResponses, `{"status":"completed","output":[{"type":"function_call","call_id":"a","name":"one","arguments":"{}"},{"type":"function_call","call_id":"a","name":"two","arguments":"{}"}]}`},
		{"responses truncated tool", FormatOpenAIResponses, `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"function_call","call_id":"a","name":"save","arguments":"{}"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			p, err := NewProvider(Config{Format: tc.format, BaseURL: srv.URL, APIKey: "fixture", Model: "fixture", HTTPClient: srv.Client(), MaxRetries: 3, EmptyResponseRetries: 3})
			if err != nil {
				t.Fatal(err)
			}
			var failure error
			content, acknowledgements := 0, 0
			for event, err := range p.Stream(t.Context(), CompletionRequest{}) {
				if err != nil {
					failure = err
				}
				if event.Type == SETextDelta || event.Type == SEToolUseStart {
					content++
				}
				if event.Type == SEMessageStop || event.Type == SEMessageDelta {
					acknowledgements++
				}
			}
			if failure == nil || content != 0 || acknowledgements != 0 || calls.Load() != 1 {
				t.Fatalf("failure=%v content=%d acknowledgements=%d calls=%d", failure, content, acknowledgements, calls.Load())
			}
		})
	}
}

func chatJSONTool(arguments, finish, id, name string) string {
	return fmt.Sprintf(`{"choices":[{"message":{"tool_calls":[{"id":%q,"function":{"name":%q,"arguments":%q}}]},"finish_reason":%q}]}`, id, name, arguments, finish)
}

func TestJSONTextTruncationKeepsBudgetReason(t *testing.T) {
	for _, tc := range []struct {
		format Format
		body   string
	}{
		{FormatOpenAI, `{"choices":[{"message":{"content":"partial"},"finish_reason":"length"}]}`},
		{FormatOpenAIResponses, `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"message","content":[{"type":"output_text","text":"partial"}]}]}`},
	} {
		msg, stop, _, err := readJSONStream(t.Context(), strings.NewReader(tc.body), tc.format)
		if err != nil || stop != "max_tokens" || msg.Text() != "partial" {
			t.Fatalf("format=%s msg=%+v stop=%s err=%v", tc.format, msg, stop, err)
		}
	}
}

func TestJSONStreamCancellationAndSizeBound(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	entered := make(chan struct{}, 1)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[`)
		w.(http.Flusher).Flush()
		entered <- struct{}{}
		<-r.Context().Done()
	}))
	defer srv.Close()
	defer cancel()
	p, _ := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "fixture", Model: "fixture", HTTPClient: srv.Client()})
	done := make(chan error, 1)
	go func() {
		var failure error
		for event, err := range p.Stream(ctx, CompletionRequest{}) {
			if err != nil {
				failure = err
			} else if event.Type != "" {
				failure = fmt.Errorf("partial JSON emitted %s", event.Type)
			}
		}
		done <- failure
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("JSON response never started")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || calls.Load() != 1 {
			t.Fatalf("err=%v calls=%d", err, calls.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("JSON read ignored cancellation")
	}
	_, _, _, err := readJSONStream(t.Context(), io.LimitReader(zeroJSONReader{}, maxJSONStreamBytes+1), FormatOpenAI)
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized response accepted: %v", err)
	}
}

type zeroJSONReader struct{}

func (zeroJSONReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestStreamReadFailureNeverReplaysEmittedText(t *testing.T) {
	var calls atomic.Int32
	const partial = "data: {\"choices\":[{\"delta\":{\"content\":\"once\"},\"finish_reason\":null}]}\n\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", fmt.Sprint(len(partial)+100))
		_, _ = io.WriteString(w, partial)
	}))
	defer srv.Close()
	p, _ := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "fixture", Model: "fixture", HTTPClient: srv.Client(), MaxRetries: 3})
	var failure error
	var text strings.Builder
	stops := 0
	for event, err := range p.Stream(t.Context(), CompletionRequest{}) {
		if err != nil {
			failure = err
		}
		if event.Type == SETextDelta {
			text.WriteString(event.Text)
		}
		if event.Type == SEMessageStop {
			stops++
		}
	}
	if failure == nil || text.String() != "once" || stops != 0 || calls.Load() != 1 {
		t.Fatalf("err=%v text=%s stops=%d calls=%d", failure, text.String(), stops, calls.Load())
	}
}
