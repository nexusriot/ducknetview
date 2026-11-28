//go:build unix

package ui

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The timeout exists so a stuck hook cannot accumulate processes, but killing
// only the hook's own process leaves everything it started running: the
// script dies at the limit and its `sleep` carries on for as long as it likes.
func TestHookTimeoutKillsWhatTheHookStarted(t *testing.T) {
	old := alertHookTimeout
	alertHookTimeout = 400 * time.Millisecond
	t.Cleanup(func() { alertHookTimeout = old })

	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	script := filepath.Join(dir, "hook.sh")
	body := "#!/bin/sh\nsleep 60 &\necho $! > " + pidFile + "\nwait\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	msg, ok := alertHookCmd(script, event{Kind: "x", Level: levelAlert})().(alertHookResultMsg)
	if !ok || msg.err == nil {
		t.Fatalf("a hook that outlives its timeout should fail, got %+v", msg)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the timeout took %v to bite", took)
	}

	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the hook never started its child: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	// The kill is delivered by the time the command returns, but the process
	// table may take a moment to show it.
	deadline := time.Now().Add(3 * time.Second)
	for {
		if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the hook's child (pid %d) is still running after the hook timed out", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
