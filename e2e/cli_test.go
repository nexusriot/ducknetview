//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/nexusriot/ducknetview/internal/probe"
)

// Everything the tool reports about the live host comes from /proc and
// netlink, and none of it can be exercised without a host whose sockets the
// test controls. This is that test: the fixture opens known sockets, and the
// snapshot has to contain them.
func TestSnapshotSeesTheHostsSockets(t *testing.T) {
	f := newFixture(t)
	cfg := configDir(t)

	snap := snapshot(t, cfg)

	if snap.Hostname == "" {
		t.Error("the snapshot has no hostname")
	}
	if snap.Version == "" {
		t.Error("the snapshot does not say which version wrote it")
	}
	if snap.UptimeSeconds <= 0 {
		t.Errorf("uptime = %d", snap.UptimeSeconds)
	}

	// Interfaces: the container always has loopback, and the default bridge
	// gives it one more.
	byName := map[string]probe.IfaceInfo{}
	for _, ii := range snap.Interfaces {
		byName[ii.Name] = ii
	}
	lo, ok := byName["lo"]
	if !ok {
		t.Fatalf("no loopback interface in %v", ifaceNames(snap.Interfaces))
	}
	if !lo.IsUp {
		t.Error("loopback is reported down")
	}
	if lo.Kind != probe.IfaceLoopback {
		t.Errorf("loopback classified as %v", lo.Kind.Label())
	}
	if len(snap.Interfaces) < 2 {
		t.Errorf("only the loopback was found: %v", ifaceNames(snap.Interfaces))
	}

	// The fixture's listeners, with the exposure the bind address implies.
	exposed := findListener(snap, "tcp", f.exposedPort)
	if exposed == nil {
		t.Fatalf("the 0.0.0.0:%d listener is missing from %d ports", f.exposedPort, len(snap.Ports))
	}
	if got := probe.ListenerExposure(hostOf(exposed.Local)); got != "exposed" {
		t.Errorf("0.0.0.0:%d reads as %q, want exposed", f.exposedPort, got)
	}
	if exposed.PID <= 0 || !strings.Contains(exposed.Process, "test") {
		t.Errorf("the listener was not attributed to this test: pid %d %q", exposed.PID, exposed.Process)
	}
	if exposed.User == "" {
		t.Error("the listener has no owning user")
	}

	loopbackListener := findListener(snap, "tcp", f.loopbackPort)
	if loopbackListener == nil {
		t.Fatalf("the 127.0.0.1:%d listener is missing", f.loopbackPort)
	}
	if got := probe.ListenerExposure(hostOf(loopbackListener.Local)); got != "local" {
		t.Errorf("127.0.0.1:%d reads as %q, want local", f.loopbackPort, got)
	}

	if findListener(snap, "udp", f.udpPort) == nil {
		t.Errorf("the UDP socket on :%d is missing", f.udpPort)
	}

	// The live connection, both ends of it.
	var client *probe.Conn
	for i := range snap.Connections {
		if snap.Connections[i].Local == f.clientLocal {
			client = &snap.Connections[i]
			break
		}
	}
	if client == nil {
		t.Fatalf("the connection from %s is missing from %d connections", f.clientLocal, len(snap.Connections))
	}
	if client.State != "ESTABLISHED" {
		t.Errorf("connection state = %q", client.State)
	}
	if client.PID <= 0 {
		t.Error("the connection was not attributed to a process")
	}

	// The per-socket byte counters are the netlink half of the tool, and the
	// one thing no unit test can prove works against a real kernel.
	if client.TxBytes < uint64(f.transferred) {
		t.Errorf("tcpi_bytes_acked = %d, want at least the %d bytes written",
			client.TxBytes, f.transferred)
	}
	if client.RxBytes < uint64(f.transferred) {
		t.Errorf("tcpi_bytes_received = %d, want at least the %d bytes echoed back",
			client.RxBytes, f.transferred)
	}
	if client.RTT <= 0 {
		t.Error("tcpi_rtt came back as zero on an established connection")
	}

	// Direction, from a real socket table: the dialing end is outbound, the
	// accepted end inbound, and the listener counts its one client. Both ends
	// are on loopback, so only the port can tell them apart — which is the
	// rule being exercised.
	if client.Direction != probe.DirOut {
		t.Errorf("the dialing end reads as %q, want out", client.Direction)
	}
	var server *probe.Conn
	for i := range snap.Connections {
		c := &snap.Connections[i]
		if c.Remote == f.clientLocal && c.Proto == "tcp" {
			server = c
			break
		}
	}
	if server == nil {
		t.Errorf("the accepted end (remote %s) is missing", f.clientLocal)
	} else if server.Direction != probe.DirIn {
		t.Errorf("the accepted end reads as %q, want in", server.Direction)
	}
	if exposed.Clients != 1 {
		t.Errorf("the listener on :%d serves %d clients, want 1", f.exposedPort, exposed.Clients)
	}

	// Processes: this test holds the sockets, so it has to be in the list.
	found := false
	for _, p := range snap.Processes {
		if p.PID == int32(os.Getpid()) {
			found = true
			if p.ConnCount <= 0 {
				t.Errorf("this process is listed with %d connections", p.ConnCount)
			}
			if p.ListenCount < 2 {
				t.Errorf("this process holds 3 listening sockets, reported %d", p.ListenCount)
			}
		}
	}
	if !found {
		t.Errorf("this test process (%d) is not in the process list", os.Getpid())
	}

	// Host configuration, read from /proc and netlink.
	if len(snap.Routes) == 0 {
		t.Error("no routes were read")
	}
	if len(snap.Resolvers) == 0 {
		t.Error("no nameservers were read from /etc/resolv.conf")
	}
}

// A command line can carry a password, and a snapshot is made to be piped
// somewhere else. The unit test asserts the struct tag; this asserts the bytes
// that actually leave a real process.
func TestSnapshotNeverCarriesCommandLines(t *testing.T) {
	newFixture(t)
	cfg := configDir(t)

	r := run(t, cfg, "--json")
	if r.code != 0 {
		t.Fatalf("--json exited %d", r.code)
	}
	var raw struct {
		Processes []map[string]any `json:"processes"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw.Processes) == 0 {
		t.Fatal("no processes in the snapshot")
	}
	for _, p := range raw.Processes {
		for key := range p {
			if strings.Contains(strings.ToLower(key), "cmd") {
				t.Errorf("a process carries %q into the snapshot: %v", key, p)
			}
		}
	}
	if strings.Contains(r.stdout, "-test.timeout") {
		t.Error("this test binary's own arguments reached the snapshot")
	}
}

// --once is the human-readable half of the same collection.
func TestOnceListsTheFixture(t *testing.T) {
	f := newFixture(t)
	r := run(t, configDir(t), "--once")

	if r.code != 0 {
		t.Fatalf("--once exited %d: %s", r.code, r.stderr)
	}
	for _, want := range []string{
		"interfaces (",
		"listening ports (",
		"connections (",
		fmt.Sprintf(":%d", f.exposedPort),
		fmt.Sprintf(":%d", f.loopbackPort),
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("--once output does not mention %q", want)
		}
	}
}

// The metrics are an interface other software is written against, so the
// exposition itself is what gets checked, against a real host's numbers.
func TestMetricsExposition(t *testing.T) {
	f := newFixture(t)
	r := run(t, configDir(t), "--metrics")

	if r.code != 0 {
		t.Fatalf("--metrics exited %d: %s", r.code, r.stderr)
	}
	for _, want := range []string{
		"ducknetview_iface_receive_bytes_per_second{iface=\"lo\"",
		"ducknetview_iface_up{iface=\"lo\"} 1",
		"ducknetview_listeners{exposure=\"exposed\"}",
		"ducknetview_connections{scope=",
		"ducknetview_processes_with_sockets ",
		"ducknetview_listeners_off_baseline -1", // no baseline saved: unknown, not clean
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("the scrape does not contain %q", want)
		}
	}
	// Every series is declared before it is used, and nothing is NaN.
	assertValidExposition(t, r.stdout)

	if n := metricValue(t, r.stdout, "ducknetview_listeners{exposure=\"exposed\"}"); n < 1 {
		t.Errorf("the fixture's exposed listener is not counted: %v", n)
	}
	_ = f
}

// --top derives rates from two enumerations a second apart, which is a
// different path from everything above.
func TestTopReportsTheBusyProcess(t *testing.T) {
	f := newFixture(t)

	// Through the host's own address rather than 127.0.0.1: loopback traffic is
	// deliberately not ranked (see TestTopIgnoresLoopbackTraffic).
	stop := pump(f.exposedPort, hostAddr(t))
	defer stop()

	r := run(t, configDir(t), "--top", "5")
	if r.code != 0 {
		t.Fatalf("--top exited %d: %s", r.code, r.stderr)
	}
	if !strings.Contains(r.stdout, "top processes") || !strings.Contains(r.stdout, "top hosts") {
		t.Fatalf("unexpected --top output:\n%s", r.stdout)
	}
	if strings.Contains(r.stdout, "(nothing moved during the sample)") {
		t.Errorf("a connection moving 64 kB a cycle registered as idle:\n%s", r.stdout)
	}
}

// The kernel reports loopback traffic on both ends of the socket and none of
// it touches a NIC, so ranking it would double every byte and make 127.0.0.1
// the top host on any machine running a local proxy or database.
func TestTopIgnoresLoopbackTraffic(t *testing.T) {
	f := newFixture(t)

	stop := pump(f.exposedPort, "127.0.0.1")
	defer stop()

	r := run(t, configDir(t), "--top", "5")
	if r.code != 0 {
		t.Fatalf("--top exited %d: %s", r.code, r.stderr)
	}
	if strings.Contains(r.stdout, "127.0.0.1") {
		t.Errorf("loopback traffic was ranked as a host:\n%s", r.stdout)
	}
	if !strings.Contains(r.stdout, "(nothing moved during the sample)") {
		t.Errorf("a loopback-only transfer should leave --top idle:\n%s", r.stdout)
	}
}

// pump keeps one connection to the fixture busy until stop is called.
func pump(port int, host string) (stop func()) {
	done := make(chan struct{})
	go func() {
		c, err := net.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		if err != nil {
			return
		}
		defer c.Close()
		payload := make([]byte, 64<<10)
		for {
			select {
			case <-done:
				return
			default:
			}
			if _, err := c.Write(payload); err != nil {
				return
			}
			_, _ = c.Read(payload)
		}
	}()
	return func() { close(done) }
}

// The baseline is the scriptable half of the Ports tab, and its exit codes are
// what a cron job acts on.
func TestBaselineLifecycle(t *testing.T) {
	f := newFixture(t)
	cfg := configDir(t)
	file := filepath.Join(t.TempDir(), "baseline.json")

	// No baseline saved at all is "unknown", which is exit 2 rather than clean.
	if r := run(t, cfg, "--check-baseline"); r.code != 2 {
		t.Errorf("--check-baseline with no baseline exited %d, want 2:\n%s", r.code, r.out())
	}

	r := run(t, cfg, "--save-baseline", file)
	if r.code != 0 {
		t.Fatalf("--save-baseline exited %d: %s", r.code, r.out())
	}
	if !strings.Contains(r.stdout, "wrote ") {
		t.Errorf("unexpected --save-baseline output: %q", r.stdout)
	}

	// The host has not changed, so it is clean.
	if r := run(t, cfg, "--check-baseline", "--baseline", file); r.code != 0 {
		t.Fatalf("a freshly saved baseline is not clean: exit %d\n%s", r.code, r.out())
	}

	// A new listener is exactly what the baseline exists to catch.
	extra := listen(t, "0.0.0.0:0")
	extraPort := portOf(extra)

	r = run(t, cfg, "--check-baseline", "--baseline", file)
	if r.code != 1 {
		t.Fatalf("a new listener did not fail the check: exit %d\n%s", r.code, r.out())
	}
	if !strings.Contains(r.stdout, fmt.Sprintf(":%d", extraPort)) {
		t.Errorf("the check does not name the new listener :%d:\n%s", extraPort, r.stdout)
	}
	_ = f
}

// --diff is how two snapshots are compared, and it exits like diff(1).
func TestDiffBetweenTwoSnapshots(t *testing.T) {
	f := newFixture(t)
	cfg := configDir(t)
	dir := t.TempDir()

	before := filepath.Join(dir, "before.json")
	writeFile(t, before, run(t, cfg, "--json").stdout)

	// Identical input is no difference at all.
	if r := run(t, cfg, "--diff", before, before); r.code != 0 {
		t.Errorf("a snapshot differs from itself: exit %d\n%s", r.code, r.out())
	}

	extra := listen(t, "0.0.0.0:0")
	extraPort := portOf(extra)

	after := filepath.Join(dir, "after.json")
	writeFile(t, after, run(t, cfg, "--json").stdout)

	r := run(t, cfg, "--diff", before, after)
	if r.code != 1 {
		t.Fatalf("a new listener is not reported as a difference: exit %d\n%s", r.code, r.out())
	}
	if !strings.Contains(r.stdout, fmt.Sprintf(":%d", extraPort)) {
		t.Errorf("the diff does not mention the new listener :%d:\n%s", extraPort, r.stdout)
	}
	_ = f
}

// Reading a snapshot back is what --from does; a snapshot that cannot be
// decoded has to say so rather than opening an empty viewer.
func TestFromRejectsRubbish(t *testing.T) {
	cfg := configDir(t)
	bad := filepath.Join(t.TempDir(), "bad.json")
	writeFile(t, bad, "this is not a snapshot\n")

	r := run(t, cfg, "--from", bad)
	if r.code == 0 {
		t.Errorf("a malformed snapshot was accepted:\n%s", r.out())
	}
	if !strings.Contains(r.out(), "snapshot") {
		t.Errorf("the error does not explain itself: %q", r.out())
	}
}

// --tab is only meaningful to the TUI, but a misspelt one is a mistake in
// every mode: a script that says `--once --tab prots` should be told, not
// quietly get the output it would have got without it.
func TestUnknownTabIsRejectedInEveryMode(t *testing.T) {
	cfg := configDir(t)
	for _, mode := range [][]string{{"--once"}, {"--json"}, {"--metrics"}, {"--check-baseline"}, {"--usage", "7"}} {
		args := append([]string{"--tab", "prots"}, mode...)
		r := run(t, cfg, args...)
		if r.code != 2 {
			t.Errorf("%v exited %d, want 2:\n%s", args, r.code, r.out())
		}
		if !strings.Contains(r.stderr, `unknown tab "prots"`) {
			t.Errorf("%v: the error does not name the tab: %q", args, r.stderr)
		}
	}
	// A real tab is still fine in a non-interactive mode.
	if r := run(t, cfg, "--tab", "ports", "--once"); r.code != 0 {
		t.Errorf("--tab ports --once exited %d: %s", r.code, r.out())
	}
}

// The same goes for --view, which the README and the man page both promise is
// a usage error in every mode, not only the one that would have used it.
func TestUnknownViewIsRejectedInEveryMode(t *testing.T) {
	cfg := configDir(t)
	for _, mode := range [][]string{{"--once"}, {"--json"}, {"--metrics"}, {"--check-baseline"}} {
		args := append([]string{"--view", "nope"}, mode...)
		r := run(t, cfg, args...)
		if r.code != 2 {
			t.Errorf("%v exited %d, want 2:\n%s", args, r.code, r.out())
		}
		if !strings.Contains(r.stderr, "no views are saved") {
			t.Errorf("%v: with nothing saved the error should say so: %q", args, r.stderr)
		}
	}

	// With views saved, the error lists them, and a known name (any case) is fine.
	writeConfig(t, cfg, `{"views":[{"name":"vpn","tab":4}]}`)
	r := run(t, cfg, "--view", "nope", "--once")
	if r.code != 2 || !strings.Contains(r.stderr, "saved: vpn") {
		t.Errorf("an unknown view should list the saved ones, exit 2: code %d, %q", r.code, r.stderr)
	}
	if r := run(t, cfg, "--view", "VPN", "--once"); r.code != 0 {
		t.Errorf("a saved view, in another case, was rejected: %d %q", r.code, r.stderr)
	}
}

// --check-config is the command that breaks the loader's deliberate silence.
func TestCheckConfig(t *testing.T) {
	cfg := configDir(t)

	// No file is not a problem.
	if r := run(t, cfg, "--check-config"); r.code != 0 {
		t.Errorf("a missing config is reported as a problem: exit %d\n%s", r.code, r.out())
	}

	writeConfig(t, cfg, `{
	  "theme": "nonsense",
	  "latency_targets": ["no-port-here"],
	  "hidden_columns": ["nonexistent"],
	  "watchlist": ["*broken("],
	  "keys": {"not-an-action": "Z"},
	  "views": [{"name": ""}],
	  "refresh_ms": 123
	}`)
	r := run(t, cfg, "--check-config")
	if r.code != 1 {
		t.Fatalf("a config full of mistakes exited %d, want 1:\n%s", r.code, r.out())
	}
	for _, want := range []string{"theme", "latency_targets", "hidden_columns", "watchlist", "keys", "views", "refresh_ms"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("--check-config says nothing about %s:\n%s", want, r.stdout)
		}
	}

	// A file that is not JSON at all is a different, harder failure.
	writeConfig(t, cfg, `{"theme":`)
	if r := run(t, cfg, "--check-config"); r.code != 2 {
		t.Errorf("unparseable config exited %d, want 2:\n%s", r.code, r.out())
	}
}

// The config a session could not read must survive that session, which is only
// really provable end to end: the process has to start, run and exit.
func TestCorruptConfigSurvivesARun(t *testing.T) {
	cfg := configDir(t)
	const corrupt = `{"watchlist": ["10.0.0.0/8"], "alert_rtt_ms": 250,`
	writeConfig(t, cfg, corrupt)

	// --once goes through the same config load and save path as any other run.
	if r := run(t, cfg, "--once"); r.code != 0 {
		t.Fatalf("--once exited %d with a corrupt config: %s", r.code, r.out())
	}
	got := readFile(t, filepath.Join(cfg, "ducknetview", "config.json"))
	if got != corrupt {
		t.Errorf("the corrupt config was rewritten:\n%s", got)
	}
}

func TestUsageAndVersion(t *testing.T) {
	cfg := configDir(t)

	r := run(t, cfg, "--usage-all")
	if r.code != 0 || !strings.Contains(r.stdout, "no usage recorded yet") {
		t.Errorf("--usage-all on a fresh config: exit %d\n%s", r.code, r.out())
	}

	r = run(t, cfg, "--version")
	if r.code != 0 || !strings.HasPrefix(r.stdout, "ducknetview ") {
		t.Errorf("--version: exit %d %q", r.code, r.stdout)
	}
}

// Two listening sockets on one address (SO_REUSEPORT) come back from the
// socket enumeration as one row, so the snapshot has to say there are two.
// A second process doing this to a service's port would otherwise be invisible.
func TestSharedListenerAddressIsCounted(t *testing.T) {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, unix.SO_REUSEPORT, 1)
		}); err != nil {
			return err
		}
		return serr
	}}
	first, err := lc.Listen(context.Background(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	port := portOf(first)
	var extra []net.Listener
	for i := 0; i < 2; i++ {
		l, err := lc.Listen(context.Background(), "tcp4", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			t.Fatal(err)
		}
		extra = append(extra, l)
		t.Cleanup(func() { _ = l.Close() })
	}
	_ = extra

	snap := snapshot(t, configDir(t))
	var rows, sockets int
	for _, p := range snap.Ports {
		if p.Proto == "tcp" && strings.HasSuffix(p.Local, fmt.Sprintf(":%d", port)) {
			rows++
			sockets = p.Sockets
		}
	}
	if rows == 0 {
		t.Fatalf("the shared listener is missing from the snapshot")
	}
	if sockets != 3 {
		t.Errorf("three sockets share 127.0.0.1:%d and the snapshot says %d (rows: %d)", port, sockets, rows)
	}
}

// A result that could not be written must not look like one that was. With the
// output going to a full disk (/dev/full), every mode used to exit 0 and say
// nothing, so `ducknetview --json > snapshot.json` left a truncated file that a
// script would go on to diff or archive.
func TestEveryModeFailsWhenItsOutputCannotBeWritten(t *testing.T) {
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skipf("no /dev/full here: %v", err)
	}
	defer full.Close()

	// The fixture's listeners give the baseline something in it; an empty
	// baseline is refused before anything is printed.
	newFixture(t)
	cfg := configDir(t)
	snap := filepath.Join(t.TempDir(), "snap.json")
	writeFile(t, snap, run(t, cfg, "--json").stdout)
	base := filepath.Join(t.TempDir(), "base.json")
	if r := run(t, cfg, "--save-baseline", base); r.code != 0 {
		t.Fatalf("--save-baseline: %s", r.out())
	}

	for _, args := range [][]string{
		{"--version"}, {"--once"}, {"--json"}, {"--metrics"}, {"--top", "1"},
		{"--usage", "1"}, {"--check-config"}, {"--check-baseline", "--baseline", base}, {"--diff", snap, snap},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		cmd := exec.CommandContext(ctx, binPath, args...)
		cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+cfg)
		cmd.Stdout = full
		var stderr strings.Builder
		cmd.Stderr = &stderr
		err := cmd.Run()
		cancel()

		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if !strings.Contains(stderr.String(), "writing output") {
			t.Errorf("%v: exit %d, and the failed write was not reported (stderr %q)", args, code, stderr.String())
		}
		if code == 0 {
			t.Errorf("%v exited 0 although its output could not be written", args)
		}
	}
}
