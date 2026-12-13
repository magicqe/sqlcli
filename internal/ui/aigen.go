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
// running it) and a preview shows it with the result. Enter inserts it
// below the comment, r inserts and runs it, c copies it, f asks the AI to
// fix what Oracle rejected.

type genState struct {
	request  string
	code     string
	checked  bool   // Oracle parsed (some of) it
	checkErr string // what Oracle said ("" = fine)
	after    int    // insert below this line (the comment's last); -1 = at the cursor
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
// row, and the last of those lines.
func commentRequest(lines []string, row int) (string, int, bool) {
	isComment := func(r int) bool {
		return r >= 0 && r < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[r]), "--")
	}
	if !isComment(row) {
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
	if req, last, ok := commentRequest(m.ed.Lines(), m.ed.CursorRow()); ok {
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
		schema := ""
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
	m.gen = &genState{request: msg.request, code: msg.code, checked: msg.checked, checkErr: msg.checkErr, after: msg.after}
	m.mode = modeAIGen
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

// insertGenerated puts the SQL below the comment it was asked for, or
// below the cursor's line (at the cursor on an empty line); the cursor
// goes to its start. One undo step.
func (m *Model) insertGenerated(g *genState) {
	lines := m.ed.Lines()
	row := g.after
	if row < 0 || row >= len(lines) {
		row = m.ed.CursorRow()
		if strings.TrimSpace(lines[row]) == "" { // an empty line: right here
			m.ed.SetCursor(row, 0)
			m.ed.InsertText(g.code)
			m.ed.SetCursor(row, 0)
			return
		}
	}
	m.ed.SetCursor(row, len([]rune(lines[row])))
	m.ed.InsertText("\n" + g.code)
	m.ed.SetCursor(row+1, 0)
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
	hint := " " + hintKey.Render("Enter") + hintText.Render(" insert "+where+"  ") + hintKey.Render("r") + hintText.Render(" insert and run  ") +
		hintKey.Render("c") + hintText.Render(" copy  ")
	if g.checkErr != "" {
		hint += hintKey.Render("f") + hintText.Render(" fix  ")
	}
	hint += hintKey.Render("Esc") + hintText.Render(" don't use")
	return box(fmt.Sprintf("AI SQL (%s)", m.aiUse), strings.Join(lines[g.top:], "\n"), m.w, m.h-1, true) + "\n" + ansi.Truncate(hint, m.w, "")
}
