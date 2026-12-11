package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"sqlcli/internal/ai"
	"sqlcli/internal/db"
)

// AI inline completion: after a pause in typing ([ai] delay_ms) the text
// around the cursor and a description of the schema go to the AI profile
// in use (a local model on the GPU or CPU, or Claude); its suggestion shows
// as grey ghost text after the cursor. Tab accepts it, Esc or any other key
// drops it. AI gpu|cpu|claude|off in the SQL panel switches the profile.

type aiTickMsg struct{ seq int }

type aiSuggestMsg struct {
	seq, tab int
	text     string
	snapshot string // the editor text the suggestion was asked for
	err      error
}

type aiWarmMsg struct {
	use string
	err error
}

// setAI switches to an AI profile ("off" turns AI off).
func (m *Model) setAI(use string) tea.Cmd {
	if m.aiCancel != nil {
		m.aiCancel()
		m.aiCancel = nil
	}
	m.aiSeq++
	m.aiPending = false
	p, err := ai.New(m.cfg.AI, use)
	if err != nil {
		m.aiProv, m.aiUse = nil, "off"
		m.setStatus("AI: "+err.Error(), true)
		return nil
	}
	m.aiProv, m.aiUse, m.aiBackoff, m.aiState = p, use, time.Time{}, 0
	if m.aiSchema == nil {
		m.aiSchema = ai.NewSchemaCache()
	}
	if p == nil {
		return nil
	}
	return func() tea.Msg { // load a local model now, so the first suggestion is fast
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		return aiWarmMsg{use: use, err: p.Warm(ctx)}
	}
}

func (m *Model) aiWarmed(msg aiWarmMsg) {
	if msg.use != m.aiUse || m.aiProv == nil {
		return
	}
	if msg.err != nil {
		m.aiState = -1
		m.setStatus(fmt.Sprintf("AI %s: %s", msg.use, msg.err), true)
	} else if !m.aiProv.External() { // a local model answered the warm-up
		m.aiState = 1
	}
}

// aiOn reports whether inline suggestions are asked for in this tab.
func (m *Model) aiOn() bool {
	if m.aiProv == nil || !m.cfg.AI.Inline {
		return false
	}
	if m.conn != nil {
		if i := m.connIndex(m.conn.Name); i >= 0 && !m.cfg.Connections[i].AIEnabled() {
			return false
		}
	}
	return true
}

// aiAfterKey runs after the editor handled a key: a change of the text
// schedules a suggestion after the typing pause.
func (m *Model) aiAfterKey(before string) tea.Cmd {
	if m.ed.Text() == before {
		return nil
	}
	if m.aiCancel != nil { // the text moved on: the pending answer is stale
		m.aiCancel()
		m.aiCancel = nil
		m.aiPending = false
	}
	m.aiSeq++
	seq := m.aiSeq
	return tea.Tick(time.Duration(m.cfg.AI.DelayMS)*time.Millisecond, func(time.Time) tea.Msg { return aiTickMsg{seq: seq} })
}

// aiTick asks for a suggestion once the typing pause is over.
func (m *Model) aiTick(msg aiTickMsg) tea.Cmd {
	if msg.seq != m.aiSeq || !m.aiOn() || m.mode != modeNormal || m.focus != focusEditor ||
		m.ed.PopupOpen() || m.ed.PrefixPending() || time.Now().Before(m.aiBackoff) {
		return nil
	}
	lines := m.ed.Lines()
	row, col := m.ed.CursorRow(), m.ed.CursorCol()
	cur := []rune(lines[row])
	col = min(col, len(cur))
	if strings.TrimSpace(string(cur[col:])) != "" {
		return nil // only at the end of a line: no suggestions inside text
	}
	before := strings.Join(lines[:row], "\n")
	if row > 0 {
		before += "\n"
	}
	prefix := before + string(cur[:col])
	suffix := strings.Join(lines[row+1:], "\n")
	if row+1 < len(lines) {
		suffix = "\n" + suffix
	}
	text := m.ed.Text()
	if r := []rune(prefix); len(r) > 6000 {
		prefix = string(r[len(r)-6000:])
	}
	if r := []rune(suffix); len(r) > 2000 {
		suffix = string(r[:2000])
	}
	stmt := ""
	if st, ok := db.StatementAtCursor(text, row, col); ok {
		stmt = st.Text
	}
	word := trailingWord(prefix)
	prov, conn, cache, maxTables, seq, tab := m.aiProv, m.conn, m.aiSchema, m.cfg.AI.MaxTables, m.aiSeq, m.id
	sendMeta := conn != nil && !m.running // the session is busy while a statement runs
	if sendMeta && prov.External() {
		if i := m.connIndex(conn.Name); i >= 0 {
			sendMeta = m.cfg.Connections[i].AIMetadata(m.cfg.AI.SendMetadata)
		} else {
			sendMeta = m.cfg.AI.SendMetadata
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	m.aiCancel, m.aiPending = cancel, true
	return func() tea.Msg {
		defer cancel()
		schema := ""
		if sendMeta {
			schema, _ = cache.Build(ctx, conn, stmt, word, maxTables) // without it the model still completes
		}
		out, err := prov.Complete(ctx, ai.Request{Prefix: prefix, Suffix: suffix, Schema: schema})
		return aiSuggestMsg{seq: seq, tab: tab, text: ai.Trim(out, prefix, suffix), snapshot: text, err: err}
	}
}

// aiSuggested shows a suggestion that still fits the text.
func (m *Model) aiSuggested(msg aiSuggestMsg) {
	if msg.seq != m.aiSeq {
		return // asked for older text
	}
	m.aiPending, m.aiCancel = false, nil
	if msg.err != nil {
		if !errors.Is(msg.err, context.Canceled) {
			m.aiState = -1
			m.setStatus(fmt.Sprintf("AI %s: %s (retrying in 30 s)", m.aiUse, firstLine(db.CleanError(msg.err))), true)
			m.aiBackoff = time.Now().Add(30 * time.Second)
		}
		return
	}
	m.aiState = 1 // the provider answered
	if msg.tab != m.id || m.ed.Text() != msg.snapshot || msg.text == "" || m.ed.PopupOpen() {
		return
	}
	m.ed.SetGhost(msg.text)
}

// trailingWord is the identifier just before the cursor.
func trailingWord(s string) string {
	r := []rune(s)
	i := len(r)
	for i > 0 && (unicode.IsLetter(r[i-1]) || unicode.IsDigit(r[i-1]) || r[i-1] == '_' || r[i-1] == '$' || r[i-1] == '#') {
		i--
	}
	return string(r[i:])
}

// aiLabel is the AI part of the status line ("" when AI is off).
func (m *Model) aiLabel() string {
	if m.aiProv == nil {
		return ""
	}
	l := "AI " + m.aiUse
	if m.aiPending {
		l += "…"
	}
	return l
}

var (
	aiOKStyle   = lipgloss.NewStyle().Background(lipgloss.Color("236")).Foreground(lipgloss.Color("114")).Bold(true) // green
	aiFailStyle = lipgloss.NewStyle().Background(lipgloss.Color("236")).Foreground(lipgloss.Color("203")).Bold(true) // red
)

// aiStyle colours the status line's AI label by the connection state.
func (m *Model) aiStyle() lipgloss.Style {
	switch m.aiState {
	case 1:
		return aiOKStyle
	case -1:
		return aiFailStyle
	}
	return statusStyle
}

// ---- AI command in the SQL panel ----

// isAICommand reports AI [gpu|cpu|claude|off].
func isAICommand(stmt string) bool { return strings.EqualFold(db.FirstKeyword(stmt), "AI") }

// aiCommand parses AI [profile]; "" asks for the current one.
func aiCommand(stmt string) (string, error) {
	f := strings.Fields(strings.TrimSuffix(strings.TrimSpace(stmt), ";"))
	if len(f) == 1 {
		return "", nil
	}
	switch use := strings.ToLower(f[1]); use {
	case "gpu", "cpu", "claude", "off":
		return use, nil
	}
	return "", fmt.Errorf("usage: AI gpu|cpu|claude|off")
}

// runAICommand shows (AI) or switches (AI gpu|cpu|claude|off) the profile.
func (m *Model) runAICommand(stmt string) tea.Cmd {
	use, err := aiCommand(stmt)
	if err != nil {
		m.setStatus(err.Error(), true)
		return nil
	}
	if use == "" {
		now := m.aiUse
		if now == "" {
			now = "off"
		}
		m.setStatus("AI profile: "+now+" (AI gpu|cpu|claude|off switches)", false)
		return nil
	}
	cmd := m.setAI(use)
	if m.aiUse == use { // setAI reports its own errors
		m.setStatus("AI profile: "+use, false)
	}
	return cmd
}
