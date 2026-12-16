// Package config loads and saves the application configuration as TOML.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// Connection describes one saved Oracle connection.
type Connection struct {
	Name          string `toml:"name"`
	User          string `toml:"user"`
	Password      string `toml:"password,omitempty"`
	PasswordEnv   string `toml:"password_env,omitempty"` // read password from this env var
	ConnectString string `toml:"connect_string"`         // host:port/service, TNS alias, or full descriptor
	SysDBA        bool   `toml:"sysdba,omitempty"`
	ReadOnly      bool   `toml:"read_only,omitempty"`        // refuse DML/DDL
	AI            *bool  `toml:"ai,omitempty"`               // AI completion for this connection (default: on)
	AISendMeta    *bool  `toml:"ai_send_metadata,omitempty"` // send this database's metadata to an external AI (default: [ai] send_metadata)
}

// ResolvedPassword returns the password, preferring PasswordEnv when set.
func (c Connection) ResolvedPassword() string {
	if c.PasswordEnv != "" {
		if v, ok := os.LookupEnv(c.PasswordEnv); ok {
			return v
		}
	}
	return c.Password
}

type Editor struct {
	TabWidth        int  `toml:"tab_width"`
	AutoIndent      bool `toml:"auto_indent"`
	SyntaxHighlight Flag `toml:"syntax_highlight"` // colour SQL keywords, strings, comments ...
	Completion      Flag `toml:"completion"`       // code completion (Ctrl-Space, or while typing)
}

// Flag is an on/off setting. Besides TOML's true / false it accepts the
// strings "yes" / "no" and "on" / "off".
type Flag bool

func (f *Flag) UnmarshalTOML(v any) error {
	switch x := v.(type) {
	case bool:
		*f = Flag(x)
		return nil
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "yes", "y", "true", "on", "1":
			*f = true
			return nil
		case "no", "n", "false", "off", "0":
			*f = false
			return nil
		}
		return fmt.Errorf("%q is not a yes/no value (use true, false, \"yes\" or \"no\")", x)
	}
	return fmt.Errorf("%v is not a yes/no value (use true, false, \"yes\" or \"no\")", v)
}

func (f Flag) MarshalTOML() ([]byte, error) {
	if f {
		return []byte("true"), nil
	}
	return []byte("false"), nil
}

type Query struct {
	MaxRows        int  `toml:"max_rows"`        // rows fetched per batch; more are fetched on scroll
	FetchAll       bool `toml:"fetch_all"`       // fetch all rows of every query right away
	TimeoutSeconds int  `toml:"timeout_seconds"` // 0 = no timeout
	AutoCommit     bool `toml:"auto_commit"`
	DBMSOutput     bool `toml:"dbms_output"`  // show DBMS_OUTPUT in the results pane
	Substitution   Flag `toml:"substitution"` // SQL*Plus &variables (SET DEFINE ON at start)
}

type UI struct {
	Mouse             bool   `toml:"mouse"`                // mouse wheel scrolls panes (hold Shift to select text)
	ShowConnections   bool   `toml:"show_connections"`     // connections panel visible at start (F2 toggles)
	RecordPage        int    `toml:"record_page"`          // records PgUp/PgDn move in the record view
	SaveSessionOnExit Flag   `toml:"save_session_on_exit"` // save the current session when quitting
	SelectionColor    string `toml:"selection_color"`      // background of the selected result row: 0-255 or "#rrggbb"
}

// AI configures AI completion: a local model through Ollama (on the GPU
// or the CPU) or Claude, chosen with Use.
type AI struct {
	Use          string   `toml:"use"`                      // "gpu", "cpu", "claude" or "off"
	Inline       bool     `toml:"inline"`                   // ghost-text suggestions while typing
	DelayMS      int      `toml:"delay_ms"`                 // pause in typing before a suggestion is asked for
	InComments   bool     `toml:"in_comments"`              // suggestions also while writing a -- or /* */ comment
	LogFile      string   `toml:"log_file"`                 // everything sent to the AI and its answers ("" = no log)
	GenTimeout   int      `toml:"generate_timeout_seconds"` // how long Shift-F7 waits for the SQL (0 = no limit)
	GenComment   string   `toml:"generated_comment"`        // comment line above generated SQL ({model}, {profile}, {date}); "" = none
	SendMetadata bool     `toml:"send_metadata"`            // send schema metadata to an external provider (Claude)
	SendRows     bool     `toml:"send_sample_rows"`         // send table data (not used yet; never by default)
	MaxTables    int      `toml:"max_tables"`               // tables described in a request
	GPU          AILocal  `toml:"gpu"`
	CPU          AILocal  `toml:"cpu"`
	Claude       AIClaude `toml:"claude"`
}

// AILocal is a model served by Ollama.
type AILocal struct {
	Endpoint     string `toml:"endpoint"`         // Ollama, e.g. http://localhost:11434
	Model        string `toml:"model"`            // e.g. qwen3-coder:30b
	KeepAlive    string `toml:"keep_alive"`       // how long Ollama keeps the model loaded
	NumCtx       int    `toml:"num_ctx"`          // context window in tokens (Ollama's default cuts long schemas)
	InlineEffort string `toml:"inline_effort"`    // thinking for inline completion: off, low ... max
	OldEffort    string `toml:"effort,omitempty"` // the old name of inline_effort (read, not written)
	FixEffort    string `toml:"fix_effort"`       // thinking for fixing errors (Shift-F6)
	GenEffort    string `toml:"generate_effort"`  // thinking for writing SQL (Shift-F7)
}

// AIClaude is Claude through the Messages API (directly or a proxy).
type AIClaude struct {
	Model        string `toml:"model"`
	BaseURL      string `toml:"base_url,omitempty"` // empty: ANTHROPIC_BASE_URL (environment or settings file)
	Settings     string `toml:"settings"`           // Claude Code settings.json whose "env" gives ANTHROPIC_API_KEY / ANTHROPIC_BASE_URL
	InlineEffort string `toml:"inline_effort"`      // inline completion: low (fast) ... high
	OldEffort    string `toml:"effort,omitempty"`   // the old name of inline_effort (read, not written)
	FixEffort    string `toml:"fix_effort"`         // fixing errors (Shift-F6)
	GenEffort    string `toml:"generate_effort"`    // writing SQL for a request (Shift-F7)
	CacheTTL     string `toml:"cache_ttl"`          // how long the cached schema lives: "5m" or "1h"
	Auth         string `toml:"auth_header"`        // how the key is sent: "bearer" (Authorization: Bearer) or "x-api-key"
}

// Import configures loading files into tables (tree Shift-I, IMPORT).
type Import struct {
	BatchSize  int    `toml:"batch_size"`  // rows sent to the database at once
	DateFormat string `toml:"date_format"` // dates besides ISO ones, Oracle style: "dd.mm.yyyy [hh24:mi[:ss]]"
	Decimal    string `toml:"decimal"`     // decimal separator in text files: "auto" (";"-separated files: ","), "." or ","
	OnError    string `toml:"on_error"`    // a row that fails: "skip" (write it to file.bad) or "stop"
	Encoding   string `toml:"encoding"`    // text files: "auto" (BOM or UTF-8), "utf-8", "utf-16", "windows-1250", "windows-1252", "iso-8859-2"
}

type History struct {
	Path       string `toml:"path,omitempty"` // empty = default location
	MaxEntries int    `toml:"max_entries"`    // shown in the history browser
}

type Oracle struct {
	// LibDir is the Oracle Instant Client directory. Empty = $ORACLE_HOME.
	LibDir string `toml:"lib_dir,omitempty"`
}

type Config struct {
	Oracle      Oracle             `toml:"oracle"`
	Editor      Editor             `toml:"editor"`
	Query       Query              `toml:"query"`
	History     History            `toml:"history"`
	UI          UI                 `toml:"ui"`
	Import      Import             `toml:"import"`
	AI          AI                 `toml:"ai"`
	Keys        map[string]KeyList `toml:"keys,omitempty"` // action -> keys (see keys.go)
	Connections []Connection       `toml:"connections"`

	path string
}

func Default() *Config {
	return &Config{
		Editor:  Editor{TabWidth: 4, AutoIndent: true, SyntaxHighlight: true, Completion: true},
		Query:   Query{MaxRows: 1000, TimeoutSeconds: 0, AutoCommit: false, DBMSOutput: true, Substitution: true},
		History: History{MaxEntries: 500},
		UI:      UI{Mouse: true, ShowConnections: true, RecordPage: 10, SaveSessionOnExit: true, SelectionColor: "24"},
		Import:  Import{BatchSize: 1000, DateFormat: "dd.mm.yyyy", Decimal: "auto", OnError: "skip", Encoding: "auto"},
		AI: AI{Use: "off", Inline: true, DelayMS: 500, SendMetadata: true, MaxTables: 30, GenTimeout: 300, GenComment: "-- generated by AI ({model}, {date})",
			GPU:    AILocal{Endpoint: "http://localhost:11434", Model: "qwen3-coder:30b", KeepAlive: "30m", NumCtx: 32768, InlineEffort: "off", FixEffort: "medium", GenEffort: "medium"},
			CPU:    AILocal{Endpoint: "http://localhost:11434", Model: "qwen3-coder:30b", KeepAlive: "30m", NumCtx: 32768, InlineEffort: "off", FixEffort: "medium", GenEffort: "medium"},
			Claude: AIClaude{Model: "claude-opus-5-5", Settings: "~/.claude/settings.json", InlineEffort: "low", FixEffort: "medium", GenEffort: "medium", CacheTTL: "5m"}},
	}
}

// DefaultPath returns $XDG_CONFIG_HOME/sqlcli/config.toml (or ~/.config/...).
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "sqlcli", "config.toml"), nil
}

// DefaultHistoryPath returns $XDG_STATE_HOME/sqlcli/history.db (or
// ~/.local/state/...); on Windows %LOCALAPPDATA%\sqlcli\history.db.
func DefaultHistoryPath() (string, error) {
	if runtime.GOOS == "windows" {
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "sqlcli", "history.db"), nil
		}
	}
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "sqlcli", "history.db"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "sqlcli", "history.db"), nil
}

// Load reads the config at path. A missing file creates one with defaults.
func Load(path string) (*Config, error) {
	cfg := Default()
	cfg.path = path
	md, err := toml.DecodeFile(path, cfg)
	if errors.Is(err, fs.ErrNotExist) {
		cfg.Connections = []Connection{{
			Name:          "example",
			User:          "scott",
			PasswordEnv:   "SQLCLI_PASSWORD",
			ConnectString: "localhost:1521/FREEPDB1",
		}}
		return cfg, cfg.Save()
	}
	if err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	// effort was renamed inline_effort: the old key still counts when the
	// new one isn't there; Save writes only the new name
	for _, p := range []struct {
		section string
		inline  *string
		old     *string
	}{{"gpu", &cfg.AI.GPU.InlineEffort, &cfg.AI.GPU.OldEffort}, {"cpu", &cfg.AI.CPU.InlineEffort, &cfg.AI.CPU.OldEffort},
		{"claude", &cfg.AI.Claude.InlineEffort, &cfg.AI.Claude.OldEffort}} {
		if *p.old != "" && !md.IsDefined("ai", p.section, "inline_effort") {
			*p.inline = *p.old
		}
		*p.old = ""
	}
	if cfg.Editor.TabWidth <= 0 {
		cfg.Editor.TabWidth = 4
	}
	if cfg.Query.MaxRows <= 0 {
		cfg.Query.MaxRows = 1000
	}
	if cfg.History.MaxEntries <= 0 {
		cfg.History.MaxEntries = 500
	}
	if cfg.UI.RecordPage <= 0 {
		cfg.UI.RecordPage = 10
	}
	if err := cfg.AI.check(); err != nil {
		return nil, fmt.Errorf("config %s: [ai] %w", path, err)
	}
	if err := cfg.Import.check(); err != nil {
		return nil, fmt.Errorf("config %s: [import] %w", path, err)
	}
	if _, err := cfg.KeyMap(); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	if !validColor(cfg.UI.SelectionColor) {
		return nil, fmt.Errorf("config %s: selection_color %q: use a number 0-255 or \"#rrggbb\"", path, cfg.UI.SelectionColor)
	}
	return cfg, nil
}

func (c *Config) Path() string { return c.path }

// Save writes the config back to its file (mode 0600, it may hold passwords).
func (c *Config) Save() error {
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return err
	}
	tmp := c.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString("# sqlcli configuration\n\n"); err != nil {
		f.Close()
		return err
	}
	if err := toml.NewEncoder(f).Encode(c); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, c.path)
}

// OracleLibDir returns the Instant Client directory to use, or "".
func (c *Config) OracleLibDir() string {
	if c.Oracle.LibDir != "" {
		return c.Oracle.LibDir
	}
	return os.Getenv("ORACLE_HOME")
}

var reHexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// validColor accepts "", a 256-colour number or "#rrggbb".
func validColor(c string) bool {
	c = strings.TrimSpace(c)
	if c == "" || reHexColor.MatchString(c) {
		return true
	}
	n, err := strconv.Atoi(c)
	return err == nil && n >= 0 && n <= 255
}

func (im *Import) check() error {
	if im.BatchSize <= 0 {
		im.BatchSize = 1000
	}
	if im.DateFormat == "" {
		im.DateFormat = "dd.mm.yyyy"
	}
	switch im.Decimal {
	case "":
		im.Decimal = "auto"
	case "auto", ".", ",":
	default:
		return fmt.Errorf("decimal %q: use \"auto\", \".\" or \",\"", im.Decimal)
	}
	switch im.OnError {
	case "":
		im.OnError = "skip"
	case "skip", "stop":
	default:
		return fmt.Errorf("on_error %q: use \"skip\" or \"stop\"", im.OnError)
	}
	switch strings.ToLower(im.Encoding) {
	case "":
		im.Encoding = "auto"
	case "auto", "utf-8", "utf8", "utf-16", "utf16", "windows-1250", "cp1250", "windows-1252", "cp1252", "iso-8859-2", "latin2":
	default:
		return fmt.Errorf("encoding %q: use auto, utf-8, utf-16, windows-1250, windows-1252 or iso-8859-2", im.Encoding)
	}
	return nil
}

func (a *AI) check() error {
	switch a.Use {
	case "":
		a.Use = "off"
	case "gpu", "cpu", "claude", "off":
	default:
		return fmt.Errorf("use %q: use \"gpu\", \"cpu\", \"claude\" or \"off\"", a.Use)
	}
	switch a.Claude.Auth {
	case "":
		a.Claude.Auth = "bearer"
	case "bearer", "x-api-key":
	default:
		return fmt.Errorf("claude.auth_header %q: use \"bearer\" or \"x-api-key\"", a.Claude.Auth)
	}
	switch a.Claude.FixEffort {
	case "":
		a.Claude.FixEffort = "medium"
	case "low", "medium", "high", "xhigh", "max":
	default:
		return fmt.Errorf("claude.fix_effort %q: use low, medium, high, xhigh or max", a.Claude.FixEffort)
	}
	for _, l := range []struct {
		name string
		p    *AILocal
	}{{"gpu", &a.GPU}, {"cpu", &a.CPU}} {
		for _, e := range []struct {
			key, def string
			v        *string
		}{{"inline_effort", "off", &l.p.InlineEffort}, {"fix_effort", "medium", &l.p.FixEffort}, {"generate_effort", "medium", &l.p.GenEffort}} {
			switch *e.v {
			case "":
				*e.v = e.def
			case "off", "low", "medium", "high", "xhigh", "max":
			default:
				return fmt.Errorf("%s.%s %q: use off, low, medium, high, xhigh or max", l.name, e.key, *e.v)
			}
		}
	}
	switch a.Claude.CacheTTL {
	case "":
		a.Claude.CacheTTL = "5m"
	case "5m", "1h":
	default:
		return fmt.Errorf("claude.cache_ttl %q: use \"5m\" or \"1h\"", a.Claude.CacheTTL)
	}
	switch a.Claude.GenEffort {
	case "":
		a.Claude.GenEffort = "medium"
	case "low", "medium", "high", "xhigh", "max":
	default:
		return fmt.Errorf("claude.generate_effort %q: use low, medium, high, xhigh or max", a.Claude.GenEffort)
	}
	switch a.Claude.InlineEffort {
	case "":
		a.Claude.InlineEffort = "low"
	case "low", "medium", "high", "xhigh", "max":
	default:
		return fmt.Errorf("claude.inline_effort %q: use low, medium, high, xhigh or max", a.Claude.InlineEffort)
	}
	if a.DelayMS <= 0 {
		a.DelayMS = 500
	}
	if t := strings.TrimSpace(a.GenComment); t != "" && !strings.HasPrefix(t, "--") {
		a.GenComment = "-- " + t // it must stay a comment
	}
	if a.GenTimeout < 0 {
		return fmt.Errorf("generate_timeout_seconds %d: use 0 (no limit) or more", a.GenTimeout)
	}
	if a.MaxTables <= 0 {
		a.MaxTables = 30
	}
	return nil
}

// AIEnabled reports whether AI completion is on for a connection.
func (c Connection) AIEnabled() bool { return c.AI == nil || *c.AI }

// AIMetadata reports whether a connection's metadata may go to an external
// provider.
func (c Connection) AIMetadata(def bool) bool {
	if c.AISendMeta != nil {
		return *c.AISendMeta
	}
	return def
}
