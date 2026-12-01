package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"gondar/db"
	"gondar/llmerrors"
	"gondar/llmpool"
)

func TestTaskHTTPRulesNeverAddOuterRetriesOrReplayOutput(t *testing.T) {
	for _, streaming := range []bool{true, false} {
		for _, action := range []llmerrors.Action{llmerrors.RetrySame, llmerrors.Failover, llmerrors.Reject} {
			for _, emitted := range []bool{false, true} {
				if !streaming && emitted {
					continue
				}
				head := &scriptedLLMProvider{err: &llm.HTTPError{StatusCode: 503}}
				if emitted {
					head.events = []llm.StreamEvent{{Type: llm.SETextDelta, Text: "once"}}
				}
				backup := &scriptedLLMProvider{events: []llm.StreamEvent{{Type: llm.SETextDelta, Text: "backup"}}}
				exhausted, fallbacks := 0, 0
				hooks := taskLLMStreamHooks{
					current: func() (taskLLMSelection, error) {
						return taskLLMSelection{profileID: 1, provider: head, errorRules: llmerrors.Rules{{Status: 503, Action: action}}}, nil
					},
					exhaust: func(taskLLMSelection, error) (db.TaskLLMTransition, error) {
						exhausted++
						return db.TaskLLMTransition{}, nil
					},
					fallback: func(_ taskLLMSelection, tried map[int64]bool) (taskLLMSelection, bool, error) {
						fallbacks++
						if !tried[1] {
							t.Error("head missing from attempted set")
						}
						return taskLLMSelection{profileID: 2, provider: backup}, true, nil
					},
				}
				var err error
				if streaming {
					_, err = collectTaskLLMStream(streamTaskLLM(t.Context(), "1", llm.CompletionRequest{}, hooks))
				} else {
					_, _, _, err = completeTaskLLM(t.Context(), "1", llm.CompletionRequest{}, hooks)
				}
				wantFallback := action != llmerrors.Reject && !emitted
				if head.calls != 1 || exhausted != 0 {
					t.Fatalf("HTTP budget multiplied or quota polluted: head=%d exhausted=%d", head.calls, exhausted)
				}
				if wantFallback {
					if err != nil || fallbacks != 1 || backup.calls != 1 {
						t.Fatalf("fallback=%d backup=%d err=%v", fallbacks, backup.calls, err)
					}
				} else if err == nil || fallbacks != 0 || backup.calls != 0 || !isTaskLLMRuntimeError(err) {
					t.Fatalf("terminal boundary lost: fallback=%d backup=%d err=%v", fallbacks, backup.calls, err)
				}
				if action == llmerrors.Reject && !errors.Is(err, llmerrors.ErrRejected) {
					t.Fatal("reject lost terminal classification")
				}
			}
		}
	}
}

func TestTaskServerCooldownUsesOnlyAllowedHealthyFallbacks(t *testing.T) {
	var headCalls, backupCalls atomic.Int32
	head := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headCalls.Add(1)
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(503)
	}))
	defer head.Close()
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupCalls.Add(1)
		if r.Header.Get("Authorization") != "Bearer fixture-4" {
			t.Errorf("used excluded, quota-exhausted or cooling profile: %s", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"backup"},"finish_reason":"stop"}]}`)
	}))
	defer backup.Close()
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	s := newAdmissionTestServer(m, nil)
	s.provByProfile = map[int64]*provEntry{}
	s.llmHealth = llmpool.NewRegistry(nil, nil)
	s.llmHealth.SetPolicy(-1, 0) // disabling the default breaker cannot disable server throttling
	ids := []int64{}
	for i := range 5 {
		url := backup.URL
		if i == 0 {
			url = head.URL
		}
		p := &db.LLMProfile{Name: fmt.Sprintf("task-server-cool-%d", i), Format: "openai", Model: "fixture", BaseURL: url, APIKey: fmt.Sprintf("fixture-%d", i), PoolExclude: i == 1, Retry: db.RetryOverride{ErrorRules: llmerrors.Rules{}}}
		if i == 0 {
			p.Retry.ErrorRules = llmerrors.Rules{{Status: 503, Action: llmerrors.Failover}}
		}
		id, err := m.pg.SaveProfile(p)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	task, err := m.pg.CreateTaskWithOptions("server cooldown fixture", "synthetic HTTP only", db.TaskCreateOptions{LLMProfileIDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID)
		for _, id := range ids {
			m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id)
		}
	})
	before, _ := m.pg.GetTask(task.ID)
	if _, err := m.pg.MarkTaskLLMProfileQuotaExhaustedAtRevision(task.ID, ids[2], before.LLMChainRevision, "synthetic quota fixture"); err != nil {
		t.Fatal(err)
	}
	s.llmHealth.Restore(ids[3], llmpool.State{OpenUntil: time.Now().Add(time.Hour)})
	chainBefore, _ := m.pg.TaskLLMProfiles(task.ID)
	runtime := &taskLLMRuntime{s: s, taskID: strconv.FormatInt(task.ID, 10)}
	for range 2 {
		if _, _, _, err := runtime.Complete(t.Context(), llm.CompletionRequest{}); err != nil {
			t.Fatal(err)
		}
	}
	after, _ := m.pg.GetTask(task.ID)
	chainAfter, _ := m.pg.TaskLLMProfiles(task.ID)
	if headCalls.Load() != 1 || backupCalls.Load() != 2 {
		t.Fatalf("server cooldown was probed again: %d/%d", headCalls.Load(), backupCalls.Load())
	}
	if after.LLMChainRevision != before.LLMChainRevision || *after.ActiveLLMProfileID != ids[0] || !reflect.DeepEqual(chainBefore, chainAfter) {
		t.Fatal("temporary HTTP routing changed persisted quota/cursor state")
	}
}

func TestHTTPRuleConfigInheritanceAndWholeRequestValidation(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	s := newAdmissionTestServer(m, nil)
	before, had, _ := m.pg.GetSetting("llm_retry_policy")
	t.Cleanup(func() {
		if had {
			m.pg.SetSetting("llm_retry_policy", before)
		} else {
			m.pg.Exec(`DELETE FROM settings WHERE key='llm_retry_policy'`)
		}
	})
	global := db.LLMRetryPolicy{ErrorRules: llmerrors.Rules{{Status: 503, Action: llmerrors.Reject}}}
	if err := m.pg.SetLLMRetryPolicy(global); err != nil {
		t.Fatal(err)
	}
	id, err := m.pg.SaveProfile(&db.LLMProfile{Name: "http-rule-api", Format: "openai", Model: "fixture", APIKey: "fixture-stored-key"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id) })
	cfg, ok := s.loadProfileConfig(id)
	if !ok || !reflect.DeepEqual(cfg.ErrorRules, global.ErrorRules) {
		t.Fatal("profile did not inherit global HTTP rules")
	}
	for _, tc := range []struct {
		rules string
		code  int
		want  llmerrors.Rules
	}{
		{`[]`, 200, llmerrors.Rules{}}, {`[{"status":429,"action":"failover"}]`, 200, llmerrors.Rules{{Status: 429, Action: llmerrors.Failover}}},
		{`[{"status":401,"action":"retry_same"}]`, 400, llmerrors.Rules{{Status: 429, Action: llmerrors.Failover}}},
		{`null`, 200, nil},
	} {
		body := fmt.Sprintf(`{"id":%d,"name":"http-rule-api","format":"openai","model":"fixture","retry":{"error_rules":%s}}`, id, tc.rules)
		w := httptest.NewRecorder()
		s.pgSaveProfile(w, httptest.NewRequest("POST", "/api/llm/profiles", strings.NewReader(body)))
		if w.Code != tc.code {
			t.Fatalf("status=%d: %s", w.Code, w.Body.String())
		}
		got, err := m.pg.ProfileByID(id)
		if err != nil || !reflect.DeepEqual(got.Retry.ErrorRules, tc.want) || got.APIKey != "fixture-stored-key" {
			t.Fatalf("stored=%+v err=%v", got, err)
		}
	}
	// A rejected whole policy cannot partially change a valid connect knob.
	w := httptest.NewRecorder()
	s.pgSaveLLMRetryPolicy(w, httptest.NewRequest("POST", "/api/llm/retry-policy", strings.NewReader(`{"connect":{"attempts":9},"error_rules":[{"status":403,"action":"retry_same"}]}`)))
	if w.Code != 400 || !reflect.DeepEqual(m.pg.LLMRetryPolicy(), global) {
		t.Fatalf("invalid policy partially saved: %d %s", w.Code, w.Body.String())
	}
}

func TestTaskHTTP503FallbackLeavesQuotaCursorUntouched(t *testing.T) {
	for _, streaming := range []bool{true, false} {
		t.Run(strconv.FormatBool(streaming), func(t *testing.T) {
			var headCalls, backupCalls atomic.Int32
			head := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				headCalls.Add(1)
				w.WriteHeader(503)
				_, _ = io.WriteString(w, "temporary fixture outage")
			}))
			defer head.Close()
			backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				backupCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"backup"},"finish_reason":"stop"}]}`)
			}))
			defer backup.Close()
			m, err := NewManager(t.TempDir(), "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { m.Close() })
			s := newAdmissionTestServer(m, nil)
			s.provByProfile = map[int64]*provEntry{}
			s.llmHealth = llmpool.NewRegistry(nil, nil)
			ids := []int64{}
			for i, url := range []string{head.URL, backup.URL} {
				p := &db.LLMProfile{Name: fmt.Sprintf("http-call-%v-%d", streaming, i), Format: "openai", Model: "fixture", BaseURL: url, APIKey: "fixture-only", Streaming: streaming, Retry: db.RetryOverride{Connect: db.RetryRule{Attempts: 1, IntervalMS: 1}}}
				if i == 0 {
					p.Retry.ErrorRules = llmerrors.Rules{{Status: 503, Action: llmerrors.RetrySame}}
				} else {
					p.Retry.ErrorRules = llmerrors.Rules{}
				}
				id, err := m.pg.SaveProfile(p)
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, id)
			}
			task, err := m.pg.CreateTaskWithOptions("HTTP fixture", "local synthetic responses only", db.TaskCreateOptions{LLMProfileIDs: ids})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID)
				for _, id := range ids {
					m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id)
				}
			})
			before, _ := m.pg.GetTask(task.ID)
			runtime := &taskLLMRuntime{s: s, taskID: strconv.FormatInt(task.ID, 10)}
			if streaming {
				_, err = collectTaskLLMStream(runtime.Stream(context.Background(), llm.CompletionRequest{}))
			} else {
				_, _, _, err = runtime.Complete(context.Background(), llm.CompletionRequest{})
			}
			if err != nil || headCalls.Load() != 2 || backupCalls.Load() != 1 {
				t.Fatalf("calls=%d/%d err=%v", headCalls.Load(), backupCalls.Load(), err)
			}
			after, _ := m.pg.GetTask(task.ID)
			chain, _ := m.pg.TaskLLMProfiles(task.ID)
			if after.LLMChainRevision != before.LLMChainRevision || after.ActiveLLMProfileID == nil || *after.ActiveLLMProfileID != ids[0] {
				t.Fatal("503 changed persisted task cursor")
			}
			for _, entry := range chain {
				if entry.Status != "ready" || entry.ExhaustedAt != nil || entry.LastError != "" {
					t.Fatalf("503 polluted quota entry: %+v", entry)
				}
			}
		})
	}
}
