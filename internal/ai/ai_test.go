package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"sqlcli/internal/config"
)

func TestTrim(t *testing.T) {
	for _, c := range []struct{ in, prefix, suffix, want string }{
		{"dept d on e.deptno = d.deptno\n where e.sal > 2000;\n\n-- MySQL ...", "  join ", "\n where e.sal > 2000;", "dept d on e.deptno = d.deptno"},
		{"```sql\nselect 1 from dual\n```", "", "", "select 1 from dual"},
		{"  join dept d", "  join ", "", "dept d"}, // started again from the line
		{"a\n\nb", "", "", "a"},
		{"   \n", "", "", ""},
		{strings.Repeat("x\n", 20), "", "", strings.TrimSuffix(strings.Repeat("x\n", maxLines), "\n")},
	} {
		if got := Trim(c.in, c.prefix, c.suffix); got != c.want {
			t.Errorf("Trim(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestOllama(t *testing.T) {
	var gen []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		switch r.URL.Path {
		case "/api/show":
			json.NewEncoder(w).Encode(map[string]any{"capabilities": []string{"completion", "tools"}})
		case "/api/generate":
			gen = append(gen, body)
			if body["model"] == "missing" {
				w.WriteHeader(404)
				json.NewEncoder(w).Encode(map[string]any{"error": `model "missing" not found`})
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"response": "dept d on e.deptno = d.deptno"})
		}
	}))
	defer srv.Close()
	cfg := config.AI{GPU: config.AILocal{Endpoint: srv.URL, Model: "qwen3-coder:30b", KeepAlive: "30m"},
		CPU: config.AILocal{Endpoint: srv.URL, Model: "qwen3-coder:30b"}}
	gpu, _ := New(cfg, "gpu")
	out, err := gpu.Complete(context.Background(), Request{Prefix: "select * from emp e join ", Suffix: "\nwhere 1=1", Schema: Schema{Shared: "TABLE EMP (EMPNO NUMBER)"}})
	if err != nil || out != "dept d on e.deptno = d.deptno" || gpu.External() {
		t.Fatalf("complete: %q %v", out, err)
	}
	b := gen[0]
	prompt, _ := b["prompt"].(string)
	if b["raw"] != true || !strings.HasPrefix(prompt, "<|fim_prefix|>-- TABLE EMP (EMPNO NUMBER)\nselect * from emp e join <|fim_suffix|>\nwhere 1=1<|fim_middle|>") || b["keep_alive"] != "30m" {
		t.Fatalf("gpu request: %v", b)
	}
	if _, ok := b["options"].(map[string]any)["num_gpu"]; ok {
		t.Fatal("gpu: no num_gpu")
	}
	cpu, _ := New(cfg, "cpu")
	cpu.Complete(context.Background(), Request{Prefix: "x"})
	if n := gen[1]["options"].(map[string]any)["num_gpu"]; n != float64(0) {
		t.Fatalf("cpu: num_gpu %v", n)
	}
	if err := cpu.Warm(context.Background()); err != nil || gen[2]["prompt"] != "" {
		t.Fatalf("warm: %v %v", err, gen[2])
	}
	bad, _ := New(config.AI{GPU: config.AILocal{Endpoint: srv.URL, Model: "missing"}}, "gpu")
	if _, err := bad.Complete(context.Background(), Request{}); err == nil || !strings.Contains(err.Error(), `model "missing" not found`) {
		t.Fatalf("error: %v", err)
	}
	if p, err := New(cfg, "off"); p != nil || err != nil {
		t.Fatal("off")
	}
}

func TestClaude(t *testing.T) {
	var reqs []*http.Request
	var bodies []map[string]any
	rejectFallbacks := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(b, &body)
		reqs, bodies = append(reqs, r), append(bodies, body)
		if rejectFallbacks && body["fallbacks"] != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"Unexpected value(s) for the anthropic-beta header"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"dept d on e.deptno = d.deptno"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}`))
	}))
	defer srv.Close()
	os.Unsetenv("ANTHROPIC_API_KEY")
	os.Unsetenv("ANTHROPIC_BASE_URL")
	settings := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(settings, []byte(`{"env": {"ANTHROPIC_API_KEY": "sk-from-settings", "ANTHROPIC_BASE_URL": "`+srv.URL+`/v1"}}`), 0o600)
	cfg := config.AI{Claude: config.AIClaude{Model: "claude-opus-5-5", Settings: settings, InlineEffort: "low"}}
	p, err := New(cfg, "claude")
	if err != nil || !p.External() {
		t.Fatal(err)
	}
	out, err := p.Complete(context.Background(), Request{Prefix: "select * from emp e join ", Suffix: ";", Schema: Schema{Shared: "TABLE EMP (EMPNO NUMBER)", Extra: "TABLE DEPT (DEPTNO NUMBER)"}})
	if err != nil || out != "dept d on e.deptno = d.deptno" {
		t.Fatalf("complete: %q %v", out, err)
	}
	r, b := reqs[0], bodies[0]
	// the base URL as given ("/v1" included: the SDK adds v1/messages, as in Claude Code)
	if r.Header.Get("Authorization") != "Bearer sk-from-settings" || r.URL.Path != "/v1/v1/messages" {
		t.Fatalf("request: auth %q path %q", r.Header.Get("Authorization"), r.URL.Path)
	}
	if b["model"] != "claude-opus-5-5" || b["output_config"].(map[string]any)["effort"] != "low" || b["fallbacks"] != "default" ||
		!strings.Contains(r.Header.Get("Anthropic-Beta"), "server-side-fallback-2026-07-01") {
		t.Fatalf("body: %v beta %q", b, r.Header.Get("Anthropic-Beta"))
	}
	msg := b["messages"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"]
	// the shared schema first in the system prompt, cached; the instructions
	// after it; the extra tables in the user message
	sys := b["system"].([]any)
	first, second := sys[0].(map[string]any), sys[1].(map[string]any)
	if msg != "More tables for this request:\nTABLE DEPT (DEPTNO NUMBER)\nselect * from emp e join <CURSOR>;" ||
		!strings.HasSuffix(first["text"].(string), "TABLE EMP (EMPNO NUMBER)") || first["cache_control"].(map[string]any)["type"] != "ephemeral" ||
		!strings.HasPrefix(second["text"].(string), "You complete Oracle SQL") || second["cache_control"] != nil {
		t.Fatalf("prompt: %v / %v", msg, sys)
	}
	// a proxy that refuses the fallbacks beta: retried without it, and it stays off
	rejectFallbacks = true
	p2, _ := New(cfg, "claude")
	if out, err := p2.Complete(context.Background(), Request{Prefix: "x"}); err != nil || out == "" {
		t.Fatalf("retry without fallbacks: %q %v", out, err)
	}
	n := len(bodies)
	if bodies[n-1]["fallbacks"] != nil || bodies[n-2]["fallbacks"] == nil {
		t.Fatal("the retry should drop fallbacks")
	}
	p2.Complete(context.Background(), Request{Prefix: "y"})
	if bodies[len(bodies)-1]["fallbacks"] != nil || len(bodies) != n+1 {
		t.Fatal("fallbacks should stay off")
	}
	// auth_header = "x-api-key"
	cfgX := cfg
	cfgX.Claude.Auth = "x-api-key"
	px, _ := New(cfgX, "claude")
	px.Complete(context.Background(), Request{Prefix: "z"})
	if r := reqs[len(reqs)-1]; r.Header.Get("X-Api-Key") != "sk-from-settings" || r.Header.Get("Authorization") != "" {
		t.Fatalf("x-api-key: %q / %q", r.Header.Get("X-Api-Key"), r.Header.Get("Authorization"))
	}
	// the environment wins over the settings file; no key at all is an error
	os.Setenv("ANTHROPIC_API_KEY", "sk-env")
	defer os.Unsetenv("ANTHROPIC_API_KEY")
	if k, base := credentials(cfg.Claude); k != "sk-env" || base != srv.URL+"/v1" {
		t.Fatalf("credentials: %q %q", k, base)
	}
	os.Unsetenv("ANTHROPIC_API_KEY")
	if _, err := New(config.AI{Claude: config.AIClaude{Settings: filepath.Join(t.TempDir(), "none.json")}}, "claude"); err == nil || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") {
		t.Fatalf("no key: %v", err)
	}
}

func TestParseFixAndDiff(t *testing.T) {
	code, why := ParseFix("Here is the fix:\n```sql\nselect customer_name\n  from orders;\n```\n**Why:** CUSTMER_NAME is misspelled.\n")
	if code != "select customer_name\n  from orders;" || why != "CUSTMER_NAME is misspelled." {
		t.Fatalf("fenced: %q / %q", code, why)
	}
	code, why = ParseFix("select 1 from dual\nWhy: missing FROM")
	if code != "select 1 from dual" || why != "missing FROM" {
		t.Fatalf("plain: %q / %q", code, why)
	}
	if code, _ := ParseFix("```\ncreate procedure p as begin null; end;\n/\n```"); code != "create procedure p as begin null; end;" {
		t.Fatalf("slash: %q", code)
	}
	d := LineDiff("select custmer_name\n  from orders", "select customer_name\n  from orders")
	if len(d) != 3 || d[0].Op != '-' || d[1].Op != '+' || d[2] != (DiffLine{' ', "  from orders"}) {
		t.Fatalf("diff: %+v", d)
	}
}

func TestAsk(t *testing.T) {
	var chat map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/chat" {
			json.NewDecoder(r.Body).Decode(&chat)
			json.NewEncoder(w).Encode(map[string]any{"message": map[string]any{"content": "<think>hmm</think>```sql\nselect 1 from dual\n```\nWhy: x"}})
			return
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		chat = body
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"m","type":"message","role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	defer srv.Close()
	p, _ := New(config.AI{CPU: config.AILocal{Endpoint: srv.URL, Model: "qwen3-coder:30b"}}, "cpu")
	code, why, err := Fix(context.Background(), p, "select 1", "ORA-00923: FROM keyword not found", Schema{Shared: "TABLE X (A NUMBER)"})
	if err != nil || code != "select 1 from dual" || why != "x" {
		t.Fatalf("ollama fix: %q %q %v", code, why, err)
	}
	msgs := chat["messages"].([]any)
	sys := msgs[0].(map[string]any)["content"].(string)
	q := msgs[1].(map[string]any)["content"].(string)
	if !strings.HasPrefix(sys, schemaHeader+"TABLE X (A NUMBER)\n\nYou fix Oracle") || q != "Error:\nORA-00923: FROM keyword not found\n\nStatement:\nselect 1" ||
		chat["options"].(map[string]any)["num_gpu"] != float64(0) {
		t.Fatalf("chat request: %v", chat)
	}
	os.Setenv("ANTHROPIC_API_KEY", "k")
	defer os.Unsetenv("ANTHROPIC_API_KEY")
	c, _ := New(config.AI{Claude: config.AIClaude{BaseURL: srv.URL, FixEffort: "high", Settings: "/nonexistent"}}, "claude")
	if out, err := c.Ask(context.Background(), Question{Instructions: "sys", Text: "q"}); err != nil || out != "ok" || chat["output_config"].(map[string]any)["effort"] != "high" {
		t.Fatalf("claude ask: %q %v %v", out, err, chat["output_config"])
	}
}

type askFake struct {
	q      Question
	answer string
}

func (f *askFake) Complete(context.Context, Request) (string, error) { return "", nil }
func (f *askFake) Name() string                                      { return "gpu" }
func (f *askFake) External() bool                                    { return false }
func (f *askFake) Warm(context.Context) error                        { return nil }
func (f *askFake) Ask(_ context.Context, q Question) (string, error) {
	f.q = q
	return f.answer, nil
}

func TestGenerate(t *testing.T) {
	if got := strings.Join(requestWords("Top 10 customers with the highest orders total last month, by countries"), ","); got != "CUSTOMER,HIGHEST,ORDER,COUNTRY" {
		t.Fatalf("words: %s", got)
	}
	f := &askFake{answer: "```sql\nselect name\n  from customers\n fetch first 10 rows only;\n```"}
	code, err := Generate(context.Background(), f, "top 10 customers", "select 1 from dual;", Schema{Shared: "TABLE CUSTOMERS (NAME VARCHAR2(50))"})
	if err != nil || code != "select name\n  from customers\n fetch first 10 rows only;" {
		t.Fatalf("generate: %q %v", code, err)
	}
	if f.q.Schema.Shared != "TABLE CUSTOMERS (NAME VARCHAR2(50))" || f.q.Instructions != generateInstructions || !strings.HasPrefix(f.q.Text, "Request: top 10 customers") || !strings.Contains(f.q.Text, "select 1 from dual;") {
		t.Fatalf("prompt: %+v", f.q)
	}
}

func TestSchemaMatch(t *testing.T) {
	for _, c := range []struct {
		name, word string
		want       bool
	}{{"DEVICE_INT", "INTERFACE", true}, {"IN_SPEED", "SPEED", true}, {"MRTG_LOG", "SPEED", false}, {"IN_X", "INTERFACE", false}} {
		if got := tokenMatch(c.name, c.word); got != c.want {
			t.Errorf("tokenMatch(%s, %s) = %v", c.name, c.word, got)
		}
	}
	if got := fkTarget("A_ID, B_ID -> PARENT(A_ID, B_ID)"); got != "PARENT" {
		t.Errorf("fkTarget: %q", got)
	}
	if got := strings.Join(requestWords("get top 10 interfaces by speed in last 24 hours"), ","); got != "INTERFACE,SPEED" {
		t.Errorf("words: %s", got)
	}
}

func TestThinkValue(t *testing.T) {
	qwen4 := []any{false, "off", "low", "high", "xhigh"}
	gptoss := []any{"low", "medium", "high"}
	onoff := []any{false, true}
	for _, c := range []struct {
		thinks bool
		values []any
		effort string
		want   any
		ok     bool
	}{
		{true, qwen4, "off", false, true},
		{true, qwen4, "low", "low", true},
		{true, qwen4, "medium", "low", true}, // not above the effort asked
		{true, qwen4, "high", "high", true},
		{true, qwen4, "max", "xhigh", true},
		{true, gptoss, "off", "low", true}, // it can't stop thinking
		{true, gptoss, "medium", "medium", true},
		{true, gptoss, "max", "high", true},
		{true, onoff, "off", false, true},
		{true, onoff, "high", true, true},
		{true, nil, "low", true, true}, // thinks, no levels listed (deepseek-r1)
		{true, nil, "off", false, true},
		{false, []any{false}, "high", nil, false}, // qwen3-coder: nothing sent
	} {
		got, ok := thinkValue(c.thinks, c.values, c.effort)
		if got != c.want || ok != c.ok {
			t.Errorf("thinkValue(%v, %v, %s) = %v %v, want %v %v", c.thinks, c.values, c.effort, got, ok, c.want, c.ok)
		}
	}
}

// What Ollama gets: think per request kind, nothing for a model that doesn't think.
func TestOllamaThink(t *testing.T) {
	var mu sync.Mutex
	var thinks []any
	var predicts []any
	thinking := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		switch r.URL.Path {
		case "/api/show":
			if thinking {
				io.WriteString(w, `{"capabilities":["completion","thinking"],"thinking":{"values":[false,"off","low","high","xhigh"],"default":"high"}}`)
			} else {
				io.WriteString(w, `{"capabilities":["completion"],"thinking":{"values":[false],"default":false}}`)
			}
		case "/api/chat":
			mu.Lock()
			v, ok := body["think"]
			if !ok {
				v = "none"
			}
			thinks = append(thinks, v)
			predicts = append(predicts, body["options"].(map[string]any)["num_predict"])
			mu.Unlock()
			io.WriteString(w, `{"message":{"content":"select 1 from dual;"},"done":true}`)
		}
	}))
	defer srv.Close()
	cfg := config.AILocal{Endpoint: srv.URL, Model: "qwen4:latest", InlineEffort: "off", FixEffort: "high", GenEffort: "medium"}
	p, _ := New(config.AI{GPU: cfg}, "gpu")
	ctx := context.Background()
	if _, _, err := Fix(ctx, p, "select 1 from dua", "ORA-00942", Schema{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Generate(ctx, p, "one row", "", Schema{}); err != nil {
		t.Fatal(err)
	}
	d := fmt.Sprint(Details(p))
	if !strings.Contains(d, "{Fix effort high}") || !strings.Contains(d, "{SQL effort medium (sent as low: the model's levels are [false off low high xhigh])}") ||
		!strings.Contains(d, "{Inline effort off (completion without thinking)}") {
		t.Fatalf("details: %s", d)
	}
	thinking = false
	p2, _ := New(config.AI{GPU: cfg}, "gpu")
	if _, err := Generate(ctx, p2, "one row", "", Schema{}); err != nil {
		t.Fatal(err)
	}
	if d := fmt.Sprint(Details(p2)); !strings.Contains(d, "{SQL effort medium (the model doesn't think)}") {
		t.Fatalf("details: %s", d)
	}
	mu.Lock()
	defer mu.Unlock()
	if fmt.Sprint(thinks) != "[high low none]" || fmt.Sprint(predicts) != "[32768 32768 4096]" {
		t.Fatalf("think sent: %v, num_predict %v", thinks, predicts)
	}
}
