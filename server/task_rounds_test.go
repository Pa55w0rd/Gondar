package server

import (
	"strconv"
	"testing"

	"gondar/db"
)

func TestTaskRoundOverridePreservesOtherProtections(t *testing.T) {
	base := autoFinishConfig{Enabled: true, MaxRounds: 80, MinRounds: 5, IdleRounds: 3, CoveragePct: 90}
	for _, tc := range []struct {
		name    string
		enabled bool
		limit   *int
		round   int64
		active  bool
		idle    int
		want    string
	}{
		{"inherited", true, nil, 80, true, 0, "auto_rounds"},
		{"unlimited_rounds", true, roundLimitPtr(0), 900, true, 0, ""},
		{"unlimited_keeps_idle", true, roundLimitPtr(0), 9, false, 3, "auto_coverage"},
		{"explicit", true, roundLimitPtr(2), 2, true, 0, "auto_rounds"},
		{"inherited_disabled", false, nil, 900, false, 9, ""},
		{"explicit_when_global_disabled", false, roundLimitPtr(2), 2, true, 0, "auto_rounds"},
		{"explicit_does_not_enable_idle", false, roundLimitPtr(20), 9, false, 9, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base
			cfg.Enabled = tc.enabled
			cfg = taskAutoFinishConfig(cfg, tc.limit)
			reason, _, _ := evaluateAutoFinish(tc.round, tc.idle, tc.active, 99, cfg)
			if reason != tc.want {
				t.Fatalf("reason=%q want %q", reason, tc.want)
			}
		})
	}
}

func TestTaskRoundLimitSnapshotDoesNotSharePointers(t *testing.T) {
	task := &Task{MaxRounds: roundLimitPtr(8)}
	state := task.lifecycleSnapshot()
	*state.MaxRounds = 9
	if *task.lifecycleSnapshot().MaxRounds != 8 {
		t.Fatal("snapshot mutated task")
	}
	task.updateLifecycle(func(state *taskLifecycleState) { state.MaxRounds = roundLimitPtr(0) })
	if *task.lifecycleSnapshot().MaxRounds != 0 {
		t.Fatal("zero limit lost")
	}
}

func TestTaskRoundLimitPatchPresenceAndValidation(t *testing.T) {
	for _, tc := range []struct {
		raw            string
		present, valid bool
		want           *int
	}{
		{"", false, true, nil}, {"null", true, true, nil}, {"0", true, true, roundLimitPtr(0)}, {"500", true, true, roundLimitPtr(500)},
		{"-1", true, false, nil}, {"501", true, false, nil}, {"1.5", true, false, nil}, {`"2"`, true, false, nil}, {"true", true, false, nil},
	} {
		got, present, err := parseTaskMaxRoundsPatch([]byte(tc.raw))
		if present != tc.present || (err == nil) != tc.valid || (tc.valid && ((got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want))) {
			t.Fatalf("raw=%q got=%v present=%v err=%v", tc.raw, got, present, err)
		}
	}
}

func TestTaskRoundOverrideGlobalDisabledStillPausesContinuousRun(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	old, present, err := m.pg.GetSetting(settingAutoFinishEnabled)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if present {
			m.pg.SetSetting(settingAutoFinishEnabled, old)
		} else {
			m.pg.Exec(`DELETE FROM settings WHERE key=$1`, settingAutoFinishEnabled)
		}
	}()
	if err := m.pg.SetSetting(settingAutoFinishEnabled, "false"); err != nil {
		t.Fatal(err)
	}
	coverage := false
	task, err := m.CreateTaskWithOptions("explicit round limit", "synthetic only", db.TaskCreateOptions{CompletionMode: db.CompletionContinuous, MaxRounds: roundLimitPtr(2), CoverageEnabled: &coverage})
	if err != nil {
		t.Fatal(err)
	}
	id, _ := strconv.ParseInt(task.ID, 10, 64)
	defer m.pg.DeleteTask(id)
	e := NewEngine(m)
	e.recordAndEvaluateAutoFinish(task, 2, nil)
	reason, _ := task.peekSettle()
	if reason != "auto_rounds" {
		t.Fatalf("explicit task budget ignored global off: %q", reason)
	}
	if !e.maybePendingSettle(t.Context(), task) {
		t.Fatal("explicit round stop not applied")
	}
	stored, _ := m.pg.GetTask(id)
	if !stored.Paused || db.IsTerminal(stored.Status) {
		t.Fatalf("round limit changed continuous semantics: %+v", stored)
	}
}

func roundLimitPtr(n int) *int { return &n }
