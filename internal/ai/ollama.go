package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"sqlcli/internal/config"
)

// Ollama completes with a local model through Ollama's /api/generate.
// Fill-in-the-middle: models that declare it get the suffix in the API's
// "suffix" field; for code models whose Ollama template doesn't (e.g.
// qwen3-coder) sqlcli writes the model family's FIM tokens itself in raw
// mode. cpu keeps the model off the GPU (num_gpu = 0).
type Ollama struct {
	name      string
	endpoint  string
	model     string
	keepAlive string
	numCtx    int
	cpu       bool
	efforts   [3]string // thinking for inline completion, fixes, SQL
	client    *http.Client

	once sync.Once
	fim  string // "insert" (API suffix), "qwen", "starcoder", "codestral", "deepseek" or "" (no FIM)
	// thinking: whether the model thinks, and the values its "think" takes
	// (false, true, "low", "high" ...; none listed = true / false)
	thinks   bool
	thinkVal []any
	detected bool
	mu       sync.Mutex // guards the detected fields for Details (another goroutine)
}

func newOllama(name string, c config.AILocal, cpu bool) *Ollama {
	ep := strings.TrimRight(c.Endpoint, "/")
	if ep == "" {
		ep = "http://localhost:11434"
	}
	return &Ollama{name: name, endpoint: ep, model: c.Model, keepAlive: c.KeepAlive, numCtx: c.NumCtx, cpu: cpu,
		efforts: [3]string{c.InlineEffort, c.FixEffort, c.GenEffort},
		client:  &http.Client{}} // no limit of its own: each request's context has its deadline
}

func (o *Ollama) Name() string   { return o.name }
func (o *Ollama) External() bool { return false }

// fimTokens are the raw FIM formats of code model families.
var fimTokens = map[string][3]string{ // prefix, suffix, middle markers
	"qwen":      {"<|fim_prefix|>", "<|fim_suffix|>", "<|fim_middle|>"},
	"starcoder": {"<fim_prefix>", "<fim_suffix>", "<fim_middle>"},
	"deepseek":  {"<｜fim▁begin｜>", "<｜fim▁hole｜>", "<｜fim▁end｜>"},
}

// stops end a raw FIM generation.
var stops = []string{"<|endoftext|>", "<|fim_pad|>", "<|file_sep|>", "<|im_end|>", "<|fim_prefix|>", "<file_sep>", "<｜end▁of▁sentence｜>", "</s>"}

// detect finds how the model does fill-in-the-middle and thinking.
func (o *Ollama) detect(ctx context.Context) {
	var show struct {
		Capabilities []string `json:"capabilities"`
		Thinking     struct {
			Values []any `json:"values"`
		} `json:"thinking"`
	}
	if b, err := o.post(ctx, "/api/show", map[string]any{"model": o.model}); err == nil {
		_ = json.Unmarshal(b, &show)
	}
	o.mu.Lock() // Details reads these from the UI
	defer o.mu.Unlock()
	o.thinkVal = show.Thinking.Values
	o.detected = true
	for _, c := range show.Capabilities {
		if c == "thinking" {
			o.thinks = true
		}
	}
	for _, c := range show.Capabilities {
		if c == "insert" {
			o.fim = "insert"
			return
		}
	}
	m := strings.ToLower(o.model)
	switch {
	case strings.Contains(m, "qwen") && strings.Contains(m, "coder"):
		o.fim = "qwen"
	case strings.Contains(m, "starcoder"):
		o.fim = "starcoder"
	case strings.Contains(m, "codestral"):
		o.fim = "codestral"
	case strings.Contains(m, "deepseek") && strings.Contains(m, "coder"):
		o.fim = "deepseek"
	}
}

func (o *Ollama) options() map[string]any {
	opt := map[string]any{"temperature": 0.2, "num_predict": 128, "stop": stops}
	if o.cpu {
		opt["num_gpu"] = 0 // all layers on the CPU
	}
	if o.numCtx > 0 {
		// The same for every request: a different value reloads the model.
		opt["num_ctx"] = o.numCtx
	}
	return opt
}

// Complete asks the model for the text between Prefix and Suffix.
func (o *Ollama) Complete(ctx context.Context, r Request) (string, error) {
	o.once.Do(func() { o.detect(ctx) })
	// the shared schema first: the same prompt start every time, so Ollama
	// reuses what it already processed
	prefix := commentBlock(r.Schema.Shared) + commentBlock(r.Schema.Extra) + r.Prefix
	body := map[string]any{"model": o.model, "stream": false, "options": o.options()}
	if o.keepAlive != "" {
		body["keep_alive"] = o.keepAlive
	}
	switch o.fim {
	case "insert":
		body["prompt"], body["suffix"] = prefix, r.Suffix
		if v, ok := thinkValue(o.thinks, o.thinkVal, o.efforts[0]); ok { // raw prompts bypass thinking
			body["think"] = v
		}
	case "codestral":
		body["prompt"], body["raw"] = "[SUFFIX]"+r.Suffix+"[PREFIX]"+prefix, true
	case "":
		body["prompt"], body["raw"] = prefix, true // no FIM: continue the text
	default:
		t := fimTokens[o.fim]
		body["prompt"], body["raw"] = t[0]+prefix+t[1]+r.Suffix+t[2], true
	}
	b, err := o.post(ctx, "/api/generate", body)
	if err != nil {
		return "", err
	}
	var res struct {
		Response string `json:"response"`
		ollamaUsage
	}
	if err := json.Unmarshal(b, &res); err != nil {
		return "", err
	}
	res.report(ctx)
	return res.Response, nil
}

// Ask sends a chat question (system instructions and the question).
func (o *Ollama) Ask(ctx context.Context, q Question) (string, error) {
	// the shared schema first, then the instructions: fixes and SQL share
	// the prompt start, so Ollama reuses what it already processed
	system := q.Instructions
	if q.Schema.Shared != "" {
		system = schemaHeader + q.Schema.Shared + "\n\n" + q.Instructions
	}
	o.once.Do(func() { o.detect(ctx) })
	opt := o.options()
	opt["temperature"], opt["num_predict"] = 0.1, 4096
	delete(opt, "stop") // the FIM stops don't apply to chat
	body := map[string]any{"model": o.model, "stream": false, "options": opt,
		"messages": []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": extraPart(q.Schema) + q.Text}}}
	effort := o.efforts[1]
	if isGenerate(ctx) {
		effort = o.efforts[2]
	}
	if v, ok := thinkValue(o.thinks, o.thinkVal, effort); ok {
		body["think"] = v
		if v != false {
			opt["num_predict"] = 32768 // the thinking counts too: room for it and the answer
		}
	}
	if o.keepAlive != "" {
		body["keep_alive"] = o.keepAlive
	}
	b, err := o.post(ctx, "/api/chat", body)
	if err != nil {
		return "", err
	}
	var res struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		ollamaUsage
	}
	if err := json.Unmarshal(b, &res); err != nil {
		return "", err
	}
	res.report(ctx)
	return stripThink(res.Message.Content), nil
}

// stripThink removes a <think>...</think> part some local models write.
func stripThink(s string) string {
	for {
		i := strings.Index(s, "<think>")
		if i < 0 {
			return s
		}
		j := strings.Index(s[i:], "</think>")
		if j < 0 {
			return s[:i]
		}
		s = s[:i] + s[i+j+len("</think>"):]
	}
}

// Warm loads the model (an empty prompt) so the first suggestion is fast.
func (o *Ollama) Warm(ctx context.Context) error {
	o.once.Do(func() { o.detect(ctx) }) // also what the status page shows
	body := map[string]any{"model": o.model, "prompt": "", "stream": false, "options": o.options()}
	if o.keepAlive != "" {
		body["keep_alive"] = o.keepAlive
	}
	_, err := o.post(ctx, "/api/generate", body)
	return err
}

func (o *Ollama) post(ctx context.Context, path string, body any) ([]byte, error) {
	data, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.endpoint+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := o.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ollama at %s: %w", o.endpoint, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return nil, fmt.Errorf("ollama: %s", e.Error)
		}
		return nil, fmt.Errorf("ollama: HTTP %d", resp.StatusCode)
	}
	return b, nil
}

// commentBlock writes the schema description as SQL comments above the code.
func commentBlock(schema string) string {
	if schema == "" {
		return ""
	}
	var b strings.Builder
	for _, l := range strings.Split(strings.TrimRight(schema, "\n"), "\n") {
		b.WriteString("-- " + l + "\n")
	}
	return b.String()
}

// Details are the model, address and options, for the AI status page.
func (o *Ollama) Details() []Detail {
	runs := "GPU (as much as fits)"
	if o.cpu {
		runs = "CPU only"
	}
	d := []Detail{{"Model", o.model}, {"Address", o.endpoint}, {"Runs on", runs}}
	if o.numCtx > 0 {
		d = append(d, Detail{"Context", fmt.Sprintf("%d tokens (num_ctx)", o.numCtx)})
	}
	if o.keepAlive != "" {
		d = append(d, Detail{"Keep loaded", o.keepAlive})
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for i, name := range []string{"Inline effort", "Fix effort", "SQL effort"} {
		v := o.efforts[i]
		switch t, ok := thinkValue(o.thinks, o.thinkVal, v); {
		case !o.detected:
		case !ok:
			v += " (the model doesn't think)"
		case i == 0 && o.fim != "insert":
			v += " (completion without thinking)"
		case t == false:
			v += " (thinking off)"
		case t == true:
			v += " (thinking on)"
		case t != v:
			v += fmt.Sprintf(" (sent as %v: the model's levels are %v)", t, o.thinkVal)
		}
		d = append(d, Detail{name, v})
	}
	return d
}

// ollamaUsage is the token counts in an Ollama answer.
type ollamaUsage struct {
	PromptEvalCount int `json:"prompt_eval_count"` // tokens of the prompt
	EvalCount       int `json:"eval_count"`        // tokens of the answer
}

func (u ollamaUsage) report(ctx context.Context) {
	reportUsage(ctx, Usage{In: u.PromptEvalCount, Out: u.EvalCount})
}

// effortRank orders the effort levels.
var effortRank = map[string]int{"off": 0, "low": 1, "medium": 2, "high": 3, "xhigh": 4, "max": 5}

// thinkValue is the "think" to send for an effort: the model's highest
// level not above it (or its lowest), true / false for a model without
// levels; ok = false for a model that doesn't think (nothing is sent).
func thinkValue(thinks bool, values []any, effort string) (any, bool) {
	if !thinks || effort == "" {
		return nil, false
	}
	var levels []string
	canOff := len(values) == 0
	for _, v := range values {
		switch v := v.(type) {
		case bool:
			canOff = canOff || !v
		case string:
			if v == "off" {
				canOff = true
			} else if _, ok := effortRank[v]; ok {
				levels = append(levels, v)
			}
		}
	}
	if effort == "off" {
		if canOff {
			return false, true
		}
		effort = "low" // it always thinks: as little as it can
	}
	if len(levels) == 0 {
		return true, true
	}
	best, lowest := "", ""
	for _, l := range levels {
		r := effortRank[l]
		if lowest == "" || r < effortRank[lowest] {
			lowest = l
		}
		if r <= effortRank[effort] && (best == "" || r > effortRank[best]) {
			best = l
		}
	}
	if best == "" {
		best = lowest
	}
	return best, true
}
