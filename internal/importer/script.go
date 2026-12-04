package importer

import (
	"fmt"
	"strings"
	"time"
)

// Script writes the plan as an SQL script instead of loading it: a
// CREATE TABLE for a new table, then one INSERT per row with the values as
// Oracle literals (converted as the import would send them), and a SELECT
// of the table. Rows that don't convert become comments with the reason;
// commented-out DROP TABLE and DELETE lines at the top help to start
// again. There is no COMMIT.
func (p *Plan) Script() string {
	var b strings.Builder
	table := qualified(p.Owner, p.Table)
	fmt.Fprintf(&b, "-- %d row(s) of %s for %s, written by sqlcli on %s\n", len(p.Data.Rows), p.Data.Path, table, time.Now().Format("2006-01-02 15:04:05"))
	b.WriteString("SET DEFINE OFF;\n\n") // & in values must not ask for substitution variables
	// to start again: remove the comment mark of the line you need
	fmt.Fprintf(&b, "-- DROP TABLE %s PURGE;\n", table)
	fmt.Fprintf(&b, "-- DELETE FROM %s;\n\n", table)
	if p.Create {
		b.WriteString(p.CreateSQL + ";\n\n")
	}
	names := make([]string, len(p.Map))
	for k, m := range p.Map {
		names[k] = qualified("", m.Column.Name)
	}
	head := "INSERT INTO " + table + " (" + strings.Join(names, ", ") + ")\n  VALUES ("
	vals := make([]string, len(p.Map))
	for i := range p.Data.Rows {
		row, err := p.Convert(i)
		if err != nil {
			fmt.Fprintf(&b, "-- row %d skipped: %s\n", i+1, strings.ReplaceAll(err.Error(), "\n", " "))
			continue
		}
		for k, m := range p.Map {
			vals[k] = literal(row[k], m)
		}
		b.WriteString(head + strings.Join(vals, ", ") + ");\n")
	}
	fmt.Fprintf(&b, "\nSELECT * FROM %s;\n", table)
	return b.String()
}

// literal writes a converted value as an Oracle literal for its column.
func literal(v string, m Mapping) string {
	if v == "" {
		return "NULL"
	}
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	switch m.Kind {
	case "num":
		return v
	case "date":
		if strings.ToUpper(m.Column.Type) == "DATE" {
			return "TO_DATE(" + q(v[:min(len(v), 19)]) + ", 'YYYY-MM-DD HH24:MI:SS')"
		}
		return "TO_TIMESTAMP(" + q(v) + ", 'YYYY-MM-DD HH24:MI:SS.FF6')"
	case "raw":
		return "HEXTORAW(" + q(v) + ")"
	case "clob":
		r := []rune(v)
		if len(r) > 1000 { // a literal holds at most 4000 bytes
			var parts []string
			for i := 0; i < len(r); i += 1000 {
				parts = append(parts, "TO_CLOB("+q(string(r[i:min(i+1000, len(r))]))+")")
			}
			return strings.Join(parts, "\n    || ")
		}
	}
	return q(v)
}
