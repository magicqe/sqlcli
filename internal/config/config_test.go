package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecordPage(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		toml string
		want int
	}{
		{"[ui]\nrecord_page = 25\n", 25},
		{"[ui]\nrecord_page = 0\n", 10},  // invalid: default
		{"[ui]\nrecord_page = -5\n", 10}, // invalid: default
		{"[query]\nmax_rows = 50\n", 10}, // missing: default
	} {
		p := filepath.Join(dir, "c.toml")
		if err := os.WriteFile(p, []byte(c.toml), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(p)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.UI.RecordPage != c.want {
			t.Errorf("%q: record_page = %d, want %d", c.toml, cfg.UI.RecordPage, c.want)
		}
		if !cfg.UI.Mouse || !cfg.UI.ShowConnections {
			t.Errorf("%q: other [ui] defaults lost", c.toml)
		}
	}
}

func TestNewConfigFileHasDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "config.toml")
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if cfg.UI.RecordPage != 10 || !contains(string(b), "record_page = 10") {
		t.Fatalf("new config file:\n%s", b)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Fatalf("config mode %v, want 0600", st.Mode().Perm())
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

func TestSyntaxHighlightFlag(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		val  string
		want bool
		bad  bool
	}{
		{"true", true, false},
		{"false", false, false},
		{`"yes"`, true, false},
		{`"no"`, false, false},
		{`"YES"`, true, false},
		{`"on"`, true, false},
		{`"off"`, false, false},
		{`"maybe"`, false, true},
		{"", true, false}, // not set: default on
	} {
		p := filepath.Join(dir, "c.toml")
		body := "[editor]\n"
		if c.val != "" {
			body += "syntax_highlight = " + c.val + "\n"
		}
		_ = os.WriteFile(p, []byte(body), 0o600)
		cfg, err := Load(p)
		if c.bad {
			if err == nil || !strings.Contains(err.Error(), "yes/no") {
				t.Errorf("%s: want an error, got %v", c.val, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", c.val, err)
		}
		if bool(cfg.Editor.SyntaxHighlight) != c.want {
			t.Errorf("%s: got %v, want %v", c.val, cfg.Editor.SyntaxHighlight, c.want)
		}
	}

	// saving writes a plain TOML boolean
	cfg := Default()
	cfg.path = filepath.Join(dir, "saved.toml")
	cfg.Editor.SyntaxHighlight = false
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(cfg.path)
	if !strings.Contains(string(b), "syntax_highlight = false") {
		t.Fatalf("saved:\n%s", b)
	}
}

func TestSaveSessionOnExitOption(t *testing.T) {
	dir := t.TempDir()
	for val, want := range map[string]bool{"": true, "true": true, "false": false, `"yes"`: true, `"no"`: false} {
		p := filepath.Join(dir, "c.toml")
		body := "[ui]\n"
		if val != "" {
			body += "save_session_on_exit = " + val + "\n"
		}
		os.WriteFile(p, []byte(body), 0o600)
		cfg, err := Load(p)
		if err != nil {
			t.Fatal(err)
		}
		if bool(cfg.UI.SaveSessionOnExit) != want {
			t.Errorf("%q: got %v, want %v", val, cfg.UI.SaveSessionOnExit, want)
		}
	}
}

func TestSelectionColor(t *testing.T) {
	dir := t.TempDir()
	for val, ok := range map[string]bool{"": true, `"24"`: true, `"255"`: true, `"#3a5f9e"`: true, `"256"`: false, `"blue"`: false, `"#12345"`: false} {
		p := filepath.Join(dir, "c.toml")
		body := "[ui]\n"
		if val != "" {
			body += "selection_color = " + val + "\n"
		}
		os.WriteFile(p, []byte(body), 0o600)
		cfg, err := Load(p)
		if ok && err != nil {
			t.Errorf("%s: %v", val, err)
		}
		if !ok && (err == nil || !strings.Contains(err.Error(), "selection_color")) {
			t.Errorf("%s: want an error, got %v", val, err)
		}
		if val == "" && err == nil && cfg.UI.SelectionColor != "24" {
			t.Errorf("default %q", cfg.UI.SelectionColor)
		}
	}
}

// effort was renamed inline_effort: the old key counts unless the new one
// is there too, and saving writes only the new name.
func TestInlineEffortRename(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	os.WriteFile(path, []byte("[ai.gpu]\neffort = \"low\"\n[ai.cpu]\neffort = \"high\"\ninline_effort = \"medium\"\n[ai.claude]\neffort = \"medium\"\n"), 0o600)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AI.GPU.InlineEffort != "low" || cfg.AI.CPU.InlineEffort != "medium" || cfg.AI.Claude.InlineEffort != "medium" {
		t.Fatalf("inline efforts: gpu %q cpu %q claude %q", cfg.AI.GPU.InlineEffort, cfg.AI.CPU.InlineEffort, cfg.AI.Claude.InlineEffort)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if s := string(b); strings.Contains(s, "\neffort") || strings.Contains(s, " effort =") || !strings.Contains(s, "inline_effort = \"low\"") {
		t.Fatalf("saved:\n%s", s)
	}
	if cfg2, err := Load(path); err != nil || cfg2.AI.GPU.InlineEffort != "low" || cfg2.AI.Claude.InlineEffort != "medium" {
		t.Fatalf("reload: %v", err)
	}

	os.WriteFile(path, []byte("[ai.claude]\ninline_effort = \"fast\"\n"), 0o600)
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "claude.inline_effort") {
		t.Fatalf("bad value: %v", err)
	}
}

func TestGenerateDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	os.WriteFile(path, []byte("[ai]\nuse = \"gpu\"\n"), 0o600)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AI.GenTimeout != 300 || cfg.AI.GenComment != "-- generated by AI ({model}, {date})" {
		t.Fatalf("defaults: %d %q", cfg.AI.GenTimeout, cfg.AI.GenComment)
	}
	os.WriteFile(path, []byte("[ai]\ngenerated_comment = \"AI wrote this ({date})\"\n"), 0o600)
	if cfg, _ = Load(path); cfg.AI.GenComment != "-- AI wrote this ({date})" {
		t.Fatalf("made a comment: %q", cfg.AI.GenComment)
	}
	os.WriteFile(path, []byte("[ai]\ngenerated_comment = \"\"\n"), 0o600)
	if cfg, _ = Load(path); cfg.AI.GenComment != "" {
		t.Fatalf("off: %q", cfg.AI.GenComment)
	}
}

func TestCacheTTL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	os.WriteFile(path, []byte("[ai]\nuse = \"claude\"\n"), 0o600)
	if cfg, err := Load(path); err != nil || cfg.AI.Claude.CacheTTL != "5m" {
		t.Fatalf("default: %v", err)
	}
	os.WriteFile(path, []byte("[ai.claude]\ncache_ttl = \"1h\"\n"), 0o600)
	if cfg, err := Load(path); err != nil || cfg.AI.Claude.CacheTTL != "1h" {
		t.Fatalf("1h: %v", err)
	}
	os.WriteFile(path, []byte("[ai.claude]\ncache_ttl = \"10m\"\n"), 0o600)
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "claude.cache_ttl") {
		t.Fatalf("bad value: %v", err)
	}
}
