package importer

import (
	"context"
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"sqlcli/internal/db"
)

// Options are the [import] settings.
type Options struct {
	BatchSize  int
	DateFormat string
	Decimal    string // "auto", "." or ","
	Stop       bool   // stop at the first refused row (else skip it into the .bad file)
}

// Mapping is a table column and the file column it gets its values from.
type Mapping struct {
	Column  db.TableColumn
	Kind    string // db.ImportColumn kind
	FileCol int    // index in Data.Columns
}

// Plan is what an import will do.
type Plan struct {
	Data        *Data
	Owner       string // "" = current schema
	Table       string
	Create      bool // the table doesn't exist: CreateSQL makes it
	CreateSQL   string
	Map         []Mapping // the columns that get values
	FileSkipped []string  // file columns without a table column
	TableNoData []string  // table columns not in the file (they get their defaults)
	Unsupported []string  // table columns whose type can't be imported (BLOB ...)
	conv        converter
}

// Prepare matches the file's columns to the table's by name (case-
// insensitive, spaces and - as _); a table that doesn't exist is planned
// as a new one with types guessed from the values.
func Prepare(ctx context.Context, conn *db.Conn, d *Data, owner, table string, opt Options) (*Plan, error) {
	dec := opt.Decimal
	if dec == "" || dec == "auto" {
		dec = "."
		if d.Format == "csv" && d.Sep == ';' {
			dec = ","
		}
	}
	p := &Plan{Data: d, Owner: owner, Table: table, conv: newConverter(dec, opt.DateFormat)}
	cols, err := conn.TableColumns(ctx, owner, table)
	if err != nil {
		return nil, err
	}
	if len(cols) == 0 { // a new table
		p.Create = true
		seen := map[string]int{}
		var defs []string
		for j, h := range d.Columns {
			name := identifier(h, j+1)
			if seen[name]++; seen[name] > 1 {
				name = fmt.Sprintf("%s_%d", name, seen[name])
			}
			vals := make([]string, len(d.Rows))
			for i, r := range d.Rows {
				vals[i] = r[j]
			}
			typ := p.conv.inferType(vals)
			defs = append(defs, fmt.Sprintf("  %s %s", name, typ))
			base := strings.SplitN(typ, "(", 2)[0]
			p.Map = append(p.Map, Mapping{Column: db.TableColumn{Name: name, Type: base}, Kind: kindOf(base), FileCol: j})
		}
		p.CreateSQL = fmt.Sprintf("create table %s (\n%s\n)", qualified(owner, table), strings.Join(defs, ",\n"))
		return p, nil
	}
	byName := map[string]int{}
	for j, h := range d.Columns {
		if _, dup := byName[matchName(h)]; !dup {
			byName[matchName(h)] = j
		}
	}
	used := map[int]bool{}
	for _, c := range cols {
		j, ok := byName[matchName(c.Name)]
		switch {
		case !ok:
			p.TableNoData = append(p.TableNoData, c.Name)
		case kindOf(c.Type) == "":
			p.Unsupported = append(p.Unsupported, fmt.Sprintf("%s (%s)", c.Name, c.Type))
			used[j] = true
		default:
			p.Map = append(p.Map, Mapping{Column: c, Kind: kindOf(c.Type), FileCol: j})
			used[j] = true
		}
	}
	for j, h := range d.Columns {
		if !used[j] {
			p.FileSkipped = append(p.FileSkipped, h)
		}
	}
	if len(p.Map) == 0 {
		return nil, fmt.Errorf("none of the file's columns (%s) is a column of %s", strings.Join(d.Columns, ", "), table)
	}
	return p, nil
}

func qualified(owner, table string) string {
	q := func(s string) string {
		if identifier(s, 0) == s {
			return s
		}
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	if owner != "" {
		return q(owner) + "." + q(table)
	}
	return q(table)
}

// Convert converts row i of the file for the mapped columns; the error
// names the column whose value doesn't fit.
func (p *Plan) Convert(i int) ([]string, error) {
	row := p.Data.Rows[i]
	out := make([]string, len(p.Map))
	for k, m := range p.Map {
		v, err := p.conv.value(row[m.FileCol], m.Kind)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", m.Column.Name, err)
		}
		out[k] = v
	}
	return out, nil
}

// Summary is the outcome of an import.
type Summary struct {
	Inserted, Skipped int
	Deleted           int64
	Created           bool
	BadFile           string // where the skipped rows were written ("" = none)
	Elapsed           time.Duration
}

// Message describes the summary.
func (s Summary) Message(table string) string {
	var b strings.Builder
	if s.Created {
		fmt.Fprintf(&b, "Table %s created (it stays after F8). ", table)
	}
	if s.Deleted > 0 {
		fmt.Fprintf(&b, "%d existing row(s) deleted. ", s.Deleted)
	}
	fmt.Fprintf(&b, "%d row(s) imported into %s", s.Inserted, table)
	if s.Skipped > 0 {
		fmt.Fprintf(&b, ", %d row(s) skipped (see %s)", s.Skipped, s.BadFile)
	}
	fmt.Fprintf(&b, " in %s. F9 commits, F8 rolls back.", s.Elapsed.Round(time.Millisecond))
	return b.String()
}

// Run carries out the plan: CREATE TABLE (a new table), DELETE (deleteFirst),
// then the rows in batches. progress counts the rows done; rows that don't
// convert or that Oracle refuses go to <file>.bad with the reason (or, with
// opt.Stop, end the import).
func (p *Plan) Run(ctx context.Context, conn *db.Conn, deleteFirst bool, opt Options, progress *atomic.Int64) (Summary, error) {
	start := time.Now()
	var sum Summary
	if p.Create { // in an autonomous transaction: the tab's open transaction stays open
		if err := conn.ExecDDLAutonomous(ctx, p.CreateSQL); err != nil {
			return sum, fmt.Errorf("creating %s: %w", p.Table, err)
		}
		sum.Created = true
	} else if deleteFirst {
		n, err := conn.DeleteAllRows(ctx, p.Owner, p.Table)
		if err != nil {
			return sum, err
		}
		sum.Deleted = n
	}
	cols := make([]db.ImportColumn, len(p.Map))
	for k, m := range p.Map {
		cols[k] = db.ImportColumn{Name: m.Column.Name, Kind: m.Kind}
	}
	bad := &badWriter{path: badPath(p.Data.Path), header: p.Data.Columns, sep: p.Data.Sep, json: p.Data.Format == "json"}
	defer bad.close()
	batch := max(opt.BatchSize, 1)
	var rows [][]string
	var index []int // file row of each row in the batch
	flush := func() error {
		if len(rows) == 0 {
			return nil
		}
		n, err := conn.ImportRows(ctx, p.Owner, p.Table, cols, rows, opt.Stop, func(k int, err error) {
			bad.add(index[k], p.Data.Rows[index[k]], db.CleanError(err))
		})
		sum.Inserted += n
		progress.Add(int64(len(rows)))
		rows, index = rows[:0], index[:0]
		return err
	}
	for i := range p.Data.Rows {
		if err := ctx.Err(); err != nil {
			return p.finish(sum, bad, start), err
		}
		v, err := p.Convert(i)
		if err != nil {
			if opt.Stop {
				return p.finish(sum, bad, start), fmt.Errorf("row %d: %w", i+1, err)
			}
			bad.add(i, p.Data.Rows[i], err.Error())
			progress.Add(1)
			continue
		}
		rows, index = append(rows, v), append(index, i)
		if len(rows) >= batch {
			if err := flush(); err != nil {
				return p.finish(sum, bad, start), err
			}
		}
	}
	err := flush()
	return p.finish(sum, bad, start), err
}

func (p *Plan) finish(sum Summary, bad *badWriter, start time.Time) Summary {
	sum.Skipped = bad.n
	if bad.n > 0 {
		sum.BadFile = bad.path
	}
	sum.Elapsed = time.Since(start)
	return sum
}

// badPath is where refused rows of a file go: data.csv -> data.bad
// (data.xlsx and data.json too, written as CSV).
func badPath(path string) string {
	return strings.TrimSuffix(path, filepath.Ext(path)) + ".bad"
}

// badWriter writes refused rows as CSV: ROW (the line or sheet row, for
// JSON the object's number), ERROR, then the file's columns.
type badWriter struct {
	path   string
	header []string
	sep    rune
	json   bool // ROW is the object's number, not a line / sheet row
	f      *os.File
	w      *csv.Writer
	n      int
}

func (b *badWriter) add(row int, vals []string, reason string) {
	b.n++
	if b.w == nil {
		f, err := os.Create(b.path)
		if err != nil {
			return
		}
		b.f, b.w = f, csv.NewWriter(f)
		if b.sep == ';' || b.sep == '\t' {
			b.w.Comma = b.sep
		}
		b.w.Write(append([]string{"ROW", "ERROR"}, b.header...))
	}
	num := row + 2 // the line / sheet row: the header is row 1
	if b.json {
		num = row + 1
	}
	out := []string{fmt.Sprint(num), reason}
	for _, v := range vals {
		if v == db.Null {
			v = ""
		}
		out = append(out, v)
	}
	b.w.Write(out)
}

func (b *badWriter) close() {
	if b.w != nil {
		b.w.Flush()
		b.f.Close()
	}
}
