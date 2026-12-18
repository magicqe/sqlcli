package ui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"sqlcli/internal/ai"
)

// The AI status page (Shift-F8): the profile in use, the requests waiting
// for an answer (s stops one, S all), the recent ones (Enter shows what was
// sent and the answer) and the log file.

type aiStatusState struct {
	selID  int      // the selected request (by number: the lists move)
	top    int      // first line shown
	msg    string   // the result of the last key
	detail *ai.Call // the request shown in full (Enter)
	dtop   int      // first line of the detail shown
}

type aiStatusTickMsg struct{}

func aiStatusTick() tea.Cmd {
	return tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg { return aiStatusTickMsg{} })
}

func (m *Model) openAIStatus() tea.Cmd {
	m.aiStat = &aiStatusState{}
	m.mode = modeAIStatus
	return aiStatusTick()
}

// aiStatusTicked refreshes the page (elapsed times, finished requests).
func (m *Model) aiStatusTicked() tea.Cmd {
	if m.mode != modeAIStatus {
		return nil
	}
	return aiStatusTick()
}

// aiCalls are the running requests (oldest first) and then the recent
// ones (newest first), and the index of the selected one.
func (m *Model) aiCalls() ([]ai.Call, int, int) {
	running := m.aiMon.Running()
	all := append(running, m.aiMon.Recent()...)
	sel := 0
	for i, c := range all {
		if c.ID == m.aiStat.selID {
			sel = i
		}
	}
	if len(all) > 0 {
		m.aiStat.selID = all[sel].ID
	}
	return all, len(running), sel
}

func (m *Model) updateAIStatus(key string) tea.Cmd {
	st := m.aiStat
	page := max(m.h-4, 1)
	if st.detail != nil { // the request in full
		switch key {
		case "esc", "q", "enter", "backspace", "left":
			st.detail = nil
		case "up", "k":
			st.dtop--
		case "down", "j":
			st.dtop++
		case "pgup":
			st.dtop -= page
		case "pgdown", " ":
			st.dtop += page
		case "home":
			st.dtop = 0
		case "end":
			st.dtop = 1 << 30
		case "ctrl+c":
			m.aiStat, m.mode = nil, modeNormal
		}
		return nil
	}
	all, nRun, sel := m.aiCalls()
	switch key {
	case "esc", "q", "ctrl+c", "shift+f8":
		m.aiStat, m.mode = nil, modeNormal
	case "up", "k":
		if sel > 0 {
			st.selID = all[sel-1].ID
		}
	case "down", "j":
		if sel+1 < len(all) {
			st.selID = all[sel+1].ID
		}
	case "home":
		if len(all) > 0 {
			st.selID = all[0].ID
		}
	case "pgup":
		st.top = max(st.top-page, 0)
	case "pgdown":
		st.top += page
	case "enter", "right":
		if len(all) > 0 {
			c := all[sel]
			st.detail, st.dtop = &c, 0
		}
	case "s", "delete", "x":
		switch {
		case nRun == 0:
			st.msg = "Nothing is waiting for an answer"
		case sel >= nRun:
			st.msg = fmt.Sprintf("#%d has finished", all[sel].ID)
		case m.aiMon.Stop(all[sel].ID):
			st.msg = fmt.Sprintf("Stopped #%d (%s)", all[sel].ID, all[sel].Kind)
		}
	case "S":
		st.msg = fmt.Sprintf("Stopped %d request(s)", m.aiMon.StopAll())
	case "r":
		if m.conn == nil || m.aiSchema == nil {
			st.msg = "No connection"
		} else {
			m.aiSchema.Reset(m.conn.Name)
			st.msg = "The schema of " + m.conn.Name + " is read again with the next request"
		}
	case "e", "E": // the AI_SKILL table: its rows in a new tab, or the script that creates it
		if m.conn == nil {
			st.msg = "No connection: the AI skills are in the connection's AI_SKILL table"
			return nil
		}
		m.aiStat, m.mode = nil, modeNormal
		return m.openAISkills()
	}
	return nil
}

// aiDetailView is one request in full: what was sent and the answer.
func (m *Model) aiDetailView() string {
	st := m.aiStat
	c := st.detail
	var lines []string
	head := func(s string) { lines = append(lines, treeGroupStyle.Render(s)) }
	width := max(m.w-8, 20)
	body := func(s string) { // long lines (a table's columns) wrap
		for _, l := range strings.Split(strings.ReplaceAll(s, "\t", "    "), "\n") {
			for i, part := range strings.Split(ansi.Wordwrap(l, width, " ,"), "\n") {
				if i > 0 {
					part = "    " + part
				}
				lines = append(lines, "  "+part)
			}
		}
		lines = append(lines, "")
	}
	lines = append(lines, fmt.Sprintf("#%d %s %s, started %s, %d chars sent", c.ID, c.Profile, c.Kind, c.Start.Format("15:04:05"), c.Sent), "")
	if len(c.Request) == 0 {
		lines = append(lines, treeDimStyle.Render("  nothing sent (loading the model)"), "")
	}
	for _, d := range c.Request {
		head(fmt.Sprintf("%s (%d chars)", strings.ToUpper(d.Name[:1])+d.Name[1:], len([]rune(d.Value))))
		body(d.Value)
	}
	switch {
	case c.Dur == 0:
		head("Answer: still waiting")
	case c.Stopped:
		head(fmt.Sprintf("Answer: stopped after %.1f s", c.Dur.Seconds()))
	case c.Err != "":
		head(fmt.Sprintf("Answer: error after %.1f s", c.Dur.Seconds()))
		body(errStyle.Render(c.Err))
	default:
		head(fmt.Sprintf("Answer after %.1f s (%d chars)", c.Dur.Seconds(), c.Received))
		body(c.Answer)
	}
	if c.Tokens != (ai.Usage{}) {
		head("Tokens: " + c.Tokens.String())
	}
	vis := max(m.h-3, 1)
	st.dtop = min(max(st.dtop, 0), max(len(lines)-vis, 0))
	shown := lines[st.dtop:]
	if len(shown) > vis {
		shown = shown[:vis]
	}
	for i := range shown {
		shown[i] = ansi.Truncate(shown[i], max(m.w-4, 1), "…")
	}
	title := fmt.Sprintf("AI request #%d — lines %d-%d of %d", c.ID, st.dtop+1, st.dtop+len(shown), len(lines))
	hint := " " + hintKey.Render("↑↓ PgUp PgDn Home End") + hintText.Render(" scroll  ") + hintKey.Render("Esc") + hintText.Render(" back to the list")
	return box(title, strings.Join(shown, "\n"), m.w, m.h-1, true) + "\n" + ansi.Truncate(hint, m.w, "")
}

func (m *Model) aiStatusView() string {
	st := m.aiStat
	if st.detail != nil {
		return m.aiDetailView()
	}
	var lines []string
	field := func(name, value string) {
		lines = append(lines, treeGroupStyle.Render(fmt.Sprintf("%-13s", name))+" "+value)
	}
	use := m.aiUse
	if use == "" {
		use = "off"
	}
	if m.aiProv == nil {
		use += treeDimStyle.Render("   (AI gpu|cpu|claude in the SQL panel switches it on)")
	}
	field("Profile", use)
	if m.aiProv != nil {
		for _, d := range ai.Details(m.aiProv) {
			field(d.Name, d.Value)
		}
	}
	switch {
	case m.aiProv == nil:
	case m.aiState == 1:
		field("State", aiOKStyle.Render(" answering "))
	case m.aiState == -1:
		field("State", aiFailStyle.Render(" the last request failed "))
	default:
		field("State", "no answer yet")
	}
	inline := "off"
	if m.cfg.AI.Inline {
		inline = fmt.Sprintf("on, after a %d ms pause at the end of a line", m.cfg.AI.DelayMS)
		if !m.cfg.AI.InComments {
			inline += ", not in comments"
		}
	}
	field("Inline", inline)
	if t := m.cfg.AI.GenTimeout; t > 0 {
		field("SQL timeout", fmt.Sprintf("%d s (generate_timeout_seconds)", t))
	} else {
		field("SQL timeout", "no limit (generate_timeout_seconds = 0)")
	}
	field("Send schema", m.aiSendSchema())
	field("Max tables", fmt.Sprintf("%d (a schema with no more tables is described whole for SQL)", m.cfg.AI.MaxTables))
	switch {
	case m.conn == nil:
		field("Schema", "no connection")
	default:
		if n, ok := m.aiSchema.Cached(m.conn.Name); ok {
			field("Schema", fmt.Sprintf("%s: %d tables and views read", m.conn.Name, n))
		} else {
			field("Schema", m.conn.Name+": not read yet (read with the first request)")
		}
	}
	switch {
	case m.conn == nil:
	default:
		n, chars, found, errText, read := m.aiSchema.Skills(m.conn.Name)
		switch {
		case !read:
			field("Skills", "not read yet (with the first request)")
		case errText != "":
			field("Skills", errStyle.Render("AI_SKILL: "+errText))
		case !found:
			field("Skills", treeDimStyle.Render("no AI_SKILL table (e creates it)"))
		default:
			field("Skills", fmt.Sprintf("%d from AI_SKILL, %s characters (e edits them)", n, groupDigits(chars)))
		}
	}
	last := "nothing yet"
	for _, c := range append(m.aiMon.Running(), m.aiMon.Recent()...) {
		if v := schemaPart(c); v != "" {
			last = fmt.Sprintf("#%d %s, %d chars", c.ID, c.Kind, len([]rune(v))) + treeDimStyle.Render("   (Enter on it shows it)")
			break
		}
	}
	field("Last schema", last)
	totals := m.aiMon.Totals()
	if len(totals) == 0 {
		field("Tokens", treeDimStyle.Render("none yet"))
	}
	for i, t := range totals {
		name := ""
		if i == 0 {
			name = "Tokens"
		}
		field(name, fmt.Sprintf("%s: %s in, %s out in %d request(s)", t.Profile, groupDigits(t.Input()), groupDigits(t.Out), t.Requests)+
			cacheNote(t.Usage))
	}
	if p := m.aiMon.LogPath(); p != "" {
		field("Log file", p)
	} else {
		field("Log file", treeDimStyle.Render("off (log_file in [ai])"))
	}
	lines = append(lines, "")

	all, nRun, sel := m.aiCalls()
	selLine := 0
	row := func(i int, c ai.Call, d time.Duration, res string) {
		mark := "  "
		if i == sel {
			mark, selLine = hintKey.Render("> "), len(lines)
		}
		lines = append(lines, mark+callLine(c, d, res))
	}
	lines = append(lines, treeGroupStyle.Render(fmt.Sprintf("Waiting for an answer (%d)", nRun)))
	if nRun == 0 {
		lines = append(lines, treeDimStyle.Render("  nothing"))
	}
	for i, c := range all[:nRun] {
		row(i, c, time.Since(c.Start), "")
	}
	lines = append(lines, "")
	lines = append(lines, treeGroupStyle.Render("Recent")+treeDimStyle.Render("  (newest first)"))
	if len(all) == nRun {
		lines = append(lines, treeDimStyle.Render("  nothing yet"))
	}
	for i, c := range all[nRun:] {
		res := fmt.Sprintf("ok, %d chars", c.Received)
		switch {
		case c.Stopped:
			res = "stopped"
		case c.Err != "":
			res = errStyle.Render(firstLine(c.Err))
		}
		row(nRun+i, c, c.Dur, res)
	}

	vis := max(m.h-3, 1)
	if len(all) > 0 { // keep the selected request in view
		st.top = min(st.top, selLine)
		st.top = max(st.top, selLine-vis+1)
	}
	st.top = min(max(st.top, 0), max(len(lines)-vis, 0))
	for i := range lines {
		lines[i] = ansi.Truncate(lines[i], max(m.w-4, 1), "…")
	}
	hint := " " + hintKey.Render("↑↓") + hintText.Render(" choose  ") + hintKey.Render("Enter") + hintText.Render(" what was sent  ") +
		hintKey.Render("s") + hintText.Render(" stop it  ") +
		hintKey.Render("S") + hintText.Render(" stop all  ") + hintKey.Render("r") + hintText.Render(" reread the schema  ") +
		hintKey.Render("e") + hintText.Render(" edit skills  ") +
		hintKey.Render("PgUp PgDn") + hintText.Render(" scroll  ") + hintKey.Render("Esc") + hintText.Render(" close")
	if st.msg != "" {
		hint = " " + st.msg + "   " + hint
	}
	return box("AI status", strings.Join(lines[st.top:], "\n"), m.w, m.h-1, true) + "\n" + ansi.Truncate(hint, m.w, "")
}

// aiSendSchema says whether the schema goes with requests, and why.
func (m *Model) aiSendSchema() string {
	if m.aiProv != nil && !m.aiProv.External() {
		return "yes (a local model always gets it)"
	}
	if m.conn != nil {
		if i := m.connIndex(m.conn.Name); i >= 0 && m.cfg.Connections[i].AISendMeta != nil {
			if *m.cfg.Connections[i].AISendMeta {
				return "yes (ai_send_metadata = true for " + m.conn.Name + ")"
			}
			return "no (ai_send_metadata = false for " + m.conn.Name + ")"
		}
	}
	if m.cfg.AI.SendMetadata {
		return "yes (send_metadata = true)"
	}
	return "no (send_metadata = false)"
}

// schemaPart is the schema a request sent ("" = none).
func schemaPart(c ai.Call) string {
	for _, d := range c.Request {
		if d.Name == "schema" {
			return d.Value
		}
	}
	return ""
}

// callLine is one request: number, start, kind, profile, time, result, what.
func callLine(c ai.Call, d time.Duration, result string) string {
	s := fmt.Sprintf("#%-4d %s  %-8s %-6s %6.1f s  ", c.ID, c.Start.Format("15:04:05"), c.Kind, c.Profile, d.Seconds())
	if c.Tokens != (ai.Usage{}) {
		s += fmt.Sprintf("%7s → %-5s tok  ", shortCount(c.Tokens.Input()), shortCount(c.Tokens.Out))
	}
	if result != "" {
		s += result + "  "
	}
	return s + treeDimStyle.Render(c.Summary)
}

// groupDigits writes 1234567 as 1,234,567.
func groupDigits(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// shortCount writes 7210 as 7.2k.
func shortCount(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 10_000:
		return fmt.Sprintf("%dk", n/1000)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return fmt.Sprint(n)
}

// cacheNote is the cached part of Claude's input.
func cacheNote(u ai.Usage) string {
	if u.CacheRead == 0 && u.CacheWrite == 0 {
		return ""
	}
	return treeDimStyle.Render(fmt.Sprintf("   (of the input %s read from the cache, %s written to it)", groupDigits(u.CacheRead), groupDigits(u.CacheWrite)))
}
