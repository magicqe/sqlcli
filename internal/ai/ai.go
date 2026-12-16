// Package ai provides AI code completion for the SQL editor: a local model
// served by Ollama (on the GPU or the CPU) or Claude, with a description of
// the database schema as context.
package ai

import (
	"context"
	"fmt"
	"strings"

	"sqlcli/internal/config"
)

// Schema is the description of the database sent with a request. Shared
// is the connection's: the same text for every request on it, sent first
// so the provider can cache it (Claude's prompt cache, Ollama's reuse of a
// prompt start). Extra describes the tables this request needs that
// Shared lacks; it goes after the cached part. "" = none.
type Schema struct{ Shared, Extra string }

// Request is a completion request: the text before and after the cursor,
// and the schema.
type Request struct {
	Prefix, Suffix string
	Schema         Schema
}

// Question is a request in words (fixing an error, writing SQL): the
// schema, the instructions for the task and the question itself.
type Question struct {
	Schema       Schema
	Instructions string
	Text         string
}

// Provider completes text at the cursor.
type Provider interface {
	// Complete returns the text to insert at the cursor ("" = nothing).
	Complete(ctx context.Context, r Request) (string, error)
	// Name is the profile ("gpu", "cpu", "claude").
	Name() string
	// External reports whether requests leave the machine (metadata policy).
	External() bool
	// Warm loads the model ahead of the first request (local models).
	Warm(ctx context.Context) error
	// Ask sends a question and returns the answer.
	Ask(ctx context.Context, q Question) (string, error)
}

// New makes the provider of a profile ("gpu", "cpu", "claude"); "off" and
// "" return nil.
func New(cfg config.AI, use string) (Provider, error) {
	switch use {
	case "", "off":
		return nil, nil
	case "gpu":
		return newOllama("gpu", cfg.GPU, false), nil
	case "cpu":
		return newOllama("cpu", cfg.CPU, true), nil
	case "claude":
		return newClaude(cfg.Claude)
	}
	return nil, fmt.Errorf("unknown AI profile %q: use gpu, cpu, claude or off", use)
}

// maxLines is the longest suggestion shown.
const maxLines = 12

// Trim cleans a raw suggestion: code fences and a leading copy of the text
// before the cursor are removed, and it ends where it starts repeating the
// text after the cursor, at a blank line, or after maxLines lines.
func Trim(s, prefix, suffix string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = stripFences(s)
	// a model sometimes starts again from the beginning of the line
	if line := lastLine(prefix); strings.TrimSpace(line) != "" && strings.HasPrefix(s, line) {
		s = s[len(line):]
	}
	if first := strings.TrimSpace(firstLine(suffix)); first != "" {
		if i := strings.Index(s, first); i >= 0 {
			s = s[:i]
		}
	}
	if i := strings.Index(s, "\n\n"); i >= 0 {
		s = s[:i]
	}
	lines := strings.Split(s, "\n")
	if len(lines) > maxLines {
		lines = lines[:maxLines]
	}
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	s = strings.TrimRight(strings.Join(lines, "\n"), "\n")
	if strings.TrimSpace(s) == "" {
		return ""
	}
	return s
}

func stripFences(s string) string {
	t := strings.TrimSpace(s)
	if strings.HasPrefix(t, "```") {
		if i := strings.Index(t, "\n"); i >= 0 {
			t = t[i+1:]
		}
		t = strings.TrimSuffix(strings.TrimRight(t, " \n"), "```")
		return t
	}
	return s
}

func lastLine(s string) string {
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		return s[i+1:]
	}
	return s
}

func firstLine(s string) string {
	s = strings.TrimLeft(s, "\n")
	if i := strings.Index(s, "\n"); i >= 0 {
		return s[:i]
	}
	return s
}
