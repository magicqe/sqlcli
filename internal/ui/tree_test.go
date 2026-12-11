package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"sqlcli/internal/config"
	"sqlcli/internal/db"
)

func treeModel(t *testing.T) *Model {
	t.Helper()
	cfg := config.Default()
	cfg.Connections = []config.Connection{{Name: "ora"}, {Name: "rep"}}
	m := New(cfg, nil, "ora")
	m.Update(tea.WindowSizeMsg{Width: 200, Height: 30}) // the left panel gets its full width (30)
	m.conn = &db.Conn{Name: "ora"}
	m.trees = map[string]*objTree{"ora": {loading: true}}
	m.Update(treeObjectsMsg{conn: "ora", objs: []db.SchemaObject{
		{Type: "TABLE", Name: "EMP", Valid: true}, {Type: "TABLE", Name: "DEPT", Valid: true},
		{Type: "PACKAGE", Name: "TESTPKG", Valid: false}, {Type: "SEQUENCE", Name: "EMP_SEQ", Valid: true},
		{Type: "TABLE", Name: "Mixed", Valid: true},
	}})
	return m
}

func TestObjectTreeBrowse(t *testing.T) {
	m := treeModel(t)
	s := screen(m)
	for _, want := range []string{"Connections", "Objects · ora", "▸ Tables  3", "▸ Packages  1", "▸ Sequences  1"} {
		if !strings.Contains(s, want) {
			t.Fatalf("screen lacks %q:\n%s", want, s)
		}
	}
	for _, l := range strings.Split(s, "\n") {
		if len([]rune(l)) > 200 {
			t.Fatalf("line too wide: %q", l)
		}
	}

	// Tab from the connections goes to the tree, Tab again to the editor
	m.focus = focusConns
	press(m, key(tea.KeyTab))
	if m.focus != focusTree {
		t.Fatalf("Tab: focus %v", m.focus)
	}
	press(m, key(tea.KeyEnter)) // open Tables
	if !strings.Contains(screen(m), "▾ Tables") || !strings.Contains(screen(m), "EMP") {
		t.Fatalf("open group:\n%s", screen(m))
	}
	press(m, key(tea.KeyDown)) // EMP (names come in the order loaded)
	tr := m.tree()
	if n := tr.selected(); n.name != "EMP" {
		t.Fatalf("selected %q", n.name)
	}
	cmd := m.updateTree("enter") // open EMP: loads its columns
	if cmd == nil || !tr.selected().open || !tr.selected().loading {
		t.Fatal("opening a table should load its columns")
	}
	m.Update(treeChildrenMsg{conn: "ora", objType: "TABLE", name: "EMP", children: []*treeNode{
		{label: "ID", extra: "NUMBER(5) NOT NULL", objType: "COLUMN"}, {label: "ENAME", extra: "VARCHAR2(10)", objType: "COLUMN"}}})
	if !strings.Contains(screen(m), "ID  NUMBER(5) NOT NULL") {
		t.Fatalf("columns:\n%s", screen(m))
	}
	press(m, key(tea.KeyDown)) // ID
	press(m, key('i'))         // insert the column name
	if m.ed.Text() != "ID" || m.focus != focusEditor {
		t.Fatalf("insert: %q focus %v", m.ed.Text(), m.focus)
	}
	m.focus = focusTree
	press(m, key(tea.KeyLeft)) // from the column to its table
	if tr.selected().name != "EMP" {
		t.Fatalf("left: %q", tr.selected().label)
	}
	press(m, key(tea.KeyLeft)) // close it
	if tr.selected().open {
		t.Fatal("left should close the table")
	}

	// invalid objects are marked; mixed-case names are quoted when inserted
	press(m, key(tea.KeyEnd)) // the last group: Sequences
	press(m, key(tea.KeyUp))  // Packages
	press(m, key(tea.KeyEnter))
	if !strings.Contains(screen(m), "TESTPKG ✗") {
		t.Fatalf("invalid mark:\n%s", screen(m))
	}
	if quoteIdent("Mixed") != `"Mixed"` || quoteIdent("EMP_1") != "EMP_1" {
		t.Fatal("quoteIdent")
	}

	// F2 hides the panel and moves focus away from the tree
	m.focus = focusTree
	press(m, key(tea.KeyF2))
	if m.showConns || m.focus == focusTree {
		t.Fatalf("F2: show=%v focus=%v", m.showConns, m.focus)
	}
}

func TestObjectTreeClick(t *testing.T) {
	m := treeModel(t)
	x, y := find(t, m, "▸ Packages")
	click(m, x+2, y)
	if m.focus != focusTree || m.tree().selected().label != "Packages" {
		t.Fatalf("click: focus %v sel %q", m.focus, m.tree().selected().label)
	}
	click(m, x+2, y) // double click opens it
	if !m.tree().selected().open {
		t.Fatal("double click should open the group")
	}
	// clicks in the connections box still select connections
	x, y = find(t, m, "rep")
	click(m, x, y)
	if m.focus != focusConns || m.connSel != 1 {
		t.Fatalf("connection click: focus %v sel %d", m.focus, m.connSel)
	}
}

func TestPanelKeyHints(t *testing.T) {
	m := treeModel(t)
	bottom := func() string {
		lines := strings.Split(screen(m), "\n")
		return lines[len(lines)-1]
	}
	h := m.connBoxHeight()
	m.focus = focusConns
	if m.connBoxHeight() != h || strings.Contains(screen(m), "a add") && !strings.Contains(bottom(), "a add") {
		t.Fatal("the connections box should not grow or show hints when focused")
	}
	m.res.set(&db.Result{IsQuery: true, Columns: []string{"N"}, Rows: [][]string{{"1"}}}, nil, nil, "") // a grid
	for f, want := range map[focus]string{
		focusConns:   "Enter connect  a add  e edit  v view  d delete",
		focusTree:    "Enter open  ← close  / filter  F find code  x no filter  C collapse  i insert  d desc  s select  e edit  I import  ^D ddl  c compile",
		focusResults: "Enter record  u edit  i insert  d delete  e export",
		focusEditor:  "F1 help  F2 conns  F3 results",
	} {
		m.focus = f
		if !strings.Contains(bottom(), want) {
			t.Errorf("focus %v: bottom line %q lacks %q", f, bottom(), want)
		}
	}
	// the connections box shows only connections
	m.focus = focusConns
	lines := strings.Split(screen(m), "\n")
	for _, l := range lines[:h] {
		if strings.Contains(l, "Enter connect") {
			t.Fatal("key hints still inside the connections box")
		}
	}
}

func TestObjectTreeFilter(t *testing.T) {
	m := treeModel(t)
	m.focus = focusTree
	if !strings.Contains(ansi.Strip(m.bottomLine()), "/ filter") {
		t.Fatalf("hint: %q", m.bottomLine())
	}
	press(m, key('/'))
	if m.mode != modePrompt || !strings.Contains(m.prompt.label, "Filter objects") {
		t.Fatalf("filter question: mode %v %q", m.mode, m.prompt.label)
	}
	// the tree follows as you type
	typeText(m, "em")
	s := screen(m)
	for _, want := range []string{"▾ Tables  1/3", "EMP", "▾ Sequences  1/1", "EMP_SEQ", "/ em  2 matches"} {
		if !strings.Contains(s, want) {
			t.Fatalf("live filter: missing %q\n%s", want, s)
		}
	}
	for _, gone := range []string{"DEPT", "Packages", "Mixed"} {
		if strings.Contains(s, gone) {
			t.Fatalf("live filter: %q should be hidden\n%s", gone, s)
		}
	}
	if n := m.tree().selected(); n == nil || n.name != "EMP" {
		t.Fatalf("the first match should be selected: %+v", n)
	}
	press(m, key(tea.KeyEnter))
	if m.mode != modeNormal || m.focus != focusTree || m.tree().filter != "em" || !strings.Contains(screen(m), "/ em  2 matches") {
		t.Fatalf("after Enter: mode %v focus %v filter %q", m.mode, m.focus, m.tree().filter)
	}

	// wildcards, case-insensitive; no match
	press(m, key('f'))
	press(m, key('y', tea.ModCtrl))
	typeText(m, "t*pkg")
	if s := screen(m); !strings.Contains(s, "TESTPKG") || strings.Contains(s, "EMP") {
		t.Fatalf("wildcard:\n%s", s)
	}
	typeText(m, "zz")
	if s := screen(m); !strings.Contains(s, "no match") || !strings.Contains(s, "0 matches") {
		t.Fatalf("no match:\n%s", s)
	}
	// Esc goes back to the previous filter
	press(m, key(tea.KeyEscape))
	if m.tree().filter != "em" || !strings.Contains(screen(m), "EMP_SEQ") {
		t.Fatalf("Esc: filter %q", m.tree().filter)
	}
	// an empty filter shows everything again
	press(m, key('/'))
	press(m, key('y', tea.ModCtrl))
	press(m, key(tea.KeyEnter))
	if s := screen(m); m.tree().filter != "" || !strings.Contains(s, "Packages  1") || strings.Contains(s, "matches") {
		t.Fatalf("cleared:\n%s", s)
	}

	// the filter survives a reload of the tree
	m.tree().setFilter("dept")
	m.loadTree(true)
	m.Update(treeObjectsMsg{conn: "ora", objs: []db.SchemaObject{{Type: "TABLE", Name: "EMP", Valid: true}, {Type: "TABLE", Name: "DEPT", Valid: true}}})
	if s := screen(m); !strings.Contains(s, "DEPT") || strings.Contains(s, "EMP") || !strings.Contains(s, "/ dept  1 match") {
		t.Fatalf("after reload:\n%s", s)
	}
}

func TestObjectTreeClearFilterAndCollapse(t *testing.T) {
	m := treeModel(t)
	m.focus = focusTree
	tr := m.tree()
	tr.setFilter("emp_seq")
	if n := tr.selected(); n == nil || n.name != "EMP_SEQ" {
		t.Fatalf("selected %+v", n)
	}
	// x removes the filter and keeps the selected object
	press(m, key('x'))
	if tr.filter != "" || !strings.Contains(screen(m), "Packages  1") || m.status != "Object filter removed" {
		t.Fatalf("x: filter %q status %q\n%s", tr.filter, m.status, screen(m))
	}
	if n := tr.selected(); n == nil || n.name != "EMP_SEQ" {
		t.Fatalf("x should keep the selection: %+v", n)
	}
	press(m, key('x'))
	if !strings.Contains(m.status, "No object filter") {
		t.Fatalf("x without a filter: %q", m.status)
	}

	// C collapses everything and selects the group of the selection
	tr.groups[0].open = true                // Tables
	tr.groups[1].open = true                // Packages
	tr.selectNode(tr.groups[2].children[0]) // EMP_SEQ again (opening groups moved it)
	press(m, key('C'))
	nodes, _ := tr.visible()
	if len(nodes) != len(tr.groups) {
		t.Fatalf("c: %d visible nodes, want %d groups", len(nodes), len(tr.groups))
	}
	if n := tr.selected(); n == nil || n.label != "Sequences" {
		t.Fatalf("c should select the selection's group: %+v", n)
	}
	if s := ansi.Strip(m.bottomLine()); !strings.Contains(s, "x no filter") || !strings.Contains(s, "C collapse") {
		t.Fatalf("hint: %q", s)
	}
}

func TestTreeSelectAndEditOpenTabs(t *testing.T) {
	if got := editTableSQL("EMP", []string{"ID", "Name"}); got != "select rowid,\n       ID,\n       \"Name\"\n  from EMP;" {
		t.Fatalf("edit SQL: %q", got)
	}
	m := treeModel(t)
	m.focus = focusTree
	tr := m.tree()
	press(m, key(tea.KeyEnter))             // open Tables
	tr.selectNode(tr.groups[0].children[0]) // EMP
	cmd := m.updateTree("s")
	if len(m.tabs) != 2 || m.ed.Text() != "select * from EMP;" || !m.runOnConnect || cmd == nil {
		t.Fatalf("s: tabs %d text %q run %v", len(m.tabs), m.ed.Text(), m.runOnConnect)
	}
	// e on a package refuses; on a table it reads the columns first
	m.tab = m.tabs[0]
	m.focus = focusTree
	tr.selectNode(tr.groups[0].children[0])
	if m.updateTree("e") == nil || len(m.tabs) != 2 {
		t.Fatal("e on a table should read its columns")
	}
	_, c := m.Update(editColsMsg{tab: m.tabs[0].id, table: "EMP", cols: []string{"ID", "ENAME"}})
	if c == nil || len(m.tabs) != 3 || !strings.HasPrefix(m.ed.Text(), "select rowid,\n       ID,") || !m.runOnConnect {
		t.Fatalf("e: tabs %d text %q", len(m.tabs), m.ed.Text())
	}
	m.tab = m.tabs[0]
	m.focus = focusTree
	press(m, key('C'))
	tr.selectNode(tr.groups[1]) // Packages
	press(m, key(tea.KeyEnter))
	press(m, key(tea.KeyDown)) // TESTPKG
	press(m, key('e'))
	if len(m.tabs) != 3 || !strings.Contains(m.status, "e edits the rows of a table") {
		t.Fatalf("e on a package: tabs %d %q", len(m.tabs), m.status)
	}
}

func TestObjectTreeAllTypes(t *testing.T) {
	m := treeModel(t)
	m.Update(treeObjectsMsg{conn: "ora", objs: []db.SchemaObject{
		{Type: "TABLE", Name: "EMP", Valid: true}, {Type: "JAVA SOURCE", Name: "Hello", Valid: true},
		{Type: "JAVA CLASS", Name: "Hello", Valid: false}, {Type: "QUEUE", Name: "Q1", Valid: true},
		{Type: "JOB", Name: "NIGHTLY", Valid: true}, {Type: "LIBRARY", Name: "LIBC", Valid: true},
	}})
	var titles []string
	for _, g := range m.tree().groups {
		titles = append(titles, g.label)
	}
	if got := strings.Join(titles, ","); got != "Tables,Java sources,Java classes,Jobs,Libraries,Queues" {
		t.Fatalf("groups: %s", got)
	}
	if s := screen(m); !strings.Contains(s, "▸ Java sources  1") {
		t.Fatalf("screen:\n%s", s)
	}
	// the filter finds it, Ctrl-D asks for its DDL
	m.focus = focusTree
	m.tree().setFilter("hello")
	if n := m.tree().selected(); n == nil || n.objType != "JAVA SOURCE" {
		t.Fatalf("selected %+v", n)
	}
	if m.updateTree("ctrl+d") == nil {
		t.Fatal("Ctrl-D on a Java source should read its DDL")
	}
}

func TestTreeReloadKeepsOpenNodes(t *testing.T) {
	m := treeModel(t)
	m.focus = focusTree
	tr := m.tree()
	tables, pkgs := tr.groups[0], tr.groups[1]
	tables.open, pkgs.open = true, true
	emp := tables.children[0]
	emp.open, emp.loaded = true, true
	emp.children = []*treeNode{{label: "ID", objType: "COLUMN", parent: emp}}
	tr.selectNode(emp.children[0]) // a column of EMP
	m.loadTree(true)               // e.g. after a DDL; the command itself isn't run here
	if s := screen(m); strings.Contains(s, "loading") || !strings.Contains(s, "EMP") {
		t.Fatalf("the old tree should stay on screen while loading:\n%s", s)
	}
	_, cmd := m.Update(treeObjectsMsg{conn: "ora", objs: []db.SchemaObject{
		{Type: "TABLE", Name: "DEPT", Valid: true}, {Type: "TABLE", Name: "EMP", Valid: true},
		{Type: "PACKAGE", Name: "TESTPKG", Valid: true}, {Type: "SEQUENCE", Name: "EMP_SEQ", Valid: true},
	}})
	tr = m.tree()
	if !tr.groups[0].open || !tr.groups[1].open || tr.groups[2].open {
		t.Fatalf("groups: %v %v %v", tr.groups[0].open, tr.groups[1].open, tr.groups[2].open)
	}
	newEmp := tr.groups[0].children[1]
	if newEmp.name != "EMP" || !newEmp.open || !newEmp.loading || cmd == nil {
		t.Fatalf("EMP should be open again and reload its columns: %+v", newEmp)
	}
	if n := tr.selected(); n != newEmp {
		t.Fatalf("selected %+v, want EMP", n)
	}
	if !strings.Contains(screen(m), "▾ Tables") {
		t.Fatalf("screen:\n%s", screen(m))
	}
}

func TestTreeSearchSourceFlow(t *testing.T) {
	m := treeModel(t)
	m.focus = focusTree
	press(m, key('F'))
	if m.mode != modePrompt || !strings.Contains(m.prompt.label, "Search in definitions") {
		t.Fatalf("prompt: %v %q", m.mode, m.prompt.label)
	}
	press(m, key(tea.KeyEscape))
	// the search result arrives: grid with the matches, focus on the results
	res := &db.Result{IsQuery: true, Columns: []string{"OBJECT_TYPE", "OBJECT_NAME", "LINE", "TEXT"},
		Rows: [][]string{{"PACKAGE BODY", "TESTPKG", "12", "x := 'needle';"}}, Message: `1 line(s) in 1 object(s) contain "needle".`}
	m.running = true
	m.Update(sourceSearchMsg{tab: m.id, res: res})
	if m.running || m.focus != focusResults || m.res.res != res || !strings.Contains(screen(m), "TESTPKG") || m.statusErr {
		t.Fatalf("result: running %v focus %v status %q", m.running, m.focus, m.status)
	}
	if !strings.Contains(m.status, "1 line(s) in 1 object(s)") {
		t.Fatalf("status %q", m.status)
	}
}

func TestDDLLine(t *testing.T) {
	pkg := []string{
		`CREATE OR REPLACE EDITIONABLE PACKAGE "MEN"."ZZ_P" as`,
		"  function f return number; -- needle in spec",
		"end;", "/", "",
		`CREATE OR REPLACE EDITIONABLE PACKAGE BODY "MEN"."ZZ_P" as`,
		"  function f return number is",
		"  begin",
		"    return 42; -- Needle",
		"  end;", "end;", "/", "",
	}
	view := []string{`CREATE OR REPLACE FORCE EDITIONABLE VIEW "MEN"."ZZ_V" ("X") AS `, "  select 'needle' x", "  from dual;"}
	cases := []struct {
		lines    []string
		j        sourceJump
		row, col int
	}{
		{pkg, sourceJump{"PACKAGE BODY", 4, "return 42; -- Needle", "needle"}, 8, 18},
		{pkg, sourceJump{"PACKAGE", 2, "function f return number; -- needle in spec", "NEEDLE"}, 1, 31},
		{pkg, sourceJump{"PACKAGE BODY", 1, "package body zz_p as", "zz_p"}, 5, 50}, // merged into the CREATE line
		{view, sourceJump{"VIEW", 1, "select 'needle' x", "needle"}, 1, 10},
		{pkg, sourceJump{"PACKAGE BODY", 2, "return 42; -- Needle", ""}, 8, 4}, // line numbers off: found by text
	}
	for _, c := range cases {
		j := c.j
		if row, col := ddlLine(c.lines, &j); row != c.row || col != c.col {
			t.Errorf("%s line %d: got %d,%d want %d,%d", j.section, j.line, row, col, c.row, c.col)
		}
	}
}

func TestTreeCodeFilter(t *testing.T) {
	m := treeModel(t) // EMP, DEPT, Mixed (tables), TESTPKG (package), EMP_SEQ (sequence)
	m.focus = focusTree
	res := &db.Result{IsQuery: true, Columns: []string{"OBJECT_TYPE", "OBJECT_NAME", "LINE", "TEXT"},
		Rows: [][]string{{"PACKAGE BODY", "TESTPKG", "3", "x"}}, Message: "1 line(s) in 1 object(s)"}
	m.Update(sourceSearchMsg{tab: m.id, text: "needle", res: res, objs: [][2]string{{"PACKAGE", "TESTPKG"}}})
	m.focus = focusTree
	s := screen(m)
	for _, want := range []string{"▾ Packages  1/1", "TESTPKG", `F "needle"  1 match`} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "EMP") || strings.Contains(s, "Tables") {
		t.Fatalf("other objects should be hidden:\n%s", s)
	}
	// with a name filter both apply
	m.tree().setFilter("zzz")
	if s := screen(m); !strings.Contains(s, "no match") || !strings.Contains(s, `/ zzz  F "needle"  0 matches`) {
		t.Fatalf("both filters:\n%s", s)
	}
	// x removes both
	press(m, key('x'))
	if s := screen(m); m.tree().code != "" || !strings.Contains(s, "Tables  3") || strings.Contains(s, "needle") {
		t.Fatalf("after x:\n%s", s)
	}
	// a search without matches leaves the tree as it is
	m.Update(sourceSearchMsg{tab: m.id, text: "none", res: &db.Result{IsQuery: true, Columns: res.Columns}})
	if m.tree().code != "" {
		t.Fatal("no matches: no tree filter")
	}
}

func TestParseImportCommand(t *testing.T) {
	c, err := parseImport("IMPORT '/tmp/my file.csv' INTO men.emp DELETE SHEET 'Data 1';")
	if err != nil || c.path != "/tmp/my file.csv" || c.owner != "MEN" || c.table != "EMP" || !c.deleteFirst || c.sheet != "Data 1" {
		t.Fatalf("%+v %v", c, err)
	}
	c, err = parseImport(`import x.json into "Mixed"`)
	if err != nil || c.table != "Mixed" || c.deleteFirst {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := parseImport("IMPORT x.csv"); err == nil {
		t.Fatal("INTO is required")
	}
	if !isImport("import 'a' into b") || isImport("select 1 from dual") {
		t.Fatal("isImport")
	}
	if got := tableNameFor("/x/Sales 2026-01.csv"); got != "SALES_2026_01" {
		t.Fatalf("table name: %s", got)
	}
	if !db.IsLineCommand("IMPORT 'a.csv' INTO t") {
		t.Fatal("IMPORT is a one-line command")
	}
}

func TestTreeFullNameOnStatusLine(t *testing.T) {
	m := treeModel(t)
	long := "SQLCLI_A_VERY_LONG_TABLE_NAME_THAT_DOES_NOT_FIT_THE_TREE"
	m.Update(treeObjectsMsg{conn: "ora", objs: []db.SchemaObject{
		{Type: "TABLE", Name: long, Valid: true}, {Type: "PACKAGE", Name: "PKG", Valid: false},
	}})
	m.focus = focusTree
	m.status = "Object filter removed"
	tr := m.tree()
	status := func() string { return ansi.Strip(m.statusLine()) }
	tr.selectNode(tr.groups[0]) // a group: the editor position, as before
	if s := status(); !strings.Contains(s, "│ Ln 1, Col 1 │") {
		t.Fatalf("group: %q", s)
	}
	tr.groups[0].open = true
	tbl := tr.groups[0].children[0]
	tr.selectNode(tbl)
	if !strings.Contains(screen(m), "▸ SQLCLI_A_VERY_LONG_TABLE_NAME_THA…") {
		t.Fatalf("the tree should cut the name:\n%s", screen(m))
	}
	if s := status(); !strings.Contains(s, "│ "+long+"  table │ Object filter removed") {
		t.Fatalf("object: %q", s)
	}
	if s := ansi.Strip(m.bottomLine()); !strings.HasPrefix(s, " Enter open") {
		t.Fatalf("the bottom line keeps the hints only: %q", s)
	}
	tbl.open, tbl.loaded = true, true
	tbl.children = []*treeNode{{label: "ID", extra: "NUMBER(5) NOT NULL", objType: "COLUMN", parent: tbl}}
	tr.selectNode(tbl.children[0])
	if s := status(); !strings.Contains(s, "│ "+long+".ID  NUMBER(5) NOT NULL │") {
		t.Fatalf("column: %q", s)
	}
	tr.groups[1].open = true
	pkg := tr.groups[1].children[0]
	pkg.open, pkg.loaded = true, true
	pkg.children = []*treeNode{{label: "F", extra: "function", objType: "MEMBER", parent: pkg}}
	tr.selectNode(pkg)
	if s := status(); !strings.Contains(s, "│ PKG  package  INVALID │") {
		t.Fatalf("invalid package: %q", s)
	}
	tr.selectNode(pkg.children[0])
	if s := status(); !strings.Contains(s, "│ PKG.F  function │") {
		t.Fatalf("member: %q", s)
	}
	m.focus = focusEditor // only while the tree has focus
	if s := status(); strings.Contains(s, "PKG") || !strings.Contains(s, "Ln 1, Col 1") {
		t.Fatalf("editor focus: %q", s)
	}
}
