package server

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"gondar/agent"
	"gondar/db"
)

func TestPlannerRoundRestartKeepsRemainingBudgetAndClock(t *testing.T) {
	dir := t.TempDir()
	m, err := NewManager(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	task, err := m.CreateTaskWithOptions("restart remaining budget", "synthetic only", db.TaskCreateOptions{TimeoutSeconds: 600, MaxRounds: roundLimitPtr(3)})
	if err != nil {
		t.Fatal(err)
	}
	id, _ := strconv.ParseInt(task.ID, 10, 64)
	defer m.pg.DeleteTask(id)
	if _, err := m.StampTaskFirstRun(task.ID); err != nil {
		t.Fatal(err)
	}
	clock := task.lifecycleSnapshot()
	e := NewEngine(m)
	if round, err := e.reservePlannerRound(t.Context(), task); err != nil || round != 1 {
		t.Fatalf("first reserve=%d %v", round, err)
	}
	// No successful progress write: this round was interrupted by process loss.
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewManager(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer reloaded.Close()
	defer reloaded.pg.DeleteTask(id)
	defer reloaded.pg.DeleteTaskProgress(task.ID)
	reloaded.LoadExisting()
	current, ok := reloaded.Task(task.ID)
	if !ok {
		t.Fatal("task missing after restart")
	}
	state := current.lifecycleSnapshot()
	if state.FirstRunAt != clock.FirstRunAt || state.DeadlineAt != clock.DeadlineAt || state.MaxRounds == nil || *state.MaxRounds != 3 {
		t.Fatalf("restart reset run configuration/clock: %+v", state)
	}
	restartedEngine := NewEngine(reloaded)
	for _, want := range []int{2, 3} {
		if got, err := restartedEngine.reservePlannerRound(t.Context(), current); err != nil || got != want {
			t.Fatalf("restart grant=%d want=%d err=%v", got, want, err)
		}
	}
	if _, err := restartedEngine.reservePlannerRound(t.Context(), current); !errors.Is(err, db.ErrPlannerRoundLimit) {
		t.Fatalf("restart granted extra round: %v", err)
	}
	p, _ := reloaded.pg.GetTaskProgress(task.ID)
	if p.RoundNo != 0 || p.StartedRoundNo != 3 {
		t.Fatalf("interrupted round refunded or recorded as completed: %+v", p)
	}
}

func TestPlannerRoundRestartExhaustedBudgetNeverCallsModel(t *testing.T) {
	dir := t.TempDir()
	m, err := NewManager(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	task, err := m.CreateTaskWithOptions("exhausted restart", "synthetic only", db.TaskCreateOptions{CompletionMode: db.CompletionContinuous, MaxRounds: roundLimitPtr(2)})
	if err != nil {
		t.Fatal(err)
	}
	id, _ := strconv.ParseInt(task.ID, 10, 64)
	defer m.pg.DeleteTask(id)
	goal, _ := task.Store.AddGoal(map[string]any{"text": "prior delivery"}, "fixture")
	fact, err := task.Store.AddNode(db.KindFact, map[string]any{"summary": "prior confirmed evidence"}, 0, "confirmed", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	g, _ := task.Store.GetNode(goal)
	if err := task.Store.ProveGoal(goal, fact, g.Payload, "prior proof"); err != nil {
		t.Fatal(err)
	}
	e := NewEngine(m)
	if _, err := e.reservePlannerRound(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	e.emitActivity(task, db.Activity{Worker: "planner", Kind: "round", Summary: "保留的历史规划记录"})
	e.recordAndEvaluateAutoFinish(task, 1, nil)
	if _, err := e.reservePlannerRound(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	// Round2 was charged, but neither its completion nor pending settle was saved.
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewManager(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer reloaded.Close()
	defer reloaded.pg.DeleteTask(id)
	defer reloaded.pg.DeleteTaskProgress(task.ID)
	reloaded.LoadExisting()
	current, ok := reloaded.Task(task.ID)
	if !ok {
		t.Fatal("missing reloaded task")
	}
	var calls atomic.Int32
	provider := retestProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		calls.Add(1)
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("synthetic only")}}, "end_turn", llm.Usage{}, nil
	}}
	planner := agent.NewPlanner(provider, "fixture", dir, nil, 10000, 0)
	planner.SetNonStreaming(func() bool { return true })
	restartedEngine := NewEngine(reloaded)
	restartedEngine.debounce = time.Millisecond
	restartedEngine.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) { return planner, nil })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); restartedEngine.plannerLoop(ctx, current) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("planner loop failed to stop")
		}
	}()
	current.Notify()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for !current.lifecycleSnapshot().Paused && calls.Load() == 0 {
		select {
		case <-deadline.C:
			t.Fatal("exhausted restart did not apply its round boundary")
		case <-poll.C:
		}
	}
	if calls.Load() != 0 {
		t.Fatal("exhausted restart made a free model call")
	}
	p, err := reloaded.pg.GetTaskProgress(task.ID)
	if err != nil || p.RoundNo != 1 || p.StartedRoundNo != 2 {
		t.Fatalf("restart changed consumed/completed counters: %+v %v", p, err)
	}
	proven, _ := current.Store.GetNode(goal)
	retained, _ := current.Store.GetNode(fact)
	if proven == nil || proven.State != "met" || retained == nil || db.IsTerminal(current.lifecycleSnapshot().Status) {
		t.Fatal("budget protection rewrote prior evidence or marked failure")
	}
	var history int
	if err := reloaded.pg.QueryRow(`SELECT count(*) FROM activity WHERE exploration_id=$1 AND summary='保留的历史规划记录'`, current.ExpID).Scan(&history); err != nil || history != 1 {
		t.Fatalf("restart erased history: %d %v", history, err)
	}
}

func TestPlannerRoundUnlimitedBypassesFiniteReservationAndFailedReserveKeepsGraph(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	task, err := m.CreateTaskWithOptions("reservation boundaries", "synthetic only", db.TaskCreateOptions{MaxRounds: roundLimitPtr(1)})
	if err != nil {
		t.Fatal(err)
	}
	id, _ := strconv.ParseInt(task.ID, 10, 64)
	defer m.pg.DeleteTask(id)
	defer m.pg.DeleteTaskProgress(task.ID)
	fact, err := task.Store.AddNode(db.KindFact, map[string]any{"summary": "retained on reservation failure"}, 0, "confirmed", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	e := NewEngine(m)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := e.reservePlannerRound(ctx, task); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled reservation=%v", err)
	}
	if p, _ := m.pg.GetTaskProgress(task.ID); p != nil {
		t.Fatalf("failed reservation consumed budget: %+v", p)
	}
	retained, _ := task.Store.GetNode(fact)
	if retained == nil || task.lifecycleSnapshot().Status == "failed" {
		t.Fatal("failed reservation changed results")
	}
	task.updateLifecycle(func(state *taskLifecycleState) { state.MaxRounds = roundLimitPtr(0) })
	for want := 1; want <= 4; want++ {
		if got, err := e.reservePlannerRound(t.Context(), task); err != nil || got != want {
			t.Fatalf("unlimited round=%d want=%d err=%v", got, want, err)
		}
	}
	if reason, _ := task.peekSettle(); reason != "" {
		t.Fatal("zero limit installed a finite budget stop")
	}
}
