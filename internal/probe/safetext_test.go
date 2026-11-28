package probe

import (
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
)

func TestSafeText(t *testing.T) {
	cases := []struct{ in, want string }{
		{"nginx", "nginx"},
		{"", ""},
		{"naïve-日本語 ✓", "naïve-日本語 ✓"},             // ordinary non-ASCII is left alone
		{"a b\"c\\d=e", "a b\"c\\d=e"},             // quotes, backslashes and = are not control characters
		{"e\x1b]0;PWNED\x07", `e\x1b]0;PWNED\x07`}, // retitle the window
		{"x\x1b[2Jclr", `x\x1b[2Jclr`},             // clear the screen
		{"line1\nFAKE alert", `line1\nFAKE alert`}, // forge a log line
		{"a\rb\tc", `a\rb\tc`},                     // overwrite the line; break TSV
		{"del\x7f", `del\x7f`},
		{"c1\u009b31m", `c1\x9b31m`},                                   // 8-bit CSI, which a terminal reads as ESC [
		{"bad\xffutf8", `bad\xffutf8`},                                 // invalid UTF-8 is shown, not dropped
		{"rtl" + string(rune(0x202e)) + "exe.txt", `rtl\u202eexe.txt`}, // bidi override: "txt.exe" reads as "exe.txt"
		{"sep" + string(rune(0x2028)) + "x", `sep\u2028x`},
	}
	for _, c := range cases {
		if got := SafeText(c.in); got != c.want {
			t.Errorf("SafeText(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// The output must never contain anything a terminal would act on, whatever
// went in.
func TestSafeTextOutputIsInert(t *testing.T) {
	var all strings.Builder
	for r := rune(0); r < 0x300; r++ {
		all.WriteRune(r)
	}
	all.WriteString("\xff\xfe‮⁦ ")
	out := SafeText(all.String())
	for _, r := range out {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == 0x2028 || (r >= 0x202a && r <= 0x202e) {
			t.Fatalf("U+%04X survived: %q", r, out)
		}
	}
}

func TestSafeTextDoesNotAllocateForCleanText(t *testing.T) {
	if n := testing.AllocsPerRun(100, func() { _ = SafeText("i2pd-daemon ✓") }); n != 0 {
		t.Errorf("a clean string allocated %v times; this runs for every socket on every poll", n)
	}
}

// The pure-Go user lookup reads /etc/passwd only, so an owner that exists only
// in NSS (a systemd DynamicUser) has no name. A blank cell reads as an unknown
// process; the number is what ps shows.
func TestUIDLabel(t *testing.T) {
	if got := uidLabel([]uint32{61234, 61234, 61234, 61234}); got != "61234" {
		t.Errorf("uidLabel = %q, want the real uid", got)
	}
	if got := uidLabel(nil); got != "" {
		t.Errorf("no uid at all should stay blank, got %q", got)
	}
	if got := uidLabel([]uint32{0}); got != "0" {
		t.Errorf("root's uid = %q", got)
	}
}

// Whatever the host's user database holds, the current process is always owned
// by someone, so its ProcessDetail must never come back with no owner.
func TestProcessDetailAlwaysNamesTheOwner(t *testing.T) {
	d, err := ProcessDetail(int32(os.Getpid()))
	if err != nil {
		t.Skipf("cannot inspect ourselves here: %v", err)
	}
	if d.User == "" {
		t.Error("the owner of this very process is blank")
	}
}

// The kernel accepts any byte but '/', ':' and white space in an interface
// name, and VPN and container software picks them. The name is escaped before it
// is drawn; the kind is still worked out from the real one.
func TestInterfaceNamesCannotDriveTheTerminal(t *testing.T) {
	ii := baseIfaceInfo(net.Interface{Name: "wg\x1b]0;PWN\x07", MTU: 1420, Flags: net.FlagUp})
	if strings.ContainsAny(ii.Name, "\x1b\x07") {
		t.Errorf("the interface name still carries control characters: %q", ii.Name)
	}
	if !strings.HasPrefix(ii.Name, "wg") || !ii.IsUp || ii.MTU != 1420 {
		t.Errorf("the rest of the record is wrong: %+v", ii)
	}
	if got := baseIfaceInfo(net.Interface{Name: "docker0"}).Kind; got != IfaceDockerBridge {
		t.Errorf("docker0 classified as %v: the kind must come from the raw name", got.Label())
	}
}

// Routes, neighbours and Wi-Fi each carry an interface name of their own, read
// from /proc or netlink rather than from the interface list.
func TestRouteInterfaceNamesAreEscaped(t *testing.T) {
	const evil = "wg\x1b]0;PWN\x07"
	dir := t.TempDir()
	v4 := dir + "/route"
	if err := os.WriteFile(v4, []byte("Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n"+
		evil+"\t00000000\t0101A8C0\t0003\t0\t0\t100\t00000000\t0\t0\t0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	routes, err := readRoutes4(v4)
	if err != nil || len(routes) == 0 {
		t.Fatalf("readRoutes4: %v (%d routes)", err, len(routes))
	}
	for _, r := range routes {
		if strings.ContainsAny(r.Iface, "\x1b\x07") {
			t.Errorf("route interface %q still has control characters", r.Iface)
		}
	}

	v6 := dir + "/ipv6_route"
	line := "00000000000000000000000000000000 00 00000000000000000000000000000000 00 fe800000000000000000000000000001 00000064 00000001 00000000 00000003 " + evil + "\n"
	if err := os.WriteFile(v6, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	routes6, err := readRoutes6(v6)
	if err != nil || len(routes6) == 0 {
		t.Fatalf("readRoutes6: %v (%d routes)", err, len(routes6))
	}
	for _, r := range routes6 {
		if strings.ContainsAny(r.Iface, "\x1b\x07") {
			t.Errorf("IPv6 route interface %q still has control characters", r.Iface)
		}
	}
}

// The README says how many network namespaces are scanned per poll, in two
// places.
func TestREADMEStatesTheNamespaceCap(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.Join(strings.Fields(string(b)), " ")
	if !strings.Contains(doc, fmt.Sprintf("At most %d namespaces are scanned per poll", maxNetNS)) {
		t.Errorf("the README does not say that at most %d namespaces are scanned per poll", maxNetNS)
	}
	if !strings.Contains(doc, fmt.Sprintf("more than %d namespaces exist", maxNetNS)) {
		t.Errorf("the netns_limited row does not say more than %d namespaces", maxNetNS)
	}
}
