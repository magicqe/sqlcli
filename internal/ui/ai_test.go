package ui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"sqlcli/internal/ai"
	"sqlcli/internal/config"
)

// fakeAI answers every request with a fixed suggestion and records them.
type fakeAI struct {
	answer   string
	external bool
	reqs     []ai.Request
}

func (f *fakeAI) Complete(_ context.Context, r ai.Request) (string, error) {
	f.reqs = append(f.reqs, r)
	return f.answer, nil
}
func (f *fakeAI) Name() string               { return "gpu" }
func (f *fakeAI) External() bool             { return f.external }
func (f *fakeAI) Warm(context.Context) error { return nil }

func aiModel(answer string) (*Model, *fakeAI) {
	m := mouseModel()
	m.cfg.AI.Inline, m.cfg.AI.DelayMS, m.cfg.AI.SendMetadata = true, 1, true
	f := &fakeAI{answer: answer}
	m.aiProv, m.aiUse, m.aiSchema = f, "gpu", ai.NewSchemaCache()
	m.focus = focusEditor
	return m, f
}

func TestAIGhostFlow(t *testing.T) {
	m, f := aiModel("dept d on d.deptno = e.deptno")
	m.ed.SetText("select * from emp e join")
	m.ed.SetCursor(0, 24)
	typeText(m, " ") // a change; drain waits out the pause and gets the answer
	if m.ed.Ghost() != "dept d on d.deptno = e.deptno" || len(f.reqs) == 0 {
		t.Fatalf("ghost %q, %d request(s)", m.ed.Ghost(), len(f.reqs))
	}
	r := f.reqs[len(f.reqs)-1]
	if r.Prefix != "select * from emp e join " || r.Suffix != "" {
		t.Fatalf("request: %+v", r)
	}
	if !strings.Contains(screen(m), "join dept d on d.deptno = e.deptno") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	if s := ansi.Strip(m.statusLine()); !strings.Contains(s, "AI gpu") {
		t.Fatalf("status: %q", s)
	}
	press(m, key(tea.KeyTab)) // Tab accepts
	if m.ed.Text() != "select * from emp e join dept d on d.deptno = e.deptno" || m.ed.Ghost() != "" {
		t.Fatalf("accept: %q", m.ed.Text())
	}

	// Esc drops it; any other key too (and types as usual)
	m.ed.SetText("select ")
	m.ed.SetCursor(0, 7)
	typeText(m, "1")
	press(m, key(tea.KeyEscape))
	if m.ed.Ghost() != "" || m.ed.Text() != "select 1" {
		t.Fatalf("esc: %q %q", m.ed.Ghost(), m.ed.Text())
	}
	typeText(m, " ")
	typeText(m, "x")
	if m.ed.Text() != "select 1 x" {
		t.Fatalf("typing over a ghost: %q", m.ed.Text())
	}

	// no suggestion inside a line
	n := len(f.reqs)
	m.ed.SetText("select  from dual")
	m.ed.SetCursor(0, 7)
	typeText(m, "x")
	if len(f.reqs) != n || m.ed.Ghost() != "" {
		t.Fatal("no suggestions inside text")
	}

	// AI off for a connection: no requests
	off := false
	m.cfg.Connections[0].AI = &off
	m.conn = nil // a connection-less tab doesn't check the switch...
	m.ed.SetText("x")
	m.ed.SetCursor(0, 1)
	typeText(m, "y")
	if len(f.reqs) == n {
		t.Fatal("without a connection AI still works")
	}
}

func TestAICommandAndMetadata(t *testing.T) {
	m, f := aiModel("1")
	// external provider and send_metadata off: no schema (no connection here anyway)
	f.external = true
	m.cfg.AI.SendMetadata = false
	m.ed.SetText("select ")
	m.ed.SetCursor(0, 7)
	typeText(m, "x")
	if len(f.reqs) == 0 || f.reqs[0].Schema != "" {
		t.Fatalf("no metadata: %+v", f.reqs)
	}
	// AI command: shows and switches the profile
	if u, err := aiCommand("AI"); u != "" || err != nil {
		t.Fatal("AI alone")
	}
	if u, err := aiCommand("ai CPU;"); u != "cpu" || err != nil {
		t.Fatalf("ai cpu: %q %v", u, err)
	}
	if _, err := aiCommand("AI turbo"); err == nil {
		t.Fatal("bad profile")
	}
	m.cfg.AI.GPU = config.AILocal{Endpoint: "http://127.0.0.1:1", Model: "x"}
	m.ed.SetText("AI off")
	press(m, key(tea.KeyF5))
	if m.aiProv != nil || m.aiUse != "off" || m.aiLabel() != "" || !strings.Contains(m.status, "AI profile: off") {
		t.Fatalf("AI off: %v %q", m.aiProv, m.aiUse)
	}
}

func TestAILabelColour(t *testing.T) {
	m, f := aiModel("1")
	label := func() string { return m.statusLine() }
	if strings.Contains(label(), "38;5;114") || strings.Contains(label(), "38;5;203") {
		t.Fatal("not known yet: neutral")
	}
	m.ed.SetText("select ")
	m.ed.SetCursor(0, 7)
	typeText(m, "x") // the fake answers
	if m.aiState != 1 || !strings.Contains(label(), "38;5;114") {
		t.Fatalf("answered: state %d\n%q", m.aiState, label())
	}
	m.aiSuggested(aiSuggestMsg{seq: m.aiSeq, err: errors.New("connection refused")})
	if m.aiState != -1 || !strings.Contains(label(), "38;5;203") {
		t.Fatalf("failed: state %d", m.aiState)
	}
	// a local model's warm-up turns it green; Claude's (no request) leaves it as it is
	m.aiState = 0
	m.aiWarmed(aiWarmMsg{use: "gpu"})
	if m.aiState != 1 {
		t.Fatal("local warm-up: green")
	}
	f.external, m.aiState = true, 0
	m.aiWarmed(aiWarmMsg{use: "gpu"})
	if m.aiState != 0 {
		t.Fatal("external: no warm-up request, still neutral")
	}
	m.aiWarmed(aiWarmMsg{use: "gpu", err: errors.New("no key")})
	if m.aiState != -1 {
		t.Fatal("warm-up error: red")
	}
}
