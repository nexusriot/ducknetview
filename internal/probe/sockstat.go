package probe

import (
	"net"
	"strconv"
	"strings"
	"time"
)

// SockStat holds the kernel's per-socket byte counters and smoothed round-trip
// time for one TCP connection. Counters are cumulative for the life of the
// socket; callers derive rates by diffing consecutive samples.
type SockStat struct {
	TxBytes uint64 // bytes acknowledged by the peer (tcpi_bytes_acked)
	RxBytes uint64 // bytes received from the peer (tcpi_bytes_received)
	RTT     time.Duration
	MinRTT  time.Duration // best RTT seen on this socket (tcpi_min_rtt)

	// Retrans is the socket's lifetime retransmit count (tcpi_total_retrans).
	// Together with the queues it separates "the network is bad" from "the
	// peer is slow": retransmits mean loss, a stuck send queue means the peer
	// (or the path) is not accepting data as fast as we produce it.
	Retrans uint32
	RecvQ   uint32
	SendQ   uint32

	// Sockets is set only on a listening socket's entry: how many listening
	// sockets the kernel reports on that address. More than one is an
	// SO_REUSEPORT group, which the enumeration the rest of the tool is built
	// on reports as a single row.
	Sockets uint32
}

// SplitHostPort splits an "ip:port" endpoint. IPv6 is bracketed, "[::1]:443",
// as JoinHostPort writes it; the unbracketed "::1:443" that versions before
// 0.x wrote (and older snapshots still carry) is read too, by its last colon.
// The host is returned without brackets. The port is 0 when absent or
// unparseable.
func SplitHostPort(hp string) (string, int) {
	if strings.HasPrefix(hp, "[") {
		end := strings.IndexByte(hp, ']')
		if end < 0 {
			return hp, 0
		}
		host, rest := hp[1:end], hp[end+1:]
		if !strings.HasPrefix(rest, ":") {
			return host, 0
		}
		port, err := strconv.Atoi(rest[1:])
		if err != nil {
			return host, 0
		}
		return host, port
	}
	i := strings.LastIndex(hp, ":")
	if i < 0 {
		return hp, 0
	}
	port, err := strconv.Atoi(hp[i+1:])
	if err != nil {
		return hp[:i], 0
	}
	return hp[:i], port
}

// JoinHostPort writes an endpoint, bracketing an IPv6 host. Unbracketed,
// "::1:8080" could be ::1 port 8080 or ::1:8080 with the port missing, and
// ":::22" is unreadable at a glance.
func JoinHostPort(host string, port int) string {
	if strings.IndexByte(host, ':') >= 0 {
		return "[" + host + "]:" + strconv.Itoa(port)
	}
	return host + ":" + strconv.Itoa(port)
}

// CanonicalHostPort rewrites an endpoint in the old unbracketed IPv6 form as
// JoinHostPort writes it. Anything already canonical, and anything that is
// not an endpoint at all, comes back unchanged.
func CanonicalHostPort(hp string) string {
	if hp == "" || hp[0] == '[' || strings.Count(hp, ":") < 2 {
		return hp
	}
	host, port := SplitHostPort(hp)
	if net.ParseIP(host) == nil {
		return hp
	}
	return JoinHostPort(host, port)
}

// CanonicalAddrs rewrites every endpoint in an enumeration with
// CanonicalHostPort, so a snapshot or a remote host from an older version
// keys, matches and displays exactly like a live one. Cheap when there is
// nothing to do, and idempotent.
func CanonicalAddrs(ports []ListenPort, conns []Conn) {
	for i := range ports {
		ports[i].Local = CanonicalHostPort(ports[i].Local)
		ports[i].Published = CanonicalHostPort(ports[i].Published)
	}
	for i := range conns {
		conns[i].Local = CanonicalHostPort(conns[i].Local)
		conns[i].Remote = CanonicalHostPort(conns[i].Remote)
	}
}

// normalizeHostPort canonicalizes an "ip:port" pair so that the same socket
// keys identically whether it came from gopsutil's /proc parsing or from
// netlink. IPv4-mapped IPv6 addresses collapse to their IPv4 form; addresses
// that don't parse are passed through unchanged.
func normalizeHostPort(hp string) string {
	host, port := SplitHostPort(hp)
	if ip := net.ParseIP(host); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			host = v4.String()
		} else {
			host = ip.String()
		}
	}
	return JoinHostPort(host, port)
}

// SockKey is the lookup key for a connection's kernel counters, built from its
// local and remote "ip:port" endpoints.
func SockKey(local, remote string) string {
	return normalizeHostPort(local) + "|" + normalizeHostPort(remote)
}

// ListenKey is the lookup key for a listening socket's queue counters. It is
// kept apart from SockKey because a listener has no peer: keyed by a zero
// remote it would differ between families ("0.0.0.0:0" vs "::0") for no
// benefit.
func ListenKey(local string) string {
	return "listen|" + normalizeHostPort(local)
}
