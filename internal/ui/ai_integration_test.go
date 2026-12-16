package ui

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"sqlcli/internal/ai"
	"sqlcli/internal/config"
)

// The real local model (SQLCLI_TEST_OLLAMA=model, e.g. qwen3-coder:30b) with
// the test database's schema as context.
func TestUIAIWithOllama(t *testing.T) {
	model := os.Getenv("SQLCLI_TEST_OLLAMA")
	if model == "" {
		t.Skip("SQLCLI_TEST_OLLAMA not set")
	}
	m := newTestModel(t, false)
	ctx := context.Background()
	m.conn.Execute(ctx, "drop table sqlcli_test_ai_orders purge", 1)
	defer m.conn.Execute(ctx, "drop table sqlcli_test_ai_orders purge", 1)
	run(m, "create table sqlcli_test_ai_orders (order_id number primary key, customer_name varchar2(100), order_total number(12,2), ordered_at date)")

	cache := ai.NewSchemaCache()
	schema, err := cache.Build(ctx, m.conn, "select * from sqlcli_test_ai_orders where ", "", 30)
	if err != nil || !strings.Contains(schema.Shared+schema.Extra, "TABLE SQLCLI_TEST_AI_ORDERS (ORDER_ID NUMBER NOT NULL, CUSTOMER_NAME VARCHAR2(100), ORDER_TOTAL NUMBER(12,2), ORDERED_AT DATE)") {
		t.Fatalf("schema: %v\n%s", err, schema)
	}
	p, _ := ai.New(config.AI{GPU: config.AILocal{Endpoint: "http://localhost:11434", Model: model, KeepAlive: "10m"}}, "gpu")
	wctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := p.Warm(wctx); err != nil {
		t.Skip("ollama not available: " + err.Error())
	}
	prefix := "-- the 10 customers with the highest total of their orders\nselect customer_name, sum("
	start := time.Now()
	out, err := p.Complete(wctx, ai.Request{Prefix: prefix, Suffix: "", Schema: schema})
	got := ai.Trim(out, prefix, "")
	t.Logf("%.2fs: %q", time.Since(start).Seconds(), got)
	if err != nil || !strings.Contains(strings.ToLower(got), "order_total") {
		t.Fatalf("the suggestion should use ORDER_TOTAL from the schema: %q %v", got, err)
	}
}

// Shift-F6 with the real local model: a misspelled column is fixed and runs.
func TestUIAIFixWithOllama(t *testing.T) {
	model := os.Getenv("SQLCLI_TEST_OLLAMA")
	if model == "" {
		t.Skip("SQLCLI_TEST_OLLAMA not set")
	}
	m := newTestModel(t, false)
	ctx := context.Background()
	m.conn.Execute(ctx, "drop table sqlcli_test_ai_fix purge", 1)
	defer m.conn.Execute(ctx, "drop table sqlcli_test_ai_fix purge", 1)
	run(m, "create table sqlcli_test_ai_fix (order_id number, customer_name varchar2(100), order_total number)")
	p, _ := ai.New(config.AI{GPU: config.AILocal{Endpoint: "http://localhost:11434", Model: model, KeepAlive: "10m"}}, "gpu")
	m.aiProv, m.aiUse, m.aiSchema = p, "gpu", ai.NewSchemaCache()
	m.cfg.AI.MaxTables = 30

	run(m, "select custmer_name, sum(order_totl) from sqlcli_test_ai_fix group by custmer_name;")
	if m.fixStmt == "" || !strings.Contains(m.fixErr, "ORA-00904") {
		t.Fatalf("the failure should be recorded: %q %q", m.fixStmt, m.fixErr)
	}
	start := time.Now()
	press(m, key(tea.KeyF6, tea.ModShift))
	if m.mode != modeAIFix {
		t.Fatalf("no fix preview: %q", m.status)
	}
	t.Logf("%.1fs: %q / why: %q", time.Since(start).Seconds(), m.fix.code, m.fix.why)
	if c := strings.ToLower(m.fix.code); !strings.Contains(c, "customer_name") || !strings.Contains(c, "order_total") {
		t.Fatalf("the fix should use the real column names: %q", m.fix.code)
	}
	press(m, key('r')) // replace and run
	if m.res.err != "" || m.res.res == nil || m.fixStmt != "" {
		t.Fatalf("the fixed statement should run: err %q", m.res.err)
	}
}

// Shift-F7 with the real local model: SQL for a comment, parsed by Oracle, run.
func TestUIAIGenerateWithOllama(t *testing.T) {
	model := os.Getenv("SQLCLI_TEST_OLLAMA")
	if model == "" {
		t.Skip("SQLCLI_TEST_OLLAMA not set")
	}
	m := newTestModel(t, false)
	ctx := context.Background()
	for _, tb := range []string{"sqlcli_test_gen_orders", "sqlcli_test_gen_customers"} {
		m.conn.Execute(ctx, "drop table "+tb+" purge", 1)
	}
	defer m.conn.Execute(ctx, "drop table sqlcli_test_gen_customers purge", 1)
	defer m.conn.Execute(ctx, "drop table sqlcli_test_gen_orders purge", 1)
	run(m, "create table sqlcli_test_gen_customers (customer_id number primary key, customer_name varchar2(100), country varchar2(50))")
	run(m, "create table sqlcli_test_gen_orders (order_id number primary key, customer_id number references sqlcli_test_gen_customers, order_total number(12,2), ordered_at date)")
	p, _ := ai.New(config.AI{GPU: config.AILocal{Endpoint: "http://localhost:11434", Model: model, KeepAlive: "10m"}}, "gpu")
	m.aiProv, m.aiUse, m.aiSchema = p, "gpu", ai.NewSchemaCache()
	m.cfg.AI.MaxTables = 30

	m.ed.SetText("-- the 5 sqlcli_test_gen customers with the highest total of their orders")
	m.ed.SetCursor(0, 10)
	m.focus = focusEditor
	start := time.Now()
	press(m, key(tea.KeyF7, tea.ModShift))
	if m.mode != modeAIGen {
		t.Fatalf("no preview: %q", m.status)
	}
	t.Logf("%.1fs, checked %v %q:\n%s", time.Since(start).Seconds(), m.gen.checked, m.gen.checkErr, m.gen.code)
	if !m.gen.checked || m.gen.checkErr != "" {
		t.Fatalf("Oracle should accept the generated SQL: %q", m.gen.checkErr)
	}
	press(m, key('r'))
	if m.res.err != "" || m.res.res == nil {
		t.Fatalf("the generated SQL should run: %q", m.res.err)
	}
}

// The schema sent with a request in words: every table when they fit
// max_tables, otherwise the tables whose names, columns or comments match
// the request (DEVICE_INT for "interfaces", IN_SPEED for "speed").
func TestAISchemaForRequest(t *testing.T) {
	m := newTestModel(t, false)
	ctx := context.Background()
	for _, tb := range []string{"sqlcli_test_ai_traffic", "sqlcli_test_ai_device_int"} {
		m.conn.Execute(ctx, "drop table "+tb+" purge", 1)
	}
	defer m.conn.Execute(ctx, "drop table sqlcli_test_ai_device_int purge", 1)
	defer m.conn.Execute(ctx, "drop table sqlcli_test_ai_traffic purge", 1)
	run(m, "create table sqlcli_test_ai_device_int (int_id number primary key, device_name varchar2(100), if_name varchar2(100))")
	run(m, "create table sqlcli_test_ai_traffic (int_id number references sqlcli_test_ai_device_int, sampled_at date, in_speed number, out_speed number)")
	run(m, "comment on column sqlcli_test_ai_traffic.in_speed is 'incoming bits per second'")
	const req = "get top 10 interfaces by speed in last 24 hours"

	cache := ai.NewSchemaCache()
	allS, err := cache.BuildFor(ctx, m.conn, req, "", 1000)
	if err != nil {
		t.Fatal(err)
	}
	all := allS.Shared
	if allS.Extra != "" || !strings.Contains(all, "IN_SPEED NUMBER /* incoming bits per second */") || !strings.Contains(all, "IF_NAME VARCHAR2(100)") {
		t.Fatalf("all tables should be in the shared part:\n%s\nextra:\n%s", all, allS.Extra)
	}
	// the shared part is the same whatever the request or the editor text: one cache entry
	other, _ := cache.BuildFor(ctx, m.conn, "customers by country", "select * from sqlcli_test_ai_traffic;", 1000)
	inline, _ := cache.Build(ctx, m.conn, "select * from sqlcli_test_ai_device_int where ", "", 1000)
	if other.Shared != all || inline.Shared != all {
		t.Fatal("the shared description should not depend on the request")
	}
	fewS, err := ai.NewSchemaCache().BuildFor(ctx, m.conn, req, "", 4)
	if err != nil {
		t.Fatal(err)
	}
	few := fewS.Shared + fewS.Extra
	t.Logf("%d bytes (all), %d bytes shared + %d bytes extra (4 tables):\nEXTRA:\n%s", len(all), len(fewS.Shared), len(fewS.Extra), fewS.Extra)
	if !strings.Contains(few, "TABLE SQLCLI_TEST_AI_TRAFFIC (") || !strings.Contains(few, "TABLE SQLCLI_TEST_AI_DEVICE_INT (") ||
		!strings.Contains(few, "foreign key INT_ID -> SQLCLI_TEST_AI_DEVICE_INT(INT_ID)") {
		t.Fatalf("the matching tables should be described:\n%s", few)
	}
}
