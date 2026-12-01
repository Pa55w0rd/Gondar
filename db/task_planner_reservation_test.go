package db

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
)

func TestPlannerRoundReservationPersistsWithoutSuccessfulProgress(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	task, err := d.CreateTask("reservation fixture", "synthetic only", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	id := strconv.FormatInt(task.ID, 10)
	defer d.DeleteTaskProgress(id)
	if round, err := d.ReserveTaskPlannerRound(t.Context(), id, 0, 3); err != nil || round != 1 {
		t.Fatalf("reserve1=%d %v", round, err)
	}
	if idle, err := d.RecordTaskProgress(id, 1, 1, 0, 0); err != nil || idle != 0 {
		t.Fatalf("successful progress=%d %v", idle, err)
	}
	if round, err := d.ReserveTaskPlannerRound(t.Context(), id, 1, 3); err != nil || round != 2 {
		t.Fatalf("reserve2=%d %v", round, err)
	}
	// Reopen the database after a simulated process loss before round2 completes.
	reopened, err := Open(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if round, err := reopened.ReserveTaskPlannerRound(t.Context(), id, 0, 3); err != nil || round != 3 {
		t.Fatalf("restart refunded a round: %d %v", round, err)
	}
	if _, err := reopened.ReserveTaskPlannerRound(t.Context(), id, 0, 3); !errors.Is(err, ErrPlannerRoundLimit) {
		t.Fatalf("exhausted budget admitted: %v", err)
	}
	p, err := reopened.GetTaskProgress(id)
	if err != nil || p.RoundNo != 1 || p.StartedRoundNo != 3 || p.IdleRounds != 0 || p.FactCount != 1 {
		t.Fatalf("reservation changed progress/idle: %+v %v", p, err)
	}
	if _, err := reopened.Exec(`UPDATE task_progress SET round_no=5,started_round_no=0 WHERE task_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.ReserveTaskPlannerRound(t.Context(), id, 0, 5); !errors.Is(err, ErrPlannerRoundLimit) {
		t.Fatalf("legacy completed counter ignored: %v", err)
	}
	if err := reopened.DeleteTaskProgress(id); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.ReserveTaskPlannerRound(t.Context(), id, 8, 5); !errors.Is(err, ErrPlannerRoundLimit) {
		t.Fatalf("live prior count ignored: %v", err)
	}
	p, _ = reopened.GetTaskProgress(id)
	if p == nil || p.StartedRoundNo != 8 {
		t.Fatalf("new finite cap discarded already-used live rounds: %+v", p)
	}
}

func TestPlannerRoundReservationConcurrentLimitAndCancellation(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	task, err := d.CreateTask("concurrent reservations", "synthetic only", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	id := strconv.FormatInt(task.ID, 10)
	defer d.DeleteTaskProgress(id)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := d.ReserveTaskPlannerRound(ctx, id, 0, 3); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled reserve=%v", err)
	}
	results := make(chan int64, 8)
	errs := make(chan error, 8)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := d.ReserveTaskPlannerRound(t.Context(), id, 0, 3)
			if err != nil {
				errs <- err
			} else {
				results <- n
			}
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	seen := map[int64]bool{}
	for n := range results {
		if seen[n] || n < 1 || n > 3 {
			t.Fatalf("invalid duplicate reservation %d", n)
		}
		seen[n] = true
	}
	if len(seen) != 3 {
		t.Fatalf("charged rounds=%v", seen)
	}
	for err := range errs {
		if !errors.Is(err, ErrPlannerRoundLimit) {
			t.Fatal(err)
		}
	}
	if err := d.SetPaused(task.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ReserveTaskPlannerRound(t.Context(), id, 0, 5); !errors.Is(err, ErrPlannerRoundInactive) {
		t.Fatalf("paused task reserved=%v", err)
	}
}
