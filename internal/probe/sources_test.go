package probe

import (
	"net"
	"strings"
	"testing"

	gnet "github.com/shirou/gopsutil/v4/net"
)

func TestEndpointFormat(t *testing.T) {
	for _, tc := range []struct {
		host string
		port int
		want string
	}{
		{"10.0.0.1", 22, "10.0.0.1:22"},
		{"::", 22, "[::]:22"},
		{"::1", 8080, "[::1]:8080"},
		{"2001:db8::1", 443, "[2001:db8::1]:443"},
	} {
		got := JoinHostPort(tc.host, tc.port)
		if got != tc.want {
			t.Errorf("JoinHostPort(%q, %d) = %q, want %q", tc.host, tc.port, got, tc.want)
		}
		if h, p := SplitHostPort(got); h != tc.host || p != tc.port {
			t.Errorf("SplitHostPort(%q) = %q, %d", got, h, p)
		}
	}

	// The unbracketed form older versions wrote still reads, by its last
	// colon, and is rewritten into today's.
	for in, want := range map[string]string{
		":::22":          "[::]:22",
		"::1:8080":       "[::1]:8080",
		"2001:db8::1:53": "[2001:db8::1]:53",
		"[::1]:8080":     "[::1]:8080",
		"10.0.0.1:22":    "10.0.0.1:22",
		"":               "",
		"*:*":            "*:*", // not an endpoint at all: left alone
	} {
		if got := CanonicalHostPort(in); got != want {
			t.Errorf("CanonicalHostPort(%q) = %q, want %q", in, got, want)
		}
	}
	if h, p := SplitHostPort("[::1]"); h != "::1" || p != 0 {
		t.Errorf("SplitHostPort([::1]) = %q, %d", h, p)
	}
}

// Every endpoint the collector writes is in the bracketed form, and the
// kernel counters still find their sockets: the sock_diag side keys by the
// same normalization.
func TestCollectorBracketsIPv6(t *testing.T) {
	b := &connBuilder{
		nameOf: func(int32) string { return "" }, userOf: func(int32) string { return "" },
		procMap: map[int32]*ProcNet{},
	}
	b.add([]gnet.ConnectionStat{
		{Type: 1, Status: "LISTEN", Laddr: gnet.Addr{IP: "::", Port: 22}},
		{Type: 1, Status: "ESTABLISHED", Laddr: gnet.Addr{IP: "2001:db8::2", Port: 22}, Raddr: gnet.Addr{IP: "2001:db8::9", Port: 50000}},
	}, "")
	if b.ports[0].Local != "[::]:22" {
		t.Errorf("listener Local = %q", b.ports[0].Local)
	}
	c := b.conns[0]
	if c.Local != "[2001:db8::2]:22" || c.Remote != "[2001:db8::9]:50000" {
		t.Errorf("conn = %s → %s", c.Local, c.Remote)
	}

	stats := map[string]SockStat{SockKey("2001:db8::2:22", "2001:db8::9:50000"): {TxBytes: 7}}
	attachSockStats(b.conns, stats)
	if b.conns[0].TxBytes != 7 {
		t.Error("sock_diag counters no longer match a bracketed endpoint")
	}
}

func TestCanonicalAddrs(t *testing.T) {
	ports := []ListenPort{{Proto: "tcp", Local: ":::22", Published: "::1:8080"}}
	conns := []Conn{{Proto: "tcp", Local: "2001:db8::2:22", Remote: "2001:db8::9:50000"}}
	CanonicalAddrs(ports, conns)
	CanonicalAddrs(ports, conns) // idempotent
	if ports[0].Local != "[::]:22" || ports[0].Published != "[::1]:8080" ||
		conns[0].Local != "[2001:db8::2]:22" || conns[0].Remote != "[2001:db8::9]:50000" {
		t.Errorf("got %+v %+v", ports[0], conns[0])
	}
}

func TestSourcesByListener(t *testing.T) {
	ports := []ListenPort{
		{Proto: "tcp", Local: "0.0.0.0:22", Process: "sshd"},
		{Proto: "tcp", Local: "[::]:443", Process: "nginx"},
		{Proto: "tcp", Local: "[::]:443", Process: "nginx"}, // a worker on the same address
	}
	conn := func(local, remote, state string) Conn {
		return Conn{Proto: "tcp", Local: local, Remote: remote, State: state}
	}
	conns := []Conn{
		conn("10.0.0.2:22", "203.0.113.9:1001", "ESTABLISHED"),
		conn("10.0.0.2:22", "203.0.113.9:1002", "SYN_RECV"),
		conn("10.0.0.2:22", "203.0.113.9:1003", "ESTABLISHED"),
		conn("10.0.0.2:22", "198.51.100.1:1000", "ESTABLISHED"),
		// A v4 client of the dual-stack listener, seen through a mapped address.
		conn("[::ffff:10.0.0.2]:443", "[::ffff:192.0.2.7]:2000", "ESTABLISHED"),
		conn("[2001:db8::2]:443", "[2001:db8::9]:2001", "ESTABLISHED"),
		// Outbound: this host's own connection to someone's port 22.
		conn("10.0.0.2:41000", "203.0.113.9:22", "ESTABLISHED"),
		{Proto: "udp", Local: "10.0.0.2:22", Remote: "203.0.113.9:53"},
	}

	got := SourcesByListener(ports, conns)
	ssh := got[ListenerID(ports[0])]
	if len(ssh) != 2 || ssh[0] != (SourceCount{Addr: "203.0.113.9", Conns: 3, Established: 2, Addrs: 1}) ||
		ssh[1].Addr != "198.51.100.1" {
		t.Errorf("sshd sources = %+v", ssh)
	}
	web := got[ListenerID(ports[1])]
	if len(web) != 2 || web[0].Addr != "192.0.2.7" && web[1].Addr != "192.0.2.7" {
		t.Errorf("nginx sources = %+v (the mapped peer should read as 192.0.2.7)", web)
	}
	if len(got) != 2 {
		t.Errorf("%d listeners have sources, want 2 (the workers share one)", len(got))
	}

	// The totals agree with the CLIENTS column.
	ClassifyDirections(ports, conns)
	est := 0
	for _, s := range ssh {
		est += s.Established
	}
	if est != ports[0].Clients {
		t.Errorf("sources say %d established, CLIENTS says %d", est, ports[0].Clients)
	}
}

func TestTopSubnets(t *testing.T) {
	var sources []SourceCount
	for i := 1; i <= 6; i++ {
		sources = append(sources, SourceCount{Addr: "203.0.113." + string(rune('0'+i)), Conns: 1, Established: 1, Addrs: 1})
	}
	sources = append(sources,
		SourceCount{Addr: "198.51.100.1", Conns: 4, Addrs: 1},
		SourceCount{Addr: "2001:db8:0:1::5", Conns: 1, Addrs: 1},
		SourceCount{Addr: "2001:db8:0:1::6", Conns: 1, Addrs: 1},
		SourceCount{Addr: "not-an-ip", Conns: 9, Addrs: 1},
	)
	got := TopSubnets(sources)
	want := []SourceCount{
		{Addr: "203.0.113.0/24", Conns: 6, Established: 6, Addrs: 6},
		{Addr: "198.51.100.0/24", Conns: 4, Addrs: 1},
		{Addr: "2001:db8:0:1::/64", Conns: 2, Addrs: 2},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("subnet %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	for _, s := range got {
		if _, _, err := net.ParseCIDR(s.Addr); err != nil || strings.Contains(s.Addr, "not") {
			t.Errorf("bad subnet %q", s.Addr)
		}
	}
}
