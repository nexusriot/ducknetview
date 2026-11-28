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

// These drive the real fetch with a shell script standing in for ssh. What a
// remote can do to a live session — banner noise, garbage, silence, a flood, a
// hostile error line — is the point.

func snapshotFile(t *testing.T) string {
	t.Helper()
	b, err := marshalSnapshot(Snapshot{Hostname: "far-away", Interfaces: nil, Ports: nil, Connections: nil,
		Processes: nil, UptimeSeconds: 5})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "snap.json")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func fetch(t *testing.T, script string) remoteSnapshotMsg {
	t.Helper()
	msg := fetchRemoteCmd([]string{"sh", "-c", script})()
	r, ok := msg.(remoteSnapshotMsg)
	if !ok {
		t.Fatalf("unexpected message %T", msg)
	}
	return r
}

// A login banner, a MOTD or an echo in a startup file arrives on the same stream
// as the JSON. The snapshot is found after it.
func TestRemoteReplyToleratesNoiseBeforeTheSnapshot(t *testing.T) {
	file := snapshotFile(t)
	r := fetch(t, `printf 'Welcome to Ubuntu 26.04 LTS\n\n  System load: 0.1\n\n'; cat `+file)
	if r.err != nil {
		t.Fatalf("a reply with a banner before the snapshot was refused: %v", r.err)
	}
	if r.snap.Hostname != "far-away" {
		t.Errorf("decoded the wrong thing: %+v", r.snap)
	}
	if r := fetch(t, `cat `+file); r.err != nil {
		t.Errorf("a clean reply stopped working: %v", r.err)
	}
}

// When it is not a snapshot at all, the message says what it was instead of
// "invalid character 'b' looking for beginning of value".
func TestRemoteReplyThatIsNotASnapshotSaysWhatItWas(t *testing.T) {
	r := fetch(t, `echo "bash: ducknetview: command not found"`)
	if r.err == nil || !strings.Contains(r.err.Error(), "command not found") {
		t.Errorf("the error does not show what the remote said: %v", r.err)
	}
	// ...and what it said is not trusted with the terminal.
	r = fetch(t, `printf '\033]0;PWN\007\033[2Jhello'`)
	if r.err == nil || strings.ContainsAny(r.err.Error(), "\x1b\x07") {
		t.Errorf("an escape sequence in the remote's reply reached the status line: %q", r.err)
	}
}

// The stderr line is the remote's too.
func TestRemoteStderrCannotDriveTheTerminal(t *testing.T) {
	r := fetch(t, `printf '\033]0;PWN\007\033[2Jdenied (publickey)' >&2; exit 255`)
	if r.err == nil || !strings.Contains(r.err.Error(), "denied") {
		t.Fatalf("the remote's own explanation is gone: %v", r.err)
	}
	if strings.ContainsAny(r.err.Error(), "\x1b\x07") {
		t.Errorf("control characters in ssh's stderr reached the status line: %q", r.err)
	}
}

// A timeout used to surface as "signal: killed", which says nothing.
func TestRemoteTimeoutIsReportedAsATimeout(t *testing.T) {
	old := remoteTimeout
	remoteTimeout = 300 * time.Millisecond
	t.Cleanup(func() { remoteTimeout = old })

	start := time.Now()
	r := fetch(t, `exec sleep 30`)
	if r.err == nil || !strings.Contains(r.err.Error(), "no reply within") {
		t.Errorf("a fetch that never answered is reported as %v", r.err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("the timeout took %v", time.Since(start))
	}
}

// One fetch may not hold seven or eight times its reply in memory.
func TestRemoteReplyIsCapped(t *testing.T) {
	old := remoteMaxReply
	remoteMaxReply = 1 << 20
	t.Cleanup(func() { remoteMaxReply = old })

	start := time.Now()
	r := fetch(t, `yes '{"x": 1}' | head -c 400000000`) // would be 400 MB
	if r.err == nil || !strings.Contains(r.err.Error(), "larger than") {
		t.Fatalf("an oversized reply was not refused: %v", r.err)
	}
	if time.Since(start) > 10*time.Second {
		t.Errorf("the command was left running long after the limit: %v", time.Since(start))
	}
}

// A fetch still running when the TUI quits has nothing left to time it out. A
// hung ssh would outlive the program for as long as its connection does.
func TestCancelRemoteFetchesKillsWhatIsRunning(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	done := make(chan remoteSnapshotMsg, 1)
	go func() { done <- fetch(t, `echo $$ > `+pidFile+`; exec sleep 60`) }()

	var pid int
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if b, err := os.ReadFile(pidFile); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				pid = n
				break
			}
		}
	}
	if pid == 0 {
		t.Fatal("the fetch never started")
	}
	// Registration happens just after Start; give it a moment.
	time.Sleep(100 * time.Millisecond)
	CancelRemoteFetches()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the fetch was not stopped")
	}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
			return
		}
		if stat, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); strings.Contains(string(stat), ") Z ") {
			return
		}
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Errorf("the remote command (pid %d) is still running after CancelRemoteFetches", pid)
}
