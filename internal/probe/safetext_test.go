package probe

import (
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
