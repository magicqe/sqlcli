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
	if m.aiMon != nil {
		p = m.aiMon.Wrap(p) // the status page and the log see every request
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
	if errors.Is(msg.err, context.Canceled) {
		m.setStatus(fmt.Sprintf("AI %s: loading the model stopped", msg.use), false)
	} else if msg.err != nil {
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
	switch code := hasCode(lines); {
	case strings.TrimSpace(strings.Join(lines, "")) == "":
		return nil // an empty panel: nothing to complete
	case !code && !m.cfg.AI.InComments:
		return nil // only comments (e.g. a Shift-F7 request): no SQL to complete yet
	}
	if !m.cfg.AI.InComments && writingComment(lines, row, col) {
		return nil // writing a comment (or a Shift-F7 request): no suggestions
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
	ctx, cancel := context.WithTimeout(ai.WithLabel(context.Background(), "inline", ""), 90*time.Second)
	m.aiCancel, m.aiPending = cancel, true
	return func() tea.Msg {
		defer cancel()
		var schema ai.Schema
		if sendMeta {
			schema, _ = cache.Build(ctx, conn, "INLINE", stmt, word, maxTables) // without it the model still completes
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
	if !m.cfg.AI.InComments {
		msg.text = cutComment(msg.text) // the model went on writing a comment
	}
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

// isAICommand reports AI [gpu|cpu|claude|off|status].
func isAICommand(stmt string) bool { return strings.EqualFold(db.FirstKeyword(stmt), "AI") }

// aiCommand parses AI [profile]; "" asks for the current one.
func aiCommand(stmt string) (string, error) {
	f := strings.Fields(strings.TrimSuffix(strings.TrimSpace(stmt), ";"))
	if len(f) == 1 {
		return "", nil
	}
	switch use := strings.ToLower(f[1]); use {
	case "gpu", "cpu", "claude", "off", "status", "skills":
		return use, nil
	}
	return "", fmt.Errorf("usage: AI gpu|cpu|claude|off|status|skills")
}

// runAICommand shows (AI) or switches (AI gpu|cpu|claude|off) the profile.
func (m *Model) runAICommand(stmt string) tea.Cmd {
	use, err := aiCommand(stmt)
	if err != nil {
		m.setStatus(err.Error(), true)
		return nil
	}
	if use == "status" {
		return m.openAIStatus()
	}
	if use == "skills" {
		return m.openAISkills()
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

// inComment reports whether the cursor (row, col) is inside a -- or
// /* */ comment, skipping strings ('...', q'[...]', "...").
func inComment(lines []string, row, col int) bool {
	const (
		code = iota
		str
		qstr
		ident
		block
	)
	state := code
	var qclose rune
	for r := 0; r <= row && r < len(lines); r++ {
		line := []rune(lines[r])
		end := len(line)
		if r == row {
			end = min(col, len(line))
		}
		for i := 0; i < end; i++ {
			c := line[i]
			next := rune(0)
			if i+1 < len(line) {
				next = line[i+1]
			}
			switch state {
			case code:
				switch {
				case c == '-' && next == '-':
					if r == row {
						return true // a line comment runs to the end of the line
					}
					i = end // the rest of an earlier line
				case c == '/' && next == '*':
					state = block
					i++
				case (c == 'q' || c == 'Q') && next == '\'' && i+2 < len(line) && qStart(line, i):
					qclose = line[i+2]
					switch qclose {
					case '[':
						qclose = ']'
					case '(':
						qclose = ')'
					case '{':
						qclose = '}'
					case '<':
						qclose = '>'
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
					if next == '\'' && i+1 < end {
						i++ // '' inside a string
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
					state = code
					i++
				}
			}
		}
	}
	return state == block
}

// qStart: the q at line[i] starts a q'...' string (not the end of a
// name), alone or after N (nq'...').
func qStart(line []rune, i int) bool {
	ident := func(j int) bool { return j >= 0 && isIdentRune(string(line[j])) }
	if !ident(i - 1) {
		return true
	}
	return (line[i-1] == 'n' || line[i-1] == 'N') && !ident(i-2)
}

// cutComment cuts a suggestion where a -- or /* comment starts (outside
// strings); "" if nothing but a comment (and blanks) is left.
func cutComment(s string) string {
	r := []rune(s)
	var quote rune // ', " or 0
	for i := 0; i < len(r); i++ {
		c := r[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case i+1 < len(r) && (c == '-' && r[i+1] == '-' || c == '/' && r[i+1] == '*'):
			out := strings.TrimRight(string(r[:i]), " \t\n")
			if strings.TrimSpace(out) == "" {
				return ""
			}
			return out
		}
	}
	return s
}

// ---- AI skills: the AI_SKILL table ----

type aiSkillsMsg struct {
	tab   int
	found bool
	err   error
}

// openAISkills opens a new tab with the AI_SKILL rows (editable: the
// content opens in the text panel), or with the CREATE TABLE script when
// the schema has no such table yet (not run: DDL commits).
func (m *Model) openAISkills() tea.Cmd {
	if m.conn == nil {
		m.setStatus("Not connected: the AI skills are in the connection's AI_SKILL table", true)
		return nil
	}
	conn, id := m.conn, m.id
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, found, err := conn.AISkills(ctx)
		return aiSkillsMsg{tab: id, found: found, err: err}
	}
}

// aiSkillsQuery shows the skills with ROWID, so they can be edited.
const aiSkillsQuery = `select rowid, s.* from ai_skill s order by s.sort_order, s.name;`

func (m *Model) aiSkillsRead(msg aiSkillsMsg) tea.Cmd {
	if msg.found {
		cmd := m.openQueryTab(aiSkillsQuery)
		m.connectNote = "AI skills: u or Enter edits a value (the content opens in the text panel), i adds a row, F9 commits"
		return cmd
	}
	if msg.err != nil {
		m.setStatus("AI skills: "+firstLine(db.CleanError(msg.err)), true)
		return nil
	}
	cmd := m.openTab()
	m.ed.SetText(aiSkillsScript)
	m.ed.SetCursor(0, 0)
	m.connectNote = "No AI_SKILL table yet: F7 runs this script to create it (the INSERT is an example)"
	return cmd
}

// aiSkillsScript creates the AI_SKILL table.
var aiSkillsScript = `-- AI skills: notes the AI gets with every request on this connection
-- (what the tables mean, joins without foreign keys, units, examples).
-- applies_to: ALL (every request), SQL (Shift-F7), FIX (Shift-F6), INLINE.
` + db.AISkillTable + `;

comment on table ai_skill is 'Notes for the sqlcli AI: what the tables mean, joins, units, examples';

insert into ai_skill (name, content) values ('Example',
'Write here what the schema does not say: what the tables are for,
how to join tables that have no foreign key, units of columns,
and example queries for common questions.');

commit;

` + strings.TrimSuffix(aiSkillsQuery, ";") + `;
`

// writingComment reports a cursor in a comment, by several checks, so a
// stray quote earlier in the panel (prompt It's done, an unfinished
// string) can't hide one: the scan from the top; the current line alone
// (a --); an open /* before the cursor (a plain search, blind to quotes);
// and a line holding only comments (F5's view, e.g. just after a */).
func writingComment(lines []string, row, col int) bool {
	if inComment(lines, row, col) || inComment(lines[row:row+1], 0, col) || openBlockBefore(lines, row, col) {
		return true
	}
	if strings.TrimSpace(lines[row]) == "" {
		return false
	}
	_, _, ok := db.RunCursor(strings.Join(lines, "\n"), row, col)
	return !ok
}

// openBlockBefore reports a /* before the cursor with no */ after it. A
// /* after -- on its line doesn't count.
func openBlockBefore(lines []string, row, col int) bool {
	for r := row; r >= 0; r-- {
		line := []rune(lines[r])
		if r == row {
			line = line[:min(col, len(line))]
		}
		s := string(line)
		if i := strings.Index(s, "--"); i >= 0 {
			if j := strings.Index(s, "/*"); j < 0 || j > i {
				s = s[:i] // the rest of the line is a -- comment
			}
		}
		open, closed := strings.LastIndex(s, "/*"), strings.LastIndex(s, "*/")
		switch {
		case open >= 0 && open > closed:
			return true
		case closed >= 0:
			return false
		}
	}
	return false
}

// hasCode reports text outside comments: anything but blanks, -- and
// /* */ comments (strings count as code).
func hasCode(lines []string) bool {
	inBlock := false
	for _, l := range lines {
		line := []rune(l)
		for i := 0; i < len(line); i++ {
			c := line[i]
			next := rune(0)
			if i+1 < len(line) {
				next = line[i+1]
			}
			switch {
			case inBlock:
				if c == '*' && next == '/' {
					inBlock = false
					i++
				}
			case c == '/' && next == '*':
				inBlock = true
				i++
			case c == '-' && next == '-':
				i = len(line)
			case c != ' ' && c != '\t' && c != '\r':
				return true
			}
		}
	}
	return false
}
