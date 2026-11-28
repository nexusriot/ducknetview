package ui

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// The README states numbers, lists and examples that the code enforces. None
// of them is checked by the compiler, and each one that drifts is a user
// reading something false. These tests are the notice.

const readmeFile = "../../README.md"

func readme(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(readmeFile)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The limits the README quotes must be the ones the code uses.
func TestREADMEStatesTheLimitsTheCodeEnforces(t *testing.T) {
	doc := readme(t)
	for _, c := range []struct{ what, phrase string }{
		{"event ring", fmt.Sprintf("most recent %d events", eventLimit)},
		{"events per kind per poll", fmt.Sprintf("at most %d events per kind", eventsPerPollLimit)},
		{"closed connections kept", fmt.Sprintf("the last %d connections that went away", closedConnLimit)},
		{"closed connections note", fmt.Sprintf("The last %d are retained", closedConnLimit)},
		{"usage days", fmt.Sprintf("keeping %d days", historyDays)},
		{"usage top N", fmt.Sprintf("the %d biggest processes and hosts", historyTopN)},
		{"usage days (config section)", fmt.Sprintf("(%d days, the %d biggest", historyDays, historyTopN)},
		{"talker tables", fmt.Sprintf("capped at %d entries", maxTalkers)},
		{"reverse-DNS caches", fmt.Sprintf("bounded at %d entries", dnsCacheMax)},
		{"alert hook timeout", fmt.Sprintf("a hook is given %d seconds", int(alertHookTimeout/time.Second))},
		{"remote fetch timeout", fmt.Sprintf("bounded at %d seconds", int(remoteTimeout/time.Second))},
		{"remote reply cap", fmt.Sprintf("A reply larger than %d MiB is refused", remoteMaxReply>>20)},
		{"remote timeout wording", fmt.Sprintf("no reply within %ds", int(remoteTimeout/time.Second))},
		{"event log rotation", fmt.Sprintf("rotated at %d MiB", eventLogMaxBytes>>20)},
		{"usage flush", "every five minutes"},
		{"external IP refresh", "auto-refreshed every 30 s"},
		{"enumeration floor", fmt.Sprintf("never runs more often than every %d seconds", int(connFetchFloor/time.Second))},
	} {
		if !strings.Contains(doc, c.phrase) {
			t.Errorf("README no longer says %q (%s) — either the limit changed or the text did", c.phrase, c.what)
		}
	}
	if trendFlushEvery != 5*time.Minute {
		t.Errorf("the README says history is flushed every five minutes; trendFlushEvery is %v", trendFlushEvery)
	}
}

// "all ten rules" and "the ten alert thresholds" count something the code
// defines. The notes section said seven for as long as three of them had
// existed.
func TestREADMEAlertRuleCountMatches(t *testing.T) {
	doc := readme(t)
	n := len(alertConfigKeys(t))
	words := map[int]string{7: "seven", 8: "eight", 9: "nine", 10: "ten", 11: "eleven", 12: "twelve", 13: "thirteen"}
	word, ok := words[n]
	if !ok {
		t.Fatalf("%d alert thresholds: extend the word list in this test", n)
	}
	re := regexp.MustCompile(`(?i)\b(?:all|the) (\w+) (?:alert thresholds|rules)\b`)
	found := 0
	for _, m := range re.FindAllStringSubmatch(doc, -1) {
		found++
		if !strings.EqualFold(m[1], word) {
			t.Errorf("README says %q where the code has %d (%s) alert thresholds: %q", m[1], n, word, m[0])
		}
	}
	if found == 0 {
		t.Error("the README no longer states how many alert thresholds there are; adjust this test if that was deliberate")
	}
}

func alertConfigKeys(t *testing.T) []string {
	t.Helper()
	var out []string
	for k := range configKeys() {
		if strings.HasPrefix(k, "alert_") {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// Every alert key in the config must have a row in the README's table, and
// every key in that table must exist.
func TestREADMEConfigTableMatchesTheStruct(t *testing.T) {
	doc := readme(t)
	table := doc[strings.Index(doc, "| Key | Type | Set by | Meaning |"):]
	table = table[:strings.Index(table, "\n\n")]
	documented := map[string]bool{}
	for _, row := range strings.Split(table, "\n") {
		cells := strings.Split(row, "|")
		if len(cells) < 3 {
			continue
		}
		// Only the first column names keys; the others mention key presses.
		for _, m := range regexp.MustCompile("`([a-z_]+)`").FindAllStringSubmatch(cells[1], -1) {
			documented[m[1]] = true
		}
	}
	for k := range configKeys() {
		if !documented[k] {
			t.Errorf("config key %q has no row in the README's configuration table", k)
		}
	}
	for k := range documented {
		if !configKeys()[k] {
			t.Errorf("the README documents config key %q, which the code does not read", k)
		}
	}
}

// The hidden_columns list is the set of keys the tables render.
func TestREADMEHiddenColumnsListMatchesTheCode(t *testing.T) {
	doc := readme(t)
	m := regexp.MustCompile("(?s)```\nage .*?```").FindString(doc)
	if m == "" {
		t.Fatal("the hidden_columns key list is gone from the README")
	}
	want := map[string]bool{}
	for _, k := range AllColumnKeys() {
		want[k] = true
	}
	got := map[string]bool{}
	for _, k := range strings.Fields(strings.Trim(m, "`")) {
		got[k] = true
	}
	for k := range want {
		if !got[k] {
			t.Errorf("column key %q is valid but not in the README list", k)
		}
	}
	for k := range got {
		if !want[k] {
			t.Errorf("the README lists column key %q, which nothing renders", k)
		}
	}
}

// Every key a user can press, as bound by default, is in the key tables.
func TestEveryDefaultKeyIsInTheREADME(t *testing.T) {
	doc := readme(t)
	section := doc[strings.Index(doc, "## Key bindings"):]
	section = section[:strings.Index(section, "## Build & run")]

	documented := map[string]bool{}
	for _, line := range strings.Split(section, "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := strings.Split(line, "|")
		if len(cells) < 3 {
			continue
		}
		for _, m := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(cells[1], -1) {
			documented[strings.ReplaceAll(m[1], `\|`, "|")] = true
		}
	}
	// The README spells a few keys as words.
	alias := map[string]string{" ": "space", `\`: `\`}
	for action, key := range defaultKeys {
		name := key
		if a, ok := alias[key]; ok {
			name = a
		}
		if !documented[name] && !documented[key] {
			t.Errorf("action %q is bound to %q by default and the README's key tables do not list it", action, name)
		}
	}
}

// Every JSON example in the README is something a user will paste. Each must
// be a config the checker accepts.
func TestREADMEConfigExamplesAreValid(t *testing.T) {
	doc := readme(t)
	blocks := regexp.MustCompile("(?s)```json\n(.*?)```").FindAllStringSubmatch(doc, -1)
	if len(blocks) < 2 {
		t.Fatalf("expected at least two JSON examples in the README, found %d", len(blocks))
	}
	for i, b := range blocks {
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		writeRawConfig(t, b[1])
		r := CheckConfigFast()
		if !r.OK() || len(problemStrings(r)) != 0 {
			t.Errorf("README JSON example %d is not a clean config:\n%s\n%s", i+1, b[1], strings.Join(problemStrings(r), "\n"))
		}
	}
}

// The README says how the DIR column is worked out and the one thing that
// fools it. The sentence is pinned to a probe test of the same behaviour.
func TestREADMEStatesTheDirectionHeuristicAndItsLimit(t *testing.T) {
	doc := strings.Join(strings.Fields(readme(t)), " ")
	for _, want := range []string{
		"an accepted socket carries its listener's port",
		"an *outbound* connection deliberately bound to a listener's own port",
		"is shown as `in`",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("the README no longer says %q about the DIR column", want)
		}
	}
}

// The reverse-DNS note and the alert windows quote constants.
func TestREADMEStatesTheDNSAndAlertWindows(t *testing.T) {
	doc := strings.Join(strings.Fields(readme(t)), " ")
	for _, c := range []struct{ what, phrase string }{
		{"DNS timeout", "have a 1.5 s timeout"},
		{"DNS batching", fmt.Sprintf("batches of %d with %d in flight", dnsBatchMax, dnsWorkers)},
		{"alert re-fire", "each firing at most once a minute per subject"},
		{"recovery hold-down", "back under the threshold for a minute"},
	} {
		if c.what == "recovery hold-down" {
			continue // worded per rule in the events table; checked by the constants below
		}
		if !strings.Contains(doc, c.phrase) {
			t.Errorf("README no longer says %q (%s)", c.phrase, c.what)
		}
	}
	if dnsTimeout != 1500*time.Millisecond {
		t.Errorf("dnsTimeout is %v; the README says 1.5 s", dnsTimeout)
	}
	if alertRefire != time.Minute || alertClearAfter != time.Minute {
		t.Errorf("alertRefire=%v alertClearAfter=%v; the README says a minute for both", alertRefire, alertClearAfter)
	}
}
