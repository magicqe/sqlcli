package importer

import (
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"sqlcli/internal/db"
)

// kindOf says how values of an Oracle data type are sent (db.ImportColumn
// kinds), or "" when the type can't be imported (BLOB, BFILE, objects ...).
func kindOf(typ string) string {
	t := strings.ToUpper(typ)
	switch {
	case t == "NUMBER" || t == "FLOAT" || t == "BINARY_FLOAT" || t == "BINARY_DOUBLE" || t == "INTEGER":
		return "num"
	case t == "DATE" || strings.HasPrefix(t, "TIMESTAMP"):
		return "date"
	case t == "RAW":
		return "raw"
	case strings.HasSuffix(t, "CLOB"):
		return "clob"
	case strings.Contains(t, "CHAR") || t == "LONG" || strings.HasPrefix(t, "INTERVAL") || t == "ROWID" || t == "UROWID":
		return "str"
	}
	return ""
}

// converter converts file values for the database.
type converter struct {
	decimal string   // "." or ","
	layouts []string // extra date layouts (from date_format)
}

func newConverter(decimal, dateFormat string) converter {
	c := converter{decimal: decimal}
	for _, f := range strings.Split(dateFormat, "|") { // several formats: "dd.mm.yyyy|mm/dd/yyyy"
		if l := goLayout(strings.TrimSpace(f)); l != "" {
			c.layouts = append(c.layouts, l)
		}
	}
	return c
}

// goLayout turns an Oracle date format (dd.mm.yyyy hh24:mi:ss) into a Go
// layout.
func goLayout(f string) string {
	if f == "" {
		return ""
	}
	r := strings.NewReplacer("YYYY", "2006", "yyyy", "2006", "YY", "06", "yy", "06",
		"MM", "01", "mm", "01", "DD", "02", "dd", "02",
		"HH24", "15", "hh24", "15", "HH", "15", "hh", "15", "MI", "04", "mi", "04", "SS", "05", "ss", "05")
	return r.Replace(f)
}

var (
	reNum = regexp.MustCompile(`^[+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d+)?$`)
	// grouped numbers: 1,234,567.5 (decimal ".") and 1.234.567,5 (decimal ","),
	// also with spaces, non-breaking spaces or ' between the groups
	reGroupedDot   = regexp.MustCompile(`^[+-]?\d{1,3}([, '\x{a0}\x{202f}]\d{3})+(\.\d+)?$`)
	reGroupedComma = regexp.MustCompile(`^[+-]?\d{1,3}([. '\x{a0}\x{202f}]\d{3})+(,\d+)?$`)
	reCommaDecimal = regexp.MustCompile(`^[+-]?\d*,\d+$`)
	groupChars     = strings.NewReplacer(",", "", ".", "", " ", "", "'", "", "\u00a0", "", "\u202f", "")
)

// number normalises a number for Oracle ("1 234,5" -> "1234.5" with decimal
// ","); ok is false when v isn't one.
func (c converter) number(v string) (string, bool) {
	s := strings.TrimSpace(v)
	if s == "" {
		return "", true
	}
	if c.decimal == "," {
		switch {
		case reGroupedComma.MatchString(s):
			intPart, frac, _ := strings.Cut(s, ",")
			s = groupChars.Replace(intPart)
			if frac != "" {
				s += "." + frac
			}
		case reCommaDecimal.MatchString(s):
			s = strings.Replace(s, ",", ".", 1)
		}
	} else if reGroupedDot.MatchString(s) {
		intPart, frac, _ := strings.Cut(s, ".")
		s = groupChars.Replace(intPart)
		if frac != "" {
			s += "." + frac
		}
	}
	if !reNum.MatchString(s) {
		return "", false
	}
	return s, true
}

var isoLayouts = []string{
	"2006-01-02 15:04:05.999999999", "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05", "2006-01-02T15:04:05",
	"2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02", time.RFC3339Nano,
}

// date parses a date; the result is "YYYY-MM-DD HH:MI:SS.FFFFFF".
func (c converter) date(v string) (string, bool) {
	s := strings.TrimSpace(v)
	if s == "" {
		return "", true
	}
	for _, l := range append(isoLayouts, c.layouts...) {
		if t, err := time.Parse(l, s); err == nil {
			return t.Format("2006-01-02 15:04:05.000000"), true
		}
	}
	// the date format without the time part also matches dates with a time
	for _, l := range c.layouts {
		for _, tl := range []string{" 15:04:05", " 15:04"} {
			if strings.Contains(l, "15") {
				continue
			}
			if t, err := time.Parse(l+tl, s); err == nil {
				return t.Format("2006-01-02 15:04:05.000000"), true
			}
		}
	}
	return "", false
}

// value converts v for a column of the given kind; db.Null and "" become
// "" (NULL). The error says why v doesn't fit.
func (c converter) value(v, kind string) (string, error) {
	if v == db.Null {
		return "", nil
	}
	switch kind {
	case "num":
		if s, ok := c.number(v); ok {
			return s, nil
		}
		return "", fmt.Errorf("%q is not a number", v)
	case "date":
		if s, ok := c.date(v); ok {
			return s, nil
		}
		return "", fmt.Errorf("%q is not a date", v)
	case "raw":
		s := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(v, "0x"), "0X"))
		if _, err := hex.DecodeString(s); err != nil {
			return "", fmt.Errorf("%q is not hexadecimal", v)
		}
		return s, nil
	}
	return v, nil
}

// ---- types of a new table ----

// inferType picks an Oracle type for a column from its values: NUMBER when
// all are numbers (without leading zeros, which mark codes), DATE /
// TIMESTAMP(6) when all are dates, else VARCHAR2(n CHAR) sized to the
// longest value (CLOB beyond 4000).
func (c converter) inferType(vals []string) string {
	n, nums, dates, frac, longest := 0, 0, 0, false, 0
	for _, v := range vals {
		if v == db.Null || strings.TrimSpace(v) == "" {
			continue
		}
		n++
		longest = max(longest, len([]rune(v)))
		s := strings.TrimSpace(v)
		if num, ok := c.number(s); ok && !leadingZero(num) {
			nums++
		}
		if d, ok := c.date(s); ok {
			dates++
			if !strings.HasSuffix(d, ".000000") {
				frac = true
			}
		}
	}
	switch {
	case n == 0:
		return "VARCHAR2(100 CHAR)"
	case nums == n:
		return "NUMBER"
	case dates == n && frac:
		return "TIMESTAMP(6)"
	case dates == n:
		return "DATE"
	case longest > 4000:
		return "CLOB"
	}
	for _, size := range []int{10, 20, 50, 100, 200, 500, 1000, 2000, 4000} {
		if longest <= size {
			return fmt.Sprintf("VARCHAR2(%d CHAR)", size)
		}
	}
	return "CLOB"
}

func leadingZero(num string) bool {
	s := strings.TrimLeft(num, "+-")
	return len(s) > 1 && s[0] == '0' && s[1] != '.'
}

// reserved are Oracle reserved words, not usable as plain column names.
var reserved = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`ACCESS ADD ALL ALTER AND ANY AS ASC AUDIT BETWEEN BY CHAR CHECK CLUSTER
		COLUMN COMMENT COMPRESS CONNECT CREATE CURRENT DATE DECIMAL DEFAULT DELETE DESC DISTINCT DROP ELSE
		EXCLUSIVE EXISTS FILE FLOAT FOR FROM GRANT GROUP HAVING IDENTIFIED IMMEDIATE IN INCREMENT INDEX
		INITIAL INSERT INTEGER INTERSECT INTO IS LEVEL LIKE LOCK LONG MAXEXTENTS MINUS MLSLABEL MODE MODIFY
		NOAUDIT NOCOMPRESS NOT NOWAIT NULL NUMBER OF OFFLINE ON ONLINE OPTION OR ORDER PCTFREE PRIOR PUBLIC
		RAW RENAME RESOURCE REVOKE ROW ROWID ROWNUM ROWS SELECT SESSION SET SHARE SIZE SMALLINT START
		SUCCESSFUL SYNONYM SYSDATE TABLE THEN TO TRIGGER UID UNION UNIQUE UPDATE USER VALIDATE VALUES
		VARCHAR VARCHAR2 VIEW WHENEVER WHERE WITH`) {
		reserved[w] = true
	}
}

// identifier makes a column or table name from a header: upper case,
// letters, digits and _ (other characters become _), starting with a
// letter, at most 128 bytes, not a reserved word.
func identifier(s string, n int) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(stripAccents(strings.TrimSpace(s))) {
		switch {
		case r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '$' || r == '#':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	id := strings.Trim(regexp.MustCompile(`_+`).ReplaceAllString(b.String(), "_"), "_")
	if id == "" {
		id = "COL_" + strconv.Itoa(n)
	}
	if id[0] < 'A' || id[0] > 'Z' {
		id = "C_" + id
	}
	if len(id) > 128 {
		id = id[:128]
	}
	if reserved[id] {
		id += "_"
	}
	return id
}

// stripAccents removes diacritics: "Dátum" -> "Datum", "Žofia" -> "Zofia".
func stripAccents(s string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(s) {
		if !unicode.Is(unicode.Mn, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// matchName is how file and table column names are compared: upper case,
// spaces and - as _.
func matchName(s string) string {
	return strings.NewReplacer(" ", "_", "-", "_", `"`, "").Replace(strings.ToUpper(stripAccents(strings.TrimSpace(s))))
}

// Identifier makes a table or column name from a file or header name.
func Identifier(s string) string { return identifier(s, 1) }
