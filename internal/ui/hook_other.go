//go:build !unix

package ui

import "os/exec"

// isolateHook has nothing to do where there are no process groups to signal;
// the timeout still ends the hook's own process.
func isolateHook(cmd *exec.Cmd) {}
