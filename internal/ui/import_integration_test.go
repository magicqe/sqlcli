package ui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"sqlcli/internal/db"
	"sqlcli/internal/export"
)

func TestUIImport(t *testing.T) {
	m := newTestModel(t, false)
	ctx := context.Background()
	dir := t.TempDir()
	drop := func(tbl string) { m.conn.Execute(ctx, "drop table "+tbl+" purge", 1) }
	drop("sqlcli_test_imp")
	drop("sqlcli_test_impnew")
	defer drop("sqlcli_test_imp")
	defer drop("sqlcli_test_impnew")
	run(m, "create table sqlcli_test_imp (id number(10,2), name varchar2(30), born date, at timestamp(6), doc clob, bin raw(16))")
	run(m, `insert into sqlcli_test_imp values (1.5, 'O''Brien & co, "x"'||chr(10)||'line 2', date '1999-12-31', timestamp '2026-01-02 03:04:05.123456', rpad(to_clob('x'), 40000, 'yz'), hextoraw('0A0B'))`)
	run(m, "insert into sqlcli_test_imp (id, name) values (-2, 'Žofia')")
	press(m, key(tea.KeyF9))
	snapshot := func() string {
		r, err := m.conn.Execute(ctx, `select id || '|' || name || '|' || to_char(born, 'YYYY-MM-DD HH24:MI:SS') || '|' ||
			to_char(at, 'YYYY-MM-DD HH24:MI:SS.FF6') || '|' || dbms_lob.getlength(doc) || '|' || dbms_lob.substr(doc, 20, 39980) || '|' || rawtohex(bin)
			from sqlcli_test_imp order by id`, 10)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, row := range r.Rows {
			out = append(out, row[0])
		}
		return strings.Join(out, "\n")
	}
	before := snapshot()
	r, err := m.conn.Execute(ctx, "select * from sqlcli_test_imp order by id", -1)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"rows.csv", "rows.tsv", "rows.json", "rows.xlsx"} {
		if err := export.WriteFile(filepath.Join(dir, f), r.Columns, r.Types, r.Rows); err != nil {
			t.Fatal(err)
		}
	}

	// 1. through the tree: Shift-I on the table, preview, Enter
	drain(m, m.loadTree(true))
	tr := m.tree()
	for _, g := range tr.groups {
		for _, n := range g.children {
			if n.name == "SQLCLI_TEST_IMP" {
				g.open = true
				tr.selectNode(n)
			}
		}
	}
	run(m, "delete from sqlcli_test_imp")
	m.focus = focusTree
	press(m, key('I'))
	answer(m, filepath.Join(dir, "rows.csv"))
	if m.mode != modeImport || m.imp == nil || m.imp.plan.Create || len(m.imp.plan.Map) != 6 {
		t.Fatalf("preview: mode %v status %q", m.mode, m.status)
	}
	if s := screen(m); !strings.Contains(s, "Import rows.csv → SQLCLI_TEST_IMP") || !strings.Contains(s, "All rows convert.") {
		t.Fatalf("preview screen:\n%s", s)
	}
	press(m, key(tea.KeyEnter))
	if m.running || m.statusErr || !strings.Contains(m.status, "2 row(s) imported into SQLCLI_TEST_IMP") || !m.conn.InTransaction() {
		t.Fatalf("csv import: %q", m.status)
	}
	if got := snapshot(); got != before {
		t.Fatalf("csv rows differ:\nbefore %s\nafter  %s", before, got)
	}

	// 2. IMPORT command, each format, DELETE first
	for _, f := range []string{"rows.tsv", "rows.json", "rows.xlsx"} {
		run(m, "IMPORT '"+filepath.Join(dir, f)+"' INTO sqlcli_test_imp DELETE")
		if m.res.err != "" {
			t.Fatalf("%s: %s", f, m.res.err)
		}
		want := before
		if f == "rows.xlsx" { // an Excel cell holds at most 32767 characters: the export cut the CLOB
			want = strings.Replace(before, "|40000|yzyzyzyzyzyzyzyzyzyz|", "|32767||", 1)
		}
		if got := snapshot(); got != want {
			t.Fatalf("%s rows differ:\nwant %s\ngot  %s", f, want, got)
		}
	}
	press(m, key(tea.KeyF8)) // the whole import rolls back
	if got := snapshot(); got != before {
		t.Fatalf("after rollback: %s", got)
	}

	// 3. a new table from a CSV: names from the headers, types guessed; bad rows skipped
	csv := "Číslo;Meno zákazníka;Dátum;Suma\n1;Anna;31.12.2025;1 234,50\n2;Bob;01.01.2026;7\n3;Cyril;nie je dátum;8\n"
	os.WriteFile(filepath.Join(dir, "new.csv"), []byte(csv), 0o644)
	run(m, "IMPORT '"+filepath.Join(dir, "new.csv")+"' INTO sqlcli_test_impnew")
	if m.res.err != "" {
		t.Fatalf("new table: %s", m.res.err)
	}
	cols, _ := m.conn.TableColumns(ctx, "", "SQLCLI_TEST_IMPNEW")
	var desc []string
	for _, c := range cols {
		desc = append(desc, c.Name+" "+c.Type)
	}
	if got := strings.Join(desc, ", "); got != "CISLO NUMBER, MENO_ZAKAZNIKA VARCHAR2, DATUM VARCHAR2, SUMA NUMBER" {
		t.Fatalf("new columns: %s", got) // DATUM is text: one value isn't a date
	}
	if res, _ := m.conn.Execute(ctx, "select count(*), sum(suma) from sqlcli_test_impnew", 1); res.Rows[0][0] != "3" || res.Rows[0][1] != "1249.5" {
		t.Fatalf("new rows: %v", res.Rows)
	}
	if !strings.Contains(strings.Join(m.res.messages, " "), "Table SQLCLI_TEST_IMPNEW created") {
		t.Fatalf("messages: %v", m.res.messages)
	}

	// 4. bad rows: a non-number and a value too long are skipped into new2.bad
	os.WriteFile(filepath.Join(dir, "new2.csv"), []byte("CISLO;MENO_ZAKAZNIKA;SUMA\n4;Dana;1\nfive;Eva;2\n6;"+strings.Repeat("x", 300)+";3\n7;Fero;4\n"), 0o644)
	run(m, "IMPORT '"+filepath.Join(dir, "new2.csv")+"' INTO sqlcli_test_impnew")
	msg := strings.Join(m.res.messages, " ")
	if m.res.err != "" || !strings.Contains(msg, "2 row(s) imported") || !strings.Contains(msg, "2 row(s) skipped") {
		t.Fatalf("bad rows: %q %q", msg, m.res.err)
	}
	bad, _ := os.ReadFile(filepath.Join(dir, "new2.bad"))
	if !strings.Contains(string(bad), "ROW;ERROR;CISLO;MENO_ZAKAZNIKA;SUMA") || !strings.Contains(string(bad), `3;"CISLO: ""five"" is not a number"`) || !strings.Contains(string(bad), "ORA-12899") {
		t.Fatalf("bad file:\n%s", bad)
	}
	m.conn.Rollback()
	_ = db.Null
}

// A second import into a new table must not commit the first one: CREATE
// TABLE runs in an autonomous transaction, F8 / F9 cover both imports.
func TestUIImportKeepsTransaction(t *testing.T) {
	m := newTestModel(t, false)
	ctx := context.Background()
	for _, tb := range []string{"sqlcli_test_imptx", "sqlcli_test_imptx2"} {
		m.conn.Execute(ctx, "drop table "+tb+" purge", 1)
		defer m.conn.Execute(ctx, "drop table "+tb+" purge", 1)
	}
	run(m, "create table sqlcli_test_imptx (id number, name varchar2(20))")
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.csv"), []byte("ID,NAME\n1,a\n2,b\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "b.csv"), []byte("ID,NAME\n3,c\n"), 0o644)
	count := func(tb string) string {
		r, err := m.conn.Execute(ctx, "select count(*) from "+tb, 1)
		if err != nil {
			return err.Error()
		}
		return r.Rows[0][0]
	}
	for _, end := range []rune{tea.KeyF8, tea.KeyF9} {
		run(m, "IMPORT '"+filepath.Join(dir, "a.csv")+"' INTO sqlcli_test_imptx")
		run(m, "IMPORT '"+filepath.Join(dir, "b.csv")+"' INTO sqlcli_test_imptx2") // a new table the first time
		if m.res.err != "" || !m.conn.InTransaction() {
			t.Fatalf("second import: err %q tx %v", m.res.err, m.conn.InTransaction())
		}
		m.focus = focusEditor
		press(m, key(end))
		want := map[rune][2]string{tea.KeyF8: {"0", "0"}, tea.KeyF9: {"2", "1"}}[end]
		if got := [2]string{count("sqlcli_test_imptx"), count("sqlcli_test_imptx2")}; got != want {
			t.Fatalf("after %v: rows %v, want %v (the first import must not be committed by the CREATE TABLE)", end, got, want)
		}
	}
}

func TestUIImportScript(t *testing.T) {
	m := newTestModel(t, false)
	ctx := context.Background()
	m.conn.Execute(ctx, "drop table sqlcli_test_impscr purge", 1)
	defer m.conn.Execute(ctx, "drop table sqlcli_test_impscr purge", 1)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "scr.csv"), []byte("Id;Name;Born\n1;O'Brien & co;31.12.2025\n2;Bob;01.01.2026\n3;Cyril;\n"), 0o644)
	drain(m, m.loadTree(true))
	m.focus = focusTree
	tr := m.tree()
	tr.selectNode(tr.groups[0]) // a group: sqlcli asks for the table
	press(m, key('I'))
	answer(m, filepath.Join(dir, "scr.csv"))
	answer(m, "sqlcli_test_impscr")
	if m.mode != modeImport || !m.imp.plan.Create || !strings.Contains(screen(m), "S SQL script to a new tab") {
		t.Fatalf("preview: mode %v status %q", m.mode, m.status)
	}
	press(m, key('S'))
	if len(m.tabs) != 2 || m.tabIndex(m.tab) != 1 || m.mode != modeNormal {
		t.Fatalf("new tab: %d tabs, active %d", len(m.tabs), m.tabIndex(m.tab))
	}
	text := m.ed.Text()
	for _, want := range []string{"SET DEFINE OFF;", "create table SQLCLI_TEST_IMPSCR (", "  BORN DATE\n);",
		"INSERT INTO SQLCLI_TEST_IMPSCR (ID, NAME, BORN)\n  VALUES (1, 'O''Brien & co', TO_DATE('2025-12-31 00:00:00', 'YYYY-MM-DD HH24:MI:SS'));",
		"VALUES (3, 'Cyril', NULL);",
		"SET DEFINE OFF;\n\n-- DROP TABLE SQLCLI_TEST_IMPSCR PURGE;\n-- DELETE FROM SQLCLI_TEST_IMPSCR;\n\ncreate table",
		"VALUES (3, 'Cyril', NULL);\n\nSELECT * FROM SQLCLI_TEST_IMPSCR;"} {
		if !strings.Contains(text, want) {
			t.Fatalf("script lacks %q:\n%s", want, text)
		}
	}
	if !strings.Contains(m.status, "3 INSERT statement(s) after the CREATE TABLE") {
		t.Fatalf("status %q", m.status)
	}
	if _, err := m.conn.Execute(ctx, "select 1 from sqlcli_test_impscr", 1); err == nil {
		t.Fatal("S must not create the table itself")
	}
	m.focus = focusEditor
	press(m, key(tea.KeyF7)) // run the script
	if m.res.err != "" {
		t.Fatalf("running the script: %s", m.res.err)
	}
	if m.res.res == nil || len(m.res.res.Rows) != 3 || m.res.res.Columns[0] != "ID" { // the SELECT at the end shows the rows
		t.Fatalf("the script's SELECT should show the 3 rows: %+v", m.res.res)
	}
	r, _ := m.conn.Execute(ctx, "select count(*), max(name) keep (dense_rank first order by id) from sqlcli_test_impscr", 1)
	if r.Rows[0][0] != "3" || r.Rows[0][1] != "O'Brien & co" {
		t.Fatalf("rows: %v", r.Rows)
	}
	m.conn.Rollback()
}
