package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"unicode/utf8"
)

const (
	maxJSONStreamBytes = 16 << 20
	maxJSONStreamTools = 256
	maxJSONToolBytes   = 8 << 20
)

func isJSONResponse(resp *http.Response) bool {
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return err == nil && (media == "application/json" || strings.HasSuffix(media, "+json"))
}

// readJSONStream waits for the entire negotiated JSON completion before any
// event is released. A truncated body, cancellation or invalid tool must never
// be converted into the SDK's successful message-stop receipt.
func readJSONStream(ctx context.Context, body io.Reader, format Format) (Message, string, Usage, error) {
	raw, err := io.ReadAll(io.LimitReader(body, maxJSONStreamBytes+1))
	if err != nil {
		return Message{}, "", Usage{}, err
	}
	if err := ctx.Err(); err != nil {
		return Message{}, "", Usage{}, err
	}
	if len(raw) > maxJSONStreamBytes {
		return Message{}, "", Usage{}, fmt.Errorf("%s: JSON response exceeds %d bytes", format, maxJSONStreamBytes)
	}
	if !utf8.Valid(raw) {
		return Message{}, "", Usage{}, fmt.Errorf("%s: JSON response contains invalid UTF-8", format)
	}
	if format == FormatOpenAI {
		return parseOpenAIStreamJSON(raw)
	}
	return parseResponsesStreamJSON(raw)
}

func parseOpenAIStreamJSON(raw []byte) (Message, string, Usage, error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return Message{}, "", Usage{}, fmt.Errorf("openai: decode response: %w", err)
	}
	if value := envelope["error"]; len(value) > 0 && !bytes.Equal(value, []byte("null")) {
		return parseOpenAIResponse(raw)
	}
	var choices []struct {
		Index   *int `json:"index"`
		Message *struct {
			Role      string       `json:"role"`
			ToolCalls []oaToolCall `json:"tool_calls"`
		} `json:"message"`
		Finish string `json:"finish_reason"`
	}
	if err := json.Unmarshal(envelope["choices"], &choices); err != nil || len(choices) == 0 || len(choices) > 16 {
		return Message{}, "", Usage{}, fmt.Errorf("openai: incomplete JSON response: invalid choices")
	}
	primary := -1
	for i, choice := range choices {
		index := 0
		if choice.Index != nil {
			index = *choice.Index
		} else if len(choices) != 1 {
			return Message{}, "", Usage{}, fmt.Errorf("openai: incomplete JSON response: missing choice index")
		}
		if index < 0 || index >= 16 || (index == 0 && primary >= 0) {
			return Message{}, "", Usage{}, fmt.Errorf("openai: incomplete JSON response: invalid choice index")
		}
		if index == 0 {
			primary = i
		}
	}
	if primary < 0 {
		return Message{}, "", Usage{}, fmt.Errorf("openai: incomplete JSON response: missing primary choice")
	}
	choice := choices[primary]
	if choice.Message == nil || strings.TrimSpace(choice.Finish) == "" || (choice.Message.Role != "" && choice.Message.Role != "assistant") {
		return Message{}, "", Usage{}, fmt.Errorf("openai: incomplete JSON response: missing assistant message or finish_reason")
	}
	tools := choice.Message.ToolCalls
	if len(tools) > 0 && (choice.Finish == "length" || choice.Finish == "content_filter") {
		return Message{}, "", Usage{}, fmt.Errorf("openai: incomplete JSON response: truncated tool calls")
	}
	seen, toolBytes := map[string]bool{}, 0
	for _, tool := range tools {
		if tool.Type != "" && tool.Type != "function" {
			return Message{}, "", Usage{}, fmt.Errorf("openai: invalid JSON tool type")
		}
		if err := checkJSONTool(tool.ID, tool.Function.Name, tool.Function.Arguments, seen, &toolBytes); err != nil {
			return Message{}, "", Usage{}, fmt.Errorf("openai: %w", err)
		}
	}
	// The SDK consumes only choice 0, never an alternative or concatenation of
	// candidates. Preserve all other response fields, including usage.
	var encoded []json.RawMessage
	_ = json.Unmarshal(envelope["choices"], &encoded)
	envelope["choices"], _ = json.Marshal([]json.RawMessage{encoded[primary]})
	projected, _ := json.Marshal(envelope)
	return parseOpenAIResponse(projected)
}

func parseResponsesStreamJSON(raw []byte) (Message, string, Usage, error) {
	var response struct {
		Status string          `json:"status"`
		Error  json.RawMessage `json:"error"`
		Output []struct {
			Type      string `json:"type"`
			Status    string `json:"status"`
			CallID    string `json:"call_id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"output"`
		IncompleteDetails *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return Message{}, "", Usage{}, fmt.Errorf("openai-responses: decode response: %w", err)
	}
	if len(response.Error) > 0 && !bytes.Equal(response.Error, []byte("null")) {
		return parseResponsesResponse(raw)
	}
	if response.Status != "completed" && !(response.Status == "incomplete" && response.IncompleteDetails != nil && response.IncompleteDetails.Reason == "max_output_tokens") {
		return Message{}, "", Usage{}, fmt.Errorf("openai-responses: incomplete JSON response: status %q", response.Status)
	}
	if response.Output == nil {
		return Message{}, "", Usage{}, fmt.Errorf("openai-responses: incomplete JSON response: missing output")
	}
	seen, toolBytes := map[string]bool{}, 0
	for _, item := range response.Output {
		if item.Status != "" && item.Status != "completed" {
			return Message{}, "", Usage{}, fmt.Errorf("openai-responses: incomplete JSON output item")
		}
		if item.Type == "function_call" {
			if response.Status != "completed" {
				return Message{}, "", Usage{}, fmt.Errorf("openai-responses: incomplete JSON tool calls")
			}
			if err := checkJSONTool(item.CallID, item.Name, item.Arguments, seen, &toolBytes); err != nil {
				return Message{}, "", Usage{}, fmt.Errorf("openai-responses: %w", err)
			}
		}
	}
	return parseResponsesResponse(raw)
}

func checkJSONTool(id, name, arguments string, seen map[string]bool, total *int) error {
	args := strings.TrimSpace(arguments)
	*total += len(args)
	if id == "" || name == "" || seen[id] || len(args) == 0 || args[0] != '{' || !json.Valid([]byte(args)) || len(seen) >= maxJSONStreamTools || *total > maxJSONToolBytes {
		return fmt.Errorf("incomplete JSON tool identity or arguments")
	}
	seen[id] = true
	return nil
}

func yieldJSONCompletion(ctx context.Context, msg Message, stop string, usage Usage, yield func(StreamEvent, error) bool) {
	toolIndex := 0
	emit := func(ev StreamEvent) bool {
		if err := ctx.Err(); err != nil {
			yield(StreamEvent{}, err)
			return false
		}
		return yield(ev, nil)
	}
	for _, block := range msg.Content {
		switch block.Type {
		case BlockText:
			if !emit(StreamEvent{Type: SETextDelta, Text: block.Text}) {
				return
			}
		case BlockThinking:
			if !emit(StreamEvent{Type: SEThinkingDelta, Text: block.Thinking}) {
				return
			}
		case BlockToolUse:
			if !emit(StreamEvent{Type: SEToolUseStart, ToolID: block.ID, ToolName: block.Name, ToolIndex: toolIndex}) || !emit(StreamEvent{Type: SEToolInputJSON, Text: string(block.Input)}) {
				return
			}
			if block.ThoughtSignature != "" && !emit(StreamEvent{Type: SEToolUseSignature, Text: block.ThoughtSignature, ToolIndex: toolIndex}) {
				return
			}
			toolIndex++
		}
	}
	if !emit(StreamEvent{Type: SEMessageDelta, StopReason: stop, Usage: usage}) {
		return
	}
	emit(StreamEvent{Type: SEMessageStop})
}
