package ui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/nexusriot/ducknetview/internal/probe"
)

// `--from file` is frozen by design: a file has no next sample. But the trick
// that makes it useful — the remote host needs no agent, only the binary and a
// shell — works just as well repeatedly. Re-running the same command on the
// refresh interval turns the snapshot viewer into a live remote view, and
// because two consecutive snapshots carry the same cumulative counters the
// whole rate, totals, events and alert machinery works on the far host exactly
// as it does locally.

// remotePrefix marks a --from argument as a command to re-run rather than a
// file to read.
const remotePrefix = "ssh://"

// remoteTimeout bounds one remote fetch. A hung ssh must not wedge the session,
// and must not leave a second one starting behind it.
var remoteTimeout = 20 * time.Second

// remoteSnapshotMsg carries one fetch from the remote host.
type remoteSnapshotMsg struct {
	snap Snapshot
	err  error
}

// IsRemoteTarget reports whether a --from argument names a host to poll rather
// than a file to read.
func IsRemoteTarget(from string) bool {
	return strings.HasPrefix(from, remotePrefix)
}

// remoteArgv builds the command for a target. The remote binary name is fixed
// and the arguments are not taken from the target string, so a hostile-looking
// host name cannot turn into extra arguments; ssh itself is executed directly,
// never through a shell.
func remoteArgv(target string) ([]string, string, error) {
	host := strings.TrimPrefix(target, remotePrefix)
	host = strings.TrimSuffix(host, "/")
	if host == "" {
		return nil, "", fmt.Errorf("%s: no host given (want ssh://[user@]host)", target)
	}
	if strings.ContainsAny(host, " \t\n") {
		return nil, "", fmt.Errorf("%s: host must not contain whitespace", target)
	}
	// A leading dash would be read by ssh as an option.
	if strings.HasPrefix(host, "-") {
		return nil, "", fmt.Errorf("%s: host must not start with '-'", target)
	}
	return []string{"ssh", "-o", "BatchMode=yes", host, "ducknetview", "--json"}, host, nil
}

// WithRemote configures a live remote session. snapshotOnly stays set — the
// data is still not this host's, and every local collector must stay off — but
// the session is not paused, because there is always another sample coming.
func (m Model) WithRemote(target string) (Model, error) {
	argv, host, err := remoteArgv(target)
	if err != nil {
		return m, err
	}
	m.remoteArgv = argv
	m.remoteHost = host
	m.snapshotOnly = true
	m.paused = false
	m.status = "Connecting to " + host + "…"
	return m, nil
}

// remoteLive reports whether this session polls a remote host.
func (m Model) remoteLive() bool { return len(m.remoteArgv) > 0 }

// remoteMaxReply bounds what one fetch may return. A snapshot is about 400
// bytes per connection, so 64 MiB is well over a hundred thousand of them; a
// remote that sends more is broken or hostile, and the TUI would otherwise hold
// seven or eight times the reply in memory while it decodes it.
var remoteMaxReply int64 = 64 << 20

// errReplyTooLarge ends a fetch whose reply passed remoteMaxReply.
var errReplyTooLarge = errors.New("the reply is too large")

// limitedBuffer collects a command's output up to a limit, then stops the
// command rather than letting it keep writing.
type limitedBuffer struct {
	buf    bytes.Buffer
	max    int64
	cancel context.CancelFunc
	over   bool // the limit was passed; the command was stopped
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if int64(b.buf.Len()+len(p)) > b.max {
		b.over = true
		b.cancel()
		return 0, errReplyTooLarge
	}
	return b.buf.Write(p)
}

// remoteProcs are the fetches in flight. A fetch that is still running when the
// TUI quits would otherwise be left behind: nothing is left to enforce its
// timeout, so a hung ssh could outlive the program for as long as the TCP
// connection does.
var remoteProcs = struct {
	sync.Mutex
	cmds map[*exec.Cmd]struct{}
}{cmds: map[*exec.Cmd]struct{}{}}

// CancelRemoteFetches kills every remote fetch still running. The caller is
// about to exit, so it does not wait for them.
func CancelRemoteFetches() {
	remoteProcs.Lock()
	defer remoteProcs.Unlock()
	for c := range remoteProcs.cmds {
		if c.Process != nil {
			_ = c.Process.Kill()
		}
	}
}

// fetchRemoteCmd runs one remote snapshot. Failures are carried in the message
// rather than ending the session: a dropped link should show as a stale view
// with an error, not as an exit.
func fetchRemoteCmd(argv []string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), remoteTimeout)
		defer cancel()

		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		stdout := &limitedBuffer{max: remoteMaxReply, cancel: cancel}
		var stderr bytes.Buffer
		cmd.Stdout = stdout
		cmd.Stderr = &stderr

		if err := cmd.Start(); err != nil {
			return remoteSnapshotMsg{err: err}
		}
		remoteProcs.Lock()
		remoteProcs.cmds[cmd] = struct{}{}
		remoteProcs.Unlock()
		err := cmd.Wait()
		remoteProcs.Lock()
		delete(remoteProcs.cmds, cmd)
		remoteProcs.Unlock()

		switch {
		case stdout.over:
			return remoteSnapshotMsg{err: fmt.Errorf("the reply is larger than %d MiB, so it was refused", remoteMaxReply>>20)}
		case ctx.Err() == context.DeadlineExceeded:
			return remoteSnapshotMsg{err: fmt.Errorf("no reply within %s", remoteTimeout)}
		case err != nil:
			// What the remote wrote to stderr is chosen by the remote: it is
			// shown, but never trusted with the terminal.
			if detail := strings.TrimSpace(stderr.String()); detail != "" {
				// ssh's own diagnostics are the useful part ("Permission
				// denied", "command not found"), not the exit status.
				return remoteSnapshotMsg{err: errors.New(probe.SafeText(firstLine(detail)))}
			}
			return remoteSnapshotMsg{err: err}
		}

		out := trimRemoteNoise(stdout.buf.Bytes())
		snap, derr := decodeSnapshot(out)
		if derr != nil {
			return remoteSnapshotMsg{err: fmt.Errorf("%w (the reply begins %q)", derr, remoteSnippet(stdout.buf.Bytes()))}
		}
		return remoteSnapshotMsg{snap: snap}
	}
}

// trimRemoteNoise drops what a remote shell prints before the command's own
// output: a login banner, a MOTD, an echo in a startup file. ssh carries all of
// it on the same stream as the JSON, and the snapshot is recognised by the line
// on which it starts.
func trimRemoteNoise(b []byte) []byte {
	if t := bytes.TrimLeft(b, " \t\r\n"); len(t) > 0 && t[0] == '{' {
		return t
	}
	if i := bytes.Index(b, []byte("\n{\n")); i >= 0 {
		return b[i+1:]
	}
	return b
}

// remoteSnippet is the start of a reply that was not a snapshot, enough to say
// what it was ("Welcome to…", "bash: ducknetview: command not found") without
// putting someone else's bytes on the status line unescaped.
func remoteSnippet(b []byte) string {
	b = bytes.TrimSpace(b)
	if len(b) > 48 {
		b = b[:48]
	}
	return probe.SafeText(string(b))
}

// firstLine keeps an error message to one line, since it lands on the status
// bar.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// applyRemote folds a freshly fetched remote snapshot into the model. Unlike
// WithSnapshot it does not freeze anything: the cumulative counters in two
// consecutive fetches are exactly what the rate machinery needs.
func (m *Model) applyRemote(s Snapshot) []tea.Cmd {
	takenAt := time.Now()
	if t, err := time.Parse(time.RFC3339, s.TakenAt); err == nil {
		takenAt = t
	}

	m.applyNetSnapshot(remoteNetSnapshot(s, takenAt))

	cmds := m.applyConnInfo(remoteConnInfo(s), time.Now())

	m.routes = s.Routes
	m.neighbours = s.Neighbours
	m.resolvers = s.Resolvers
	m.wifi = s.Wifi
	m.snapshotHostState = s.HasHostState()
	if len(s.Latency) > 0 {
		m.recordLatency(s.Latency)
	}
	m.routesText = hardClipLinesToWidth(m.renderRoutesText(), m.routesVP.Width)
	m.routesVP.SetContent(m.routesText)

	for _, c := range s.Connections {
		if c.RxBytes > 0 || c.TxBytes > 0 {
			m.hasThroughput = true
			break
		}
	}

	m.remoteErr = nil
	m.remoteAt = takenAt
	return cmds
}
