package db

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/godror/godror"
)

// ObjectInfo is a database object offered by code completion.
type ObjectInfo struct {
	Name string
	Type string // TABLE, VIEW, SYNONYM, SEQUENCE, PACKAGE, ..., or PUBLIC SYNONYM
}

// metaQuery runs a read-only data-dictionary query in the session without
// touching an open result cursor. Callers pass a context without a
// deadline: godror can leave a deadline behind as an Oracle call timeout.
func (c *Conn) metaQuery(ctx context.Context, query string, args ...any) ([][]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.sc == nil {
		return nil, sql.ErrConnDone
	}
	var q interface {
		QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	} = c.sc
	if c.tx != nil {
		q = c.tx
	}
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var out [][]string
	vals := make([]sql.NullString, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := make([]string, len(cols))
		for i, v := range vals {
			row[i] = v.String
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// Objects lists the current schema's tables, views, synonyms, sequences
// and stored code, plus public synonyms (DUAL, DBMS_OUTPUT, ...).
func (c *Conn) Objects(ctx context.Context) ([]ObjectInfo, error) {
	rows, err := c.metaQuery(ctx, `
		select object_name, object_type from user_objects
		 where object_type in ('TABLE', 'VIEW', 'SYNONYM', 'SEQUENCE', 'PACKAGE', 'PROCEDURE',
		                       'FUNCTION', 'MATERIALIZED VIEW', 'TYPE')
		   and object_name not like 'BIN$%'
		union all
		select synonym_name, 'PUBLIC SYNONYM' from all_synonyms
		 where owner = 'PUBLIC' and synonym_name not like '%/%'`)
	if err != nil {
		return nil, err
	}
	out := make([]ObjectInfo, len(rows))
	for i, r := range rows {
		out[i] = ObjectInfo{Name: r[0], Type: r[1]}
	}
	return out, nil
}

// Columns returns the column names of a table or view, in column order.
// Without an owner it looks in the current schema, then follows a private
// or public synonym of that name.
func (c *Conn) Columns(ctx context.Context, owner, table string) ([]string, error) {
	query := `select column_name from all_tab_columns where owner = :1 and table_name = :2 order by column_id`
	names := func(rows [][]string) []string {
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = r[0]
		}
		return out
	}
	if owner != "" {
		rows, err := c.metaQuery(ctx, query, owner, table)
		return names(rows), err
	}
	rows, err := c.metaQuery(ctx, `select column_name from all_tab_columns
		where owner = sys_context('userenv', 'current_schema') and table_name = :1 order by column_id`, table)
	if err != nil || len(rows) > 0 {
		return names(rows), err
	}
	syn, err := c.metaQuery(ctx, `select table_owner, table_name from all_synonyms
		where synonym_name = :1 and owner in (sys_context('userenv', 'current_schema'), 'PUBLIC')
		order by decode(owner, 'PUBLIC', 2, 1)`, table)
	if err != nil || len(syn) == 0 {
		return nil, err
	}
	rows, err = c.metaQuery(ctx, query, syn[0][0], strings.TrimSpace(syn[0][1]))
	return names(rows), err
}

// Member is a function or procedure of a package.
type Member struct {
	Name       string
	IsFunction bool
}

// Members returns the functions and procedures of a package, in declaration
// order (overloads once). Without an owner it looks in the current schema,
// then follows a private or public synonym (DBMS_OUTPUT -> SYS.DBMS_OUTPUT).
func (c *Conn) Members(ctx context.Context, owner, pkg string) ([]Member, error) {
	query := `
		select p.procedure_name, max(case when a.position = 0 then 1 else 0 end)
		  from all_procedures p
		  left join all_arguments a
		    on a.owner = p.owner and a.package_name = p.object_name
		   and a.object_name = p.procedure_name and a.position = 0
		 where p.owner = %s and p.object_name = :%d and p.procedure_name is not null
		 group by p.procedure_name
		 order by min(p.subprogram_id)`
	toMembers := func(rows [][]string) []Member {
		out := make([]Member, len(rows))
		for i, r := range rows {
			out[i] = Member{Name: r[0], IsFunction: r[1] == "1"}
		}
		return out
	}
	if owner != "" {
		rows, err := c.metaQuery(ctx, fmt.Sprintf(query, ":1", 2), owner, pkg)
		return toMembers(rows), err
	}
	rows, err := c.metaQuery(ctx, fmt.Sprintf(query, "sys_context('userenv', 'current_schema')", 1), pkg)
	if err != nil || len(rows) > 0 {
		return toMembers(rows), err
	}
	syn, err := c.metaQuery(ctx, `select table_owner, table_name from all_synonyms
		where synonym_name = :1 and owner in (sys_context('userenv', 'current_schema'), 'PUBLIC')
		order by decode(owner, 'PUBLIC', 2, 1)`, pkg)
	if err != nil || len(syn) == 0 {
		return nil, err
	}
	rows, err = c.metaQuery(ctx, fmt.Sprintf(query, ":1", 2), syn[0][0], syn[0][1])
	return toMembers(rows), err
}

// SchemaObject is an object of the current schema for the object tree.
type SchemaObject struct {
	Type, Name string
	Valid      bool
}

// SchemaObjects lists the current schema's objects for the object tree.
func (c *Conn) SchemaObjects(ctx context.Context) ([]SchemaObject, error) {
	rows, err := c.metaQuery(ctx, `
		select object_type, object_name, status from user_objects
		 where object_type not in ('PACKAGE BODY', 'TYPE BODY', 'LOB', 'LOB PARTITION', 'LOB SUBPARTITION',
		                           'TABLE PARTITION', 'TABLE SUBPARTITION', 'INDEX PARTITION', 'INDEX SUBPARTITION')
		   and object_name not like 'BIN$%'
		 order by object_name`)
	if err != nil {
		return nil, err
	}
	out := make([]SchemaObject, len(rows))
	for i, r := range rows {
		out[i] = SchemaObject{Type: r[0], Name: r[1], Valid: r[2] == "VALID"}
	}
	return out, nil
}

// ColumnInfo is a column with its type as SQL*Plus DESCRIBE shows it.
type ColumnInfo struct {
	Name, Type string
	NotNull    bool
}

// ColumnInfos returns the columns of a table or view of the current schema.
func (c *Conn) ColumnInfos(ctx context.Context, table string) ([]ColumnInfo, error) {
	rows, err := c.metaQuery(ctx, `
		select column_name, nullable, data_type, to_char(data_length), to_char(data_precision),
		       to_char(data_scale), to_char(char_length), char_used
		  from user_tab_columns where table_name = :1 order by column_id`, table)
	if err != nil {
		return nil, err
	}
	out := make([]ColumnInfo, len(rows))
	for i, r := range rows {
		out[i] = ColumnInfo{Name: r[0], NotNull: r[1] == "N", Type: columnType(r[2], r[3], r[4], r[5], r[6], r[7])}
	}
	return out, nil
}

// metadataTypes maps an object type to the DBMS_METADATA object types whose
// DDL makes it up (a package is its spec, then its body).
var metadataTypes = map[string][]string{
	"TABLE": {"TABLE"}, "VIEW": {"VIEW"}, "MATERIALIZED VIEW": {"MATERIALIZED_VIEW"},
	"PACKAGE": {"PACKAGE_SPEC", "PACKAGE_BODY"}, "TYPE": {"TYPE_SPEC", "TYPE_BODY"},
	"PROCEDURE": {"PROCEDURE"}, "FUNCTION": {"FUNCTION"}, "SEQUENCE": {"SEQUENCE"},
	"SYNONYM": {"SYNONYM"}, "TRIGGER": {"TRIGGER"}, "INDEX": {"INDEX"},
	"JAVA SOURCE": {"JAVA_SOURCE"}, "DATABASE LINK": {"DB_LINK"}, "JOB": {"PROCOBJ"},
	"PROGRAM": {"PROCOBJ"}, "SCHEDULE": {"PROCOBJ"},
}

// DDL returns the DDL of an object of the current schema from
// DBMS_METADATA.GET_DDL, with statement terminators (";" and "/") so it can
// be run as it is. A package (or type) is its spec followed by its body; a
// missing body is left out. It doesn't open a transaction.
func (c *Conn) DDL(ctx context.Context, objectType, name string) (string, error) {
	parts, ok := metadataTypes[objectType]
	if !ok { // other types: DBMS_METADATA's name is mostly the type with "_"
		parts = []string{strings.ReplaceAll(objectType, " ", "_")}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.sc == nil {
		return "", sql.ErrConnDone
	}
	var q execer = c.sc
	if c.tx != nil {
		q = c.tx
	}
	// session settings for GET_DDL: end statements with ; and /
	if _, err := q.ExecContext(ctx, `begin
		dbms_metadata.set_transform_param(dbms_metadata.session_transform, 'SQLTERMINATOR', true);
		dbms_metadata.set_transform_param(dbms_metadata.session_transform, 'PRETTY', true);
	end;`); err != nil {
		return "", err
	}
	if objectType == "JAVA SOURCE" { // DBMS_METADATA drops the line breaks of Java sources
		return javaSourceDDL(ctx, q, name)
	}
	var out []string
	for i, mt := range parts {
		rows, err := queryRows(ctx, q, `select dbms_metadata.get_ddl(:1, :2) from dual`, mt, name)
		if err != nil {
			if i > 0 && strings.Contains(err.Error(), "ORA-31603") { // e.g. a package without a body
				continue
			}
			return "", err
		}
		if len(rows) > 0 {
			out = append(out, strings.Trim(strings.TrimLeft(rows[0][0], "\n"), "\n "))
		}
	}
	return strings.Join(out, "\n\n") + "\n", nil
}

// javaSourceDDL builds the DDL of a Java source from USER_SOURCE, keeping
// its lines, as CREATE OR REPLACE AND COMPILE so it can be run again.
func javaSourceDDL(ctx context.Context, q execer, name string) (string, error) {
	rows, err := queryRows(ctx, q, `select sys_context('userenv', 'current_schema'), text
		from user_source where type = 'JAVA SOURCE' and name = :1 order by line`, name)
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", fmt.Errorf("ORA-31603: object %q of type JAVA SOURCE not found in schema", name)
	}
	quote := func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
	var b strings.Builder
	fmt.Fprintf(&b, "CREATE OR REPLACE AND COMPILE JAVA SOURCE NAMED %s.%s AS\n", quote(rows[0][0]), quote(name))
	for _, r := range rows {
		b.WriteString(strings.TrimRight(r[1], "\r\n"))
		b.WriteByte('\n')
	}
	b.WriteString("/\n")
	return b.String(), nil
}

// ColumnType returns a table column's data type (e.g. "NUMBER", "DATE",
// "TIMESTAMP(6)", "VARCHAR2"), or an error if the table has no such column.
func (c *Conn) ColumnType(ctx context.Context, owner, table, column string) (string, error) {
	rows, err := c.metaQuery(ctx, `select data_type from all_tab_columns
		where owner = nvl(:1, sys_context('userenv', 'current_schema')) and table_name = :2 and column_name = :3`,
		owner, table, column)
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", fmt.Errorf("%s is not a column of %s (computed columns and aliases can't be edited)", column, table)
	}
	return rows[0][0], nil
}

// UpdateCell sets one column of the row with the given ROWID:
// UPDATE owner.table SET column = :value WHERE ROWID = :rowid. The value is
// converted for the column type (numbers with '.', dates as
// "YYYY-MM-DD HH24:MI:SS"); null sets NULL. Like other DML it runs in the
// open transaction (or starts one) unless auto-commit is on. An open result
// cursor stays open.
func (c *Conn) UpdateCell(ctx context.Context, owner, table, column, colType, value string, null bool, rowid string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.sc == nil {
		return sql.ErrConnDone
	}
	if c.ReadOnly {
		return fmt.Errorf("connection %q is read-only", c.Name)
	}
	var arg any
	if null {
		arg = nil
	} else {
		v, err := bindValue(colType, value)
		if err != nil {
			return err
		}
		arg = v
	}
	stmt := fmt.Sprintf("update %s set %s = :1 where rowid = chartorowid(:2)", tableName(owner, table), quoteName(column))
	ex, err := c.dmlExecer()
	if err != nil {
		return err
	}
	r, err := ex.ExecContext(ctx, stmt, arg, rowid)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return fmt.Errorf("the row was not found (deleted meanwhile?): %d rows updated", n)
	}
	return nil
}

// bindValue converts a typed-in value for a column type.
func bindValue(colType, value string) (any, error) {
	t := strings.ToUpper(colType)
	switch {
	case t == "NUMBER" || t == "FLOAT" || t == "BINARY_FLOAT" || t == "BINARY_DOUBLE" || t == "INTEGER":
		v := strings.ReplaceAll(strings.TrimSpace(value), ",", ".")
		if !reNumberValue.MatchString(v) {
			return nil, fmt.Errorf("%q is not a number", value)
		}
		return godror.Number(v), nil
	case t == "DATE" || strings.HasPrefix(t, "TIMESTAMP"):
		v := strings.TrimSpace(value)
		for _, layout := range []string{"2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02"} {
			if tm, err := time.ParseInLocation(layout, v, time.Local); err == nil {
				return tm, nil
			}
		}
		return nil, fmt.Errorf("%q is not a date: use YYYY-MM-DD [HH:MI[:SS]]", value)
	case strings.HasSuffix(t, "CLOB"): // as a LOB: a string bind is limited to 32k
		return godror.Lob{IsClob: true, Reader: strings.NewReader(value)}, nil
	case strings.Contains(t, "CHAR"):
		return value, nil
	}
	return nil, fmt.Errorf("columns of type %s can't be edited here", colType)
}

var reNumberValue = regexp.MustCompile(`^[-+]?(\d+\.?\d*|\.\d+)([eE][-+]?\d+)?$`)

// quoteName quotes an identifier unless it's a plain upper-case name.
func quoteName(s string) string {
	if regexp.MustCompile(`^[A-Z][A-Z0-9_$#]*$`).MatchString(s) {
		return s
	}
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// ColumnTypes returns the data types of a table's columns by column name.
func (c *Conn) ColumnTypes(ctx context.Context, owner, table string) (map[string]string, error) {
	rows, err := c.metaQuery(ctx, `select column_name, data_type from all_tab_columns
		where owner = nvl(:1, sys_context('userenv', 'current_schema')) and table_name = :2`, owner, table)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("table %s not found", table)
	}
	out := map[string]string{}
	for _, r := range rows {
		out[r[0]] = r[1]
	}
	return out, nil
}

// dmlExecer returns where DML runs: the open transaction, a new one (unless
// auto-commit is on), or the session. Callers hold c.mu.
func (c *Conn) dmlExecer() (execer, error) {
	if c.tx == nil && !c.auto {
		tx, err := c.sc.BeginTx(context.Background(), nil)
		if err != nil {
			return nil, err
		}
		c.tx = tx
	}
	if c.tx != nil {
		return c.tx, nil
	}
	return c.sc, nil
}

func (c *Conn) checkWritable() error {
	if c.closed || c.sc == nil {
		return sql.ErrConnDone
	}
	if c.ReadOnly {
		return fmt.Errorf("connection %q is read-only", c.Name)
	}
	return nil
}

func tableName(owner, table string) string {
	if owner != "" {
		return quoteName(owner) + "." + quoteName(table)
	}
	return quoteName(table)
}

// InsertRow inserts one row: INSERT INTO table (cols) VALUES (:1, ...)
// RETURNING ROWID. Values are converted for the column types; an empty
// value is NULL. It returns the new row's ROWID.
func (c *Conn) InsertRow(ctx context.Context, owner, table string, cols, types, values []string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.checkWritable(); err != nil {
		return "", err
	}
	if len(cols) == 0 {
		return "", fmt.Errorf("no columns to insert")
	}
	names := make([]string, len(cols))
	marks := make([]string, len(cols))
	args := make([]any, 0, len(cols)+1)
	for i, col := range cols {
		names[i], marks[i] = quoteName(col), fmt.Sprintf(":%d", i+1)
		if values[i] == "" {
			args = append(args, nil)
			continue
		}
		v, err := bindValue(types[i], values[i])
		if err != nil {
			return "", fmt.Errorf("%s: %w", col, err)
		}
		args = append(args, v)
	}
	var rowid string
	args = append(args, sql.Out{Dest: &rowid})
	stmt := fmt.Sprintf("insert into %s (%s) values (%s) returning rowidtochar(rowid) into :%d",
		tableName(owner, table), strings.Join(names, ", "), strings.Join(marks, ", "), len(cols)+1)
	ex, err := c.dmlExecer()
	if err != nil {
		return "", err
	}
	if _, err := ex.ExecContext(ctx, stmt, args...); err != nil {
		return "", err
	}
	return rowid, nil
}

// DeleteRow deletes the row with the given ROWID.
func (c *Conn) DeleteRow(ctx context.Context, owner, table, rowid string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.checkWritable(); err != nil {
		return err
	}
	ex, err := c.dmlExecer()
	if err != nil {
		return err
	}
	r, err := ex.ExecContext(ctx, fmt.Sprintf("delete from %s where rowid = chartorowid(:1)", tableName(owner, table)), rowid)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return fmt.Errorf("the row was not found (deleted meanwhile?)")
	}
	return nil
}

// compileStmts maps an object type to its ALTER ... COMPILE statement and
// the USER_ERRORS types that hold its errors.
var compileStmts = map[string]struct {
	stmt  string
	kinds []string
}{
	"PACKAGE":           {"alter package %s compile", []string{"PACKAGE", "PACKAGE BODY"}},
	"TYPE":              {"alter type %s compile", []string{"TYPE", "TYPE BODY"}},
	"PROCEDURE":         {"alter procedure %s compile", []string{"PROCEDURE"}},
	"FUNCTION":          {"alter function %s compile", []string{"FUNCTION"}},
	"TRIGGER":           {"alter trigger %s compile", []string{"TRIGGER"}},
	"VIEW":              {"alter view %s compile", []string{"VIEW"}},
	"MATERIALIZED VIEW": {"alter materialized view %s compile", []string{"MATERIALIZED VIEW"}},
	"SYNONYM":           {"alter synonym %s compile", nil},
	"JAVA SOURCE":       {"alter java source %s compile", []string{"JAVA SOURCE", "JAVA CLASS"}},
	"JAVA CLASS":        {"alter java class %s resolve", []string{"JAVA CLASS"}},
}

// CanCompile reports whether Compile handles an object type.
func CanCompile(objType string) bool { _, ok := compileStmts[objType]; return ok }

// Compile recompiles an object of the current schema (ALTER ... COMPILE)
// and returns a Result whose Message says whether it is valid and whose
// Errors list the compilation errors. Like any DDL it commits an open
// transaction.
func (c *Conn) Compile(ctx context.Context, objType, name string) (*Result, error) {
	cs, ok := compileStmts[objType]
	if !ok {
		return nil, fmt.Errorf("a %s can't be compiled", strings.ToLower(objType))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.sc == nil {
		return nil, sql.ErrConnDone
	}
	if c.ReadOnly {
		return nil, fmt.Errorf("connection %q is read-only", c.Name)
	}
	start := time.Now()
	var ex execer = c.sc
	if c.tx != nil {
		ex = c.tx
	}
	_, err := ex.ExecContext(ctx, fmt.Sprintf(cs.stmt, quoteName(name)))
	if err != nil && !strings.Contains(err.Error(), "ORA-24344") { // 24344: compiled with errors
		return nil, err
	}
	res := &Result{Duration: time.Since(start)}
	for _, k := range cs.kinds {
		errs := c.compileErrors(ex, k, "", name)
		if len(errs) > 0 && len(cs.kinds) > 1 {
			res.Errors = append(res.Errors, k+":")
		}
		res.Errors = append(res.Errors, errs...)
	}
	if len(cs.kinds) > 0 {
		c.lastObj = [3]string{cs.kinds[0], "", name} // for SHOW ERRORS
	}
	status := ""
	if rows, err := queryRows(ctx, ex, `select status from user_objects
		where object_name = :1 and object_type = :2`, name, objType); err == nil && len(rows) > 0 {
		status = rows[0][0]
	}
	switch {
	case len(res.Errors) > 0:
		res.Message = fmt.Sprintf("%s %s compiled with errors.", objType, name)
	case status == "INVALID":
		res.Message = fmt.Sprintf("%s %s compiled but is still INVALID.", objType, name)
	default:
		res.Message = fmt.Sprintf("%s %s compiled.", objType, name)
	}
	if c.tx != nil { // the DDL committed the open transaction
		_ = c.tx.Commit()
		c.tx = nil
		res.Message += " (open transaction was committed by DDL)"
	}
	return res, nil
}

// SearchSource finds text (case-insensitive) in the source of the current
// schema's procedures, functions, packages and package bodies, types,
// triggers and Java sources (USER_SOURCE) and views (USER_VIEWS.TEXT, a
// LONG, searched here line by line). It returns at most limit matching
// lines as a result (OBJECT_TYPE, OBJECT_NAME, LINE, TEXT) and every
// matching object as [object type, name], bodies under their package or
// type (PACKAGE BODY -> PACKAGE).
func (c *Conn) SearchSource(ctx context.Context, text string, limit int) (*Result, [][2]string, error) {
	start := time.Now()
	rows, err := c.metaQuery(ctx, `
		select type, name, to_char(line), text from user_source
		 where instr(upper(text), upper(:1)) > 0
		   and type in ('PROCEDURE', 'FUNCTION', 'PACKAGE', 'PACKAGE BODY', 'TYPE', 'TYPE BODY', 'TRIGGER', 'JAVA SOURCE')
		 order by name, type, line`, text)
	if err != nil {
		return nil, nil, err
	}
	views, err := c.metaQuery(ctx, `select view_name, text from user_views order by view_name`)
	if err != nil {
		return nil, nil, err
	}
	needle := strings.ToUpper(text)
	for _, v := range views {
		src := strings.ReplaceAll(v[1], "\r\n", "\n")
		for i, l := range strings.Split(src, "\n") {
			if strings.Contains(strings.ToUpper(l), needle) {
				rows = append(rows, []string{"VIEW", v[0], fmt.Sprint(i + 1), l})
			}
		}
	}
	res := &Result{IsQuery: true, Columns: []string{"OBJECT_TYPE", "OBJECT_NAME", "LINE", "TEXT"},
		Types: []string{"VARCHAR2", "VARCHAR2", "NUMBER", "VARCHAR2"}}
	objects := map[string]bool{}
	var objs [][2]string
	for _, r := range rows {
		objects[r[0]+"\x00"+r[1]] = true
		if typ := strings.TrimSuffix(r[0], " BODY"); !objects[typ+"\x01"+r[1]] {
			objects[typ+"\x01"+r[1]] = true
			objs = append(objs, [2]string{typ, r[1]})
		}
		if len(res.Rows) < limit {
			line := strings.TrimRight(strings.ReplaceAll(r[3], "\t", "    "), "\r\n ")
			res.Rows = append(res.Rows, []string{r[0], r[1], r[2], strings.TrimLeft(line, " ")})
		}
	}
	res.Message = fmt.Sprintf("%d line(s) in %d object(s) contain %q.", len(rows), len(objs), text)
	if len(rows) > limit {
		res.Message = fmt.Sprintf("%d line(s) in %d object(s) contain %q; the first %d are shown.", len(rows), len(objs), text, limit)
	}
	res.Duration = time.Since(start)
	return res, objs, nil
}

// ForeignKeys returns a table's foreign keys as "COL1, COL2 -> TABLE(COL1, COL2)"
// (current schema).
func (c *Conn) ForeignKeys(ctx context.Context, table string) ([]string, error) {
	rows, err := c.metaQuery(ctx, `
		select c.constraint_name,
		       listagg(cc.column_name, ', ') within group (order by cc.position),
		       r.table_name,
		       (select listagg(rc.column_name, ', ') within group (order by rc.position)
		          from user_cons_columns rc where rc.constraint_name = c.r_constraint_name)
		  from user_constraints c
		  join user_cons_columns cc on cc.constraint_name = c.constraint_name
		  join user_constraints r on r.constraint_name = c.r_constraint_name
		 where c.constraint_type = 'R' and c.table_name = :1
		 group by c.constraint_name, r.table_name, c.r_constraint_name
		 order by c.constraint_name`, table)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = fmt.Sprintf("%s -> %s(%s)", r[1], r[2], r[3])
	}
	return out, nil
}

// ParseCheck lets Oracle parse a query or DML statement without running it
// (DBMS_SQL.PARSE checks names, types and privileges); other statements
// are not checked (parsing DDL would run it). It doesn't open a transaction.
func (c *Conn) ParseCheck(ctx context.Context, stmt string) (bool, error) {
	switch FirstKeyword(stmt) {
	case "SELECT", "WITH", "INSERT", "UPDATE", "DELETE", "MERGE":
	default:
		return false, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.sc == nil {
		return false, sql.ErrConnDone
	}
	var ex execer = c.sc
	if c.tx != nil {
		ex = c.tx
	}
	_, err := ex.ExecContext(ctx, `declare
		c integer := dbms_sql.open_cursor;
	begin
		dbms_sql.parse(c, :1, dbms_sql.native);
		dbms_sql.close_cursor(c);
	exception when others then
		dbms_sql.close_cursor(c);
		raise;
	end;`, Normalize(stmt))
	return true, err
}

// SchemaColumn is a column of the current schema with its table, type and comment.
type SchemaColumn struct {
	Table, Name, Type, Comment string
	NotNull                    bool
}

// SchemaColumns returns every column of the current schema's tables and
// views (one query), in table and column order.
func (c *Conn) SchemaColumns(ctx context.Context) ([]SchemaColumn, error) {
	rows, err := c.metaQuery(ctx, `
		select c.table_name, c.column_name, c.nullable, c.data_type, to_char(c.data_length), to_char(c.data_precision),
		       to_char(c.data_scale), to_char(c.char_length), c.char_used, substr(cc.comments, 1, 120)
		  from user_tab_columns c
		  left join user_col_comments cc on cc.table_name = c.table_name and cc.column_name = c.column_name
		 where c.table_name not like 'BIN$%'
		 order by c.table_name, c.column_id`)
	if err != nil {
		return nil, err
	}
	out := make([]SchemaColumn, len(rows))
	for i, r := range rows {
		out[i] = SchemaColumn{Table: r[0], Name: r[1], NotNull: r[2] == "N", Type: columnType(r[3], r[4], r[5], r[6], r[7], r[8]), Comment: r[9]}
	}
	return out, nil
}

// SchemaComments returns the comments of the current schema's tables and views.
func (c *Conn) SchemaComments(ctx context.Context) (map[string]string, error) {
	rows, err := c.metaQuery(ctx, `select table_name, substr(comments, 1, 200) from user_tab_comments where comments is not null`)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range rows {
		out[r[0]] = r[1]
	}
	return out, nil
}

// SchemaForeignKeys returns every foreign key of the current schema by
// table, as "COL1, COL2 -> TABLE(COL1, COL2)" (one query).
func (c *Conn) SchemaForeignKeys(ctx context.Context) (map[string][]string, error) {
	rows, err := c.metaQuery(ctx, `
		select c.table_name,
		       listagg(cc.column_name, ', ') within group (order by cc.position),
		       r.table_name,
		       (select listagg(rc.column_name, ', ') within group (order by rc.position)
		          from user_cons_columns rc where rc.constraint_name = c.r_constraint_name)
		  from user_constraints c
		  join user_cons_columns cc on cc.constraint_name = c.constraint_name
		  join user_constraints r on r.constraint_name = c.r_constraint_name
		 where c.constraint_type = 'R'
		 group by c.table_name, c.constraint_name, r.table_name, c.r_constraint_name
		 order by c.table_name, c.constraint_name`)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, r := range rows {
		out[r[0]] = append(out[r[0]], fmt.Sprintf("%s -> %s(%s)", r[1], r[2], r[3]))
	}
	return out, nil
}

// AISkill is a row of the AI_SKILL table: notes for the AI (what the
// tables mean, joins, units, examples). AppliesTo is ALL, SQL, FIX or
// INLINE.
type AISkill struct{ Name, AppliesTo, Content string }

// AISkillTable is the DDL of the AI_SKILL table.
const AISkillTable = `create table ai_skill (
  id          number generated by default as identity primary key,
  name        varchar2(100) not null,
  applies_to  varchar2(10) default 'ALL' not null
              check (applies_to in ('ALL', 'SQL', 'FIX', 'INLINE')),
  enabled     varchar2(1) default 'Y' not null check (enabled in ('Y', 'N')),
  sort_order  number default 100 not null,
  content     clob not null,
  updated_at  date default sysdate not null
)`

// AISkills reads the enabled rows of the schema's AI_SKILL table (a
// synonym works too), in sort order. found = false when there is no such
// table.
func (c *Conn) AISkills(ctx context.Context) (skills []AISkill, found bool, err error) {
	rows, err := c.metaQuery(ctx, `select name, upper(nvl(applies_to, 'ALL')), content
  from ai_skill
 where nvl(upper(enabled), 'Y') = 'Y'
 order by nvl(sort_order, 100), name`)
	if err != nil {
		if strings.Contains(err.Error(), "ORA-00942") {
			return nil, false, nil
		}
		return nil, true, err
	}
	for _, r := range rows {
		skills = append(skills, AISkill{Name: r[0], AppliesTo: r[1], Content: r[2]})
	}
	return skills, true, nil
}
