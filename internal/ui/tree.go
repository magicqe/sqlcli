package ui

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"sqlcli/internal/db"
)

// The object tree (bottom of the connections panel) shows the current
// tab's schema: object groups, objects, and columns / package members.

// treeGroups is the order of the groups and their titles.
var treeGroups = []struct{ typ, title string }{
	{"TABLE", "Tables"}, {"VIEW", "Views"}, {"MATERIALIZED VIEW", "Materialized views"},
	{"PACKAGE", "Packages"}, {"PROCEDURE", "Procedures"}, {"FUNCTION", "Functions"},
	{"TYPE", "Types"}, {"SEQUENCE", "Sequences"}, {"SYNONYM", "Synonyms"},
	{"TRIGGER", "Triggers"}, {"INDEX", "Indexes"},
	{"JAVA SOURCE", "Java sources"}, {"JAVA CLASS", "Java classes"}, {"JAVA RESOURCE", "Java resources"},
	{"DATABASE LINK", "Database links"},
}

// groupTitle is the tree title of an object type without a fixed group:
// "QUEUE" -> "Queues", "JAVA DATA" -> "Java data".
func groupTitle(typ string) string {
	t := strings.ToLower(typ)
	t = strings.ToUpper(t[:1]) + t[1:]
	switch {
	case strings.HasSuffix(t, "s"), strings.HasSuffix(t, "data"):
		return t
	case strings.HasSuffix(t, "x"), strings.HasSuffix(t, "ch"), strings.HasSuffix(t, "sh"):
		return t + "es"
	case strings.HasSuffix(t, "y") && !strings.HasSuffix(t, "ey") && !strings.HasSuffix(t, "ay"):
		return t[:len(t)-1] + "ies"
	}
	return t + "s"
}

type treeNode struct {
	label    string // shown text (an object's or column's name)
	extra    string // dim text after the label (column type, member kind)
	objType  string // object type for objects and groups
	name     string // object name ("" for groups and children)
	parent   *treeNode
	children []*treeNode
	open     bool
	loading  bool
	loaded   bool
	invalid  bool
}

// expandable reports whether a node has (or can load) children.
func (n *treeNode) expandable() bool {
	if n.name == "" {
		return n.parent == nil // a group
	}
	switch n.objType {
	case "TABLE", "VIEW", "MATERIALIZED VIEW", "PACKAGE":
		return n.parent != nil && n.parent.parent == nil // an object, not a child
	}
	return false
}

// objTree is the tree of one connection's schema.
type objTree struct {
	groups  []*treeNode
	loading bool
	err     string
	sel     int // index into visible()
	top     int
	filter  string          // object name filter ("" = all objects)
	match   *regexp.Regexp  // the compiled filter
	restore *treeState      // what was open and selected before a reload
	code    string          // definition search (F) that filters the tree ("" = none)
	codeObj map[string]bool // objKey of the objects whose source contains code
}

// setCodeFilter shows only the objects of a definition search (F): objs
// are [type, name]; an empty text removes the filter.
func (t *objTree) setCodeFilter(text string, objs [][2]string) {
	t.code, t.codeObj = text, nil
	if text != "" {
		t.codeObj = map[string]bool{}
		for _, o := range objs {
			t.codeObj[objKey(o[0], o[1])] = true
		}
	}
	t.setFilter(t.filter) // opens the groups with matches, selects the first one
}

// filtered reports whether a filter (name or definition search) is on.
func (t *objTree) filtered() bool { return t.match != nil || t.codeObj != nil }

// treeState is what a reload keeps: the open groups and objects and the
// selected node.
type treeState struct {
	groups  map[string]bool // object types of open groups
	objects map[string]bool // type + "\x00" + name of open objects
	selTyp  string          // the selected group's type, or the selected object's
	selName string          // the selected object ("" for a group)
}

func objKey(typ, name string) string { return typ + "\x00" + name }

// state records what is open and selected.
func (t *objTree) state() *treeState {
	st := &treeState{groups: map[string]bool{}, objects: map[string]bool{}}
	for _, g := range t.groups {
		if g.open {
			st.groups[g.objType] = true
		}
		for _, n := range g.children {
			if n.open {
				st.objects[objKey(n.objType, n.name)] = true
			}
		}
	}
	if n := t.selected(); n != nil {
		if obj := treeObject(n); obj != nil { // an object, or the object of a column / member
			st.selTyp, st.selName = obj.objType, obj.name
		} else {
			st.selTyp = n.objType
		}
	}
	return st
}

// setFilter sets the object name filter: a case-insensitive part of the
// name, where * and % match any text. Groups with matches open; the first
// matching object is selected.
func (t *objTree) setFilter(f string) {
	f = strings.TrimSpace(f)
	t.filter, t.match = f, nil
	if f != "" {
		pat := regexp.QuoteMeta(f)
		pat = strings.NewReplacer(`\*`, ".*", "%", ".*").Replace(pat)
		t.match = regexp.MustCompile("(?i)" + pat)
	}
	if t.filtered() {
		for _, g := range t.groups {
			g.open = t.count(g) > 0
		}
	}
	nodes, _ := t.visible()
	t.sel, t.top = 0, 0
	for i, n := range nodes {
		if n.name != "" { // the first object
			t.sel = i
			break
		}
	}
}

// selectNode selects n if it is shown (else keeps the selection in range).
func (t *objTree) selectNode(n *treeNode) {
	nodes, _ := t.visible()
	for i, x := range nodes {
		if x == n {
			t.sel = i
			return
		}
	}
	t.sel = min(max(t.sel, 0), max(len(nodes)-1, 0))
}

// shows reports whether an object passes the filter.
func (t *objTree) shows(n *treeNode) bool {
	if n.name == "" {
		return true
	}
	if t.codeObj != nil && !t.codeObj[objKey(n.objType, n.name)] {
		return false
	}
	return t.match == nil || t.match.MatchString(n.name)
}

// count is the number of a group's objects that pass the filter.
func (t *objTree) count(g *treeNode) int {
	c := 0
	for _, n := range g.children {
		if t.shows(n) {
			c++
		}
	}
	return c
}

// visible returns the nodes shown, in order, with their depth.
func (t *objTree) visible() ([]*treeNode, []int) {
	var nodes []*treeNode
	var depth []int
	var walk func(ns []*treeNode, d int)
	walk = func(ns []*treeNode, d int) {
		for _, n := range ns {
			if d == 0 && t.filtered() && t.count(n) == 0 || d == 1 && !t.shows(n) {
				continue // filtered out (a group with no matching objects, or an object)
			}
			nodes = append(nodes, n)
			depth = append(depth, d)
			if n.open {
				walk(n.children, d+1)
			}
		}
	}
	walk(t.groups, 0)
	return nodes, depth
}

func (t *objTree) selected() *treeNode {
	nodes, _ := t.visible()
	if t.sel < 0 || t.sel >= len(nodes) {
		return nil
	}
	return nodes[t.sel]
}

// ---- loading ----

type treeObjectsMsg struct {
	conn string
	objs []db.SchemaObject
	err  error
}

type treeChildrenMsg struct {
	conn, objType, name string
	children            []*treeNode
	err                 error
}

// tree returns the object tree of the active tab's connection, or nil.
func (m *Model) tree() *objTree {
	if m.conn == nil || m.trees == nil {
		return nil
	}
	return m.trees[m.conn.Name]
}

// loadTree loads the active connection's schema objects in the background
// (reload: again, keeping nothing).
func (m *Model) loadTree(reload bool) tea.Cmd {
	if m.conn == nil {
		return nil
	}
	if m.trees == nil {
		m.trees = map[string]*objTree{}
	}
	name := m.conn.Name
	t := m.trees[name]
	if t != nil && !reload && (t.loading || t.groups != nil) {
		return nil
	}
	if t == nil || reload {
		old := t
		t = &objTree{}
		if old != nil {
			t.sel, t.top, t.filter, t.match = old.sel, old.top, old.filter, old.match
			t.code, t.codeObj = old.code, old.codeObj
			t.groups = old.groups // shown until the new objects arrive
			t.restore = old.restore
			if old.groups != nil {
				t.restore = old.state()
			}
		}
		m.trees[name] = t
	}
	t.loading = true
	conn := m.conn
	return func() tea.Msg {
		objs, err := conn.SchemaObjects(context.Background())
		return treeObjectsMsg{conn: name, objs: objs, err: err}
	}
}

func (m *Model) treeObjectsLoaded(msg treeObjectsMsg) tea.Cmd {
	t := m.trees[msg.conn]
	if t == nil {
		return nil
	}
	t.loading = false
	if msg.err != nil {
		t.err = db.CleanError(msg.err)
		return nil
	}
	byType := map[string][]db.SchemaObject{}
	for _, o := range msg.objs {
		byType[o.Type] = append(byType[o.Type], o)
	}
	t.groups = []*treeNode{}
	groups := append([]struct{ typ, title string }{}, treeGroups...)
	known := map[string]bool{}
	for _, g := range treeGroups {
		known[g.typ] = true
	}
	var other []string // types without a fixed group, after the others
	for typ := range byType {
		if !known[typ] {
			other = append(other, typ)
		}
	}
	sort.Strings(other)
	for _, typ := range other {
		groups = append(groups, struct{ typ, title string }{typ, groupTitle(typ)})
	}
	for _, g := range groups {
		objs := byType[g.typ]
		if len(objs) == 0 {
			continue
		}
		gn := &treeNode{label: g.title, extra: fmt.Sprint(len(objs)), objType: g.typ}
		for _, o := range objs {
			gn.children = append(gn.children, &treeNode{label: o.Name, objType: o.Type, name: o.Name, parent: gn, invalid: !o.Valid})
		}
		if t.filtered() {
			gn.open = t.count(gn) > 0
		}
		t.groups = append(t.groups, gn)
	}
	cmd := m.restoreTree(t, msg.conn)
	nodes, _ := t.visible()
	t.sel = min(t.sel, max(len(nodes)-1, 0))
	return cmd
}

// restoreTree reopens, after a reload, the groups and objects that were
// open and selects the node that was selected. Open objects load their
// columns / members again when the tree belongs to the active connection.
func (m *Model) restoreTree(t *objTree, conn string) tea.Cmd {
	st := t.restore
	t.restore = nil
	if st == nil {
		return nil
	}
	var cmds []tea.Cmd
	var sel *treeNode
	for _, g := range t.groups {
		if st.groups[g.objType] {
			g.open = true
		}
		if st.selName == "" && g.objType == st.selTyp {
			sel = g
		}
		for _, n := range g.children {
			if n.objType == st.selTyp && n.name == st.selName && st.selName != "" {
				sel = n
			}
			if st.objects[objKey(n.objType, n.name)] && n.expandable() && m.conn != nil && m.conn.Name == conn {
				n.open = true
				cmds = append(cmds, m.loadChildren(n))
			}
		}
	}
	if sel != nil {
		t.selectNode(sel)
	}
	return tea.Batch(cmds...)
}

// loadChildren loads the columns of a table/view or the members of a package.
func (m *Model) loadChildren(n *treeNode) tea.Cmd {
	if m.conn == nil || n.loading || n.loaded {
		return nil
	}
	n.loading = true
	conn, name, typ, obj := m.conn, m.conn.Name, n.objType, n.name
	return func() tea.Msg {
		var kids []*treeNode
		var err error
		if typ == "PACKAGE" {
			var ms []db.Member
			ms, err = conn.Members(context.Background(), "", obj)
			for _, mb := range ms {
				kind := "procedure"
				if mb.IsFunction {
					kind = "function"
				}
				kids = append(kids, &treeNode{label: mb.Name, extra: kind, objType: "MEMBER"})
			}
		} else {
			var cols []db.ColumnInfo
			cols, err = conn.ColumnInfos(context.Background(), obj)
			for _, c := range cols {
				extra := c.Type
				if c.NotNull {
					extra += " NOT NULL"
				}
				kids = append(kids, &treeNode{label: c.Name, extra: extra, objType: "COLUMN"})
			}
		}
		return treeChildrenMsg{conn: name, objType: typ, name: obj, children: kids, err: err}
	}
}

func (m *Model) treeChildrenLoaded(msg treeChildrenMsg) {
	t := m.trees[msg.conn]
	if t == nil {
		return
	}
	for _, g := range t.groups {
		for _, n := range g.children {
			if n.objType == msg.objType && n.name == msg.name {
				n.loading = false
				if msg.err != nil {
					m.setStatus(db.CleanError(msg.err), true)
					return
				}
				n.loaded = true
				for _, k := range msg.children {
					k.parent = n
				}
				n.children = msg.children
				if len(n.children) == 0 {
					n.children = []*treeNode{{label: "(none)", objType: "EMPTY", parent: n}}
				}
			}
		}
	}
}

// ---- keys ----

func (m *Model) updateTree(key string) tea.Cmd {
	t := m.tree()
	switch key {
	case "esc":
		m.focusMain()
		return nil
	case "tab": // on to the results
		m.cyclePanel(1)
		return nil
	}
	if t == nil {
		return nil
	}
	nodes, _ := t.visible()
	n := t.selected()
	page := max(m.treeHeight()-3, 1)
	switch key {
	case "up", "ctrl+p", "k":
		t.sel--
	case "down", "ctrl+n", "j":
		t.sel++
	case "pgup", "ctrl+u":
		t.sel -= page
	case "pgdown", "ctrl+v":
		t.sel += page
	case "home", "g":
		t.sel = 0
	case "end", "G":
		t.sel = len(nodes) - 1
	case "enter", "right", "l", "space":
		if n == nil {
			break
		}
		if n.expandable() {
			if key == "right" && n.open {
				break
			}
			n.open = !n.open || key == "right"
			if n.open && n.name != "" {
				return m.loadChildren(n)
			}
		} else if key == "enter" {
			m.treeInsert(n)
		}
	case "left", "h":
		if n == nil {
			break
		}
		if n.open {
			n.open = false
		} else if n.parent != nil { // go to the parent
			for i, x := range nodes {
				if x == n.parent {
					t.sel = i
				}
			}
		}
	case "i":
		if n != nil {
			m.treeInsert(n)
		}
	case "d":
		if obj := treeObject(n); obj != nil {
			return m.execute([]string{"desc " + quoteIdent(obj.name)})
		}
	case "s": // select * in a new SQL tab, run at once
		if obj := treeObject(n); obj != nil {
			switch obj.objType {
			case "TABLE", "VIEW", "MATERIALIZED VIEW", "SYNONYM":
				return m.openQueryTab("select * from " + quoteIdent(obj.name) + ";")
			}
			m.setStatus("s queries tables, views and synonyms", true)
		}
	case "e": // select rowid + the columns in a new SQL tab, ready for editing
		if obj := treeObject(n); obj != nil {
			if obj.objType != "TABLE" {
				m.setStatus("e edits the rows of a table (views: s)", true)
				break
			}
			return m.editTableTab(obj.name)
		}
	case "/", "f":
		m.askTreeFilter()
		return nil
	case "x": // remove the filters (name and definition search)
		if t.filter == "" && t.code == "" {
			m.setStatus("No object filter set (/ filters by name, F by definition text)", false)
			break
		}
		sel := n
		t.code, t.codeObj = "", nil
		t.setFilter("")
		t.selectNode(sel)
		m.setStatus("Object filter removed", false)
	case "C": // collapse the whole tree
		group := n
		for group != nil && group.parent != nil {
			group = group.parent
		}
		for _, g := range t.groups {
			g.open = false
			for _, o := range g.children {
				o.open = false
			}
		}
		t.top = 0
		t.selectNode(group)
	case "I": // import a file into the selected table (or a table you name)
		m.askImport(n)
		return nil
	case "F": // find text in the source of stored code and views
		m.askSearchSource()
		return nil
	case "r":
		m.setStatus("Reloading the object tree...", false)
		return m.loadTree(true)
	case "c": // compile the object (ALTER ... COMPILE)
		return m.compileObject(treeObject(n))
	case "ctrl+d": // DDL of the object in a new tab
		obj := treeObject(n)
		if obj == nil {
			m.setStatus("Ctrl-D shows the DDL of an object: select one", true)
			return nil
		}
		return m.fetchDDL(obj.objType, obj.name)
	}
	nodes, _ = t.visible()
	t.sel = min(max(t.sel, 0), max(len(nodes)-1, 0))
	return nil
}

// treeObject returns the object a node belongs to (itself, or its parent
// for columns and members), or nil for groups.
func treeObject(n *treeNode) *treeNode {
	switch {
	case n == nil:
		return nil
	case n.name != "":
		return n
	case n.parent != nil && n.parent.name != "":
		return n.parent
	}
	return nil
}

// treeInsert inserts the node's name at the editor cursor: an object's
// name, a column's name, or package.member.
func (m *Model) treeInsert(n *treeNode) {
	text := ""
	switch {
	case n.objType == "MEMBER":
		text = quoteIdent(n.parent.name) + "." + quoteIdent(n.label)
	case n.objType == "COLUMN":
		text = quoteIdent(n.label)
	case n.name != "":
		text = quoteIdent(n.name)
	default:
		return
	}
	m.focusEditor()
	m.ed.InsertText(text)
	m.setStatus("Inserted "+text, false)
}

// quoteIdent quotes a name that isn't a plain upper-case identifier.
func quoteIdent(s string) string {
	for i, r := range s {
		ok := r >= 'A' && r <= 'Z' || r == '_' || r == '$' || r == '#' || (i > 0 && r >= '0' && r <= '9')
		if !ok {
			return `"` + s + `"`
		}
	}
	return s
}

// ---- layout & drawing ----

// connBoxHeight is the outer height of the connections box at the top of
// the left column; the object tree gets the rest.
func (m *Model) connBoxHeight() int {
	want := len(m.cfg.Connections) + 2
	return min(max(want, 4), max(m.paneH()/2, 4))
}

func (m *Model) treeHeight() int { return m.paneH() - m.connBoxHeight() }

var (
	treeGroupStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("81"))
	treeDimStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("243"))
	treeBadStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))
)

// treeView draws the object tree box.
func (m *Model) treeView(w, h int) string {
	focused := m.focus == focusTree
	title := "Objects"
	if m.conn == nil {
		return box(title, hintText.Render("not connected"), w, h, focused)
	}
	title += " · " + m.conn.Name
	t := m.tree()
	switch {
	case t == nil || (t.loading && t.groups == nil):
		return box(title, hintText.Render("loading…"), w, h, focused)
	case t.err != "":
		return box(title, treeBadStyle.Render(t.err), w, h, focused)
	case len(t.groups) == 0:
		return box(title, hintText.Render("no objects"), w, h, focused)
	}
	nodes, depth := t.visible()
	vis := max(h-2, 1)
	filterLine := ""
	if t.filter != "" || t.code != "" || m.mode == modePrompt && m.prompt.onChange != nil {
		vis = max(vis-1, 1) // the last line shows the filter
		n := 0
		for _, g := range t.groups {
			n += t.count(g)
		}
		word := "matches"
		if n == 1 {
			word = "match"
		}
		var parts []string
		if t.filter != "" || t.code == "" {
			parts = append(parts, treeGroupStyle.Render("/ ")+t.filter)
		}
		if t.code != "" {
			parts = append(parts, treeGroupStyle.Render("F ")+strconv.Quote(t.code))
		}
		filterLine = ansi.Truncate(strings.Join(parts, "  ")+treeDimStyle.Render(fmt.Sprintf("  %d %s", n, word)), w-2, "…")
	}
	if len(nodes) == 0 {
		return box(title, strings.Repeat("\n", vis-1)+hintText.Render("no match")+"\n"+filterLine, w, h, focused)
	}
	t.sel = min(max(t.sel, 0), len(nodes)-1)
	if t.sel < t.top {
		t.top = t.sel
	}
	if t.sel >= t.top+vis {
		t.top = t.sel - vis + 1
	}
	iw := w - 2
	var lines []string
	for i := t.top; i < len(nodes) && i < t.top+vis; i++ {
		n := nodes[i]
		mark := "  "
		if n.expandable() {
			mark = "▸ "
			if n.open {
				mark = "▾ "
			}
			if n.loading {
				mark = "… "
			}
		}
		label := n.label
		if n.invalid {
			label += " ✗"
		}
		extra := n.extra
		if n.parent == nil && t.filtered() { // a group: matching / all objects
			extra = fmt.Sprintf("%d/%d", t.count(n), len(n.children))
		}
		plain := strings.Repeat("  ", depth[i]) + mark + label
		if extra != "" {
			plain += "  " + extra
		}
		plain = ansi.Truncate(plain, iw, "…")
		var line string
		switch {
		case i == t.sel && focused:
			line = connSelStyle.Render(plain + strings.Repeat(" ", max(iw-ansi.StringWidth(plain), 0)))
		case i == t.sel:
			line = selDimStyle.Render(plain + strings.Repeat(" ", max(iw-ansi.StringWidth(plain), 0)))
		default:
			head := strings.Repeat("  ", depth[i]) + mark
			body := label
			switch {
			case n.parent == nil:
				body = treeGroupStyle.Render(label)
			case n.invalid:
				body = treeBadStyle.Render(label)
			}
			line = ansi.Truncate(head+body, iw, "…")
			if extra != "" && ansi.StringWidth(line) < iw {
				line += ansi.Truncate(treeDimStyle.Render("  "+extra), iw-ansi.StringWidth(line), "…")
			}
		}
		lines = append(lines, line)
	}
	if filterLine != "" {
		for len(lines) < vis {
			lines = append(lines, "")
		}
		lines = append(lines, filterLine)
	}
	return box(title, strings.Join(lines, "\n"), w, h, focused)
}

// treeClick selects the node at content line y (0 = first visible) and
// toggles it on a double click.
func (m *Model) treeClick(y int, double bool) tea.Cmd {
	m.focus = focusTree
	t := m.tree()
	if t == nil {
		return nil
	}
	nodes, _ := t.visible()
	i := t.top + y
	if y < 0 || i >= len(nodes) {
		return nil
	}
	t.sel = i
	if double {
		return m.updateTree("enter")
	}
	return nil
}

// ---- DDL of an object (Ctrl-D) ----

type ddlMsg struct {
	conn, objType, name, text string
	err                       error
	jump                      *sourceJump // where to put the cursor (a definition search match)
}

// sourceJump is a line of an object's source to show in its DDL.
type sourceJump struct {
	section string // the source type: "PACKAGE BODY", "VIEW", "JAVA SOURCE" ...
	line    int    // 1-based line in USER_SOURCE (or the view text)
	text    string // the line's text, to find it in the DDL
	word    string // the searched text, for the cursor column
}

// fetchDDL reads an object's DDL in the background; it opens in a new tab.
func (m *Model) fetchDDL(objType, name string) tea.Cmd { return m.fetchDDLAt(objType, name, nil) }

// fetchDDLAt is fetchDDL that puts the cursor on a source line.
func (m *Model) fetchDDLAt(objType, name string, jump *sourceJump) tea.Cmd {
	if m.conn == nil {
		return nil
	}
	m.setStatus(fmt.Sprintf("Reading the DDL of %s %s...", strings.ToLower(objType), name), false)
	conn := m.conn
	return func() tea.Msg {
		text, err := conn.DDL(context.Background(), objType, name)
		return ddlMsg{conn: conn.Name, objType: objType, name: name, text: text, err: err, jump: jump}
	}
}

// ddlLoaded opens a new tab on the same connection with the DDL.
func (m *Model) ddlLoaded(msg ddlMsg) tea.Cmd {
	if msg.err != nil {
		m.setStatus(fmt.Sprintf("DDL of %s: %s", msg.name, db.CleanError(msg.err)), true)
		return nil
	}
	cmd := m.openTab() // connects a new session to the same connection
	m.ed.SetText(strings.TrimSuffix(msg.text, "\n"))
	m.ddlName = msg.objType + " " + msg.name
	m.setStatus(fmt.Sprintf("DDL of %s %s (from DBMS_METADATA)", strings.ToLower(msg.objType), msg.name), false)
	if j := msg.jump; j != nil {
		row, col := ddlLine(m.ed.Lines(), j)
		m.ed.SetCursor(row, col)
		m.setStatus(fmt.Sprintf("%s %s, line %d of the %s", strings.ToLower(msg.objType), msg.name, j.line, strings.ToLower(j.section)), false)
		m.connectNote = m.status // shown again once the new tab is connected
	}
	return cmd
}

// askTreeFilter edits the object tree's name filter on the bottom line; the
// tree follows as you type. Enter keeps it, an empty filter shows all
// objects, Esc goes back to the previous filter.
func (m *Model) askTreeFilter() {
	t := m.tree()
	if t == nil || t.groups == nil {
		m.setStatus("The object tree is not loaded yet", true)
		return
	}
	old := t.filter
	m.ask("Filter objects (part of the name, * = any text; empty = all):", old, false, func(v string) tea.Cmd {
		t.setFilter(v)
		if t.filter == "" {
			m.setStatus("Object filter cleared", false)
		} else {
			m.setStatus("Object filter: "+t.filter, false)
		}
		return nil
	})
	m.prompt.onChange = func(v string) { t.setFilter(v) }
	m.prompt.onCancel = func() { t.setFilter(old) }
}

// ---- s / e: a new SQL tab with a query of the object ----

// openQueryTab opens a new SQL tab on the current connection with sql and
// runs it as soon as the tab's session is connected.
func (m *Model) openQueryTab(sql string) tea.Cmd {
	if m.conn == nil {
		m.setStatus("Not connected", true)
		return nil
	}
	if !m.showSQL || !m.showResults { // the new tab shows both
		m.showSQL, m.showResults = true, true
	}
	cmd := m.openTab()
	m.ed.SetText(sql)
	m.ed.SetCursor(0, 0)
	m.runOnConnect = true
	return cmd
}

type editColsMsg struct {
	tab   int
	table string
	cols  []string
	err   error
}

// editTableTab reads the table's columns, then opens a tab with
// "select rowid, col1, ... from table" (editable: u, i, d) and runs it.
func (m *Model) editTableTab(table string) tea.Cmd {
	if m.conn == nil {
		m.setStatus("Not connected", true)
		return nil
	}
	conn, id := m.conn, m.id
	m.setStatus("Reading the columns of "+table+"...", false)
	return func() tea.Msg {
		infos, err := conn.ColumnInfos(context.Background(), table)
		msg := editColsMsg{tab: id, table: table, err: err}
		for _, c := range infos {
			msg.cols = append(msg.cols, c.Name)
		}
		return msg
	}
}

func (m *Model) editColsLoaded(msg editColsMsg) tea.Cmd {
	if msg.err != nil {
		m.setStatus(db.CleanError(msg.err), true)
		return nil
	}
	if len(msg.cols) == 0 {
		m.setStatus("No columns found for "+msg.table, true)
		return nil
	}
	return m.openQueryTab(editTableSQL(msg.table, msg.cols))
}

// editTableSQL is the query e opens: the ROWID first, then every column.
func editTableSQL(table string, cols []string) string {
	var b strings.Builder
	b.WriteString("select rowid")
	for _, c := range cols {
		b.WriteString(",\n       " + quoteIdent(c))
	}
	b.WriteString("\n  from " + quoteIdent(table) + ";")
	return b.String()
}

// ---- c: compile an object ----

// compileObject recompiles the object and shows the result and any
// compilation errors in the results pane. Compiling is DDL: an open
// transaction would be committed, so it asks first.
func (m *Model) compileObject(obj *treeNode) tea.Cmd {
	switch {
	case obj == nil:
		m.setStatus("c compiles an object: select one", true)
		return nil
	case !db.CanCompile(obj.objType):
		m.setStatus(fmt.Sprintf("A %s can't be compiled (c compiles packages, procedures, functions, triggers, views, types, Java ...)", strings.ToLower(obj.objType)), true)
		return nil
	case m.conn == nil:
		m.setStatus("Not connected", true)
		return nil
	case m.running:
		m.setStatus("Wait for the running statement (Ctrl-C cancels it)", true)
		return nil
	}
	run := func() tea.Cmd {
		conn, id, typ, name := m.conn, m.id, obj.objType, obj.name
		m.running = true
		m.runStart = time.Now()
		m.setStatus(fmt.Sprintf("Compiling %s %s...", strings.ToLower(typ), name), false)
		return tea.Batch(tick(), func() tea.Msg {
			t0 := time.Now()
			res, err := conn.Compile(context.Background(), typ, name)
			msg := execDoneMsg{tab: id, ddl: true, err: err, elapsed: time.Since(t0)}
			if res != nil {
				msg.messages = []string{res.Message}
				if len(res.Errors) > 0 {
					msg.compile = append(msg.compile, res.Message)
					for _, e := range res.Errors {
						msg.compile = append(msg.compile, "  "+e)
					}
				}
			}
			return msg
		})
	}
	if m.conn.InTransaction() {
		m.ask("Compiling is DDL and commits the open transaction. Compile? (y/N)", "", false, func(v string) tea.Cmd {
			if strings.EqualFold(strings.TrimSpace(v), "y") {
				return run()
			}
			m.setStatus("Not compiled", false)
			return nil
		})
		return nil
	}
	return run()
}

// ---- F: search in definitions ----

type sourceSearchMsg struct {
	tab  int
	text string
	res  *db.Result
	objs [][2]string // the matching objects: [type, name]
	err  error
}

// maxSourceMatches is how many matching lines a search shows.
const maxSourceMatches = 5000

// askSearchSource asks for a text and searches the source of the current
// schema's procedures, functions, packages, types, triggers, Java sources
// and views; the matching lines show in the results grid.
func (m *Model) askSearchSource() {
	switch {
	case m.conn == nil:
		m.setStatus("Not connected", true)
		return
	case m.running:
		m.setStatus("Wait for the running statement (Ctrl-C cancels it)", true)
		return
	}
	m.ask("Search in definitions (procedures, functions, packages, triggers, Java, views):", m.lastSourceSearch, false, func(v string) tea.Cmd {
		text := strings.TrimSpace(v)
		if text == "" {
			m.setStatus("Cancelled", false)
			return nil
		}
		m.lastSourceSearch = text
		conn, id := m.conn, m.id
		m.running = true
		m.runStart = time.Now()
		m.setStatus(fmt.Sprintf("Searching definitions for %q...", text), false)
		return tea.Batch(tick(), func() tea.Msg {
			res, objs, err := conn.SearchSource(context.Background(), text, maxSourceMatches)
			return sourceSearchMsg{tab: id, text: text, res: res, objs: objs, err: err}
		})
	})
}

func (m *Model) sourceSearchDone(msg sourceSearchMsg) {
	m.running = false
	if msg.err != nil {
		m.setStatus(db.CleanError(msg.err), true)
		return
	}
	m.res.set(msg.res, []string{msg.res.Message}, nil, "")
	m.res.source = true
	if t := m.tree(); t != nil && len(msg.objs) > 0 { // the tree shows the matching objects only
		t.setCodeFilter(msg.text, msg.objs)
	}
	if !m.showResults {
		m.showResults = true
		m.layout()
	}
	if !m.inBg && len(msg.res.Rows) > 0 {
		m.focus = focusResults
	}
	m.setStatus(msg.res.Message, len(msg.res.Rows) == 0)
}

// openSourceMatch opens the object of the selected definition-search match
// (OBJECT_TYPE, OBJECT_NAME, LINE, TEXT) in a new tab, the cursor on the line.
func (m *Model) openSourceMatch() tea.Cmd {
	row := m.res.selectedRow()
	if row == nil || len(row) < 4 {
		return nil
	}
	section, name := row[0], row[1]
	line, _ := strconv.Atoi(row[2])
	objType := strings.TrimSuffix(section, " BODY") // PACKAGE BODY -> PACKAGE, TYPE BODY -> TYPE
	return m.fetchDDLAt(objType, name, &sourceJump{section: section, line: line, text: row[3], word: m.lastSourceSearch})
}

// ddlLine finds a source line in an object's DDL and returns its row and
// the column of the searched word. DBMS_METADATA puts source line 1 on the
// section's CREATE line (stored code) or starts the text one line below it
// (views, Java sources), so line n is found near there; the line's text
// confirms it, else it is searched in the section and then everywhere.
func ddlLine(lines []string, j *sourceJump) (int, int) {
	sec := strings.ToUpper(j.section)
	start := 0
	for i, l := range lines {
		u := strings.ToUpper(strings.TrimSpace(l))
		if !strings.HasPrefix(u, "CREATE ") || !strings.Contains(u, " "+sec+" ") {
			continue
		}
		if (sec == "PACKAGE" || sec == "TYPE") && strings.Contains(u, " "+sec+" BODY ") {
			continue
		}
		start = i
		break
	}
	end := len(lines) // the section ends at the next CREATE
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(lines[i])), "CREATE ") {
			end = i
			break
		}
	}
	guess := start + j.line - 1
	if sec == "VIEW" || sec == "JAVA SOURCE" {
		guess = start + j.line
	}
	guess = min(max(guess, 0), max(len(lines)-1, 0))
	want := strings.ToUpper(strings.TrimSpace(j.text))
	has := func(i int) bool {
		return i >= 0 && i < len(lines) && want != "" && strings.Contains(strings.ToUpper(lines[i]), want)
	}
	row := -1
	for d := 0; d <= 10 && row < 0; d++ { // near the expected line
		switch {
		case has(guess + d):
			row = guess + d
		case has(guess - d):
			row = guess - d
		}
	}
	for i := start; i < end && row < 0; i++ { // in the section
		if has(i) {
			row = i
		}
	}
	for i := range lines { // anywhere
		if row >= 0 {
			break
		}
		if has(i) {
			row = i
		}
	}
	if row < 0 {
		row = guess
	}
	if len(lines) == 0 {
		return 0, 0
	}
	l := []rune(lines[row])
	if w := strings.ToUpper(j.word); w != "" {
		if k := strings.Index(strings.ToUpper(string(l)), w); k >= 0 {
			return row, len([]rune(string(l)[:k]))
		}
	}
	return row, len(l) - len([]rune(strings.TrimLeft(string(l), " \t")))
}

// treeSelectedName describes the selected node for the bottom line, with
// its full name: an object and its type, TABLE.COLUMN and its type, or
// PACKAGE.MEMBER and its kind; "" for a group or an empty tree.
func (m *Model) treeSelectedName() string {
	t := m.tree()
	if t == nil {
		return ""
	}
	n := t.selected()
	switch {
	case n == nil || n.name == "" && n.parent == nil: // a group
		return ""
	case n.name != "": // an object
		s := treeGroupStyle.Render(n.name) + "  " + treeDimStyle.Render(strings.ToLower(n.objType))
		if n.invalid {
			s += " " + treeBadStyle.Render("INVALID")
		}
		return s
	case n.objType == "EMPTY":
		return ""
	}
	// a column or a package member
	s := treeGroupStyle.Render(n.parent.name + "." + n.label)
	if n.extra != "" {
		s += "  " + treeDimStyle.Render(n.extra)
	}
	return s
}
