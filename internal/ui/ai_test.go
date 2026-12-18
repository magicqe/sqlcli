package ui

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
	asks     []string
}

func (f *fakeAI) Complete(_ context.Context, r ai.Request) (string, error) {
	f.reqs = append(f.reqs, r)
	return f.answer, nil
}
func (f *fakeAI) Name() string               { return "gpu" }
func (f *fakeAI) External() bool             { return f.external }
func (f *fakeAI) Warm(context.Context) error { return nil }
func (f *fakeAI) Ask(_ context.Context, q ai.Question) (string, error) {
	f.asks = append(f.asks, q.Schema.Shared+q.Instructions+"\n---\n"+q.Schema.Extra+q.Text)
	return f.answer, nil
}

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
	if len(f.reqs) == 0 || f.reqs[0].Schema != (ai.Schema{}) {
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

func TestAIFix(t *testing.T) {
	clip := fakeClipboard(t)
	m, f := aiModel("```sql\nselect customer_name\n  from orders;\n```\nWhy: CUSTMER_NAME is misspelled.")
	// nothing failed yet
	press(m, key(tea.KeyF6, tea.ModShift))
	if !strings.Contains(m.status, "Nothing to fix") {
		t.Fatalf("no failure: %q", m.status)
	}
	m.ed.SetText("select 1 from dual;\n\nselect custmer_name\n  from orders;")
	failed := "select custmer_name\n  from orders;"
	m.Update(execDoneMsg{tab: m.id, failStmt: failed, failErr: "ORA-00904: \"CUSTMER_NAME\": invalid identifier", err: errors.New("ORA-00904: \"CUSTMER_NAME\": invalid identifier")})
	if !strings.Contains(m.status, "Shift-F6: fix with AI") {
		t.Fatalf("hint after the error: %q", m.status)
	}
	press(m, key(tea.KeyF6, tea.ModShift))
	if m.mode != modeAIFix || len(f.asks) != 1 || !strings.Contains(f.asks[0], "ORA-00904") || !strings.Contains(f.asks[0], failed) {
		t.Fatalf("fix: mode %v asks %q status %q", m.mode, f.asks, m.status)
	}
	s := screen(m)
	for _, want := range []string{"AI fix (gpu)", "ORA-00904", "Why: CUSTMER_NAME is misspelled.", "- select custmer_name", "+ select customer_name", "    from orders;"} {
		if !strings.Contains(s, want) {
			t.Fatalf("preview lacks %q:\n%s", want, s)
		}
	}
	press(m, key('c'))
	if (*clip)[len(*clip)-1] != "select customer_name\n  from orders;" {
		t.Fatalf("copy: %q", *clip)
	}
	press(m, key(tea.KeyEnter))
	if m.mode != modeNormal || m.ed.Text() != "select 1 from dual;\n\nselect customer_name\n  from orders;" || m.ed.CursorRow() != 2 {
		t.Fatalf("replace: %q", m.ed.Text())
	}
	m.ed.HandleKey("ctrl+_", "")
	if m.ed.Text() != "select 1 from dual;\n\nselect custmer_name\n  from orders;" {
		t.Fatal("one undo step brings the old statement back")
	}
	// r replaces and runs (here: not connected)
	press(m, key(tea.KeyF6, tea.ModShift))
	press(m, key('r'))
	if !strings.HasPrefix(m.status, "Not connected") || !strings.Contains(m.ed.Text(), "customer_name") {
		t.Fatalf("replace and run: %q", m.status)
	}
	// the statement changed meanwhile: the fix goes to the cursor
	m.fixStmt = "select gone from nowhere;"
	m.ed.SetText("")
	press(m, key(tea.KeyF6, tea.ModShift))
	press(m, key(tea.KeyEnter))
	if m.ed.Text() != "select customer_name\n  from orders;" || !strings.Contains(m.status, "inserted at the cursor") {
		t.Fatalf("not found: %q %q", m.ed.Text(), m.status)
	}
	// AI off
	m.aiProv = nil
	press(m, key(tea.KeyF6, tea.ModShift))
	if !strings.Contains(m.status, "AI is off") {
		t.Fatalf("off: %q", m.status)
	}
}

func TestAIGenerate(t *testing.T) {
	clip := fakeClipboard(t)
	if req, last, ok := commentRequest([]string{"select 1 from dual;", "-- top 10 customers", "--   by revenue", "", "x"}, 2, ""); !ok || req != "top 10 customers by revenue" || last != 2 {
		t.Fatalf("comment: %q %d %v", req, last, ok)
	}
	if _, _, ok := commentRequest([]string{"select 1"}, 0, ""); ok {
		t.Fatal("not a comment")
	}
	m, f := aiModel("```sql\nselect name\n  from customers\n fetch first 10 rows only;\n```")
	m.cfg.AI.GenComment = "" // generated_comment = "": no tag line
	m.ed.SetText("select 1 from dual;\n\n-- top 10 customers\n\nselect 2 from dual;")
	m.ed.SetCursor(2, 5)
	press(m, key(tea.KeyF7, tea.ModShift))
	if m.mode != modeAIGen || len(f.asks) != 1 || !strings.Contains(f.asks[0], "Request: top 10 customers") {
		t.Fatalf("generate: mode %v asks %q status %q", m.mode, f.asks, m.status)
	}
	s := screen(m)
	for _, want := range []string{"AI SQL (gpu)", "Request: top 10 customers", "  from customers", "Not checked by Oracle", "Enter insert below the comment"} {
		if !strings.Contains(s, want) {
			t.Fatalf("preview lacks %q:\n%s", want, s)
		}
	}
	press(m, key('c'))
	press(m, key(tea.KeyEnter))
	want := "select 1 from dual;\n\n-- top 10 customers\nselect name\n  from customers\n fetch first 10 rows only;\n\nselect 2 from dual;"
	if m.mode != modeNormal || m.ed.Text() != want || m.ed.CursorRow() != 3 || (*clip)[0] != "select name\n  from customers\n fetch first 10 rows only;" {
		t.Fatalf("insert: %q at row %d", m.ed.Text(), m.ed.CursorRow())
	}
	m.ed.HandleKey("ctrl+_", "")
	if m.ed.Text() != "select 1 from dual;\n\n-- top 10 customers\n\nselect 2 from dual;" {
		t.Fatal("one undo step")
	}

	// no comment at the cursor: the request is asked for, the SQL goes on an empty line
	m.ed.SetCursor(1, 0)
	press(m, key(tea.KeyF7, tea.ModShift))
	if m.mode != modePrompt || !strings.Contains(m.prompt.label, "Describe the SQL") || string(m.prompt.input) != "top 10 customers" {
		t.Fatalf("question: %v %q %q", m.mode, m.prompt.label, string(m.prompt.input))
	}
	answer(m, "top customers")
	press(m, key('r')) // insert and run (here: not connected)
	if !strings.HasPrefix(m.ed.Text(), "select 1 from dual;\nselect name\n") || !strings.HasPrefix(m.status, "Not connected") {
		t.Fatalf("run: %q %q", m.ed.Text(), m.status)
	}

	// Oracle rejected it: f inserts it and asks for a fix, which replaces it in place
	m.ed.SetText("-- top customers")
	m.ed.SetCursor(0, 3)
	m.Update(aiGenMsg{tab: m.id, request: "top customers", code: "select nam from customers;", checked: true, checkErr: "ORA-00904: \"NAM\": invalid identifier", after: 0, profile: "gpu"})
	if s := screen(m); !strings.Contains(s, "✗ Oracle rejected it: ORA-00904") || !strings.Contains(s, "f fix") {
		t.Fatalf("rejected:\n%s", s)
	}
	f.answer = "```sql\nselect name from customers;\n```\nWhy: NAM is NAME."
	press(m, key('f'))
	if m.mode != modeAIFix || !strings.Contains(f.asks[len(f.asks)-1], "ORA-00904") {
		t.Fatalf("fix: %v", m.mode)
	}
	press(m, key(tea.KeyEnter))
	if m.ed.Text() != "-- top customers\nselect name from customers;" {
		t.Fatalf("fixed in place: %q", m.ed.Text())
	}
}

func TestAINotInComments(t *testing.T) {
	for _, c := range []struct {
		text string
		want bool
	}{
		{"select 1 -- top 10", true},
		{"-- get top 10 interfaces", true},
		{"select '--' from dual where", false},
		{"select q'[ -- ]' from", false},
		{"select nq'{/*}' x from", false},
		{"select 1 /* note", true},
		{"/* a\nlonger\nnote", true},
		{"/* done */ select", false},
		{"-- above\nselect", false},
		{"select \"--\" from t where", false},
		{"select 'it''s -- ok' from", false},
		{"select max_q'", false},
	} {
		lines := strings.Split(c.text, "\n")
		row := len(lines) - 1
		if got := inComment(lines, row, len([]rune(lines[row]))); got != c.want {
			t.Errorf("inComment(%q) = %v", c.text, got)
		}
	}

	m, f := aiModel("highest speed")
	m.ed.SetText("-- top 10 interfaces by")
	m.ed.SetCursor(0, 23)
	typeText(m, " ")
	if len(f.reqs) != 0 || m.ed.Ghost() != "" {
		t.Fatalf("no suggestion in a comment: %d request(s)", len(f.reqs))
	}
	// a suggestion that is (or ends in) a comment: the comment is cut off
	for _, c := range [][2]string{
		{"-- and their speeds", ""},
		{"\n-- top 10 interfaces", ""},
		{"from dual; -- one row", "from dual;"},
		{"from dual\n/* note */\nwhere 1=1", "from dual"},
		{"'--' from dual", "'--' from dual"},
		{"select 1 from dual", "select 1 from dual"},
	} {
		if got := cutComment(c[0]); got != c[1] {
			t.Errorf("cutComment(%q) = %q, want %q", c[0], got, c[1])
		}
	}
	// writingComment: a stray quote above doesn't hide a block comment; a
	// line holding only a comment counts up to its end
	for _, c := range []struct {
		text string
		want bool
	}{
		{"prompt It's done\n/* get top 10\ninterfaces by speed", true},
		{"select 'abc from dual;\n/* get top 10\n * interfaces", true},
		{"/* top 10 interfaces */", true},
		{"select 1 /* note */", false}, // a closed comment after code: back in the SQL
		{"/* top 10 */\nselect", false},
		{"/* a\nb */ select", false},
		{"-- not /* a block\nselect", false},
		{"select *\n  from emp\n where ", false},
		{"/* top 10 */\n", false}, // an empty line below a comment: SQL goes here
	} {
		lines := strings.Split(c.text, "\n")
		row := len(lines) - 1
		if got := writingComment(lines, row, len([]rune(lines[row]))); got != c.want {
			t.Errorf("writingComment(%q) = %v", c.text, got)
		}
	}
	for _, c := range []struct {
		text string
		want bool
	}{
		{"", false}, {"  \n\t", false}, {"-- top 10\n", false}, {"/* top\n10 */\n-- x\n", false},
		{"/* x */ select", true}, {"-- x\ns", true}, {"'--'", true},
	} {
		if got := hasCode(strings.Split(c.text, "\n")); got != c.want {
			t.Errorf("hasCode(%q) = %v", c.text, got)
		}
	}
	// a panel with only comments or blanks: no suggestions (the line below a
	// Shift-F7 request comment included); in_comments = true allows them
	// after comments, an empty panel never gets any
	m5, f5 := aiModel("select * from mrtg_log")
	m5.ed.SetText("/* get top 10 interfaces */")
	m5.ed.SetCursor(0, 27)
	press(m5, key(tea.KeyEnter))
	typeText(m5, " ")
	m5.ed.SetText("")
	typeText(m5, " ")
	if len(f5.reqs) != 0 {
		t.Fatalf("empty or comments-only panel: %d request(s)", len(f5.reqs))
	}
	m5.cfg.AI.InComments = true
	m5.ed.SetText("-- top 10\n")
	m5.ed.SetCursor(1, 0)
	typeText(m5, " ")
	if len(f5.reqs) != 1 {
		t.Fatalf("in_comments = true: %d request(s)", len(f5.reqs))
	}
	m5.ed.SetText("")
	typeText(m5, " ")
	if len(f5.reqs) != 1 {
		t.Fatalf("an empty panel with in_comments = true: %d request(s)", len(f5.reqs))
	}

	m4, f4 := aiModel("from dual")
	m4.ed.SetText("prompt It's done\n/* get top 10")
	m4.ed.SetCursor(1, 13)
	press(m4, key(tea.KeyEnter))
	for _, r := range "interfaces by speed" {
		typeText(m4, string(r))
	}
	if len(f4.reqs) != 0 {
		t.Fatalf("a multi-line block comment below a stray quote: %d request(s)", len(f4.reqs))
	}

	// a stray quote earlier in the panel doesn't hide a -- on the current line
	m3, f3 := aiModel("from dual")
	m3.ed.SetText("prompt It's done\nselect 1 from dual;\n-- top 10 interfaces by")
	m3.ed.SetCursor(2, 23)
	typeText(m3, " ")
	if len(f3.reqs) != 0 {
		t.Fatalf("a stray quote above: %d request(s)", len(f3.reqs))
	}

	m2, f2 := aiModel("-- with the speed in bits")
	m2.ed.SetText("select 1 from dual;\n-- top 10 interfaces")
	m2.ed.SetCursor(1, 20)
	press(m2, key(tea.KeyEnter)) // the next line: not a comment, but the model writes one
	if len(f2.reqs) != 1 || m2.ed.Ghost() != "" {
		t.Fatalf("a comment suggestion should be dropped: %d request(s), ghost %q", len(f2.reqs), m2.ed.Ghost())
	}

	m.cfg.AI.InComments = true // in_comments = true
	typeText(m, "x")
	if len(f.reqs) != 1 || m.ed.Ghost() != "highest speed" {
		t.Fatalf("in_comments: %d request(s), ghost %q", len(f.reqs), m.ed.Ghost())
	}
}

// blockingAI waits on Ask until its request is stopped.
type blockingAI struct {
	fakeAI
	started chan struct{}
}

func (b *blockingAI) Ask(ctx context.Context, _ ai.Question) (string, error) {
	close(b.started)
	<-ctx.Done()
	return "", ctx.Err()
}

func TestAIStatusPage(t *testing.T) {
	m, _ := aiModel("")
	b := &blockingAI{started: make(chan struct{})}
	m.aiProv = m.aiMon.Wrap(b)
	m.aiState = 1
	done := make(chan error)
	go func() {
		_, err := m.aiProv.Ask(ai.WithLabel(context.Background(), "generate", "top 10 interfaces by speed"), ai.Question{Instructions: "sys", Text: "q"})
		done <- err
	}()
	<-b.started
	press(m, key(tea.KeyF8, tea.ModShift))
	if m.mode != modeAIStatus {
		t.Fatalf("mode %v", m.mode)
	}
	s := screen(m)
	for _, want := range []string{"AI status", "Profile", "Waiting for an answer (1)", "generate", "top 10 interfaces by speed", "answering", "off (log_file in [ai])"} {
		if !strings.Contains(s, want) {
			t.Fatalf("%q missing:\n%s", want, s)
		}
	}
	press(m, key('s'))
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("stop: %v", err)
	}
	s = screen(m)
	if !strings.Contains(s, "Waiting for an answer (0)") || !strings.Contains(s, "stopped") {
		t.Fatalf("after stop:\n%s", s)
	}
	for _, want := range []string{"Send schema   yes (a local model always gets it)", "Max tables    30", "Schema        no connection", "Last schema   nothing yet"} {
		if !strings.Contains(s, want) {
			t.Fatalf("%q missing:\n%s", want, s)
		}
	}
	// a request with a schema: the page names it, Enter shows what was sent
	if _, err := m.aiProv.Complete(ai.WithLabel(context.Background(), "inline", ""), ai.Request{Prefix: "select * from emp ", Schema: ai.Schema{Shared: "TABLE EMP (ID NUMBER)"}}); err != nil {
		t.Fatal(err)
	}
	m.Update(aiStatusTickMsg{})
	s = screen(m)
	if !strings.Contains(s, "Last schema   #2 inline, 21 chars") {
		t.Fatalf("last schema:\n%s", s)
	}
	press(m, key(tea.KeyDown)) // from the stopped #1 to ... the list is #2, #1 (newest first)
	press(m, key(tea.KeyUp))
	press(m, key(tea.KeyEnter))
	s = screen(m)
	for _, want := range []string{"AI request #2", "Schema (21 chars)", "TABLE EMP (ID NUMBER)", "Before the cursor (18 chars)", "select * from emp", "Answer after"} {
		if !strings.Contains(s, want) {
			t.Fatalf("detail: %q missing:\n%s", want, s)
		}
	}
	press(m, key(tea.KeyEscape)) // back to the list
	press(m, key(tea.KeyDown))
	press(m, key(tea.KeyEnter))
	if s = screen(m); !strings.Contains(s, "AI request #1") || !strings.Contains(s, "Answer: stopped after") || !strings.Contains(s, "Question (1 chars)") {
		t.Fatalf("stopped detail:\n%s", s)
	}
	press(m, key(tea.KeyEscape))
	press(m, key('e')) // no connection: say so, stay on the page
	if m.mode != modeAIStatus || !strings.Contains(screen(m), "No connection: the AI skills are in the connection's AI_SKILL table") {
		t.Fatalf("e without a connection:\n%s", screen(m))
	}
	press(m, key(tea.KeyEscape))
	if m.mode != modeNormal {
		t.Fatalf("esc: mode %v", m.mode)
	}

	// the stopped request comes back as cancelled: no red label, no error
	m.aiPending = true
	m.aiGenerated(aiGenMsg{err: context.Canceled, profile: "gpu"})
	if m.aiState != 1 || m.aiPending || !strings.Contains(m.status, "stopped") {
		t.Fatalf("state %d, status %q", m.aiState, m.status)
	}
	m.aiFixed(aiFixMsg{err: context.Canceled, profile: "gpu"})
	if m.aiState != 1 || !strings.Contains(m.status, "AI fix stopped") {
		t.Fatalf("fix: state %d, status %q", m.aiState, m.status)
	}

	// AI status in the SQL panel opens the page too
	m.ed.SetText("AI status")
	press(m, key(tea.KeyF5))
	if m.mode != modeAIStatus {
		t.Fatalf("AI status command: mode %v, status %q", m.mode, m.status)
	}
}

// Tokens on the AI status page: per request, in the detail and in total.
func TestAIStatusTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/show":
			_, _ = io.WriteString(w, `{"capabilities":["completion"]}`)
		case "/api/chat":
			_, _ = io.WriteString(w, `{"message":{"content":"select 1 from dual;"},"done":true,"prompt_eval_count":12345,"eval_count":67}`)
		}
	}))
	defer srv.Close()
	m, _ := aiModel("")
	p, _ := ai.New(config.AI{GPU: config.AILocal{Endpoint: srv.URL, Model: "qwen3-coder:30b"}}, "gpu")
	m.aiProv = m.aiMon.Wrap(p)
	press(m, key(tea.KeyF8, tea.ModShift))
	if s := screen(m); !strings.Contains(s, "Tokens        none yet") {
		t.Fatalf("no tokens yet:\n%s", s)
	}
	for range 2 {
		if _, err := ai.Generate(context.Background(), m.aiProv, "one row", "", ai.Schema{}); err != nil {
			t.Fatal(err)
		}
	}
	m.Update(aiStatusTickMsg{})
	s := screen(m)
	if !strings.Contains(s, "Tokens        gpu: 24,690 in, 134 out in 2 request(s)") || !strings.Contains(s, "12k → 67    tok") {
		t.Fatalf("tokens:\n%s", s)
	}
	press(m, key(tea.KeyEnter))
	if s := screen(m); !strings.Contains(s, "Tokens: 12345 in, 67 out") {
		t.Fatalf("detail:\n%s", s)
	}
	if groupDigits(1234567) != "1,234,567" || groupDigits(999) != "999" || shortCount(7210) != "7.2k" || shortCount(1500000) != "1.5M" {
		t.Fatal("number formats")
	}
}

// generate_timeout_seconds: Shift-F7 gives up after it, with a clear message.
func TestAIGenerateTimeout(t *testing.T) {
	m, _ := aiModel("")
	b := &blockingAI{started: make(chan struct{})}
	m.aiProv = m.aiMon.Wrap(b)
	m.cfg.AI.GenTimeout = 1
	m.ed.SetText("-- top 10 interfaces")
	m.ed.SetCursor(0, 5)
	start := time.Now()
	press(m, key(tea.KeyF7, tea.ModShift))
	if d := time.Since(start); d < time.Second || d > 10*time.Second {
		t.Fatalf("waited %v", d)
	}
	if m.mode != modeNormal || !strings.Contains(m.status, "no SQL within 1 s (generate_timeout_seconds in [ai])") || m.aiPending {
		t.Fatalf("mode %v, status %q", m.mode, m.status)
	}
	press(m, key(tea.KeyF8, tea.ModShift))
	if s := screen(m); !strings.Contains(s, "SQL timeout   1 s (generate_timeout_seconds)") {
		t.Fatalf("status page:\n%s", s)
	}
}

// The generated SQL goes to the tab the request came from, below its
// comment (found again after edits), after the generated_comment tag.
func TestAIGenerateIntoRequestTab(t *testing.T) {
	now := time.Date(2026, 12, 16, 9, 5, 0, 0, time.Local)
	if g := genTag("-- generated by AI ({model}, {date})", "gpu", "qwen4:latest", now); g != "-- generated by AI (qwen4:latest, 2026-12-16 09:05)" {
		t.Fatalf("tag: %q", g)
	}
	if genTag("", "gpu", "m", now) != "" || !isGenTag("  -- generated by AI (x, y)", "-- generated by AI ({model})") || isGenTag("-- top 10", "-- generated by AI ({model})") || isGenTag("-- x", "-- {model}") {
		t.Fatal("tag helpers")
	}
	// the tag line ends a request: Shift-F7 on the request again doesn't take it in
	lines := []string{"-- top 10 interfaces", "-- generated by AI (qwen4, 2026-12-16 09:05)", "select 1 from dual;"}
	if req, last, ok := commentRequest(lines, 0, "-- generated by AI ({model}, {date})"); !ok || req != "top 10 interfaces" || last != 0 {
		t.Fatalf("request with a tag below: %q %d %v", req, last, ok)
	}
	if _, _, ok := commentRequest(lines, 1, "-- generated by AI ({model}, {date})"); ok {
		t.Fatal("the tag line is no request")
	}

	m, _ := aiModel("")
	m.cfg.AI.GenComment = "-- generated by AI ({profile})"
	reqTab := m.tab
	m.ed.SetText("select 1 from dual;\n\n-- top 10 interfaces\n\nselect 2 from dual;")
	other := m.newTab() // the user moved to another tab while the AI worked
	m.switchTab(m.tabIndex(other))
	m.ed.SetText("select 'other tab' from dual;")
	// meanwhile two lines were added above the request in its tab
	reqTab.ed.SetText("-- new\n-- lines\n\nselect 1 from dual;\n\n-- top 10 interfaces\n\nselect 2 from dual;")
	m.Update(aiGenMsg{tab: reqTab.id, request: "top 10 interfaces", code: "select * from mrtg_log;", after: 2, profile: "gpu"})
	if s := screen(m); !strings.Contains(s, "Enter insert below the comment in tab 1") {
		t.Fatalf("preview:\n%s", s)
	}
	press(m, key(tea.KeyEnter))
	if m.tab != reqTab || m.focus != focusEditor {
		t.Fatal("the request's tab should become active")
	}
	want := "-- new\n-- lines\n\nselect 1 from dual;\n\n-- top 10 interfaces\n-- generated by AI (gpu)\nselect * from mrtg_log;\n\nselect 2 from dual;"
	if reqTab.ed.Text() != want || m.ed.CursorRow() != 7 {
		t.Fatalf("request tab: %q at row %d", reqTab.ed.Text(), m.ed.CursorRow())
	}
	if other.ed.Text() != "select 'other tab' from dual;" {
		t.Fatalf("the other tab changed: %q", other.ed.Text())
	}
	m.ed.HandleKey("ctrl+_", "")
	if !strings.HasSuffix(m.ed.Text(), "-- top 10 interfaces\n\nselect 2 from dual;") {
		t.Fatalf("one undo step: %q", m.ed.Text())
	}
}

// The real flow: the answer arrives while another tab is active; Enter
// writes the SQL (and a fix) into the tab the request came from.
func TestAIAnswerWhileOnAnotherTab(t *testing.T) {
	m, f := aiModel("```sql\nselect * from mrtg_log;\n```")
	m.cfg.AI.GenComment = ""
	m.ed.SetText("-- top 10 interfaces")
	m.ed.SetCursor(0, 5)
	reqTab := m.tab
	_, cmd := m.Update(key(tea.KeyF7, tea.ModShift)) // asked, not answered yet
	other := m.newTab()
	m.switchTab(m.tabIndex(other))
	m.ed.SetText("select 'other' from dual;")
	drain(m, cmd) // the answer arrives on the other tab
	if m.mode != modeAIGen || m.tab != other {
		t.Fatalf("preview: mode %v", m.mode)
	}
	press(m, key(tea.KeyEnter))
	if m.tab != reqTab || reqTab.ed.Text() != "-- top 10 interfaces\nselect * from mrtg_log;" || other.ed.Text() != "select 'other' from dual;" {
		t.Fatalf("request tab %q, other tab %q", reqTab.ed.Text(), other.ed.Text())
	}

	// Shift-F6 the same way
	f.answer = "```sql\nselect name from emp;\n```\nWhy: NAM is NAME."
	reqTab.ed.SetText("select nam from emp;")
	m.fixStmt, m.fixErr = "select nam from emp;", "ORA-00904"
	_, cmd = m.Update(key(tea.KeyF6, tea.ModShift))
	m.switchTab(m.tabIndex(other))
	drain(m, cmd)
	if m.mode != modeAIFix {
		t.Fatalf("fix preview: mode %v, status %q", m.mode, m.status)
	}
	press(m, key(tea.KeyEnter))
	if m.tab != reqTab || reqTab.ed.Text() != "select name from emp;" || other.ed.Text() != "select 'other' from dual;" {
		t.Fatalf("fix: request tab %q, other tab %q", reqTab.ed.Text(), other.ed.Text())
	}
}

// A Shift-F7 request written as a /* */ comment.
func TestAIGenerateFromBlockComment(t *testing.T) {
	lines := []string{
		"select 1 from dual;",                   // 0
		"/* get top 10 interfaces",              // 1
		" * by speed",                           // 2
		"   in last 24 hours */",                // 3
		"",                                      // 4
		"select 1 /* inline note */ from dual;", // 5
		"/* one line request */",                // 6
		"select '/* no */' from dual;",          // 7
		"-- /* not a block",                     // 8
	}
	for _, c := range []struct {
		row  int
		req  string
		last int
		ok   bool
	}{
		{1, "get top 10 interfaces by speed in last 24 hours", 3, true},
		{2, "get top 10 interfaces by speed in last 24 hours", 3, true},
		{3, "get top 10 interfaces by speed in last 24 hours", 3, true},
		{5, "", -1, false}, // a comment inside a statement is no request
		{6, "one line request", 6, true},
		{7, "", -1, false},             // /* inside a string
		{8, "/* not a block", 8, true}, // a -- comment: its text as it is
	} {
		req, last, ok := commentRequest(lines, c.row, "")
		if req != c.req || last != c.last || ok != c.ok {
			t.Errorf("row %d: %q %d %v", c.row, req, last, ok)
		}
	}

	m, f := aiModel("```sql\nselect * from mrtg_log;\n```")
	m.cfg.AI.GenComment = "-- generated by AI"
	m.ed.SetText(strings.Join(lines[:5], "\n") + "select 2 from dual;")
	m.ed.SetCursor(2, 4)
	press(m, key(tea.KeyF7, tea.ModShift))
	if m.mode != modeAIGen || len(f.asks) != 1 || !strings.Contains(f.asks[0], "Request: get top 10 interfaces by speed in last 24 hours") {
		t.Fatalf("generate: mode %v status %q asks %q", m.mode, m.status, f.asks)
	}
	press(m, key(tea.KeyEnter))
	want := "select 1 from dual;\n/* get top 10 interfaces\n * by speed\n   in last 24 hours */\n-- generated by AI\nselect * from mrtg_log;\nselect 2 from dual;"
	if m.ed.Text() != want {
		t.Fatalf("insert:\n%s", m.ed.Text())
	}

	// not closed yet: say so, ask nothing
	m.ed.SetText("/* top 10 interfaces\nselect 1 from dual;")
	m.ed.SetCursor(0, 3)
	press(m, key(tea.KeyF7, tea.ModShift))
	if m.mode != modeNormal || len(f.asks) != 1 || !strings.Contains(m.status, "isn't closed") {
		t.Fatalf("unclosed: mode %v status %q", m.mode, m.status)
	}
}
