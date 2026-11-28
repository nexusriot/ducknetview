package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/nexusriot/ducknetview/internal/probe"
)

// serverModel is a host serving one public service, with one client connected
// in and one connection of its own going out.
func serverModel() (Model, []probe.ListenPort, []probe.Conn) {
	m := eventsModel()
	m.w, m.h = 160, 48
	ports := []probe.ListenPort{{Proto: "tcp", Local: "0.0.0.0:443", PID: 5, Process: "nginx"}}
	conns := []probe.Conn{
		{Proto: "tcp", Local: "10.0.0.2:443", Remote: "203.0.113.9:51000", State: "ESTABLISHED", PID: 5, Process: "nginx"},
		{Proto: "tcp", Local: "10.0.0.2:41000", Remote: "198.51.100.7:443", State: "ESTABLISHED", PID: 6, Process: "curl"},
		{Proto: "udp", Local: "10.0.0.2:40000", Remote: "192.0.2.53:53", State: "NONE", PID: 7, Process: "resolved"},
	}
	return m, ports, conns
}

// The enumeration is classified on arrival, whatever produced it: a snapshot
// file or a remote host running an older version carries no directions.
func TestDirectionsClassifiedOnArrival(t *testing.T) {
	m, ports, conns := serverModel()
	m = feed(t, m, ports, conns)

	got := map[string]string{}
	for _, c := range m.conns {
		got[c.Process] = c.Direction
	}
	if got["nginx"] != probe.DirIn || got["curl"] != probe.DirOut || got["resolved"] != "" {
		t.Fatalf("directions = %v", got)
	}
	if m.ports[0].Clients != 1 {
		t.Errorf("nginx listener has %d clients, want 1", m.ports[0].Clients)
	}
}

// A peer connecting in is a client of a service, not a destination: on a P2P
// node they were two thirds of all new_destination events, each its own
// event. Only what this host reaches out to is reported.
func TestNewDestinationIsOutboundOnly(t *testing.T) {
	m, ports, _ := serverModel()
	m = feed(t, m, ports, nil) // the first poll is deliberately silent

	_, _, conns := serverModel()
	m = feed(t, m, ports, conns)

	var subjects []string
	for _, e := range m.events {
		if e.Kind == "new_destination" {
			subjects = append(subjects, e.Subject)
		}
	}
	// The UDP flow's direction is unknown, and an unknown is still reported:
	// suppressing it would be a guess in the quiet direction.
	got := strings.Join(sortedCopy(subjects), " ")
	if want := "192.0.2.53:53 198.51.100.7:443"; got != want {
		t.Errorf("new_destination subjects = %q, want %q (not the inbound 203.0.113.9)", got, want)
	}
}

func TestDirectionFilterAndColumn(t *testing.T) {
	m, ports, conns := serverModel()
	m = feed(t, m, ports, conns)
	m.activeTab = tabConns

	procs := func() []string {
		var out []string
		for _, c := range m.filteredConns() {
			out = append(out, c.Process)
		}
		return out
	}
	for _, want := range [][]string{{"curl", "nginx", "resolved"}, {"nginx"}, {"curl"}, {"curl", "nginx", "resolved"}} {
		got := procs()
		if strings.Join(sortedCopy(got), ",") != strings.Join(want, ",") {
			t.Errorf("filter %d (%s): rows %v, want %v", m.connDirFilter, dirFilterLabel(m.connDirFilter), got, want)
		}
		out, _ := m.Update(keyMsg("D"))
		m = out.(Model)
	}

	m.connDirFilter = 2
	if !strings.Contains(m.filterLabel(), "outbound") {
		t.Errorf("filter summary %q does not say outbound", m.filterLabel())
	}

	m.connDirFilter = 0
	text := stripANSI(m.renderConnsText())
	if !strings.Contains(text, "DIR") {
		t.Fatal("no DIR column header")
	}
	for _, line := range strings.Split(text, "\n") {
		switch {
		case strings.Contains(line, "nginx") && !strings.Contains(line, " in "):
			t.Errorf("nginx row does not say in: %q", line)
		case strings.Contains(line, "curl") && !strings.Contains(line, " out "):
			t.Errorf("curl row does not say out: %q", line)
		}
	}
}

func sortedCopy(s []string) []string {
	out := append([]string(nil), s...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// The filter is a quick filter like the others: it survives a restart and is
// part of a saved view.
func TestDirectionFilterPersists(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := NewModel().WithConfig()
	m.activeTab = tabConns
	out, _ := m.Update(keyMsg("D"))
	m = out.(Model)
	out, _ = m.Update(keyMsg("D"))
	m = out.(Model)

	if c, state := loadConfig(); state != configLoaded || c.ConnDirFilter != 2 {
		t.Fatalf("conn_dir_filter not saved: state=%v value=%d", state, c.ConnDirFilter)
	}
	if got := NewModel().WithConfig().connDirFilter; got != 2 {
		t.Errorf("restored filter = %d, want 2", got)
	}

	if msg, ok := m.saveView("egress"); !ok {
		t.Fatalf("saving the view: %s", msg)
	}
	m.connDirFilter = 0
	m2, ok := m.WithView("egress")
	if !ok || m2.connDirFilter != 2 {
		t.Errorf("view restored direction filter %d, want 2", m2.connDirFilter)
	}
}

func TestClientsColumnAndSort(t *testing.T) {
	m, ports, conns := serverModel()
	ports = append(ports, probe.ListenPort{Proto: "tcp", Local: "0.0.0.0:22", PID: 4, Process: "sshd"})
	m = feed(t, m, ports, conns)
	m.activeTab = tabPorts

	text := stripANSI(m.renderPortsText())
	if !strings.Contains(text, "CLIENTS") {
		t.Fatal("no CLIENTS column")
	}

	for i, c := range portsSortCols {
		if c == "clients" {
			m.portsSortCol = i
		}
	}
	m.portsSortDesc = true
	rows := m.filteredPorts()
	if rows[0].Process != "nginx" || rows[0].Clients != 1 {
		t.Errorf("busiest listener first: got %s with %d clients", rows[0].Process, rows[0].Clients)
	}
}

func TestDirectionMetrics(t *testing.T) {
	_, ports, conns := serverModel()
	ports = append(ports, probe.ListenPort{Proto: "tcp", Local: "0.0.0.0:443", PID: 8, Process: "nginx"}) // a worker
	probe.ClassifyDirections(ports, conns)
	out := FormatMetrics(probe.NetSnapshot{TakenAt: time.Now()}, probe.ConnInfo{Ports: ports, Conns: conns}, 0, false)

	for _, want := range []string{
		`ducknetview_connections_by_direction{direction="in"} 1`,
		`ducknetview_connections_by_direction{direction="out"} 1`,
		`ducknetview_connections_by_direction{direction="unknown"} 1`,
		`ducknetview_listener_clients{local="0.0.0.0:443",netns="",process="nginx"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s", want)
		}
	}
	// The worker shares the master's address and name: one series, or
	// Prometheus rejects the scrape as a duplicate.
	if n := strings.Count(out, `ducknetview_listener_clients{local="0.0.0.0:443"`); n != 1 {
		t.Errorf("%d listener_clients series for one address", n)
	}
}

// The detail overlay of a live connection spells the direction out, and the
// listener's says how many clients it serves.
func TestDirectionInDetail(t *testing.T) {
	m, ports, conns := serverModel()
	m = feed(t, m, ports, conns)

	m.activeTab = tabConns
	m.connDirFilter = 1 // just the inbound nginx row
	text, ok := m.detailContent()
	if !ok || !strings.Contains(stripANSI(text), "Direction") || !strings.Contains(stripANSI(text), "inbound") {
		t.Errorf("connection detail does not give the direction:\n%s", stripANSI(text))
	}

	m.activeTab = tabPorts
	text, ok = m.detailContent()
	if !ok || !strings.Contains(stripANSI(text), "1 established") {
		t.Errorf("listener detail does not give its clients:\n%s", stripANSI(text))
	}
}

// Only one owner of an SO_REUSEPORT group can be named, so the detail says
// that there are others — the way a process quietly taking a share of a
// service's connections would otherwise go unseen.
func TestListenerDetailFlagsASharedAddress(t *testing.T) {
	m, ports, conns := serverModel()
	ports[0].Sockets = 3
	m = feed(t, m, ports, conns)
	m.activeTab = tabPorts
	text, ok := m.detailContent()
	if !ok || !strings.Contains(stripANSI(text), "3 listening sockets share this address") {
		t.Errorf("a shared address is not flagged in the listener detail:\n%s", stripANSI(text))
	}

	ports[0].Sockets = 0
	m = feed(t, m, ports, conns)
	if text, _ := m.detailContent(); strings.Contains(stripANSI(text), "share this address") {
		t.Errorf("an unshared listener claims to be shared:\n%s", stripANSI(text))
	}
}
