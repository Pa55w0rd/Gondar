package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
	"gondar/db"
)

func observationInput(state string) db.VerificationUpdate {
	return db.VerificationUpdate{Target: db.VerificationTarget{Endpoint: "https://owned.invalid/items", Method: "GET", Input: "none", Identity: "anonymous", Technique: "fixture"}, State: state, Summary: "仅核对已保存材料"}
}

func TestVerificationObservationRequiredByFlatRuntimeSchema(t *testing.T) {
	schema := NewToolSet(nil, "planner").RecordVerificationTool().InputSchema()
	for _, state := range []string{db.VerificationNotTested, db.VerificationBlocked, db.VerificationMissingPrerequisite, db.VerificationNegative, db.VerificationConfirmed, db.VerificationInconclusive} {
		t.Run(state, func(t *testing.T) {
			raw, _ := json.Marshal(observationInput(state))
			var in map[string]any
			_ = json.Unmarshal(raw, &in)
			delete(in, "observation")
			missing, _ := json.Marshal(in)
			if err := actool.ValidateInput(schema, missing); err == nil || !strings.Contains(err.Error(), "observation") {
				t.Fatalf("flat runtime validator accepted missing observation: %v", err)
			}
			in["observation"] = "已保存的本格实际观察"
			if state == db.VerificationNotTested {
				in["observation"] = ""
			}
			present, _ := json.Marshal(in)
			if err := actool.ValidateInput(schema, present); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestVerificationObservationRepairNamesExactField(t *testing.T) {
	in := observationInput(db.VerificationConfirmed)
	_, _, err := db.VerificationUpdateIdentity(in)
	if err == nil {
		t.Fatal("confirmed without observation accepted")
	}
	result := verificationRepairResult(in.State, err)
	var out struct {
		Saved          bool     `json:"saved"`
		StateUnchanged bool     `json:"state_unchanged"`
		Code           string   `json:"error_code"`
		Missing        []string `json:"missing_fields"`
		Repair         string   `json:"repair"`
	}
	if err := json.Unmarshal([]byte(result.Flatten()), &out); err != nil {
		t.Fatal(err)
	}
	if !result.IsError || out.Saved || !out.StateUnchanged || out.Code != "verification_observation_required" || strings.Join(out.Missing, ",") != "observation" || !strings.Contains(out.Repair, "顶层") || !strings.Contains(out.Repair, "不重放") {
		t.Fatalf("missing observation received unrelated repair: %s", result.Flatten())
	}
	var fields map[string]any
	_ = json.Unmarshal([]byte(result.Flatten()), &fields)
	if _, injected := fields["observation"]; injected {
		t.Fatal("repair fabricated an observation")
	}
}

// Exercise the real worker/SDK path: schema rejection and handler rejection
// must both allow a bounded correction using already persisted material.
func TestWorkerRepairsMissingObservationWithoutReplaying(t *testing.T) {
	for _, invalid := range []string{"omitted", "", " \t\r\n"} {
		t.Run(fmt.Sprintf("observation=%q", invalid), func(t *testing.T) {
			d := testDB(t)
			defer d.Close()
			task, err := d.CreateTask(t.Name(), "仅核对本地合成材料", nil, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer d.DeleteTask(task.ID)
			store := d.Exploration(task.ExplorationID)
			fact, err := store.AddNode(db.KindFact, map[string]any{"summary": "合成原件", "evidence": "本地合成响应，缺基线对照"}, 0, "confirmed", "fixture", nil)
			if err != nil {
				t.Fatal(err)
			}
			intentID, err := store.AddIntent(map[string]any{"summary": "只核对已存证据，不请求目标"}, 1, nil, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			intent, _ := store.GetNode(intentID)
			input := observationInput(db.VerificationInconclusive)
			input.Evidence = []db.VerificationEvidence{{Role: "test", NodeID: fact, Observation: "已有原件显示缺对照"}}
			calls, saved := 0, false
			provider := plannerStateProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
				calls++
				for _, tool := range req.Tools {
					if tool.Name == "record_verification" {
						missing := []byte(`{"target":{},"state":"not_tested","summary":"fixture"}`)
						if err := actool.ValidateInput(tool.InputSchema, missing); err == nil || !strings.Contains(err.Error(), "observation") {
							t.Error("provider received stale required fields")
						}
					}
				}
				page, err := store.ListVerifications(t.Context(), db.VerificationFilter{})
				if err != nil {
					t.Fatal(err)
				}
				if calls == 2 {
					if len(page.Cases) != 0 {
						t.Fatal("invalid observation wrote a record")
					}
					messages, _ := json.Marshal(req.Messages)
					if !strings.Contains(string(messages), "observation") {
						t.Fatal("repair omitted exact missing field")
					}
				}
				if calls <= 2 {
					input.Observation = "已有原件缺少基线对照，本格结论不确定"
					raw, _ := json.Marshal(input)
					if calls == 1 {
						var fields map[string]any
						_ = json.Unmarshal(raw, &fields)
						fields["observation"] = invalid
						if invalid == "omitted" {
							delete(fields, "observation")
						}
						raw, _ = json.Marshal(fields)
					}
					return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: llm.BlockToolUse, ID: fmt.Sprint(calls), Name: "record_verification", Input: raw}}}, "tool_use", llm.Usage{}, nil
				}
				saved = len(page.Cases) == 1 && page.Cases[0].Revision == 1 && page.Cases[0].Observation == input.Observation
				return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("已核对真实保存回执，仍缺对照")}}, "end_turn", llm.Usage{}, nil
			}}
			worker := NewWorker(provider, "fixture", t.TempDir(), nil, 200000, 8)
			worker.SetNonStreaming(func() bool { return true })
			var events []db.Activity
			_, writes, err := worker.Execute(t.Context(), "fixture", task.ID, nil, store, intent, nil, func(a db.Activity) { events = append(events, a) }, nil, nil)
			if err != nil || calls != 3 || !saved || writes.Facts != 1 {
				t.Fatalf("correction failed: calls=%d saved=%v writes=%+v err=%v", calls, saved, writes, err)
			}
			toolCalls := 0
			for _, event := range events {
				if event.Kind == "tool_use" {
					toolCalls++
					if event.Tool != "record_verification" {
						t.Fatalf("unexpected replay: %s", event.Tool)
					}
				}
			}
			if toolCalls != 2 {
				t.Fatalf("unexpected tool calls: %d", toolCalls)
			}
		})
	}
}

func TestVerificationObservationFailureRemainsBounded(t *testing.T) {
	var guard toolFailureLoop
	for i := 0; i < maxIdenticalToolFailures; i++ {
		id := fmt.Sprint(i)
		guard.start(id, "record_verification", []byte(`{"state":"confirmed","summary":"同格"}`))
		err := guard.result(id, true, `Error: invalid tool input: input: missing required property "observation"`)
		if (i == maxIdenticalToolFailures-1) != errors.Is(err, ErrToolFailureLoop) {
			t.Fatalf("attempt %d escaped protection: %v", i, err)
		}
	}
}

func TestVerificationObservationErrorDoesNotReplaceOtherRepairs(t *testing.T) {
	result := verificationRepairResult(db.VerificationConfirmed, fmt.Errorf("wrapped: %w", db.ErrVerificationRevisionConflict))
	var fields map[string]any
	_ = json.Unmarshal([]byte(result.Flatten()), &fields)
	if fields["error_code"] != nil || fields["missing_fields"] != nil || !strings.Contains(fields["repair"].(string), "revision") {
		t.Fatal("unrelated conflict received observation repair")
	}
}
