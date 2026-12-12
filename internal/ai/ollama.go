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
	"time"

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
	client    *http.Client

	once sync.Once
	fim  string // "insert" (API suffix), "qwen", "starcoder", "codestral", "deepseek" or "" (no FIM)
}

func newOllama(name string, c config.AILocal, cpu bool) *Ollama {
	ep := strings.TrimRight(c.Endpoint, "/")
	if ep == "" {
		ep = "http://localhost:11434"
	}
	return &Ollama{name: name, endpoint: ep, model: c.Model, keepAlive: c.KeepAlive, numCtx: c.NumCtx, cpu: cpu,
		client: &http.Client{Timeout: 5 * time.Minute}}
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

// detect finds how the model does fill-in-the-middle.
func (o *Ollama) detect(ctx context.Context) {
	var show struct {
		Capabilities []string `json:"capabilities"`
	}
	if b, err := o.post(ctx, "/api/show", map[string]any{"model": o.model}); err == nil {
		_ = json.Unmarshal(b, &show)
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
	prefix := r.Prefix
	if r.Schema != "" {
		prefix = commentBlock(r.Schema) + prefix
	}
	body := map[string]any{"model": o.model, "stream": false, "options": o.options()}
	if o.keepAlive != "" {
		body["keep_alive"] = o.keepAlive
	}
	switch o.fim {
	case "insert":
		body["prompt"], body["suffix"] = prefix, r.Suffix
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
func (o *Ollama) Ask(ctx context.Context, system, question string) (string, error) {
	opt := o.options()
	opt["temperature"], opt["num_predict"] = 0.1, 4096
	delete(opt, "stop") // the FIM stops don't apply to chat
	body := map[string]any{"model": o.model, "stream": false, "options": opt,
		"messages": []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": question}}}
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
