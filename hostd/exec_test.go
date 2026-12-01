package hostd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestHostdExecHelperProcess(t *testing.T) {
	switch os.Getenv("GONDAR_HOSTD_EXEC_HELPER") {
	case "parent":
		child := exec.Command(os.Args[0], "-test.run=^TestHostdExecHelperProcess$")
		child.Env = append(os.Environ(), "GONDAR_HOSTD_EXEC_HELPER=child")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		fmt.Printf("helper-child=%d\n", child.Process.Pid)
		_ = child.Wait()
	case "child":
		fmt.Printf("helper-ready=%d\n", os.Getpid())
		for {
			time.Sleep(time.Hour)
		}
	default:
		return
	}
	os.Exit(0)
}

func TestInstallCommandCancelStopsDescendantAndPipes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	j := &Job{}
	workDir := t.TempDir()
	done := make(chan error, 1)
	go func() {
		_, err := (&Server{}).execLoggedInDir(ctx, j, workDir, os.Args[0],
			[]string{"-test.run=^TestHostdExecHelperProcess$"}, []string{"GONDAR_HOSTD_EXEC_HELPER=parent"})
		done <- err
	}()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	childPID := 0
	for childPID == 0 {
		j.mu.Lock()
		log := j.Log
		j.mu.Unlock()
		for _, line := range strings.Split(log, "\n") {
			if strings.HasPrefix(line, "helper-ready=") {
				childPID, _ = strconv.Atoi(strings.TrimPrefix(line, "helper-ready="))
			}
		}
		if childPID != 0 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("helper exited before readiness: %v; log=%s", err, log)
		case <-deadline.C:
			t.Fatalf("helper did not become ready; log=%s", log)
		case <-ticker.C:
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation cause lost: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation left command or inherited pipe running")
	}
	if installTestProcessRunning(childPID) {
		p, _ := os.FindProcess(childPID)
		if p != nil {
			_ = p.Kill()
		}
		t.Fatal("installer descendant survived cancellation")
	}
}
