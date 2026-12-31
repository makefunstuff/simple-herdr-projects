package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSHP12Validation(t *testing.T) {
	t.Run("space add refuses a duplicate folder", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		wantIn(t, f.refused("space", "add", "again", "--folder", f.repo), "already has space work")
	})

	t.Run("say refuses an empty message", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id := f.addTask("Add a search box")
		f.ok("start", id)
		wantIn(t, f.refused("say", id, "  "), "needs text")
	})

	t.Run("list renders a multi-line ask on one line", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id := f.addTask("Add a search box")
		f.ok("start", id)
		f.worker(id)
		f.ok("ask", id, "which\ncolour\tplease?")
		out := f.ok("list")
		for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
			if strings.Contains(line, id) && strings.Count(line, "\n") == 0 {
				wantIn(t, line, "which colour please?")
			}
		}
		if strings.Count(out, "\n") != 1 {
			t.Errorf("list not one line per task: %q", out)
		}
	})

	t.Run("reopenDone rolls back when start fails", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, worktree := f.working("Search box")
		f.ok("done", id)
		if err := os.RemoveAll(worktree); err != nil {
			t.Fatal(err)
		}
		// Make the relaunch fail: the worker argv is replaced with a bad one.
		path := filepath.Join(f.store, "spaces", "work.md")
		data, _ := os.ReadFile(path)
		_ = data
		f.fact("app_fails", true)
		wantIn(t, f.refused("reopen", id), "")
		head := f.header(id)
		wantField(t, head, "status", "done")
		if got := f.worktree(id); got != worktree {
			t.Errorf("worktree rolled back to %s, want %s", got, worktree)
		}
		if exists(worktree) {
			t.Error("new worktree leaked")
		}
	})
}
