package importer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
	"golang.org/x/text/encoding/charmap"

	"sqlcli/internal/db"
)

func write(t *testing.T, name string, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadCSV(t *testing.T) {
	p := write(t, "a.csv", []byte("\xef\xbb\xbfID;Name;Amount\n1;\"O'Brien; Ltd\";1 234,5\n2;Zofia;\n\n"))
	d, err := Read(p, "auto", "")
	if err != nil {
		t.Fatal(err)
	}
	if d.Sep != ';' || strings.Join(d.Columns, "|") != "ID|Name|Amount" || len(d.Rows) != 2 || d.Rows[0][1] != "O'Brien; Ltd" || d.Rows[1][2] != "" {
		t.Fatalf("%+v", d)
	}
	// windows-1250 needs the encoding; auto refuses it
	b, _ := charmap.Windows1250.NewEncoder().Bytes([]byte("MENO\nŽofia\n"))
	p = write(t, "b.csv", b)
	if _, err := Read(p, "auto", ""); err == nil || !strings.Contains(err.Error(), "not UTF-8") {
		t.Fatalf("auto on cp1250: %v", err)
	}
	d, err = Read(p, "windows-1250", "")
	if err != nil || d.Rows[0][0] != "Žofia" {
		t.Fatalf("cp1250: %v %v", err, d.Rows)
	}
	// TSV, short rows padded
	d, _ = Read(write(t, "c.tsv", []byte("A\tB\tC\n1\t2\n")), "auto", "")
	if d.Format != "tsv" || len(d.Rows[0]) != 3 || d.Rows[0][2] != "" {
		t.Fatalf("tsv: %+v", d)
	}
}

func TestReadJSON(t *testing.T) {
	d, err := Read(write(t, "a.json", []byte(`[{"ID": 1, "NAME": "x", "TAGS": ["a"]}, {"NAME": null, "ID": 2.5, "EXTRA": true}]`)), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(d.Columns, "|") != "ID|NAME|TAGS|EXTRA" || d.Rows[0][2] != `["a"]` || d.Rows[1][1] != db.Null || d.Rows[1][2] != db.Null || d.Rows[1][3] != "true" {
		t.Fatalf("%+v", d)
	}
	d, err = Read(write(t, "b.jsonl", []byte("{\"A\":1}\n{\"A\":\"two\"}\n")), "", "")
	if err != nil || len(d.Rows) != 2 || d.Rows[1][0] != "two" {
		t.Fatalf("json lines: %v %+v", err, d)
	}
}

func TestReadXLSX(t *testing.T) {
	f := excelize.NewFile()
	f.SetSheetRow("Sheet1", "A1", &[]any{"ID", "BORN", "NOTE"})
	f.SetSheetRow("Sheet1", "A2", &[]any{1.5, nil, "x"})
	f.SetCellValue("Sheet1", "B2", 36525.5) // 1999-12-31 12:00
	fmtDate := "dd.mm.yyyy hh:mm"
	st, _ := f.NewStyle(&excelize.Style{CustomNumFmt: &fmtDate})
	f.SetCellStyle("Sheet1", "B2", "B2", st)
	p := filepath.Join(t.TempDir(), "a.xlsx")
	f.SaveAs(p)
	d, err := Read(p, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if d.Rows[0][0] != "1.5" || d.Rows[0][1] != "1999-12-31 12:00:00" || d.Rows[0][2] != "x" {
		t.Fatalf("%+v", d.Rows)
	}
	if _, err := Read(p, "", "Nope"); err == nil || !strings.Contains(err.Error(), "no sheet") {
		t.Fatalf("sheet: %v", err)
	}
	if _, err := Read(write(t, "old.xls", []byte("x")), "", ""); err == nil || !strings.Contains(err.Error(), ".xlsx") {
		t.Fatalf(".xls: %v", err)
	}
}

func TestConvert(t *testing.T) {
	dot, comma := newConverter(".", "dd.mm.yyyy"), newConverter(",", "dd.mm.yyyy")
	for _, c := range []struct {
		c    converter
		in   string
		want string
		ok   bool
	}{
		{dot, "1,234,567.5", "1234567.5", true}, {dot, "-12.5", "-12.5", true}, {dot, "1e3", "1e3", true},
		{dot, "1,5", "", false}, {comma, "1,5", "1.5", true}, {comma, "1.234.567,25", "1234567.25", true},
		{comma, "1 234", "1234", true}, {comma, "1 234,5", "1234.5", true}, {dot, "abc", "", false},
	} {
		got, ok := c.c.number(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("number(%q, %s) = %q %v", c.in, c.c.decimal, got, ok)
		}
	}
	for in, want := range map[string]string{
		"2026-01-02": "2026-01-02 00:00:00.000000", "2026-01-02T03:04:05": "2026-01-02 03:04:05.000000",
		"31.12.1999": "1999-12-31 00:00:00.000000", "31.12.1999 23:59": "1999-12-31 23:59:00.000000",
		"2026-01-02 03:04:05.123456": "2026-01-02 03:04:05.123456",
	} {
		if got, ok := dot.date(in); !ok || got != want {
			t.Errorf("date(%q) = %q %v", in, got, ok)
		}
	}
	if _, err := dot.value("12/31/1999", "date"); err == nil {
		t.Error("an unknown date format should fail")
	}
	if v, err := dot.value(db.Null, "num"); v != "" || err != nil {
		t.Error("NULL")
	}
	if v, err := dot.value("0x0A0b", "raw"); v != "0A0b" || err != nil {
		t.Errorf("raw: %q %v", v, err)
	}
}

func TestInferAndIdentifiers(t *testing.T) {
	c := newConverter(".", "dd.mm.yyyy")
	for want, vals := range map[string][]string{
		"NUMBER":             {"1", "-2.5", ""},
		"VARCHAR2(10 CHAR)":  {"007", "12"}, // leading zero: a code
		"DATE":               {"2026-01-02", "31.12.1999 10:00"},
		"TIMESTAMP(6)":       {"2026-01-02 03:04:05.5"},
		"VARCHAR2(50 CHAR)":  {strings.Repeat("x", 21)},
		"CLOB":               {strings.Repeat("x", 4001)},
		"VARCHAR2(100 CHAR)": {db.Null, ""},
	} {
		if got := c.inferType(vals); got != want {
			t.Errorf("inferType(%q...) = %s, want %s", vals[0][:min(len(vals[0]), 10)], got, want)
		}
	}
	for in, want := range map[string]string{"Order Date": "ORDER_DATE", "date": "DATE_", "1st": "C_1ST", "  ": "COL_3", "a--b": "A_B", "Žofia": "ZOFIA", "Dátum": "DATUM"} {
		if got := identifier(in, 3); got != want {
			t.Errorf("identifier(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestImportScriptLiterals(t *testing.T) {
	m := func(kind, typ string) Mapping {
		return Mapping{Kind: kind, Column: db.TableColumn{Name: "X", Type: typ}}
	}
	for _, c := range []struct {
		v    string
		m    Mapping
		want string
	}{
		{"", m("num", "NUMBER"), "NULL"},
		{"-12.5", m("num", "NUMBER"), "-12.5"},
		{"O'Brien & co", m("str", "VARCHAR2"), "'O''Brien & co'"},
		{"1999-12-31 23:59:00.000000", m("date", "DATE"), "TO_DATE('1999-12-31 23:59:00', 'YYYY-MM-DD HH24:MI:SS')"},
		{"2026-01-02 03:04:05.123456", m("date", "TIMESTAMP(6)"), "TO_TIMESTAMP('2026-01-02 03:04:05.123456', 'YYYY-MM-DD HH24:MI:SS.FF6')"},
		{"0A0B", m("raw", "RAW"), "HEXTORAW('0A0B')"},
	} {
		if got := literal(c.v, c.m); got != c.want {
			t.Errorf("literal(%q, %s) = %s, want %s", c.v, c.m.Column.Type, got, c.want)
		}
	}
	if got := literal(strings.Repeat("ab", 1100), m("clob", "CLOB")); strings.Count(got, "TO_CLOB(") != 3 {
		t.Errorf("long clob: %d pieces", strings.Count(got, "TO_CLOB("))
	}
}
