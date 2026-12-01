//go:build !windows

package hostd

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

func configureInstallCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		// Do not signal a numeric group after exec has reaped its owner: its PID
		// may have been reused. Cancellation runs while this command is live.
		if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
			return err
		}
		group, err := syscall.Getpgid(cmd.Process.Pid)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		if err != nil {
			return err
		}
		if group != cmd.Process.Pid {
			return os.ErrProcessDone
		}
		if err := syscall.Kill(-group, syscall.SIGKILL); errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		} else {
			return err
		}
	}
}
