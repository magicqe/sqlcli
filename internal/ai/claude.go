package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"sqlcli/internal/config"
)

// Claude completes with Claude through the Messages API, directly or
// through a proxy (ANTHROPIC_BASE_URL). The API key and base URL come from
// the environment, or else from the "env" block of a Claude Code
// settings.json, so the key needs no copy in sqlcli's config.
type Claude struct {
	client    anthropic.Client
	model     string
	base      string                           // the proxy or API address ("" = Anthropic's)
	effort    anthropic.BetaOutputConfigEffort // inline completion
	fixEffort anthropic.BetaOutputConfigEffort // fixing errors
	genEffort anthropic.BetaOutputConfigEffort // generating SQL
	cacheTTL  string                           // "5m" or "1h": how long the cached schema lives
	fallbacks atomic.Bool                      // server-side refusal fallbacks (off once the proxy rejects them)
}

// settingsEnv reads the "env" block of a Claude Code settings.json.
func settingsEnv(path string) map[string]string {
	if strings.HasPrefix(path, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(h, path[2:])
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var s struct {
		Env map[string]string `json:"env"`
	}
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	return s.Env
}

// credentials returns the API key and base URL: the environment first, then
// the settings file; base_url in sqlcli's config overrides the base URL.
func credentials(c config.AIClaude) (key, base string) {
	env := settingsEnv(c.Settings)
	pick := func(name string) string {
		if v := os.Getenv(name); v != "" {
			return v
		}
		return env[name]
	}
	key, base = pick("ANTHROPIC_API_KEY"), pick("ANTHROPIC_BASE_URL")
	if c.BaseURL != "" {
		base = c.BaseURL
	}
	return key, base
}

func newClaude(c config.AIClaude) (*Claude, error) {
	key, base := credentials(c)
	if key == "" {
		return nil, fmt.Errorf("no ANTHROPIC_API_KEY in the environment or in %s", c.Settings)
	}
	// no request timeout of its own: each request's context has its deadline
	// (inline 90 s, fixes 5 min, SQL generate_timeout_seconds)
	opts := []option.RequestOption{option.WithMaxRetries(1)}
	if c.Auth == "x-api-key" { // some proxies want the key in x-api-key
		opts = append(opts, option.WithHeader("x-api-key", key), option.WithHeaderDel("authorization"))
	} else {
		opts = append(opts, option.WithAPIKey(key)) // Authorization: Bearer
	}
	if base != "" {
		opts = append(opts, option.WithBaseURL(base))
	}
	model := c.Model
	if model == "" {
		model = "claude-opus-5-5"
	}
	effort := anthropic.BetaOutputConfigEffort(c.InlineEffort)
	if effort == "" {
		effort = anthropic.BetaOutputConfigEffortLow
	}
	fixEffort := anthropic.BetaOutputConfigEffort(c.FixEffort)
	if fixEffort == "" {
		fixEffort = anthropic.BetaOutputConfigEffortMedium
	}
	genEffort := anthropic.BetaOutputConfigEffort(c.GenEffort)
	if genEffort == "" {
		genEffort = anthropic.BetaOutputConfigEffortMedium
	}
	cacheTTL := c.CacheTTL
	if cacheTTL != "1h" {
		cacheTTL = "5m"
	}
	cl := &Claude{client: anthropic.NewClient(opts...), model: model, base: base, effort: effort, fixEffort: fixEffort, genEffort: genEffort, cacheTTL: cacheTTL}
	cl.fallbacks.Store(true)
	return cl, nil
}

func (c *Claude) Name() string                   { return "claude" }
func (c *Claude) External() bool                 { return true }
func (c *Claude) Warm(ctx context.Context) error { return nil }

const claudeInstructions = `You complete Oracle SQL and PL/SQL in a terminal SQL editor.
The user message is the editor text with <CURSOR> where the cursor is.
Reply with only the text to insert at <CURSOR>: no explanation, no code fences, and no repetition of the text before or after the cursor.
Prefer short completions: the rest of the line or of the statement.
Use the tables, columns and packages of the schema below when the completion needs names; never invent names that aren't there.
If nothing useful fits, reply with nothing.`

// Complete asks Claude for the text at the cursor.
func (c *Claude) Complete(ctx context.Context, r Request) (string, error) {
	return c.send(ctx, anthropic.BetaMessageNewParams{
		Model:        c.model,
		MaxTokens:    4096,
		System:       c.system(r.Schema, claudeInstructions),
		OutputConfig: anthropic.BetaOutputConfigParam{Effort: c.effort},
		Messages:     []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(extraPart(r.Schema) + r.Prefix + "<CURSOR>" + r.Suffix))},
	})
}

// Ask sends a question: fixing an error at fix_effort, generating SQL
// (Generate marks its context) at generate_effort.
func (c *Claude) Ask(ctx context.Context, q Question) (string, error) {
	effort := c.fixEffort
	if isGenerate(ctx) {
		effort = c.genEffort
	}
	return c.send(ctx, anthropic.BetaMessageNewParams{
		Model:        c.model,
		MaxTokens:    16000,
		System:       c.system(q.Schema, q.Instructions),
		OutputConfig: anthropic.BetaOutputConfigParam{Effort: effort},
		Messages:     []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(extraPart(q.Schema) + q.Text))},
	})
}

// send sends a request (with refusal fallbacks while the proxy takes them)
// and returns the text of the answer ("" for a refusal).
func (c *Claude) send(ctx context.Context, params anthropic.BetaMessageNewParams) (string, error) {
	if c.fallbacks.Load() { // a refused request is answered by a fallback model in the same call
		params.Fallbacks = anthropic.BetaFallbacksParamOfDefault()
		params.Betas = []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01}
	}
	resp, err := c.client.Beta.Messages.New(ctx, params)
	if err != nil && c.fallbacks.Load() && rejectsFallbacks(err) {
		c.fallbacks.Store(false) // the proxy doesn't pass the beta on: go on without it
		params.Fallbacks, params.Betas = anthropic.BetaFallbacksParamUnion{}, nil
		resp, err = c.client.Beta.Messages.New(ctx, params)
	}
	if err != nil {
		return "", err
	}
	reportUsage(ctx, Usage{In: int(resp.Usage.InputTokens), Out: int(resp.Usage.OutputTokens),
		CacheRead: int(resp.Usage.CacheReadInputTokens), CacheWrite: int(resp.Usage.CacheCreationInputTokens)})
	if resp.StopReason == anthropic.BetaStopReasonRefusal {
		return "", nil
	}
	var b strings.Builder
	for _, block := range resp.Content {
		if t, ok := block.AsAny().(anthropic.BetaTextBlock); ok {
			b.WriteString(t.Text)
		}
	}
	return b.String(), nil
}

// rejectsFallbacks reports an error caused by the fallbacks parameter or
// its beta header (a proxy that doesn't know them).
func rejectsFallbacks(err error) bool {
	var apierr *anthropic.Error
	if !errors.As(err, &apierr) || apierr.StatusCode != 400 {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "fallback") || strings.Contains(s, "beta")
}

// Details are the model, address and efforts, for the AI status page.
func (c *Claude) Details() []Detail {
	base := c.base
	if base == "" {
		base = "api.anthropic.com"
	}
	return []Detail{{"Model", c.model}, {"Address", base},
		{"Inline effort", string(c.effort)}, {"Fix effort", string(c.fixEffort)}, {"SQL effort", string(c.genEffort)},
		{"Cache", "schema cached for " + c.cacheTTL + " after each use (cache_ttl)"}}
}

// system is the system prompt: the connection's schema first, marked for
// the prompt cache (every request on the connection starts with the same
// bytes, so inline completion, fixes and SQL share one cache entry), then
// the task's instructions.
func (c *Claude) system(s Schema, instructions string) []anthropic.BetaTextBlockParam {
	if s.Shared == "" {
		return []anthropic.BetaTextBlockParam{{Text: instructions}}
	}
	cc := anthropic.NewBetaCacheControlEphemeralParam()
	if c.cacheTTL == "1h" {
		cc.TTL = anthropic.BetaCacheControlEphemeralTTLTTL1h
	}
	return []anthropic.BetaTextBlockParam{
		{Text: schemaHeader + s.Shared, CacheControl: cc},
		{Text: instructions},
	}
}

// schemaHeader starts the shared schema description.
const schemaHeader = "Database schema (the tables, views and code the user's SQL can use):\n"

// extraPart is the request's extra tables, ahead of its text.
func extraPart(s Schema) string {
	if s.Extra == "" {
		return ""
	}
	return "More tables for this request:\n" + s.Extra + "\n"
}
