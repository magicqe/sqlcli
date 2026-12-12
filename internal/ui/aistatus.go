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
// for an answer (s stops one, S all), the recent ones and the log file.

type aiStatusState struct {
	sel int    // the selected running request
	top int    // first line shown
	msg string // the result of the last key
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

func (m *Model) updateAIStatus(key string) tea.Cmd {
	st := m.aiStat
	running := m.aiMon.Running()
	st.sel = min(max(st.sel, 0), max(len(running)-1, 0))
	switch key {
	case "esc", "q", "ctrl+c", "enter", "shift+f8":
		m.aiStat, m.mode = nil, modeNormal
	case "up", "k":
		st.sel = max(st.sel-1, 0)
	case "down", "j":
		st.sel = min(st.sel+1, max(len(running)-1, 0))
	case "pgup":
		st.top = max(st.top-max(m.h-4, 1), 0)
	case "pgdown":
		st.top += max(m.h-4, 1)
	case "s", "delete", "x":
		if len(running) == 0 {
			st.msg = "Nothing is running"
		} else if c := running[st.sel]; m.aiMon.Stop(c.ID) {
			st.msg = fmt.Sprintf("Stopped #%d (%s)", c.ID, c.Kind)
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
	}
	return nil
}

func (m *Model) aiStatusView() string {
	st := m.aiStat
	var lines []string
	field := func(name, value string) {
		lines = append(lines, treeGroupStyle.Render(fmt.Sprintf("%-10s", name))+" "+value)
	}
	use := m.aiUse
	if use == "" {
		use = "off"
	}
	profile := use
	if m.aiProv != nil {
		if d := ai.Describe(m.aiProv); d != "" {
			profile += " — " + d
		}
	} else {
		profile += treeDimStyle.Render("   (AI gpu|cpu|claude in the SQL panel switches it on)")
	}
	field("Profile", profile)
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
	meta := "no connection"
	if m.conn != nil {
		send := true
		if m.aiProv != nil && m.aiProv.External() {
			send = m.cfg.AI.SendMetadata
			if i := m.connIndex(m.conn.Name); i >= 0 {
				send = m.cfg.Connections[i].AIMetadata(m.cfg.AI.SendMetadata)
			}
		}
		if send {
			meta = fmt.Sprintf("%s: sent (max_tables %d)", m.conn.Name, m.cfg.AI.MaxTables)
			if n, ok := m.aiSchema.Cached(m.conn.Name); ok {
				meta += fmt.Sprintf(", %d tables and views read", n)
			} else {
				meta += ", not read yet"
			}
		} else {
			meta = m.conn.Name + ": not sent (send_metadata / ai_send_metadata = false)"
		}
	}
	field("Schema", meta)
	if p := m.aiMon.LogPath(); p != "" {
		field("Log file", p)
	} else {
		field("Log file", treeDimStyle.Render("off (log_file in [ai])"))
	}
	lines = append(lines, "")

	running := m.aiMon.Running()
	st.sel = min(max(st.sel, 0), max(len(running)-1, 0))
	lines = append(lines, treeGroupStyle.Render(fmt.Sprintf("Waiting for an answer (%d)", len(running))))
	if len(running) == 0 {
		lines = append(lines, treeDimStyle.Render("  nothing"))
	}
	for i, c := range running {
		mark := "  "
		if i == st.sel {
			mark = hintKey.Render("> ")
		}
		lines = append(lines, mark+callLine(c, time.Since(c.Start), ""))
	}
	lines = append(lines, "")
	recent := m.aiMon.Recent()
	lines = append(lines, treeGroupStyle.Render("Recent")+treeDimStyle.Render("  (newest first)"))
	if len(recent) == 0 {
		lines = append(lines, treeDimStyle.Render("  nothing yet"))
	}
	for _, c := range recent {
		res := fmt.Sprintf("ok, %d chars", c.Received)
		switch {
		case c.Stopped:
			res = "stopped"
		case c.Err != "":
			res = errStyle.Render(firstLine(c.Err))
		}
		lines = append(lines, "  "+callLine(c, c.Dur, res))
	}

	vis := max(m.h-3, 1)
	st.top = min(max(st.top, 0), max(len(lines)-vis, 0))
	for i := range lines {
		lines[i] = ansi.Truncate(lines[i], max(m.w-4, 1), "…")
	}
	hint := " " + hintKey.Render("↑↓") + hintText.Render(" choose  ") + hintKey.Render("s") + hintText.Render(" stop it  ") +
		hintKey.Render("S") + hintText.Render(" stop all  ") + hintKey.Render("r") + hintText.Render(" reread the schema  ") +
		hintKey.Render("PgUp PgDn") + hintText.Render(" scroll  ") + hintKey.Render("Esc") + hintText.Render(" close")
	if st.msg != "" {
		hint = " " + st.msg + "   " + hint
	}
	return box("AI status", strings.Join(lines[st.top:], "\n"), m.w, m.h-1, true) + "\n" + ansi.Truncate(hint, m.w, "")
}

// callLine is one request: number, start, kind, profile, time, result, what.
func callLine(c ai.Call, d time.Duration, result string) string {
	s := fmt.Sprintf("#%-4d %s  %-8s %-6s %6.1f s  ", c.ID, c.Start.Format("15:04:05"), c.Kind, c.Profile, d.Seconds())
	if result != "" {
		s += result + "  "
	}
	return s + treeDimStyle.Render(c.Summary)
}
