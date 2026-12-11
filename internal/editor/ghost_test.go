package editor

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestGhost(t *testing.T) {
	e := New()
	e.SetSize(60, 6)
	e.Focused = true
	e.SetText("select *\n  from emp e\n  join \n where 1=1")
	e.SetCursor(2, 7)
	e.SetGhost("dept d\n    on d.deptno = e.deptno")
	view := ansi.Strip(e.View())
	lines := strings.Split(view, "\n")
	if !strings.Contains(lines[2], "  join dept d") || !strings.Contains(lines[3], "    on d.deptno = e.deptno") || !strings.Contains(lines[4], "where 1=1") {
		t.Fatalf("ghost view:\n%s", view)
	}
	if !strings.Contains(e.View(), "3;38;5;242m") { // grey italic ghost style
		t.Fatalf("ghost should be styled:\n%q", e.View())
	}
	if e.Text() != "select *\n  from emp e\n  join \n where 1=1" {
		t.Fatal("the ghost is not part of the text")
	}
	// the cursor moves: the ghost is gone (and can't be accepted elsewhere)
	e.HandleKey("left", "")
	if e.Ghost() != "" || strings.Contains(ansi.Strip(e.View()), "dept d") || e.AcceptGhost() {
		t.Fatal("ghost should hide when the cursor moves")
	}
	e.HandleKey("right", "")
	if !e.AcceptGhost() || e.Text() != "select *\n  from emp e\n  join dept d\n    on d.deptno = e.deptno\n where 1=1" || e.Ghost() != "" {
		t.Fatalf("accept: %q", e.Text())
	}
	e.HandleKey("ctrl+_", "") // one undo step
	if e.Text() != "select *\n  from emp e\n  join \n where 1=1" {
		t.Fatalf("undo: %q", e.Text())
	}
}

func TestReplaceRange(t *testing.T) {
	e := New()
	e.SetText("select 1;\nselect custmer_name\n  from orders;\nselect 3;")
	e.ReplaceRange(1, 0, 2, 14, "select customer_name\n  from orders;")
	if e.Text() != "select 1;\nselect customer_name\n  from orders;\nselect 3;" || e.CursorRow() != 1 || e.CursorCol() != 0 {
		t.Fatalf("replace: %q at %d,%d", e.Text(), e.CursorRow(), e.CursorCol())
	}
	e.HandleKey("ctrl+_", "")
	if e.Text() != "select 1;\nselect custmer_name\n  from orders;\nselect 3;" {
		t.Fatalf("undo: %q", e.Text())
	}
}
