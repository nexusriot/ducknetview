package probe

import (
	"net"
	"sort"
)

// SourceCount is how many inbound connections one remote address, or one
// subnet, holds to a listener.
type SourceCount struct {
	Addr        string // a bare IP, or a CIDR for a subnet
	Conns       int    // in any state: a flood shows as handshakes and teardowns
	Established int
	Addrs       int // distinct addresses: 1 for an address, more for a subnet
}

// ListenerID is what SourcesByListener keys its result by: a listener's
// namespace and normalized address. Rows that share an address (SO_REUSEPORT,
// a master and its workers) share one entry, as they share one count.
func ListenerID(p ListenPort) string {
	return p.NetNS + "|" + normalizeHostPort(p.Local)
}

// SourcesByListener groups every inbound TCP connection by the listener that
// accepted it and the remote address it came from. Each listener's sources are
// sorted busiest first. It matches connections to listeners exactly as
// ClassifyDirections does, so the totals agree with the CLIENTS column.
func SourcesByListener(ports []ListenPort, conns []Conn) map[string][]SourceCount {
	idx := inboundListeners(ports, conns)
	tally := map[string]map[string]*SourceCount{}
	for i, li := range idx {
		if li < 0 {
			continue
		}
		id := ListenerID(ports[li])
		if tally[id] == nil {
			tally[id] = map[string]*SourceCount{}
		}
		ip, _ := SplitHostPort(conns[i].Remote)
		if p := net.ParseIP(ip); p != nil {
			if v4 := p.To4(); v4 != nil {
				ip = v4.String() // a v4-mapped peer is the same peer
			}
		}
		sc := tally[id][ip]
		if sc == nil {
			sc = &SourceCount{Addr: ip, Addrs: 1}
			tally[id][ip] = sc
		}
		sc.Conns++
		if conns[i].State == "ESTABLISHED" {
			sc.Established++
		}
	}

	out := make(map[string][]SourceCount, len(tally))
	for id, m := range tally {
		list := make([]SourceCount, 0, len(m))
		for _, sc := range m {
			list = append(list, *sc)
		}
		sortSources(list)
		out[id] = list
	}
	return out
}

// TopSubnets folds sources into their /24 (IPv4) or /64 (IPv6), busiest
// first: one scanner rotating through a block holds a connection or two from
// each address, and is only visible as a crowd. Addresses that do not parse
// are left out.
func TopSubnets(sources []SourceCount) []SourceCount {
	m := map[string]*SourceCount{}
	for _, s := range sources {
		ip := net.ParseIP(s.Addr)
		if ip == nil {
			continue
		}
		var n *net.IPNet
		if v4 := ip.To4(); v4 != nil {
			n = &net.IPNet{IP: v4.Mask(net.CIDRMask(24, 32)), Mask: net.CIDRMask(24, 32)}
		} else {
			n = &net.IPNet{IP: ip.Mask(net.CIDRMask(64, 128)), Mask: net.CIDRMask(64, 128)}
		}
		k := n.String()
		sc := m[k]
		if sc == nil {
			sc = &SourceCount{Addr: k}
			m[k] = sc
		}
		sc.Conns += s.Conns
		sc.Established += s.Established
		sc.Addrs += s.Addrs
	}
	out := make([]SourceCount, 0, len(m))
	for _, sc := range m {
		out = append(out, *sc)
	}
	sortSources(out)
	return out
}

func sortSources(s []SourceCount) {
	sort.Slice(s, func(i, j int) bool {
		if s[i].Conns != s[j].Conns {
			return s[i].Conns > s[j].Conns
		}
		if s[i].Established != s[j].Established {
			return s[i].Established > s[j].Established
		}
		return s[i].Addr < s[j].Addr
	})
}
