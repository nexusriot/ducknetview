package ui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/nexusriot/ducknetview/internal/probe"
)

// Thresholds turn the tool from something you watch into something that tells
// you. They are opt-in through the config file, because the right number is
// entirely site-specific.

const (
	// alertRefire is how long the same subject stays quiet after firing. A
	// threshold breach usually spans many polls, and one event per poll would
	// bury everything else.
	alertRefire = 60 * time.Second
	// alertClearAfter is how long a subject must stay under its threshold
	// before the recovery is announced. A rate sitting on the threshold would
	// otherwise alternate "over" and "back to normal" every poll.
	alertClearAfter = 60 * time.Second
)

// alertHookTimeout bounds an external hook, so a hanging script cannot
// accumulate processes for the life of the session. A variable so a test can
// exercise the timeout without waiting for it.
var alertHookTimeout = 10 * time.Second

// firingAlert is a rule that is currently breaching for one subject, kept so
// that the tool can say when it stops. Every rule here fires and then goes
// quiet; nothing ever said the condition had passed, so a pager driven by
// --on-alert was paged and never cleared, and the event log recorded a
// beginning with no end.
type firingAlert struct {
	kind    string
	subject string
	since   time.Time // first poll at which it was over the threshold
	last    time.Time // most recent poll at which it still was
	// paged is set once the alert hook has been queued for this breach, so
	// its recovery is sent to the hook too: a pager that is told about an
	// incident has to be told when it is over.
	paged bool
}

// alertHookResultMsg reports a failed hook invocation.
type alertHookResultMsg struct {
	err error
}

// noteThroughputAlerts fires events for processes and connections whose current
// rate exceeds the configured thresholds.
func (m *Model) noteThroughputAlerts(conns []probe.Conn, now time.Time) {
	if m.alertProcBps <= 0 && m.alertConnBps <= 0 {
		return
	}
	if m.alertFired == nil {
		m.alertFired = map[string]time.Time{}
	}

	rec := m.newEventRecorder(now)
	defer rec.flush()

	if m.alertProcBps > 0 {
		for pid, r := range m.procRates {
			total := r.rx + r.tx
			if total < m.alertProcBps {
				continue
			}
			name := ""
			if t := m.procTotals[pid]; t != nil {
				name = t.label
			}
			label := procLabel(pid, name)
			if label == "" {
				label = fmt.Sprintf("pid %d", pid)
			}
			// Keyed without the unit, so a process whose unit could not be
			// read on one poll is still the same breach rather than a new one.
			key := "proc:" + label
			subject := label
			if unit := m.procUnitFor(pid); unit != "" && pid > 0 {
				subject = procUnitLabel(pid, name, unit)
			}
			m.noteBreach(key, "throughput_process", subject, now)
			if m.shouldFire(key, now) {
				rec.add(levelAlert, "throughput_process", subject,
					fmt.Sprintf("%s over threshold %s",
						probe.HumanBytesPerSec(total), probe.HumanBytesPerSec(m.alertProcBps)))
			}
		}
	}

	if m.alertConnBps > 0 {
		for _, c := range conns {
			r := m.connRate(c)
			total := r.rx + r.tx
			if total < m.alertConnBps {
				continue
			}
			subject := c.Local + " → " + m.dnsDisplay(c.Remote)
			key := "conn:" + c.Local + " → " + c.Remote // raw, not the display: a PTR reply must not re-key the alert
			m.noteBreach(key, "throughput_connection", subject, now)
			if m.shouldFire(key, now) {
				rec.add(levelAlert, "throughput_connection", subject,
					joinNonEmpty(fmt.Sprintf("%s over threshold %s",
						probe.HumanBytesPerSec(total), probe.HumanBytesPerSec(m.alertConnBps)),
						procLabel(c.PID, c.Process)))
			}
		}
	}

	m.pruneAlertHistory(now)
}

// shouldFire reports whether a subject may raise an alert now, and records the
// firing when it may.
func (m *Model) shouldFire(subject string, now time.Time) bool {
	if last, ok := m.alertFired[subject]; ok && now.Sub(last) < alertRefire {
		return false
	}
	m.alertFired[subject] = now
	return true
}

// noteBreach records that a subject is over its threshold right now. It is
// separate from shouldFire because the re-fire suppression must not make a
// condition that is still breaching look like one that has recovered.
//
// Only the sustained rules call it: a fan-out burst or a connection leak is a
// moment rather than a state, and "the scan has stopped" is not something one
// poll can know.
func (m *Model) noteBreach(key, kind, subject string, now time.Time) {
	if m.alertActive == nil {
		m.alertActive = map[string]*firingAlert{}
	}
	if a, ok := m.alertActive[key]; ok {
		a.last = now
		return
	}
	m.alertActive[key] = &firingAlert{kind: kind, subject: subject, since: now, last: now}
}

// noteAlertRecoveries announces the rules that have stopped breaching. It runs
// once per socket poll rather than inside each rule, because a subject that
// has gone away entirely — the transfer finished, the process exited — is
// exactly the recovery worth hearing about, and no rule looks at it any more.
func (m *Model) noteAlertRecoveries(now time.Time) {
	if len(m.alertActive) == 0 {
		return
	}

	rec := m.newEventRecorder(now)
	defer rec.flush()

	for key, a := range m.alertActive {
		if now.Sub(a.last) < alertClearAfter {
			continue
		}
		cleared := event{At: now, Level: levelInfo, Kind: a.kind + "_cleared", Subject: a.subject,
			Detail: "back under the threshold after " + formatDuration(a.last.Sub(a.since))}
		rec.add(cleared.Level, cleared.Kind, cleared.Subject, cleared.Detail)
		if a.paged && m.alertHook != "" {
			// Info-level, so recordEvent did not queue it; DNV_EVENT_LEVEL
			// tells the hook this one resolves rather than raises.
			m.pendingHooks = append(m.pendingHooks, cleared)
		}
		delete(m.alertActive, key)
		// The suppression entry is what would keep the next breach quiet, and a
		// condition announced as over should alert again the moment it returns.
		delete(m.alertFired, key)
	}
}

// pruneAlertHistory drops suppression entries that can no longer suppress
// anything, keeping the map bounded on a long-running session.
func (m *Model) pruneAlertHistory(now time.Time) {
	for subject, at := range m.alertFired {
		if now.Sub(at) > 2*alertRefire {
			delete(m.alertFired, subject)
		}
	}
}

// alertHookCmd runs the configured hook for one alert. The event is passed as
// arguments and environment variables, never through a shell, so a process name
// or remote address can't be interpreted as a command.
func alertHookCmd(hook string, e event) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), alertHookTimeout)
		defer cancel()

		cmd := exec.CommandContext(ctx, hook, e.Kind, e.Subject, e.Detail)
		isolateHook(cmd)
		// Without WaitDelay, Run waits for the hook's stdout/stderr to close,
		// which a backgrounded grandchild can hold open indefinitely.
		cmd.WaitDelay = time.Second
		cmd.Env = append(os.Environ(),
			"DNV_EVENT_KIND="+e.Kind,
			"DNV_EVENT_LEVEL="+e.Level.String(),
			"DNV_EVENT_SUBJECT="+e.Subject,
			"DNV_EVENT_DETAIL="+e.Detail,
			"DNV_EVENT_AT="+e.At.Format(time.RFC3339),
		)
		if err := cmd.Run(); err != nil {
			return alertHookResultMsg{err: err}
		}
		return alertHookResultMsg{}
	}
}

// drainAlertHooks converts queued alerts into commands. Alerts are queued
// rather than run inline because recordEvent is called from deep inside the
// update path, where there is nowhere to return a command from.
func (m *Model) drainAlertHooks() []tea.Cmd {
	if len(m.pendingHooks) == 0 {
		return nil
	}
	cmds := make([]tea.Cmd, 0, len(m.pendingHooks))
	for _, e := range m.pendingHooks {
		cmds = append(cmds, alertHookCmd(m.alertHook, e))
	}
	m.pendingHooks = nil
	return cmds
}

// WithAlertHook configures a command to run for every alert-level event.
func (m Model) WithAlertHook(path string) Model {
	m.alertHook = path
	return m
}

// alertRules is the set of thresholds beyond throughput. Every one of these
// reads data the probe layer already collects — the point is that a monitor
// should notice them without the user staring at a table.
type alertRules struct {
	rttMs         float64 // round-trip time above this is worth saying
	retransPerMin float64 // retransmits per minute on one socket
	connGrowth    int     // consecutive polls of growth before calling it a leak
	fanoutHosts   int     // distinct new remotes for one process in one poll
	// Link health. Errors and drops were collected and displayed from the
	// start but could not fire anything, which made the interface the one
	// measured thing the tool could not tell you about.
	ifaceDropsPerMin float64
	// Host TCP health (see tcphealth.go): how full a listener's accept queue
	// may get, in percent; host-wide listen drops per minute; and CLOSE_WAIT
	// sockets held by one process.
	listenQueuePct    float64
	listenDropsPerMin float64
	closeWait         int
}

func (r alertRules) any() bool {
	return r.rttMs > 0 || r.retransPerMin > 0 || r.connGrowth > 0 || r.fanoutHosts > 0 ||
		r.ifaceDropsPerMin > 0
}

// noteQualityAlerts applies the non-throughput rules. It runs after the rate
// bookkeeping, so the retransmit deltas line up with the same interval.
func (m *Model) noteQualityAlerts(conns []probe.Conn, now time.Time) {
	if !m.alertRules.any() {
		return
	}
	if m.alertFired == nil {
		m.alertFired = map[string]time.Time{}
	}

	rec := m.newEventRecorder(now)
	defer rec.flush()

	dt := now.Sub(m.lastQualitySample).Seconds()
	haveBaseline := !m.lastQualitySample.IsZero() && dt > 0
	curRetrans := make(map[string]uint32, len(conns))

	// Distinct remotes reached by each process in this poll, for fan-out.
	fanout := map[int32]map[string]bool{}
	connCounts := map[int32]int{}

	for _, c := range conns {
		key := connKey(c)
		curRetrans[key] = c.Retrans
		if c.PID > 0 {
			connCounts[c.PID]++
		}

		if m.alertRules.rttMs > 0 && c.RTT > 0 {
			if ms := float64(c.RTT) / float64(time.Millisecond); ms >= m.alertRules.rttMs {
				subject := c.Local + " → " + m.dnsDisplay(c.Remote)
				key := "rtt:" + c.Local + " → " + c.Remote // raw, not the display: a PTR reply must not re-key the alert
				m.noteBreach(key, "latency", subject, now)
				if m.shouldFire(key, now) {
					rec.add(levelWarn, "latency", subject,
						joinNonEmpty(fmt.Sprintf("RTT %s over threshold %.0fms", c.RTT.Round(time.Millisecond), m.alertRules.rttMs),
							procLabel(c.PID, c.Process)))
				}
			}
		}

		if m.alertRules.retransPerMin > 0 && haveBaseline {
			if prev, ok := m.prevRetrans[key]; ok {
				if delta := float64(deltaBytes(uint64(c.Retrans), uint64(prev))); delta > 0 {
					perMin := delta / dt * 60
					if perMin >= m.alertRules.retransPerMin {
						subject := c.Local + " → " + m.dnsDisplay(c.Remote)
						rkey := "retrans:" + c.Local + " → " + c.Remote // raw, not the display: a PTR reply must not re-key the alert
						m.noteBreach(rkey, "packet_loss", subject, now)
						if m.shouldFire(rkey, now) {
							rec.add(levelWarn, "packet_loss", subject,
								joinNonEmpty(fmt.Sprintf("%.0f retransmits/min over threshold %.0f", perMin, m.alertRules.retransPerMin),
									procLabel(c.PID, c.Process)))
						}
					}
				}
			}
		}

		if m.alertRules.fanoutHosts > 0 && c.PID > 0 && m.newConns[connKey(c)] {
			if fanout[c.PID] == nil {
				fanout[c.PID] = map[string]bool{}
			}
			fanout[c.PID][stripPort(c.Remote)] = true
		}
	}

	// Fan-out: one process reaching many new hosts at once is what a scan (or a
	// crawler, or a peer-to-peer client) looks like from the inside.
	for pid, hosts := range fanout {
		if len(hosts) < m.alertRules.fanoutHosts {
			continue
		}
		subject := procLabel(pid, m.procNameFor(pid))
		if m.shouldFire("fanout:"+subject, now) {
			rec.add(levelAlert, "fanout", subject,
				fmt.Sprintf("%d new remote hosts in one poll, threshold %d", len(hosts), m.alertRules.fanoutHosts))
		}
	}

	// Connection leak: a count that only ever goes up. One poll of growth is
	// normal; a dozen in a row is a process that never closes anything.
	if m.alertRules.connGrowth > 0 {
		if m.connGrowth == nil {
			m.connGrowth = map[int32]int{}
		}
		for pid, count := range connCounts {
			prev, seen := m.prevConnCounts[pid]
			switch {
			case seen && count > prev:
				m.connGrowth[pid]++
			case seen && count < prev:
				m.connGrowth[pid] = 0
			}
			if m.connGrowth[pid] >= m.alertRules.connGrowth {
				subject := procLabel(pid, m.procNameFor(pid))
				if m.shouldFire("leak:"+subject, now) {
					rec.add(levelWarn, "conn_growth", subject,
						fmt.Sprintf("connections grew for %d consecutive polls, now %d — possible leak",
							m.connGrowth[pid], count))
				}
				m.connGrowth[pid] = 0
			}
		}
		// Forget processes that are gone, so the map cannot grow forever.
		for pid := range m.connGrowth {
			if _, ok := connCounts[pid]; !ok {
				delete(m.connGrowth, pid)
			}
		}
	}

	m.prevRetrans = curRetrans
	m.prevConnCounts = connCounts
	m.lastQualitySample = now
	// The throughput path prunes too, but it returns early when no throughput
	// threshold is set — a host with only quality rules would never prune.
	m.pruneAlertHistory(now)
}

// procNameFor is the best name known for a PID, from this poll's process list
// or the session totals if the process has since gone.
func (m Model) procNameFor(pid int32) string {
	for _, p := range m.procs {
		if p.PID == pid {
			return p.Name
		}
	}
	if t := m.procTotals[pid]; t != nil {
		return t.label
	}
	return ""
}

// procUnitFor is a PID's systemd unit from this poll's process list, "" when
// it has none or is not in the list.
func (m Model) procUnitFor(pid int32) string {
	for _, p := range m.procs {
		if p.PID == pid {
			return p.Unit
		}
	}
	return ""
}

// noteIfaceAlerts fires on a link that is dropping or erroring packets. The
// counters are cumulative since boot, so the rule is a rate: a link that lost
// a handful of packets last week is not a problem, and one losing them now is.
func (m *Model) noteIfaceAlerts(snap probe.NetSnapshot) {
	if m.alertRules.ifaceDropsPerMin <= 0 {
		return
	}
	if m.alertFired == nil {
		m.alertFired = map[string]time.Time{}
	}

	now := snap.TakenAt
	if now.IsZero() {
		now = time.Now()
	}
	cur := make(map[string]uint64, len(snap.Ifaces))
	for _, ii := range snap.Ifaces {
		cur[ii.Name] = ii.LinkProblems()
	}

	dt := now.Sub(m.lastIfaceSample).Seconds()
	// The first sample is the baseline: without one, every counter accumulated
	// since boot would read as having happened in this instant.
	if m.lastIfaceSample.IsZero() || dt <= 0 {
		m.prevIfaceProblems, m.lastIfaceSample = cur, now
		return
	}

	rec := m.newEventRecorder(now)
	defer rec.flush()

	for _, ii := range snap.Ifaces {
		prev, ok := m.prevIfaceProblems[ii.Name]
		if !ok {
			continue
		}
		delta := deltaBytes(cur[ii.Name], prev)
		if delta == 0 {
			continue
		}
		perMin := float64(delta) / dt * 60
		if perMin < m.alertRules.ifaceDropsPerMin {
			continue
		}
		key := "iface:" + ii.Name
		m.noteBreach(key, "link_errors", ii.Name, now)
		if m.shouldFire(key, now) {
			rec.add(levelWarn, "link_errors", ii.Name,
				fmt.Sprintf("%.0f errors+drops/min over threshold %.0f",
					perMin, m.alertRules.ifaceDropsPerMin))
		}
	}

	m.prevIfaceProblems, m.lastIfaceSample = cur, now
	m.pruneAlertHistory(now)
}
