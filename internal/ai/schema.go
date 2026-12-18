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
// object names of the schema, and the columns (with comments) and foreign
// keys of the tables that matter for the request. The whole schema's
// columns, comments and foreign keys are read once per connection (four
// queries) and cached; Reset after DDL.
type SchemaCache struct {
	mu    sync.Mutex
	conns map[string]*connSchema
}

type connSchema struct {
	objects  []db.SchemaObject
	cols     map[string][]db.SchemaColumn // table -> its columns
	comments map[string]string            // table -> its comment
	fks      map[string][]string          // table -> its foreign keys
	desc     map[string]string            // table -> its description (built once)
	shared   map[int]*sharedDesc          // max_tables -> the connection's shared description
	skills   []db.AISkill                 // the enabled rows of AI_SKILL
	skillsOK bool                         // the AI_SKILL table exists
	skillErr string                       // reading it failed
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
	cs = &connSchema{cols: map[string][]db.SchemaColumn{}, desc: map[string]string{}, shared: map[int]*sharedDesc{}}
	for _, o := range objs {
		if o.Name != skillTable { // the skills are sent as skills, not as a table
			cs.objects = append(cs.objects, o)
		}
	}
	if cols, err := conn.SchemaColumns(ctx); err == nil {
		for _, c := range cols {
			if c.Table != skillTable {
				cs.cols[c.Table] = append(cs.cols[c.Table], c)
			}
		}
	}
	var serr error
	cs.skills, cs.skillsOK, serr = conn.AISkills(ctx)
	if serr != nil {
		cs.skillErr = firstLine(serr.Error())
	}
	cs.comments, _ = conn.SchemaComments(ctx)
	cs.fks, _ = conn.SchemaForeignKeys(ctx)
	s.mu.Lock()
	s.conns[conn.Name] = cs
	s.mu.Unlock()
	return cs, nil
}

// describe returns a table's columns (with comments) and foreign keys.
func (s *SchemaCache) describe(cs *connSchema, kind, table string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, ok := cs.desc[table]; ok {
		return d
	}
	cols := cs.cols[table]
	if len(cols) == 0 {
		return ""
	}
	parts := make([]string, len(cols))
	for i, c := range cols {
		parts[i] = c.Name + " " + c.Type
		if c.NotNull {
			parts[i] += " NOT NULL"
		}
		if c.Comment != "" {
			parts[i] += " /* " + oneLine(c.Comment) + " */"
		}
	}
	d := fmt.Sprintf("%s %s (%s)", kind, table, strings.Join(parts, ", "))
	if cm := cs.comments[table]; cm != "" {
		d += " -- " + oneLine(cm)
	}
	for _, fk := range cs.fks[table] {
		d += "\n  foreign key " + fk
	}
	cs.desc[table] = d
	return d
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// maxNames is how many other object names are listed.
const maxNames = 400

// The description must fit the model's context with the instructions and
// the question: the shared part at most maxSharedChars (about 15,000
// tokens), a request's extra tables at most maxExtraChars.
const (
	maxSharedChars = 60000
	maxExtraChars  = 20000
)

// sharedDesc is a connection's shared description and the tables it
// describes in full.
type sharedDesc struct {
	text string
	in   map[string]bool
}

// Shared is the connection's description: the same text for every request
// (sorted, built once), so a provider can cache it. With at most max
// tables and views all are described in full; otherwise the max most
// connected ones (by foreign keys), a choice that doesn't depend on the
// request. Then the names of all tables, views and stored code.
func (s *SchemaCache) Shared(ctx context.Context, conn *db.Conn, max int) (string, error) {
	cs, err := s.get(ctx, conn)
	if err != nil {
		return "", err
	}
	return s.shared(cs, max).text, nil
}

func (s *SchemaCache) shared(cs *connSchema, max int) *sharedDesc {
	s.mu.Lock()
	sd := cs.shared[max]
	s.mu.Unlock()
	if sd != nil {
		return sd
	}
	kinds, names := cs.kinds()
	chosen := names
	if len(names) > max {
		degree := map[string]int{} // foreign keys from and to the table
		for t, fks := range cs.fks {
			degree[t] += len(fks)
			for _, fk := range fks {
				degree[fkTarget(fk)]++
			}
		}
		chosen = append([]string(nil), names...)
		sort.SliceStable(chosen, func(i, j int) bool { return degree[chosen[i]] > degree[chosen[j]] })
		chosen = chosen[:max]
		sort.Strings(chosen)
	}
	sd = &sharedDesc{in: map[string]bool{}}
	var b strings.Builder
	b.WriteString("Oracle database, current schema.\n")
	for _, t := range chosen {
		d := s.describe(cs, kinds[t], t)
		if d == "" || b.Len()+len(d) > maxSharedChars {
			continue
		}
		b.WriteString(d + "\n")
		sd.in[t] = true
	}
	var tables, views, code []string
	for _, o := range cs.objects {
		switch o.Type {
		case "TABLE", "MATERIALIZED VIEW":
			tables = append(tables, o.Name)
		case "VIEW":
			views = append(views, o.Name)
		case "PACKAGE", "PROCEDURE", "FUNCTION":
			code = append(code, strings.ToLower(o.Type)+" "+o.Name)
		}
	}
	list := func(label string, names []string) {
		if len(names) == 0 {
			return
		}
		sort.Strings(names)
		if len(names) > maxNames {
			names = names[:maxNames]
		}
		b.WriteString(label + ": " + strings.Join(names, ", ") + "\n")
	}
	list("Tables", tables)
	list("Views", views)
	list("Code", code)
	if sk := skillText(cs.skills, "ALL", maxSkillChars); sk != "" {
		b.WriteString("\n" + sk)
	}
	sd.text = b.String()
	s.mu.Lock()
	cs.shared[max] = sd
	s.mu.Unlock()
	return sd
}

// split is the schema for a request: the shared description, and the
// picked tables it lacks (within maxExtraChars).
func (s *SchemaCache) split(cs *connSchema, kinds map[string]string, pick []string, max int, kind string) Schema {
	sd := s.shared(cs, max)
	var b strings.Builder
	if sk := skillText(cs.skills, kind, maxSkillChars); sk != "" { // this kind's skills: not in the cached part
		b.WriteString(sk + "\n")
	}
	for _, t := range pick {
		if sd.in[t] {
			continue
		}
		d := s.describe(cs, kinds[t], t)
		if d == "" || b.Len()+len(d) > maxExtraChars {
			continue
		}
		b.WriteString(d + "\n")
	}
	return Schema{Shared: sd.text, Extra: b.String()}
}

// Build is the schema for inline completion and fixes: the shared
// description, plus the tables the statement uses and those the word
// being typed starts that it lacks.
func (s *SchemaCache) Build(ctx context.Context, conn *db.Conn, kind, stmt, word string, max int) (Schema, error) {
	cs, err := s.get(ctx, conn)
	if err != nil {
		return Schema{}, err
	}
	kinds, names := cs.kinds()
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
		for _, t := range names {
			if strings.HasPrefix(t, w) {
				add(t)
			}
		}
	}
	return s.split(cs, kinds, pick, max, kind), nil
}

// kinds maps the tables and views to "TABLE" / "VIEW" and lists them sorted.
func (cs *connSchema) kinds() (map[string]string, []string) {
	kinds := map[string]string{}
	var names []string
	for _, o := range cs.objects {
		switch o.Type {
		case "TABLE", "MATERIALIZED VIEW":
			kinds[o.Name] = "TABLE"
		case "VIEW":
			kinds[o.Name] = "VIEW"
		default:
			continue
		}
		names = append(names, o.Name)
	}
	sort.Strings(names)
	return kinds, names
}

// BuildFor is the schema for a request in words (generating SQL): the
// shared description, plus the tables that matter for the request that it
// lacks. When the schema has at most max tables and views, the shared part
// already describes them all. Otherwise they are ranked by how well the request's words match their
// names, column names and comments (name parts also match by prefix:
// DEVICE_INT for "interfaces"); the tables the editor text uses come first,
// and the tables the picked ones' foreign keys point to follow (for joins).
func (s *SchemaCache) BuildFor(ctx context.Context, conn *db.Conn, request, editorText string, max int) (Schema, error) {
	cs, err := s.get(ctx, conn)
	if err != nil {
		return Schema{}, err
	}
	kinds, names := cs.kinds()
	var pick []string
	seen := map[string]bool{}
	add := func(t string) {
		if _, ok := kinds[t]; ok && !seen[t] && len(pick) < max {
			seen[t] = true
			pick = append(pick, t)
		}
	}
	for _, r := range complete.TableRefs(editorText) {
		add(r.Name)
	}
	if len(names) <= max {
		for _, t := range names {
			add(t)
		}
		return s.split(cs, kinds, pick, max, "SQL"), nil
	}
	words := requestWords(request)
	scores := map[string][]int{} // table -> score per word
	for _, t := range names {
		if sc := cs.score(t, words); sum(sc) > 0 {
			scores[t] = sc
		}
	}
	// 1. Tables that cover the words not yet covered (a table matching
	// "interfaces", then one matching "speed"), the best first.
	covered := make([]bool, len(words))
	for len(pick) < max {
		best, bestVal := "", 0
		for _, t := range names {
			sc, ok := scores[t]
			if !ok || seen[t] {
				continue
			}
			val := 0
			for w, v := range sc {
				if !covered[w] {
					val += v
				}
			}
			if val > bestVal {
				best, bestVal = t, val
			}
		}
		if best == "" {
			break
		}
		add(best)
		for w, v := range scores[best] {
			if v >= 2 {
				covered[w] = true
			}
		}
	}
	// 2. Their join partners: the tables their foreign keys point to and
	// the tables pointing to them.
	picked := map[string]bool{}
	for _, t := range pick {
		picked[t] = true
	}
	for _, t := range append([]string{}, pick...) {
		for _, fk := range cs.fks[t] {
			add(fkTarget(fk))
		}
	}
	for _, t := range names {
		for _, fk := range cs.fks[t] {
			if picked[fkTarget(fk)] {
				add(t)
			}
		}
	}
	// 3. The other matching tables, the best first.
	var rest []string
	for t := range scores {
		if !seen[t] {
			rest = append(rest, t)
		}
	}
	sort.Slice(rest, func(i, j int) bool {
		a, b := sum(scores[rest[i]]), sum(scores[rest[j]])
		return a > b || a == b && rest[i] < rest[j]
	})
	for _, t := range rest {
		add(t)
	}
	return s.split(cs, kinds, pick, max, "SQL"), nil
}

// fkTarget is the table of a foreign key "COLS -> TABLE(COLS)".
func fkTarget(fk string) string {
	i := strings.Index(fk, "-> ")
	if i < 0 {
		return ""
	}
	ref := fk[i+3:]
	if j := strings.Index(ref, "("); j >= 0 {
		ref = ref[:j]
	}
	return ref
}

func sum(a []int) int {
	n := 0
	for _, v := range a {
		n += v
	}
	return n
}

// score rates how well a table matches each of the request's words.
func (cs *connSchema) score(table string, words []string) []int {
	out := make([]int, len(words))
	tableComment := strings.ToUpper(cs.comments[table])
	for i, w := range words {
		sc := 0
		switch {
		case strings.Contains(table, w):
			sc += 6
		case tokenMatch(table, w):
			sc += 5
		}
		if strings.Contains(tableComment, w) {
			sc += 3
		}
		colHit := 0
		for _, c := range cs.cols[table] {
			switch {
			case strings.Contains(c.Name, w):
				colHit = max(colHit, 3)
			case tokenMatch(c.Name, w):
				colHit = max(colHit, 2)
			case strings.Contains(strings.ToUpper(c.Comment), w):
				colHit = max(colHit, 1)
			}
		}
		out[i] = sc + colHit
	}
	return out
}

// tokenMatch reports a part of a name (split at _) of 3+ letters that is a
// prefix of the word or starts with it: INT ~ INTERFACE, SPEED ~ SPEEDS.
func tokenMatch(name, w string) bool {
	for _, tok := range strings.Split(name, "_") {
		if len(tok) >= 3 && (strings.HasPrefix(w, tok) || strings.HasPrefix(tok, w)) {
			return true
		}
	}
	return false
}

// requestWords are the words of a request worth matching: upper case, at
// least 3 letters, plurals cut (INTERFACES -> INTERFACE, ENTRIES -> ENTRY).
func requestWords(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(strings.ToUpper(s), func(r rune) bool {
		return !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_')
	}) {
		switch {
		case len(f) > 4 && strings.HasSuffix(f, "IES"):
			f = strings.TrimSuffix(f, "IES") + "Y"
		case len(f) > 4 && (strings.HasSuffix(f, "SSES") || strings.HasSuffix(f, "XES") || strings.HasSuffix(f, "CHES") || strings.HasSuffix(f, "SHES")):
			f = strings.TrimSuffix(f, "ES")
		case len(f) > 3 && strings.HasSuffix(f, "S") && !strings.HasSuffix(f, "SS"):
			f = strings.TrimSuffix(f, "S")
		}
		if len(f) >= 3 && !stopWords[f] && (f[0] < '0' || f[0] > '9') {
			out = append(out, f)
		}
	}
	return out
}

var stopWords = map[string]bool{"WITH": true, "FROM": true, "THAT": true, "THIS": true, "WHERE": true, "WHICH": true,
	"EACH": true, "LAST": true, "FIRST": true, "THEIR": true, "HAVE": true, "SHOW": true, "LIST": true, "ALL": true,
	"SELECT": true, "GET": true, "THE": true, "AND": true, "FOR": true, "TOP": true, "BY": true, "PER": true, "ARE": true,
	"WHO": true, "HOW": true, "MONTH": true, "YEAR": true, "WEEK": true, "DAY": true, "HOUR": true,
	"MINUTE": true, "TODAY": true, "YESTERDAY": true, "TOTAL": true, "NUMBER": true, "COUNT": true, "MANY": true, "MUCH": true, "INTO": true, "FIND": true, "GIVE": true, "WITHOUT": true}

// Cached reports whether a connection's schema is read, and its tables
// and views with columns.
func (s *SchemaCache) Cached(conn string) (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cs := s.conns[conn]
	if cs == nil {
		return 0, false
	}
	return len(cs.cols), true
}

// skillTable is the table the skills are read from.
const skillTable = "AI_SKILL"

// maxSkillChars caps the skills of one kind (about 5,000 tokens).
const maxSkillChars = 20000

// skillText writes the skills that apply to kind (ALL, SQL, FIX, INLINE),
// in their order, within max characters; "" = none.
func skillText(skills []db.AISkill, kind string, max int) string {
	var b strings.Builder
	for _, sk := range skills {
		if sk.AppliesTo != kind || strings.TrimSpace(sk.Content) == "" {
			continue
		}
		part := "## " + sk.Name + "\n" + strings.TrimSpace(strings.ReplaceAll(sk.Content, "\r\n", "\n")) + "\n"
		if b.Len()+len(part) > max {
			break
		}
		b.WriteString(part)
	}
	if b.Len() == 0 {
		return ""
	}
	head := "Notes from the AI_SKILL table (written by the users of this schema; follow them):\n"
	if kind != "ALL" {
		head = "More notes from the AI_SKILL table for this kind of request:\n"
	}
	return head + b.String()
}

// Skills reports a connection's skills once its schema is read: how many
// rows, how many characters, whether the table exists, and a read error.
func (s *SchemaCache) Skills(conn string) (n, chars int, found bool, errText string, read bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cs := s.conns[conn]
	if cs == nil {
		return 0, 0, false, "", false
	}
	for _, sk := range cs.skills {
		chars += len([]rune(sk.Content))
	}
	return len(cs.skills), chars, cs.skillsOK, cs.skillErr, true
}
