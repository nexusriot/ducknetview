package probe

import "net"

// Direction values for Conn.Direction.
const (
	// DirIn is a connection a peer opened to one of this host's listeners.
	DirIn = "in"
	// DirOut is a connection this host opened to a peer.
	DirOut = "out"
)

// ClassifyDirections tells inbound TCP connections from outbound ones and
// counts each listener's clients. A TCP connection is inbound when its local
// endpoint is a listener's address in the same network namespace: the kernel
// hands accepted sockets the listener's port, while a connect() gets an
// ephemeral one. UDP has no accept, so its direction stays unknown ("").
//
// It overwrites Direction and Clients, so calling it again on the same data,
// or on a snapshot that already carries them, is harmless.
func ClassifyDirections(ports []ListenPort, conns []Conn) {
	idx := inboundListeners(ports, conns)

	// Several rows can stand for one address (SO_REUSEPORT, or a socket
	// shared by a master and its workers); they all report the same count.
	clients := make(map[string]int)
	for i := range conns {
		c := &conns[i]
		switch {
		case c.Proto != "tcp":
			c.Direction = ""
		case idx[i] < 0:
			c.Direction = DirOut
		default:
			c.Direction = DirIn
			// A handshake or a teardown is not a client being served.
			if c.State == "ESTABLISHED" {
				clients[ListenerID(ports[idx[i]])]++
			}
		}
	}

	for i := range ports {
		ports[i].Clients = 0
		if ports[i].Proto == "tcp" {
			ports[i].Clients = clients[ListenerID(ports[i])]
		}
	}
}

// inboundListeners returns, for each connection, the index of the listener in
// ports that accepted it, or -1 for a connection this host opened and for
// anything that is not TCP.
func inboundListeners(ports []ListenPort, conns []Conn) []int {
	type key struct {
		netns string
		port  int
	}
	byPort := make(map[key][]int, len(ports))
	for i := range ports {
		if ports[i].Proto != "tcp" {
			continue
		}
		_, port := SplitHostPort(ports[i].Local)
		if port == 0 {
			continue
		}
		k := key{ports[i].NetNS, port}
		byPort[k] = append(byPort[k], i)
	}

	out := make([]int, len(conns))
	for i := range conns {
		out[i] = -1
		if conns[i].Proto != "tcp" {
			continue
		}
		host, port := SplitHostPort(conns[i].Local)
		out[i] = matchListener(ports, byPort[key{conns[i].NetNS, port}], host)
	}
	return out
}

// matchListener picks the listener among candidates that accepted a socket
// whose local address is host: one bound to exactly that address wins over a
// wildcard, as it does in the kernel. It returns -1 when none matches.
func matchListener(ports []ListenPort, candidates []int, host string) int {
	if len(candidates) == 0 {
		return -1
	}
	ip := net.ParseIP(host)
	v4 := ip != nil && ip.To4() != nil
	wildcard := -1
	for _, i := range candidates {
		lhost, _ := SplitHostPort(ports[i].Local)
		lip := net.ParseIP(lhost)
		switch {
		case lip == nil:
			continue
		case ip != nil && lip.Equal(ip): // Equal treats ::ffff:a.b.c.d as a.b.c.d
			return i
		case lip.IsUnspecified():
			// 0.0.0.0 accepts IPv4 only; :: accepts both unless IPV6_V6ONLY,
			// which the socket table does not show, so it is taken to.
			if lip.To4() == nil || v4 {
				if wildcard < 0 {
					wildcard = i
				}
			}
		}
	}
	return wildcard
}
