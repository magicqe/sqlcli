package ui

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"sqlcli/internal/db"
	"sqlcli/internal/importer"
)

// Importing files into tables: Shift-I in the object tree asks for a file
// (and, unless a table is selected, the table: existing or new), shows a
// preview of how the columns match and how the first rows convert, and
// loads the rows in the tab's transaction (F9 commits, F8 rolls back).
// Rows that don't fit are written to <file>.bad. IMPORT 'file' INTO table
// in the SQL panel does the same without the preview.

type importState struct {
	plan     *importer.Plan
	top      int // first visible preview line
	badCount int // rows that won't convert (found while previewing)
}

type importPlanMsg struct {
	tab  int
	plan *importer.Plan
	err  error
}

type importDoneMsg struct {
	tab   int
	table string
	sum   importer.Summary
	err   error
}

func (m *Model) importOptions() importer.Options {
	ic := m.cfg.Import
	return importer.Options{BatchSize: ic.BatchSize, DateFormat: ic.DateFormat, Decimal: ic.Decimal, Stop: ic.OnError == "stop"}
}

// askImport starts an import from the object tree: into the selected table,
// or (anything else selected) into a table you name.
func (m *Model) askImport(sel *treeNode) {
	switch {
	case m.conn == nil:
		m.setStatus("Not connected", true)
		return
	case m.conn.ReadOnly:
		m.setStatus(fmt.Sprintf("connection %q is read-only", m.conn.Name), true)
		return
	case m.running:
		m.setStatus("Wait for the running statement (Ctrl-C cancels it)", true)
		return
	}
	table := ""
	if obj := treeObject(sel); obj != nil && obj.objType == "TABLE" {
		table = obj.name
	}
	label := "Import file (.csv .tsv .xlsx .json):"
	if table != "" {
		label = fmt.Sprintf("Import file into %s (.csv .tsv .xlsx .json):", table)
	}
	m.askFile(label, m.lastImport, func(v string) tea.Cmd {
		name := strings.TrimSpace(v)
		if name == "" {
			m.setStatus("Cancelled", false)
			return nil
		}
		path := expandHome(name)
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
		m.lastImport = name
		if table != "" {
			return m.prepareImport(path, "", table)
		}
		def := tableNameFor(path)
		m.ask("Import into table (existing, or a new one to create):", def, false, func(v string) tea.Cmd {
			owner, tbl, err := splitTableName(v)
			if err != nil {
				m.setStatus(err.Error(), true)
				return nil
			}
			return m.prepareImport(path, owner, tbl)
		})
		return nil
	})
}

// tableNameFor offers a table name for a file: its base name as an identifier.
func tableNameFor(path string) string {
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	return importer.Identifier(base)
}

var reTableName = regexp.MustCompile(`^(?:("[^"]+"|[A-Za-z][\w$#]*)\s*\.\s*)?("[^"]+"|[A-Za-z][\w$#]*)$`)

// splitTableName splits [owner.]table, upper-casing names that aren't quoted.
func splitTableName(s string) (string, string, error) {
	mm := reTableName.FindStringSubmatch(strings.TrimSpace(s))
	if mm == nil {
		return "", "", fmt.Errorf("%q is not a table name", strings.TrimSpace(s))
	}
	id := func(x string) string {
		if strings.HasPrefix(x, `"`) {
			return strings.Trim(x, `"`)
		}
		return strings.ToUpper(x)
	}
	owner := ""
	if mm[1] != "" {
		owner = id(mm[1])
	}
	return owner, id(mm[2]), nil
}

// prepareImport reads the file and plans the import in the background.
func (m *Model) prepareImport(path, owner, table string) tea.Cmd {
	conn, id, enc, opt := m.conn, m.id, m.cfg.Import.Encoding, m.importOptions()
	m.running = true
	m.runStart = time.Now()
	m.setStatus("Reading "+path+"...", false)
	return tea.Batch(tick(), func() tea.Msg {
		d, err := importer.Read(path, enc, "")
		if err != nil {
			return importPlanMsg{tab: id, err: err}
		}
		p, err := importer.Prepare(context.Background(), conn, d, owner, table, opt)
		return importPlanMsg{tab: id, plan: p, err: err}
	})
}

func (m *Model) importPlanned(msg importPlanMsg) {
	m.running = false
	if msg.err != nil {
		m.setStatus("Import: "+db.CleanError(msg.err), true)
		return
	}
	st := &importState{plan: msg.plan}
	for i := range msg.plan.Data.Rows {
		if _, err := msg.plan.Convert(i); err != nil {
			st.badCount++
		}
	}
	m.imp = st
	m.mode = modeImport
	m.status = ""
}

// updateImport handles keys in the preview.
func (m *Model) updateImport(key string) tea.Cmd {
	st := m.imp
	page := max(m.h-4, 1)
	switch key {
	case "esc", "q", "ctrl+c":
		m.imp, m.mode = nil, modeNormal
		m.setStatus("Import cancelled", false)
	case "up", "k", "ctrl+p":
		st.top--
	case "down", "j", "ctrl+n":
		st.top++
	case "pgup", "ctrl+u":
		st.top -= page
	case "pgdown", "ctrl+v":
		st.top += page
	case "home", "g":
		st.top = 0
	case "enter":
		return m.runImport(false)
	case "S": // the CREATE TABLE and INSERT statements into a new SQL tab
		return m.importScript()
	case "D":
		if st.plan.Create {
			m.setStatus("The table is new: there is nothing to delete", true)
			return nil
		}
		m.ask(fmt.Sprintf("Delete ALL rows of %s first, then import? (in the transaction: F8 brings them back) (y/N)", st.plan.Table), "", false, func(v string) tea.Cmd {
			if strings.EqualFold(strings.TrimSpace(v), "y") {
				return m.runImport(true)
			}
			return nil // back in the preview
		})
	}
	return nil
}

// importScript opens a new SQL tab with the import as an SQL script.
func (m *Model) importScript() tea.Cmd {
	st := m.imp
	m.imp, m.mode = nil, modeNormal
	text := st.plan.Script()
	table := st.plan.Table
	cmd := m.openTab() // its own session on the same connection
	m.ed.SetText(strings.TrimSuffix(text, "\n"))
	m.ed.SetCursor(0, 0)
	m.ddlName = "IMPORT " + strings.ToLower(table) // ^K D offers <table>.sql
	msg := fmt.Sprintf("Script for %s: %d INSERT statement(s)", table, len(st.plan.Data.Rows)-st.badCount)
	if st.plan.Create {
		msg += " after the CREATE TABLE"
	}
	if st.badCount > 0 {
		msg += fmt.Sprintf("; %d row(s) that don't convert are comments", st.badCount)
	}
	msg += ". F7 runs it."
	m.setStatus(msg, false)
	m.connectNote = msg
	return cmd
}

// runImport loads the planned rows in the background.
func (m *Model) runImport(deleteFirst bool) tea.Cmd {
	st := m.imp
	m.imp, m.mode = nil, modeNormal
	if st == nil {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.running, m.importing = true, true
	m.runStart = time.Now()
	m.importTotal = len(st.plan.Data.Rows)
	m.importDone = &atomic.Int64{}
	conn, id, opt, progress, p := m.conn, m.id, m.importOptions(), m.importDone, st.plan
	return tea.Batch(tick(), func() tea.Msg {
		defer cancel()
		sum, err := p.Run(ctx, conn, deleteFirst, opt, progress)
		return importDoneMsg{tab: id, table: p.Table, sum: sum, err: err}
	})
}

func (m *Model) importFinished(msg importDoneMsg) tea.Cmd {
	m.running, m.importing, m.cancel = false, false, nil
	text := msg.sum.Message(msg.table)
	var errText string
	if msg.err != nil {
		errText = db.CleanError(msg.err)
		text = "Import stopped: " + errText + " — " + text
	}
	m.res.set(nil, []string{text}, nil, errText)
	if !m.showResults {
		m.showResults = true
		m.layout()
	}
	m.setStatus(text, msg.err != nil || msg.sum.Skipped > 0)
	if msg.sum.Created { // a new table: reload the tree and completion data
		return tea.Batch(m.loadObjects(true), m.loadTree(true))
	}
	return nil
}

// importStatus is the status line while rows load.
func (m *Model) importStatus() string {
	done := 0
	if m.importDone != nil {
		done = int(m.importDone.Load())
	}
	return fmt.Sprintf("Importing… %d / %d rows (Ctrl-C stops)", done, m.importTotal)
}

// importView draws the preview.
func (m *Model) importView() string {
	st := m.imp
	p := st.plan
	d := p.Data
	var lines []string
	src := strings.ToUpper(d.Format)
	switch d.Format {
	case "csv", "tsv":
		sep := map[rune]string{',': "','", ';': "';'", '\t': "tab", '|': "'|'"}[d.Sep]
		src += fmt.Sprintf(", separator %s, %s", sep, d.Encoding)
	case "xlsx":
		src += fmt.Sprintf(", sheet %q", d.Sheet)
	}
	lines = append(lines, fmt.Sprintf("File:  %s  (%s, %d rows)", d.Path, src, len(d.Rows)))
	lines = append(lines, "")
	if p.Create {
		lines = append(lines, treeGroupStyle.Render(fmt.Sprintf("%s doesn't exist: it will be created (types guessed from the values):", p.Table)))
		lines = append(lines, strings.Split(p.CreateSQL, "\n")...)
	} else {
		lines = append(lines, treeGroupStyle.Render(fmt.Sprintf("Columns of %s filled from the file:", p.Table)))
		for _, mp := range p.Map {
			lines = append(lines, fmt.Sprintf("  %-30s → %s %s", d.Columns[mp.FileCol], mp.Column.Name, treeDimStyle.Render(mp.Column.Type)))
		}
		if len(p.FileSkipped) > 0 {
			lines = append(lines, hintText.Render("  File columns not in the table (left out): "+strings.Join(p.FileSkipped, ", ")))
		}
		if len(p.TableNoData) > 0 {
			lines = append(lines, hintText.Render("  Table columns not in the file (they get their defaults): "+strings.Join(p.TableNoData, ", ")))
		}
		if len(p.Unsupported) > 0 {
			lines = append(lines, errStyle.Render("  Can't be imported: "+strings.Join(p.Unsupported, ", ")))
		}
	}
	lines = append(lines, "")
	lines = append(lines, treeGroupStyle.Render("First rows, as they will be sent:"))
	// a small grid of the converted values; values that don't fit in red
	names := make([]string, len(p.Map))
	widths := make([]int, len(p.Map))
	for k, mp := range p.Map {
		names[k] = mp.Column.Name
		widths[k] = min(max(ansi.StringWidth(names[k]), 4), 24)
	}
	type cell struct {
		v   string
		bad bool
	}
	var grid [][]cell
	for i := 0; i < len(d.Rows) && i < 20; i++ {
		row := make([]cell, len(p.Map))
		vals, err := p.Convert(i)
		for k, mp := range p.Map {
			if err == nil {
				row[k] = cell{v: vals[k]}
				if vals[k] == "" {
					row[k].v = db.NullDisplay
				}
			} else {
				raw := d.Rows[i][mp.FileCol]
				row[k] = cell{v: raw, bad: strings.HasPrefix(err.Error(), mp.Column.Name+":")}
			}
			widths[k] = min(max(widths[k], ansi.StringWidth(row[k].v)), 24)
		}
		grid = append(grid, row)
	}
	pad := func(s string, w int) string {
		s = ansi.Truncate(s, w, "…")
		return s + strings.Repeat(" ", max(w-ansi.StringWidth(s), 0))
	}
	var hdr strings.Builder
	for k := range names {
		hdr.WriteString("│ " + pad(names[k], widths[k]) + " ")
	}
	lines = append(lines, headerStyle.Render(hdr.String()))
	for _, row := range grid {
		var b strings.Builder
		for k, c := range row {
			b.WriteString(sepStyle.Render("│ "))
			if c.bad {
				b.WriteString(errStyle.Render(pad(c.v, widths[k])))
			} else {
				b.WriteString(pad(c.v, widths[k]))
			}
			b.WriteString(" ")
		}
		lines = append(lines, b.String())
	}
	lines = append(lines, "")
	if st.badCount > 0 {
		lines = append(lines, errStyle.Render(fmt.Sprintf("%d row(s) won't convert (red); they will be skipped into %s.", st.badCount, strings.TrimSuffix(d.Path, filepath.Ext(d.Path))+".bad")))
	} else {
		lines = append(lines, okStyle.Render("All rows convert."))
	}

	vis := max(m.h-3, 1)
	st.top = min(max(st.top, 0), max(len(lines)-vis, 0))
	title := fmt.Sprintf("Import %s → %s", filepath.Base(d.Path), p.Table)
	if p.Create {
		title += " (new table)"
	}
	enter := "import"
	if p.Create {
		enter = "create the table and import"
	}
	hint := " " + hintKey.Render("Enter") + hintText.Render(" "+enter+"  ")
	if !p.Create {
		hint += hintKey.Render("D") + hintText.Render(" delete existing rows first  ")
	}
	hint += hintKey.Render("S") + hintText.Render(" SQL script to a new tab  ")
	hint += hintKey.Render("↑↓ PgUp PgDn") + hintText.Render(" scroll  ") + hintKey.Render("Esc") + hintText.Render(" cancel")
	if m.mode == modePrompt {
		hint = m.bottomLine()
	}
	return box(title, strings.Join(lines[st.top:], "\n"), m.w, m.h-1, true) + "\n" + ansi.Truncate(hint, m.w, "")
}

// ---- IMPORT command in the SQL panel ----

var reImport = regexp.MustCompile(`(?is)^IMP(?:ORT)?\s+(?:FILE\s+)?('[^']*'|"[^"]*"|\S+)\s+INTO\s+(\S+)((?:\s+(?:DELETE|SHEET\s+(?:'[^']*'|"[^"]*"|\S+)))*)\s*;?\s*$`)

var reImportOpt = regexp.MustCompile(`(?i)(DELETE)|SHEET\s+('[^']*'|"[^"]*"|\S+)`)

// importCommand is a parsed IMPORT 'file' INTO table [DELETE] [SHEET name].
type importCommand struct {
	path, owner, table, sheet string
	deleteFirst               bool
}

func parseImport(stmt string) (*importCommand, error) {
	mm := reImport.FindStringSubmatch(strings.TrimSpace(stmt))
	if mm == nil {
		return nil, fmt.Errorf("usage: IMPORT 'file' INTO [owner.]table [DELETE] [SHEET 'name']")
	}
	unq := func(s string) string { return strings.Trim(s, `'"`) }
	owner, table, err := splitTableName(mm[2])
	if err != nil {
		return nil, err
	}
	c := &importCommand{path: expandHome(unq(mm[1])), owner: owner, table: table}
	for _, o := range reImportOpt.FindAllStringSubmatch(mm[3], -1) {
		if o[2] != "" {
			c.sheet = unq(o[2])
		} else {
			c.deleteFirst = true
		}
	}
	return c, nil
}

// isImport reports whether a statement is the IMPORT command.
func isImport(stmt string) bool {
	return strings.EqualFold(db.FirstKeyword(stmt), "IMPORT") || strings.EqualFold(db.FirstKeyword(stmt), "IMP")
}

// runImportCommand runs IMPORT without a preview (in a script step).
func runImportCommand(ctx context.Context, conn *db.Conn, stmt, enc string, opt importer.Options) (string, bool, error) {
	c, err := parseImport(stmt)
	if err != nil {
		return "", false, err
	}
	d, err := importer.Read(c.path, enc, c.sheet)
	if err != nil {
		return "", false, err
	}
	p, err := importer.Prepare(ctx, conn, d, c.owner, c.table, opt)
	if err != nil {
		return "", false, err
	}
	sum, err := p.Run(ctx, conn, c.deleteFirst, opt, &atomic.Int64{})
	msg := sum.Message(c.table)
	if err != nil {
		return msg, sum.Created, err
	}
	return msg, sum.Created, nil
}
