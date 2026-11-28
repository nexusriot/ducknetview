//go:build unix

package ui

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

// isolateHook puts a hook in a process group of its own and makes the timeout
// kill the whole group. Killing only the hook's own process leaves whatever it
// started — the sleep, the curl, the notifier it backgrounded — running
// orphaned, which is exactly the accumulation the timeout is there to prevent.
// A hook is also no longer in the terminal's foreground group, so a Ctrl-C
// aimed at the TUI does not land on a script that is mid-way through paging
// someone.
func isolateHook(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return nil // already gone
		}
		return err
	}
	// Do not wait indefinitely on a descendant that has inherited a pipe.
	cmd.WaitDelay = time.Second
}
