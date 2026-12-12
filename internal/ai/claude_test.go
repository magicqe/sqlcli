package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
			"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer srv.Close()
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	t.Setenv("ANTHROPIC_BASE_URL", "")
	p, err := New(config.AI{Claude: config.AIClaude{Model: "claude-opus-5-5", BaseURL: srv.URL, Settings: filepath.Join(t.TempDir(), "none.json"),
		Effort: "low", FixEffort: "medium", GenEffort: "high"}}, "claude")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, _, err := Fix(ctx, p, "select 1 from dua", "ORA-00942", ""); err != nil {
		t.Fatal(err)
	}
	if code, err := Generate(ctx, p, "one row", "", ""); err != nil || code != "select 1 from dual;" {
		t.Fatalf("generate: %q %v", code, err)
	}
	if _, err := p.Complete(ctx, Request{Prefix: "select "}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(efforts) != 3 || efforts[0] != "medium" || efforts[1] != "high" || efforts[2] != "low" {
		t.Fatalf("efforts sent: %v", efforts)
	}
	want := []Detail{{"Model", "claude-opus-5-5"}, {"Address", srv.URL}, {"Inline effort", "low"}, {"Fix effort", "medium"}, {"SQL effort", "high"}}
	if d := Details(p); fmt.Sprint(d) != fmt.Sprint(want) {
		t.Fatalf("details: %v", d)
	}
}
