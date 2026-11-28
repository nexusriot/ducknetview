package probe

import "testing"

func TestClassifyDirections(t *testing.T) {
	ports := []ListenPort{
		{Proto: "tcp", Local: "0.0.0.0:22"},
		{Proto: "tcp", Local: ":::22"}, // the IPv6 sibling of the same service
		{Proto: "tcp", Local: "127.0.0.1:5432"},
		{Proto: "tcp", Local: "10.0.0.5:8080"},
		{Proto: "tcp", Local: "0.0.0.0:8080"}, // the exact address wins over this
		{Proto: "tcp", Local: "0.0.0.0:80", NetNS: "abc123"},
		{Proto: "udp", Local: "0.0.0.0:53"},
	}
	conns := []Conn{
		{Proto: "tcp", Local: "10.0.0.5:22", Remote: "8.8.8.8:50000", State: "ESTABLISHED"},                   // 0 in
		{Proto: "tcp", Local: "10.0.0.5:22", Remote: "9.9.9.9:50001", State: "TIME_WAIT"},                     // 1 in, not a client
		{Proto: "tcp", Local: "fe80::1:22", Remote: "fe80::2:40000", State: "ESTABLISHED"},                    // 2 in via ::
		{Proto: "tcp", Local: "::ffff:10.0.0.5:22", Remote: "::ffff:1.1.1.1:3", State: "ESTABLISHED"},         // 3 in, mapped
		{Proto: "tcp", Local: "10.0.0.5:41000", Remote: "1.1.1.1:443", State: "ESTABLISHED"},                  // 4 out
		{Proto: "tcp", Local: "127.0.0.1:60000", Remote: "127.0.0.1:5432", State: "ESTABLISHED"},              // 5 out (client side)
		{Proto: "tcp", Local: "127.0.0.1:5432", Remote: "127.0.0.1:60000", State: "ESTABLISHED"},              // 6 in (server side)
		{Proto: "tcp", Local: "10.0.0.6:5432", Remote: "2.2.2.2:1", State: "ESTABLISHED"},                     // 7 out: 5432 is loopback-only
		{Proto: "tcp", Local: "10.0.0.5:8080", Remote: "3.3.3.3:1", State: "ESTABLISHED"},                     // 8 in, exact listener
		{Proto: "tcp", Local: "172.17.0.2:80", Remote: "172.17.0.1:5", State: "ESTABLISHED", NetNS: "abc123"}, // 9 in, container
		{Proto: "tcp", Local: "10.0.0.5:80", Remote: "4.4.4.4:1", State: "ESTABLISHED"},                       // 10 out: 80 listens only in the container
		{Proto: "udp", Local: "10.0.0.5:53", Remote: "5.5.5.5:1", State: "NONE"},                              // 11 unknown
	}
	ClassifyDirections(ports, conns)

	want := []string{DirIn, DirIn, DirIn, DirIn, DirOut, DirOut, DirIn, DirOut, DirIn, DirIn, DirOut, ""}
	for i, w := range want {
		if conns[i].Direction != w {
			t.Errorf("conn %d (%s → %s): direction %q, want %q", i, conns[i].Local, conns[i].Remote, conns[i].Direction, w)
		}
	}

	clients := map[string]int{}
	for _, p := range ports {
		clients[p.NetNS+"|"+p.Local] = p.Clients
	}
	for k, w := range map[string]int{
		"|0.0.0.0:22":       2, // conns 0 and 3; 1 is TIME_WAIT
		"|:::22":            1, // conn 2
		"|127.0.0.1:5432":   1,
		"|10.0.0.5:8080":    1,
		"|0.0.0.0:8080":     0, // the exact listener took it
		"abc123|0.0.0.0:80": 1,
		"|0.0.0.0:53":       0,
	} {
		if clients[k] != w {
			t.Errorf("listener %s: %d clients, want %d", k, clients[k], w)
		}
	}

	// Idempotent: a second pass (a snapshot re-classified on load) must not
	// double the counts.
	ClassifyDirections(ports, conns)
	if ports[0].Clients != 2 {
		t.Errorf("re-classifying changed the count to %d", ports[0].Clients)
	}
}

// Rows standing for one address (SO_REUSEPORT, or nginx's master and workers)
// all carry the count, rather than the first row getting it and the rest 0.
func TestClassifyDirectionsSharedListener(t *testing.T) {
	ports := []ListenPort{
		{Proto: "tcp", Local: "0.0.0.0:443", PID: 10},
		{Proto: "tcp", Local: "0.0.0.0:443", PID: 11},
	}
	conns := []Conn{
		{Proto: "tcp", Local: "10.0.0.5:443", Remote: "8.8.8.8:1", State: "ESTABLISHED"},
		{Proto: "tcp", Local: "10.0.0.5:443", Remote: "8.8.8.8:2", State: "ESTABLISHED"},
	}
	ClassifyDirections(ports, conns)
	if ports[0].Clients != 2 || ports[1].Clients != 2 {
		t.Errorf("clients = %d, %d; want 2 on both rows", ports[0].Clients, ports[1].Clients)
	}
}

// The rule is read off the sockets: an accepted socket carries its listener's
// port, a connect() gets an ephemeral one. The README says what fools it, and
// this pins that statement to the behaviour: an outbound connection bound to a
// listener's own port (NAT hole-punching, some peer-to-peer software) looks
// exactly like an accepted one at the socket table, and is reported as inbound.
// If this ever starts failing, the README sentence about it has to go too.
func TestDirectionIsFooledByAnOutboundSocketBoundToAListenerPort(t *testing.T) {
	ports := []ListenPort{{Proto: "tcp", Local: "0.0.0.0:29711"}}
	conns := []Conn{
		{Proto: "tcp", Local: "10.0.0.5:29711", Remote: "1.2.3.4:5000", State: "ESTABLISHED"}, // really opened by connect()
		{Proto: "tcp", Local: "10.0.0.5:44444", Remote: "1.2.3.4:5001", State: "ESTABLISHED"}, // an ordinary outbound
	}
	ClassifyDirections(ports, conns)
	if conns[0].Direction != DirIn {
		t.Errorf("a socket on the listener's port is classified %q; the documented limitation is that it reads as %q", conns[0].Direction, DirIn)
	}
	if conns[1].Direction != DirOut {
		t.Errorf("an ordinary outbound is %q, want %q", conns[1].Direction, DirOut)
	}
}
