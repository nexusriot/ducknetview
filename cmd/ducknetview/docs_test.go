package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nexusriot/ducknetview/internal/probe"
	"github.com/nexusriot/ducknetview/internal/ui"
	"github.com/nexusriot/ducknetview/internal/version"
)

// The man page, the completions and the README are the only description of the
// command-line surface a user ever reads, and nothing in the build notices when
// a flag is added without them. These tests are that notice.

const (
	manPath      = "../../man/ducknetview.1"
	bashCompPath = "../../completions/ducknetview.bash"
	zshCompPath  = "../../completions/_ducknetview"
	readmePath   = "../../README.md"
)

var flagDefRe = regexp.MustCompile(`flag\.(?:Bool|String|Int|Int64|Float64|Duration)\("([a-z0-9-]+)"`)

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

// definedFlags lists the flags main.go registers. It reads the source rather
// than the flag package's global set, because flag.Parse has already run by the
// time a test could inspect it and the registrations live inside main().
func definedFlags(t *testing.T) []string {
	t.Helper()
	src := readFile(t, "main.go")
	matches := flagDefRe.FindAllStringSubmatch(src, -1)
	if len(matches) < 10 {
		t.Fatalf("found only %d flag definitions in main.go — the pattern has stopped matching", len(matches))
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		out = append(out, m[1])
	}
	return out
}

// mentionsFlag reports whether text documents exactly this flag. A plain
// substring search is not enough: "--metrics" occurs inside "--metrics-listen",
// so documenting only the longer one would look like documenting both.
func mentionsFlag(text, name string) bool {
	for _, m := range regexp.MustCompile(`--[a-z0-9-]+`).FindAllString(text, -1) {
		if m == "--"+name {
			return true
		}
	}
	return false
}

func TestFlagsDocumentedInManPage(t *testing.T) {
	// Roff escapes every hyphen as \-, so the escapes come out before the
	// search rather than being written into each expected string.
	man := strings.ReplaceAll(readFile(t, manPath), `\-`, "-")
	for _, name := range definedFlags(t) {
		if !mentionsFlag(man, name) {
			t.Errorf("flag --%s is not documented in %s", name, manPath)
		}
	}
}

func TestFlagsInCompletions(t *testing.T) {
	bash := readFile(t, bashCompPath)
	zsh := readFile(t, zshCompPath)
	for _, name := range definedFlags(t) {
		if !mentionsFlag(bash, name) {
			t.Errorf("flag --%s is missing from %s", name, bashCompPath)
		}
		// zsh spells each one '--name[description]', so the bracket is what
		// distinguishes a real entry from a mention inside another.
		if !strings.Contains(zsh, "'--"+name+"[") {
			t.Errorf("flag --%s is missing from %s", name, zshCompPath)
		}
	}
}

// TestTabNamesInCompletions keeps both completions offering every accepted
// --tab value, including the aliases: a completion that knows fewer values than
// the flag teaches users the flag is narrower than it is.
func TestTabNamesInCompletions(t *testing.T) {
	bash := readFile(t, bashCompPath)
	zsh := readFile(t, zshCompPath)
	for _, name := range ui.TabNames() {
		if !strings.Contains(bash, name) {
			t.Errorf("tab %q is missing from %s", name, bashCompPath)
		}
		if !strings.Contains(zsh, name) {
			t.Errorf("tab %q is missing from %s", name, zshCompPath)
		}
	}
}

func TestVersionIsConsistent(t *testing.T) {
	v := version.Version

	readme := readFile(t, readmePath)
	if want := "Current version: **" + v + "**"; !strings.Contains(readme, want) {
		t.Errorf("%s does not state %q", readmePath, want)
	}

	man := readFile(t, manPath)
	if want := `"ducknetview ` + v + `"`; !strings.Contains(man, want) {
		t.Errorf("%s header does not state %q", manPath, want)
	}

	changelog := readFile(t, "../../CHANGELOG.md")
	if want := "## " + v + " "; !strings.Contains(changelog, want) {
		t.Errorf("CHANGELOG.md has no entry for %s", v)
	}
}

// The metrics and the event kinds are an interface other software is written
// against: a Prometheus rule matches a series name, a hook matches a kind.
// Both are documented in README tables, and both are easy to add to without
// remembering the table exists.

// renderedMetricNames returns the series a scrape actually contains.
func renderedMetricNames(body string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`(?m)^# TYPE (ducknetview_[a-z_]+)`).FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

func TestEveryMetricIsDocumented(t *testing.T) {
	readme := readFile(t, readmePath)

	snap := probe.NetSnapshot{
		Hostname: "docs", TakenAt: time.Now(),
		Ifaces: []probe.IfaceInfo{{Name: "eth0", IsUp: true}},
		TCP:    &probe.TCPHealth{},
	}
	info := probe.ConnInfo{
		Ports: []probe.ListenPort{{Proto: "tcp", Local: "0.0.0.0:22", PID: 1, Process: "sshd", Backlog: 128}},
		Procs: []probe.ProcNet{{PID: 1, Name: "sshd"}},
		Conns: []probe.Conn{{Proto: "tcp", Local: "10.0.0.2:1", Remote: "8.8.8.8:443"}},
	}
	// RemoteHost set so the one conditional series is rendered too.
	stats := ui.SessionStats{Snap: snap, Info: info, RemoteHost: "faraway", EventCounts: map[string]int{"listener_up": 1}}

	names := append(
		renderedMetricNames(ui.FormatMetrics(snap, info, 0, false)),
		renderedMetricNames(ui.FormatLiveMetrics(stats, version.Version))...)
	if len(names) < 15 {
		t.Fatalf("only %d metrics rendered — the extraction has stopped working", len(names))
	}

	for _, name := range names {
		if !strings.Contains(readme, "`"+name+"`") {
			t.Errorf("metric %s is exported but not in the README's metrics table", name)
		}
	}
}

// eventKindsInSource reads the kinds the ui package can record. They are string
// literals at the call sites rather than a declared set, so the source is where
// the list lives.
func eventKindsInSource(t *testing.T) []string {
	t.Helper()

	files, err := filepath.Glob("../../internal/ui/*.go")
	if err != nil {
		t.Fatal(err)
	}
	add := regexp.MustCompile(`rec\.add\([a-zA-Z]+,\s*"([a-z_]+)"`)
	direct := regexp.MustCompile(`Kind:\s*"([a-z_]+)"`)

	seen := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, re := range []*regexp.Regexp{add, direct} {
			for _, m := range re.FindAllStringSubmatch(string(b), -1) {
				seen[m[1]] = true
			}
		}
	}

	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestEveryEventKindIsDocumented(t *testing.T) {
	readme := readFile(t, readmePath)

	kinds := eventKindsInSource(t)
	if len(kinds) < 10 {
		t.Fatalf("only %d event kinds found — the extraction has stopped working", len(kinds))
	}
	for _, kind := range kinds {
		if !strings.Contains(readme, "`"+kind+"`") {
			t.Errorf("event kind %q can be recorded but is not in the README's event-kind table", kind)
		}
	}
}

// A count written into prose is a drift source of its own: this one was wrong
// within a day of being written.
func TestActionCountInREADME(t *testing.T) {
	readme := readFile(t, readmePath)
	m := regexp.MustCompile(`rebinds any of the (\d+) actions`).FindStringSubmatch(readme)
	if m == nil {
		t.Fatal("the README no longer states how many actions are rebindable")
	}
	if want := strconv.Itoa(len(ui.Actions())); m[1] != want {
		t.Errorf("README says %s rebindable actions, there are %s", m[1], want)
	}
}

// The README describes the packaged unit in prose: who it runs as, where it
// keeps things, what it listens on, how it reloads and when it gives up. The
// unit is the source of truth, so each statement is checked against it.
func TestREADMEDescribesThePackagedUnitAccurately(t *testing.T) {
	unit := readFile(t, "../../packaging/ducknetview.service")
	// Prose is wrapped; a phrase must match wherever the line happens to break.
	doc := strings.Join(strings.Fields(readFile(t, readmePath)), " ")

	has := func(s, sub string) bool { return strings.Contains(s, sub) }
	for _, c := range []struct{ name, inUnit, inDoc string }{
		{"dynamic user", "DynamicUser=yes", "DynamicUser"},
		{"metrics address", "--metrics-listen 127.0.0.1:9847", "127.0.0.1:9847"},
		{"log directory", "LogsDirectory=ducknetview", "/var/log/ducknetview/"},
		{"state directory", "Environment=XDG_CONFIG_HOME=/var/lib/ducknetview", "/var/lib/ducknetview/ducknetview/"},
		{"reload by SIGHUP", "ExecReload=/bin/kill -HUP $MAINPID", "systemctl reload ducknetview"},
		{"config check before start", "ExecStartPre=/usr/bin/ducknetview --check-config", "refuses to start on a config that fails it"},
		{"start limit", "StartLimitBurst=5", "five attempts in two minutes"},
		{"start limit window", "StartLimitIntervalSec=120", "five attempts in two minutes"},
	} {
		if !has(unit, c.inUnit) {
			t.Errorf("%s: the unit no longer contains %q — update the README as well", c.name, c.inUnit)
		}
		if !has(doc, c.inDoc) {
			t.Errorf("%s: the README no longer says %q", c.name, c.inDoc)
		}
	}
	// "disabled": nothing in the package may enable it.
	if has(readFile(t, "../../build-deb.sh"), "systemctl enable") {
		t.Error("the README says the unit ships disabled, but build-deb.sh enables it")
	}
}

// ---- .gitignore and .dockerignore ------------------------------------------

// repoRoot is the top of the checkout, or "" when the tests are running from a
// source tarball or without git, where there is nothing to ask.
func repoRoot(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		return ""
	}
	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	cmd.Dir = "../.."
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	abs, _ := filepath.Abs("../..")
	if strings.TrimSpace(string(out)) != abs {
		return "" // inside some other repository: its rules are not ours to test
	}
	return abs
}

// ignored asks git itself, rather than re-implementing its pattern rules, and
// without consulting the index, so a file that happens to be tracked cannot
// make an ignore rule look as though it works.
func ignored(t *testing.T, root, path string) bool {
	t.Helper()
	cmd := exec.Command("git", "check-ignore", "-q", "--no-index", path)
	cmd.Dir = root
	err := cmd.Run()
	if err == nil {
		return true
	}
	if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
		return false
	}
	t.Fatalf("git check-ignore %s: %v", path, err)
	return false
}

// Everything the build, the tests and the tool itself write into the tree must
// be ignored, or `git add .` commits it. The list is derived from the producers
// where it can be, so renaming a binary or an export updates what is checked.
func TestGitignoreCoversWhatTheToolingWrites(t *testing.T) {
	root := repoRoot(t)
	if root == "" {
		t.Skip("not a git checkout")
	}

	makefile := readFile(t, "../../Makefile")
	m := regexp.MustCompile(`(?m)^BINARY\s*:=\s*(\S+)`).FindStringSubmatch(makefile)
	if m == nil {
		t.Fatal("the Makefile no longer defines BINARY")
	}
	binary := m[1]

	// The CSV export's name comes from a format string in the UI code.
	export := readFile(t, "../../internal/ui/export.go")
	cm := regexp.MustCompile(`Sprintf\("(ducknetview_[^"]*\.csv)"`).FindStringSubmatch(export)
	if cm == nil {
		t.Fatal("cannot find the CSV export's file name format in internal/ui/export.go")
	}
	csvName := regexp.MustCompile(`%s`).ReplaceAllString(cm[1], "x") // every verb, whatever their number

	want := map[string]string{
		binary:                            "`make build` and build-deb.sh leave the binary here",
		"cmd/ducknetview/" + binary:       "`go build ./cmd/ducknetview` leaves it beside the sources",
		"build/anything.deb":              "packages are staged under build/",
		"build/ducknetview-linux-riscv64": "cross-builds go under build/",
		"build/pkg/usr/bin/" + binary:     "build-deb.sh stages a tree under build/",
		"coverage.out":                    "`make cover`",
		"internal/ui/ui.test":             "`go test -c`",
		"internal/ui/cpu.prof":            "`go test -cpuprofile`",
		csvName:                           "the TUI's CSV export lands in the working directory",
		"sub/dir/" + csvName:              "...wherever that directory is",
		"events.jsonl":                    "--log-events written into the working directory",
		"events.jsonl.1":                  "...and its rotated generation",
		"ducknetview.prom":                "--metrics redirected to a file",
		"main.go.orig":                    "what git mergetool leaves behind",
		"main.go.rej":                     "what patch leaves behind",
		"before.json":                     "the README's diff example",
		"golden.json":                     "the README's baseline example",
		"snap.json":                       "the README's --from example",
		binary + ".exe":                   "a Windows build",
		".idea/workspace.xml":             "an editor",
		".claude/settings.local.json":     "local tooling settings",
		".DS_Store":                       "macOS, which the README says is supported",
	}
	for p, why := range want {
		if !ignored(t, root, p) {
			t.Errorf(".gitignore does not cover %s (%s)", p, why)
		}
	}

	// Whatever `make clean` deletes is, by definition, something the build made.
	clean := regexp.MustCompile(`(?ms)^clean:\n(.*?)(?:\n\n|\z)`).FindStringSubmatch(makefile)
	if clean == nil {
		t.Fatal("the Makefile has no clean target")
	}
	for _, line := range strings.Split(clean[1], "\n") {
		fields := strings.Fields(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "-")))
		if len(fields) == 0 || (fields[0] != "rm") {
			continue
		}
		for _, f := range fields[1:] {
			if strings.HasPrefix(f, "-") {
				continue
			}
			f = strings.ReplaceAll(f, "$(BINARY)", binary)
			probe := f
			if !strings.Contains(f, ".") && !strings.Contains(f, "/") {
				probe = f + "/x" // a directory: check something inside it
			}
			if !ignored(t, root, probe) {
				t.Errorf("`make clean` removes %s but .gitignore does not cover it", f)
			}
		}
	}
}

// The opposite mistake is worse: an ignore rule that swallows a source file
// silently drops it from every commit.
func TestGitignoreDoesNotHideSources(t *testing.T) {
	root := repoRoot(t)
	if root == "" {
		t.Skip("not a git checkout")
	}
	cmd := exec.Command("git", "ls-files", "-ci", "--exclude-standard")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got != "" {
		t.Errorf("tracked files that .gitignore matches:\n%s", got)
	}
	for _, p := range []string{
		"cmd/ducknetview/main.go", "internal/ui/model.go", "internal/build/anything.go",
		"e2e/Dockerfile", "DEBIAN/control", "packaging/ducknetview.service",
		"completions/_ducknetview", "man/ducknetview.1", "resources/1.png",
		"go.mod", "go.sum", "Makefile", ".gitignore", ".dockerignore", ".claude/commands/x.md",
	} {
		if ignored(t, root, p) {
			t.Errorf(".gitignore hides %s", p)
		}
	}
}

// The e2e image copies the tree and builds inside it. .dockerignore has to keep
// the developer's leftovers out without removing anything the build needs.
func TestDockerignoreKeepsLeftoversOutOfTheImage(t *testing.T) {
	dockerfile := readFile(t, "../../e2e/Dockerfile")
	if !strings.Contains(dockerfile, "COPY . .") {
		t.Skip("the image no longer copies the whole tree; .dockerignore matters less")
	}
	var patterns []string
	for _, l := range strings.Split(readFile(t, "../../.dockerignore"), "\n") {
		l = strings.TrimSpace(l)
		if l != "" && !strings.HasPrefix(l, "#") {
			patterns = append(patterns, l)
		}
	}
	excludes := func(p string) bool {
		for _, pat := range patterns {
			if p == pat || strings.HasPrefix(p, pat+"/") {
				return true
			}
			if ok, _ := filepath.Match(pat, p); ok {
				return true
			}
		}
		return false
	}
	for _, p := range []string{".git", "build", "coverage.out", "ducknetview", "cmd/ducknetview/ducknetview", "ducknetview_ports_x.csv"} {
		if !excludes(p) {
			t.Errorf(".dockerignore lets %s into the image", p)
		}
	}
	// What the image's own steps read: modules, the sources, and the suite.
	for _, p := range []string{"go.mod", "go.sum", "cmd/ducknetview/main.go", "internal/ui/model.go", "internal/probe/collect.go", "e2e/entrypoint.sh", "e2e/cli_test.go"} {
		if excludes(p) {
			t.Errorf(".dockerignore removes %s, which the e2e image needs", p)
		}
	}
}

// The amd64 package was once linked statically against the build host's glibc
// with cgo on, and crashed with SIGFPE on any systemd host running a different
// glibc than the one it was built on — in every mode that reads the host. The
// script must never go back to that, and CI must run what it packages.
func TestPackageBinaryDoesNotDependOnTheTargetsLibc(t *testing.T) {
	script := readFile(t, "../../build-deb.sh")
	if strings.Contains(script, "-linkmode external") || strings.Contains(script, "-extldflags") {
		t.Error("build-deb.sh links the binary against the build host's libc")
	}
	var builds int
	for _, l := range strings.Split(script, "\n") {
		if strings.Contains(l, "go build") && !strings.HasPrefix(strings.TrimSpace(l), "#") {
			builds++
			if !strings.Contains(l, "CGO_ENABLED=0") {
				t.Errorf("a go build in build-deb.sh does not disable cgo: %s", strings.TrimSpace(l))
			}
		}
	}
	if builds != 1 {
		t.Errorf("build-deb.sh has %d go build lines; every architecture should share one, so none can differ", builds)
	}
	ci := readFile(t, "../../.github/workflows/ci.yml")
	if !strings.Contains(ci, "dpkg-deb -x") || !strings.Contains(ci, `"$bin" --json`) {
		t.Error("CI no longer unpacks the .deb and runs the binary it contains")
	}
}

// `#!/bin/env` exists only where /bin happens to be a symlink to /usr/bin;
// env is /usr/bin/env everywhere. And a script that is not executable is a
// script `make deb` cannot run.
func TestScriptsAreRunnable(t *testing.T) {
	var scripts []string
	for _, pattern := range []string{"../../*.sh", "../../e2e/*.sh"} {
		m, _ := filepath.Glob(pattern)
		scripts = append(scripts, m...)
	}
	if len(scripts) < 4 {
		t.Fatalf("found only %d scripts: %v", len(scripts), scripts)
	}
	for _, s := range scripts {
		first := strings.SplitN(readFile(t, s), "\n", 2)[0]
		if first != "#!/usr/bin/env bash" {
			t.Errorf("%s starts with %q, want #!/usr/bin/env bash", s, first)
		}
		if fi, err := os.Stat(s); err != nil || fi.Mode()&0o111 == 0 {
			t.Errorf("%s is not executable", s)
		}
	}
}

// Every Makefile target is something a contributor can type, and the README is
// where they look for what it does. A target added without a line there is
// invisible; a line for a target that was renamed is a command that fails.
func TestEveryMakeTargetIsInTheREADME(t *testing.T) {
	mk := readFile(t, "../../Makefile")
	m := regexp.MustCompile(`(?m)^\.PHONY:(.*)$`).FindStringSubmatch(mk)
	if m == nil {
		t.Fatal("the Makefile no longer declares .PHONY targets")
	}
	doc := readFile(t, readmePath)
	for _, target := range strings.Fields(m[1]) {
		if !strings.Contains(doc, "`make "+target+"`") && !(target == "all" && strings.Contains(doc, "`make` / `make all`")) {
			t.Errorf("the README has no entry for `make %s`", target)
		}
	}
	// ...and the reverse: a documented target must exist.
	declared := map[string]bool{}
	for _, tg := range strings.Fields(m[1]) {
		declared[tg] = true
	}
	for _, line := range strings.Split(doc, "\n") {
		if !strings.HasPrefix(line, "| `make") {
			continue
		}
		for _, tg := range regexp.MustCompile("`make ([a-z0-9-]+)`").FindAllStringSubmatch(line, -1) {
			if !declared[tg[1]] {
				t.Errorf("the README documents `make %s`, which the Makefile does not declare", tg[1])
			}
		}
	}
}

// The layout section is the README's map of the repository. Anything tracked at
// the top level has to be on it.
func TestEveryTopLevelEntryIsOnTheREADMEMap(t *testing.T) {
	root := repoRoot(t)
	if root == "" {
		t.Skip("not a git checkout")
	}
	cmd := exec.Command("git", "ls-files")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	doc := readFile(t, readmePath)
	layout := doc[strings.Index(doc, "## Project layout"):]
	layout = layout[:strings.Index(layout[3:], "\n---")+3]
	seen := map[string]bool{}
	for _, f := range strings.Fields(string(out)) {
		top := strings.SplitN(f, "/", 2)[0]
		if seen[top] {
			continue
		}
		seen[top] = true
		if !strings.Contains(layout, top) {
			t.Errorf("%s is tracked at the top level and missing from the README's Project layout", top)
		}
	}
}

// e2e/README.md has its own layout table.
func TestEveryE2EFileIsInItsREADME(t *testing.T) {
	doc := readFile(t, "../../e2e/README.md")
	entries, err := os.ReadDir("../../e2e")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() == "README.md" {
			continue
		}
		if !strings.Contains(doc, e.Name()) {
			t.Errorf("e2e/%s is not in e2e/README.md", e.Name())
		}
	}
}

// The README and the man page both say how long a scrape is reused.
func TestScrapeCacheIsDocumentedAndMatches(t *testing.T) {
	words := map[time.Duration]string{5 * time.Second: "five seconds"}
	w, ok := words[metricsCacheTTL]
	if !ok {
		t.Fatalf("metricsCacheTTL is %v: extend this test and the docs", metricsCacheTTL)
	}
	if !strings.Contains(strings.Join(strings.Fields(readFile(t, readmePath)), " "), "A scrape is reused for "+w) {
		t.Errorf("the README does not say a scrape is reused for %s", w)
	}
	if !strings.Contains(strings.Join(strings.Fields(readFile(t, manPath)), " "), "cached for "+w) {
		t.Errorf("the man page does not say scrapes are cached for %s", w)
	}
}

// The README says which Go to build with and which libraries it is built on;
// go.mod and the CI workflow are what actually decide both.
func TestGoVersionAndDependenciesMatchTheREADME(t *testing.T) {
	mod := readFile(t, "../../go.mod")
	m := regexp.MustCompile(`(?m)^go (\d+\.\d+)`).FindStringSubmatch(mod)
	if m == nil {
		t.Fatal("go.mod has no go directive")
	}
	doc := readFile(t, readmePath)
	if !strings.Contains(doc, "Requires Go "+m[1]+" or newer") {
		t.Errorf("go.mod says go %s and the README says otherwise", m[1])
	}
	ci := readFile(t, "../../.github/workflows/ci.yml")
	for _, v := range regexp.MustCompile(`go-version: "([^"]+)"`).FindAllStringSubmatch(ci, -1) {
		if v[1] != m[1] {
			t.Errorf("CI builds with Go %s, go.mod says %s", v[1], m[1])
		}
	}
	for lib, mod2 := range map[string]string{
		"Bubble Tea": "charmbracelet/bubbletea", "bubbles": "charmbracelet/bubbles", "lipgloss": "charmbracelet/lipgloss",
		"tcell": "gdamore/tcell", "gopsutil/v4": "shirou/gopsutil/v4", "atotto/clipboard": "atotto/clipboard",
	} {
		if !strings.Contains(doc, lib) {
			t.Errorf("the README's Built with list lost %s", lib)
		}
		if !strings.Contains(mod, mod2) {
			t.Errorf("the README names %s but go.mod does not require %s", lib, mod2)
		}
	}
}

// A relative link or an in-page anchor that points nowhere is invisible until
// someone clicks it. Every one in the documentation has to resolve.
func TestDocumentationLinksResolve(t *testing.T) {
	slug := func(h string) string {
		h = strings.ToLower(strings.TrimSpace(h))
		var b strings.Builder
		for _, r := range h {
			switch {
			case r == ' ' || r == '-':
				b.WriteRune('-')
			case r == '_' || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r > 127:
				b.WriteRune(r)
			}
		}
		return b.String()
	}
	anchors := func(doc string) map[string]bool {
		out := map[string]bool{}
		for _, line := range strings.Split(doc, "\n") {
			if strings.HasPrefix(line, "#") {
				out[slug(strings.TrimLeft(line, "# "))] = true
			}
		}
		for _, m := range regexp.MustCompile(`<a id="([^"]+)"`).FindAllStringSubmatch(doc, -1) {
			out[m[1]] = true
		}
		return out
	}
	link := regexp.MustCompile(`!?\[[^\]]*\]\(([^)\s]+)\)`)
	for _, f := range []string{"../../README.md", "../../ROADMAP.md", "../../CHANGELOG.md", "../../e2e/README.md"} {
		doc := readFile(t, f)
		own := anchors(doc)
		for _, m := range link.FindAllStringSubmatch(doc, -1) {
			target := m[1]
			if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") || strings.HasPrefix(target, "mailto:") {
				continue
			}
			file, frag, _ := strings.Cut(target, "#")
			if file == "" {
				if frag != "" && !own[frag] {
					t.Errorf("%s: the anchor #%s matches no heading or <a id>", filepath.Base(f), frag)
				}
				continue
			}
			p := filepath.Join(filepath.Dir(f), file)
			if _, err := os.Stat(p); err != nil {
				t.Errorf("%s: the link %q points at a file that does not exist", filepath.Base(f), target)
				continue
			}
			if frag != "" && strings.HasSuffix(file, ".md") && !anchors(readFile(t, p))[frag] {
				t.Errorf("%s: the link %q names an anchor that %s does not have", filepath.Base(f), target, file)
			}
		}
	}
}
