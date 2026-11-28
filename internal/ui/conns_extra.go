package ui

import (
	"context"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/nexusriot/ducknetview/internal/probe"
)

// dnsMsg is the result of a single reverse-DNS lookup.
type dnsMsg struct {
	ip   string
	name string
}

// dnsBatchMsg carries the results of one batch of reverse-DNS lookups.
type dnsBatchMsg struct {
	results []dnsMsg
}

const (
	// dnsBatchMax is how many addresses one batch resolves. The rest wait for
	// the next poll: a host with thousands of peers used to get one goroutine
	// and one DNS query per address at once, and each reply re-rendered the
	// whole table on the UI goroutine — minutes of a frozen TUI.
	dnsBatchMax = 64
	// dnsWorkers bounds the lookups in flight within a batch.
	dnsWorkers = 8
	// dnsTimeout bounds one lookup.
	dnsTimeout = 1500 * time.Millisecond
)

// lookupAddr is the resolver, a variable so tests need no network.
var lookupAddr = func(ctx context.Context, ip string) ([]string, error) {
	return net.DefaultResolver.LookupAddr(ctx, ip)
}

func resolveOne(ip string) dnsMsg {
	ctx, cancel := context.WithTimeout(context.Background(), dnsTimeout)
	defer cancel()
	names, err := lookupAddr(ctx, ip)
	if err != nil || len(names) == 0 {
		return dnsMsg{ip: ip, name: ""}
	}
	// A PTR record is chosen by whoever owns the address range.
	return dnsMsg{ip: ip, name: probe.SafeText(strings.TrimSuffix(names[0], "."))}
}

// lookupBatchCmd resolves ips with at most dnsWorkers lookups in flight and
// reports them all in one message, so the table is re-rendered once per batch
// rather than once per address.
func lookupBatchCmd(ips []string) tea.Cmd {
	return func() tea.Msg {
		out := make([]dnsMsg, len(ips))
		sem := make(chan struct{}, dnsWorkers)
		var wg sync.WaitGroup
		for i, ip := range ips {
			wg.Add(1)
			sem <- struct{}{}
			go func(i int, ip string) {
				defer func() { <-sem; wg.Done() }()
				out[i] = resolveOne(ip)
			}(i, ip)
		}
		wg.Wait()
		return dnsBatchMsg{results: out}
	}
}

// stripPort removes the port from an endpoint, leaving the bare IP (no
// brackets) that the DNS cache, the watchlist and IPScope are keyed by.
func stripPort(hp string) string {
	host, _ := probe.SplitHostPort(hp)
	return host
}

// kickConnLookups schedules reverse-DNS lookups for remote IPs in the current
// snapshot that haven't been tried yet: one batch of at most dnsBatchMax at a
// time, with the rest picked up on later polls once it returns. Idempotent.
func (m *Model) kickConnLookups() []tea.Cmd {
	if !m.connsRevDNS || m.dnsBusy {
		return nil
	}
	if m.dnsCache == nil {
		m.dnsCache = map[string]string{}
	}
	if m.dnsTried == nil {
		m.dnsTried = map[string]bool{}
	}
	var ips []string
	for _, c := range m.conns {
		if len(ips) >= dnsBatchMax {
			break
		}
		ip := stripPort(c.Remote)
		if ip == "" || ip == "0.0.0.0" || ip == "::" || m.dnsTried[ip] {
			continue
		}
		m.dnsTried[ip] = true
		ips = append(ips, ip)
	}
	if len(ips) == 0 {
		return nil
	}
	m.dnsBusy = true
	return []tea.Cmd{lookupBatchCmd(ips)}
}

// dnsCacheMax bounds the reverse-DNS caches. They are keyed by remote IP, so a
// day of browsing would otherwise add tens of thousands of entries that will
// never be looked up again.
const dnsCacheMax = 4096

// pruneDNSCache keeps the caches bounded by discarding entries for addresses
// that are no longer connected. Live addresses are kept, so the cache still
// does its job for everything on screen.
func (m *Model) pruneDNSCache(conns []probe.Conn) {
	if len(m.dnsCache) <= dnsCacheMax && len(m.dnsTried) <= dnsCacheMax {
		return
	}

	live := make(map[string]bool, len(conns))
	for _, c := range conns {
		live[stripPort(c.Remote)] = true
	}

	for ip := range m.dnsCache {
		if !live[ip] {
			delete(m.dnsCache, ip)
		}
	}
	for ip := range m.dnsTried {
		if !live[ip] {
			delete(m.dnsTried, ip)
		}
	}
}

// dnsDisplay returns the host portion to display for a remote "ip:port",
// substituting the resolved name when reverse-DNS is enabled and known.
func (m *Model) dnsDisplay(remote string) string {
	if !m.connsRevDNS || m.dnsCache == nil {
		return remote
	}
	ip, port := probe.SplitHostPort(remote)
	if name, ok := m.dnsCache[ip]; ok && name != "" {
		return name + ":" + strconv.Itoa(port)
	}
	return remote
}

type connGroup struct {
	ip        string
	count     int
	states    map[string]int
	procs     []string
	seenProcs map[string]bool
	conns     []probe.Conn
}

// groupRate sums the current throughput of every connection to a remote host,
// so the grouped view ranks hosts the same way the flat view ranks sockets.
func (m Model) groupRate(g *connGroup) rateSample {
	var out rateSample
	for _, c := range g.conns {
		r := m.connRate(c)
		out.rx += r.rx
		out.tx += r.tx
	}
	return out
}

func (m Model) buildConnGroups() []*connGroup {
	groups := map[string]*connGroup{}
	order := []string{}
	for _, c := range m.conns {
		if !m.passConnFilters(c) {
			continue
		}
		ip := stripPort(c.Remote)
		g, ok := groups[ip]
		if !ok {
			g = &connGroup{ip: ip, states: map[string]int{}, seenProcs: map[string]bool{}}
			groups[ip] = g
			order = append(order, ip)
		}
		g.count++
		g.conns = append(g.conns, c)
		if c.State != "" {
			g.states[c.State]++
		}
		proc := c.Process
		if proc == "" {
			proc = "-"
		}
		if !g.seenProcs[proc] {
			g.seenProcs[proc] = true
			g.procs = append(g.procs, proc)
		}
	}
	out := make([]*connGroup, 0, len(order))
	for _, ip := range order {
		out = append(out, groups[ip])
	}
	// Sort by descending connection count, then by IP.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].count != out[j].count {
			return out[i].count > out[j].count
		}
		return out[i].ip < out[j].ip
	})
	return out
}

func formatStates(states map[string]int) string {
	type kv struct {
		k string
		v int
	}
	xs := make([]kv, 0, len(states))
	for k, v := range states {
		xs = append(xs, kv{k, v})
	}
	sort.Slice(xs, func(i, j int) bool {
		if xs[i].v != xs[j].v {
			return xs[i].v > xs[j].v
		}
		return xs[i].k < xs[j].k
	})
	parts := make([]string, 0, len(xs))
	for _, x := range xs {
		parts = append(parts, x.k+":"+strconv.Itoa(x.v))
	}
	return strings.Join(parts, " ")
}
