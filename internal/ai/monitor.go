package ai

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Monitor watches the requests sent to the AI: the running ones (which can
// be stopped) and the recent ones for the AI status page, and, with a log
// file, everything sent and received. Wrap puts a provider under it.
type Monitor struct {
	mu         sync.Mutex
	next       int
	running    []*Call
	recent     []Call // newest first
	logPath    string
	totals     map[string]*Total // per profile, since sqlcli started
	lastSchema string            // the schema last written to the log
	lastSchID  int               // the request it was written with
}

// Call is one request to the AI.
type Call struct {
	ID       int
	Profile  string // gpu, cpu, claude
	Kind     string // inline, fix, generate, warm, ask
	Summary  string // what it is about (one line)
	Start    time.Time
	Dur      time.Duration // when finished
	Sent     int           // characters sent
	Received int           // characters of the answer
	Err      string        // "" = answered
	Stopped  bool          // stopped from the status page
	Request  []Detail      // what was sent: schema, text before / after the cursor, or instructions and question
	Answer   string        // the answer (when finished)
	Tokens   Usage         // as the provider reported them (when finished)
	usage    *Usage        // filled by the provider
	cancel   context.CancelFunc
}

// Usage is the tokens of a request as the provider reported them. In
// is the input not read from or written to the cache (Claude); a local
// model reports all its input as In.
type Usage struct{ In, Out, CacheRead, CacheWrite int }

// Input is all the input tokens.
func (u Usage) Input() int { return u.In + u.CacheRead + u.CacheWrite }

// Total is the requests and tokens of a profile.
type Total struct {
	Profile  string
	Requests int
	Usage
}

type usageKey struct{}

// reportUsage hands a request's tokens to the monitor (if it watches).
func reportUsage(ctx context.Context, u Usage) {
	if p, ok := ctx.Value(usageKey{}).(*Usage); ok {
		*p = u
	}
}

// Totals are the tokens per profile since sqlcli started, by profile name.
func (mon *Monitor) Totals() []Total {
	mon.mu.Lock()
	defer mon.mu.Unlock()
	var out []Total
	for _, t := range mon.totals {
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Profile < out[j].Profile })
	return out
}

// maxRecent is how many finished requests are kept.
const maxRecent = 50

func NewMonitor() *Monitor { return &Monitor{} }

// SetLog sets the log file ("" = no log). A leading ~/ is the home directory.
func (mon *Monitor) SetLog(path string) {
	if strings.HasPrefix(path, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(h, path[2:])
		}
	}
	mon.mu.Lock()
	mon.logPath, mon.lastSchema = path, ""
	mon.mu.Unlock()
}

// LogPath is the log file ("" = none).
func (mon *Monitor) LogPath() string {
	mon.mu.Lock()
	defer mon.mu.Unlock()
	return mon.logPath
}

// Running returns the requests waiting for an answer, oldest first.
func (mon *Monitor) Running() []Call {
	mon.mu.Lock()
	defer mon.mu.Unlock()
	out := make([]Call, len(mon.running))
	for i, c := range mon.running {
		out[i] = *c
	}
	return out
}

// Recent returns the finished requests, newest first.
func (mon *Monitor) Recent() []Call {
	mon.mu.Lock()
	defer mon.mu.Unlock()
	return append([]Call(nil), mon.recent...)
}

// Stop stops waiting for a request's answer; false if it isn't running.
func (mon *Monitor) Stop(id int) bool {
	mon.mu.Lock()
	defer mon.mu.Unlock()
	for _, c := range mon.running {
		if c.ID == id {
			c.Stopped = true
			c.cancel()
			return true
		}
	}
	return false
}

// StopAll stops every running request and returns how many.
func (mon *Monitor) StopAll() int {
	mon.mu.Lock()
	defer mon.mu.Unlock()
	for _, c := range mon.running {
		c.Stopped = true
		c.cancel()
	}
	return len(mon.running)
}

type labelKey struct{}

// WithLabel names the request made with ctx for the status page and the
// log: kind ("fix", "generate", "inline") and what it is about.
func WithLabel(ctx context.Context, kind, summary string) context.Context {
	return context.WithValue(ctx, labelKey{}, [2]string{kind, summary})
}

// begin registers a request (its parts: name, text, ...); the returned
// context is cancelled by Stop.
func (mon *Monitor) begin(ctx context.Context, profile, kind, summary string, parts ...string) (context.Context, *Call) {
	var req []Detail
	sent := 0
	for i := 0; i+1 < len(parts); i += 2 {
		if parts[i+1] != "" {
			req = append(req, Detail{parts[i], parts[i+1]})
			sent += len([]rune(parts[i+1]))
		}
	}
	if l, ok := ctx.Value(labelKey{}).([2]string); ok {
		kind = l[0]
		if l[1] != "" {
			summary = l[1]
		}
	}
	usage := &Usage{}
	ctx, cancel := context.WithCancel(context.WithValue(ctx, usageKey{}, usage))
	mon.mu.Lock()
	mon.next++
	c := &Call{ID: mon.next, Profile: profile, Kind: kind, Summary: oneLineCut(summary, 200), Start: time.Now(), Sent: sent, Request: req, usage: usage, cancel: cancel}
	mon.running = append(mon.running, c)
	mon.mu.Unlock()
	return ctx, c
}

// end moves a request to the recent ones. A stopped request reports
// context.Canceled whatever the provider returned.
func (mon *Monitor) end(c *Call, answer string, err error) error {
	c.cancel()
	mon.mu.Lock()
	defer mon.mu.Unlock()
	c.Dur, c.Received, c.Answer, c.Tokens = time.Since(c.Start), len([]rune(answer)), answer, *c.usage
	if mon.totals == nil {
		mon.totals = map[string]*Total{}
	}
	t := mon.totals[c.Profile]
	if t == nil {
		t = &Total{Profile: c.Profile}
		mon.totals[c.Profile] = t
	}
	t.Requests++
	t.In, t.Out, t.CacheRead, t.CacheWrite = t.In+c.Tokens.In, t.Out+c.Tokens.Out, t.CacheRead+c.Tokens.CacheRead, t.CacheWrite+c.Tokens.CacheWrite
	if c.Stopped {
		err = context.Canceled
	}
	if err != nil {
		c.Err = err.Error()
		if c.Stopped {
			c.Err = "stopped"
		} else if errors.Is(err, context.Canceled) {
			c.Err = "cancelled (the text changed)"
		}
	}
	for i, r := range mon.running {
		if r == c {
			mon.running = append(mon.running[:i], mon.running[i+1:]...)
			break
		}
	}
	mon.recent = append([]Call{*c}, mon.recent...)
	if len(mon.recent) > maxRecent {
		mon.recent = mon.recent[:maxRecent]
	}
	return err
}

// log appends to the log file (nothing without one). Called with mon.mu
// not held.
func (mon *Monitor) log(parts ...string) {
	mon.mu.Lock()
	path := mon.logPath
	mon.mu.Unlock()
	if path == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p)
		if !strings.HasSuffix(p, "\n") {
			b.WriteByte('\n')
		}
	}
	_, _ = f.WriteString(b.String())
}

func (mon *Monitor) logRequest(c *Call) {
	parts := []string{fmt.Sprintf("===== %s #%d %s %s: %s =====", c.Start.Format("2006-01-02 15:04:05.000"), c.ID, c.Profile, c.Kind, c.Summary)}
	for _, d := range c.Request {
		name, text := d.Name, d.Value
		if name == "schema" {
			mon.mu.Lock()
			same, prev := text == mon.lastSchema && text != "", mon.lastSchID
			if !same {
				mon.lastSchema, mon.lastSchID = text, c.ID
			}
			mon.mu.Unlock()
			if same {
				parts = append(parts, fmt.Sprintf("--- schema: the same as #%d ---", prev))
				continue
			}
		}
		if text == "" {
			continue
		}
		parts = append(parts, fmt.Sprintf("--- %s (%d chars) ---", name, len([]rune(text))), text)
	}
	mon.log(parts...)
}

func (mon *Monitor) logAnswer(c *Call, answer string, err error) {
	head := fmt.Sprintf("----- #%d answer after %.2f s", c.ID, time.Since(c.Start).Seconds())
	if u := *c.usage; u != (Usage{}) {
		head += ", tokens " + u.String()
	}
	switch {
	case c.Stopped:
		mon.log(head + ": stopped from the status page -----")
	case err != nil:
		mon.log(head+": error -----", err.Error(), "")
	default:
		mon.log(head+fmt.Sprintf(" (%d chars) -----", len([]rune(answer))), answer, "")
	}
}

// Wrap returns p watched by the monitor.
func (mon *Monitor) Wrap(p Provider) Provider {
	if p == nil {
		return nil
	}
	return &watched{p: p, mon: mon}
}

type watched struct {
	p   Provider
	mon *Monitor
}

func (w *watched) Name() string   { return w.p.Name() }
func (w *watched) External() bool { return w.p.External() }

// Details are the wrapped provider's.
func (w *watched) Details() []Detail { return Details(w.p) }

func (w *watched) Complete(ctx context.Context, r Request) (string, error) {
	ctx, c := w.mon.begin(ctx, w.p.Name(), "complete", "…"+lastLine(r.Prefix), "schema", r.Schema, "before the cursor", r.Prefix, "after the cursor", r.Suffix)
	w.mon.logRequest(c)
	out, err := w.p.Complete(ctx, r)
	w.mon.logAnswer(c, out, err)
	return out, w.mon.end(c, out, err)
}

func (w *watched) Ask(ctx context.Context, system, question string) (string, error) {
	instr, schema := system, ""
	if i := strings.Index(system, "\n\nSchema:\n"); i >= 0 { // Fix and Generate append the schema
		instr, schema = system[:i], system[i+len("\n\nSchema:\n"):]
	}
	ctx, c := w.mon.begin(ctx, w.p.Name(), "ask", firstLine(question), "instructions", instr, "schema", schema, "question", question)
	w.mon.logRequest(c)
	out, err := w.p.Ask(ctx, system, question)
	w.mon.logAnswer(c, out, err)
	return out, w.mon.end(c, out, err)
}

func (w *watched) Warm(ctx context.Context) error {
	ctx, c := w.mon.begin(ctx, w.p.Name(), "warm", "loading the model")
	w.mon.logRequest(c)
	err := w.p.Warm(ctx)
	w.mon.logAnswer(c, "", err)
	return w.mon.end(c, "", err)
}

// Detail is one setting of a provider: a name and its value.
type Detail struct{ Name, Value string }

// Details are a provider's model, address and settings (nil if it doesn't say).
func Details(p Provider) []Detail {
	if d, ok := p.(interface{ Details() []Detail }); ok {
		return d.Details()
	}
	return nil
}

func oneLineCut(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// String is "7210 in (6900 cached), 312 out".
func (u Usage) String() string {
	s := fmt.Sprintf("%d in", u.Input())
	switch {
	case u.CacheRead > 0 && u.CacheWrite > 0:
		s += fmt.Sprintf(" (%d read from the cache, %d written to it)", u.CacheRead, u.CacheWrite)
	case u.CacheRead > 0:
		s += fmt.Sprintf(" (%d read from the cache)", u.CacheRead)
	case u.CacheWrite > 0:
		s += fmt.Sprintf(" (%d written to the cache)", u.CacheWrite)
	}
	return s + fmt.Sprintf(", %d out", u.Out)
}
