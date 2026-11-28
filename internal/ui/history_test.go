package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/nexusriot/ducknetview/internal/probe"
)

func TestUsageHistoryMerge(t *testing.T) {
	h := usageHistory{}
	h = h.mergeSession("2026-08-10", byteTotals{rx: 100, tx: 50},
		map[string]uint64{"curl": 150}, map[string]uint64{"1.1.1.1": 150})
	h = h.mergeSession("2026-08-10", byteTotals{rx: 200, tx: 100},
		map[string]uint64{"curl": 300, "wget": 60}, map[string]uint64{"1.1.1.1": 360})

	if len(h.Days) != 1 {
		t.Fatalf("days = %d, want the two sessions folded into one day", len(h.Days))
	}
	d := h.Days[0]
	if d.RxBytes != 300 || d.TxBytes != 150 {
		t.Errorf("day totals = %+v, want rx 300 tx 150", d)
	}
	if d.Processes["curl"] != 450 || d.Processes["wget"] != 60 {
		t.Errorf("per-process totals = %v", d.Processes)
	}

	// Older days are trimmed, newest kept.
	for i := 0; i < historyDays+10; i++ {
		day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i).Format("2006-01-02")
		h = h.mergeSession(day, byteTotals{rx: 1}, nil, nil)
	}
	if len(h.Days) != historyDays {
		t.Errorf("history holds %d days, want the %d cap", len(h.Days), historyDays)
	}
	for i := 1; i < len(h.Days); i++ {
		if h.Days[i-1].Date > h.Days[i].Date {
			t.Fatalf("days out of order at %d: %s then %s", i, h.Days[i-1].Date, h.Days[i].Date)
		}
	}
}

func TestUsageHistoryTrimsPerDayNames(t *testing.T) {
	big := map[string]uint64{}
	for i := 0; i < historyTopN+40; i++ {
		big[string(rune('a'+i%26))+strings.Repeat("x", i)] = uint64(i + 1)
	}
	h := usageHistory{}.mergeSession("2026-08-10", byteTotals{rx: 1}, big, big)

	d := h.Days[0]
	if len(d.Processes) != historyTopN {
		t.Errorf("kept %d processes, want the %d cap", len(d.Processes), historyTopN)
	}
	// The biggest survive the trim.
	var smallest uint64 = ^uint64(0)
	for _, n := range d.Processes {
		if n < smallest {
			smallest = n
		}
	}
	if smallest <= 40 {
		t.Errorf("trim kept a small entry (%d); the biggest should survive", smallest)
	}
}

func TestUsageSavedOnQuit(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	m := routesModel()
	m.addTotals(probe.Conn{PID: 10, Process: "curl", Remote: "1.2.3.4:443"}, 4096, 2048, time.Now())

	m.quit()

	h := LoadUsageHistory()
	if len(h.Days) != 1 {
		t.Fatalf("history has %d days, want 1", len(h.Days))
	}
	if h.Days[0].RxBytes != 4096 {
		t.Errorf("recorded %d received, want 4096", h.Days[0].RxBytes)
	}
	out := FormatUsage(0)
	if !strings.Contains(out, "curl") || !strings.Contains(out, "4.0 KiB") {
		t.Errorf("usage report:\n%s", out)
	}

	// Nothing to record is not an empty file full of zeroes.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	routesModel().quit()
	if got := FormatUsage(0); !strings.Contains(got, "no usage recorded") {
		t.Errorf("empty history report = %q", got)
	}
}

// The history is flushed periodically as well as on quit; each flush must
// write only what was counted since the last one.
func TestUsageFlushIsIncremental(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	m := routesModel()
	c := probe.Conn{PID: 10, Process: "curl", Remote: "1.2.3.4:443"}
	m.addTotals(c, 1000, 0, time.Now())
	m.saveUsage()
	m.addTotals(c, 500, 0, time.Now())
	m.saveUsage()
	m.saveUsage() // nothing new: no change
	m.quit()

	h := LoadUsageHistory()
	if len(h.Days) != 1 || h.Days[0].RxBytes != 1500 {
		t.Fatalf("history = %+v, want one day with 1500 received", h.Days)
	}
	if got := h.Days[0].Processes["curl"]; got != 1500 {
		t.Errorf("curl booked %d, want 1500", got)
	}
}

// A loopback byte went nowhere: it is neither data the host used nor, since
// the kernel reports it on both ends of the socket, something to count once.
// The session totals, the daily history and the per-host table all feed the
// "where did the data go" answer, so none of them may include it.
func TestTotalsIgnoreLoopbackTraffic(t *testing.T) {
	m := routesModel()
	now := time.Now()

	for _, remote := range []string{"127.0.0.1:5432", "127.8.9.1:80", "::1:9050", "0.0.0.0:0"} {
		m.addTotals(probe.Conn{PID: 10, Process: "postgres", Remote: remote}, 1_000_000, 1_000_000, now)
	}
	if m.sessionTotal.rx != 0 || m.sessionTotal.tx != 0 {
		t.Errorf("session total counted loopback: %+v", m.sessionTotal)
	}
	if len(m.hostTotals) != 0 || len(m.procTotals) != 0 {
		t.Errorf("talker tables counted loopback: hosts=%v procs=%v", m.hostTotals, m.procTotals)
	}
	if m.usagePending.total.any() {
		t.Errorf("usage history would record loopback: %+v", m.usagePending.total)
	}

	// Anything that does leave the host is still counted, including a private
	// address: that one crosses a real link.
	m.addTotals(probe.Conn{PID: 11, Process: "curl", Remote: "10.1.2.3:443"}, 4096, 1024, now)
	m.addTotals(probe.Conn{PID: 12, Process: "curl", Remote: "8.8.8.8:443"}, 4096, 1024, now)
	if m.sessionTotal.rx != 8192 || m.sessionTotal.tx != 2048 {
		t.Errorf("session total = %+v, want 8192 rx / 2048 tx", m.sessionTotal)
	}
}

// A clock that was set far ahead and then corrected leaves future days in the
// file. They are never the oldest, so the trim kept them and dropped real days
// instead. Entries well past the day being booked cannot be real and go; a day
// or two ahead is a time zone or a slightly fast clock and stays.
func TestMergeDropsDaysFromAWrongClock(t *testing.T) {
	var h usageHistory
	for _, d := range []string{"2026-11-20", "2026-11-27", "2026-11-28", "2026-11-29", "2026-11-30", "2026-12-01", "2030-01-01", "2031-06-01"} {
		h.Days = append(h.Days, dayUsage{Date: d, RxBytes: 5})
	}
	h = h.mergeSession("2026-11-28", byteTotals{rx: 100}, nil, nil)

	var got []string
	for _, d := range h.Days {
		got = append(got, d.Date)
	}
	want := []string{"2026-11-20", "2026-11-27", "2026-11-28", "2026-11-29", "2026-11-30"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("days = %v, want %v (two days of grace, the 2030s gone)", got, want)
	}
	for _, d := range h.Days {
		if d.Date == "2026-11-28" && d.RxBytes != 105 {
			t.Errorf("today's total = %d, want 105: the session was not merged into the existing day", d.RxBytes)
		}
	}
}

func TestMergeKeepsRealDaysWhenTheFileHasJunkAhead(t *testing.T) {
	var h usageHistory
	for i := 0; i < historyDays; i++ {
		h.Days = append(h.Days, dayUsage{Date: time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i).Format("2006-01-02"), RxBytes: 1})
	}
	h.Days = append(h.Days, dayUsage{Date: "2099-01-01", RxBytes: 1})
	h = h.mergeSession("2026-11-28", byteTotals{rx: 1}, nil, nil)
	if len(h.Days) > historyDays {
		t.Fatalf("%d days kept, limit is %d", len(h.Days), historyDays)
	}
	for _, d := range h.Days {
		if d.Date == "2099-01-01" {
			t.Error("a day from 2099 survived, and displaced a real one")
		}
	}
	if h.Days[len(h.Days)-1].Date != "2026-11-28" {
		t.Errorf("today is not the newest day: %v", h.Days[len(h.Days)-1].Date)
	}
}

// A daemon on a full or read-only disk used to lose its usage history without a
// word, while the event log reported the same failure. The first failure is
// reported, the totals are kept for the next flush, and a second failure does
// not repeat it.
func TestFailedUsageWriteIsReportedOnceAndKept(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/dev/null") // a config dir that cannot be created

	m := routesModel()
	m.addTotals(probe.Conn{PID: 10, Process: "curl", Remote: "8.8.8.8:443"}, 4096, 1024, time.Now())
	m.saveUsage()
	if m.historyErr == nil || !strings.Contains(m.status, "Usage history not saved") {
		t.Fatalf("a failed usage write was not reported: err=%v status=%q", m.historyErr, m.status)
	}
	if !m.usagePending.total.any() {
		t.Error("the pending totals were dropped, so the next flush has nothing to retry")
	}

	m.status = "later"
	m.saveUsage()
	if m.status != "later" {
		t.Errorf("a second failure repeated the report: %q", m.status)
	}

	// Once the disk works, the kept totals are written.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m.saveUsage()
	if got := LoadUsageHistory(); len(got.Days) != 1 || got.Days[0].RxBytes != 4096 {
		t.Errorf("the retried flush did not record the kept totals: %+v", got.Days)
	}
}
