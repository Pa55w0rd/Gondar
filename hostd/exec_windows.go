package hostd

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

func configureInstallCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		// Pass the PID as an argument; no shell or command-string interpolation.
		kill := exec.Command("taskkill", "/PID", strconv.Itoa(cmd.Process.Pid), "/T", "/F")
		kill.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		if err := kill.Run(); err != nil {
			// Preserve os/exec's already-finished semantics when cancellation
			// races natural exit. The fallback still stops the owned process.
			return cmd.Process.Kill()
		}
		return nil
	}
}
