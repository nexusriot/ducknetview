package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A live reload runs on the update loop, so the check it reports from must not
// resolve hostnames or load the ASN table. It still has to catch everything
// that costs nothing to see.
func TestCheckConfigFastSkipsTheExpensiveChecks(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)

	cfg := map[string]any{
		"asn_database": filepath.Join(dir, "does-not-exist.tsv"),
		"theme":        "not-a-theme",
	}
	b, _ := json.Marshal(cfg)
	writeConfig(t, string(b))

	full := CheckConfig()
	fast := CheckConfigFast()

	hasKey := func(r ConfigReport, key string) bool {
		for _, p := range r.Problems {
			if p.Key == key {
				return true
			}
		}
		return false
	}
	if !hasKey(full, "asn_database") {
		t.Error("the full check should report an unloadable ASN database")
	}
	if hasKey(fast, "asn_database") {
		t.Error("the fast check must not load the ASN table")
	}
	if !hasKey(fast, "theme") {
		t.Error("the fast check should still report a cheap problem")
	}
}

// --- --check-config ------------------------------------------------------

// writeRawConfig puts a literal config file where the checker will find it.
// The tests write JSON by hand rather than through saveConfig because the
// point is what happens to a file the loader would silently half-ignore.
func writeRawConfig(t *testing.T, body string) string {
	t.Helper()
	p, err := configPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(p) })
	return p
}

func TestCheckConfigNoFile(t *testing.T) {
	p, err := configPath()
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(p)

	r := CheckConfig()
	if !r.OK() {
		t.Errorf("a missing config is not a problem: %+v", r.Problems)
	}
	if r.Exists {
		t.Error("Exists = true with no file")
	}
	if out := FormatConfigReport(r); !strings.Contains(out, "no config file yet") {
		t.Errorf("report = %q", out)
	}
}

func TestCheckConfigValid(t *testing.T) {
	writeRawConfig(t, `{
	  "refresh_ms": 2000,
	  "theme": "contrast",
	  "watchlist": ["45.9.0.0/16", "8.8.8.8", "amazonaws|\\.ru$"],
	  "latency_targets": ["1.1.1.1:53"],
	  "hidden_columns": ["svc"],
	  "keys": {"closed": "Z"},
	  "alert_rtt_ms": 250,
	  "baseline": ["tcp|0.0.0.0:22"],
	  "baseline_at": "2026-10-11T09:00:00Z"
	}`)

	r := CheckConfig()
	if !r.OK() {
		for _, p := range r.Problems {
			t.Errorf("unexpected problem: %s", p)
		}
	}
	if !strings.Contains(FormatConfigReport(r), "config is valid") {
		t.Error("a valid config does not say so")
	}
}

// Each of these is a value the loader quietly discards, which is the whole
// reason the command exists.
func TestCheckConfigFindsSilentFailures(t *testing.T) {
	writeRawConfig(t, `{
	  "refresh_ms": 1234,
	  "proto_filter": 9,
	  "conns_sort_col": 99,
	  "hidden_columns": ["nonsense"],
	  "latency_targets": ["example.com"],
	  "watchlist": ["*broken("],
	  "baseline": ["malformed"],
	  "baseline_at": "yesterday",
	  "theme": "neon",
	  "alert_rtt_ms": -5,
	  "keys": {"frobnicate": "Q"},
	  "colour_scheme": "blue"
	}`)

	r := CheckConfig()
	if r.Fatal {
		t.Fatal("a readable file was reported as fatal")
	}

	byKey := map[string]string{}
	for _, p := range r.Problems {
		byKey[p.Key] = p.String()
	}
	for _, want := range []string{
		"refresh_ms", "proto_filter", "conns_sort_col", "hidden_columns",
		"latency_targets", "watchlist", "baseline", "baseline_at", "theme",
		"alert_rtt_ms", "keys", "colour_scheme",
	} {
		if _, ok := byKey[want]; !ok {
			t.Errorf("%s was not reported; problems: %v", want, r.Problems)
		}
	}

	// A typo'd key is the quietest failure of all, so it must say so plainly.
	if !strings.Contains(byKey["colour_scheme"], "unknown key") {
		t.Errorf("unknown key message = %q", byKey["colour_scheme"])
	}
	// Each message should say what was done about it, not just that it is wrong.
	for _, p := range r.Problems {
		if p.Detail == "" {
			t.Errorf("problem for %q has no explanation", p.Key)
		}
	}
}

func TestCheckConfigKeyBindingProblems(t *testing.T) {
	writeRawConfig(t, `{"keys": {"closed": "Z", "group": "Z", "quit": "tab", "search": ""}}`)

	r := CheckConfig()
	joined := strings.Join(problemStrings(r), "\n")
	for _, want := range []string{"already bound", "reserved", "empty key"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in:\n%s", want, joined)
		}
	}
}

func TestCheckConfigASNDatabase(t *testing.T) {
	writeRawConfig(t, `{"asn_database": "/does/not/exist.tsv"}`)
	if joined := strings.Join(problemStrings(CheckConfig()), "\n"); !strings.Contains(joined, "asn_database") {
		t.Errorf("a missing ASN database was not reported: %s", joined)
	}

	// A real one must not be reported.
	db := filepath.Join(t.TempDir(), "ip2asn.tsv")
	if err := os.WriteFile(db, []byte("8.8.8.0\t8.8.8.255\t15169\tUS\tGOOGLE\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeRawConfig(t, `{"asn_database": "`+db+`"}`)
	if r := CheckConfig(); !r.OK() {
		t.Errorf("a loadable database was reported as a problem: %v", r.Problems)
	}
}

// A file that cannot be parsed means every setting in it is ignored, which is
// a different and worse thing than one bad value.
func TestCheckConfigCorrupt(t *testing.T) {
	writeRawConfig(t, `{not json`)

	r := CheckConfig()
	if !r.Fatal {
		t.Fatal("corrupt JSON was not reported as fatal")
	}
	if r.OK() {
		t.Error("OK = true for a corrupt file")
	}
	if out := FormatConfigReport(r); !strings.Contains(out, "ERROR") || !strings.Contains(out, "whole file") {
		t.Errorf("report = %q", out)
	}
}

func TestFormatConfigReportCountsProblems(t *testing.T) {
	writeRawConfig(t, `{"theme": "neon", "alert_rtt_ms": -1}`)
	out := FormatConfigReport(CheckConfig())
	if !strings.Contains(out, "2 problems found") {
		t.Errorf("report does not count the problems:\n%s", out)
	}
	if !strings.Contains(out, "being ignored at startup") {
		t.Errorf("report does not say what the consequence is:\n%s", out)
	}
}

// configKeys is read off the struct tags; if that stops working every key in
// the file would be reported as unknown.
func TestConfigKeysMatchTheStruct(t *testing.T) {
	keys := configKeys()
	for _, want := range []string{"hide_noise", "refresh_ms", "watchlist", "baseline",
		"alert_rtt_ms", "alert_iface_drops_per_min", "theme", "keys", "asn_database", "process_tree"} {
		if !keys[want] {
			t.Errorf("configKeys is missing %q", want)
		}
	}
	if keys["colour_scheme"] {
		t.Error("configKeys invented a key the struct does not have")
	}
}

func problemStrings(r ConfigReport) []string {
	out := make([]string, 0, len(r.Problems))
	for _, p := range r.Problems {
		out = append(out, p.String())
	}
	return out
}

// --- SIGHUP reload -------------------------------------------------------

func TestReloadAppliesNewSettings(t *testing.T) {
	defer applyTheme(defaultTheme)

	writeRawConfig(t, `{"alert_rtt_ms": 100, "theme": "default"}`)
	m := NewModel().WithConfig()
	m.w, m.h = 160, 45
	if m.alertRules.rttMs != 100 {
		t.Fatalf("setup: rttMs = %v", m.alertRules.rttMs)
	}

	writeRawConfig(t, `{"alert_rtt_ms": 250, "alert_fanout_hosts": 20, "theme": "contrast"}`)
	m.reloadConfig()

	if m.alertRules.rttMs != 250 {
		t.Errorf("rttMs = %v after reload, want 250", m.alertRules.rttMs)
	}
	if m.alertRules.fanoutHosts != 20 {
		t.Errorf("fanoutHosts = %d after reload", m.alertRules.fanoutHosts)
	}
	if m.theme != "contrast" {
		t.Errorf("theme = %q after reload", m.theme)
	}
}

// Not losing the session is the entire reason to reload rather than restart.
func TestReloadKeepsSessionState(t *testing.T) {
	writeRawConfig(t, `{"alert_rtt_ms": 100}`)
	m := NewModel().WithConfig()
	m.w, m.h = 160, 45

	m.sessionTotal = byteTotals{rx: 1234, tx: 5678}
	m.polls = 42
	m.lastPollAt = time.Now().Add(-time.Second)
	m.recordEvent(event{At: time.Now(), Kind: "listener_up", Subject: "tcp 0.0.0.0:22"})
	m.trend.record(time.Now(), 1000, 2000)
	eventsBefore := len(m.events)

	writeRawConfig(t, `{"alert_rtt_ms": 250}`)
	m.reloadConfig()

	if m.sessionTotal.rx != 1234 || m.sessionTotal.tx != 5678 {
		t.Errorf("session totals were reset: %+v", m.sessionTotal)
	}
	if m.polls != 42 {
		t.Errorf("poll count was reset to %d", m.polls)
	}
	if len(m.events) < eventsBefore {
		t.Error("the event ring was discarded")
	}
	if len(m.trend.Points) == 0 {
		t.Error("the trend history was discarded")
	}
	if m.eventCounts["listener_up"] != 1 {
		t.Errorf("event counters were reset: %v", m.eventCounts)
	}
}

func TestReloadRecordsAnEvent(t *testing.T) {
	writeRawConfig(t, `{"alert_rtt_ms": 100}`)
	m := NewModel().WithConfig()
	m.w, m.h = 160, 45

	m.reloadConfig()
	last := m.events[len(m.events)-1]
	if last.Kind != "config_reloaded" || last.Level != levelInfo {
		t.Errorf("clean reload event = %+v, want an info config_reloaded", last)
	}

	// A reload that silently drops half the config must say so, which is the
	// same silence --check-config exists to break.
	writeRawConfig(t, `{"theme": "neon", "alert_rtt_ms": -1}`)
	m.reloadConfig()
	last = m.events[len(m.events)-1]
	if last.Kind != "config_reloaded" || last.Level != levelWarn {
		t.Errorf("reload with problems = %+v, want a warn", last)
	}
	if !strings.Contains(last.Detail, "2 problems") || !strings.Contains(last.Detail, "--check-config") {
		t.Errorf("detail = %q, want the count and what to run", last.Detail)
	}
}

// A snapshot or remote session is showing another host; reloading would
// replace its forced settings with this machine's.
func TestReloadIgnoredForForeignSessions(t *testing.T) {
	writeRawConfig(t, `{"alert_rtt_ms": 100}`)
	m := NewModel().WithConfig()
	m.w, m.h = 160, 45
	m.snapshotOnly = true
	before := m.alertRules.rttMs

	writeRawConfig(t, `{"alert_rtt_ms": 999}`)
	m.reloadConfig()

	if m.alertRules.rttMs != before {
		t.Errorf("a snapshot session reloaded this host's config: rttMs = %v", m.alertRules.rttMs)
	}
	if !strings.Contains(m.status, "another host") {
		t.Errorf("status = %q, want it to say why", m.status)
	}
}

func TestReloadMsgReachesTheHandler(t *testing.T) {
	writeRawConfig(t, `{"alert_rtt_ms": 100}`)
	m := NewModel().WithConfig()
	m.w, m.h = 160, 45

	writeRawConfig(t, `{"alert_rtt_ms": 250}`)
	out, _ := m.Update(ReloadMsg{})
	if got := out.(Model).alertRules.rttMs; got != 250 {
		t.Errorf("rttMs = %v after ReloadMsg, want 250", got)
	}
}

// encoding/json applies a key that differs only in case, so the check must not
// call it ignored or fail on it.
func TestCheckConfigCaseVariantKeyIsWarning(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	p, err := configPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"Alert_Process_Bps": 1000}`), 0o644); err != nil {
		t.Fatal(err)
	}
	r := CheckConfig()
	if !r.OK() {
		t.Fatalf("case-variant key failed the check: %+v", r.Problems)
	}
	if len(r.Problems) != 1 || !r.Problems[0].Warning {
		t.Fatalf("want one warning, got %+v", r.Problems)
	}
	if out := FormatConfigReport(r); !strings.Contains(out, "warning") || strings.Contains(out, "ignored at startup") {
		t.Errorf("report:\n%s", out)
	}
}

// A binding to something no keyboard sends can never fire — and because a
// rebound action gives up its default key, accepting it would silently
// disable the action. The check names it, and the keymap leaves the default
// where it was.
func TestUnpressableKeyBindingIsReportedAndIgnored(t *testing.T) {
	writeRawConfig(t, `{"keys": {"copy": "zz", "export": "control-x", "closed": "ctrl+g", "events-level": "f5"}}`)

	joined := strings.Join(problemStrings(CheckConfig()), "\n")
	for _, want := range []string{"copy = zz", "export = control-x"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in:\n%s", want, joined)
		}
	}
	for _, fine := range []string{"closed = ctrl+g", "events-level = f5"} {
		if strings.Contains(joined, fine) {
			t.Errorf("%q is a real key and must not be reported:\n%s", fine, joined)
		}
	}

	km := newKeymap(map[string]string{"copy": "zz", "closed": "ctrl+g"})
	if got := km.toDefault[defaultKeys["copy"]]; got != defaultKeys["copy"] {
		t.Errorf("a bad binding took the default key away: %q still maps to %q", defaultKeys["copy"], got)
	}
	if _, bound := km.toDefault["zz"]; bound {
		t.Error("the unpressable key was entered in the keymap")
	}
	if got := km.toDefault["ctrl+g"]; got != defaultKeys["closed"] {
		t.Errorf("ctrl+g maps to %q, want the closed action's key", got)
	}
}

func TestValidKeyName(t *testing.T) {
	for _, ok := range []string{"x", "X", "?", "+", "é", "ctrl+x", "alt+x", "ctrl+alt+x", "shift+tab", "enter", "f1", "f20", "ctrl+up", "pgdown", "space"} {
		if !validKeyName(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "zz", "control-x", "ctrl+", "ctrl+xx", "f21", "f0", "Enter ", "ctrl+ctrl+"} {
		if validKeyName(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}

func TestHasViewMatchesTheWayViewDoes(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	writeRawConfig(t, `{"views":[{"name":"VPN","tab":4},{"name":"  ","tab":1}]}`)
	for _, name := range []string{"VPN", "vpn", " vpn "} {
		if !HasView(name) {
			t.Errorf("HasView(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"", "other", "vp"} {
		if HasView(name) {
			t.Errorf("HasView(%q) = true, want false", name)
		}
	}
	writeRawConfig(t, `{not json`)
	if HasView("vpn") {
		t.Error("a config that cannot be read has no views")
	}
}

// Notepad and other editors begin a saved file with a UTF-8 byte-order mark,
// which encoding/json rejects: a hand-edited config would be ignored whole, and
// without a word to the person who could not see the mark. The loader, the
// checker, baseline files and snapshots all accept it.
func TestByteOrderMarkIsAccepted(t *testing.T) {
	const bom = "\xef\xbb\xbf"

	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	writeRawConfig(t, bom+`{"hide_noise": true, "refresh_ms": 3000, "watchlist": ["8.8.8.8"]}`)
	c, state := loadConfig()
	if state != configLoaded || !c.HideNoise || c.RefreshMs != 3000 || len(c.Watchlist) != 1 {
		t.Errorf("a config with a BOM was not applied: state=%v config=%+v", state, c)
	}
	if r := CheckConfigFast(); !r.OK() || len(problemStrings(r)) != 0 {
		t.Errorf("the checker rejects a file the loader accepts: %v", problemStrings(r))
	}

	dir := t.TempDir()
	bl := dir + "/base.json"
	if err := os.WriteFile(bl, []byte(bom+`{"saved_at":"2026-01-01T00:00:00Z","host":"h","listeners":["tcp|0.0.0.0:22"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := BaselineCheckFile(bl, nil); err != nil {
		t.Errorf("a baseline file with a BOM: %v", err)
	}

	if _, err := decodeSnapshot([]byte(bom + `{"hostname":"h","interfaces":[],"ports":[],"connections":[],"processes":[]}`)); err != nil {
		t.Errorf("a snapshot with a BOM: %v", err)
	}
}

// A config that is a symlink is managed by something else (home-manager, stow,
// a dotfiles repo). Renaming a temp file over it replaced the link with a
// regular file: the managed copy never saw the change and the manager later
// refused to touch a file it no longer owned. The write goes to the target.
func TestAtomicWriteFollowsASymlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "managed", "real.json")
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "config.json")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}

	if err := writeFileAtomic(link, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the symlink was replaced by a regular file: %v %v", fi, err)
	}
	if b, _ := os.ReadFile(real); string(b) != "new" {
		t.Errorf("the managed file holds %q, want the new contents", b)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".config.json.tmp*")); len(left) != 0 {
		t.Errorf("temp files left beside the link: %v", left)
	}

	// A relative link, and a path that does not exist yet, both still work.
	rel := filepath.Join(dir, "rel.json")
	if err := os.Symlink("managed/real.json", rel); err == nil {
		if err := writeFileAtomic(rel, []byte("via relative"), 0o644); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(real); string(b) != "via relative" {
			t.Errorf("a relative link was not followed: %q", b)
		}
	}
	fresh := filepath.Join(dir, "sub", "fresh.json")
	if err := writeFileAtomic(fresh, []byte("x"), 0o644); err != nil {
		t.Errorf("creating a new file: %v", err)
	}
}

// Saving the config ran on nearly every keypress and threw the error away, so a
// read-only or full config directory looked exactly like a working one until
// the next launch came up with the old settings. The footer says so now.
func TestAFailedSaveIsShownInTheFooter(t *testing.T) {
	t.Cleanup(func() { noteSaveResult(nil) })

	m := routesModel()
	m.w, m.h = 160, 40
	// A config "directory" that sits under a regular file cannot be created.
	t.Setenv("XDG_CONFIG_HOME", "/dev/null")
	m.saveConfig()
	if note := saveFailureNotice(); !strings.Contains(note, "settings not saved") {
		t.Fatalf("a failed save left no notice: %q", note)
	}
	if view := stripANSI(m.View()); !strings.Contains(view, "settings not saved") {
		t.Errorf("the footer does not say the settings were not saved:\n%s", view)
	}

	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m.saveConfig()
	if note := saveFailureNotice(); note != "" {
		t.Errorf("a successful save did not clear the notice: %q", note)
	}
}

func TestAnUnreadableConfigSaysItWillNotBeSaved(t *testing.T) {
	t.Cleanup(func() { noteSaveResult(nil) })
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := routesModel()
	m.configUnsafe = true
	m.saveConfig()
	if note := saveFailureNotice(); !strings.Contains(note, "left untouched") {
		t.Errorf("an unreadable config drops this session's changes without a word: %q", note)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "ducknetview", "config.json")); err == nil {
		t.Error("the unreadable config was overwritten")
	}
}

// A config that exists but cannot be read is not "no config file yet": that
// wording hid the real error, and still exited 2. Reading a directory is a read
// error everywhere, root included, which a permission test is not.
func TestCheckConfigExplainsAnUnreadableFile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	p, err := configPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p, 0o755); err != nil { // config.json is a directory
		t.Fatal(err)
	}
	r := CheckConfigFast()
	if !r.Fatal {
		t.Fatalf("an unreadable config should be fatal: %+v", r)
	}
	out := FormatConfigReport(r)
	if strings.Contains(out, "no config file yet") {
		t.Errorf("the report calls an unreadable file a missing one:\n%s", out)
	}
	if !strings.Contains(out, "cannot read the config file") {
		t.Errorf("the report does not say what is wrong:\n%s", out)
	}
}
