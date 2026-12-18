// Package ui is the Bubble Tea front end of sqlcli.
package ui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"sqlcli/internal/ai"
	"sqlcli/internal/complete"
	"sqlcli/internal/config"
	"sqlcli/internal/db"
	"sqlcli/internal/editor"
	"sqlcli/internal/export"
	"sqlcli/internal/history"
	"sqlcli/internal/script"
	"sqlcli/internal/version"
)

type focus int

const (
	focusEditor focus = iota
	focusResults
	focusConns
	focusTree // object tree under the connections
)

type mode int

const (
	modeNormal mode = iota
	modePrompt
	modeHistory
	modeHelp
	modeRecord
	modeConnView
	modeSessions
	modeText     // the text editor panel (CLOB values)
	modeReplace  // search and replace: asking at each match
	modeImport   // the import preview (tree Shift-I)
	modeAIFix    // the AI fix preview (Shift-F6)
	modeAIGen    // the generated SQL preview (Shift-F7)
	modeAIStatus // the AI status page (Shift-F8)
)

type prompt struct {
	back     mode // mode to return to when the question ends (normal or record view)
	label    string
	input    []rune
	cur      int
	mask     bool
	files    bool // Tab completes file names
	onSubmit func(string) tea.Cmd
	onChange func(string) // called after each edit of the input (live filters)
	onCancel func()       // called when the question is cancelled

	// Tab cycling through several matching file names
	cycleDir string
	cycle    []string
	cycleIdx int
}

// tab is one SQL panel: an editor, its results and its own Oracle session.
type tab struct {
	id   int
	conn *db.Conn
	ed   *editor.Editor
	res  resultView

	connecting   bool
	connectingTo string // name of the connection being opened

	status    string
	statusErr bool

	running  bool
	cancel   context.CancelFunc
	runStart time.Time

	fetching bool // running is a FetchMore of the current result
	fetchAll bool // keep fetching batches until the cursor is exhausted
	jumpEnd  bool // select the last row when the fetch-all finishes

	afterFetch   func() tea.Cmd // runs when a fetch-all completes (export)
	file         string         // file the SQL was last saved to (^K D)
	ddlName      string         // "PACKAGE TESTPKG" for a tab opened with the DDL of an object
	env          *script.Env    // substitution variables and SET DEFINE (SQL*Plus)
	spool        *spooler       // SPOOL file of this tab
	pendingRow   int            // row to select once enough rows are fetched
	runOnConnect bool           // run the SQL panel's text once the tab is connected (tree s / e)
	fixStmt      string         // the last statement that failed, for the AI fix (Shift-F6)
	fixErr       string         // its error
	connectNote  string         // status message to show once the tab is connected (replaces "Connected to")
	explaining   bool           // the running script is an explain plan (Shift-F5)
	hasPending   bool

	// last statement run, shown at the bottom of the SQL panel
	runState    runState
	runElapsed  time.Duration
	runAt       time.Time // when it finished
	runSummary  string    // e.g. "3 rows updated", "ORA-00942: ..."
	runIsQuery  bool      // summary is the live row count of the result
	exporting   bool
	importing   bool          // rows of a file are loading (progress in the status line)
	importTotal int           // rows in the file
	importDone  *atomic.Int64 // rows done so far
}

type runState int

const (
	runNone runState = iota
	runOK
	runFailed
	runCancelled
)

type Model struct {
	cfg  *config.Config
	hist *history.Store

	*tab             // the active tab; its fields are used as m.ed, m.conn, ...
	tabs      []*tab // all tabs, in display order
	nextTabID int
	inBg      bool // handling a message for a tab that is not active

	w, h  int
	focus focus
	mode  mode

	prompt      prompt
	text        *textEdit       // the text editor panel, in modeText
	replace     *editor.Replace // search and replace in progress, in modeReplace
	connSel     int
	showConns   bool   // connections panel visible (F2)
	showResults bool   // results panel visible (F3)
	showSQL     bool   // SQL panel visible (F4)
	lastExport  string // file name offered by the next export

	catalogs map[string]*catalog // completion data per connection name
	trees    map[string]*objTree // object tree per connection name

	helpTop      int               // first visible line of the help screen
	recTop       int               // first visible line of the record view
	recLeft      int               // first visible column of the values in the record view (Shift-←→)
	keymap       map[string]string // configured keys ([keys]) -> the default key of their action; "" = disabled
	tabFirst     int               // first tab shown on a scrolled tab bar
	tabFollow    *tab              // the active tab the bar last scrolled to
	kPrefix      bool              // ^K pressed outside the editor
	drag         dragState         // mouse selection in progress
	mouseBlock   bool              // the editor block was made by dragging (a click clears it)
	lastClickAt  time.Time         // for double-click on a connection
	lastClickRow int

	sessList         []history.SessionInfo // F10 session window
	sessSel          int
	sessionName      string       // last saved or loaded session, offered when saving
	lastSourceSearch string       // last text searched in definitions (tree F)
	lastImport       string       // last file imported (tree Shift-I)
	imp              *importState // the import preview, in modeImport

	aiProv         ai.Provider        // the AI profile in use (nil = off)
	aiUse          string             // its name: gpu, cpu, claude, off
	aiSeq          int                // counts edits: an answer for older text is dropped
	aiCancel       context.CancelFunc // the pending request
	aiPending      bool
	aiState        int             // 0 not known yet, 1 the last warm-up / request succeeded, -1 it failed
	aiBackoff      time.Time       // after an error, no requests until then
	aiSchema       *ai.SchemaCache // schema descriptions per connection
	aiMon          *ai.Monitor     // running and recent AI requests, the AI log
	aiStat         *aiStatusState  // the AI status page, in modeAIStatus
	fix            *fixState       // the AI fix preview, in modeAIFix
	gen            *genState       // the generated SQL preview, in modeAIGen
	lastGenRequest string          // the last request for generated SQL
	startSession   string          // session to load at start (-s)
	exitMsg        string          // shown after the program ends

	histEntries []history.Entry
	histSel     int
	histFilter  []rune

	quitting bool
}

// New builds the UI model. initialConn, if non-empty, is connected at start.
func New(cfg *config.Config, hist *history.Store, initialConn string) *Model {
	m := &Model{cfg: cfg, hist: hist, showConns: cfg.UI.ShowConnections, showResults: true, showSQL: true}
	m.aiMon = ai.NewMonitor()
	m.aiMon.SetLog(cfg.AI.LogFile)
	m.keymap, _ = cfg.KeyMap() // checked when the config was loaded
	SetSelectionColor(cfg.UI.SelectionColor)
	m.tab = m.newTab()
	for i, c := range cfg.Connections {
		if strings.EqualFold(c.Name, initialConn) {
			m.connSel = i
		}
	}
	if initialConn == "" {
		m.showConns = true // the user has to pick a connection
		m.focus = focusConns
		m.status = "Select a connection and press Enter (a = add, d = delete). Config: " + cfg.Path()
	}
	return m
}

// newTab creates an empty tab after the existing ones.
func (m *Model) newTab() *tab {
	ed := editor.New()
	ed.TabWidth = m.cfg.Editor.TabWidth
	ed.AutoIndent = m.cfg.Editor.AutoIndent
	ed.Highlight = bool(m.cfg.Editor.SyntaxHighlight)
	t := &tab{id: m.nextTabID, ed: ed, env: script.NewEnv(bool(m.cfg.Query.Substitution)), spool: &spooler{}}
	m.nextTabID++
	m.tabs = append(m.tabs, t)
	return t
}

func (m *Model) tabIndex(t *tab) int {
	for i, x := range m.tabs {
		if x == t {
			return i
		}
	}
	return -1
}

func (m *Model) findTab(id int) *tab {
	for _, t := range m.tabs {
		if t.id == id {
			return t
		}
	}
	return nil
}

// onTab runs f with tab id temporarily active, so handlers for background
// work update the tab that started it.
func (m *Model) onTab(id int, f func() tea.Cmd) tea.Cmd {
	t := m.findTab(id)
	if t == nil {
		return nil
	}
	saved, savedBg := m.tab, m.inBg
	m.tab, m.inBg = t, t != saved
	cmd := f()
	m.tab, m.inBg = saved, savedBg
	return cmd
}

func (m *Model) anyRunning() bool {
	for _, t := range m.tabs {
		if t.running || t.connecting {
			return true
		}
	}
	return false
}

// CloseAll closes every tab's connection, rolling back open transactions.
func (m *Model) CloseAll() {
	for _, t := range m.tabs {
		if t.conn != nil {
			_ = t.conn.Close()
		}
		t.spool.close()
	}
}

// connIndex returns the config index of the named connection, or -1.
func (m *Model) connIndex(name string) int {
	for i, c := range m.cfg.Connections {
		if c.Name == name {
			return i
		}
	}
	return -1
}

// openTab opens a new tab on the active tab's connection and switches to it.
func (m *Model) openTab() tea.Cmd {
	from := m.conn
	t := m.newTab()
	m.tab = t
	m.focusEditor()
	m.layout()
	if from != nil {
		if i := m.connIndex(from.Name); i >= 0 {
			return m.connect(i)
		}
	}
	m.setStatus("New tab. Choose a connection in the connections panel (F2 shows it).", false)
	return nil
}

func (m *Model) switchTab(i int) {
	if len(m.tabs) == 0 {
		return
	}
	i = (i%len(m.tabs) + len(m.tabs)) % len(m.tabs)
	m.tab = m.tabs[i]
	if (m.focus == focusConns || m.focus == focusTree) && !m.showConns {
		m.focusMain()
	}
}

// closeTab closes the active tab; closing the last one quits.
func (m *Model) closeTab() tea.Cmd {
	if len(m.tabs) == 1 {
		return m.quit()
	}
	if m.running {
		m.setStatus("A statement is running in this tab; Ctrl-C cancels it first", true)
		return nil
	}
	doClose := func() tea.Cmd {
		i := m.tabIndex(m.tab)
		if m.conn != nil {
			_ = m.conn.Close()
		}
		m.tabs = append(m.tabs[:i], m.tabs[i+1:]...)
		m.tab = m.tabs[min(i, len(m.tabs)-1)]
		m.layout()
		m.setStatus(fmt.Sprintf("Tab closed; %d tab(s) open", len(m.tabs)), false)
		return nil
	}
	if m.conn != nil && m.conn.InTransaction() {
		m.ask("This tab has an open transaction; it will be rolled back. Close? (y/N)", "", false, func(v string) tea.Cmd {
			if strings.EqualFold(strings.TrimSpace(v), "y") {
				return doClose()
			}
			return nil
		})
		return nil
	}
	return doClose()
}

// StartWithSession makes the program load a saved session when it starts,
// instead of connecting a single tab. The connections panel is shown as
// configured (ui.show_connections); the editor has the focus.
func (m *Model) StartWithSession(name string) {
	m.startSession = name
	m.focus = focusEditor
	m.status = ""
}

func (m *Model) Init() tea.Cmd {
	var aiCmd tea.Cmd
	if m.cfg.AI.Use != "" && m.cfg.AI.Use != "off" { // the configured AI profile (a local model loads now)
		aiCmd = m.setAI(m.cfg.AI.Use)
	}
	if m.startSession != "" {
		return tea.Batch(aiCmd, m.loadSession(m.startSession))
	}
	if m.focus != focusConns && len(m.cfg.Connections) > 0 {
		return tea.Batch(aiCmd, m.connect(m.connSel))
	}
	return aiCmd
}

// ---- messages ----

type connectedMsg struct {
	tab  int
	conn *db.Conn
	err  error
	name string
}

type execDoneMsg struct {
	tab      int
	ddl      bool // a statement changed the schema (reload completion data)
	skills   bool // a statement used the AI_SKILL table (read the AI skills again)
	last     *db.Result
	messages []string
	output   []string // DBMS_OUTPUT of all statements
	compile  []string // compilation errors (object line, then "LINE/COL text" lines)
	err      error
	elapsed  time.Duration
	aiUse    string // the AI command chose this profile
	failStmt string // the statement that failed (or compiled with errors), for the AI fix
	failErr  string // its error
}

type fetchMsg struct {
	tab  int
	rows [][]string
	done bool
	err  error
}

type objectsMsg struct {
	conn string
	objs []db.ObjectInfo
	err  error
}

type membersMsg struct {
	conn    string
	ref     complete.TableRef
	members []db.Member
	err     error
}

type columnsMsg struct {
	conn string
	ref  complete.TableRef
	cols []string
	err  error
}

type exportDoneMsg struct {
	tab  int
	path string
	rows int
	err  error
}

type tickMsg struct{}

func tick() tea.Cmd {
	return tea.Tick(200*time.Millisecond, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m *Model) setStatus(s string, isErr bool) { m.status, m.statusErr = s, isErr }

func (m *Model) connect(i int) tea.Cmd {
	if i < 0 || i >= len(m.cfg.Connections) {
		return nil
	}
	c := m.cfg.Connections[i]
	if m.conn != nil && m.conn.InTransaction() {
		m.setStatus("Roll back (F8) or commit (F9) the open transaction before switching connections", true)
		return nil
	}
	m.connecting = true
	m.connectingTo = c.Name
	m.setStatus("Connecting to "+c.Name+" ...", false)
	opts := db.Options{LibDir: m.cfg.OracleLibDir(), AutoCommit: m.cfg.Query.AutoCommit, DBMSOutput: m.cfg.Query.DBMSOutput}
	id := m.id
	return tea.Batch(tick(), func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		conn, err := db.Open(ctx, c, opts)
		return connectedMsg{tab: id, conn: conn, err: err, name: c.Name}
	})
}

func (m *Model) execute(stmts []string) tea.Cmd {
	if m.running {
		m.setStatus("A statement is already running (Ctrl-C cancels)", true)
		return nil
	}
	if len(stmts) == 0 {
		m.setStatus("Nothing to execute", true)
		return nil
	}
	if len(stmts) == 1 && isAICommand(stmts[0]) { // AI gpu|cpu|claude|off: no database needed
		return m.runAICommand(stmts[0])
	}
	return m.runScript(stmts, nil)
}

// runScript expands SQL*Plus commands and substitution variables (asking for
// missing values first), then runs the resulting steps.
func (m *Model) runScript(stmts []string, answers map[string]string) tea.Cmd {
	cwd, _ := os.Getwd()
	steps, env, missing, err := script.Expand(stmts, m.env, cwd, answers)
	if err != nil {
		m.setStatus(err.Error(), true)
		return nil
	}
	if len(missing) > 0 {
		m.askVariables(stmts, answers, missing)
		return nil
	}
	m.env = env
	needsDB := false
	for _, st := range steps {
		needsDB = needsDB || st.Kind == script.SQL
	}
	if needsDB && m.conn == nil {
		m.setStatus("Not connected: choose a connection in the connections panel (F2 shows it)", true)
		return nil
	}
	return m.runSteps(steps)
}

// askVariables asks for the values of substitution variables one by one,
// then runs the statements again with the answers.
func (m *Model) askVariables(stmts []string, answers map[string]string, missing []script.Var) {
	ans := map[string]string{}
	for k, v := range answers {
		ans[k] = v
	}
	v := missing[0]
	label := v.Prompt
	if label == "" {
		label = "Enter value for " + strings.ToLower(v.Name) + ":"
	}
	m.ask(label, "", false, func(val string) tea.Cmd {
		ans[v.Name] = val
		if len(missing) > 1 {
			m.askVariables(stmts, ans, missing[1:])
			return nil
		}
		return m.runScript(stmts, ans)
	})
}

// runSteps runs expanded steps in the background.
func (m *Model) runSteps(steps []script.Step) tea.Cmd {
	ctx, cancel := context.WithCancel(context.Background())
	if t := m.cfg.Query.TimeoutSeconds; t > 0 {
		ctx, cancel = context.WithTimeout(context.Background(), time.Duration(t)*time.Second)
	}
	m.cancel = cancel
	m.running = true
	m.runStart = time.Now()
	m.setStatus("Running...", false)
	if m.spool == nil {
		m.spool = &spooler{}
	}
	conn, hist, maxRows, id, spool := m.conn, m.hist, m.cfg.Query.MaxRows, m.id, m.spool
	importEnc, importOpt := m.cfg.Import.Encoding, m.importOptions()
	aiNow := m.aiUse
	var sqlTexts []string
	for _, st := range steps {
		if st.Kind == script.SQL {
			sqlTexts = append(sqlTexts, st.Text)
		}
	}
	many := len(steps) > 1
	return tea.Batch(tick(), func() tea.Msg {
		defer cancel()
		out := execDoneMsg{tab: id, ddl: changesSchema(sqlTexts), skills: usesSkills(sqlTexts)}
		start := time.Now()
		label := func(i int, msg string) string {
			if many {
				return fmt.Sprintf("[%d] %s", i+1, msg)
			}
			return msg
		}
		for i, st := range steps {
			switch st.Kind {
			case script.Output:
				out.output = append(out.output, st.Text)
				spool.write(st.Text)
				continue
			case script.Info:
				out.messages = append(out.messages, label(i, st.Text))
				spool.write(st.Text)
				continue
			case script.Table:
				res := &db.Result{IsQuery: true, Columns: st.Columns, Rows: st.Rows,
					Message: fmt.Sprintf("%d variable(s) defined.", len(st.Rows))}
				out.messages = append(out.messages, label(i, res.Message))
				out.last = res
				spool.result(res)
				continue
			case script.Spool:
				msg, err := spool.command(st.Text)
				if err != nil {
					out.err = fmt.Errorf("SPOOL: %w", err)
					out.elapsed = time.Since(start)
					return out
				}
				out.messages = append(out.messages, label(i, msg))
				continue
			}
			s := st.Text
			spool.statement(s)
			t0 := time.Now()
			if isAICommand(s) { // AI gpu|cpu|claude|off: switch the profile (applied when the run ends)
				use, err := aiCommand(s)
				switch {
				case err != nil:
					out.err = err
				case use == "":
					now := aiNow
					if now == "" {
						now = "off"
					}
					out.messages = append(out.messages, label(i, "AI profile: "+now+" (AI gpu|cpu|claude|off switches)"))
				case use == "status", use == "skills":
					out.aiUse = use // the page / the tab opens when the run ends
				default:
					out.aiUse = use
					out.messages = append(out.messages, label(i, "AI profile: "+use))
				}
				if out.err != nil {
					break
				}
				continue
			}
			if isImport(s) { // IMPORT 'file' INTO table: load the file (no preview)
				msg, created, err := runImportCommand(ctx, conn, s, importEnc, importOpt)
				out.ddl = out.ddl || created
				if hist != nil {
					e := history.Entry{Connection: conn.Name, SQL: db.Normalize(s), ExecutedAt: t0, DurationMS: time.Since(t0).Milliseconds()}
					if err != nil {
						e.Error = db.CleanError(err)
					}
					_ = hist.Add(e)
				}
				if msg != "" {
					out.messages = append(out.messages, label(i, msg))
					spool.write(msg)
				}
				if err != nil {
					if many {
						err = fmt.Errorf("statement %d: %w", i+1, err)
					}
					out.err = err
					break
				}
				continue
			}
			res, err := conn.Execute(ctx, s, maxRows)
			if res != nil {
				out.output = append(out.output, res.Output...)
				if len(res.Errors) > 0 {
					out.compile = append(out.compile, label(i, res.Message))
					for _, e := range res.Errors {
						out.compile = append(out.compile, "  "+e)
					}
					out.failStmt, out.failErr = s, res.Message+"\n"+strings.Join(res.Errors, "\n") // for Shift-F6
				}
			}
			e := history.Entry{Connection: conn.Name, SQL: db.Normalize(s), ExecutedAt: t0,
				DurationMS: time.Since(t0).Milliseconds()}
			if err != nil {
				e.Error = db.CleanError(err)
			} else if res.IsQuery {
				e.Rows = int64(len(res.Rows))
			} else {
				e.Rows = res.Affected
			}
			if hist != nil {
				_ = hist.Add(e)
			}
			if err != nil {
				out.failStmt, out.failErr = s, db.CleanError(err) // for Shift-F6
				spool.write(db.CleanError(err))
				spool.write("")
				if many {
					err = fmt.Errorf("statement %d: %w", i+1, err)
				}
				out.err = err
				break
			}
			spool.result(res)
			out.messages = append(out.messages, fmt.Sprintf("%s  (%s)", label(i, res.Message), res.Duration.Round(time.Millisecond)))
			if res.IsQuery || out.last == nil {
				out.last = res
			}
		}
		out.elapsed = time.Since(start)
		return out
	})
}

// explainQuery shows the plan that EXPLAIN PLAN just wrote.
const explainQuery = "SELECT * FROM TABLE(DBMS_XPLAN.DISPLAY('plan_table',null,'all'))"

// explain runs EXPLAIN PLAN FOR the statement F5 would run (or the one
// statement of the marked block) and shows its plan from DBMS_XPLAN.
func (m *Model) explain() tea.Cmd {
	if m.running {
		m.setStatus("A statement is already running (Ctrl-C cancels)", true)
		return nil
	}
	if !m.ed.HasBlock() {
		if _, _, ok := db.RunCursor(m.ed.Text(), m.ed.CursorRow(), m.ed.CursorCol()); !ok {
			m.setStatus("The cursor is in a comment: nothing to explain", true)
			return nil
		}
	}
	stmts := m.currentStatements()
	switch {
	case len(stmts) == 0:
		m.setStatus("Nothing to explain", true)
		return nil
	case len(stmts) > 1:
		m.setStatus(fmt.Sprintf("The block holds %d statements: explain plan works on one", len(stmts)), true)
		return nil
	}
	st := db.Normalize(stmts[0])
	if kw := db.FirstKeyword(st); db.IsLineCommand(st) || kw == "BEGIN" || kw == "DECLARE" {
		m.setStatus("Explain plan works on SQL statements (SELECT, INSERT, UPDATE, DELETE, MERGE ...)", true)
		return nil
	}
	cmd := m.execute([]string{"explain plan for " + st, explainQuery})
	m.explaining = cmd != nil
	return cmd
}

// currentStatements returns what F5 executes: the statements of the marked
// block, or else the single statement under the cursor.
func (m *Model) currentStatements() []string {
	if m.ed.HasBlock() {
		return db.SplitStatements(m.ed.BlockText())
	}
	text := m.ed.Text()
	row, col, _ := db.RunCursor(text, m.ed.CursorRow(), m.ed.CursorCol()) // a trailing "--" comment: the code before it
	st, ok := db.StatementAtCursor(text, row, col)
	if !ok {
		return nil
	}
	return []string{st.Text}
}

const fetchAllBatch = 5000

// fetch reads the next batch of rows of the current result in the background.
// With all set it keeps going until every row is fetched (Ctrl-C stops).
func (m *Model) fetch(all bool) tea.Cmd {
	r := m.res.res
	if m.conn == nil || m.running || r == nil || !r.More {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.running, m.fetching, m.fetchAll = true, true, all
	if !all {
		m.runStart = time.Now()
	}
	n := m.cfg.Query.MaxRows
	if all {
		n = fetchAllBatch
	}
	conn, id := m.conn, m.id
	return tea.Batch(tick(), func() tea.Msg {
		defer cancel()
		rows, done, err := conn.FetchMore(ctx, n)
		return fetchMsg{tab: id, rows: rows, done: done, err: err}
	})
}

func (m *Model) rowsStatus() string {
	r := m.res.res
	s := db.RowsMessage(len(r.Rows), r.More)
	if r.More {
		s += " Scroll down for more, End fetches all."
	}
	return s
}

// ---- prompts ----

func (m *Model) ask(label, initial string, mask bool, onSubmit func(string) tea.Cmd) {
	back := modeNormal
	if m.mode == modeRecord || m.mode == modeText || m.mode == modeImport { // a question from the record view / text panel / import preview returns to it
		back = m.mode
	}
	if m.mode == modePrompt {
		back = m.prompt.back // a follow-up question returns where the first one would
	}
	m.mode = modePrompt
	m.prompt = prompt{back: back, label: label, input: []rune(initial), cur: len([]rune(initial)), mask: mask, onSubmit: onSubmit}
}

// askFile is ask for a file name: Tab completes it.
func (m *Model) askFile(label, initial string, onSubmit func(string) tea.Cmd) {
	m.ask(label, initial, false, onSubmit)
	m.prompt.files = true
}

func (m *Model) updatePrompt(key, text string) tea.Cmd {
	p := &m.prompt
	if key == "tab" && p.files {
		m.completeFileName()
		return nil
	}
	p.cycle = nil // any other key ends Tab cycling
	before := string(p.input)
	defer func() {
		if p.onChange != nil && m.mode == modePrompt && string(p.input) != before {
			p.onChange(string(p.input))
		}
	}()
	switch key {
	case "esc", "ctrl+c", "ctrl+g":
		m.mode = p.back
		m.setStatus("Cancelled", false)
		if p.onCancel != nil {
			p.onCancel()
		}
	case "enter":
		m.mode = p.back
		if p.onSubmit != nil {
			return p.onSubmit(string(p.input))
		}
	case "left", "ctrl+b":
		p.cur = max(p.cur-1, 0)
	case "right", "ctrl+f":
		p.cur = min(p.cur+1, len(p.input))
	case "home", "ctrl+a":
		p.cur = 0
	case "end", "ctrl+e":
		p.cur = len(p.input)
	case "backspace", "ctrl+h":
		if p.cur > 0 {
			p.input = append(p.input[:p.cur-1], p.input[p.cur:]...)
			p.cur--
		}
	case "delete", "ctrl+d":
		if p.cur < len(p.input) {
			p.input = append(p.input[:p.cur], p.input[p.cur+1:]...)
		}
	case "ctrl+y":
		p.input, p.cur = nil, 0
	case "space":
		text = " "
		fallthrough
	default:
		if text != "" && !strings.HasPrefix(key, "ctrl+") && !strings.HasPrefix(key, "alt+") {
			r := []rune(text)
			p.input = append(p.input[:p.cur], append(r, p.input[p.cur:]...)...)
			p.cur += len(r)
		}
	}
	return nil
}

// addConnectionWizard asks for the fields of a new connection and saves config.
func (m *Model) addConnectionWizard() {
	var c config.Connection
	yn := func(label string, set func(bool), next func() tea.Cmd) {
		m.ask(label, "no", false, func(v string) tea.Cmd {
			b, ok := parseYesNo(v, false)
			if !ok {
				m.setStatus(fmt.Sprintf("%q is not yes or no; connection not added", v), true)
				return nil
			}
			set(b)
			return next()
		})
	}
	// the last questions: read-only, SYSDBA, then save
	askFlags := func() tea.Cmd {
		yn("Read-only? (yes/no):", func(b bool) { c.ReadOnly = b }, func() tea.Cmd {
			yn("Connect as SYSDBA? (yes/no):", func(b bool) { c.SysDBA = b }, func() tea.Cmd { return m.saveNewConnection(c) })
			return nil
		})
		return nil
	}
	m.ask("Connection name:", "", false, func(v string) tea.Cmd {
		c.Name = strings.TrimSpace(v)
		if c.Name == "" {
			m.setStatus("Name is required", true)
			return nil
		}
		for _, o := range m.cfg.Connections {
			if strings.EqualFold(o.Name, c.Name) {
				m.setStatus(fmt.Sprintf("A connection named %q already exists; connection not added", o.Name), true)
				return nil
			}
		}
		m.ask("User:", "", false, func(v string) tea.Cmd {
			c.User = strings.TrimSpace(v)
			m.ask("Connect string (host:port/service or TNS alias):", "", false, func(v string) tea.Cmd {
				c.ConnectString = strings.TrimSpace(v)
				m.ask("Password (empty = take it from an env var):", "", true, func(v string) tea.Cmd {
					if v != "" {
						c.Password = v
						return askFlags()
					}
					m.ask("Password env var:", "SQLCLI_PASSWORD", false, func(v string) tea.Cmd {
						c.PasswordEnv = strings.TrimSpace(v)
						return askFlags()
					})
					return nil
				})
				return nil
			})
			return nil
		})
		return nil
	})
}

func (m *Model) saveNewConnection(c config.Connection) tea.Cmd {
	m.cfg.Connections = append(m.cfg.Connections, c)
	if err := m.cfg.Save(); err != nil {
		m.setStatus("Saving config: "+err.Error(), true)
		return nil
	}
	m.connSel = len(m.cfg.Connections) - 1
	m.setStatus(fmt.Sprintf("Connection %q saved to %s", c.Name, m.cfg.Path()), false)
	return nil
}

// ---- update ----

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.layout()
		m.layoutText()
		return m, nil

	case tickMsg:
		if m.anyRunning() {
			return m, tick()
		}
		return m, nil

	case connectedMsg:
		if m.findTab(msg.tab) == nil { // tab was closed meanwhile
			if msg.conn != nil {
				_ = msg.conn.Close()
			}
			return m, nil
		}
		return m, m.onTab(msg.tab, func() tea.Cmd {
			m.connecting = false
			if msg.err != nil {
				e := db.CleanError(msg.err)
				m.setStatus("Connect "+msg.name+": "+firstLine(e), true)
				m.res.set(nil, nil, nil, e)
				return nil
			}
			if m.conn != nil {
				_ = m.conn.Close()
			}
			m.conn = msg.conn
			m.setStatus("Connected to "+msg.name, false)
			if m.connectNote != "" {
				m.setStatus(m.connectNote, false)
				m.connectNote = ""
			}
			if !m.inBg {
				m.focusEditor()
			}
			load := tea.Batch(m.loadObjects(false), m.loadTree(false))
			if m.runOnConnect { // a tab opened from the object tree: run its query
				m.runOnConnect = false
				if !m.inBg {
					m.focus = focusResults
				}
				return tea.Batch(load, m.execute(db.SplitStatements(m.ed.Text())))
			}
			return load
		})

	case execDoneMsg:
		return m, m.onTab(msg.tab, func() tea.Cmd { return m.execDone(msg) })

	case fetchMsg:
		return m, m.onTab(msg.tab, func() tea.Cmd { return m.fetchDone(msg) })

	case treeObjectsMsg:
		return m, m.treeObjectsLoaded(msg)

	case treeChildrenMsg:
		m.treeChildrenLoaded(msg)
		return m, nil

	case ddlMsg:
		return m, m.ddlLoaded(msg)

	case aiTickMsg:
		return m, m.aiTick(msg)

	case aiSuggestMsg:
		m.aiSuggested(msg)
		return m, nil

	case aiGenMsg:
		return m, m.onTab(msg.tab, func() tea.Cmd { m.aiGenerated(msg); return nil })

	case aiFixMsg:
		return m, m.onTab(msg.tab, func() tea.Cmd { m.aiFixed(msg); return nil })

	case aiSkillsMsg: // opens a new tab: from the tab that asked, which stays behind it
		if t := m.findTab(msg.tab); t != nil {
			m.tab = t
			return m, m.aiSkillsRead(msg)
		}
		return m, nil

	case aiStatusTickMsg:
		return m, m.aiStatusTicked()

	case aiWarmMsg:
		m.aiWarmed(msg)
		return m, nil

	case importPlanMsg:
		return m, m.onTab(msg.tab, func() tea.Cmd { m.importPlanned(msg); return nil })

	case importDoneMsg:
		return m, m.onTab(msg.tab, func() tea.Cmd { return m.importFinished(msg) })

	case sourceSearchMsg:
		return m, m.onTab(msg.tab, func() tea.Cmd { m.sourceSearchDone(msg); return nil })

	case editColsMsg:
		if t := m.findTab(msg.tab); t != nil {
			m.tab = t // the new tab opens from the tab whose tree asked
			return m, m.editColsLoaded(msg)
		}
		return m, nil

	case editReadyMsg:
		return m, m.onTab(msg.tab, func() tea.Cmd { return m.askCellValue(msg) })

	case cellUpdatedMsg:
		return m, m.onTab(msg.tab, func() tea.Cmd { m.cellUpdated(msg); return nil })

	case insertReadyMsg:
		return m, m.onTab(msg.tab, func() tea.Cmd { return m.askInsertValues(msg, 0, nil) })

	case rowInsertedMsg:
		return m, m.onTab(msg.tab, func() tea.Cmd { m.rowInserted(msg); return nil })

	case rowDeletedMsg:
		return m, m.onTab(msg.tab, func() tea.Cmd { m.rowDeleted(msg); return nil })

	case objectsMsg:
		if cat := m.catalogs[msg.conn]; cat != nil {
			cat.loading = false
			if msg.err == nil {
				cat.setObjects(msg.objs)
			}
		}
		return m, nil

	case membersMsg:
		if cat := m.catalogs[msg.conn]; cat != nil {
			delete(cat.memLoading, msg.ref)
			items := []complete.Item{}
			for _, mb := range msg.members {
				kind := complete.KindProcedure
				if mb.IsFunction {
					kind = complete.KindFunction
				}
				items = append(items, complete.Item{Text: mb.Name, Kind: kind})
			}
			if msg.err == nil {
				cat.members[msg.ref] = items
			}
		}
		if m.conn != nil && m.conn.Name == msg.conn && m.focus == focusEditor && m.mode == modeNormal {
			return m, m.completeNow(false)
		}
		return m, nil

	case columnsMsg:
		if cat := m.catalogs[msg.conn]; cat != nil {
			delete(cat.colLoading, msg.ref)
			if msg.err == nil {
				cat.cols[msg.ref] = msg.cols
			}
		}
		// refresh an open list (or one waiting for these columns after a '.')
		if m.conn != nil && m.conn.Name == msg.conn && m.focus == focusEditor && m.mode == modeNormal {
			return m, m.completeNow(false)
		}
		return m, nil

	case exportDoneMsg:
		return m, m.onTab(msg.tab, func() tea.Cmd {
			m.running, m.exporting = false, false
			if msg.err != nil {
				m.setStatus("Export failed: "+msg.err.Error(), true)
			} else {
				m.setStatus(fmt.Sprintf("Exported %d row(s) to %s", msg.rows, msg.path), false)
			}
			return nil
		})

	case tea.MouseWheelMsg:
		return m, m.wheel(msg)

	case tea.MouseClickMsg:
		return m, m.click(msg)

	case tea.MouseMotionMsg:
		return m, m.dragTo(msg.X, msg.Y)

	case tea.MouseReleaseMsg:
		return m, m.dragEnd()

	case tea.PasteMsg:
		content, removed := cleanInput(msg.Content)
		if removed > 0 {
			m.setStatus(cleanNote(removed), false)
		}
		msg.Content = content
		switch m.mode {
		case modePrompt:
			r := []rune(strings.ReplaceAll(msg.Content, "\n", " "))
			m.prompt.input = append(m.prompt.input[:m.prompt.cur], append(r, m.prompt.input[m.prompt.cur:]...)...)
			m.prompt.cur += len(r)
		case modeNormal:
			if m.focus == focusEditor {
				m.ed.SetGhost("")
				before := m.ed.Text()
				m.ed.InsertText(msg.Content)
				if m.aiOn() {
					return m, m.aiAfterKey(before)
				}
			}
		case modeText:
			m.text.ed.InsertText(msg.Content)
		}
		return m, nil

	case tea.KeyPressMsg:
		return m, m.handleKey(msg)
	}
	return m, nil
}

func (m *Model) execDone(msg execDoneMsg) (cmd tea.Cmd) {
	m.running = false
	m.cancel = nil
	m.recordRun(msg)
	m.fixStmt, m.fixErr = msg.failStmt, msg.failErr // what Shift-F6 fixes ("" after a clean run)
	defer func() {
		if msg.failStmt != "" && m.aiProv != nil && m.status != "" {
			m.status += "   " + m.keyLabel("ai_fix") + ": fix with AI"
		}
	}()
	if msg.aiUse == "status" || msg.aiUse == "skills" { // AI status / AI skills in a script
		var aiCmd tea.Cmd
		if msg.aiUse == "skills" {
			aiCmd = m.openAISkills()
		} else {
			aiCmd = m.openAIStatus()
		}
		defer func() { cmd = tea.Batch(cmd, aiCmd) }()
	} else if msg.aiUse != "" { // the AI command switched the profile
		aiCmd := m.setAI(msg.aiUse)
		defer func() { cmd = tea.Batch(cmd, aiCmd) }()
	}
	if msg.skills && !msg.ddl && m.aiSchema != nil && m.conn != nil { // AI_SKILL rows changed: read them again
		m.aiSchema.Reset(m.conn.Name)
	}
	if msg.ddl && msg.err == nil { // new or changed objects: reload completion data
		if m.aiSchema != nil && m.conn != nil {
			m.aiSchema.Reset(m.conn.Name)
		}
		reload := tea.Batch(m.loadObjects(true), m.loadTree(true))
		defer func() { cmd = tea.Batch(cmd, reload) }()
	}
	errText := ""
	if msg.err != nil {
		errText = db.CleanError(msg.err)
		m.setStatus(firstLine(errText), true)
	} else {
		st := "Done"
		if n := len(msg.messages); n > 0 {
			st = withoutTime(msg.messages[n-1])
			if n > 1 {
				st = fmt.Sprintf("%d statements OK; last: %s", n, st)
			}
		}
		m.setStatus(st, false)
	}
	m.res.set(msg.last, msg.messages, msg.output, errText)
	m.res.compile = msg.compile
	if m.explaining { // show the plan as text: the grid would cut its long lines
		m.explaining = false
		if r := msg.last; msg.err == nil && r != nil && r.IsQuery && len(r.Columns) == 1 {
			for _, row := range r.Rows {
				if row[0] != db.Null {
					m.res.plan = append(m.res.plan, row[0])
				} else {
					m.res.plan = append(m.res.plan, "")
				}
			}
			m.res.textMode = true
		}
	}
	m.res.textMode = m.res.textMode || len(msg.compile) > 0
	if len(msg.compile) > 0 && msg.err == nil {
		m.setStatus(msg.compile[0], true)
	}
	if n := len(msg.output); n > 0 {
		hint := ""
		if m.res.canToggle() {
			hint = ", o in results shows it"
		}
		m.setStatus(fmt.Sprintf("%s  (%d line(s) of output%s)", m.status, n, hint), m.statusErr)
	}
	if msg.err == nil && msg.last != nil && msg.last.More {
		if len(msg.messages) == 1 {
			m.setStatus(m.rowsStatus(), false)
		}
		if m.cfg.Query.FetchAll {
			m.runStart = time.Now()
			return m.fetch(true)
		}
	}
	return nil
}

func (m *Model) fetchDone(msg fetchMsg) tea.Cmd {
	m.running, m.cancel = false, nil
	r := m.res.res
	if r == nil {
		m.fetching = false
		return nil
	}
	m.res.appendRows(msg.rows)
	r.More = !msg.done
	r.Message = db.RowsMessage(len(r.Rows), r.More)
	if m.hasPending {
		if msg.err == nil && r.More && m.pendingRow >= len(r.Rows) {
			return m.fetch(false) // still short of the target row
		}
		m.res.row, m.hasPending = m.pendingRow, false
		m.res.clampRow()
	}
	if msg.err == nil && m.fetchAll && r.More {
		return m.fetch(true) // next batch
	}
	m.fetching, m.fetchAll = false, false
	if after := m.afterFetch; after != nil {
		m.afterFetch = nil
		if msg.err == nil && !r.More {
			return after()
		}
		m.jumpEnd = false
		m.setStatus(fmt.Sprintf("Export cancelled: only %d row(s) were fetched.", len(r.Rows)), true)
		if msg.err != nil && !errors.Is(msg.err, context.Canceled) {
			m.setStatus("Export cancelled: "+db.CleanError(msg.err), true)
		}
		return nil
	}
	switch {
	case errors.Is(msg.err, context.Canceled) || errors.Is(msg.err, context.DeadlineExceeded):
		m.setStatus(fmt.Sprintf("Fetch stopped at %d row(s); the remaining rows were discarded.", len(r.Rows)), false)
	case msg.err != nil:
		m.setStatus(db.CleanError(msg.err), true)
	default:
		m.setStatus(m.rowsStatus(), false)
	}
	if m.jumpEnd {
		m.jumpEnd = false
		m.res.handleKey("end")
	}
	return nil
}

// isModifierOnly reports a key press of a modifier or lock key by itself.
// On Windows, Bubble Tea reports these (and repeats them while the key is
// held): taken as keys they used up the ^K prefix (^K F didn't search) and
// ended Shift-arrow selections.
func isModifierOnly(msg tea.KeyPressMsg) bool {
	for _, c := range []rune{msg.Code, msg.BaseCode} {
		switch c {
		case tea.KeyLeftCtrl, tea.KeyRightCtrl, tea.KeyLeftShift, tea.KeyRightShift,
			tea.KeyLeftAlt, tea.KeyRightAlt, tea.KeyLeftSuper, tea.KeyRightSuper,
			tea.KeyLeftHyper, tea.KeyRightHyper, tea.KeyLeftMeta, tea.KeyRightMeta,
			tea.KeyIsoLevel3Shift, tea.KeyIsoLevel5Shift, tea.KeyCapsLock, tea.KeyNumLock, tea.KeyScrollLock:
			return true
		}
	}
	return false
}

// debugKeys shows the name of every key received in the status line
// (SQLCLI_DEBUG_KEYS=1), to see what the terminal sends.
var debugKeys = os.Getenv("SQLCLI_DEBUG_KEYS") != ""

func (m *Model) handleKey(msg tea.KeyPressMsg) (cmd tea.Cmd) {
	if isModifierOnly(msg) { // Windows reports Ctrl, Shift, Alt ... pressed alone
		return nil
	}
	key, text := msg.String(), msg.Text
	if text != "" { // a paste can also arrive as typed keys (Windows Terminal)
		clean, removed := cleanInput(text)
		if removed > 0 {
			m.setStatus(cleanNote(removed), false)
			if clean == "" {
				return nil // only invisible characters: nothing to type
			}
			text = clean
		}
	}
	if debugKeys {
		defer func() { m.status = fmt.Sprintf("key: %q  %s", key, m.status) }()
	}

	switch m.mode {
	case modePrompt:
		return m.updatePrompt(key, text)
	case modeText:
		return m.updateText(key, text)
	case modeReplace:
		return m.updateReplace(key)
	case modeImport:
		return m.updateImport(key)
	case modeAIFix:
		return m.updateAIFix(key)
	case modeAIGen:
		return m.updateAIGen(key)
	case modeAIStatus:
		return m.updateAIStatus(key)
	case modeHelp:
		if !m.scrollHelp(key) {
			m.mode = modeNormal
		}
		return nil
	case modeRecord:
		return m.updateRecord(key)
	case modeConnView:
		m.mode = modeNormal
		return nil
	case modeSessions:
		return m.updateSessions(key)
	case modeHistory:
		return m.updateHistory(key, text)
	}

	// ^K commands outside the editor (the editor handles its own)
	if m.kPrefix {
		m.kPrefix = false
		return m.ctrlKCommand(key)
	}
	if key == "ctrl+k" && m.focus != focusEditor {
		m.kPrefix = true
		return nil
	}

	// global keys; [keys] in the config can move them to other keys
	orig := key
	key = m.globalKey(key)
	switch key {
	case "ctrl+c":
		if m.running && m.cancel != nil {
			m.cancel()
			m.setStatus("Cancelling...", false)
			return nil
		}
		if m.ed.PrefixPending() {
			m.ed.HandleKey("esc", "")
			return nil
		}
		return m.quit()
	case "ctrl+pgdown":
		m.switchTab(m.tabIndex(m.tab) + 1)
		return nil
	case "ctrl+pgup":
		m.switchTab(m.tabIndex(m.tab) - 1)
		return nil
	case "alt+1", "alt+2", "alt+3", "alt+4", "alt+5", "alt+6", "alt+7", "alt+8", "alt+9":
		if i := int(key[4] - '1'); i < len(m.tabs) {
			m.switchTab(i)
		}
		return nil
	case "f1":
		m.mode, m.helpTop = modeHelp, 0
		return nil
	case "f2": // show (and focus) or hide the connections panel
		m.showConns = !m.showConns
		if m.showConns {
			m.focus = focusConns
		} else if m.focus == focusConns || m.focus == focusTree {
			m.focusMain()
		}
		m.layout()
		return nil
	case "f3":
		m.toggleResults()
		return nil
	case "f4":
		m.toggleSQL()
		return nil
	case "f12": // the object tree
		m.jumpTo(focusTree)
		return nil
	case "ctrl+left", "ctrl+right", "ctrl+up", "ctrl+down":
		m.jumpDirection(strings.TrimPrefix(key, "ctrl+"))
		return nil
	case "shift+tab":
		m.cyclePanel(-1)
		return nil
	case "f5", "ctrl+enter", "alt+enter":
		if !m.ed.HasBlock() {
			if _, _, ok := db.RunCursor(m.ed.Text(), m.ed.CursorRow(), m.ed.CursorCol()); !ok {
				m.setStatus("The cursor is in a comment: nothing to run", true)
				return nil
			}
		}
		return m.execute(m.currentStatements())
	case "shift+f5": // explain plan of the statement at the cursor
		return m.explain()
	case "shift+f6": // the AI fixes the statement that failed last
		return m.aiFix()
	case "shift+f7": // the AI writes SQL for the comment at the cursor (or a request)
		return m.aiGenerate()
	case "shift+f8": // the AI status page: running requests (stop them), recent ones
		return m.openAIStatus()
	case "f7":
		return m.execute(db.SplitStatements(m.ed.Text()))
	case "f6":
		m.openHistory()
		return nil
	case "f10": // session window (load / save / delete); also ^K E
		m.openSessions()
		return nil
	case "ctrl+s": // save the open tabs as a session
		if m.hist == nil {
			m.setStatus("Sessions are not available (no history database)", true)
			return nil
		}
		if m.sessionName != "" { // a session is loaded: save it again, no questions
			if err := m.saveSession(m.sessionName); err != nil {
				m.setStatus("Saving session: "+err.Error(), true)
			} else {
				m.setStatus(fmt.Sprintf("Session %q saved: %d tab(s)", m.sessionName, len(m.tabs)), false)
			}
			return nil
		}
		m.askSaveSession(modeNormal)
		return nil
	case "f8", "f9": // F8 rollback, F9 commit
		if m.conn == nil || m.running {
			return nil
		}
		commit := key == "f9"
		var err error
		if commit {
			err = m.conn.Commit()
		} else {
			err = m.conn.Rollback()
			if m.aiSchema != nil { // uncommitted AI_SKILL rows are gone: read the skills again
				m.aiSchema.Reset(m.conn.Name)
			}
		}
		if r := m.res.res; r != nil && r.More { // commit/rollback closed the cursor
			r.More = false
			r.Message = db.RowsMessage(len(r.Rows), false)
		}
		reverted := 0
		if err == nil && commit {
			m.res.edits = nil // the changed values are now committed
		} else if err == nil {
			reverted = m.res.revertEdits() // the grid shows the old values again
		}
		if err != nil {
			m.setStatus(err.Error(), true)
		} else if commit {
			m.setStatus("Commit complete", false)
		} else if reverted > 0 {
			m.setStatus(fmt.Sprintf("Rollback complete: %d change(s) undone in the grid too", reverted), false)
		} else {
			m.setStatus("Rollback complete", false)
		}
		return nil
	}

	key = orig // the panels get the key as pressed
	switch m.focus {
	case focusConns:
		return m.updateConns(key)
	case focusTree:
		return m.updateTree(key)
	case focusResults:
		m.res.rangeOn = false  // a key ends a mouse selection
		if m.res.blockSticky { // selection mode (v / Space): plain cursor keys extend it
			switch key {
			case "up", "down", "left", "right", "pgup", "pgdown", "home", "end":
				key = "shift+" + key
			}
		}
		if m.res.extendBlock(key) { // Shift + cursor keys select rows or a block of cells
			return nil
		}
		if key == "v" || key == "space" { // selection mode, for terminals that keep Shift-arrows
			m.res.toggleSelectMode()
			return nil
		}
		if m.res.blockOn && key == "esc" { // Esc clears the selection first
			m.res.clearBlock()
			return nil
		}
		if key != "c" && key != "C" {
			m.res.clearBlock() // any other key ends the selection
		}
		switch key {
		case "esc":
			m.focusEditor()
		case "tab":
			m.cyclePanel(1)
		case "enter":
			return m.activateRow()
		case "ctrl+d": // a definition-search match: the object's source
			if m.res.source {
				return m.openSourceMatch()
			}
		case "o":
			m.res.toggleText()
		case "u":
			return m.startCellEdit()
		case "i":
			return m.startInsert()
		case "d":
			return m.startDelete()
		case "e":
			return m.askExport()
		case "c": // copy the cell under the cell cursor
			return m.copyCell()
		case "C": // copy the row, one "COLUMN: value" line per column
			return m.copyRow()
		case "end", "ctrl+e", "G":
			m.res.handleKey("end")
			if !m.res.showText() && m.res.res.More {
				m.jumpEnd = true
				m.runStart = time.Now()
				return m.fetch(true)
			}
		default:
			m.res.handleKey(key)
			if m.res.nearEnd() {
				return m.fetch(false)
			}
		}
		return nil
	}

	// editor: an AI suggestion takes Tab (accept) and Esc (drop)
	if m.ed.Ghost() != "" && !m.ed.PrefixPending() && !m.ed.PopupOpen() {
		switch key {
		case "tab":
			m.ed.AcceptGhost()
			m.aiSeq++
			return nil
		case "esc":
			m.ed.SetGhost("")
			m.aiSeq++
			return nil
		}
		m.ed.SetGhost("")
	}
	if m.aiOn() { // a changed text asks for a new suggestion after the typing pause
		before := m.ed.Text()
		defer func() {
			if c := m.aiAfterKey(before); c != nil {
				cmd = tea.Batch(cmd, c)
			}
		}()
	}

	// editor: the completion list takes its keys first
	if m.completionOn() && !m.ed.PrefixPending() {
		if m.ed.PopupOpen() {
			switch key {
			case "up", "ctrl+p":
				m.ed.PopupMove(-1)
				return nil
			case "down", "ctrl+n":
				m.ed.PopupMove(1)
				return nil
			case "pgup":
				m.ed.PopupMove(-8)
				return nil
			case "pgdown":
				m.ed.PopupMove(8)
				return nil
			case "tab":
				m.acceptCompletion()
				return nil
			case "enter":
				if m.acceptCompletion() {
					return nil
				}
			case "esc":
				m.ed.ClosePopup()
				return nil
			}
		}
		if key == "ctrl+space" || key == "ctrl+@" {
			return m.completeNow(true)
		}
	}
	if key == "esc" && !m.ed.PrefixPending() {
		return nil
	}
	action := m.ed.HandleKey(key, text)
	if action != editor.ActionNone {
		m.ed.ClosePopup()
	}
	switch action {
	case editor.ActionExit:
		return m.quit()
	case editor.ActionNewWindow:
		return m.openTab()
	case editor.ActionNextWindow:
		m.switchTab(m.tabIndex(m.tab) + 1)
	case editor.ActionPrevWindow:
		m.switchTab(m.tabIndex(m.tab) - 1)
	case editor.ActionCloseWindow:
		return m.closeTab()
	case editor.ActionSessions:
		m.openSessions()
	case editor.ActionLoadFile:
		m.askLoadSQL()
	case editor.ActionCopyOtherBlock:
		m.blockFromOtherTab(false)
	case editor.ActionMoveOtherBlock:
		m.blockFromOtherTab(true)
	case editor.ActionHelp:
		m.mode = modeHelp
	case editor.ActionFindPrompt:
		m.askFind(false)
	case editor.ActionReplacePrompt:
		m.askFind(true)
	case editor.ActionGotoPrompt:
		m.ask("Go to line:", "", false, func(v string) tea.Cmd {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil {
				m.setStatus("Not a number", true)
				return nil
			}
			m.ed.GotoLine(n)
			return nil
		})
	case editor.ActionSavePrompt:
		m.askSaveSQL()
	case editor.ActionWriteBlock:
		m.askFile("Write block to file:", "", func(v string) tea.Cmd {
			m.writeFile(v, m.ed.BlockText())
			return nil
		})
	case editor.ActionInsertFile:
		m.askFile("Insert file:", "", func(v string) tea.Cmd {
			b, err := os.ReadFile(expandHome(strings.TrimSpace(v)))
			if err != nil {
				m.setStatus(err.Error(), true)
				return nil
			}
			m.ed.InsertText(string(b))
			return nil
		})
	}
	if m.ed.Status != "" {
		m.setStatus(m.ed.Status, strings.HasPrefix(m.ed.Status, "No") || strings.HasPrefix(m.ed.Status, "Unknown"))
	}
	if m.completionOn() && m.mode == modeNormal && m.focus == focusEditor {
		// typing a word (or '.') opens or refines the list; other keys close it
		typed := text != "" && !strings.HasPrefix(key, "ctrl+") && !strings.HasPrefix(key, "alt+")
		if m.ed.PopupOpen() || typed && (isIdentRune(text) || text == ".") {
			return m.completeNow(false)
		}
		m.ed.ClosePopup()
	}
	return nil
}

func (m *Model) writeFile(name, content string) {
	name = expandHome(strings.TrimSpace(name))
	if name == "" {
		return
	}
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		m.setStatus(err.Error(), true)
		return
	}
	m.setStatus("Wrote "+name, false)
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") || filepath.Separator == '\\' && strings.HasPrefix(p, `~\`) {
		if h, err := os.UserHomeDir(); err == nil {
			return h + p[1:]
		}
	}
	return p
}

func (m *Model) quit() tea.Cmd {
	var tx, running int
	for _, t := range m.tabs {
		if t.conn != nil && t.conn.InTransaction() {
			tx++
		}
		if t.running {
			running++
		}
	}
	if tx > 0 || running > 0 {
		var why []string
		if tx > 0 {
			why = append(why, fmt.Sprintf("%d open transaction(s) will be rolled back", tx))
		}
		if running > 0 {
			why = append(why, fmt.Sprintf("%d running statement(s) will be cancelled", running))
		}
		m.ask(strings.Join(why, ", ")+". Quit? (y/N)", "", false, func(v string) tea.Cmd {
			if strings.EqualFold(strings.TrimSpace(v), "y") {
				return m.finishQuit()
			}
			return nil
		})
		return nil
	}
	return m.finishQuit()
}

// finishQuit ends the program, first saving the current session when
// ui.save_session_on_exit is on.
func (m *Model) finishQuit() tea.Cmd {
	if m.cfg.UI.SaveSessionOnExit && m.sessionName != "" && m.hist != nil {
		if err := m.saveSession(m.sessionName); err != nil {
			m.exitMsg = fmt.Sprintf("warning: session %q not saved: %v", m.sessionName, err)
		} else {
			m.exitMsg = fmt.Sprintf("session %q saved", m.sessionName)
		}
	}
	m.quitting = true
	return tea.Quit
}

// ExitMessage is printed by main after the screen is closed (e.g. that the
// session was saved), or "".
func (m *Model) ExitMessage() string { return m.exitMsg }

func (m *Model) updateConns(key string) tea.Cmd {
	n := len(m.cfg.Connections)
	switch key {
	case "up", "ctrl+p", "k":
		m.connSel = max(m.connSel-1, 0)
	case "down", "ctrl+n", "j":
		m.connSel = min(m.connSel+1, max(n-1, 0))
	case "enter":
		return m.connect(m.connSel)
	case "a":
		m.addConnectionWizard()
	case "e":
		if n > 0 {
			m.editConnectionWizard(m.connSel)
		}
	case "v":
		if n > 0 {
			m.mode = modeConnView
		}
	case "d":
		if n == 0 {
			return nil
		}
		name := m.cfg.Connections[m.connSel].Name
		m.ask(fmt.Sprintf("Delete connection %q? (y/N)", name), "", false, func(v string) tea.Cmd {
			if !strings.EqualFold(strings.TrimSpace(v), "y") {
				return nil
			}
			m.cfg.Connections = append(m.cfg.Connections[:m.connSel], m.cfg.Connections[m.connSel+1:]...)
			m.connSel = min(m.connSel, max(len(m.cfg.Connections)-1, 0))
			if err := m.cfg.Save(); err != nil {
				m.setStatus(err.Error(), true)
			} else {
				m.setStatus("Deleted "+name, false)
			}
			return nil
		})
	case "tab": // on to the next panel (the object tree)
		m.cyclePanel(1)
	case "esc":
		m.focusEditor()
	}
	return nil
}

// ---- history browser ----

func (m *Model) openHistory() {
	if m.hist == nil {
		m.setStatus("History is not available", true)
		return
	}
	m.mode = modeHistory
	m.histFilter = nil
	m.histSel = 0
	m.reloadHistory()
}

func (m *Model) reloadHistory() {
	es, err := m.hist.Recent(m.cfg.History.MaxEntries, string(m.histFilter))
	if err != nil {
		m.setStatus(err.Error(), true)
	}
	m.histEntries = es
	m.histSel = min(m.histSel, max(len(es)-1, 0))
}

func (m *Model) updateHistory(key, text string) tea.Cmd {
	switch key {
	case "esc", "ctrl+c":
		m.mode = modeNormal
	case m.firstKey("history"): // the history key closes it again
		m.mode = modeNormal
	case "up", "ctrl+p":
		m.histSel = max(m.histSel-1, 0)
	case "down", "ctrl+n":
		m.histSel = min(m.histSel+1, max(len(m.histEntries)-1, 0))
	case "pgup", "ctrl+u":
		m.histSel = max(m.histSel-10, 0)
	case "pgdown", "ctrl+v":
		m.histSel = min(m.histSel+10, max(len(m.histEntries)-1, 0))
	case "enter", "ctrl+r", "tab":
		if len(m.histEntries) == 0 {
			return nil
		}
		s := m.histEntries[m.histSel].SQL
		m.mode = modeNormal
		m.focusEditor()
		m.ed.ClosePopup()
		switch key {
		case "ctrl+r": // replace the panel's text
			m.ed.SetText(s)
		case "tab": // insert at the cursor
			m.ed.InsertText(s)
		default: // add at the end, as a statement of its own
			m.ed.AppendStatement(s)
			m.setStatus("Added to the end of the SQL panel (F5 runs it)", false)
		}
		return nil
	case "delete":
		if len(m.histEntries) > 0 {
			_ = m.hist.Delete(m.histEntries[m.histSel].ID)
			m.reloadHistory()
		}
	case "backspace", "ctrl+h":
		if len(m.histFilter) > 0 {
			m.histFilter = m.histFilter[:len(m.histFilter)-1]
			m.reloadHistory()
		}
	case "ctrl+y":
		m.histFilter = nil
		m.reloadHistory()
	case "space":
		text = " "
		fallthrough
	default:
		if text != "" && !strings.HasPrefix(key, "ctrl+") && !strings.HasPrefix(key, "alt+") {
			m.histFilter = append(m.histFilter, []rune(text)...)
			m.histSel = 0
			m.reloadHistory()
		}
	}
	return nil
}

// ---- layout & view ----

func (m *Model) connWidth() int {
	if !m.showConns {
		return 0
	}
	return min(max(m.w/5, 18), 40) // wide screens: room for column types in the object tree
}

// sqlTitle is the SQL panel title: "SQL · <connection>".
func (m *Model) sqlTitle() string {
	t := "SQL · "
	if len(m.tabs) > 1 {
		t = fmt.Sprintf("SQL %d · ", m.tabIndex(m.tab)+1)
	}
	switch {
	case m.connecting:
		t += "connecting to " + m.connectingTo + "…"
	case m.conn == nil:
		t += "not connected"
	default:
		t += m.conn.Name
		if m.conn.ReadOnly {
			t += " (read-only)"
		}
	}
	if m.file != "" {
		t += " · " + filepath.Base(m.file)
	} else if m.ddlName != "" {
		t += " · DDL " + m.ddlName
	}
	if m.ed.PrefixPending() {
		t += "  ^K-"
	}
	return t
}

// tabBarH is the height of the tab bar: shown only with several tabs.
// tabBarH is the height of the top line: shown with several tabs or when a
// session is loaded (its name sits in the top-left corner).
func (m *Model) tabBarH() int {
	if len(m.tabs) > 1 || m.sessionName != "" {
		return 1
	}
	return 0
}

var sessionStyle = lipgloss.NewStyle().Background(lipgloss.Color("130")).Foreground(lipgloss.Color("255")).Bold(true)

// sessionLabel is the session name shown in the top-left corner, or "".
func (m *Model) sessionLabel() string {
	if m.sessionName == "" {
		return ""
	}
	return " " + m.sessionName + " "
}

// paneH is the height available to the panes.
func (m *Model) paneH() int { return m.h - 2 - m.tabBarH() } // status + key hints

// paneHeights returns the outer heights of the SQL and results panels;
// a hidden panel gets 0 and the other one the whole height.
func (m *Model) paneHeights() (sqlH, resH int) {
	avail := m.paneH()
	switch {
	case !m.showResults:
		return avail, 0
	case !m.showSQL:
		return 0, avail
	}
	sqlH = max(avail*45/100, 5)
	return sqlH, max(avail-sqlH, 4)
}

func (m *Model) layout() {
	rightW := m.w - m.connWidth()
	sqlH, resH := m.paneHeights()
	if sqlH == 0 { // hidden: keep a usable size for cursor logic
		sqlH = m.paneH()
	}
	if resH == 0 {
		resH = m.paneH()
	}
	for _, t := range m.tabs {
		t.ed.SetSize(rightW-2, max(sqlH-2, 1))
		t.res.w, t.res.h = rightW-2, max(resH-2, 1)
	}
}

// focusEditor focuses the SQL editor, showing the SQL panel if hidden.
func (m *Model) focusEditor() {
	m.focus = focusEditor
	if !m.showSQL {
		m.showSQL = true
		m.layout()
	}
}

// focusMain focuses the editor, or the results when the SQL panel is hidden.
func (m *Model) focusMain() {
	if m.showSQL {
		m.focus = focusEditor
	} else {
		m.focus = focusResults
	}
}

// toggleResults hides the results panel or shows (and focuses) it. Hiding
// it while the SQL panel is hidden brings the SQL panel back.
func (m *Model) toggleResults() {
	if m.showResults {
		m.showResults = false
		m.showSQL = true
		if m.focus == focusResults {
			m.focus = focusEditor
		}
	} else {
		m.showResults = true
		m.focus = focusResults
	}
	m.layout()
}

// toggleSQL hides the SQL panel or shows (and focuses) it. Hiding it while
// the results panel is hidden brings the results back.
func (m *Model) toggleSQL() {
	if m.showSQL {
		m.showSQL = false
		m.showResults = true
		m.ed.ClosePopup()
		if m.focus == focusEditor {
			m.focus = focusResults
		}
	} else {
		m.showSQL = true
		m.focus = focusEditor
	}
	m.layout()
}

var (
	tabActive   = lipgloss.NewStyle().Background(lipgloss.Color("24")).Foreground(lipgloss.Color("255")).Bold(true)
	tabInactive = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
)

// tabName is how a tab is labelled: its connection, or a state.
func (t *tab) name() string {
	switch {
	case t.connecting:
		return t.connectingTo + "…"
	case t.conn != nil:
		return t.conn.Name
	}
	return "not connected"
}

func (m *Model) tabLabels() []string {
	var out []string
	for i, t := range m.tabs {
		label := fmt.Sprintf(" %d %s", i+1, t.name())
		if t.conn != nil && t.conn.InTransaction() {
			label += " TX"
		}
		if t.running {
			label += " …"
		}
		out = append(out, label+" ")
	}
	return out
}

// tab bar items: a tab (idx >= 0), the session name, or a scroll marker
const (
	tabItemSession = -1
	tabItemLeft    = -2 // ◀: more tabs to the left
	tabItemRight   = -3 // ▶: more tabs to the right
)

type tabItem struct {
	idx  int
	x, w int    // screen columns
	text string // label (plain)
}

// tabLayout places the session name and the tab labels on the tab bar.
// When the labels don't fit, the bar scrolls: it starts at tab tabFirst,
// keeps the active tab in view (whenever the active tab changes) and shows
// ◀ / ▶ where tabs are hidden.
func (m *Model) tabLayout() []tabItem {
	var items []tabItem
	x := 0
	if l := m.sessionLabel(); l != "" {
		items = append(items, tabItem{idx: tabItemSession, x: 0, w: ansi.StringWidth(l), text: l})
		x = ansi.StringWidth(l) + 1
	}
	if len(m.tabs) == 1 && len(items) > 0 {
		return items // session name only
	}
	labels := m.tabLabels()
	total := 0
	for _, l := range labels {
		total += ansi.StringWidth(l) + 1
	}
	avail := m.w - x
	if total-1 <= avail { // everything fits
		m.tabFirst = 0
		for i, l := range labels {
			w := ansi.StringWidth(l)
			items = append(items, tabItem{idx: i, x: x, w: w, text: l})
			x += w + 1
		}
		return items
	}
	room := max(avail-4, 1)       // "◀│" and "│▶"
	last := func(first int) int { // the last tab that fits from first
		used, i := 0, first
		for ; i < len(labels); i++ {
			used += ansi.StringWidth(labels[i]) + 1
			if used-1 > room {
				break
			}
		}
		return max(i-1, first)
	}
	active := m.tabIndex(m.tab)
	m.tabFirst = min(max(m.tabFirst, 0), len(labels)-1)
	if m.tabFollow != m.tab { // the active tab changed: bring it into view
		m.tabFollow = m.tab
		if active < m.tabFirst {
			m.tabFirst = active
		}
		for active > last(m.tabFirst) {
			m.tabFirst++
		}
	}
	for m.tabFirst > 0 && last(m.tabFirst-1) == len(labels)-1 {
		m.tabFirst-- // no empty space after the last tab
	}
	first, lastI := m.tabFirst, last(m.tabFirst)
	if first > 0 {
		items = append(items, tabItem{idx: tabItemLeft, x: x, w: 1, text: "◀"})
	}
	x += 2
	for i := first; i <= lastI; i++ {
		l := ansi.Truncate(labels[i], room, "…")
		w := ansi.StringWidth(l)
		items = append(items, tabItem{idx: i, x: x, w: w, text: l})
		x += w + 1
	}
	if lastI < len(labels)-1 {
		items = append(items, tabItem{idx: tabItemRight, x: m.w - 1, w: 1, text: "▶"})
	}
	return items
}

// scrollTabs moves the tab bar's view by d tabs (mouse wheel, ◀ / ▶).
func (m *Model) scrollTabs(d int) {
	m.tabFollow = m.tab // don't snap back to the active tab
	m.tabFirst = min(max(m.tabFirst+d, 0), max(len(m.tabs)-1, 0))
}

func (m *Model) tabBar() string {
	var b strings.Builder
	x := 0
	for _, it := range m.tabLayout() {
		if it.x > x {
			gap := it.x - x
			if it.idx == tabItemRight {
				b.WriteString(strings.Repeat(" ", gap-1) + hintText.Render("│"))
			} else {
				b.WriteString(hintText.Render("│") + strings.Repeat(" ", gap-1))
			}
		}
		switch {
		case it.idx == tabItemSession:
			b.WriteString(sessionStyle.Render(it.text))
		case it.idx < 0:
			b.WriteString(hintKey.Render(it.text))
		case m.tabs[it.idx] == m.tab:
			b.WriteString(tabActive.Render(it.text))
		default:
			b.WriteString(tabInactive.Render(it.text))
		}
		x = it.x + it.w
	}
	return ansi.Truncate(b.String(), m.w, "…")
}

// tabAt returns the tab bar item at column x: a tab index, tabItemLeft /
// tabItemRight for the scroll markers, or tabItemSession (-1) for nothing.
func (m *Model) tabAt(x int) int {
	for _, it := range m.tabLayout() {
		if it.idx != tabItemSession && x >= it.x && x < it.x+it.w {
			return it.idx
		}
	}
	return tabItemSession
}

var (
	borderFocused = lipgloss.Color("75")
	borderBlurred = lipgloss.Color("240")
	statusStyle   = lipgloss.NewStyle().Background(lipgloss.Color("236")).Foreground(lipgloss.Color("252"))
	statusErr     = lipgloss.NewStyle().Background(lipgloss.Color("52")).Foreground(lipgloss.Color("255"))
	hintKey       = lipgloss.NewStyle().Foreground(lipgloss.Color("81")).Bold(true)
	hintText      = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	connSelStyle  = lipgloss.NewStyle().Reverse(true)
	connActStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("114")).Bold(true)
	txStyle       = lipgloss.NewStyle().Background(lipgloss.Color("130")).Foreground(lipgloss.Color("255")).Bold(true)
)

// box draws content inside a rounded border of outer size w x h with a title.
// closeButton is drawn at the right of the SQL panel's top border; a click
// on it closes the tab.
const closeButton = "[x]"

func box(title, content string, w, h int, focused bool) string {
	return boxWithButton(title, "", content, w, h, focused)
}

// boxWithButton is box with a label (button) at the right of the top
// border, just before the corner: ╭─ title ─────[x]─╮
func boxWithButton(title, button, content string, w, h int, focused bool) string {
	return boxFull(title, button, "", content, w, h, focused)
}

// boxFull draws a box with a title and button in the top border and a
// footer (already styled) in the bottom border: ╰─ footer ───╯
func boxFull(title, button, footer, content string, w, h int, focused bool) string {
	col := borderBlurred
	if focused {
		col = borderFocused
	}
	bs := lipgloss.NewStyle().Foreground(col)
	iw, ih := max(w-2, 0), max(h-2, 0)
	t := ""
	if title != "" {
		t = " " + title + " "
	}
	bw := ansi.StringWidth(button)
	if bw > 0 {
		bw++ // the "─" after the button
	}
	t = ansi.Truncate(t, max(iw-1-bw, 0), "")
	fill := strings.Repeat("─", max(iw-1-bw-ansi.StringWidth(t), 0))
	top := bs.Render("╭─"+t+fill) + button
	if bw > 0 {
		top += bs.Render("─")
	}
	top += bs.Render("╮")
	lines := strings.Split(content, "\n")
	var b strings.Builder
	b.WriteString(top)
	for i := 0; i < ih; i++ {
		l := ""
		if i < len(lines) {
			l = ansi.Truncate(lines[i], iw, "")
		}
		b.WriteByte('\n')
		b.WriteString(bs.Render("│"))
		b.WriteString(l)
		b.WriteString(strings.Repeat(" ", max(iw-ansi.StringWidth(l), 0)))
		b.WriteString(bs.Render("│"))
	}
	b.WriteByte('\n')
	if footer == "" {
		b.WriteString(bs.Render("╰" + strings.Repeat("─", iw) + "╯"))
		return b.String()
	}
	footer = ansi.Truncate(" "+footer+" ", max(iw-2, 0), "…")
	b.WriteString(bs.Render("╰─") + footer + bs.Render(strings.Repeat("─", max(iw-1-ansi.StringWidth(footer), 0))+"╯"))
	return b.String()
}

func (m *Model) View() tea.View {
	v := tea.NewView("")
	v.AltScreen = true
	if m.cfg.UI.Mouse {
		v.MouseMode = tea.MouseModeCellMotion
	}
	v.WindowTitle = "sqlcli " + version.Version
	if m.w == 0 || m.quitting {
		return v
	}
	switch m.mode {
	case modeHelp:
		lines := strings.Split(strings.TrimSuffix(helpText, "\n"), "\n")
		vis := max(m.h-2, 1)
		m.helpTop = min(max(m.helpTop, 0), max(len(lines)-vis, 0))
		title := "sqlcli " + version.Version + " help — any key closes"
		if len(lines) > vis {
			title = fmt.Sprintf("sqlcli %s help %d-%d/%d — ↑↓ PgUp PgDn scroll, any other key closes", version.Version, m.helpTop+1, min(m.helpTop+vis, len(lines)), len(lines))
		}
		v.SetContent(box(title, strings.Join(lines[m.helpTop:], "\n"), m.w, m.h, true))
		return v
	case modeHistory:
		v.SetContent(m.historyView())
		return v
	case modeRecord:
		v.SetContent(m.recordView())
		return v
	case modeConnView:
		v.SetContent(m.connView())
		return v
	case modeSessions:
		v.SetContent(m.sessionsView())
		return v
	case modeText:
		v.SetContent(m.textView())
		return v
	case modeImport:
		v.SetContent(m.importView())
		return v
	case modeAIFix:
		v.SetContent(m.aiFixView())
		return v
	case modeAIGen:
		v.SetContent(m.aiGenView())
		return v
	case modeAIStatus:
		v.SetContent(m.aiStatusView())
		return v
	case modePrompt:
		if m.prompt.back == modeText && m.text != nil { // a question from the text panel: over it
			v.SetContent(m.textView())
			return v
		}
		if m.prompt.back == modeImport && m.imp != nil { // a question from the import preview: over it
			v.SetContent(m.importView())
			return v
		}
	case modeReplace:
		if m.text != nil { // replacing in the text panel
			v.SetContent(m.textView())
			return v
		}
	}

	cw := m.connWidth()
	rightW := m.w - cw
	m.ed.Focused = m.focus == focusEditor && m.mode == modeNormal

	// connections
	var cl []string
	for i, c := range m.cfg.Connections {
		name := c.Name
		if c.ReadOnly {
			name += " (ro)"
		}
		mark := "  "
		for _, t := range m.tabs {
			if t.conn != nil && t.conn.Name == c.Name && mark == "  " {
				mark = "○ " // open in another tab
			}
		}
		if m.conn != nil && m.conn.Name == c.Name {
			mark = "● "
		}
		line := ansi.Truncate(mark+name, cw-2, "…")
		switch {
		case i == m.connSel && m.focus == focusConns:
			line = connSelStyle.Render(line + strings.Repeat(" ", max(cw-2-ansi.StringWidth(line), 0)))
		case m.conn != nil && m.conn.Name == c.Name:
			line = connActStyle.Render(line)
		}
		cl = append(cl, line)
	}
	if len(cl) == 0 {
		cl = append(cl, hintText.Render("none — press a"))
	}
	ch := m.connBoxHeight()
	left := lipgloss.JoinVertical(lipgloss.Left,
		box("Connections", strings.Join(cl, "\n"), cw, ch, m.focus == focusConns),
		m.treeView(cw, m.paneH()-ch))

	edH := m.ed.View()
	edTitle := m.sqlTitle()
	sqlH, resH := m.paneHeights()
	var panels []string
	if sqlH > 0 {
		panels = append(panels, boxFull(edTitle, closeButton, m.runFooter(), edH, rightW, sqlH, m.focus == focusEditor))
	}
	if resH > 0 {
		resTitle := "Results"
		if s := m.res.summary(); s != "" {
			resTitle += "  " + s
		}
		panels = append(panels, box(resTitle, m.res.view(m.focus == focusResults), rightW, resH, m.focus == focusResults))
	}
	right := lipgloss.JoinVertical(lipgloss.Left, panels...)
	body := right
	if m.showConns {
		body = lipgloss.JoinHorizontal(lipgloss.Top, left, right)
	}

	if m.tabBarH() > 0 {
		body = m.tabBar() + "\n" + body
	}
	v.SetContent(body + "\n" + m.statusLine() + "\n" + m.bottomLine())
	return v
}

func (m *Model) statusLine() string {
	conn := "not connected"
	if m.connecting {
		conn = "connecting…"
	} else if m.conn != nil {
		conn = m.conn.Name
	}
	left := " " + conn
	aiPart := ""
	if l := m.aiLabel(); l != "" { // green: the AI answers; red: it failed
		aiPart = statusStyle.Render(" ") + m.aiStyle().Render(" "+l+" ")
	}
	tx := ""
	if m.conn != nil && m.conn.InTransaction() {
		tx = txStyle.Render(" TX ")
	}
	pos := fmt.Sprintf(" Ln %d, Col %d ", m.ed.CursorRow()+1, m.ed.CursorCol()+1)
	if m.focus == focusTree && m.mode == modeNormal { // the selected object in full: long names are cut in the tree
		if name := m.treeSelectedName(); name != "" {
			pos = " " + name + " "
		}
	}
	msg := m.status
	if m.kPrefix {
		msg = "^K-  (X quit, Q close tab, O new tab, N/P next/previous tab, E sessions, D save / I load SQL, H help)"
	} else if m.running && m.importing {
		msg = m.importStatus()
	} else if m.running && m.exporting {
		msg = fmt.Sprintf("Exporting %d rows…", len(m.res.res.Rows))
	} else if m.running && m.fetching && m.afterFetch != nil && m.res.res != nil {
		msg = fmt.Sprintf("Fetching all rows for export… %d (Ctrl-C stops)", len(m.res.res.Rows))
	} else if m.running && m.fetching && m.res.res != nil {
		msg = fmt.Sprintf("Fetching… %d rows (Ctrl-C stops)", len(m.res.res.Rows))
	} else if m.running {
		msg = "Running… (Ctrl-C cancels)"
	}
	st := statusStyle
	if m.statusErr && !m.running {
		st = statusErr
	}
	head := statusStyle.Render(left+" ") + aiPart + tx + statusStyle.Render(" │"+pos+"│ ")
	rest := max(m.w-ansi.StringWidth(head), 0)
	msg = ansi.Truncate(msg, rest, "…")
	return head + st.Render(msg+strings.Repeat(" ", max(rest-ansi.StringWidth(msg), 0)))
}

func (m *Model) bottomLine() string {
	if m.mode == modeReplace {
		return hintKey.Render(fmt.Sprintf(" Replace %q with %q?", m.replace.Find, m.replace.With)) + "  " +
			hintKey.Render("y") + " " + hintText.Render("yes") + "  " + hintKey.Render("n") + " " + hintText.Render("no") + "  " +
			hintKey.Render("a") + " " + hintText.Render("all the rest") + "  " + hintKey.Render("Esc") + " " + hintText.Render("stop")
	}
	if m.mode == modePrompt {
		p := m.prompt
		in := p.input
		if p.mask {
			in = []rune(strings.Repeat("*", len(in)))
		}
		before, after := string(in[:p.cur]), ""
		curCh := " "
		if p.cur < len(in) {
			curCh = string(in[p.cur])
			after = string(in[p.cur+1:])
		}
		return hintKey.Render(p.label) + " " + before + lipgloss.NewStyle().Reverse(true).Render(curCh) + after
	}
	hints := m.keyHints()
	var parts []string
	for _, h := range hints {
		parts = append(parts, hintKey.Render(h[0])+" "+hintText.Render(h[1]))
	}
	// the version sits at the right end; the hints give way first
	ver := hintText.Render("sqlcli " + version.Version + " ")
	room := max(m.w-ansi.StringWidth(ver), 0)
	keys := ansi.Truncate(" "+strings.Join(parts, "  "), max(room-1, 0), "…")
	return keys + strings.Repeat(" ", max(room-ansi.StringWidth(keys), 0)) + ver
}

func (m *Model) historyView() string {
	listH := max(m.h-2-2-8, 3) // filter line, borders, preview
	var lines []string
	start := 0
	if m.histSel >= listH {
		start = m.histSel - listH + 1
	}
	iw := m.w - 2
	for i := start; i < len(m.histEntries) && i < start+listH; i++ {
		e := m.histEntries[i]
		flag := " "
		if e.Error != "" {
			flag = errStyle.Render("✗")
		}
		sqlOne := strings.Join(strings.Fields(e.SQL), " ")
		dur := fmtDuration(time.Duration(e.DurationMS) * time.Millisecond) // run time
		meta := fmt.Sprintf("%s %-12s %7s ", e.ExecutedAt.Format("2006-01-02 15:04:05"), ansi.Truncate(e.Connection, 12, "…"), dur)
		line := meta + flag + " " + sqlOne
		line = ansi.Truncate(line, iw, "…")
		if i == m.histSel {
			line = connSelStyle.Render(ansi.Strip(line) + strings.Repeat(" ", max(iw-ansi.StringWidth(line), 0)))
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		lines = append(lines, hintText.Render("No history entries"))
	}
	for len(lines) < listH {
		lines = append(lines, "")
	}
	lines = append(lines, sepStyle.Render(strings.Repeat("─", iw)))
	if len(m.histEntries) > 0 {
		e := m.histEntries[m.histSel]
		info := hintText.Render(fmt.Sprintf("run time %s (%d ms), %d row(s), %s on %s",
			fmtDuration(time.Duration(e.DurationMS)*time.Millisecond), e.DurationMS, e.Rows,
			e.ExecutedAt.Format("2006-01-02 15:04:05"), e.Connection))
		if e.Error != "" {
			info = hintText.Render(fmt.Sprintf("run time %s: ", fmtDuration(time.Duration(e.DurationMS)*time.Millisecond))) + errStyle.Render(firstLine(e.Error))
		}
		lines = append(lines, ansi.Truncate(info, iw, "…"))
		pl := strings.Split(e.SQL, "\n")
		for i := 0; i < 6 && i < len(pl); i++ {
			lines = append(lines, pl[i])
		}
	}
	title := fmt.Sprintf("History (%d)  filter: %s▏", len(m.histEntries), string(m.histFilter))
	if len(m.histEntries) > 0 {
		title += "   when · connection · run time · SQL"
	}
	b := box(title, strings.Join(lines, "\n"), m.w, m.h-1, true)
	hint := " " + hintKey.Render("Enter") + hintText.Render(" add at the end  ") + hintKey.Render("Tab") + hintText.Render(" insert at cursor  ") + hintKey.Render("^R") + hintText.Render(" replace all  ") +
		hintKey.Render("Del") + hintText.Render(" delete  ") + hintKey.Render("type") + hintText.Render(" to filter  ") +
		hintKey.Render("Esc") + hintText.Render(" close")
	return b + "\n" + ansi.Truncate(hint, m.w, "")
}

// valueLines splits a value into display lines for the record view: CR LF
// and lone CR end a line like LF (a raw CR would move the terminal cursor
// back and garble the screen), tabs become spaces, other control
// characters show as "·".
func valueLines(v string) []string {
	v = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\t", "    ").Replace(v)
	v = strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' || r == 0x7f {
			return '·'
		}
		return r
	}, v)
	return strings.Split(v, "\n")
}

// copyBlock copies the cells selected with Shift + cursor keys as
// tab-separated text (header: with the column names first).
func (m *Model) copyBlock(header bool) tea.Cmd {
	r1, r2, c1, c2, _ := m.res.blockRange()
	what := fmt.Sprintf("%d×%d cells", r2-r1+1, c2-c1+1)
	if m.res.blockAllCols {
		what = fmt.Sprintf("%d row(s)", r2-r1+1)
	}
	if header {
		what += " with column names"
	}
	m.setStatus(fmt.Sprintf("Copied %s to the clipboard (tab-separated)", what), false)
	return copyToClipboard(m.res.blockText(header))
}

// copyCell copies the value under the cell / field cursor (NULL as empty),
// or in the grid the selected block of cells.
func (m *Model) copyCell() tea.Cmd {
	if _, _, _, _, ok := m.res.blockRange(); ok && m.mode == modeNormal {
		return m.copyBlock(false)
	}
	row := m.res.selectedRow()
	if m.res.showText() || row == nil {
		m.setStatus("No cell to copy: run a query first", true)
		return nil
	}
	col := min(max(m.res.selCol, 0), len(row)-1)
	v := row[col]
	if v == db.Null {
		v = ""
	}
	m.setStatus(fmt.Sprintf("Copied %s to the clipboard (%d characters)", m.res.res.Columns[col], len([]rune(v))), false)
	return copyToClipboard(v)
}

// copyRow copies the current row as "COLUMN: value" lines, or in the
// grid the selected block of cells with the column names.
func (m *Model) copyRow() tea.Cmd {
	if _, _, _, _, ok := m.res.blockRange(); ok && m.mode == modeNormal {
		return m.copyBlock(true)
	}
	row := m.res.selectedRow()
	if m.res.showText() || row == nil {
		m.setStatus("No row to copy: run a query first", true)
		return nil
	}
	m.setStatus(fmt.Sprintf("Copied row %d to the clipboard (%d columns)", m.res.row+1, len(row)), false)
	return copyToClipboard(recordText(m.res.res.Columns, row))
}

// recordText is a record as text for the clipboard: "COLUMN: value" per
// field (NULL as empty), continuation lines of long values indented.
func recordText(cols, row []string) string {
	nw := 0
	for _, c := range cols {
		nw = max(nw, len([]rune(c)))
	}
	var b strings.Builder
	for i, c := range cols {
		v := row[i]
		if v == db.Null {
			v = ""
		}
		v = strings.ReplaceAll(strings.ReplaceAll(v, "\r\n", "\n"), "\n", "\n"+strings.Repeat(" ", nw+2))
		fmt.Fprintf(&b, "%-*s %s\n", nw+1, c+":", v)
	}
	return b.String()
}

// recValueWidth is the room for values in the record view: the screen
// less the box borders, the column names and " │ ".
func (m *Model) recValueWidth() int {
	nw := 0
	if r := m.res.res; r != nil {
		for _, c := range r.Columns {
			nw = max(nw, ansi.StringWidth(c))
		}
	}
	return max(m.w-2-nw-3, 1)
}

func (m *Model) recordView() string {
	r := m.res.res
	row := m.res.selectedRow()
	if row == nil { // e.g. the result was replaced meanwhile
		m.mode = modeNormal
		return ""
	}
	nw := 0
	for _, c := range r.Columns {
		nw = max(nw, ansi.StringWidth(c))
	}
	var lines []string
	m.res.selCol = min(max(m.res.selCol, 0), len(r.Columns)-1)
	// sideways scrolling (Shift-←→): show each value from column recLeft
	vw := m.recValueWidth()
	widest := 0
	for _, v := range row {
		for _, l := range valueLines(v) {
			widest = max(widest, ansi.StringWidth(l))
		}
	}
	m.recLeft = min(max(m.recLeft, 0), max(widest-vw, 0))
	cut := func(vl []string) []string {
		out := make([]string, len(vl))
		for i, l := range vl {
			out[i] = ansi.Cut(l, m.recLeft, m.recLeft+vw)
		}
		return out
	}
	for i, c := range r.Columns {
		name := headerStyle.Render(fmt.Sprintf("%-*s", nw, c)) + sepStyle.Render(" │ ")
		if i == m.res.selCol { // the field cursor
			v := row[i]
			if v == db.Null {
				v = db.NullDisplay
			}
			vl := valueLines(v)
			if row[i] != db.Null {
				vl = cut(vl)
			}
			plain := fmt.Sprintf("%-*s │ %s", nw, c, vl[0])
			lines = append(lines, selStyle.Render(plain+strings.Repeat(" ", max(m.w-2-ansi.StringWidth(plain), 0))))
			for _, extra := range vl[1:] {
				lines = append(lines, strings.Repeat(" ", nw)+sepStyle.Render(" │ ")+extra)
			}
			continue
		}
		if row[i] == db.Null {
			lines = append(lines, name+nullStyle.Render(db.NullDisplay))
			continue
		}
		vl := cut(valueLines(row[i]))
		lines = append(lines, name+vl[0])
		for _, extra := range vl[1:] {
			lines = append(lines, strings.Repeat(" ", nw)+sepStyle.Render(" │ ")+extra)
		}
	}
	vis := max(m.h-3, 1) // box borders + hint line
	m.recTop = min(max(m.recTop, 0), max(len(lines)-vis, 0))

	more := ""
	if r.More {
		more = "+"
	}
	title := fmt.Sprintf("Record %d of %d%s", m.res.row+1, len(r.Rows), more)
	if len(lines) > vis {
		title += fmt.Sprintf("  lines %d-%d/%d", m.recTop+1, min(m.recTop+vis, len(lines)), len(lines))
	}
	if m.recLeft > 0 || widest > vw {
		title += fmt.Sprintf("  chars %d-%d/%d (Shift-←→)", m.recLeft+1, min(m.recLeft+vw, widest), widest)
	}
	if m.running && m.fetching {
		title += fmt.Sprintf("  fetching… %d rows (Ctrl-C stops)", len(r.Rows))
	}
	hint := " " + hintKey.Render("←→") + hintText.Render(" previous/next record  ") +
		hintKey.Render("↑↓") + hintText.Render(" field  ") +
		hintKey.Render("PgUp PgDn") + hintText.Render(fmt.Sprintf(" ±%d records  ", m.cfg.UI.RecordPage)) +
		hintKey.Render("Home End") + hintText.Render(" first/last  ") +
		hintKey.Render("u Enter") + hintText.Render(" edit  ") +
		hintKey.Render("c C") + hintText.Render(" copy field/record  ") + hintKey.Render("i") + hintText.Render(" insert  ") +
		hintKey.Render("d") + hintText.Render(" delete  ") +
		hintKey.Render("Shift-↑↓←→") + hintText.Render(" scroll  ") +
		hintKey.Render("other keys") + hintText.Render(" close")
	if m.status != "" { // the result of an edit, insert or delete
		st := hintKey
		if m.statusErr {
			st = errStyle
		}
		hint = " " + st.Render(m.status)
	}
	return box(title, strings.Join(lines[m.recTop:], "\n"), m.w, m.h-1, true) + "\n" + ansi.Truncate(hint, m.w, "")
}

// updateRecord handles keys in the record view: move between records,
// scroll a long record, or close the view.
func (m *Model) updateRecord(key string) tea.Cmd {
	r := m.res.res
	m.status = "" // the last message (e.g. "NAME updated") goes with the next key
	switch key {
	case "left", "ctrl+b", "h": // previous / next record
		m.res.handleKey("up")
		m.recTop = 0
		m.keepFieldVisible()
	case "right", "ctrl+f", "l":
		m.res.handleKey("down")
		m.recTop = 0
		m.keepFieldVisible()
		if m.res.nearEnd() {
			return m.fetch(false)
		}
	case "home", "ctrl+a", "g":
		m.res.handleKey("home")
		m.recTop = 0
	case "end", "ctrl+e", "G":
		m.res.handleKey("end")
		m.recTop = 0
		if r != nil && r.More {
			m.jumpEnd = true
			m.runStart = time.Now()
			return m.fetch(true)
		}
	case "pgup", "ctrl+u":
		m.res.moveBy(-m.cfg.UI.RecordPage)
		m.recTop = 0
	case "pgdown", "ctrl+v":
		m.recTop = 0
		target := m.res.row + m.cfg.UI.RecordPage
		if r != nil && r.More && target >= len(r.Rows) {
			// the target row isn't fetched yet: fetch, then move there
			if !m.running {
				m.pendingRow, m.hasPending = target, true
				return m.fetch(false)
			}
			return nil
		}
		m.res.moveBy(m.cfg.UI.RecordPage)
		if m.res.nearEnd() {
			return m.fetch(false)
		}
	case "shift+left": // scroll long values sideways
		m.recLeft = max(m.recLeft-max(m.recValueWidth()/2, 1), 0)
	case "shift+right":
		m.recLeft += max(m.recValueWidth()/2, 1)
	case "shift+home":
		m.recLeft = 0
	case "shift+up":
		m.recTop--
	case "shift+down":
		m.recTop++
	case "shift+pgup":
		m.recTop -= max(m.h-3, 1)
	case "shift+pgdown":
		m.recTop += max(m.h-3, 1)
	case "ctrl+c":
		if m.running && m.cancel != nil {
			m.cancel()
		}
	case "down", "ctrl+n", "j", "tab", "ctrl+down": // next / previous field
		m.res.selCol = min(m.res.selCol+1, len(r.Columns)-1)
		m.keepFieldVisible()
	case "up", "ctrl+p", "k", "shift+tab", "ctrl+up":
		m.res.selCol = max(m.res.selCol-1, 0)
		m.keepFieldVisible()
	case "u", "enter": // edit the field, in the text editor panel
		return m.startCellEdit()
	case "c": // copy the field's value
		return m.copyCell()
	case "C": // copy the whole record, one "COLUMN: value" line per field
		return m.copyRow()
	case "i":
		return m.startInsert()
	case "d":
		return m.startDelete()
	default:
		m.mode = modeNormal
	}
	return nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

const helpText = `
 GLOBAL                                    EDITOR (JOE keys)
 F1          this help                     ^B ^F ^P ^N / arrows   move
 F2          show / hide connections pane  ^A / ^E                line start / end
 F3 / F4     show / hide results / SQL     ^Z / ^X, Alt-←/→       word left / right
 F5          run statement at cursor       ^U / ^V                page up / down
             (or the marked block)         ^K U / ^K V            top / bottom of buffer
 Shift-F5    explain plan (DBMS_XPLAN)     ^K L                   go to line
 F6          SQL history (SQLite)          ^D                     delete char
 Shift-F6    AI: fix the failed statement  ^Y                     delete line
 F7          run whole buffer as script    ^W / ^O                delete word right / left
 Shift-F7    AI: SQL for -- or /* */       ^J                     delete to end of line
 F8 / F9     rollback / commit             ^_ / ^^                undo / redo
 Shift-F8    AI status (stop requests)     ^K B / ^K K            mark block begin / end
 F10, ^K E   sessions (load / save)        ^K C / ^K M / ^K Y     copy / move / delete block
 F12         object tree                   ^K A                   clear block marks
 ^S          save session                  ^K F / ^L              find (options r c a) / find next
 Ctrl-arrows panel left/right/up/down      ^R                     search and replace
 Tab / S-Tab next / previous panel
 Esc         back to editor
 Ctrl-C      cancel running query / quit
 ^K X        quit
 CONNECTIONS PANE
 Enter       connect this tab              ^K D                   save buffer to file
 a / e / d   add / edit / delete           ^K R                   insert file
 v           view connection settings      ^K W                   write block to file
 Tab         object tree (below)           ^K I                   load file (replace text)

 RESULTS PANE                              RECORD VIEW (Enter on a row)
 arrows, PgUp/PgDn, wheel   scroll         ←→ / Home End          previous, next / first, last record
 End         fetch all rows, last row      PgUp / PgDn            ± record_page records
 ←→ / u      cell cursor / edit the cell (needs ROWID; F9 commit, F8 rollback)
 i / d       insert a row / delete the row (also in the record view: ↑↓ move between fields, u / Enter edit in the text panel,
             c / C copy the field / the whole record to the clipboard)
 CLOB values open in a text editor panel: ^K X or Ctrl-S saves, Esc cancels (twice if changed),
             ^K D / ^K I save to / load from a file, ^K R inserts a file, ^K W writes the block,
             ^K F / ^L / ^R find / find next / search and replace
 Ctrl-C      stop fetching                 Shift-↑↓←→, wheel      scroll a long record / long values
 Enter       show row as record (also a double click on the row)
 o           grid / DBMS_OUTPUT
 e           export to .csv/.tsv/.json/.xlsx/.xls, or .sql = INSERT statements (one-table query)
 c / C       copy the cell / the row to the clipboard
 Shift-↑↓    select whole rows; Shift-←→ a block of cells; c / C copy (tab-separated / with header)
 v / Space   selection mode: plain arrows extend the selection (when the terminal keeps Shift-arrows)

 OBJECT TREE (below the connections)  Enter/→ open · ← close · i insert name · d DESC · s select * (new tab) · e edit rows (new tab) · r reload
                                      / or f filter by name (* = any text) · x remove filter · C collapse all
                                      c compile the object (ALTER ... COMPILE; errors in the results)
                                      F find text in the source of procedures, packages, triggers, Java, views;
                                        the tree shows only the matching objects; Enter on a match opens
                                        the object at that line in a new tab; x removes the filters
                                      I import a .csv/.tsv/.xlsx/.json file into the table (or a new one);
                                        in the preview S writes CREATE TABLE + INSERTs to a new tab
 IMPORT 'file' INTO table [DELETE] [SHEET 'name']   the same in the SQL panel, without the preview
                                      Ctrl-D DDL in a new tab (package: spec and body)
 TABS (each tab has its own editor, results and Oracle session)
 ^K O        new tab on the same connection      ^K N / ^K P   next / previous tab
 ^K Q        close tab (last tab: quit)          Ctrl-PgDn / Ctrl-PgUp, Alt-1..9   switch tab
 Enter in the connections pane connects this tab to the selected connection

 MOUSE  click a pane to focus it · click in the editor to move the cursor · double-click a connection
        to connect · click a tab to switch · [x] on the SQL panel closes the tab
        drag in the editor or results copies to the clipboard · Shift+drag: terminal selection

 COMPLETION  opens while typing (2 letters, or after '.') · Ctrl-Space opens it · ↑↓ choose · Tab/Enter insert · Esc close
 AI          grey suggestion after a pause at the end of a line · Tab accepts · Esc drops · AI gpu|cpu|claude|off switches
             Shift-F6 preview: Enter replaces the statement, r replaces and runs it, c copies, Esc drops
             Shift-F7 preview (Oracle has parsed it): Enter inserts, r inserts and runs, f fixes, Esc drops
             Shift-F8 / AI status: requests waiting for an answer (s stops one, S all), recent ones (Enter: what was sent)
             AI skills (or e on the AI status page): notes for the AI in the connection's AI_SKILL table

 A statement ends with ';', a blank line, or a '/' line; only the one the cursor is in runs.
 PL/SQL blocks (BEGIN/DECLARE/CREATE PROCEDURE ...) must end with a '/' line.
 The F-keys, Ctrl-S and the panel keys above are the defaults: [keys] in the config file moves them.
`

// wheel scrolls the pane under the mouse pointer by three lines.
func (m *Model) wheel(msg tea.MouseWheelMsg) tea.Cmd {
	if m.mode == modeHelp || m.mode == modeRecord {
		d := 0
		if msg.Button == tea.MouseWheelUp {
			d = -3
		} else if msg.Button == tea.MouseWheelDown {
			d = 3
		}
		if m.mode == modeHelp {
			m.helpTop += d
		} else {
			m.recTop += d
		}
		return nil
	}
	if m.mode != modeNormal {
		return nil
	}
	key := "down"
	if msg.Button == tea.MouseWheelUp {
		key = "up"
	}
	if msg.Button != tea.MouseWheelUp && msg.Button != tea.MouseWheelDown {
		return nil
	}
	if msg.Y < m.tabBarH() { // the tab bar scrolls sideways
		if key == "up" {
			m.scrollTabs(-1)
		} else {
			m.scrollTabs(1)
		}
		return nil
	}
	if msg.X < m.connWidth() {
		if t := m.tree(); t != nil && msg.Y-m.tabBarH() >= m.connBoxHeight() {
			for i := 0; i < 3; i++ {
				if key == "up" {
					t.sel--
				} else {
					t.sel++
				}
			}
			nodes, _ := t.visible()
			t.sel = min(max(t.sel, 0), max(len(nodes)-1, 0))
		}
		return nil
	}
	msg.Y -= m.tabBarH()
	edOuter, _ := m.paneHeights()
	if msg.Y < edOuter {
		for i := 0; i < 3; i++ {
			m.ed.HandleKey(key, "")
		}
		return nil
	}
	for i := 0; i < 3; i++ {
		m.res.handleKey(key)
	}
	if key == "down" && m.res.nearEnd() {
		return m.fetch(false)
	}
	return nil
}

// askExport asks for a file name and exports the current result to it.
func (m *Model) askExport() tea.Cmd {
	if m.res.showText() || m.res.res == nil {
		m.setStatus("Nothing to export: run a query first", true)
		return nil
	}
	if m.running {
		m.setStatus("Wait for the running statement to finish (Ctrl-C cancels it)", true)
		return nil
	}
	def := m.lastExport
	if def == "" {
		def = "result.csv"
	}
	m.askFile("Export to (.csv, .tsv, .json, .xlsx, .xls or .sql = INSERT statements):", def, func(v string) tea.Cmd {
		path := expandHome(strings.TrimSpace(v))
		if path == "" {
			return nil
		}
		f, err := export.FormatFor(path)
		if err != nil {
			m.setStatus(err.Error(), true)
			return nil
		}
		if f == export.SQL { // INSERT statements need the one table the query reads
			if _, _, err := resultTable(m.res.res); err != nil {
				m.setStatus("INSERT export: the query must read one table ("+err.Error()+")", true)
				return nil
			}
			if m.conn == nil {
				m.setStatus("INSERT export: not connected (the table's columns are needed)", true)
				return nil
			}
		}
		m.lastExport = strings.TrimSpace(v)
		if _, err := os.Stat(path); err == nil {
			m.ask(path+" exists. Overwrite? (y/N)", "", false, func(v string) tea.Cmd {
				if strings.EqualFold(strings.TrimSpace(v), "y") {
					return m.startExport(path)
				}
				m.setStatus("Export cancelled", false)
				return nil
			})
			return nil
		}
		return m.startExport(path)
	})
	return nil
}

// startExport fetches any rows still on the server, then writes the file.
func (m *Model) startExport(path string) tea.Cmd {
	if r := m.res.res; r != nil && r.More {
		m.afterFetch = func() tea.Cmd { return m.export(path) }
		m.runStart = time.Now()
		return m.fetch(true)
	}
	return m.export(path)
}

// export writes the current result to path in the background.
func (m *Model) export(path string) tea.Cmd {
	r := m.res.res
	cols, types, rows := r.Columns, r.Types, r.Rows
	m.running, m.exporting = true, true
	m.runStart = time.Now()
	id, conn := m.id, m.conn
	if f, _ := export.FormatFor(path); f == export.SQL {
		table, _, _ := resultTable(r)
		return tea.Batch(tick(), func() tea.Msg {
			ct, err := conn.ColumnTypes(context.Background(), table.Owner, table.Name)
			if err == nil {
				err = export.WriteInsertsFile(path, export.InsertTable{Owner: table.Owner, Name: table.Name, ColTypes: ct}, cols, rows)
			}
			return exportDoneMsg{tab: id, path: path, rows: len(rows), err: err}
		})
	}
	return tea.Batch(tick(), func() tea.Msg {
		err := export.WriteFile(path, cols, types, rows)
		return exportDoneMsg{tab: id, path: path, rows: len(rows), err: err}
	})
}

// ctrlKCommand runs the ^K command for key when the editor doesn't have
// focus. Window commands work everywhere; editing ones need the editor.
func (m *Model) ctrlKCommand(key string) tea.Cmd {
	k := strings.ToLower(strings.TrimPrefix(key, "ctrl+"))
	switch k {
	case "x":
		return m.quit()
	case "q":
		return m.closeTab()
	case "e":
		m.openSessions()
	case "d":
		m.askSaveSQL()
	case "i":
		m.askLoadSQL()
	case "o":
		return m.openTab()
	case "n":
		m.switchTab(m.tabIndex(m.tab) + 1)
	case "p":
		m.switchTab(m.tabIndex(m.tab) - 1)
	case "h":
		m.mode = modeHelp
	case "esc", "g", "c":
		// cancel
	default:
		m.setStatus("^K "+strings.ToUpper(k)+" works in the SQL editor (Esc goes there)", true)
	}
	return nil
}

// click handles a left mouse click: it focuses the pane under the pointer
// and acts on what was clicked.
func (m *Model) click(msg tea.MouseClickMsg) tea.Cmd {
	if m.mode != modeNormal || msg.Button != tea.MouseLeft {
		return nil
	}
	m.kPrefix = false
	if m.tabBarH() > 0 && msg.Y == 0 {
		switch i := m.tabAt(msg.X); {
		case i >= 0:
			m.switchTab(i)
		case i == tabItemLeft:
			m.scrollTabs(-1)
		case i == tabItemRight:
			m.scrollTabs(1)
		}
		return nil
	}
	y := msg.Y - m.tabBarH()
	if y < 0 || y >= m.paneH() {
		return nil // status / hint lines
	}
	cw := m.connWidth()
	rightW := m.w - cw
	edOuter, _ := m.paneHeights()

	switch {
	case msg.X < cw && y >= m.connBoxHeight(): // object tree
		row := y - m.connBoxHeight() - 1
		double := row == m.lastClickRow-100000 && time.Since(m.lastClickAt) < 400*time.Millisecond
		m.lastClickRow, m.lastClickAt = row+100000, time.Now()
		if double {
			m.lastClickAt = time.Time{}
		}
		return m.treeClick(row, double)

	case msg.X < cw: // connections
		m.focus = focusConns
		row := y - 1
		if row < 0 || row >= len(m.cfg.Connections) {
			return nil
		}
		double := row == m.lastClickRow && row == m.connSel && time.Since(m.lastClickAt) < 400*time.Millisecond
		m.connSel, m.lastClickRow, m.lastClickAt = row, row, time.Now()
		if double {
			m.lastClickAt = time.Time{}
			return m.connect(row)
		}

	case y < edOuter: // SQL editor
		btn := cw + rightW - 2 - ansi.StringWidth(closeButton)
		if y == 0 && msg.X >= btn && msg.X < btn+ansi.StringWidth(closeButton) {
			return m.closeTabByMouse()
		}
		m.focusEditor()
		if m.mouseBlock { // a plain click clears a selection made by dragging
			m.ed.ClearBlock()
			m.mouseBlock = false
		}
		if y >= 1 && y < edOuter-1 && msg.X > cw && msg.X < cw+rightW-1 {
			m.ed.ClickAt(msg.X-cw-1, y-1)
			r, c := m.ed.PosAt(msg.X-cw-1, y-1)
			m.drag = dragState{active: true, pane: focusEditor, row: r, col: c}
		}

	default: // results
		m.focus = focusResults
		m.res.rangeOn = false
		m.res.clearBlock()
		m.res.clickRow(y - edOuter - 1)
		if i, ok := m.res.indexAt(y - edOuter - 1); ok {
			// a double click on a grid row opens it in the record view
			const resultClick = 200000 // keeps result rows apart from tree / connection rows
			grid := !m.res.showText() && y-edOuter-1 >= 2
			double := grid && i+resultClick == m.lastClickRow && time.Since(m.lastClickAt) < 400*time.Millisecond
			m.lastClickRow, m.lastClickAt = i+resultClick, time.Now()
			if double {
				m.lastClickAt = time.Time{}
				return m.activateRow()
			}
			m.drag = dragState{active: true, pane: focusResults, row: i}
		}
	}
	return nil
}

// activateRow is Enter / a double click on a result row: the record view,
// or for a definition-search match the object's source at that line.
func (m *Model) activateRow() tea.Cmd {
	if m.res.source && !m.res.showText() {
		return m.openSourceMatch()
	}
	m.openRecordView()
	return nil
}

// openRecordView shows the selected result row as a record (Enter, double click).
func (m *Model) openRecordView() {
	if m.res.showText() || m.res.selectedRow() == nil {
		return
	}
	m.mode, m.recTop, m.recLeft = modeRecord, 0, 0
	m.status = "" // the record view's bottom line shows only its own messages
}

// closeTabByMouse is the [x] button: like ^K Q, but closing the last tab
// asks first, since a stray click shouldn't end the program.
func (m *Model) closeTabByMouse() tea.Cmd {
	if len(m.tabs) > 1 {
		return m.closeTab()
	}
	m.ask("Close the last SQL window and quit sqlcli? (y/N)", "", false, func(v string) tea.Cmd {
		if strings.EqualFold(strings.TrimSpace(v), "y") {
			return m.quit()
		}
		return nil
	})
	return nil
}

// scrollHelp scrolls the help screen; it reports false for keys that
// should close it instead.
func (m *Model) scrollHelp(key string) bool {
	switch key {
	case "up", "ctrl+p":
		m.helpTop--
	case "down", "ctrl+n":
		m.helpTop++
	case "pgup", "ctrl+u":
		m.helpTop -= m.h - 2
	case "pgdown", "ctrl+v":
		m.helpTop += m.h - 2
	case "home":
		m.helpTop = 0
	case "end":
		m.helpTop = 1 << 20
	default:
		return false
	}
	return true // View clamps helpTop
}

var runningStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))

// fmtDuration renders an elapsed time compactly: 12ms, 3.2s, 1m05s.
func fmtDuration(d time.Duration) string {
	switch {
	case d < time.Second:
		return fmt.Sprintf("%dms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%.1fs", d.Seconds())
	default:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
}

// recordRun remembers how the last execution went, for the SQL panel footer.
func (m *Model) recordRun(msg execDoneMsg) {
	m.runElapsed, m.runAt, m.runIsQuery = msg.elapsed, time.Now(), false
	switch {
	case msg.err != nil && (errors.Is(msg.err, context.Canceled) || strings.Contains(msg.err.Error(), "ORA-01013")):
		m.runState, m.runSummary = runCancelled, ""
	case msg.err != nil && (errors.Is(msg.err, context.DeadlineExceeded) || strings.Contains(msg.err.Error(), "DPI-1067")):
		m.runState = runFailed
		m.runSummary = fmt.Sprintf("timed out after %ds (query.timeout_seconds)", m.cfg.Query.TimeoutSeconds)
	case msg.err != nil:
		m.runState, m.runSummary = runFailed, firstLine(db.CleanError(msg.err))
	case len(msg.compile) > 0:
		m.runState, m.runSummary = runFailed, msg.compile[0]
	default:
		m.runState = runOK
		switch r := msg.last; {
		case len(msg.messages) > 1:
			m.runSummary = fmt.Sprintf("%d statements", len(msg.messages))
			m.runIsQuery = r != nil && r.IsQuery
		case r != nil && r.IsQuery:
			m.runSummary, m.runIsQuery = "", true
		case r != nil:
			m.runSummary = strings.TrimSuffix(r.Message, ".")
			if strings.HasPrefix(r.Message, "PL/SQL procedure successfully completed") {
				m.runSummary = "PL/SQL OK"
			}
		}
	}
}

// runFooter is the status shown in the SQL panel's bottom border.
func (m *Model) runFooter() string {
	dot := hintText.Render(" · ")
	if m.running {
		elapsed := fmtDuration(time.Since(m.runStart))
		switch {
		case m.exporting:
			return runningStyle.Render("● exporting " + elapsed)
		case m.fetching && m.res.res != nil:
			return runningStyle.Render(fmt.Sprintf("● fetching %d rows %s", len(m.res.res.Rows), elapsed))
		}
		return runningStyle.Render("● running " + elapsed)
	}
	if m.connecting {
		return runningStyle.Render("● connecting")
	}
	at := hintText.Render("at " + m.runAt.Format("15:04:05"))
	took := hintText.Render(fmtDuration(m.runElapsed))
	switch m.runState {
	case runCancelled:
		return runningStyle.Render("■ cancelled after "+fmtDuration(m.runElapsed)) + dot + at
	case runFailed:
		return errStyle.Render("✗ "+m.runSummary) + dot + took + dot + at
	case runOK:
		s := m.runSummary
		if r := m.res.res; m.runIsQuery && r != nil && r.IsQuery {
			rows := fmt.Sprintf("%d rows", len(r.Rows))
			if r.More {
				rows = fmt.Sprintf("%d+ rows", len(r.Rows))
			}
			if s != "" {
				s += ", last: " + rows
			} else {
				s = rows
			}
		}
		return okStyle.Render("✓ "+s) + dot + took + dot + at
	}
	return ""
}

// withoutTime drops the "  (12ms)" execute appends to a result message;
// the status line leaves timing to the SQL panel footer.
func withoutTime(msg string) string {
	if i := strings.LastIndex(msg, "  ("); i >= 0 && strings.HasSuffix(msg, ")") {
		return msg[:i]
	}
	return msg
}

// ---- code completion ----

// catalog holds the completion data of one connection, shared by its tabs.
type catalog struct {
	objects    []complete.Item
	names      map[string]bool
	cols       map[complete.TableRef][]string
	colLoading map[complete.TableRef]bool
	members    map[complete.TableRef][]complete.Item // package functions/procedures
	memLoading map[complete.TableRef]bool
	loading    bool
}

func newCatalog() *catalog {
	return &catalog{
		cols: map[complete.TableRef][]string{}, colLoading: map[complete.TableRef]bool{},
		members: map[complete.TableRef][]complete.Item{}, memLoading: map[complete.TableRef]bool{},
	}
}

func (c *catalog) Members(t complete.TableRef) ([]complete.Item, bool) {
	ms, ok := c.members[t]
	return ms, ok
}

func (c *catalog) Objects() []complete.Item   { return c.objects }
func (c *catalog) HasObject(name string) bool { return c.names[name] }

func (c *catalog) Columns(t complete.TableRef) ([]string, bool) {
	cols, ok := c.cols[t]
	return cols, ok
}

func (c *catalog) setObjects(objs []db.ObjectInfo) {
	c.objects = make([]complete.Item, len(objs))
	c.names = make(map[string]bool, len(objs))
	for i, o := range objs {
		c.objects[i] = complete.Item{Text: o.Name, Kind: complete.KindFor(o.Type)}
		c.names[o.Name] = true
	}
}

func (m *Model) completionOn() bool { return bool(m.cfg.Editor.Completion) }

func isIdentRune(s string) bool {
	for _, r := range s {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '$' || r == '#') {
			return false
		}
	}
	return s != ""
}

// changesSchema reports whether any statement is DDL that can add, drop or
// change objects or columns.
// usesSkills reports a statement naming the AI_SKILL table, or a rollback
// (it may undo uncommitted AI_SKILL rows).
func usesSkills(stmts []string) bool {
	for _, s := range stmts {
		if strings.Contains(strings.ToUpper(s), "AI_SKILL") || strings.EqualFold(db.FirstKeyword(s), "ROLLBACK") {
			return true
		}
	}
	return false
}

func changesSchema(stmts []string) bool {
	for _, s := range stmts {
		switch db.FirstKeyword(s) {
		case "CREATE", "DROP", "ALTER", "RENAME":
			return true
		}
	}
	return false
}

// loadObjects loads the active connection's object names in the background;
// with reload it also forgets cached columns.
func (m *Model) loadObjects(reload bool) tea.Cmd {
	if !m.completionOn() || m.conn == nil {
		return nil
	}
	if m.catalogs == nil {
		m.catalogs = map[string]*catalog{}
	}
	name := m.conn.Name
	cat := m.catalogs[name]
	if cat == nil || reload {
		cat = newCatalog()
		m.catalogs[name] = cat
	} else if cat.loading || cat.objects != nil {
		return nil // loaded already, or on its way
	}
	cat.loading = true
	conn := m.conn
	return func() tea.Msg {
		objs, err := conn.Objects(context.Background())
		return objectsMsg{conn: name, objs: objs, err: err}
	}
}

// completeNow computes candidates at the cursor and shows or updates the
// list. force (Ctrl-Space) shows it even before two letters are typed.
func (m *Model) completeNow(force bool) tea.Cmd {
	var cat complete.Catalog = newCatalog()
	if m.conn != nil && m.catalogs[m.conn.Name] != nil {
		cat = m.catalogs[m.conn.Name]
	}
	lines := m.ed.Lines()
	row, col := m.ed.CursorRow(), m.ed.CursorCol()
	r := complete.Complete(lines, row, col, cat)

	var cmds []tea.Cmd
	if m.conn != nil {
		if c := m.catalogs[m.conn.Name]; c != nil {
			for _, t := range r.NeedMembers {
				if !c.memLoading[t] {
					c.memLoading[t] = true
					conn, name, ref := m.conn, m.conn.Name, t
					cmds = append(cmds, func() tea.Msg {
						ms, err := conn.Members(context.Background(), ref.Owner, ref.Name)
						return membersMsg{conn: name, ref: ref, members: ms, err: err}
					})
				}
			}
			for _, t := range r.Need {
				if !c.colLoading[t] {
					c.colLoading[t] = true
					conn, name, ref := m.conn, m.conn.Name, t
					cmds = append(cmds, func() tea.Msg {
						cols, err := conn.Columns(context.Background(), ref.Owner, ref.Name)
						return columnsMsg{conn: name, ref: ref, cols: cols, err: err}
					})
				}
			}
		}
	}

	line := []rune(lines[row])
	afterDot := r.Start > 0 && line[r.Start-1] == '.'
	switch {
	case len(r.Items) == 0:
		m.ed.ClosePopup()
	case !force && !m.ed.PopupOpen() && len([]rune(r.Prefix)) < 2 && !afterDot:
		// wait for two letters before opening on its own
	case !force && r.Prefix == "" && !afterDot:
		m.ed.ClosePopup() // the word was deleted or ended
	case !force && len(r.Items) == 1 && strings.EqualFold(r.Items[0].Text, r.Prefix):
		m.ed.ClosePopup() // already complete
	default:
		items := make([]editor.PopupItem, len(r.Items))
		for i, it := range r.Items {
			items[i] = editor.PopupItem{Text: it.Text, Kind: it.Kind}
		}
		m.ed.OpenPopup(items, r.Start)
	}
	return tea.Batch(cmds...)
}

// acceptCompletion inserts the selected candidate. It reports false (and
// closes the list) when the word is already exactly the candidate, so
// Enter can start a new line instead.
func (m *Model) acceptCompletion() bool {
	it, ok := m.ed.PopupSelected()
	if !ok {
		return false
	}
	r := complete.Complete(m.ed.Lines(), m.ed.CursorRow(), m.ed.CursorCol(), newCatalog())
	text := complete.Insert(complete.Item{Text: it.Text, Kind: it.Kind}, r.Prefix)
	m.ed.ClosePopup()
	if text == r.Prefix {
		return false
	}
	m.ed.ReplaceWord(r.Start, text)
	return true
}

// ---- editing and viewing connections ----

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// parseYesNo reads a yes/no answer; empty keeps def.
func parseYesNo(v string, def bool) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "":
		return def, true
	case "y", "yes", "true", "on", "1":
		return true, true
	case "n", "no", "false", "off", "0":
		return false, true
	}
	return false, false
}

// editConnectionWizard asks for each field of connection i, pre-filled with
// its current value, and saves the config after the last answer. Esc at
// any question cancels without changing anything.
func (m *Model) editConnectionWizard(i int) {
	orig := m.cfg.Connections[i]
	c := orig
	yn := func(label string, def bool, set func(bool), next func() tea.Cmd) {
		m.ask(label, yesNo(def), false, func(v string) tea.Cmd {
			b, ok := parseYesNo(v, def)
			if !ok {
				m.setStatus(fmt.Sprintf("%q is not yes or no; connection not changed", v), true)
				return nil
			}
			set(b)
			return next()
		})
	}
	save := func() tea.Cmd {
		m.cfg.Connections[i] = c
		if err := m.cfg.Save(); err != nil {
			m.cfg.Connections[i] = orig
			m.setStatus("Saving config: "+err.Error(), true)
			return nil
		}
		msg := fmt.Sprintf("Connection %q saved to %s", c.Name, m.cfg.Path())
		for _, t := range m.tabs {
			if t.conn != nil && t.conn.Name == orig.Name {
				msg += ". Open tabs keep the old settings until you reconnect (Enter)."
				break
			}
		}
		m.setStatus(msg, false)
		return nil
	}
	m.ask("Connection name:", orig.Name, false, func(v string) tea.Cmd {
		c.Name = strings.TrimSpace(v)
		if c.Name == "" {
			m.setStatus("Name is required; connection not changed", true)
			return nil
		}
		for j, o := range m.cfg.Connections {
			if j != i && strings.EqualFold(o.Name, c.Name) {
				m.setStatus(fmt.Sprintf("A connection named %q already exists; connection not changed", o.Name), true)
				return nil
			}
		}
		m.ask("User:", orig.User, false, func(v string) tea.Cmd {
			c.User = strings.TrimSpace(v)
			m.ask("Connect string:", orig.ConnectString, false, func(v string) tea.Cmd {
				c.ConnectString = strings.TrimSpace(v)
				m.ask("New password (empty = keep the current one):", "", true, func(v string) tea.Cmd {
					askFlags := func() tea.Cmd {
						yn("Read-only? (yes/no):", orig.ReadOnly, func(b bool) { c.ReadOnly = b }, func() tea.Cmd {
							yn("Connect as SYSDBA? (yes/no):", orig.SysDBA, func(b bool) { c.SysDBA = b }, save)
							return nil
						})
						return nil
					}
					if v != "" { // a typed password replaces an env var setting
						c.Password, c.PasswordEnv = v, ""
						return askFlags()
					}
					m.ask("Password env var (empty = none):", orig.PasswordEnv, false, func(v string) tea.Cmd {
						c.PasswordEnv = strings.TrimSpace(v)
						return askFlags()
					})
					return nil
				})
				return nil
			})
			return nil
		})
		return nil
	})
}

// connectKind describes a connect string: TNS alias, Easy Connect or descriptor.
func connectKind(s string) string {
	switch {
	case strings.HasPrefix(strings.TrimSpace(s), "("):
		return "connect descriptor"
	case strings.ContainsAny(s, ":/"):
		return "Easy Connect"
	}
	return "TNS alias, from $TNS_ADMIN/tnsnames.ora"
}

// passwordSource says where the password comes from, never the password.
func passwordSource(c config.Connection) string {
	switch {
	case c.PasswordEnv != "":
		state := "not set"
		if _, ok := os.LookupEnv(c.PasswordEnv); ok {
			state = "set"
		}
		s := fmt.Sprintf("environment variable %s (%s)", c.PasswordEnv, state)
		if c.Password != "" {
			s += "; falls back to the password stored in the config file"
		}
		return s
	case c.Password != "":
		return "stored in the config file (hidden)"
	}
	return "none"
}

// connView shows the selected connection's settings.
func (m *Model) connView() string {
	c := m.cfg.Connections[m.connSel]
	var open []string
	for i, t := range m.tabs {
		if t.conn != nil && t.conn.Name == c.Name {
			open = append(open, fmt.Sprintf("tab %d", i+1))
		}
	}
	openIn := "not connected"
	if len(open) > 0 {
		openIn = strings.Join(open, ", ")
	}
	rows := [][2]string{
		{"Name", c.Name},
		{"User", c.User},
		{"Connect string", c.ConnectString + "  " + hintText.Render("("+connectKind(c.ConnectString)+")")},
		{"Password", passwordSource(c)},
		{"Read-only", yesNo(c.ReadOnly)},
		{"SYSDBA", yesNo(c.SysDBA)},
		{"Open in", openIn},
		{"Config file", m.cfg.Path()},
	}
	var lines []string
	for _, r := range rows {
		lines = append(lines, headerStyle.Render(fmt.Sprintf("%-14s", r[0]))+sepStyle.Render(" │ ")+r[1])
	}
	lines = append(lines, "", hintText.Render("e in the connections pane edits this connection."))
	return box("Connection "+c.Name+" — any key closes", strings.Join(lines, "\n"), m.w, m.h, true)
}

// ---- sessions (F10): save and load all SQL tabs ----

func (m *Model) openSessions() {
	if m.hist == nil {
		m.setStatus("Sessions are not available (no history database)", true)
		return
	}
	m.mode = modeSessions
	m.sessSel = 0
	m.reloadSessions()
}

func (m *Model) reloadSessions() {
	list, err := m.hist.Sessions()
	if err != nil {
		m.setStatus("Sessions: "+err.Error(), true)
	}
	m.sessList = list
	m.sessSel = min(m.sessSel, max(len(list)-1, 0))
}

func (m *Model) updateSessions(key string) tea.Cmd {
	switch key {
	case "esc", "ctrl+c", "q", m.firstKey("sessions"):
		m.mode = modeNormal
	case "up", "ctrl+p", "k":
		m.sessSel = max(m.sessSel-1, 0)
	case "down", "ctrl+n", "j":
		m.sessSel = min(m.sessSel+1, max(len(m.sessList)-1, 0))
	case "s", "ctrl+s":
		m.askSaveSession(modeSessions)
	case "enter":
		if len(m.sessList) > 0 {
			return m.askLoadSession(m.sessList[m.sessSel].Name)
		}
	case "d", "delete":
		if len(m.sessList) == 0 {
			return nil
		}
		name := m.sessList[m.sessSel].Name
		m.ask(fmt.Sprintf("Delete session %q? (y/N)", name), "", false, func(v string) tea.Cmd {
			m.mode = modeSessions
			if strings.EqualFold(strings.TrimSpace(v), "y") {
				if err := m.hist.DeleteSession(name); err != nil {
					m.setStatus(err.Error(), true)
				} else {
					m.setStatus("Deleted session "+name, false)
					if name == m.sessionName { // no longer a current session
						m.sessionName = ""
						m.layout()
					}
				}
				m.reloadSessions()
			}
			return nil
		})
	}
	return nil
}

// askSaveSession asks for a name and saves every tab under it; an empty
// name cancels and returns to mode back.
func (m *Model) askSaveSession(back mode) {
	def := m.sessionName
	if def == "" {
		def = time.Now().Format("2006-01-02 15:04")
	}
	m.ask("Save session as:", def, false, func(v string) tea.Cmd {
		name := strings.TrimSpace(v)
		if name == "" {
			m.mode = back
			return nil
		}
		save := func() tea.Cmd {
			if err := m.saveSession(name); err != nil {
				m.setStatus("Saving session: "+err.Error(), true)
			} else {
				m.setStatus(fmt.Sprintf("Session %q saved: %d tab(s)", name, len(m.tabs)), false)
			}
			return nil
		}
		if ok, _ := m.hist.SessionExists(name); ok {
			m.ask(fmt.Sprintf("Session %q exists. Overwrite? (y/N)", name), "", false, func(v string) tea.Cmd {
				if strings.EqualFold(strings.TrimSpace(v), "y") {
					return save()
				}
				m.setStatus("Session not saved", false)
				return nil
			})
			return nil
		}
		return save()
	})
}

// saveSession stores every tab: its connection, SQL text and cursor.
func (m *Model) saveSession(name string) error {
	var tabs []history.SessionTab
	for _, t := range m.tabs {
		st := history.SessionTab{SQL: t.ed.Text(), Row: t.ed.CursorRow(), Col: t.ed.CursorCol()}
		switch {
		case t.conn != nil:
			st.Connection = t.conn.Name
		case t.connecting:
			st.Connection = t.connectingTo
		}
		tabs = append(tabs, st)
	}
	if err := m.hist.SaveSession(name, m.tabIndex(m.tab), tabs); err != nil {
		return err
	}
	m.sessionName = name
	m.layout() // the top line with the session name may have appeared
	return nil
}

// askLoadSession loads a session, asking first when that would roll back
// open transactions or cancel running statements.
func (m *Model) askLoadSession(name string) tea.Cmd {
	var tx, running int
	for _, t := range m.tabs {
		if t.conn != nil && t.conn.InTransaction() {
			tx++
		}
		if t.running {
			running++
		}
	}
	if running > 0 {
		m.setStatus("A statement is running; wait for it or cancel it (Ctrl-C) before loading a session", true)
		return nil
	}
	if tx > 0 {
		m.ask(fmt.Sprintf("%d open transaction(s) will be rolled back. Load session %q? (y/N)", tx, name), "", false, func(v string) tea.Cmd {
			if strings.EqualFold(strings.TrimSpace(v), "y") {
				return m.loadSession(name)
			}
			m.mode = modeSessions
			return nil
		})
		return nil
	}
	return m.loadSession(name)
}

// loadSession replaces all tabs with the saved ones and reconnects them.
func (m *Model) loadSession(name string) tea.Cmd {
	se, err := m.hist.LoadSession(name)
	if err != nil {
		m.setStatus("Loading session: "+err.Error(), true)
		return nil
	}
	if len(se.Tabs) == 0 {
		m.setStatus("Session "+name+" has no tabs", true)
		return nil
	}
	m.CloseAll() // rolls back open transactions
	m.tabs = nil
	var cmds []tea.Cmd
	var missing []string
	for _, st := range se.Tabs {
		t := m.newTab()
		m.tab = t
		t.ed.SetText(st.SQL) // cursor at the top-left corner, scrolled to the top
		if st.Connection == "" {
			continue
		}
		if i := m.connIndex(st.Connection); i >= 0 {
			cmds = append(cmds, m.connect(i))
		} else {
			missing = append(missing, st.Connection)
			m.setStatus(fmt.Sprintf("Connection %q is not in the config; this tab is not connected", st.Connection), true)
		}
	}
	m.tab = m.tabs[min(max(se.Active, 0), len(m.tabs)-1)]
	m.mode = modeNormal
	m.focusMain()
	m.sessionName = name
	m.layout()
	msg := fmt.Sprintf("Session %q loaded: %d tab(s)", name, len(m.tabs))
	if len(missing) > 0 {
		msg += "; not in the config: " + strings.Join(missing, ", ")
	}
	m.setStatus(msg, len(missing) > 0)
	return tea.Batch(cmds...)
}

func (m *Model) sessionsView() string {
	iw := m.w - 2
	var lines []string
	for i, s := range m.sessList {
		conns := s.Connections
		if conns == "" {
			conns = "not connected"
		}
		line := fmt.Sprintf(" %-24s %s  %2d tab(s)  %s", ansi.Truncate(s.Name, 24, "…"), s.SavedAt.Format("2006-01-02 15:04"), s.Tabs, conns)
		line = ansi.Truncate(line, iw, "…")
		if i == m.sessSel {
			line = connSelStyle.Render(line + strings.Repeat(" ", max(iw-ansi.StringWidth(line), 0)))
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		lines = append(lines, hintText.Render(" No saved sessions. Press s to save the open tabs."))
	}
	title := fmt.Sprintf("Sessions (%d)", len(m.sessList))
	if m.sessionName != "" {
		title += "  current: " + m.sessionName
	}
	b := box(title, strings.Join(lines, "\n"), m.w, m.h-1, true)
	hint := " " + hintKey.Render("s / ^S") + hintText.Render(" save open tabs  ") + hintKey.Render("Enter") + hintText.Render(" load (replaces the open tabs)  ") +
		hintKey.Render("d") + hintText.Render(" delete  ") + hintKey.Render("Esc") + hintText.Render(" close")
	return b + "\n" + ansi.Truncate(hint, m.w, "")
}

// ---- saving the SQL panel to a file (^K D) ----

// askSaveSQL asks for a file name (offering the tab's last one) and saves
// the SQL panel's text to it, asking before replacing another existing file.
func (m *Model) askSaveSQL() {
	def := m.file
	if def == "" && m.ddlName != "" { // "PACKAGE TESTPKG" -> testpkg.sql
		f := strings.Fields(m.ddlName)
		def = strings.ToLower(f[len(f)-1]) + ".sql"
	}
	if def == "" {
		def = "query.sql"
	}
	m.askFile("Save SQL to file:", def, func(v string) tea.Cmd {
		name := strings.TrimSpace(v)
		if name == "" {
			return nil
		}
		path := expandHome(name)
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
		if _, err := os.Stat(path); err == nil && path != m.file {
			m.ask(path+" exists. Overwrite? (y/N)", "", false, func(v string) tea.Cmd {
				if strings.EqualFold(strings.TrimSpace(v), "y") {
					m.saveSQL(path)
				} else {
					m.setStatus("Not saved", false)
				}
				return nil
			})
			return nil
		}
		m.saveSQL(path)
		return nil
	})
}

// saveSQL writes the SQL panel's text to path (with a final newline).
func (m *Model) saveSQL(path string) {
	text := m.ed.Text()
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		m.setStatus("Saving SQL: "+err.Error(), true)
		return
	}
	m.file = path
	m.setStatus(fmt.Sprintf("Saved %d line(s) to %s", len(m.ed.Lines()), path), false)
}

// ---- mouse selection and the clipboard ----

// dragState is a left-button drag that started in the editor or results.
type dragState struct {
	active   bool
	moved    bool
	pane     focus
	row, col int // start: buffer position (editor) or row/line index (results)
}

// dragTo extends the selection to the pointer at screen cell x, y.
func (m *Model) dragTo(x, y int) tea.Cmd {
	if !m.drag.active || m.mode != modeNormal {
		return nil
	}
	cw := m.connWidth()
	sqlH, _ := m.paneHeights()
	y -= m.tabBarH()
	switch m.drag.pane {
	case focusEditor:
		r, c := m.ed.PosAt(max(x-cw-1, 0), min(max(y-1, 0), max(sqlH-3, 0)))
		if r == m.drag.row && c == m.drag.col && !m.drag.moved {
			return nil
		}
		m.drag.moved = true
		m.ed.SetBlock(m.drag.row, m.drag.col, r, c)
		m.ed.SetCursor(r, c)
		m.mouseBlock = true
	case focusResults:
		i, ok := m.res.indexAt(y - sqlH - 1)
		if !ok {
			return nil
		}
		m.drag.moved = true
		m.res.rangeOn, m.res.rangeA, m.res.rangeB = true, m.drag.row, i
		if !m.res.showText() {
			m.res.row = i
			m.res.clampRow()
		}
	}
	return nil
}

// dragEnd finishes a drag: the selected text is copied to the clipboard.
func (m *Model) dragEnd() tea.Cmd {
	d := m.drag
	m.drag = dragState{}
	if !d.active || !d.moved {
		return nil
	}
	var text, what string
	switch d.pane {
	case focusEditor:
		text = m.ed.BlockText()
		what = fmt.Sprintf("%d character(s)", len([]rune(text)))
	case focusResults:
		var n int
		text, n = m.res.rangeText()
		what = fmt.Sprintf("%d row(s)", n)
		if m.res.showText() {
			what = fmt.Sprintf("%d line(s)", n)
		}
	}
	if text == "" {
		return nil
	}
	m.setStatus("Copied "+what+" to the clipboard", false)
	return copyToClipboard(text)
}

// copyToClipboard copies text with the terminal's OSC 52 sequence (works in
// most terminals, also over SSH and in tmux) and with the system clipboard.
func copyToClipboard(text string) tea.Cmd {
	return tea.Batch(tea.SetClipboard(text), func() tea.Msg {
		defer func() { _ = recover() }() // a failing clipboard tool must not end sqlcli
		systemCopy(text)
		return nil
	})
}

// maxLoadSize is the largest file ^K I loads into a SQL panel.
const maxLoadSize = 10 << 20

// askLoadSQL asks for a file and replaces the SQL panel's text with it
// (^_ undoes). The file becomes the tab's file, so ^K D saves back to it.
func (m *Model) askLoadSQL() {
	m.askFile("Load file into this SQL panel:", m.file, func(v string) tea.Cmd {
		name := strings.TrimSpace(v)
		if name == "" {
			return nil
		}
		path := expandHome(name)
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
		text, err := readTextFile(path)
		if err != nil {
			m.setStatus("Loading "+name+": "+err.Error(), true)
			return nil
		}
		m.focusEditor()
		m.ed.ClosePopup()
		m.ed.SetText(strings.TrimSuffix(text, "\n")) // cursor at the top-left corner
		m.mouseBlock = false
		m.file = path
		m.setStatus(fmt.Sprintf("Loaded %d line(s) from %s (^_ undoes)", len(m.ed.Lines()), path), false)
		return nil
	})
}

// readTextFile reads a text file, refusing directories, binary files and
// files larger than maxLoadSize.
func readTextFile(path string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", errors.New("no such file")
		}
		return "", err
	}
	if st.IsDir() {
		return "", errors.New("it is a directory")
	}
	if st.Size() > maxLoadSize {
		return "", fmt.Errorf("file is larger than %d MB", maxLoadSize>>20)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(b) {
		return "", errors.New("not a text file")
	}
	return string(b), nil
}

// ---- file-name completion in prompts ----

// completeFileName completes the prompt input as a path: one match is
// completed fully (directories get a "/"), several are completed to their
// common prefix and listed in the status line; Tab again cycles through them.
func (m *Model) completeFileName() {
	p := &m.prompt
	if len(p.cycle) > 0 {
		p.input = []rune(p.cycleDir + p.cycle[p.cycleIdx%len(p.cycle)])
		p.cycleIdx++
		p.cur = len(p.input)
		return
	}
	in := string(p.input)
	dir, matches := matchFiles(in)
	switch len(matches) {
	case 0:
		m.setStatus("No matching files", true)
	case 1:
		p.input = []rune(dir + matches[0])
		m.setStatus("", false)
	default:
		common := dir + commonPrefix(matches)
		m.setStatus(fileList(matches), false)
		p.cycleDir, p.cycle, p.cycleIdx = dir, matches, 0
		if common != in {
			p.input = []rune(common) // the next Tab starts cycling
		} else {
			p.input = []rune(dir + matches[0])
			p.cycleIdx = 1
		}
	}
	p.cur = len(p.input)
}

// matchFiles lists the entries matching the last path element of in. It
// returns the directory part of in (as typed, e.g. "~/sql/") and the
// matching names, sorted, directories with a trailing "/".
func matchFiles(in string) (string, []string) {
	dir, base := "", in
	if i := strings.LastIndexAny(in, pathSeps); i >= 0 {
		dir, base = in[:i+1], in[i+1:]
	}
	listDir := expandHome(dir)
	if dir == "~" || listDir == "" {
		listDir = "."
	}
	ents, err := os.ReadDir(listDir)
	if err != nil {
		return dir, nil
	}
	var out []string
	for _, e := range ents {
		name := e.Name()
		if !hasNamePrefix(name, base) || (strings.HasPrefix(name, ".") && !strings.HasPrefix(base, ".")) {
			continue
		}
		isDir := e.IsDir()
		if e.Type()&os.ModeSymlink != 0 { // follow links to directories
			if st, err := os.Stat(filepath.Join(listDir, name)); err == nil {
				isDir = st.IsDir()
			}
		}
		if isDir {
			name += "/"
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return dir, out
}

// pathSeps are the characters that separate path elements: "/", and on
// Windows also "\".
var pathSeps = "/" + string(filepath.Separator)

// hasNamePrefix compares file names as the system does: ignoring case on
// Windows.
func hasNamePrefix(name, prefix string) bool {
	if runtime.GOOS == "windows" {
		return len(name) >= len(prefix) && strings.EqualFold(name[:len(prefix)], prefix)
	}
	return strings.HasPrefix(name, prefix)
}

func commonPrefix(names []string) string {
	p := names[0]
	for _, n := range names[1:] {
		for !strings.HasPrefix(n, p) {
			p = p[:len(p)-1]
		}
	}
	return p
}

// fileList shows matches in the status line (Tab cycles through them).
func fileList(names []string) string {
	const show = 12
	s := strings.Join(names[:min(len(names), show)], "  ")
	if len(names) > show {
		s += fmt.Sprintf("  … (%d more)", len(names)-show)
	}
	return s + "   (Tab: next)"
}

// blockFromOtherTab copies (or moves) the most recently marked block of
// another tab to the cursor, like JOE's ^K C / ^K M across windows. The
// copied text becomes the marked block.
func (m *Model) blockFromOtherTab(move bool) {
	var src *tab
	for _, t := range m.tabs {
		if t != m.tab && t.ed.HasBlock() && (src == nil || t.ed.BlockStamp() > src.ed.BlockStamp()) {
			src = t
		}
	}
	if src == nil {
		m.setStatus("No block (mark one with ^K B and ^K K)", true)
		return
	}
	text := src.ed.BlockText()
	m.ed.InsertBlock(text)
	m.mouseBlock = false
	if move {
		src.ed.DeleteBlock()
	} else {
		src.ed.ClearBlock() // one block at a time: it is now the copy
	}
	verb := "Copied"
	if move {
		verb = "Moved"
	}
	m.setStatus(fmt.Sprintf("%s %d line(s) from tab %d", verb, strings.Count(text, "\n")+1, m.tabIndex(src)+1), false)
}

// ---- moving between panels ----

// panelOrder is the Tab order of the panels (Shift-Tab goes backwards).
var panelOrder = []focus{focusConns, focusTree, focusResults, focusEditor}

func (m *Model) panelVisible(f focus) bool {
	switch f {
	case focusConns, focusTree:
		return m.showConns
	case focusResults:
		return m.showResults
	case focusEditor:
		return m.showSQL
	}
	return false
}

// cyclePanel moves to the next (dir 1) or previous (dir -1) visible panel.
func (m *Model) cyclePanel(dir int) {
	i := 0
	for j, f := range panelOrder {
		if f == m.focus {
			i = j
		}
	}
	for k := 1; k <= len(panelOrder); k++ {
		f := panelOrder[((i+dir*k)%len(panelOrder)+len(panelOrder))%len(panelOrder)]
		if m.panelVisible(f) {
			m.jumpTo(f)
			return
		}
	}
}

// jumpTo focuses a panel, showing it if it's hidden.
func (m *Model) jumpTo(f focus) {
	switch f {
	case focusConns, focusTree:
		if !m.showConns {
			m.showConns = true
			m.layout()
		}
	case focusResults:
		if !m.showResults {
			m.showResults = true
			m.layout()
		}
	case focusEditor:
		m.focusEditor()
		return
	}
	m.ed.ClosePopup()
	m.focus = f
}

// jumpDirection moves to the panel left / right / up / down of the focused
// one (Ctrl-arrows): connections and object tree on the left, SQL editor
// and results on the right. Ctrl-→ from either left panel goes to the SQL
// editor, Ctrl-← from either right panel to the object tree.
func (m *Model) jumpDirection(dir string) {
	next := map[focus]map[string]focus{
		focusConns:   {"right": focusEditor, "down": focusTree},
		focusTree:    {"right": focusEditor, "up": focusConns},
		focusEditor:  {"left": focusTree, "down": focusResults},
		focusResults: {"left": focusTree, "up": focusEditor},
	}
	if f, ok := next[m.focus][dir]; ok {
		m.jumpTo(f)
	}
}

// globalKey translates a pressed key for the global commands: a key the
// config ([keys]) gives to an action becomes the action's default key; a
// default key the config took away becomes "" (no global command).
func (m *Model) globalKey(key string) string {
	if k, ok := m.keymap[key]; ok {
		return k
	}
	return key
}

// firstKey is the first key of an action (as configured, or the default).
func (m *Model) firstKey(action string) string { return m.cfg.KeysFor(action)[0] }

// keyLabel is the label of an action's first key for hints ("F5", "^S").
func (m *Model) keyLabel(action string) string { return config.KeyLabel(m.firstKey(action)) }

// keyHints are the keys shown on the bottom line: those of the focused
// panel, or the general ones in the editor.
func (m *Model) keyHints() [][2]string {
	switch m.focus {
	case focusConns:
		return [][2]string{{"Enter", "connect"}, {"a", "add"}, {"e", "edit"}, {"v", "view"}, {"d", "delete"},
			{"Tab", "tree"}, {"Esc", "editor"}, {m.keyLabel("connections"), "hide"}, {m.keyLabel("help"), "help"}}
	case focusTree:
		return [][2]string{{"Enter", "open"}, {"←", "close"}, {"/", "filter"}, {"F", "find code"}, {"x", "no filter"}, {"C", "collapse"}, {"i", "insert"}, {"d", "desc"}, {"s", "select"}, {"e", "edit"}, {"I", "import"},
			{"^D", "ddl"}, {"c", "compile"}, {"r", "reload"}, {"Tab", "results"}, {"Esc", "editor"}, {m.keyLabel("help"), "help"}}
	case focusResults:
		if m.res.showText() {
			h := [][2]string{{"↑↓ PgUp PgDn", "scroll"}, {"←→", "sideways"}}
			if m.res.canToggle() {
				h = append(h, [2]string{"o", "grid"})
			}
			return append(h, [2]string{"Tab", "editor"}, [2]string{"Esc", "editor"}, [2]string{m.keyLabel("help"), "help"})
		}
		if m.res.blockSticky {
			return [][2]string{{"arrows", "extend"}, {"c", "copy cells"}, {"C", "copy with header"}, {"v/Esc", "unselect"}, {m.keyLabel("help"), "help"}}
		}
		if m.res.blockOn {
			return [][2]string{{"Shift-arrows", "extend"}, {"c", "copy cells"}, {"C", "copy with header"}, {"Esc", "unselect"}, {m.keyLabel("help"), "help"}}
		}
		h := [][2]string{{"↑↓", "rows"}, {"←→", "columns"}, {"Shift-arrows/v", "select"}, {"Enter", "record"}, {"u", "edit"}, {"i", "insert"}, {"d", "delete"}, {"e", "export"}, {"c/C", "copy cell/row"}, {"End", "all rows"}}
		if m.res.canToggle() {
			h = append(h, [2]string{"o", "output"})
		}
		return append(h, [2]string{"Tab", "editor"}, [2]string{m.keyLabel("rollback") + "/" + m.keyLabel("commit"), "rollback/commit"}, [2]string{m.keyLabel("help"), "help"})
	}
	return [][2]string{{m.keyLabel("help"), "help"}, {m.keyLabel("connections"), "conns"}, {m.keyLabel("results"), "results"},
		{m.keyLabel("sql"), "sql"}, {m.keyLabel("run"), "run"}, {m.keyLabel("history"), "history"}, {m.keyLabel("run_all"), "run all"},
		{m.keyLabel("rollback"), "rollback"}, {m.keyLabel("commit"), "commit"}, {m.keyLabel("sessions"), "sessions"}, {m.keyLabel("explain"), "plan"}, {"^K D/I", "save/load sql"}, {"^K O/N/P/Q", "tabs"}, {"^K X", "quit"}}
}

// ---- editing cells of the results grid (u) ----

type editReadyMsg struct {
	tab, row, col       int
	owner, table, colTy string
	rowid, current      string
	err                 error
}

type cellUpdatedMsg struct {
	tab, row, col int
	value         string
	err           error
}

// editTarget checks that the current cell can be edited and returns the
// table, the ROWID column and the column name.
func (m *Model) editTarget() (complete.TableRef, int, string, error) {
	r := m.res.res
	if m.res.showText() || r == nil || len(r.Rows) == 0 {
		return complete.TableRef{}, 0, "", errors.New("no row to edit: run a query first")
	}
	if m.conn == nil {
		return complete.TableRef{}, 0, "", errors.New("not connected")
	}
	if m.conn.ReadOnly {
		return complete.TableRef{}, 0, "", fmt.Errorf("connection %q is read-only", m.conn.Name)
	}
	table, ri, err := resultTable(r)
	if err != nil {
		return complete.TableRef{}, 0, "", err
	}
	if ri < 0 {
		return complete.TableRef{}, 0, "", fmt.Errorf("to edit, the query needs the ROWID: select rowid, t.* from %s t", strings.ToLower(table.Name))
	}
	if m.res.selCol == ri {
		return complete.TableRef{}, 0, "", errors.New("the ROWID can't be edited")
	}
	return table, ri, r.Columns[m.res.selCol], nil
}

// startCellEdit looks up the column type, then asks for the new value.
func (m *Model) startCellEdit() tea.Cmd {
	if m.running {
		m.setStatus("Wait for the running statement (Ctrl-C cancels it)", true)
		return nil
	}
	table, ri, col, err := m.editTarget()
	if err != nil {
		m.setStatus(err.Error(), true)
		return nil
	}
	row, ci := m.res.row, m.res.selCol
	rowid, current := m.res.res.Rows[row][ri], m.res.res.Rows[row][ci]
	conn, id := m.conn, m.id
	return func() tea.Msg {
		typ, err := conn.ColumnType(context.Background(), table.Owner, table.Name, strings.ToUpper(col))
		return editReadyMsg{tab: id, row: row, col: ci, owner: table.Owner, table: table.Name, colTy: typ,
			rowid: rowid, current: current, err: err}
	}
}

func (m *Model) askCellValue(msg editReadyMsg) tea.Cmd {
	if msg.err != nil {
		m.setStatus(db.CleanError(msg.err), true)
		return nil
	}
	col := m.res.res.Columns[msg.col]
	cur := msg.current
	if cur == db.Null {
		cur = ""
	}
	save := func(v string) tea.Cmd {
		if v == cur && msg.current != db.Null {
			m.setStatus("Not changed", false)
			return nil
		}
		conn, id := m.conn, m.id
		m.setStatus("Updating "+col+"...", false)
		return func() tea.Msg {
			err := conn.UpdateCell(context.Background(), msg.owner, msg.table, strings.ToUpper(col), msg.colTy, v, v == "", msg.rowid)
			shown := v
			if v == "" {
				shown = db.Null
			}
			return cellUpdatedMsg{tab: id, row: msg.row, col: msg.col, value: shown, err: err}
		}
	}
	if isLongText(msg.colTy) || m.mode == modeRecord { // CLOB, or from the record view: in the text editor panel
		m.openTextEdit(fmt.Sprintf("%s.%s (%s) — empty = NULL", msg.table, col, strings.ToLower(msg.colTy)), cur, textFileName(msg.table, col), save)
		return nil
	}
	m.ask(fmt.Sprintf("%s (%s, empty = NULL):", col, strings.ToLower(msg.colTy)), cur, false, save)
	return nil
}

func (m *Model) cellUpdated(msg cellUpdatedMsg) {
	if msg.err != nil {
		m.setStatus(db.CleanError(msg.err), true)
		return
	}
	r := m.res.res
	if r == nil || msg.row >= len(r.Rows) {
		return
	}
	m.res.setCell(msg.row, msg.col, msg.value)
	m.setStatus(fmt.Sprintf("%s updated (%s)", r.Columns[msg.col], m.txHint()), false)
}

// resultTable returns the one table a result comes from and the index of
// its ROWID column (-1 if there is none).
func resultTable(r *db.Result) (complete.TableRef, int, error) {
	ri := -1
	for i, c := range r.Columns {
		if strings.EqualFold(c, "ROWID") {
			ri = i
		}
	}
	tables := map[complete.TableRef]bool{}
	for _, t := range complete.TableRefs(r.SQL) {
		tables[t] = true
	}
	if len(tables) != 1 {
		return complete.TableRef{}, ri, errors.New("editing works on a query of one table")
	}
	var table complete.TableRef
	for t := range tables {
		table = t
	}
	return table, ri, nil
}

// keepFieldVisible scrolls the record view so the field cursor is shown.
func (m *Model) keepFieldVisible() {
	r := m.res.res
	line := 0
	for i := 0; i < m.res.selCol && i < len(r.Columns); i++ {
		line += len(valueLines(r.Rows[m.res.row][i]))
	}
	vis := max(m.h-3, 1)
	if line < m.recTop {
		m.recTop = line
	}
	if line >= m.recTop+vis {
		m.recTop = line - vis + 1
	}
}

// ---- inserting and deleting rows (i, d) ----

type insertReadyMsg struct {
	tab         int
	table       complete.TableRef
	cols, types []string // the result's table columns, in result order
	rowidCol    int
	at          int // grid index for the new row
	err         error
}

type rowInsertedMsg struct {
	tab, at  int
	cols     []string
	values   []string
	rowid    string
	rowidCol int
	err      error
}

type rowDeletedMsg struct {
	tab, row int
	err      error
}

// startInsert looks up the column types, then asks for the values.
func (m *Model) startInsert() tea.Cmd {
	r := m.res.res
	switch {
	case m.running:
		m.setStatus("Wait for the running statement (Ctrl-C cancels it)", true)
		return nil
	case m.res.showText() || r == nil:
		m.setStatus("no result to insert into: run a query first", true)
		return nil
	case m.conn == nil:
		m.setStatus("not connected", true)
		return nil
	case m.conn.ReadOnly:
		m.setStatus(fmt.Sprintf("connection %q is read-only", m.conn.Name), true)
		return nil
	}
	table, ri, err := resultTable(r)
	if err != nil {
		m.setStatus(err.Error(), true)
		return nil
	}
	conn, id, at := m.conn, m.id, min(m.res.row+1, len(r.Rows))
	cols := append([]string{}, r.Columns...)
	return func() tea.Msg {
		types, err := conn.ColumnTypes(context.Background(), table.Owner, table.Name)
		msg := insertReadyMsg{tab: id, table: table, rowidCol: ri, at: at, err: err}
		for i, c := range cols {
			if t, ok := types[strings.ToUpper(c)]; ok && i != ri {
				msg.cols = append(msg.cols, strings.ToUpper(c))
				msg.types = append(msg.types, t)
			}
		}
		return msg
	}
}

// askInsertValues asks for the value of column k, then the next one, and
// inserts the row after the last.
func (m *Model) askInsertValues(msg insertReadyMsg, k int, values []string) tea.Cmd {
	if msg.err != nil {
		m.setStatus(db.CleanError(msg.err), true)
		return nil
	}
	if len(msg.cols) == 0 {
		m.setStatus("none of the result's columns is a column of "+msg.table.Name, true)
		return nil
	}
	label := fmt.Sprintf("New row: %s (%s, empty = NULL) [%d/%d]:", msg.cols[k], strings.ToLower(msg.types[k]), k+1, len(msg.cols))
	next := func(v string) tea.Cmd {
		values := append(append([]string{}, values...), v)
		if k+1 < len(msg.cols) {
			return m.askInsertValues(msg, k+1, values)
		}
		conn, id := m.conn, m.id
		m.setStatus("Inserting...", false)
		return func() tea.Msg {
			rowid, err := conn.InsertRow(context.Background(), msg.table.Owner, msg.table.Name, msg.cols, msg.types, values)
			return rowInsertedMsg{tab: id, at: msg.at, cols: msg.cols, values: values, rowid: rowid, rowidCol: msg.rowidCol, err: err}
		}
	}
	if isLongText(msg.types[k]) { // CLOB: in the text editor panel
		m.openTextEdit(strings.TrimSuffix(label, ":"), "", textFileName(msg.table.Name, msg.cols[k]), next)
		return nil
	}
	m.ask(label, "", false, next)
	return nil
}

func (m *Model) rowInserted(msg rowInsertedMsg) {
	if msg.err != nil {
		m.setStatus(db.CleanError(msg.err), true)
		return
	}
	r := m.res.res
	if r == nil {
		return
	}
	row := make([]string, len(r.Columns))
	for i, c := range r.Columns {
		row[i] = db.Null
		for k, col := range msg.cols {
			if strings.EqualFold(c, col) && msg.values[k] != "" {
				row[i] = msg.values[k]
			}
		}
	}
	if msg.rowidCol >= 0 {
		row[msg.rowidCol] = msg.rowid
	}
	m.res.insertRow(msg.at, row)
	m.setStatus("1 row inserted ("+m.txHint()+")", false)
}

// startDelete asks for confirmation and deletes the current row.
func (m *Model) startDelete() tea.Cmd {
	if m.running {
		m.setStatus("Wait for the running statement (Ctrl-C cancels it)", true)
		return nil
	}
	r := m.res.res
	if m.res.showText() || r == nil || len(r.Rows) == 0 {
		m.setStatus("no row to delete: run a query first", true)
		return nil
	}
	if m.conn == nil || m.conn.ReadOnly {
		m.setStatus("not connected, or the connection is read-only", true)
		return nil
	}
	table, ri, err := resultTable(r)
	if err == nil && ri < 0 {
		err = fmt.Errorf("to delete, the query needs the ROWID: select rowid, t.* from %s t", strings.ToLower(table.Name))
	}
	if err != nil {
		m.setStatus(err.Error(), true)
		return nil
	}
	row := m.res.row
	rowid := r.Rows[row][ri]
	m.ask(fmt.Sprintf("Delete row %d from %s? (y/N)", row+1, table.Name), "", false, func(v string) tea.Cmd {
		if !strings.EqualFold(strings.TrimSpace(v), "y") {
			m.setStatus("Not deleted", false)
			return nil
		}
		conn, id := m.conn, m.id
		return func() tea.Msg {
			err := conn.DeleteRow(context.Background(), table.Owner, table.Name, rowid)
			return rowDeletedMsg{tab: id, row: row, err: err}
		}
	})
	return nil
}

func (m *Model) rowDeleted(msg rowDeletedMsg) {
	if msg.err != nil {
		m.setStatus(db.CleanError(msg.err), true)
		return
	}
	if r := m.res.res; r != nil && msg.row < len(r.Rows) {
		m.res.deleteRow(msg.row)
		if len(r.Rows) == 0 && m.mode == modeRecord {
			m.mode = modeNormal
		}
	}
	m.setStatus("1 row deleted ("+m.txHint()+")", false)
}

func (m *Model) txHint() string {
	if m.cfg.Query.AutoCommit {
		return "committed"
	}
	return "F9 commits, F8 rolls back"
}
