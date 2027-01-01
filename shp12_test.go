package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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
		wantIn(t, out, id)
		wantIn(t, out, "which colour please?")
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
		f.fact("app_fails", true)
		wantIn(t, f.refused("reopen", id), "no window")
		head := f.header(id)
		wantField(t, head, "status", "done")
		if got := f.worktree(id); got != worktree {
			t.Errorf("worktree rolled back to %s, want %s", got, worktree)
		}
		if exists(worktree) {
			t.Error("new worktree leaked")
		}
	})

	t.Run("concurrent accepts: exactly one wins", func(t *testing.T) {
		f := newFixture(t)
		origin := f.prSpace()
		// Seed origin/main.
		f.gitAt(f.repo, "push", "origin", "main")
		// Put a sleeping check inside the space header (before closing ---).
		spacePath := filepath.Join(f.store, "spaces", "work.md")
		data, _ := os.ReadFile(spacePath)
		text := string(data)
		// Insert checks before the closing ---.
		text = strings.Replace(text, "\n---\n", "\nchecks: [[\"sh\", \"-c\", \"sleep 0.2\"]]\n---\n", 1)
		if err := os.WriteFile(spacePath, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		first, _ := f.readyTask("First")
		second, _ := f.readyTask("Second")
		b1 := f.startBackground("accept", first, "--yes")
		b2 := f.startBackground("accept", second, "--yes")
		r1 := f.waitBackground(b1)
		r2 := f.waitBackground(b2)
		successes, refusals := 0, 0
		for _, r := range []result{r1, r2} {
			if r.code == 0 {
				successes++
			} else if r.code == 1 {
				refusals++
			}
		}
		if successes != 1 || refusals != 1 {
			t.Fatalf("expected 1 success, 1 refusal; got %d/%d", successes, refusals)
		}
		createCount := 0
		for _, call := range f.calls("gh.log") {
			if len(call) > 1 && call[1] == "create" {
				createCount++
			}
		}
		if createCount != 1 {
			t.Errorf("expected 1 PR create, got %d", createCount)
		}
		branches := f.gitAt(origin, "branch", "-a")
		if strings.Count(branches, "task/") != 1 {
			t.Errorf("expected 1 task branch on origin, got:\n%s", branches)
		}
	})

	t.Run("interrupted accept with empty pr URL recovers", func(t *testing.T) {
		f := newFixture(t)
		f.prSpace()
		id, _ := f.readyTask("Search box")
		f.setStatus(id, "merging")
		f.ok("tick")
		wantField(t, f.header(id), "status", "ready")
		wantIn(t, fmt.Sprint(f.header(id)["step"]), "interrupted")
	})

	t.Run("makeWorktree: local base ahead of origin uses local", func(t *testing.T) {
		f := newFixture(t)
		f.prSpace()
		// Push initial main to origin first.
		f.gitAt(f.repo, "push", "origin", "HEAD:main")
		// Add a commit to local main that is not on origin.
		f.gitAt(f.repo, "commit", "--allow-empty", "-m", "local ahead")
		localMain := f.gitAt(f.repo, "rev-parse", "main")
		id := f.addTask("Search box")
		f.ok("start", id)
		worktree := f.worktree(id)
		head := f.gitAt(worktree, "rev-parse", "HEAD")
		if head != localMain {
			t.Errorf("worktree HEAD %s != local main %s", head, localMain)
		}
	})

	t.Run("makeWorktree: local base behind origin uses origin", func(t *testing.T) {
		f := newFixture(t)
		origin := f.prSpace()
		// Push local main to origin first.
		f.gitAt(f.repo, "push", "origin", "HEAD:main")
		// Clone with -b main, add a commit, push back.
		other := filepath.Join(f.root, "other")
		f.gitAt(f.root, "clone", "-b", "main", origin, other)
		f.gitAt(other, "commit", "--allow-empty", "-m", "upstream ahead")
		f.gitAt(other, "push", "origin", "HEAD:main")
		originMain := f.gitAt(origin, "rev-parse", "main")
		id := f.addTask("Search box")
		f.ok("start", id)
		worktree := f.worktree(id)
		head := f.gitAt(worktree, "rev-parse", "HEAD")
		if head != originMain {
			t.Errorf("worktree HEAD %s != origin main %s", head, originMain)
		}
	})

	t.Run("offline remote does not break accept", func(t *testing.T) {
		f := newFixture(t)
		f.prSpace()
		id, _ := f.readyTask("Search box")
		f.ok("accept", id, "--yes")
		// Set gh_view to MERGED as TestSHP12Fixes/tick does.
		f.fact("gh_view.json", map[string]any{"state": "MERGED", "mergeCommit": map[string]any{"oid": "abc1234"}})
		// Switch origin to an absent path after accept.
		f.gitAt(f.repo, "remote", "set-url", "origin", filepath.Join(f.root, "absent.git"))
		f.ok("tick")
		// The task should be done (PR was merged).
		wantField(t, f.header(id), "status", "done")
	})

	t.Run("tick leaves empty-URL merging task alone when operation lock is held", func(t *testing.T) {
		f := newFixture(t)
		f.prSpace()
		id, _ := f.readyTask("Search box")
		f.setStatus(id, "merging")
		// Hold the operation lock via flock.
		lockPath := filepath.Join(f.store, "."+id+".operation.lock")
		lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer lockFile.Close()
		if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		defer syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		// Tick should leave the task alone (lock is busy).
		f.ok("tick")
		wantField(t, f.header(id), "status", "merging")
		// Release the lock.
		syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		// Tick should now recover the task.
		f.ok("tick")
		wantField(t, f.header(id), "status", "ready")
	})

	t.Run("dirty checkout on main stays unchanged after MERGED tick", func(t *testing.T) {
		f := newFixture(t)
		origin := f.prSpace()
		// Push initial main.
		f.gitAt(f.repo, "push", "origin", "HEAD:main")
		id, worktree := f.readyTask("Search box")
		f.ok("accept", id, "--yes")
		// Make the local repo dirty on main.
		if err := os.WriteFile(filepath.Join(f.repo, "dirty.txt"), []byte("dirty"), 0o644); err != nil {
			t.Fatal(err)
		}
		localHeadBefore := f.gitAt(f.repo, "rev-parse", "HEAD")
		// Advance origin/main from a separate clone.
		other := filepath.Join(f.root, "other")
		f.gitAt(f.root, "clone", "-b", "main", origin, other)
		f.gitAt(other, "commit", "--allow-empty", "-m", "upstream ahead")
		f.gitAt(other, "push", "origin", "HEAD:main")
		originMain := f.gitAt(origin, "rev-parse", "main")
		// Mark PR as merged and tick.
		f.fact("gh_view.json", map[string]any{"state": "MERGED", "mergeCommit": map[string]any{"oid": "abc1234"}})
		f.ok("tick")
		wantField(t, f.header(id), "status", "done")
		// Local HEAD and dirty file should be unchanged.
		localHeadAfter := f.gitAt(f.repo, "rev-parse", "HEAD")
		if localHeadAfter != localHeadBefore {
			t.Errorf("local HEAD changed: %s -> %s", localHeadBefore, localHeadAfter)
		}
		if !exists(filepath.Join(f.repo, "dirty.txt")) {
			t.Error("dirty file was removed")
		}
		// The next worktree should start from the new origin/main tip.
		id2 := f.addTask("Another task")
		f.ok("start", id2)
		worktree2 := f.worktree(id2)
		head2 := f.gitAt(worktree2, "rev-parse", "HEAD")
		if head2 != originMain {
			t.Errorf("new worktree HEAD %s != origin main %s", head2, originMain)
		}
		_ = worktree
	})
}
