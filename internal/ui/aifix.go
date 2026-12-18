package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"sqlcli/internal/ai"
	"sqlcli/internal/db"
)

// Fixing errors with AI (Shift-F6): the statement that failed last in the
// tab, its error and the schema go to the AI profile in use; its corrected
// statement opens in a preview with a line diff. Enter replaces the
// statement in the editor, R replaces and runs it, c copies the fix.

type fixState struct {
	stmt, errText string // what failed
	code, why     string // the AI's fix
	tab           int    // the tab the statement failed in
	top           int
}

type aiFixMsg struct {
	tab                int
	stmt, errText      string
	code, why, profile string
	err                error
}

// aiFix asks the AI to fix the statement that failed last.
func (m *Model) aiFix() tea.Cmd {
	switch {
	case m.aiProv == nil:
		m.setStatus("AI is off: AI gpu, AI cpu or AI claude in the SQL panel switches it on", true)
		return nil
	case m.fixStmt == "":
		m.setStatus("Nothing to fix: the last run had no error", false)
		return nil
	case m.aiPending:
		m.setStatus("The AI is still busy with the previous request ("+m.keyLabel("ai_status")+": AI status, stop it)", true)
		return nil
	}
	if m.aiCancel != nil { // drop a pending inline suggestion
		m.aiCancel()
	}
	prov, conn, cache, maxTables, id := m.aiProv, m.conn, m.aiSchema, m.cfg.AI.MaxTables, m.id
	stmt, errText := m.fixStmt, m.fixErr
	sendMeta := conn != nil && !m.running
	if sendMeta && prov.External() {
		if i := m.connIndex(conn.Name); i >= 0 {
			sendMeta = m.cfg.Connections[i].AIMetadata(m.cfg.AI.SendMetadata)
		} else {
			sendMeta = m.cfg.AI.SendMetadata
		}
	}
	ctx, cancel := context.WithTimeout(ai.WithLabel(context.Background(), "fix", firstLine(errText)), 5*time.Minute)
	m.aiCancel, m.aiPending = cancel, true
	m.aiSeq++ // no inline suggestion while the fix is on its way
	m.setStatus(fmt.Sprintf("Asking AI %s to fix the statement... (%s: AI status, stop)", m.aiUse, m.keyLabel("ai_status")), false)
	return func() tea.Msg {
		defer cancel()
		var schema ai.Schema
		if sendMeta {
			schema, _ = cache.Build(ctx, conn, "FIX", stmt, "", maxTables)
		}
		code, why, err := ai.Fix(ctx, prov, stmt, errText, schema)
		return aiFixMsg{tab: id, stmt: stmt, errText: errText, code: code, why: why, profile: prov.Name(), err: err}
	}
}

func (m *Model) aiFixed(msg aiFixMsg) {
	m.aiPending, m.aiCancel = false, nil
	switch {
	case errors.Is(msg.err, context.Canceled):
		m.setStatus("AI fix stopped", false)
		return
	case msg.err != nil:
		m.aiState = -1
		m.setStatus(fmt.Sprintf("AI %s: %s", msg.profile, firstLine(db.CleanError(msg.err))), true)
		return
	case strings.TrimSpace(msg.code) == "":
		m.aiState = 1
		m.setStatus("The AI didn't suggest a fix", true)
		return
	}
	m.aiState = 1
	m.fix = &fixState{stmt: msg.stmt, errText: msg.errText, code: msg.code, why: msg.why, tab: m.id} // onTab: the request's tab
	m.mode = modeAIFix
	m.status = ""
}

func (m *Model) updateAIFix(key string) tea.Cmd {
	f := m.fix
	page := max(m.h-4, 1)
	switch key {
	case "esc", "q", "ctrl+c":
		m.fix, m.mode = nil, modeNormal
		m.setStatus("Fix not used", false)
	case "up", "k", "ctrl+p":
		f.top--
	case "down", "j", "ctrl+n":
		f.top++
	case "pgup", "ctrl+u":
		f.top -= page
	case "pgdown", "ctrl+v":
		f.top += page
	case "home", "g":
		f.top = 0
	case "c":
		m.setStatus("Fix copied to the clipboard", false)
		return copyToClipboard(f.code)
	case "enter", "r", "R":
		m.fix, m.mode = nil, modeNormal
		m.toTab(f.tab) // back to the tab the statement failed in
		replaced := m.replaceStatement(f.stmt, f.code)
		if key == "enter" {
			if replaced {
				m.setStatus("Statement replaced with the AI fix (^_ undoes)", false)
			}
			return nil
		}
		return m.execute(m.currentStatements()) // the cursor is on the fixed statement
	}
	return nil
}

// replaceStatement puts code in place of stmt in the editor (one undo
// step), the cursor at its start. When stmt isn't in the editor any more
// (edited meanwhile, or &variables were substituted), code is inserted at
// the cursor instead.
func (m *Model) replaceStatement(stmt, code string) bool {
	if strings.HasSuffix(strings.TrimSpace(stmt), ";") && !strings.HasSuffix(strings.TrimSpace(code), ";") {
		code += ";"
	}
	text := m.ed.Text()
	idx := strings.Index(text, stmt)
	if idx < 0 {
		m.ed.InsertText(code)
		m.setStatus("The failed statement isn't in the editor any more: the fix was inserted at the cursor", true)
		return false
	}
	r1, c1 := textPos(text, idx)
	r2, c2 := textPos(text, idx+len(stmt))
	m.ed.ReplaceRange(r1, c1, r2, c2, code)
	return true
}

// textPos turns a byte offset into a row and a column (in runes).
func textPos(text string, off int) (int, int) {
	before := text[:off]
	row := strings.Count(before, "\n")
	line := before[strings.LastIndex(before, "\n")+1:]
	return row, len([]rune(line))
}

var (
	diffAdd = lipgloss.NewStyle().Foreground(lipgloss.Color("114"))
	diffDel = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))
)

func (m *Model) aiFixView() string {
	f := m.fix
	var lines []string
	lines = append(lines, treeGroupStyle.Render("Error:"))
	for _, l := range strings.Split(strings.TrimSpace(f.errText), "\n") {
		lines = append(lines, "  "+errStyle.Render(l))
	}
	lines = append(lines, "")
	if f.why != "" {
		lines = append(lines, treeGroupStyle.Render("Why: ")+f.why, "")
	}
	lines = append(lines, treeGroupStyle.Render("Change:")+treeDimStyle.Render("  (- removed, + added)"))
	for _, d := range ai.LineDiff(strings.TrimSpace(f.stmt), strings.TrimSpace(f.code)) {
		t := strings.ReplaceAll(d.Text, "\t", "    ")
		switch d.Op {
		case '+':
			lines = append(lines, diffAdd.Render("+ "+t))
		case '-':
			lines = append(lines, diffDel.Render("- "+t))
		default:
			lines = append(lines, "  "+t)
		}
	}
	vis := max(m.h-3, 1)
	f.top = min(max(f.top, 0), max(len(lines)-vis, 0))
	title := fmt.Sprintf("AI fix (%s)", m.aiUse)
	hint := " " + hintKey.Render("Enter") + hintText.Render(" replace  ") + hintKey.Render("r") + hintText.Render(" replace and run  ") +
		hintKey.Render("c") + hintText.Render(" copy  ") + hintKey.Render("↑↓ PgUp PgDn") + hintText.Render(" scroll  ") +
		hintKey.Render("Esc") + hintText.Render(" don't use")
	return box(title, strings.Join(lines[f.top:], "\n"), m.w, m.h-1, true) + "\n" + ansi.Truncate(hint, m.w, "")
}
