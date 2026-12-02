package ui

import (
	"fmt"
	"strings"
)

// Text pasted from other programs (Teams, Outlook, web pages, Word) can
// carry characters that look like nothing, or like a plain space, but
// that Oracle compares as they are, so `where name = '...'` never
// matches: NUL bytes (UTF-16 text read byte by byte puts a 0 before every
// ASCII letter), other control characters, zero-width spaces and joiners,
// byte order marks, soft hyphens, direction marks, and non-breaking
// spaces. cleanInput removes them, turns non-breaking spaces into plain
// spaces and CR LF / CR into LF.

// cleanInput returns s without invisible characters and the number of
// characters removed or replaced.
func cleanInput(s string) (string, int) {
	if isPlain(s) {
		return s, 0
	}
	n := 0
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\r':
			b.WriteRune('\n')
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0: // control characters, NUL included
			n++
		case r == 0xa0 || r == 0x2007 || r == 0x202f || r == 0x2002 || r == 0x2003 || r == 0x2009: // non-breaking and other wide spaces
			b.WriteRune(' ')
			n++
		case r == 0xad || r >= 0x200b && r <= 0x200f || r >= 0x202a && r <= 0x202e ||
			r >= 0x2060 && r <= 0x2064 || r >= 0x2066 && r <= 0x2069 || r == 0xfeff: // soft hyphen, zero-width, direction marks, BOM
			n++
		default:
			b.WriteRune(r)
		}
	}
	return b.String(), n
}

// isPlain reports quickly that s needs no cleaning (printable ASCII, tab, LF).
func isPlain(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 0x80 || c < 0x20 && c != '\n' && c != '\t' || c == 0x7f {
			return false
		}
	}
	return true
}

// cleanNote is the status message after cleaning n characters.
func cleanNote(n int) string {
	return fmt.Sprintf("%d invisible character(s) removed from the input (NUL, zero-width or non-breaking spaces ...)", n)
}
