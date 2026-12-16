package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"sqlcli/internal/config"
)

// The effort sent: fix_effort for a fix, generate_effort for SQL from a
// request, effort for inline completion (a local fake of the Messages API).
func TestClaudeEfforts(t *testing.T) {
	var mu sync.Mutex
	var efforts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body struct {
			OutputConfig struct {
				Effort string `json:"effort"`
			} `json:"output_config"`
		}
		_ = json.Unmarshal(b, &body)
		mu.Lock()
		efforts = append(efforts, body.OutputConfig.Effort)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5",
			"content":[{"type":"text","text":"`+"```sql\\nselect 1 from dual;\\n```"+`"}],
			"stop_reason":"end_turn","usage":{"input_tokens":120,"output_tokens":45,"cache_read_input_tokens":7000,"cache_creation_input_tokens":0}}`)
	}))
	defer srv.Close()
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	t.Setenv("ANTHROPIC_BASE_URL", "")
	p, err := New(config.AI{Claude: config.AIClaude{Model: "claude-opus-5-5", BaseURL: srv.URL, Settings: filepath.Join(t.TempDir(), "none.json"),
		InlineEffort: "low", FixEffort: "medium", GenEffort: "high"}}, "claude")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, _, err := Fix(ctx, p, "select 1 from dua", "ORA-00942", Schema{}); err != nil {
		t.Fatal(err)
	}
	if code, err := Generate(ctx, p, "one row", "", Schema{}); err != nil || code != "select 1 from dual;" {
		t.Fatalf("generate: %q %v", code, err)
	}
	if _, err := p.Complete(ctx, Request{Prefix: "select "}); err != nil {
		t.Fatal(err)
	}
	// the tokens reach the monitor
	mon := NewMonitor()
	if _, err := mon.Wrap(p).Complete(ctx, Request{Prefix: "select "}); err != nil {
		t.Fatal(err)
	}
	if u := mon.Recent()[0].Tokens; u != (Usage{In: 120, Out: 45, CacheRead: 7000}) || u.Input() != 7120 {
		t.Fatalf("tokens: %+v", u)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(efforts) != 4 || efforts[0] != "medium" || efforts[1] != "high" || efforts[2] != "low" {
		t.Fatalf("efforts sent: %v", efforts)
	}
	want := []Detail{{"Model", "claude-opus-5-5"}, {"Address", srv.URL}, {"Inline effort", "low"}, {"Fix effort", "medium"}, {"SQL effort", "high"}, {"Cache", "schema cached for 5m after each use (cache_ttl)"}}
	if d := Details(p); fmt.Sprint(d) != fmt.Sprint(want) {
		t.Fatalf("details: %v", d)
	}
}

// Ollama's prompt_eval_count / eval_count become the request's tokens.
func TestOllamaTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/show":
			_, _ = io.WriteString(w, `{"capabilities":["completion"]}`)
		case "/api/generate":
			_, _ = io.WriteString(w, `{"response":"from dual","done":true,"prompt_eval_count":812,"eval_count":4}`)
		case "/api/chat":
			_, _ = io.WriteString(w, `{"message":{"role":"assistant","content":"select 1 from dual;"},"done":true,"prompt_eval_count":2400,"eval_count":30}`)
		}
	}))
	defer srv.Close()
	mon := NewMonitor()
	p, _ := New(config.AI{GPU: config.AILocal{Endpoint: srv.URL, Model: "qwen3-coder:30b"}}, "gpu")
	w := mon.Wrap(p)
	ctx := context.Background()
	if out, err := w.Complete(ctx, Request{Prefix: "select 1 "}); err != nil || out != "from dual" {
		t.Fatalf("complete: %q %v", out, err)
	}
	if _, err := w.Ask(ctx, Question{Instructions: "sys", Text: "q"}); err != nil {
		t.Fatal(err)
	}
	rec := mon.Recent()
	if rec[0].Tokens != (Usage{In: 2400, Out: 30}) || rec[1].Tokens != (Usage{In: 812, Out: 4}) {
		t.Fatalf("tokens: %+v / %+v", rec[0].Tokens, rec[1].Tokens)
	}
	tot := mon.Totals()
	if len(tot) != 1 || tot[0].Profile != "gpu" || tot[0].Requests != 2 || tot[0].Input() != 3212 || tot[0].Out != 34 {
		t.Fatalf("totals: %+v", tot)
	}
}

// Inline completion, fixes and SQL on one connection start with the same
// bytes, marked for the cache: one cache entry per connection.
func TestClaudeSharedSchemaCache(t *testing.T) {
	var mu sync.Mutex
	var systems []any
	var users []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		systems = append(systems, body["system"])
		users = append(users, body["messages"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"m","type":"message","role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"x"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer srv.Close()
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	for _, ttl := range []string{"5m", "1h"} {
		systems, users = nil, nil
		p, err := New(config.AI{Claude: config.AIClaude{BaseURL: srv.URL, Settings: filepath.Join(t.TempDir(), "none.json"), CacheTTL: ttl}}, "claude")
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		shared := "Oracle database, current schema.\nTABLE EMP (ID NUMBER)\nTables: EMP\n"
		p.Complete(ctx, Request{Prefix: "select ", Schema: Schema{Shared: shared, Extra: "TABLE X (A NUMBER)\n"}})
		Fix(ctx, p, "select nam from emp", "ORA-00904", Schema{Shared: shared})
		Generate(ctx, p, "all employees", "", Schema{Shared: shared, Extra: "TABLE Y (B NUMBER)\n"})
		mu.Lock()
		if len(systems) != 3 {
			t.Fatalf("%d requests", len(systems))
		}
		first := func(i int) map[string]any { return systems[i].([]any)[0].(map[string]any) }
		for i := range systems {
			if fmt.Sprint(first(i)) != fmt.Sprint(first(0)) {
				t.Errorf("ttl %s: request %d starts differently:\n%v\n%v", ttl, i, first(i), first(0))
			}
		}
		cc := first(0)["cache_control"].(map[string]any)
		if cc["type"] != "ephemeral" || (ttl == "1h") != (cc["ttl"] == "1h") || !strings.HasSuffix(first(0)["text"].(string), shared) {
			t.Errorf("ttl %s: cache control %v", ttl, cc)
		}
		if !strings.HasPrefix(users[0], "More tables for this request:\nTABLE X (A NUMBER)\n") || strings.Contains(users[1], "More tables") ||
			!strings.HasPrefix(users[2], "More tables for this request:\nTABLE Y (B NUMBER)\n") {
			t.Errorf("ttl %s: user messages %q", ttl, users)
		}
		mu.Unlock()
	}
}
