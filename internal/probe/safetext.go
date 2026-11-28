package probe

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// SafeText makes a string that someone else chose safe to put on a terminal,
// in a log line or in a spreadsheet cell. A process name, a command line or a
// remote host's snapshot is written by whoever controls that process or host,
// and a terminal obeys what it is sent: an ESC in a name can retitle the
// window, clear the screen or rewrite what is already drawn, and a newline can
// forge a line in a log. Control characters are therefore replaced by their
// escaped spelling (\x1b, \n), which keeps them visible instead of dropping
// them silently, and so is the first thing noticed when something is wrong.
//
// What it escapes: C0 controls, DEL, the C1 range (which 8-bit terminals read
// as escape sequences), invalid UTF-8, the line and paragraph separators, and
// the bidirectional overrides that make a name read as something else. A
// string with none of those is returned unchanged and unallocated.
func SafeText(s string) string {
	if !needsEscaping(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case !unsafeRune(r):
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x100:
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
		i += size
	}
	return b.String()
}

func needsEscaping(s string) bool {
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if c < 0x20 || c == 0x7f {
				return true
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if (r == utf8.RuneError && size == 1) || unsafeRune(r) {
			return true
		}
		i += size
	}
	return false
}

func unsafeRune(r rune) bool {
	switch {
	case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
		return true
	case r == 0x2028, r == 0x2029: // line and paragraph separators
		return true
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069: // bidi embeddings, overrides, isolates
		return true
	}
	return false
}
