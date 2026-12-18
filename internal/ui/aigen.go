package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"sqlcli/internal/ai"
	"sqlcli/internal/db"
)

// Generating SQL with AI (Shift-F7): the request is the "--" comment at the
// cursor (several comment lines in a row count as one), or else a question
// on the bottom line. The AI writes the SQL with the matching tables'
// columns and foreign keys as context; Oracle parses it (DBMS_SQL, without
// running it) and a preview shows it with the result. Enter inserts it in
// the tab the request came from, on the line below the comment (after the
// generated_comment tag line), r inserts and runs it, c copies it, f asks
// the AI to fix what Oracle rejected.

type genState struct {
	request  string
	code     string
	checked  bool   // Oracle parsed (some of) it
	checkErr string // what Oracle said ("" = fine)
	after    int    // insert below this line (the comment's last); -1 = at the cursor
	tab      int    // the tab the request came from
	profile  string // gpu, cpu, claude
	model    string // the model that wrote it
	top      int
}

type aiGenMsg struct {
	tab               int
	request, code     string
	checked           bool
	checkErr, profile string
	after             int
	err               error
}

// commentRequest returns the request written as "--" comment lines around
// row, or as a /* */ block comment on lines of its own that row is in, and
// the last line of the comment. A generated_comment tag line (tag is its
// template) ends a "--" request: it isn't part of it.
func commentRequest(lines []string, row int, tag string) (string, int, bool) {
	isComment := func(r int) bool {
		return r >= 0 && r < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[r]), "--") && !isGenTag(lines[r], tag)
	}
	if !isComment(row) {
		if b, ok := blockAt(lines, row); ok && b.closed && b.alone {
			if req := blockText(lines, b); req != "" {
				return req, b.endRow, true
			}
		}
		return "", -1, false
	}
	first, last := row, row
	for isComment(first - 1) {
		first--
	}
	for isComment(last + 1) {
		last++
	}
	var parts []string
	for r := first; r <= last; r++ {
		if t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[r]), "--")); t != "" {
			parts = append(parts, t)
		}
	}
	if len(parts) == 0 {
		return "", -1, false
	}
	return strings.Join(parts, " "), last, true
}

// aiGenerate starts Shift-F7.
func (m *Model) aiGenerate() tea.Cmd {
	switch {
	case m.aiProv == nil:
		m.setStatus("AI is off: AI gpu, AI cpu or AI claude in the SQL panel switches it on", true)
		return nil
	case m.aiPending:
		m.setStatus("The AI is still busy with the previous request ("+m.keyLabel("ai_status")+": AI status, stop it)", true)
		return nil
	}
	if b, ok := blockAt(m.ed.Lines(), m.ed.CursorRow()); ok && !b.closed {
		m.setStatus("The /* comment isn't closed: end it with */ and press "+m.keyLabel("ai_generate")+" again", true)
		return nil
	}
	if req, last, ok := commentRequest(m.ed.Lines(), m.ed.CursorRow(), m.cfg.AI.GenComment); ok {
		return m.startGenerate(req, last)
	}
	m.ask("Describe the SQL to write (or write it as a -- comment and press "+m.keyLabel("ai_generate")+"):", m.lastGenRequest, false, func(v string) tea.Cmd {
		if strings.TrimSpace(v) == "" {
			m.setStatus("Cancelled", false)
			return nil
		}
		return m.startGenerate(strings.TrimSpace(v), -1)
	})
	return nil
}

func (m *Model) startGenerate(request string, after int) tea.Cmd {
	if m.aiCancel != nil { // drop a pending inline suggestion
		m.aiCancel()
	}
	m.lastGenRequest = request
	prov, conn, cache, maxTables, id := m.aiProv, m.conn, m.aiSchema, m.cfg.AI.MaxTables, m.id
	text := m.ed.Text()
	if r := []rune(text); len(r) > 4000 {
		text = string(r[len(r)-4000:])
	}
	usable := conn != nil && !m.running
	sendMeta := usable
	if sendMeta && prov.External() {
		if i := m.connIndex(conn.Name); i >= 0 {
			sendMeta = m.cfg.Connections[i].AIMetadata(m.cfg.AI.SendMetadata)
		} else {
			sendMeta = m.cfg.AI.SendMetadata
		}
	}
	ctx, cancel := context.WithCancel(ai.WithLabel(context.Background(), "generate", request))
	if t := m.cfg.AI.GenTimeout; t > 0 { // generate_timeout_seconds; 0 = no limit (s on the status page stops it)
		ctx, cancel = context.WithTimeout(ai.WithLabel(context.Background(), "generate", request), time.Duration(t)*time.Second)
	}
	m.aiCancel, m.aiPending = cancel, true
	m.aiSeq++
	m.setStatus(fmt.Sprintf("Asking AI %s to write the SQL... (%s: AI status, stop)", m.aiUse, m.keyLabel("ai_status")), false)
	return func() tea.Msg {
		defer cancel()
		var schema ai.Schema
		if sendMeta {
			schema, _ = cache.BuildFor(ctx, conn, request, text, maxTables)
		}
		code, err := ai.Generate(ctx, prov, request, text, schema)
		if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = context.DeadlineExceeded // whatever the provider wrapped it in
		}
		msg := aiGenMsg{tab: id, request: request, code: code, after: after, profile: prov.Name(), err: err}
		if err == nil && usable { // let Oracle parse it (nothing runs)
			for _, st := range db.SplitStatements(code) {
				ok, perr := conn.ParseCheck(ctx, st)
				msg.checked = msg.checked || ok
				if perr != nil {
					msg.checkErr = db.CleanError(perr)
					break
				}
			}
		}
		return msg
	}
}

func (m *Model) aiGenerated(msg aiGenMsg) {
	m.aiPending, m.aiCancel = false, nil
	switch {
	case errors.Is(msg.err, context.Canceled):
		m.setStatus("AI SQL stopped", false)
		return
	case errors.Is(msg.err, context.DeadlineExceeded):
		m.aiState = -1
		m.setStatus(fmt.Sprintf("AI %s: no SQL within %d s (generate_timeout_seconds in [ai])", msg.profile, m.cfg.AI.GenTimeout), true)
		return
	case msg.err != nil:
		m.aiState = -1
		m.setStatus(fmt.Sprintf("AI %s: %s", msg.profile, firstLine(db.CleanError(msg.err))), true)
		return
	case strings.TrimSpace(msg.code) == "":
		m.aiState = 1
		m.setStatus("The AI didn't write any SQL", true)
		return
	}
	m.aiState = 1
	model := msg.profile
	if m.aiProv != nil && m.aiProv.Name() == msg.profile {
		for _, d := range ai.Details(m.aiProv) {
			if d.Name == "Model" {
				model = d.Value
			}
		}
	}
	m.gen = &genState{request: msg.request, code: msg.code, checked: msg.checked, checkErr: msg.checkErr, after: msg.after,
		tab: m.id, profile: msg.profile, model: model} // m.id: onTab made the request's tab current
	m.mode = modeAIGen // over the active tab; Enter goes to the request's tab
	m.status = ""
}

func (m *Model) updateAIGen(key string) tea.Cmd {
	g := m.gen
	page := max(m.h-4, 1)
	switch key {
	case "esc", "q", "ctrl+c":
		m.gen, m.mode = nil, modeNormal
		m.setStatus("SQL not used", false)
	case "up", "k", "ctrl+p":
		g.top--
	case "down", "j", "ctrl+n":
		g.top++
	case "pgup", "ctrl+u":
		g.top -= page
	case "pgdown", "ctrl+v":
		g.top += page
	case "home", "g":
		g.top = 0
	case "c":
		m.setStatus("SQL copied to the clipboard", false)
		return copyToClipboard(g.code)
	case "enter", "r", "R":
		m.gen, m.mode = nil, modeNormal
		m.focusEditor()
		m.insertGenerated(g)
		if key == "enter" {
			m.setStatus("SQL inserted (^_ undoes it)", false)
			return nil
		}
		return m.execute(db.SplitStatements(g.code))
	case "f", "F":
		if g.checkErr == "" {
			return nil
		}
		// insert it, then fix it in place with Oracle's error
		m.gen, m.mode = nil, modeNormal
		m.focusEditor()
		m.insertGenerated(g)
		m.fixStmt, m.fixErr = g.code, g.checkErr
		return m.aiFix()
	}
	return nil
}

// insertGenerated puts the SQL into the tab the request came from (it
// becomes the active tab): on the line below the request comment, found
// again if the text changed meanwhile, or below the cursor's line (at the
// cursor on an empty line) for a typed request. The generated_comment tag
// line goes first. The cursor goes to the SQL's start. One undo step.
func (m *Model) insertGenerated(g *genState) {
	m.toTab(g.tab)
	text := g.code
	if tag := genTag(m.cfg.AI.GenComment, g.profile, g.model, time.Now()); tag != "" {
		text = tag + "\n" + text
	}
	sqlRow := strings.Count(text, "\n") - strings.Count(g.code, "\n") // lines before the SQL
	lines := m.ed.Lines()
	row := -1
	if g.after >= 0 {
		row = findRequest(lines, g.request, g.after, m.cfg.AI.GenComment)
	}
	if row < 0 {
		row = m.ed.CursorRow()
		if strings.TrimSpace(lines[row]) == "" { // an empty line: right here
			m.ed.SetCursor(row, 0)
			m.ed.InsertText(text)
			m.ed.SetCursor(row+sqlRow, 0)
			return
		}
	}
	m.ed.SetCursor(row, len([]rune(lines[row])))
	m.ed.InsertText("\n" + text)
	m.ed.SetCursor(row+1+sqlRow, 0)
}

// toTab makes the tab with that id the active one (if it is still open).
func (m *Model) toTab(id int) {
	for i, t := range m.tabs {
		if t.id == id && t != m.tab {
			m.switchTab(i)
		}
	}
	m.focusEditor()
}

// tabLabel names a tab for messages: "tab 2 (men)".
func (m *Model) tabLabel(id int) string {
	for i, t := range m.tabs {
		if t.id == id {
			if t.conn != nil {
				return fmt.Sprintf("tab %d (%s)", i+1, t.conn.Name)
			}
			return fmt.Sprintf("tab %d", i+1)
		}
	}
	return "a closed tab"
}

// findRequest finds the last line of the request comment: the block that
// still reads request, nearest to the line it was on (after); -1 if gone.
func findRequest(lines []string, request string, after int, tag string) int {
	best := -1
	for r := range lines {
		if req, last, ok := commentRequest(lines, r, tag); ok && last == r && req == request {
			if best < 0 || abs(r-after) < abs(best-after) {
				best = r
			}
		}
	}
	return best
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// genTag is the generated_comment line with its placeholders filled in
// ("" = no tag).
func genTag(tmpl, profile, model string, now time.Time) string {
	if strings.TrimSpace(tmpl) == "" {
		return ""
	}
	return strings.NewReplacer("{model}", model, "{profile}", profile, "{date}", now.Format("2006-01-02 15:04")).Replace(strings.TrimSpace(tmpl))
}

// isGenTag reports a line written from the generated_comment template: it
// starts with the template's fixed text (before the first placeholder).
func isGenTag(line, tmpl string) bool {
	fixed := strings.TrimSpace(tmpl)
	if i := strings.Index(fixed, "{"); i >= 0 {
		fixed = strings.TrimSpace(fixed[:i])
	}
	if len(fixed) < 6 { // "--" alone would match every comment
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(line), fixed)
}

func (m *Model) aiGenView() string {
	g := m.gen
	var lines []string
	lines = append(lines, treeGroupStyle.Render("Request: ")+g.request, "")
	for _, l := range strings.Split(g.code, "\n") {
		lines = append(lines, "  "+strings.ReplaceAll(l, "\t", "    "))
	}
	lines = append(lines, "")
	switch {
	case g.checkErr != "":
		lines = append(lines, errStyle.Render("✗ Oracle rejected it: "+firstLine(g.checkErr)))
		lines = append(lines, hintText.Render("  f inserts it and asks the AI to fix it"))
	case g.checked:
		lines = append(lines, okStyle.Render("✓ Oracle parsed it: the names and privileges are right (nothing was run)"))
	default:
		lines = append(lines, hintText.Render("Not checked by Oracle (no connection, or not a query or DML statement)"))
	}
	vis := max(m.h-3, 1)
	g.top = min(max(g.top, 0), max(len(lines)-vis, 0))
	where := "below the comment"
	if g.after < 0 {
		where = "at the cursor"
	}
	if g.tab != m.id { // the request came from another tab
		where += " in " + m.tabLabel(g.tab)
	}
	hint := " " + hintKey.Render("Enter") + hintText.Render(" insert "+where+"  ") + hintKey.Render("r") + hintText.Render(" insert and run  ") +
		hintKey.Render("c") + hintText.Render(" copy  ")
	if g.checkErr != "" {
		hint += hintKey.Render("f") + hintText.Render(" fix  ")
	}
	hint += hintKey.Render("Esc") + hintText.Render(" don't use")
	return box(fmt.Sprintf("AI SQL (%s)", m.aiUse), strings.Join(lines[g.top:], "\n"), m.w, m.h-1, true) + "\n" + ansi.Truncate(hint, m.w, "")
}

// commentBlock is a /* */ comment: from (startRow, startCol) to the "*/"
// at (endRow, endCol), or to the end of the text when not closed. alone:
// nothing but blanks before it on its first line and after it on its last.
type commentBlock struct {
	startRow, startCol, endRow, endCol int
	closed, alone                      bool
}

// blockComments finds the /* */ comments of the text, skipping strings
// ('...', q'[...]', "...") and -- comments.
func blockComments(lines []string) []commentBlock {
	var out []commentBlock
	const (
		code = iota
		str
		qstr
		ident
		block
	)
	state := code
	var qclose rune
	var cur commentBlock
	for r, l := range lines {
		line := []rune(l)
		for i := 0; i < len(line); i++ {
			c := line[i]
			next := rune(0)
			if i+1 < len(line) {
				next = line[i+1]
			}
			switch state {
			case code:
				switch {
				case c == '-' && next == '-':
					i = len(line) // the rest of the line
				case c == '/' && next == '*':
					state, cur = block, commentBlock{startRow: r, startCol: i}
					i++
				case (c == 'q' || c == 'Q') && next == '\'' && i+2 < len(line) && qStart(line, i):
					qclose = map[rune]rune{'[': ']', '(': ')', '{': '}', '<': '>'}[line[i+2]]
					if qclose == 0 {
						qclose = line[i+2]
					}
					state = qstr
					i += 2
				case c == '\'':
					state = str
				case c == '"':
					state = ident
				}
			case str:
				if c == '\'' {
					if next == '\'' {
						i++
					} else {
						state = code
					}
				}
			case qstr:
				if c == qclose && next == '\'' {
					state = code
					i++
				}
			case ident:
				if c == '"' {
					state = code
				}
			case block:
				if c == '*' && next == '/' {
					cur.endRow, cur.endCol, cur.closed = r, i, true
					out = append(out, cur)
					state = code
					i++
				}
			}
		}
	}
	if state == block {
		cur.endRow = len(lines) - 1
		cur.endCol = len([]rune(lines[cur.endRow]))
		out = append(out, cur)
	}
	for i := range out {
		b := &out[i]
		before := string([]rune(lines[b.startRow])[:b.startCol])
		after := ""
		if b.closed {
			after = string([]rune(lines[b.endRow])[b.endCol+2:])
		}
		b.alone = strings.TrimSpace(before) == "" && strings.TrimSpace(after) == ""
	}
	return out
}

// blockAt is the /* */ comment that row is in.
func blockAt(lines []string, row int) (commentBlock, bool) {
	for _, b := range blockComments(lines) {
		if row >= b.startRow && row <= b.endRow {
			return b, true
		}
	}
	return commentBlock{}, false
}

// blockText is a block comment's text in one line: the /* and */ removed,
// and a leading "*" of each line (the " * text" style).
func blockText(lines []string, b commentBlock) string {
	var parts []string
	for r := b.startRow; r <= b.endRow; r++ {
		line := []rune(lines[r])
		from, to := 0, len(line)
		if r == b.endRow && b.closed {
			to = b.endCol
		}
		if r == b.startRow {
			from = b.startCol + 2
		}
		t := strings.TrimSpace(string(line[min(from, to):to]))
		if r != b.startRow {
			t = strings.TrimSpace(strings.TrimPrefix(t, "*"))
		}
		if t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, " ")
}
