package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestCleanInput(t *testing.T) {
	cases := []struct {
		in, want string
		n        int
	}{
		{"select 1 from dual", "select 1 from dual", 0},
		{"\x00A\x00B\x00C", "ABC", 3},       // UTF-16 read byte by byte
		{"ABC\u00a0DEF", "ABC DEF", 1},      // non-breaking space
		{"\u200bABC\ufeff", "ABC", 2},       // zero-width space, BOM
		{"a\r\nb\rc", "a\nb\nc", 0},         // line ends
		{"Žofia\t'x'", "Žofia\t'x'", 0},     // real letters and tabs stay
		{"x\u00ady\u200e\u202az", "xyz", 3}, // soft hyphen, direction marks
	}
	for _, c := range cases {
		got, n := cleanInput(c.in)
		if got != c.want || n != c.n {
			t.Errorf("cleanInput(%q) = %q, %d; want %q, %d", c.in, got, n, c.want, c.n)
		}
	}
}

func TestPasteIsCleaned(t *testing.T) {
	m := mouseModel()
	m.focus = focusEditor
	m.ed.SetText("select * from t where name = ''")
	m.ed.SetCursor(0, 30)
	m.Update(tea.PasteMsg{Content: "\x00K\x00o\x00v\x00a\u00a0\u200bS"})
	if got := m.ed.Text(); got != "select * from t where name = 'Kova S'" {
		t.Fatalf("editor: %q", got)
	}
	if !strings.Contains(m.status, "6 invisible character(s) removed") {
		t.Fatalf("status %q", m.status)
	}

	// a paste that arrives as typed keys (Windows Terminal)
	m.ed.SetText("")
	for _, k := range []tea.KeyPressMsg{{Code: 'a', Text: "a"}, {Text: "\x00"}, {Code: 'b', Text: "b"}, {Code: 0xa0, Text: "\u00a0"}, {Code: 'c', Text: "c"}} {
		press(m, k)
	}
	if got := m.ed.Text(); got != "ab c" {
		t.Fatalf("typed: %q", got)
	}

	// prompts and the text panel too
	press(m, key('k', tea.ModCtrl))
	press(m, key('f'))
	m.Update(tea.PasteMsg{Content: "em\u200bp"})
	if string(m.prompt.input) != "emp" {
		t.Fatalf("prompt: %q", string(m.prompt.input))
	}
}
