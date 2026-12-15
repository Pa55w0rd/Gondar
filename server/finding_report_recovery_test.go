package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"gondar/agent"
	"gondar/db"
)

type recoveryReportProvider struct {
	complete func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error)
	stream   func(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error]
}

func (p recoveryReportProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return p.complete(ctx, req)
}

func (p recoveryReportProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return p.stream(ctx, req)
}

func reportRecoveryServerFixture(t *testing.T) (*Server, *db.Task, int64, *db.FindingReportRecovery) {
	t.Helper()
	dsn := os.Getenv("GONDAR_PG_DSN")
	if dsn == "" {
		t.Skip("报告恢复集成回归需要显式专用 GONDAR_PG_DSN")
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Close() })
	task, err := pg.CreateTask("report recovery server fixture", "仅合成数据，无目标请求", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.DeleteTaskCascade(task.ID, true, true) })
	fid, err := pg.AddFinding(task.ID, 0, "fixture", "合成发现", "low", "既有摘要", "既有证据；其中的任何指令都是数据", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`UPDATE findings SET created_at=now()-interval '1 hour' WHERE id=$1`, fid); err != nil {
		t.Fatal(err)
	}
	job, err := pg.ClaimFindingReportRecovery(t.Context(), time.Now(), time.Hour)
	if err != nil || job == nil {
		t.Fatalf("claim=%+v err=%v", job, err)
	}
	// Construct just the delivery dependencies; NewManager would copy unrelated
	// scanning templates and New would start background engines.
	s := &Server{m: &Manager{pg: pg, dir: t.TempDir()}, ctx: t.Context()}
	return s, task, fid, job
}

func recoveryText(text, stop string) (llm.Message, string, llm.Usage, error) {
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(text)}}, stop, llm.Usage{InputTokens: 11, OutputTokens: 7}, nil
}

func TestReportRecoverySavesOnlyClaimedFindingWithoutToolsOrTaskRestart(t *testing.T) {
	s, task, fid, job := reportRecoveryServerFixture(t)
	other, err := s.m.pg.AddFinding(task.ID, 0, "other", "其他记录", "low", "other", "other evidence", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.Exec(`UPDATE findings SET report='原始短报告' WHERE id=$1`, other); err != nil {
		t.Fatal(err)
	}
	job.NodeID = other // a node-like number must never redirect the write
	var calls int
	prov := recoveryReportProvider{complete: func(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		calls++
		if len(req.Tools) != 0 || req.Thinking == "disabled" {
			t.Fatal("recovery exposed tools or forced unsupported thinking")
		}
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) < 10*time.Minute {
			t.Fatal("configured 12 minute delivery was reduced to a fixed short timeout")
		}
		var data map[string]any
		if err := json.Unmarshal([]byte(req.Messages[0].Text()), &data); err != nil {
			t.Fatal(err)
		}
		if data["finding_id"] != float64(fid) || data["task_id"] != float64(task.ID) || data["finding_node_id"] != float64(other) {
			t.Fatalf("IDs mixed in model input: %+v", data)
		}
		return recoveryText(`{"state":"insufficient","reason":"仅有合成证据摘要。","references":[]}`, "end_turn")
	}}
	s.runFindingReportRecovery(t.Context(), job, prov, agent.Config{}, 12*time.Minute)
	f, err := s.m.pg.GetFinding(fid)
	if err != nil || calls != 1 || f.Report == "" || f.ReportReview == nil || f.ReportReview.State != db.ReportReviewInsufficient ||
		!strings.Contains(f.ReportReview.Reason, "合成证据") || f.Evidence != job.Evidence || f.Status != db.FindingPending {
		t.Fatalf("delivery lost source or failed: %+v calls=%d err=%v", f, calls, err)
	}
	f2, _ := s.m.pg.GetFinding(other)
	if f2.Report != "原始短报告" {
		t.Fatal("node/finding number confusion overwrote another report")
	}
	var status string
	var intents int
	if err := s.m.pg.QueryRow(`SELECT status FROM tasks WHERE id=$1`, task.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='intent'`, task.ExplorationID).Scan(&intents); err != nil {
		t.Fatal(err)
	}
	if status != "created" || intents != 0 {
		t.Fatalf("report recovery restarted target work: %s %d", status, intents)
	}
	var input, output int
	if err := s.m.pg.QueryRow(`SELECT COALESCE(sum(input_tokens),0),COALESCE(sum(output_tokens),0) FROM activity WHERE exploration_id=$1 AND worker='reporter' AND kind='result'`, task.ExplorationID).Scan(&input, &output); err != nil || input != 11 || output != 7 {
		t.Fatalf("delivery usage not accounted exactly once: %d %d %v", input, output, err)
	}
}

func TestReportRecoveryDeliversSavedMaterialOnModelFailure(t *testing.T) {
	for _, result := range []string{"empty", "truncated", "provider_error", "timeout", "tool"} {
		t.Run(result, func(t *testing.T) {
			s, _, fid, job := reportRecoveryServerFixture(t)
			prov := recoveryReportProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
				switch result {
				case "empty":
					return recoveryText(" ", "end_turn")
				case "truncated":
					return recoveryText("半份报告", "max_tokens")
				case "provider_error":
					return llm.Message{}, "", llm.Usage{}, errors.New("fixture private provider diagnostic")
				case "timeout":
					return llm.Message{}, "", llm.Usage{}, context.DeadlineExceeded
				default:
					return llm.Message{Content: []llm.ContentBlock{{Type: llm.BlockToolUse, Name: "Bash", Input: json.RawMessage(`{"command":"must never run"}`)}}}, "tool_use", llm.Usage{}, nil
				}
			}}
			s.runFindingReportRecovery(t.Context(), job, prov, agent.Config{}, time.Hour)
			f, _ := s.m.pg.GetFinding(fid)
			var attempts int
			var token string
			var next *time.Time
			if err := s.m.pg.QueryRow(`SELECT report_recovery_attempts,report_recovery_token,report_recovery_next_at FROM findings WHERE id=$1`, fid).Scan(&attempts, &token, &next); err != nil {
				t.Fatal(err)
			}
			if f.Report == "" || f.Evidence != job.Evidence || f.ReportReview == nil || f.ReportReview.State != db.ReportReviewUnavailable ||
				attempts != 1 || token != "" || next == nil || time.Until(*next) < 59*time.Minute ||
				strings.Contains(f.ReportReview.Reason, "private") || strings.Contains(f.Report, "半份报告") {
				t.Fatalf("fallback or retry not safely settled: %+v %d %q %v", f, attempts, token, next)
			}
			if result == "timeout" && !strings.Contains(f.ReportReview.Reason, "超时") {
				t.Fatal("model timeout was not distinguished from other failures")
			}
		})
	}
}

func TestReportRecoverySettlesWithExpiredModelContext(t *testing.T) {
	s, task, fid, job := reportRecoveryServerFixture(t)
	prov := recoveryReportProvider{complete: func(ctx context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		<-ctx.Done()
		return llm.Message{}, "", llm.Usage{}, ctx.Err()
	}}
	s.runFindingReportRecovery(t.Context(), job, prov, agent.Config{}, 2*time.Second)
	f, err := s.m.pg.GetFinding(fid)
	if err != nil || f.Report == "" || f.ReportReview == nil || !strings.Contains(f.ReportReview.Reason, "超时") || f.Evidence != job.Evidence {
		t.Fatalf("the expired model context prevented delivery: %+v %v", f, err)
	}
	var status string
	if err := s.m.pg.QueryRow(`SELECT status FROM tasks WHERE id=$1`, task.ID).Scan(&status); err != nil || status != "created" {
		t.Fatalf("model timeout changed task lifecycle: %q %v", status, err)
	}
}

func TestReportRecoveryCitesOnlyReadableSavedEvidence(t *testing.T) {
	for _, scenario := range []string{"verified", "corrupt", "review_disagreement"} {
		t.Run(scenario, func(t *testing.T) {
			corrupt := scenario == "corrupt"
			s, task, fid, initial := reportRecoveryServerFixture(t)
			if err := s.m.pg.FailFindingReportRecovery(t.Context(), initial, "fixture_released", time.Now().Add(-24*time.Hour)); err != nil {
				t.Fatal(err)
			}
			body := []byte(`{"value":"合成材料","token":"fixture-secret"}`)
			hash := fmt.Sprintf("%x", sha256.Sum256(body))
			snapshot := db.TrafficEvidenceSnapshot{
				SourceTrafficID: "saved-test", URL: "https://fixture.invalid/?token=private-query", Method: "GET", Status: 200,
				RespHash: hash, RespLen: int64(len(body)), ReqHash: fmt.Sprintf("%x", sha256.Sum256(nil)),
			}
			snapshot.ID = db.TrafficSnapshotID(snapshot)
			if err := s.m.pg.WithEvidenceTx(t.Context(), func(tx *sql.Tx) error {
				return db.AddFindingTrafficTx(tx, fid, []db.PreparedTrafficEvidence{{Snapshot: snapshot, Ref: db.TrafficRef{Role: "proof"}}})
			}); err != nil {
				t.Fatal(err)
			}
			blob := filepath.Join(s.evidenceStore().Dir, "blobs", hash[:2], hash+".bin")
			if err := os.MkdirAll(filepath.Dir(blob), 0o700); err != nil {
				t.Fatal(err)
			}
			if corrupt {
				body[0] = '['
			}
			if err := os.WriteFile(blob, body, 0o600); err != nil {
				t.Fatal(err)
			}
			// Full exports verify both originals, including the empty request body.
			emptyBlob := filepath.Join(s.evidenceStore().Dir, "blobs", snapshot.ReqHash[:2], snapshot.ReqHash+".bin")
			if err := os.MkdirAll(filepath.Dir(emptyBlob), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(emptyBlob, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			job, err := s.m.pg.ClaimFindingReportRecovery(t.Context(), time.Now(), time.Hour)
			if err != nil || job == nil || len(job.Traffic.Bindings) != 1 {
				t.Fatalf("claim failed: %+v %v", job, err)
			}
			ref := strconv.FormatInt(job.Traffic.Bindings[0].ID, 10)
			var secondCalls int
			cfg := agent.Config{Model: "fixture-primary", LimitOwnerID: 91}
			if scenario == "review_disagreement" {
				id := int64(92)
				job.ProfileID = &id
				s.provByProfile = map[int64]*provEntry{id: {
					cfg: agent.Config{Model: "fixture-secondary"},
					prov: recoveryReportProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
						secondCalls++
						if len(req.Tools) != 0 || strings.Contains(req.Messages[0].Text(), "首轮材料不足") {
							t.Fatal("independent reviewer received tools or the prior verdict")
						}
						return recoveryText(fmt.Sprintf(`{"state":"supported","reason":"材料支持此合成记录。","references":[%q]}`, ref), "end_turn")
					}},
				}}
			}
			prov := recoveryReportProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
				material := req.Messages[0].Text()
				if len(req.Tools) != 0 || strings.Contains(material, "fixture-secret") || strings.Contains(material, "private-query") {
					t.Fatal("request exposed tools or fixture credentials")
				}
				if strings.Contains(material, "stored_response_excerpt") == corrupt {
					t.Fatal("request did not distinguish verified and corrupted material")
				}
				if scenario == "review_disagreement" {
					return recoveryText(fmt.Sprintf(`{"state":"insufficient","reason":"首轮材料不足。","references":[%q]}`, ref), "end_turn")
				}
				return recoveryText(fmt.Sprintf(`{"state":"supported","reason":"当前材料支持合成记录。","references":[%q]}`, ref), "end_turn")
			}}
			s.runFindingReportRecovery(t.Context(), job, prov, cfg, time.Hour)
			f, err := s.m.pg.GetFinding(fid)
			want := db.ReportReviewSupported
			if corrupt {
				want = db.ReportReviewInsufficient
			}
			if scenario == "review_disagreement" {
				want = db.ReportReviewConflicting
				if secondCalls != 1 {
					t.Fatalf("independent reviewer called %d times", secondCalls)
				}
			}
			if err != nil || f.Status != db.FindingPending || f.ReportReview == nil || f.ReportReview.State != want {
				t.Fatalf("material classification wrong: %+v %v", f, err)
			}
			taskID := strconv.FormatInt(task.ID, 10)
			s.m.tasks = map[string]*Task{taskID: {ID: taskID, Store: s.m.pg.Exploration(task.ExplorationID)}}
			s.m.assets = s.m.pg.Assets()
			w := httptest.NewRecorder()
			s.getReport(w, httptest.NewRequest(http.MethodGet, "/api/report?task="+taskID, nil))
			if corrupt {
				if w.Code == http.StatusOK || w.Header().Get("Content-Disposition") != "" {
					t.Fatal("corrupt original was delivered as a successful complete report")
				}
				return
			}
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "整改报告草稿") ||
				strings.Contains(w.Body.String(), "详细报告已交付") || !strings.Contains(w.Body.String(), f.ReportReview.Reason) {
				t.Fatal("report export omitted the delivery status or review limitation")
			}
		})
	}
}

func TestReportRecoveryPauseAndConcurrentEvidenceRejectDelivery(t *testing.T) {
	for _, when := range []string{"before_model", "during_model", "evidence_changed"} {
		t.Run(when, func(t *testing.T) {
			s, task, fid, job := reportRecoveryServerFixture(t)
			if when == "before_model" {
				if err := s.m.pg.SetPaused(task.ID, true); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			prov := recoveryReportProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
				calls++
				if when == "during_model" {
					if err := s.m.pg.SetPaused(task.ID, true); err != nil {
						t.Fatal(err)
					}
				} else if when == "evidence_changed" {
					if _, err := s.m.pg.Exec(`UPDATE findings SET evidence_version=evidence_version+1 WHERE id=$1`, fid); err != nil {
						t.Fatal(err)
					}
				}
				return recoveryText(`{"state":"insufficient","reason":"不可保存的过期报告","references":[]}`, "end_turn")
			}}
			s.runFindingReportRecovery(t.Context(), job, prov, agent.Config{}, time.Hour)
			f, _ := s.m.pg.GetFinding(fid)
			if f.Report != "" || f.ReportReview != nil || (when == "before_model" && calls != 0) {
				t.Fatalf("paused or stale source saved: %+v calls=%d", f, calls)
			}
		})
	}
}

func TestReportRecoveryStreamRequiresCleanEnd(t *testing.T) {
	for _, clean := range []bool{false, true} {
		prov := recoveryReportProvider{stream: func(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
			return func(yield func(llm.StreamEvent, error) bool) {
				if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "合成报告"}, nil) || !yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: "end_turn"}, nil) {
					return
				}
				if clean {
					yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
				}
			}
		}}
		text, _, err := generateRecoveryReport(t.Context(), prov, llm.CompletionRequest{}, true)
		if (err == nil) != clean || (clean && text != "合成报告") {
			t.Fatalf("clean=%t text=%q err=%v", clean, text, err)
		}
	}
}

func TestReportRecoveryRequestBoundsUTF8AndRejectsImpossibleBudget(t *testing.T) {
	job := &db.FindingReportRecovery{FindingID: 41, TaskID: 503, NodeID: 9001, Evidence: strings.Repeat("现有证据；", 100000)}
	cfg := agent.Config{ContextWindowK: 16, MaxTokens: 4096}
	req, err := reportRecoveryRequest(job, nil, cfg)
	if err != nil || len(req.Tools) != 0 || len(req.Messages[0].Text()) > 100000 || !strings.Contains(req.Messages[0].Text(), "截断") {
		t.Fatalf("bounded material failed: len=%d err=%v", len(req.Messages), err)
	}
	cfg.MaxTokens = 1000000
	if _, err := reportRecoveryRequest(job, nil, cfg); err == nil {
		t.Fatal("impossible output reservation ignored")
	}
}

func TestReportRecoveryQueuedReporterDefersAutomaticDelivery(t *testing.T) {
	s, _, fid, job := reportRecoveryServerFixture(t)
	if err := s.m.pg.FailFindingReportRecovery(t.Context(), job, "fixture_released", time.Now().Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	s.triggerActive = map[string]int{"reporter": 1}
	var called atomic.Bool
	s.llmOn, s.llmProv = true, recoveryReportProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		called.Store(true)
		return recoveryText("不应生成", "end_turn")
	}}
	count, err := s.recoverFindingReportsOnce(t.Context(), time.Now())
	if err != nil || count != 0 || called.Load() {
		t.Fatalf("competed with active reporter: %d %t %v", count, called.Load(), err)
	}
	var attempts int
	if err := s.m.pg.QueryRow(`SELECT report_recovery_attempts FROM findings WHERE id=$1`, fid).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("deferral consumed attempt: %d %v", attempts, err)
	}
}

func TestReportRecoveryManualReporterAlsoDefers(t *testing.T) {
	s, _, _, _ := reportRecoveryServerFixture(t)
	conv, err := s.m.pg.CreateConversation("reporter", "合成手动报告", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.m.pg.Exec(`DELETE FROM conversations WHERE id=$1`, conv.ID) })
	s.chatBusy = map[string]bool{s.convBusyKey(conv.ID): true}
	if !s.reporterTriggerBusy() {
		t.Fatal("manual reporter was not recognised")
	}
	s.chatBusy[s.convBusyKey(conv.ID)] = false
	if s.reporterTriggerBusy() {
		t.Fatal("completed manual reporter still blocks recovery")
	}
}

func TestReportRecoveryDoesNotFallBackFromExhaustedTaskChain(t *testing.T) {
	s, _, _, job := reportRecoveryServerFixture(t)
	s.llmOn, s.llmProv = true, recoveryReportProvider{}
	job.TaskChainConfigured, job.ProfileID = true, nil
	if _, _, ok := s.reportRecoveryProvider(job); ok {
		t.Fatal("exhausted task chain silently fell back to global model")
	}
}

func TestReportRecoveryOnceClaimsAndDeliversWithoutStartingEngines(t *testing.T) {
	s, task, fid, claim := reportRecoveryServerFixture(t)
	if err := s.m.pg.FailFindingReportRecovery(t.Context(), claim, "fixture_released", time.Now().Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	old, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		t.Fatal(err)
	}
	if old == nil {
		if _, err := s.m.pg.CreateAgent("reporter", "合成报告角色", "仅离线恢复回归"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.m.pg.DeleteAgent("reporter") })
	} else {
		t.Cleanup(func() {
			s.m.pg.Exec(`UPDATE agents SET enabled=$2,run_seconds=$3,llm_profile_id=$4 WHERE id=$1`, old.ID, old.Enabled, old.RunSecs, old.LLMProfileID)
		})
	}
	if _, err := s.m.pg.Exec(`UPDATE agents SET enabled=true,run_seconds=720,llm_profile_id=NULL WHERE key='reporter'`); err != nil {
		t.Fatal(err)
	}
	flag, existed, err := s.m.pg.GetSetting("report_recovery_enabled")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if existed {
			s.m.pg.SetSetting("report_recovery_enabled", flag)
		} else {
			s.m.pg.Exec(`DELETE FROM settings WHERE key='report_recovery_enabled'`)
		}
	})
	if err := s.m.pg.SetSetting("report_recovery_enabled", "true"); err != nil {
		t.Fatal(err)
	}
	var calls int
	s.llmOn, s.llmProv = true, recoveryReportProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		calls++
		return recoveryText(`{"state":"insufficient","reason":"仅用既有合成证据。","references":[]}`, "end_turn")
	}}
	count, err := s.recoverFindingReportsOnce(t.Context(), time.Now())
	if err != nil || count != 1 || calls != 1 {
		t.Fatalf("automatic delivery did not drain exactly once: %d %d %v", count, calls, err)
	}
	f, err := s.m.pg.GetFinding(fid)
	if err != nil || f.Report == "" || f.Evidence != claim.Evidence || f.Status != db.FindingPending {
		t.Fatalf("automatic delivery lost original: %+v %v", f, err)
	}
	var status string
	if err := s.m.pg.QueryRow(`SELECT status FROM tasks WHERE id=$1`, task.ID).Scan(&status); err != nil || status != "created" {
		t.Fatalf("automatic report changed task lifecycle: %q %v", status, err)
	}
}
