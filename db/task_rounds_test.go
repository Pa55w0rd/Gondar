package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestTaskMaxRoundsCreateAndPatchTriState(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, initial := range []*int{nil, taskRoundPtr(0), taskRoundPtr(12)} {
		task, err := d.CreateTaskWithOptions("round budget fixture", "synthetic only", TaskCreateOptions{MaxRounds: initial})
		if err != nil {
			t.Fatal(err)
		}
		defer d.DeleteTask(task.ID)
		stored, err := d.GetTask(task.ID)
		if err != nil || !sameTaskRoundLimit(stored.MaxRounds, initial) {
			t.Fatalf("create lost tri-state: %+v %v", stored, err)
		}
		if _, err := d.UpdateTaskExecution(task.ID, TaskExecutionPatch{MaxRoundsSet: true, MaxRounds: taskRoundPtr(3)}); !errors.Is(err, ErrTaskExecutionActive) {
			t.Fatalf("live mutation accepted: %v", err)
		}
		if err := d.SetPaused(task.ID, true); err != nil {
			t.Fatal(err)
		}
		for _, next := range []*int{taskRoundPtr(5), taskRoundPtr(0), nil} {
			stored, err = d.UpdateTaskExecution(task.ID, TaskExecutionPatch{MaxRoundsSet: true, MaxRounds: next})
			if err != nil || !sameTaskRoundLimit(stored.MaxRounds, next) {
				t.Fatalf("patch lost tri-state: %+v %v", stored, err)
			}
		}
	}
	for _, invalid := range []int{-1, 501} {
		if _, err := d.CreateTaskWithOptions("invalid round budget", "synthetic", TaskCreateOptions{MaxRounds: &invalid}); err == nil {
			t.Fatalf("invalid create accepted: %d", invalid)
		}
	}
}

func TestTaskMaxRoundsArchiveRoundTripAndLegacyMissingField(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.EnsureLLMRecordsTable(); err != nil {
		t.Fatal(err)
	}
	if err := d.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		limit       *int
		legacy      bool
		oldProgress bool
	}{{"inherit", nil, false, false}, {"unlimited", taskRoundPtr(0), false, false}, {"limited", taskRoundPtr(7), false, false}, {"old_format_5_missing_field_and_progress", taskRoundPtr(7), true, false}, {"old_progress_missing_reserved_field", taskRoundPtr(7), false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			task, err := d.CreateTaskWithOptions("archive rounds fixture", "synthetic only", TaskCreateOptions{MaxRounds: tc.limit})
			if err != nil {
				t.Fatal(err)
			}
			defer d.DeleteTask(task.ID)
			taskID := fmt.Sprint(task.ID)
			defer d.DeleteTaskProgress(taskID)
			if _, err := d.RecordTaskProgress(taskID, 2, 3, 0, 0); err != nil {
				t.Fatal(err)
			}
			if _, err := d.Exec(`UPDATE task_progress SET started_round_no=3 WHERE task_id=$1`, taskID); err != nil {
				t.Fatal(err)
			}
			if err := d.SetPaused(task.ID, true); err != nil {
				t.Fatal(err)
			}
			archive, err := d.QueueTaskArchive(task.ID)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Exec(`DELETE FROM task_archives WHERE id=$1`, archive.ID)
			if _, err := d.ClaimTaskArchiveJob(t.Context()); err != nil {
				t.Fatal(err)
			}
			snapshot, err := d.SnapshotTaskArchive(task.ID)
			if err != nil {
				t.Fatal(err)
			}
			if snapshot.FormatVersion != 5 {
				t.Fatalf("unexpected archive format: %d", snapshot.FormatVersion)
			}
			if tc.legacy {
				rows, err := decodeArchiveRows(snapshot.Tables["tasks"])
				if err != nil {
					t.Fatal(err)
				}
				delete(rows[0], "max_rounds")
				snapshot.Tables["tasks"], err = json.Marshal(rows)
				if err != nil {
					t.Fatal(err)
				}
				delete(snapshot.Tables, "task_progress")
				delete(snapshot.DataCounts, "task_progress")
			}
			if tc.oldProgress {
				rows, err := decodeArchiveRows(snapshot.Tables["task_progress"])
				if err != nil || len(rows) != 1 {
					t.Fatalf("progress snapshot missing: %v", err)
				}
				delete(rows[0], "started_round_no")
				snapshot.Tables["task_progress"], err = json.Marshal(rows)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := d.CompleteTaskArchive(archive.ID, snapshot, "synthetic.tar.zst", "fixture", 1, 1); err != nil {
				t.Fatal(err)
			}
			if !tc.legacy {
				// Package restoration must not depend on a leftover hot checkpoint.
				if err := d.DeleteTaskProgress(taskID); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := d.QueueTaskArchiveRestore(archive.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := d.ClaimTaskArchiveJob(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := d.RestoreTaskArchive(archive.ID, snapshot, 0); err != nil {
				t.Fatal(err)
			}
			if err := d.CompleteTaskArchiveRestore(archive.ID); err != nil {
				t.Fatal(err)
			}
			stored, err := d.GetTask(task.ID)
			want := tc.limit
			if tc.legacy {
				want = nil
			}
			if err != nil || stored == nil || !sameTaskRoundLimit(stored.MaxRounds, want) || !stored.Paused {
				t.Fatalf("restore changed inherited budget/pause: %+v %v", stored, err)
			}
			p, err := d.GetTaskProgress(taskID)
			wantStarted := int64(3)
			if tc.oldProgress {
				wantStarted = 2
			}
			if err != nil || p == nil || p.RoundNo != 2 || p.StartedRoundNo != wantStarted {
				t.Fatalf("restoration refunded budget: %+v %v", p, err)
			}
		})
	}
}

func TestArchivedMaxRoundsRejectsInvalidBudget(t *testing.T) {
	for _, bad := range []any{-1, float64(501), 1.5, false, map[string]any{}} {
		t.Run(fmt.Sprint(bad), func(t *testing.T) {
			if err := normalizeArchivedMaxRounds(map[string]any{"max_rounds": bad}); !errors.Is(err, ErrTaskArchiveFormatMismatch) {
				t.Fatalf("invalid archived budget accepted: %v %v", bad, err)
			}
		})
	}
}

func taskRoundPtr(n int) *int { return &n }

func sameTaskRoundLimit(a, b *int) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}
