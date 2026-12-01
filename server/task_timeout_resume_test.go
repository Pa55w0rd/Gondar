package server

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gondar/db"
)

func timeoutResumeRequest(s *Server, id, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/tasks/"+id+"/resume-timeout", strings.NewReader(body))
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	s.resumeTimeoutTask(w, r)
	return w
}

func TestTimeoutResumeAtomicBudgetAndDuplicatePreservesEvidence(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	task, err := m.CreateTaskWithOptions("timeout continuation fixture", "synthetic only", db.TaskCreateOptions{TimeoutSeconds: 120, MaxRounds: roundLimitPtr(80)})
	if err != nil {
		t.Fatal(err)
	}
	id, _ := strconv.ParseInt(task.ID, 10, 64)
	defer m.pg.DeleteTask(id)
	if _, err := m.StampTaskFirstRun(task.ID); err != nil {
		t.Fatal(err)
	}
	goal, _ := task.Store.AddGoal(map[string]any{"text": "previous delivery"}, "fixture")
	fact, err := task.Store.AddNode(db.KindFact, map[string]any{"summary": "retained evidence"}, 0, "confirmed", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	g, _ := task.Store.GetNode(goal)
	if err := task.Store.ProveGoal(goal, fact, g.Payload, "retained proof"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.pg.RecordTaskProgress(task.ID, 93, 1, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := m.SetTaskStatus(task.ID, "timeout"); err != nil {
		t.Fatal(err)
	}
	defer restoreConcurrencySetting(t, m)()
	if err := m.SetConcurrency(true, 1); err != nil {
		t.Fatal(err)
	}
	// Unavailable fake agents force FIFO admission without making model calls.
	available := false
	s := newAdmissionTestServer(m, func(*Task) bool { return available })
	s.engine.plannerRound.Store(task.ID, int64(93))
	s.engine.deadline.Store(task.ID, int64(1))
	s.engine.stamped.Store(task.ID, true)
	responses := make(chan *httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			responses <- timeoutResumeRequest(s, task.ID, `{"timeout_seconds":600,"max_rounds":3}`)
		}()
	}
	wg.Wait()
	close(responses)
	ok, conflict := 0, 0
	for response := range responses {
		switch response.Code {
		case 200:
			ok++
		case 409:
			conflict++
		default:
			t.Fatalf("resume=%d %s", response.Code, response.Body.String())
		}
	}
	if ok != 1 || conflict != 1 {
		t.Fatalf("accepted=%d conflicts=%d", ok, conflict)
	}
	stored, err := m.pg.GetTask(id)
	if err != nil || stored.Status != "running" || !stored.Queued || stored.Paused || stored.CompletedAt != nil || stored.FirstRunAt != nil || stored.DeadlineAt != nil || stored.TimeoutSeconds != 600 || stored.MaxRounds == nil || *stored.MaxRounds != 3 {
		t.Fatalf("atomic budget/state not committed: %+v %v", stored, err)
	}
	progress, err := m.pg.GetTaskProgress(task.ID)
	if err != nil || progress.RoundNo != 0 || progress.IdleRounds != 0 {
		t.Fatalf("old run progress reused: %+v %v", progress, err)
	}
	if round := s.engine.nextPlannerRound(task.ID); round != 1 {
		t.Fatalf("new budget started at %d", round)
	}
	if _, _, stop := evaluateAutoFinish(1, 0, true, 0, taskAutoFinishConfig(autoFinishConfig{Enabled: true, MaxRounds: 80}, stored.MaxRounds)); stop {
		t.Fatal("new run immediately exhausted old round budget")
	}
	proven, _ := task.Store.GetNode(goal)
	retained, _ := task.Store.GetNode(fact)
	if proven == nil || proven.State != "met" || retained == nil || !strings.Contains(string(proven.Payload), "proof_evidence_id") {
		t.Fatal("continuation lost graph/evidence/proof")
	}
	var resumes, budgetResets int
	if err := m.pg.QueryRow(`SELECT count(*) FILTER(WHERE metadata ? 'timeout_resume'),count(*) FILTER(WHERE metadata->'planner_outcome'->>'code'='human_resume') FROM activity WHERE exploration_id=$1`, task.ExpID).Scan(&resumes, &budgetResets); err != nil || resumes != 1 || budgetResets != 1 {
		t.Fatalf("duplicate success activity resumes=%d resets=%d err=%v", resumes, budgetResets, err)
	}
	var previousRounds int
	if err := m.pg.QueryRow(`SELECT (metadata->'planner_outcome'->>'previous_run_rounds')::integer FROM activity WHERE exploration_id=$1 AND metadata->'planner_outcome'->>'code'='human_resume'`, task.ExpID).Scan(&previousRounds); err != nil || previousRounds != 93 {
		t.Fatalf("old round history lost: %d %v", previousRounds, err)
	}
	if response := timeoutResumeRequest(s, task.ID, `{"timeout_seconds":1,"max_rounds":1}`); response.Code != 409 {
		t.Fatalf("duplicate changed budget: %d", response.Code)
	}
	stored, _ = m.pg.GetTask(id)
	if stored.TimeoutSeconds != 600 || *stored.MaxRounds != 3 {
		t.Fatal("duplicate mutated accepted limits")
	}
	available = true
	s.reconcileConcurrency()
	beforeStamp := time.Now().Unix()
	deadline, err := m.StampTaskFirstRun(task.ID)
	stored, _ = m.pg.GetTask(id)
	if err != nil || stored.Queued || stored.FirstRunAt == nil || stored.DeadlineAt == nil || stored.FirstRunAt.Unix() < beforeStamp || deadline-stored.FirstRunAt.Unix() != 600 {
		t.Fatalf("promoted run did not receive the accepted budget: %+v deadline=%d err=%v", stored, deadline, err)
	}
}

func TestTimeoutResumeRejectsManualPauseAndStaleDatabaseState(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	task, err := m.CreateTaskWithOptions("paused timeout fixture", "synthetic only", db.TaskCreateOptions{TimeoutSeconds: 120, MaxRounds: roundLimitPtr(8)})
	if err != nil {
		t.Fatal(err)
	}
	id, _ := strconv.ParseInt(task.ID, 10, 64)
	defer m.pg.DeleteTask(id)
	m.StampTaskFirstRun(task.ID)
	m.SetTaskStatus(task.ID, "timeout")
	// Intentionally stale memory: the row lock must recheck the user's pause.
	if err := m.pg.SetPaused(id, true); err != nil {
		t.Fatal(err)
	}
	s := newAdmissionTestServer(m, func(*Task) bool { return false })
	response := timeoutResumeRequest(s, task.ID, `{"timeout_seconds":0,"max_rounds":null}`)
	if response.Code != 409 {
		t.Fatalf("manual pause overridden: %d %s", response.Code, response.Body.String())
	}
	stored, _ := m.pg.GetTask(id)
	if stored.Status != "timeout" || !stored.Paused || stored.TimeoutSeconds != 120 || stored.MaxRounds == nil || *stored.MaxRounds != 8 || stored.FirstRunAt == nil || stored.DeadlineAt == nil {
		t.Fatalf("rejected resume mutated state: %+v", stored)
	}
	var successes int
	if err := m.pg.QueryRow(`SELECT count(*) FROM activity WHERE exploration_id=$1 AND (metadata ? 'timeout_resume' OR metadata->'planner_outcome'->>'code'='human_resume')`, task.ExpID).Scan(&successes); err != nil || successes != 0 {
		t.Fatalf("rejected request reported success: %d %v", successes, err)
	}
}

func TestTimeoutResumeValidationAndDrainingConflictKeepBudget(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	task, err := m.CreateTask("timeout validation", "synthetic only", nil, 120, 0)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := strconv.ParseInt(task.ID, 10, 64)
	defer m.pg.DeleteTask(id)
	s := newAdmissionTestServer(m, func(*Task) bool { return false })
	if response := timeoutResumeRequest(s, task.ID, `{}`); response.Code != 409 {
		t.Fatalf("live task accepted: %d", response.Code)
	}
	m.SetTaskStatus(task.ID, "timeout")
	for _, body := range []string{`{"timeout_seconds":-1}`, `{"timeout_seconds":2147483648}`, `{"max_rounds":501}`, `{"max_rounds":1.5}`, `{"max_rounds":"1"}`} {
		if response := timeoutResumeRequest(s, task.ID, body); response.Code != 400 {
			t.Fatalf("invalid %s: %d", body, response.Code)
		}
	}
	if !s.engine.beginTaskOperation(task.ID) {
		t.Fatal("cannot simulate old execution")
	}
	response := timeoutResumeRequest(s, task.ID, `{"timeout_seconds":1}`)
	s.engine.decInflight(task.ID)
	if response.Code != 409 {
		t.Fatalf("draining old execution accepted: %d", response.Code)
	}
	stored, _ := m.pg.GetTask(id)
	if stored.TimeoutSeconds != 120 || stored.Status != "timeout" {
		t.Fatal("conflict altered run")
	}
	// An empty request keeps the prior settings while explicitly granting a run.
	if response := timeoutResumeRequest(s, task.ID, ``); response.Code != 200 {
		t.Fatalf("empty resume: %d %s", response.Code, response.Body.String())
	}
}

func TestExecutionAPIMaxRoundsNullRestoresInheritance(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	task, err := m.CreateTask("execution round patch", "synthetic only", nil, 120, 0)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := strconv.ParseInt(task.ID, 10, 64)
	defer m.pg.DeleteTask(id)
	m.SetTaskStatus(task.ID, "timeout")
	s := newAdmissionTestServer(m, nil)
	for _, raw := range []string{"0", "5", "null"} {
		req := httptest.NewRequest("PATCH", "/api/tasks/"+task.ID+"/execution", strings.NewReader(fmt.Sprintf(`{"max_rounds":%s}`, raw)))
		req.SetPathValue("id", task.ID)
		w := httptest.NewRecorder()
		s.updateTaskExecution(w, req)
		if w.Code != 200 {
			t.Fatalf("round patch %s: %d %s", raw, w.Code, w.Body.String())
		}
		if s.engine.Started(task.ID) {
			t.Fatal("saving configuration started task")
		}
	}
	raw, err := json.Marshal(taskDTO(task, "timeout"))
	if err != nil || task.lifecycleSnapshot().MaxRounds != nil || !strings.Contains(string(raw), `"max_rounds":null`) {
		t.Fatal("null inheritance lost in DTO")
	}
}

func TestTimeoutResumeCASFailureKeepsConfiguredAndConsumedBudget(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	task, err := m.CreateTaskWithOptions("timeout CAS fixture", "synthetic only", db.TaskCreateOptions{TimeoutSeconds: 120, MaxRounds: roundLimitPtr(8)})
	if err != nil {
		t.Fatal(err)
	}
	id, _ := strconv.ParseInt(task.ID, 10, 64)
	defer m.pg.DeleteTask(id)
	m.StampTaskFirstRun(task.ID)
	m.SetTaskStatus(task.ID, "timeout")
	if _, err := m.pg.RecordTaskProgress(task.ID, 9, 1, 0, 0); err != nil {
		t.Fatal(err)
	}
	err = m.applyTaskAdmission(task.ID, "done", "running", true, "resume", false, false, taskAdmissionPatch{TimeoutOnly: true, Execution: db.TaskExecutionPatch{TimeoutSeconds: roundLimitPtr(600), MaxRoundsSet: true, MaxRounds: roundLimitPtr(3)}})
	if err == nil {
		t.Fatal("stale expected status admitted")
	}
	stored, _ := m.pg.GetTask(id)
	progress, _ := m.pg.GetTaskProgress(task.ID)
	if stored.Status != "timeout" || stored.Queued || stored.TimeoutSeconds != 120 || stored.MaxRounds == nil || *stored.MaxRounds != 8 || stored.FirstRunAt == nil || stored.DeadlineAt == nil || progress.RoundNo != 9 {
		t.Fatalf("failed CAS reset budget: %+v %+v", stored, progress)
	}
}

func TestCreateTaskAPIMaxRoundsTriState(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s := newAdmissionTestServer(m, func(*Task) bool { return false })
	defer restoreConcurrencySetting(t, m)()
	if err := m.SetConcurrency(true, 1); err != nil {
		t.Fatal(err)
	}
	for _, limit := range []string{"null", "0", "7", "-1", "501"} {
		req := httptest.NewRequest("POST", "/api/tasks", strings.NewReader(fmt.Sprintf(`{"description":"round create fixture","goal":"synthetic only","max_rounds":%s}`, limit)))
		w := httptest.NewRecorder()
		s.createTask(w, req)
		if limit == "-1" || limit == "501" {
			if w.Code != 400 {
				t.Fatalf("invalid create %s: %d", limit, w.Code)
			}
			continue
		}
		if w.Code != 201 {
			t.Fatalf("create %s: %d %s", limit, w.Code, w.Body.String())
		}
		var response TaskDTO
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		id, _ := strconv.ParseInt(response.ID, 10, 64)
		defer m.pg.DeleteTask(id)
		if (limit == "null" && response.MaxRounds != nil) || (limit != "null" && (response.MaxRounds == nil || strconv.Itoa(*response.MaxRounds) != limit)) {
			t.Fatalf("create lost budget %s: %+v", limit, response)
		}
	}
}

func TestTimeoutResumeResetsReservedBudgetOnlyAfterAdmissionAndKeepsHistory(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	task, err := m.CreateTaskWithOptions("reserved timeout budget", "synthetic only", db.TaskCreateOptions{MaxRounds: roundLimitPtr(3), TimeoutSeconds: 120})
	if err != nil {
		t.Fatal(err)
	}
	id, _ := strconv.ParseInt(task.ID, 10, 64)
	defer m.pg.DeleteTask(id)
	defer m.pg.DeleteTaskProgress(task.ID)
	e := NewEngine(m)
	for i := 0; i < 2; i++ {
		if _, err := e.reservePlannerRound(t.Context(), task); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.pg.RecordTaskProgress(task.ID, 1, 1, 0, 0); err != nil {
		t.Fatal(err)
	}
	e.emitActivity(task, db.Activity{Worker: "planner", Kind: "round", Summary: "超时前已开始的历史规划"})
	if err := m.SetTaskStatus(task.ID, "timeout"); err != nil {
		t.Fatal(err)
	}
	s := newAdmissionTestServer(m, func(*Task) bool { return false })
	defer restoreConcurrencySetting(t, m)()
	if err := m.SetConcurrency(true, 1); err != nil {
		t.Fatal(err)
	}
	response := timeoutResumeRequest(s, task.ID, `{"max_rounds":-1}`)
	if response.Code != 400 {
		t.Fatalf("invalid resume=%d", response.Code)
	}
	p, _ := m.pg.GetTaskProgress(task.ID)
	if p.StartedRoundNo != 2 || p.RoundNo != 1 {
		t.Fatal("rejected request reset the used budget")
	}
	response = timeoutResumeRequest(s, task.ID, `{}`)
	if response.Code != 200 {
		t.Fatalf("resume=%d %s", response.Code, response.Body.String())
	}
	p, _ = m.pg.GetTaskProgress(task.ID)
	if p.StartedRoundNo != 0 || p.RoundNo != 0 {
		t.Fatalf("admitted timeout did not reset both counters: %+v", p)
	}
	var history, previous int
	if err := m.pg.QueryRow(`SELECT count(*) FROM activity WHERE exploration_id=$1 AND summary='超时前已开始的历史规划'`, task.ExpID).Scan(&history); err != nil || history != 1 {
		t.Fatalf("history=%d %v", history, err)
	}
	if err := m.pg.QueryRow(`SELECT (metadata->'planner_outcome'->>'previous_run_rounds')::integer FROM activity WHERE exploration_id=$1 AND metadata->'planner_outcome'->>'code'='human_resume'`, task.ExpID).Scan(&previous); err != nil || previous != 2 {
		t.Fatalf("reserved history=%d %v", previous, err)
	}
	// Queue promotion is part of this run; it must not create another cycle.
	if err := m.ApplyTaskAdmission(task.ID, "running", "running", false, "resume", true); err != nil {
		t.Fatal(err)
	}
	s.engine.Resume(task)
	if round, err := s.engine.reservePlannerRound(t.Context(), task); err != nil || round != 1 {
		t.Fatalf("human fresh run starts at %d: %v", round, err)
	}
	if response := timeoutResumeRequest(s, task.ID, `{}`); response.Code != 409 {
		t.Fatalf("duplicate accepted=%d", response.Code)
	}
	p, _ = m.pg.GetTaskProgress(task.ID)
	if p.StartedRoundNo != 1 {
		t.Fatal("duplicate request reset current reservation")
	}
}
