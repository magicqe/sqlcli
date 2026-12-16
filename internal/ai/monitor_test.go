package ai

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// slowAI waits for its context on Ask; Complete answers at once.
type slowAI struct{ started chan struct{} }

func (s *slowAI) Complete(context.Context, Request) (string, error) { return "from dual", nil }
func (s *slowAI) Name() string                                      { return "gpu" }
func (s *slowAI) External() bool                                    { return false }
func (s *slowAI) Warm(context.Context) error                        { return nil }
func (s *slowAI) Ask(ctx context.Context, _ Question) (string, error) {
	close(s.started)
	<-ctx.Done()
	return "", ctx.Err()
}

func TestMonitor(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "sub", "ai.log")
	mon := NewMonitor()
	mon.SetLog(logPath)
	slow := &slowAI{started: make(chan struct{})}
	p := mon.Wrap(slow)

	for range 2 { // the same schema is written to the log once
		if out, err := p.Complete(WithLabel(context.Background(), "inline", ""), Request{Prefix: "select 1 ", Schema: Schema{Shared: "TABLE EMP (ID NUMBER)"}}); out != "from dual" || err != nil {
			t.Fatalf("complete: %q %v", out, err)
		}
	}
	done := make(chan error)
	go func() {
		_, err := p.Ask(WithLabel(context.Background(), "generate", "top 10 interfaces"), Question{Instructions: "You write SQL.", Text: "Request: top 10 interfaces"})
		done <- err
	}()
	<-slow.started
	run := mon.Running()
	if len(run) != 1 || run[0].Kind != "generate" || run[0].Summary != "top 10 interfaces" {
		t.Fatalf("running: %+v", run)
	}
	if !mon.Stop(run[0].ID) || mon.Stop(999) {
		t.Fatal("stop")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("stopped request: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop didn't end the request")
	}
	rec := mon.Recent()
	if len(mon.Running()) != 0 || len(rec) != 3 || !rec[0].Stopped || rec[0].Err != "stopped" || rec[1].Received != 9 || rec[1].Kind != "inline" {
		t.Fatalf("recent: %+v", rec)
	}

	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(b)
	for _, want := range []string{"#1 gpu inline: …select 1", "--- schema (21 chars) ---\nTABLE EMP (ID NUMBER)", "--- before the cursor (9 chars) ---\nselect 1 ",
		"----- #1 answer after", "(9 chars) -----\nfrom dual", "--- schema: the same as #1 ---", "#3 gpu generate: top 10 interfaces",
		"--- instructions (14 chars) ---\nYou write SQL.", "--- question (26 chars) ---\nRequest: top 10 interfaces", ": stopped from the status page -----"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
	if fi, _ := os.Stat(logPath); fi.Mode().Perm() != 0o600 {
		t.Errorf("log mode %v", fi.Mode().Perm())
	}
}
