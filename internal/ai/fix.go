package ai

import (
	"context"
	"regexp"
	"strings"
)

// Fixing a failed statement: the statement, Oracle's error (or the
// compilation errors of a PL/SQL unit) and the schema go to the model; it
// answers with the corrected statement and one line saying why.

const fixInstructions = `You fix Oracle SQL and PL/SQL statements that failed.
You get the statement, the Oracle error (or the compilation errors of a PL/SQL unit) and a description of the schema.
Reply with the corrected statement in one ` + "```sql" + ` code block, then one line that starts with "Why:" and says in one sentence what was wrong.
Change only what the error needs: keep the formatting, names, aliases and comments otherwise.
Use only tables, columns and packages that are in the schema; never invent names.
For a PL/SQL unit, return the whole CREATE statement. Do not add a "/" line.`

// Fix asks the model to correct a statement.
func Fix(ctx context.Context, p Provider, stmt, errText, schema string) (code, why string, err error) {
	system := fixInstructions
	if schema != "" {
		system += "\n\nSchema:\n" + schema
	}
	answer, err := p.Ask(ctx, system, "Error:\n"+strings.TrimSpace(errText)+"\n\nStatement:\n"+strings.TrimSpace(stmt))
	if err != nil {
		return "", "", err
	}
	code, why = ParseFix(answer)
	return code, why, nil
}

var reFence = regexp.MustCompile("(?s)```[a-zA-Z]*[ \t]*\n(.*?)\n?```")

// ParseFix splits an answer into the corrected statement (the first code
// block, or the text before "Why:") and the reason.
func ParseFix(answer string) (code, why string) {
	answer = strings.ReplaceAll(answer, "\r\n", "\n")
	for _, l := range strings.Split(answer, "\n") {
		t := strings.TrimSpace(strings.TrimLeft(l, "*_ "))
		if len(t) > 4 && strings.EqualFold(t[:4], "why:") {
			why = strings.TrimSpace(strings.Trim(t[4:], "*_ "))
			break
		}
	}
	if m := reFence.FindStringSubmatch(answer); m != nil {
		code = m[1]
	} else {
		code = answer
		if i := strings.Index(strings.ToLower(code), "why:"); i >= 0 {
			code = code[:i]
		}
	}
	code = strings.TrimRight(strings.TrimSpace(code), "\n")
	code = strings.TrimSpace(strings.TrimSuffix(code, "\n/"))
	return code, why
}

// DiffLine is a line of a line diff: ' ' kept, '-' removed, '+' added.
type DiffLine struct {
	Op   byte
	Text string
}

// LineDiff compares two texts line by line (longest common subsequence).
func LineDiff(a, b string) []DiffLine {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
	n, m := len(x), len(y)
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if x[i] == y[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var out []DiffLine
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case x[i] == y[j]:
			out = append(out, DiffLine{' ', x[i]})
			i, j = i+1, j+1
		case lcs[i+1][j] >= lcs[i][j+1]:
			out = append(out, DiffLine{'-', x[i]})
			i++
		default:
			out = append(out, DiffLine{'+', y[j]})
			j++
		}
	}
	for ; i < n; i++ {
		out = append(out, DiffLine{'-', x[i]})
	}
	for ; j < m; j++ {
		out = append(out, DiffLine{'+', y[j]})
	}
	return out
}
