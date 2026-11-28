//go:build unix

package ui

import (
	"errors"
	"os/exec"
	"syscall"
)

// isolateHook runs the hook in its own process group and makes the timeout
// kill the whole group. CommandContext alone kills only the direct child, so a
// shell-script hook stuck in curl left the curl behind on every timeout.
func isolateHook(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		// The group can be gone already when the deadline and the hook's own
		// exit land together; that is not a failure.
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		return nil
	}
}
