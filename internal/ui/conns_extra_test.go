package ui

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nexusriot/ducknetview/internal/probe"
)

func TestRevDNSDisplaySubstitution(t *testing.T) {
	m := NewModel()
	m.connsRevDNS = true
	m.dnsCache = map[string]string{"1.2.3.4": "example.com"}
	if got := m.dnsDisplay("1.2.3.4:443"); got != "example.com:443" {
		t.Fatalf("dnsDisplay should substitute hostname, got %q", got)
	}
	// With rev DNS off, the raw remote is returned.
	m.connsRevDNS = false
	if got := m.dnsDisplay("1.2.3.4:443"); got != "1.2.3.4:443" {
		t.Fatalf("dnsDisplay should be a no-op when disabled, got %q", got)
	}
}

func TestPublicOnlyFilter(t *testing.T) {
	m := NewModel()
	m.conns = []probe.Conn{
		{Proto: "tcp", Local: "10.0.0.1:1", Remote: "8.8.8.8:80", State: "ESTABLISHED", PID: 1},   // public
		{Proto: "tcp", Local: "10.0.0.1:2", Remote: "10.0.0.9:80", State: "ESTABLISHED", PID: 2},  // private
		{Proto: "tcp", Local: "10.0.0.1:3", Remote: "127.0.0.1:80", State: "ESTABLISHED", PID: 3}, // local
	}
	m.publicOnly = true
	got := m.filteredConns()
	if len(got) != 1 || probe.IPScope(stripPort(got[0].Remote)) != "public" {
		t.Fatalf("public-only should keep exactly the public remote, got %d rows", len(got))
	}
}

func TestDNSCachePruning(t *testing.T) {
	m := eventsModel()
	m.dnsCache = map[string]string{}
	m.dnsTried = map[string]bool{}
	// Genuinely distinct keys: the pruner only runs once the cap is exceeded.
	for i := 0; i < dnsCacheMax+50; i++ {
		ip := "198.51." + strconv.Itoa(i/256) + "." + strconv.Itoa(i%256)
		m.dnsCache[ip] = "host"
		m.dnsTried[ip] = true
	}
	if len(m.dnsCache) <= dnsCacheMax {
		t.Fatalf("test set up only %d entries, need more than the %d cap", len(m.dnsCache), dnsCacheMax)
	}

	live := conn(1, "curl", "10.0.0.1:1", "9.9.9.9:443", 0, 0)
	m.dnsCache["9.9.9.9"] = "dns9"
	m.pruneDNSCache([]probe.Conn{live})

	if len(m.dnsCache) > 10 {
		t.Errorf("cache still holds %d entries after pruning", len(m.dnsCache))
	}
	if m.dnsCache["9.9.9.9"] != "dns9" {
		t.Error("pruning dropped an address that is still connected")
	}
	if len(m.dnsTried) > 10 {
		t.Errorf("tried-set still holds %d entries", len(m.dnsTried))
	}
}

// manyRemotes builds n connections, each to its own public remote.
func manyRemotes(n int) []probe.Conn {
	out := make([]probe.Conn, n)
	for i := range out {
		out[i] = conn(int32(100+i%50), "p2p", "10.0.0.1:"+strconv.Itoa(1024+i%60000),
			"203."+strconv.Itoa(i/65536%256)+"."+strconv.Itoa(i/256%256)+"."+strconv.Itoa(i%256)+":443", 0, 0)
	}
	return out
}

// A host with thousands of peers (an i2p router had ~1100 on the host this was
// tested on) used to get one goroutine and one DNS query per address at once,
// and each reply re-rendered the table. Lookups go out as one bounded batch at
// a time, the next only once the previous has returned.
func TestRevDNSLookupsAreBatched(t *testing.T) {
	var mu sync.Mutex
	inFlight, peak, calls := 0, 0, 0
	orig := lookupAddr
	defer func() { lookupAddr = orig }()
	lookupAddr = func(ctx context.Context, ip string) ([]string, error) {
		mu.Lock()
		inFlight++
		calls++
		peak = max(peak, inFlight)
		mu.Unlock()
		time.Sleep(time.Millisecond)
		mu.Lock()
		inFlight--
		mu.Unlock()
		return []string{"h-" + ip + "."}, nil
	}

	m := eventsModel()
	m.connsRevDNS = true
	m.conns = manyRemotes(1000)

	cmds := m.kickConnLookups()
	if len(cmds) != 1 {
		t.Fatalf("kick returned %d commands, want one batch", len(cmds))
	}
	if again := m.kickConnLookups(); len(again) != 0 {
		t.Fatal("a second batch started while the first was in flight")
	}

	msg := cmds[0]()
	batch, ok := msg.(dnsBatchMsg)
	if !ok {
		t.Fatalf("batch command returned %T", msg)
	}
	if len(batch.results) != dnsBatchMax || calls != dnsBatchMax {
		t.Fatalf("batch resolved %d (%d calls), want %d", len(batch.results), calls, dnsBatchMax)
	}
	if peak > dnsWorkers {
		t.Errorf("%d lookups in flight at once, want at most %d", peak, dnsWorkers)
	}

	out, next := m.Update(batch)
	m = out.(Model)
	// The next batch is chained as soon as this one returns, so the model is
	// busy again — with exactly one batch in flight.
	if next == nil || !m.dnsBusy {
		t.Error("the next batch was not chained after the first returned")
	}
	ip := stripPort(m.conns[0].Remote)
	if m.dnsCache[ip] != "h-"+ip {
		t.Errorf("cache[%s] = %q, want the resolved name", ip, m.dnsCache[ip])
	}
}

// Filtering used to call anyNetNS (a scan of every socket) once per row, which
// made every render quadratic in the number of connections.
func TestFilterIsNotQuadratic(t *testing.T) {
	m := eventsModel()
	m.conns = manyRemotes(20000)
	m.connsQuery = "p2p"
	start := time.Now()
	if got := len(m.filteredConns()); got != 20000 {
		t.Fatalf("filtered %d rows, want 20000", got)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("filtering 20000 connections took %s", d)
	}
}
