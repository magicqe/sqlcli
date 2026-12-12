package ai

import (
	"context"
	"strings"
)

// Generating SQL from a request in words.

const generateInstructions = `You write Oracle SQL and PL/SQL (Oracle 19c) from a request in words.
Reply with only one ` + "```sql" + ` code block holding the statement(s); no explanation outside it.
End each SQL statement with ";". For a PL/SQL block or unit, end it with "END;" and no "/" line.
Use only the tables, columns and packages of the schema below; never invent names. Join through the foreign keys shown.
When a query uses more than one table, give each table an alias and qualify every column with it (also in SELECT, GROUP BY and ORDER BY).
Prefer standard Oracle syntax (FETCH FIRST n ROWS ONLY, ANSI joins). Keep it readable: one clause per line.`

// Generate asks the model for SQL for a request. editorText is the SQL
// panel's text around the cursor, for context ("" = none).
func Generate(ctx context.Context, p Provider, request, editorText, schema string) (string, error) {
	ctx = context.WithValue(ctx, generateKey{}, true) // Claude answers at generate_effort
	system := generateInstructions
	if schema != "" {
		system += "\n\nSchema:\n" + schema
	}
	q := "Request: " + strings.TrimSpace(request)
	if t := strings.TrimSpace(editorText); t != "" {
		q += "\n\nThe SQL panel already holds (for context only; don't repeat it):\n" + t
	}
	answer, err := p.Ask(ctx, system, q)
	if err != nil {
		return "", err
	}
	code, _ := ParseFix(answer)
	return code, nil
}

type generateKey struct{}

// isGenerate reports a request made by Generate.
func isGenerate(ctx context.Context) bool { v, _ := ctx.Value(generateKey{}).(bool); return v }
