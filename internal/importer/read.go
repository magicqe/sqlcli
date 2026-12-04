// Package importer loads CSV, TSV, XLSX and JSON files into tables: it
// reads a file, matches its columns to a table's (or plans a new table),
// converts the values and inserts them in batches, writing refused rows to
// a .bad file.
package importer

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"

	"sqlcli/internal/db"
)

// Data is a file read into memory: column names and rows of strings.
// db.Null marks a NULL (JSON null); an empty string is an empty value
// (also NULL in Oracle). Dates from XLSX are ISO ("2006-01-02 15:04:05").
type Data struct {
	Path     string
	Format   string // "csv", "tsv", "xlsx", "json"
	Sep      rune   // CSV/TSV separator
	Encoding string // text files: the encoding read
	Sheet    string // XLSX: the sheet read
	Columns  []string
	Rows     [][]string
}

// maxFileSize is the largest file read (everything is held in memory).
const maxFileSize = 512 << 20

// Read reads a file; the extension picks the format. encoding is
// config.Import.Encoding ("auto": BOM or UTF-8); sheet picks an XLSX sheet
// ("" = the first).
func Read(path, enc, sheet string) (*Data, error) {
	st, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%s: no such file", path)
		}
		return nil, err
	}
	if st.IsDir() {
		return nil, fmt.Errorf("%s is a directory", path)
	}
	if st.Size() > maxFileSize {
		return nil, fmt.Errorf("%s is larger than %d MB", path, maxFileSize>>20)
	}
	var d *Data
	switch ext := strings.ToLower(filepath.Ext(path)); ext {
	case ".csv", ".tsv", ".txt":
		d, err = readText(path, ext, enc)
	case ".xlsx", ".xlsm":
		d, err = readXLSX(path, sheet)
	case ".json", ".jsonl", ".ndjson":
		d, err = readJSON(path)
	case ".xls":
		return nil, errors.New("old .xls files can't be read: save the sheet as .xlsx")
	default:
		return nil, fmt.Errorf("unknown file type %q: use .csv, .tsv, .xlsx or .json", ext)
	}
	if err != nil {
		return nil, err
	}
	d.Path = path
	if len(d.Columns) == 0 {
		return nil, fmt.Errorf("%s has no columns", path)
	}
	// rows as wide as the header
	for i, r := range d.Rows {
		switch {
		case len(r) < len(d.Columns):
			d.Rows[i] = append(r, make([]string, len(d.Columns)-len(r))...)
		case len(r) > len(d.Columns):
			d.Rows[i] = r[:len(d.Columns)]
		}
	}
	return d, nil
}

// ---- CSV / TSV ----

// decodeText turns a text file's bytes into UTF-8.
func decodeText(b []byte, enc string) ([]byte, string, error) {
	var e encoding.Encoding
	name := strings.ToLower(enc)
	switch name {
	case "", "auto":
		switch {
		case bytes.HasPrefix(b, []byte{0xef, 0xbb, 0xbf}):
			return b[3:], "utf-8", nil
		case bytes.HasPrefix(b, []byte{0xff, 0xfe}):
			e, name = unicode.UTF16(unicode.LittleEndian, unicode.ExpectBOM), "utf-16"
		case bytes.HasPrefix(b, []byte{0xfe, 0xff}):
			e, name = unicode.UTF16(unicode.BigEndian, unicode.ExpectBOM), "utf-16"
		case utf8.Valid(b):
			return b, "utf-8", nil
		default:
			return nil, "", errors.New("the file is not UTF-8: set the encoding ([import] encoding, e.g. \"windows-1250\")")
		}
	case "utf-8", "utf8":
		return bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf}), "utf-8", nil
	case "utf-16", "utf16":
		e = unicode.UTF16(unicode.LittleEndian, unicode.UseBOM)
	case "windows-1250", "cp1250":
		e = charmap.Windows1250
	case "windows-1252", "cp1252":
		e = charmap.Windows1252
	case "iso-8859-2", "latin2":
		e = charmap.ISO8859_2
	default:
		return nil, "", fmt.Errorf("unknown encoding %q", enc)
	}
	out, err := e.NewDecoder().Bytes(b)
	return out, name, err
}

// detectSep picks the separator of a CSV file from its first lines: the
// one of , ; tab | that splits them into the same number of fields.
func detectSep(text []byte) rune {
	lines := strings.SplitN(string(text), "\n", 11)
	if len(lines) > 10 {
		lines = lines[:10]
	}
	best, bestN := ',', 0
	for _, sep := range []rune{',', ';', '\t', '|'} {
		n, ok := -1, true
		for _, l := range lines {
			if strings.TrimSpace(l) == "" {
				continue
			}
			c := countOutsideQuotes(l, sep)
			if n == -1 {
				n = c
			} else if c != n {
				ok = false
			}
		}
		if ok && n > bestN {
			best, bestN = sep, n
		}
	}
	return best
}

// countOutsideQuotes counts sep in a line, not inside "quoted" fields.
func countOutsideQuotes(l string, sep rune) int {
	n, in := 0, false
	for _, r := range l {
		switch {
		case r == '"':
			in = !in
		case r == sep && !in:
			n++
		}
	}
	return n
}

func readText(path, ext, enc string) (*Data, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	text, encName, err := decodeText(raw, enc)
	if err != nil {
		return nil, err
	}
	d := &Data{Format: "csv", Encoding: encName}
	d.Sep = detectSep(text)
	if ext == ".tsv" {
		d.Format, d.Sep = "tsv", '\t'
	}
	r := csv.NewReader(bytes.NewReader(text))
	r.Comma = d.Sep
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	recs, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	for len(recs) > 0 && isEmptyRow(recs[len(recs)-1]) {
		recs = recs[:len(recs)-1]
	}
	if len(recs) == 0 {
		return nil, fmt.Errorf("%s is empty", path)
	}
	d.Columns = trimAll(recs[0])
	d.Rows = recs[1:]
	return d, nil
}

func isEmptyRow(r []string) bool {
	for _, v := range r {
		if strings.TrimSpace(v) != "" {
			return false
		}
	}
	return true
}

func trimAll(s []string) []string {
	out := make([]string, len(s))
	for i, v := range s {
		out[i] = strings.TrimSpace(strings.Trim(v, "\ufeff"))
	}
	return out
}

// ---- XLSX ----

func readXLSX(path, sheet string) (*Data, error) {
	f, err := excelize.OpenFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if sheet == "" {
		sheet = f.GetSheetName(f.GetActiveSheetIndex())
		if sheet == "" {
			sheet = f.GetSheetList()[0]
		}
	} else if idx, err := f.GetSheetIndex(sheet); err != nil || idx < 0 {
		return nil, fmt.Errorf("%s has no sheet %q (sheets: %s)", path, sheet, strings.Join(f.GetSheetList(), ", "))
	}
	raw, err := f.GetRows(sheet, excelize.Options{RawCellValue: true})
	if err != nil {
		return nil, err
	}
	for len(raw) > 0 && isEmptyRow(raw[len(raw)-1]) {
		raw = raw[:len(raw)-1]
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("sheet %q of %s is empty", sheet, path)
	}
	d := &Data{Format: "xlsx", Sheet: sheet, Columns: trimAll(raw[0]), Rows: raw[1:]}
	// date cells hold Excel serial numbers: turn them into ISO dates
	for i, row := range d.Rows {
		for j, v := range row {
			if v == "" {
				continue
			}
			if _, err := strconv.ParseFloat(v, 64); err != nil {
				continue
			}
			cell, _ := excelize.CoordinatesToCellName(j+1, i+2)
			if isDateCell(f, sheet, cell) {
				d.Rows[i][j] = isoTime(excelTime(mustFloat(v)))
			}
		}
	}
	return d, nil
}

func mustFloat(s string) float64 { f, _ := strconv.ParseFloat(s, 64); return f }

// excelTime converts an Excel date (days since 1899-12-30, the time as the
// fraction) to a time, rounded to the microsecond (excelize's own
// conversion drops the fraction of a second).
func excelTime(serial float64) time.Time {
	days := math.Floor(serial)
	us := math.Round((serial - days) * 86400e6)
	return time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC).AddDate(0, 0, int(days)).Add(time.Duration(us) * time.Microsecond)
}

// isDateCell reports whether a cell's number format shows a date or time.
func isDateCell(f *excelize.File, sheet, cell string) bool {
	id, err := f.GetCellStyle(sheet, cell)
	if err != nil || id == 0 {
		return false
	}
	st, err := f.GetStyle(id)
	if err != nil || st == nil {
		return false
	}
	if n := st.NumFmt; n >= 14 && n <= 22 || n >= 45 && n <= 47 {
		return true
	}
	if st.CustomNumFmt != nil {
		fm := strings.ToLower(*st.CustomNumFmt)
		fm = stripQuoted(fm)
		return strings.ContainsAny(fm, "dy") || strings.Contains(fm, "h") && strings.Contains(fm, "m")
	}
	return false
}

// stripQuoted removes "literal text" and [colour] parts of a number format.
func stripQuoted(s string) string {
	var b strings.Builder
	in := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case in != 0:
			if c == in {
				in = 0
			}
		case c == '"':
			in = '"'
		case c == '[':
			in = ']'
		case c == '\\':
			i++
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func isoTime(t time.Time) string {
	if t.Nanosecond() != 0 {
		return t.Format("2006-01-02 15:04:05.000000")
	}
	if t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0 {
		return t.Format("2006-01-02")
	}
	return t.Format("2006-01-02 15:04:05")
}

// ---- JSON ----

// readJSON reads an array of objects, or one object per line (JSON Lines).
// The columns are the keys in order of first appearance.
func readJSON(path string) (*Data, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b = bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf})
	var objs []map[string]json.RawMessage
	var order []string
	seen := map[string]bool{}
	add := func(raw json.RawMessage) error {
		// keep the key order of the object
		dec := json.NewDecoder(bytes.NewReader(raw))
		if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
			return errors.New("expected an array of objects or one object per line")
		}
		obj := map[string]json.RawMessage{}
		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				return err
			}
			k := tok.(string)
			var v json.RawMessage
			if err := dec.Decode(&v); err != nil {
				return err
			}
			obj[k] = v
			if !seen[k] {
				seen[k] = true
				order = append(order, k)
			}
		}
		objs = append(objs, obj)
		return nil
	}
	trim := bytes.TrimSpace(b)
	if len(trim) > 0 && trim[0] == '[' {
		var arr []json.RawMessage
		if err := json.Unmarshal(trim, &arr); err != nil {
			return nil, err
		}
		for _, raw := range arr {
			if err := add(raw); err != nil {
				return nil, err
			}
		}
	} else {
		dec := json.NewDecoder(bytes.NewReader(trim))
		for {
			var raw json.RawMessage
			if err := dec.Decode(&raw); err == io.EOF {
				break
			} else if err != nil {
				return nil, err
			}
			if err := add(raw); err != nil {
				return nil, err
			}
		}
	}
	d := &Data{Format: "json", Columns: order}
	for _, o := range objs {
		row := make([]string, len(order))
		for j, k := range order {
			row[j] = jsonValue(o[k])
		}
		d.Rows = append(d.Rows, row)
	}
	return d, nil
}

// jsonValue writes a JSON value as a string: strings as they are, numbers
// as written, null (or a missing key) as NULL, objects and arrays as JSON.
func jsonValue(raw json.RawMessage) string {
	t := bytes.TrimSpace(raw)
	switch {
	case len(t) == 0 || string(t) == "null":
		return db.Null
	case t[0] == '"':
		var s string
		if json.Unmarshal(t, &s) == nil {
			return s
		}
	}
	return string(t)
}
