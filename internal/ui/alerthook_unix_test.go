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

// A hook that outlives its timeout must take everything it started with it.
// Killing only the shell left its children (a hung curl, typically) running
// after every timeout.
func TestAlertHookTimeoutKillsChildren(t *testing.T) {
	old := alertHookTimeout
	alertHookTimeout = 300 * time.Millisecond
	defer func() { alertHookTimeout = old }()

	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	hook := filepath.Join(dir, "hook.sh")
	script := "#!/bin/sh\nsleep 30 &\necho $! > " + pidFile + "\nwait\n"
	if err := os.WriteFile(hook, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	msg := alertHookCmd(hook, event{Kind: "test", At: time.Now()})()
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("hook took %s to time out", d)
	}
	if r, ok := msg.(alertHookResultMsg); !ok || r.err == nil {
		t.Fatalf("want a timeout error, got %#v", msg)
	}

	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("hook never started its child: %v", err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	deadline := time.Now().Add(2 * time.Second)
	for {
		// Signal 0 probes for existence; a reaped or zombie-free child is gone.
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		if stat, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); strings.Contains(string(stat), ") Z ") {
			return // killed, awaiting its reaper
		}
		if time.Now().After(deadline) {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("the hook's child %d survived the timeout", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
