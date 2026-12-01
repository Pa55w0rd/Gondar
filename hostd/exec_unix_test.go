//go:build !windows

package hostd

import (
	"os/exec"
	"strconv"
	"strings"
)

func installTestProcessRunning(pid int) bool {
	// A killed descendant can remain a zombie until its new parent reaps it;
	// it no longer runs or holds the output pipe.
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	return err == nil && strings.TrimSpace(string(out)) != "" && !strings.HasPrefix(strings.TrimSpace(string(out)), "Z")
}
