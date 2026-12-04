package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/godror/godror"
)

// Loading rows into a table (the importer). Rows arrive already converted
// to strings: numbers as "-12.5", dates as "YYYY-MM-DD HH24:MI:SS.FF6", RAW
// as hex, "" = NULL. They are inserted in batches with array binding; a
// batch that fails is rolled back to a savepoint and inserted row by row,
// so the failing rows can be reported and skipped.

// TableColumn is a column of a table with its data type.
type TableColumn struct {
	Name, Type string
	Length     int // CHAR_LENGTH of character columns
}

// TableColumns returns a table's columns in column order, or none when the
// table doesn't exist (or isn't visible). owner "" is the current schema.
func (c *Conn) TableColumns(ctx context.Context, owner, table string) ([]TableColumn, error) {
	rows, err := c.metaQuery(ctx, `select column_name, data_type, to_char(char_length) from all_tab_columns
		where owner = nvl(:1, sys_context('userenv', 'current_schema')) and table_name = :2
		order by column_id`, owner, table)
	if err != nil {
		return nil, err
	}
	out := make([]TableColumn, len(rows))
	for i, r := range rows {
		n := 0
		fmt.Sscan(r[2], &n)
		out[i] = TableColumn{Name: r[0], Type: r[1], Length: n}
	}
	return out, nil
}

// ImportColumn is a column rows are loaded into, with how its values are
// sent: "num", "date", "raw", "clob" or "str".
type ImportColumn struct {
	Name, Kind string
}

// longLOB is the size from which a CLOB value can't go in an array bind.
const longLOB = 32000

// importSQL is the INSERT statement for the columns.
func importSQL(owner, table string, cols []ImportColumn) string {
	names := make([]string, len(cols))
	vals := make([]string, len(cols))
	for i, c := range cols {
		names[i] = quoteName(c.Name)
		p := fmt.Sprintf(":%d", i+1)
		switch c.Kind {
		case "date":
			vals[i] = "to_timestamp(" + p + ", 'YYYY-MM-DD HH24:MI:SS.FF6')"
		case "raw":
			vals[i] = "hextoraw(" + p + ")"
		default:
			vals[i] = p
		}
	}
	return fmt.Sprintf("insert into %s (%s) values (%s)", tableName(owner, table), strings.Join(names, ", "), strings.Join(vals, ", "))
}

// ImportRows inserts rows (one value per column, converted as described
// above) in the tab's transaction. A row Oracle refuses is passed to bad
// (its index in rows and the error) and skipped; with stop set the first
// such row ends the load with its error instead. It returns the number of
// rows inserted.
func (c *Conn) ImportRows(ctx context.Context, owner, table string, cols []ImportColumn, rows [][]string, stop bool, bad func(int, error)) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.sc == nil {
		return 0, sql.ErrConnDone
	}
	if c.ReadOnly {
		return 0, fmt.Errorf("connection %q is read-only", c.Name)
	}
	ex, err := c.dmlExecer()
	if err != nil {
		return 0, err
	}
	stmt := importSQL(owner, table, cols)

	// array bind: one slice per column
	long := false
	args := make([]any, len(cols))
	for j, col := range cols {
		switch col.Kind {
		case "num":
			v := make([]godror.Number, len(rows))
			for i, r := range rows {
				v[i] = godror.Number(r[j])
			}
			args[j] = v
		default:
			v := make([]string, len(rows))
			for i, r := range rows {
				v[i] = r[j]
				if col.Kind == "clob" && len(r[j]) > longLOB {
					long = true
				}
			}
			args[j] = v
		}
	}
	if !long && len(rows) > 1 {
		if _, err := ex.ExecContext(ctx, "savepoint sqlcli_import"); err != nil {
			return 0, err
		}
		if _, err := ex.ExecContext(ctx, stmt, args...); err == nil {
			return len(rows), nil
		} else if ctx.Err() != nil {
			return 0, err
		}
		if _, err := ex.ExecContext(ctx, "rollback to savepoint sqlcli_import"); err != nil {
			return 0, err
		}
	}
	// row by row: find (and skip) the rows Oracle refuses
	n := 0
	one := make([]any, len(cols))
	for i, r := range rows {
		for j, col := range cols {
			switch {
			case col.Kind == "num":
				one[j] = godror.Number(r[j])
			case col.Kind == "clob" && len(r[j]) > longLOB:
				one[j] = godror.Lob{IsClob: true, Reader: strings.NewReader(r[j])}
			default:
				one[j] = r[j]
			}
		}
		if _, err := ex.ExecContext(ctx, stmt, one...); err != nil {
			if ctx.Err() != nil {
				return n, err
			}
			if stop {
				return n, fmt.Errorf("row %d: %w", i+1, err)
			}
			if bad != nil {
				bad(i, err)
			}
			continue
		}
		n++
	}
	return n, nil
}

// DeleteAllRows deletes every row of a table in the tab's transaction (the
// import's "delete first"; F8 brings them back).
func (c *Conn) DeleteAllRows(ctx context.Context, owner, table string) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.sc == nil {
		return 0, sql.ErrConnDone
	}
	if c.ReadOnly {
		return 0, fmt.Errorf("connection %q is read-only", c.Name)
	}
	ex, err := c.dmlExecer()
	if err != nil {
		return 0, err
	}
	r, err := ex.ExecContext(ctx, "delete from "+tableName(owner, table))
	if err != nil {
		return 0, err
	}
	n, _ := r.RowsAffected()
	return n, nil
}

// ExecDDLAutonomous runs a DDL statement in an autonomous transaction, so
// the DDL's implicit commit doesn't commit the tab's open transaction (the
// rows of an earlier import stay uncommitted, F8 can still undo them).
func (c *Conn) ExecDDLAutonomous(ctx context.Context, ddl string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.sc == nil {
		return sql.ErrConnDone
	}
	if c.ReadOnly {
		return fmt.Errorf("connection %q is read-only", c.Name)
	}
	var ex execer = c.sc
	if c.tx != nil {
		ex = c.tx
	}
	_, err := ex.ExecContext(ctx, "declare pragma autonomous_transaction; begin execute immediate :1; end;", ddl)
	return err
}
