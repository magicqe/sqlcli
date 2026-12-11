package ai

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"sqlcli/internal/complete"
	"sqlcli/internal/db"
)

// SchemaCache builds the schema description sent with a request: the
// object names of the schema, and the columns and foreign keys of the
// tables a statement uses (or whose name starts with the word being
// typed). It caches per connection; Reset after DDL.
type SchemaCache struct {
	mu    sync.Mutex
	conns map[string]*connSchema
}

type connSchema struct {
	objects []db.SchemaObject
	tables  map[string]string // table -> its description lines
}

func NewSchemaCache() *SchemaCache { return &SchemaCache{conns: map[string]*connSchema{}} }

// Reset forgets a connection's schema (after CREATE, ALTER, DROP ...).
func (s *SchemaCache) Reset(conn string) {
	s.mu.Lock()
	delete(s.conns, conn)
	s.mu.Unlock()
}

func (s *SchemaCache) get(ctx context.Context, conn *db.Conn) (*connSchema, error) {
	s.mu.Lock()
	cs := s.conns[conn.Name]
	s.mu.Unlock()
	if cs != nil {
		return cs, nil
	}
	objs, err := conn.SchemaObjects(ctx)
	if err != nil {
		return nil, err
	}
	cs = &connSchema{objects: objs, tables: map[string]string{}}
	s.mu.Lock()
	s.conns[conn.Name] = cs
	s.mu.Unlock()
	return cs, nil
}

// describe returns a table's columns and foreign keys.
func (s *SchemaCache) describe(ctx context.Context, conn *db.Conn, cs *connSchema, kind, table string) string {
	s.mu.Lock()
	d, ok := cs.tables[table]
	s.mu.Unlock()
	if ok {
		return d
	}
	cols, err := conn.ColumnInfos(ctx, table)
	if err != nil || len(cols) == 0 {
		return ""
	}
	parts := make([]string, len(cols))
	for i, c := range cols {
		parts[i] = c.Name + " " + c.Type
		if c.NotNull {
			parts[i] += " NOT NULL"
		}
	}
	d = fmt.Sprintf("%s %s (%s)", kind, table, strings.Join(parts, ", "))
	if kind == "TABLE" {
		if fks, err := conn.ForeignKeys(ctx, table); err == nil {
			for _, fk := range fks {
				d += "\n  foreign key " + fk
			}
		}
	}
	s.mu.Lock()
	cs.tables[table] = d
	s.mu.Unlock()
	return d
}

// maxNames is how many other object names are listed.
const maxNames = 400

// Build describes the schema for a request: stmt is the statement at the
// cursor, word the identifier being typed, max the tables described in full.
func (s *SchemaCache) Build(ctx context.Context, conn *db.Conn, stmt, word string, max int) (string, error) {
	cs, err := s.get(ctx, conn)
	if err != nil {
		return "", err
	}
	kinds := map[string]string{}
	var tables, views, code []string
	for _, o := range cs.objects {
		switch o.Type {
		case "TABLE", "MATERIALIZED VIEW":
			tables = append(tables, o.Name)
			kinds[o.Name] = "TABLE"
		case "VIEW":
			views = append(views, o.Name)
			kinds[o.Name] = "VIEW"
		case "PACKAGE", "PROCEDURE", "FUNCTION":
			code = append(code, strings.ToLower(o.Type)+" "+o.Name)
		}
	}
	// the tables to describe: those the statement uses, then name matches
	var pick []string
	seen := map[string]bool{}
	add := func(t string) {
		if _, ok := kinds[t]; ok && !seen[t] && len(pick) < max {
			seen[t] = true
			pick = append(pick, t)
		}
	}
	for _, r := range complete.TableRefs(stmt) {
		add(r.Name)
	}
	if w := strings.ToUpper(word); len(w) >= 2 {
		names := append(append([]string{}, tables...), views...)
		sort.Strings(names)
		for _, t := range names {
			if strings.HasPrefix(t, w) {
				add(t)
			}
		}
	}
	var b strings.Builder
	b.WriteString("Oracle database, current schema.\n")
	for _, t := range pick {
		if d := s.describe(ctx, conn, cs, kinds[t], t); d != "" {
			b.WriteString(d + "\n")
		}
	}
	list := func(label string, names []string) {
		if len(names) == 0 {
			return
		}
		if len(names) > maxNames {
			names = names[:maxNames]
		}
		b.WriteString(label + ": " + strings.Join(names, ", ") + "\n")
	}
	list("Tables", tables)
	list("Views", views)
	list("Code", code)
	return b.String(), nil
}
