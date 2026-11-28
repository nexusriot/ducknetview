package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nexusriot/ducknetview/internal/probe"
)

// A daemon draws nothing, so it must not spend a poll laying out tables: that
// was half its CPU on a busy host.
func TestHeadlessSkipsRendering(t *testing.T) {
	m, ports, conns := serverModel()
	m.headless = true
	m = feed(t, m, ports, conns)
	if m.connsText != "" || m.portsText != "" {
		t.Error("a headless poll rendered the tables")
	}
	if v := m.View(); v != "" {
		t.Errorf("a headless View built a %d-byte frame", len(v))
	}
	// ... while what the daemon is for still happens.
	if len(m.conns) != 3 || m.ports[0].Clients != 1 {
		t.Error("the poll itself was skipped")
	}

	m, ports, conns = serverModel()
	m = feed(t, m, ports, conns)
	if m.connsText == "" {
		t.Error("the TUI no longer renders its tables")
	}
}

// Snapshots written before IPv6 was bracketed are read in today's form, so
// --diff against a new one does not report every IPv6 socket as replaced.
func TestOldIPv6SnapshotIsCanonicalized(t *testing.T) {
	old := Snapshot{
		Hostname: "h",
		Ports:    []probe.ListenPort{{Proto: "tcp", Local: ":::22", Process: "sshd"}},
		Connections: []probe.Conn{
			{Proto: "tcp", Local: "2001:db8::2:22", Remote: "2001:db8::9:50000", State: "ESTABLISHED", Process: "sshd"},
		},
	}
	b, _ := json.Marshal(old)
	s, err := decodeSnapshot(b)
	if err != nil {
		t.Fatal(err)
	}
	if s.Ports[0].Local != "[::]:22" || s.Connections[0].Remote != "[2001:db8::9]:50000" {
		t.Errorf("addresses not canonicalized: %s %s", s.Ports[0].Local, s.Connections[0].Remote)
	}
	if s.Connections[0].Direction != probe.DirIn {
		t.Errorf("direction %q: the old snapshot's connection was not matched to its listener", s.Connections[0].Direction)
	}

	cur := Snapshot{
		Hostname: "h",
		Ports:    []probe.ListenPort{{Proto: "tcp", Local: "[::]:22", Process: "sshd"}},
	}
	if d := DiffSnapshots(s, cur); len(d.ListenersAdded) > 0 || len(d.ListenersRemoved) > 0 {
		t.Errorf("diff of the same listener across formats: %s", FormatDiff(d))
	}
}

// A baseline saved before the change holds "tcp|:::22"; after an upgrade the
// same listener must still be in it.
func TestOldIPv6BaselineStillMatches(t *testing.T) {
	ports := []probe.ListenPort{{Proto: "tcp", Local: "[::]:22", Process: "sshd"}}
	if off := compareBaseline([]string{"tcp|:::22"}, ports); len(off) != 0 {
		t.Errorf("listener off an old-format baseline: %+v", off)
	}

	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	p, err := configPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"baseline": ["tcp|:::22", "tcp|[::]:22"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m := NewModel().WithConfig()
	if m.offBaseline(ports[0]) {
		t.Error("the TUI reads an old-format baseline as not containing [::]:22")
	}
	if len(m.baselineRaw) != 1 {
		t.Errorf("baseline keys %v: the old and new forms of one listener should collapse", m.baselineRaw)
	}
}

// The filters, reverse DNS and scope all work on the bare address inside the
// brackets.
func TestBracketedAddressesInTheUI(t *testing.T) {
	if got := stripPort("[2001:db8::9]:443"); got != "2001:db8::9" {
		t.Errorf("stripPort = %q", got)
	}
	if got := portOf("[2001:db8::9]:443"); got != 443 {
		t.Errorf("portOf = %d", got)
	}

	m := eventsModel()
	m.connsRevDNS = true
	m.dnsCache = map[string]string{"2001:db8::9": "peer.example"}
	if got := m.dnsDisplay("[2001:db8::9]:443"); got != "peer.example:443" {
		t.Errorf("dnsDisplay = %q", got)
	}

	m.ipVerFilter = 2
	if !m.passIPVerFilter("[2001:db8::9]:443") || m.passIPVerFilter("192.0.2.1:443") {
		t.Error("the IPv6 filter does not see through the brackets")
	}
}

func sourcesModel() (Model, []probe.ListenPort, []probe.Conn) {
	m, ports, _ := serverModel()
	var conns []probe.Conn
	add := func(remote, state string) {
		conns = append(conns, probe.Conn{Proto: "tcp", Local: "10.0.0.2:443", Remote: remote, State: state, PID: 5, Process: "nginx"})
	}
	for i := 0; i < 7; i++ {
		add(fmt.Sprintf("203.0.113.9:%d", 40000+i), "ESTABLISHED")
	}
	add("203.0.113.9:39999", "SYN_RECV")
	for i := 1; i <= 4; i++ {
		add(fmt.Sprintf("198.51.100.%d:5000", i), "ESTABLISHED")
	}
	return m, ports, conns
}

// The listener detail answers "who is connected to this?", busiest first, and
// gathers a block of addresses into its subnet.
func TestListenerDetailShowsSources(t *testing.T) {
	m, ports, conns := sourcesModel()
	m = feed(t, m, ports, conns)
	m.activeTab = tabPorts
	m.dnsCache = map[string]string{"203.0.113.9": "scanner.example"}

	text, ok := m.detailContent()
	text = stripANSI(text)
	if !ok || !strings.Contains(text, "Top sources") {
		t.Fatalf("no sources in the listener detail:\n%s", text)
	}
	if !strings.Contains(text, "12 inbound connections from 5 addresses") {
		t.Errorf("summary missing:\n%s", text)
	}
	lines := strings.Split(text, "\n")
	first := ""
	for i, l := range lines {
		if strings.Contains(l, "Top sources") && i+1 < len(lines) {
			first = lines[i+1]
		}
	}
	if !strings.Contains(first, "203.0.113.9") || !strings.Contains(first, " 8 ") ||
		!strings.Contains(first, "7 est") || !strings.Contains(first, "scanner.example") {
		t.Errorf("busiest source line = %q", first)
	}
	if !strings.Contains(text, "198.51.100.0/24") || !strings.Contains(text, "from 4 addresses") {
		t.Errorf("the 198.51.100.0/24 crowd is not gathered:\n%s", text)
	}
	if strings.Contains(text, "203.0.113.0/24") {
		t.Error("a subnet of one address is listed as a crowd")
	}
}

func TestSourceMetrics(t *testing.T) {
	_, ports, conns := sourcesModel()
	// The same service in a container: same address and name, other netns.
	ports = append(ports, probe.ListenPort{Proto: "tcp", Local: "0.0.0.0:443", Process: "nginx", NetNS: "web"})
	conns = append(conns,
		probe.Conn{Proto: "tcp", Local: "172.17.0.2:443", Remote: "192.0.2.50:1", State: "ESTABLISHED", NetNS: "web"},
		probe.Conn{Proto: "tcp", Local: "172.17.0.2:443", Remote: "192.0.2.50:2", State: "ESTABLISHED", NetNS: "web"},
	)
	probe.ClassifyDirections(ports, conns)
	out := FormatMetrics(probe.NetSnapshot{TakenAt: time.Now()}, probe.ConnInfo{Ports: ports, Conns: conns}, 0, false)

	for _, want := range []string{
		`ducknetview_listener_source_connections{local="0.0.0.0:443",netns="",process="nginx",source="203.0.113.9"} 8`,
		`ducknetview_listener_source_connections{local="0.0.0.0:443",netns="web",process="nginx",source="192.0.2.50"} 2`,
		`ducknetview_listener_clients{local="0.0.0.0:443",netns="",process="nginx"} 11`,
		`ducknetview_listener_clients{local="0.0.0.0:443",netns="web",process="nginx"} 2`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s", want)
		}
	}
	// One connection is an ordinary visitor, not a series of its own.
	if strings.Contains(out, `source="198.51.100.`) {
		t.Error("single-connection sources are exported")
	}
	if n := strings.Count(out, "# TYPE ducknetview_listener_source_connections"); n != 1 {
		t.Errorf("%d TYPE lines", n)
	}
}

// The per-listener list is capped, however many sources there are.
func TestSourceMetricsAreCapped(t *testing.T) {
	ports := []probe.ListenPort{{Proto: "tcp", Local: "0.0.0.0:22", Process: "sshd"}}
	var conns []probe.Conn
	for i := 1; i <= 20; i++ {
		for j := 0; j < 3; j++ {
			conns = append(conns, probe.Conn{Proto: "tcp", Local: "10.0.0.2:22",
				Remote: fmt.Sprintf("203.0.113.%d:%d", i, 1000+j), State: "ESTABLISHED"})
		}
	}
	probe.ClassifyDirections(ports, conns)
	out := FormatMetrics(probe.NetSnapshot{TakenAt: time.Now()}, probe.ConnInfo{Ports: ports, Conns: conns}, 0, false)
	if n := strings.Count(out, "ducknetview_listener_source_connections{"); n != topSourcesMetric {
		t.Errorf("%d source series, want %d", n, topSourcesMetric)
	}
}
