package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSpaceConfigure(t *testing.T) {
	t.Run("sets, repeats and clears a space's roles without touching other fields", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work", "--checks", `[["make", "check"]]`)
		f.writeConfig("---\nworker: [\"pi\"]\nreviewer: [\"pi\"]\ncoordinator: [\"pi\"]\n---\n")
		path := filepath.Join(f.store, "spaces", "work.md")
		if err := os.WriteFile(path, append(mustRead(t, path), []byte("\nThe brief.\n")...), 0o644); err != nil {
			t.Fatal(err)
		}
		out := f.ok("space", "configure", "work",
			"--worker", `["claude", "--model", "opus"]`,
			"--reviewer", `["codex", "--model", "gpt-6"]`,
			"--coordinator", `["pi", "--model", "fast"]`)
		wantIn(t, out, `work worker: claude --model opus (space)`)
		wantIn(t, out, `work reviewer: codex --model gpt-6 (space)`)
		wantIn(t, out, `work coordinator: pi --model fast (space)`)
		h := f.spaceHeader("work")
		wantField(t, h, "worker", []any{"claude", "--model", "opus"})
		wantField(t, h, "reviewer", []any{"codex", "--model", "gpt-6"})
		wantField(t, h, "coordinator", []any{"pi", "--model", "fast"})
		wantField(t, h, "checks", []any{[]any{"make", "check"}})
		wantField(t, h, "herdr_space", "sp-repo")
		text := string(mustRead(t, path))
		wantIn(t, text, "The brief.\n")
		if strings.Count(text, "worker:") != 1 {
			t.Errorf("worker field repeated:\n%s", text)
		}
		// The global config is untouched.
		cfg := string(mustRead(t, filepath.Join(f.store, "config.md")))
		wantIn(t, cfg, `worker: ["pi"]`)
		// Repeating the same setup is safe and idempotent.
		f.ok("space", "configure", "work", "--worker", `["claude", "--model", "opus"]`)
		if again := string(mustRead(t, path)); again != text {
			t.Errorf("repeated setup changed the file:\n%s", again)
		}
		// Clearing falls back to the global config and keeps the brief.
		out = f.ok("space", "configure", "work", "--clear-worker", "--clear-reviewer", "--clear-coordinator")
		wantIn(t, out, `work worker: pi (config)`)
		wantIn(t, out, `work reviewer: pi (config)`)
		h = f.spaceHeader("work")
		for _, key := range []string{"worker", "reviewer", "coordinator"} {
			if _, ok := h[key]; ok {
				t.Errorf("%s was not cleared", key)
			}
		}
		wantIn(t, string(mustRead(t, path)), "The brief.\n")
	})

	t.Run("read-only call prints effective choices with argument boundaries", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		f.writeConfig("---\nworker: [\"pi\", \"--model\", \"small\"]\n---\n")
		out := f.ok("space", "configure", "work")
		wantIn(t, out, "work worker: pi --model small (config)")
		wantIn(t, out, "work reviewer: pi (config)")
		f.ok("space", "configure", "work", "--worker", `["pi", "--model", "a b"]`)
		out = f.ok("space", "configure", "work")
		wantIn(t, out, `work worker: pi --model 'a b' (space)`)
		if strings.Contains(out, "pi --model a b") {
			t.Errorf("ambiguous argv display: %s", out)
		}
	})

	t.Run("invalid input leaves the space and global config alone", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		f.writeConfig("---\nworker: [\"pi\"]\n---\n")
		path := filepath.Join(f.store, "spaces", "work.md")
		before := string(mustRead(t, path))
		for _, argv := range []string{`[]`, `"claude"`, `["claude", 7]`, `[""]`, `["a\nb"]`, `["a\u0000b"]`, `not json`} {
			f.refused("space", "configure", "work", "--worker", argv)
		}
		if got := f.shp("", "space", "configure", "work", "--worker", `["claude"]`, "--clear-worker"); got.code != 2 {
			t.Errorf("--worker with --clear-worker exited %d: %s", got.code, got.stderr)
		}
		wantIn(t, f.refused("space", "configure", "missing", "--worker", `["claude"]`), "there is no space missing")
		f.refused("space", "configure", "../config", "--worker", `["claude"]`)
		if after := string(mustRead(t, path)); after != before {
			t.Errorf("the space changed:\n%s", after)
		}
		if got := string(mustRead(t, filepath.Join(f.store, "config.md"))); got != "---\nworker: [\"pi\"]\n---\n" {
			t.Errorf("global config changed: %q", got)
		}

		// An invalid global config must fail before the space is written.
		f.writeConfig("---\nworker: [\"pi\"]\nreviewer: []\n---\n")
		got := f.refused("space", "configure", "work", "--worker", `["claude"]`)
		wantIn(t, got, "reviewer is an argv list")
		if after := string(mustRead(t, path)); after != before {
			t.Errorf("the space changed with an invalid config:\n%s", after)
		}
	})

	t.Run("refuses a misaddressed space by folder", func(t *testing.T) {
		f := newFixture(t)
		other := f.makeRepo("other")
		f.makeSpace("work")
		path := filepath.Join(f.store, "spaces", "work.md")
		before := string(mustRead(t, path))
		got := f.refused("space", "configure", "work", "--worker", `["claude"]`, "--expect-folder", other)
		wantIn(t, got, "refusing to configure the wrong space")
		if after := string(mustRead(t, path)); after != before {
			t.Errorf("the space changed:\n%s", after)
		}
		f.ok("space", "configure", "work", "--worker", `["claude"]`, "--expect-folder", f.repo)
		wantField(t, f.spaceHeader("work"), "worker", []any{"claude"})

	})

	t.Run("expect-folder resolves symlinks and rejects empty values", func(t *testing.T) {
		f := newFixture(t)
		work := f.makeRepo("work")
		other := filepath.Join(f.root, "other", "app")
		if err := os.MkdirAll(other, 0o755); err != nil {
			t.Fatal(err)
		}
		f.ok("space", "add", "work", "--folder", work)
		link := filepath.Join(work, "link")
		if err := os.Symlink(other, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		path := filepath.Join(f.store, "spaces", "work.md")
		before := string(mustRead(t, path))
		got := f.refused("space", "configure", "work", "--worker", `["claude"]`, "--expect-folder", link+"/..")
		wantIn(t, got, "refusing to configure the wrong space")
		if after := string(mustRead(t, path)); after != before {
			t.Errorf("the symlink expect-folder changed the space:\n%s", after)
		}
		got = f.refused("space", "configure", "work", "--worker", `["claude"]`, "--expect-folder", "")
		wantIn(t, got, "--expect-folder needs a folder")
	})

	t.Run("expect-folder refuses a stale space whose folder is now a file", func(t *testing.T) {
		f := newFixture(t)
		stale := f.makeRepo("stale")
		f.ok("space", "add", "stale", "--folder", stale)
		if err := os.RemoveAll(stale); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stale, []byte("now a file\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(f.store, "spaces", "stale.md")
		before := string(mustRead(t, path))
		got := f.refused("space", "configure", "stale", "--worker", `["claude"]`, "--expect-folder", stale)
		wantIn(t, got, "is not a folder")
		if after := string(mustRead(t, path)); after != before {
			t.Errorf("the stale space was changed:\n%s", after)
		}
	})

	t.Run("legacy empty coordinator falls back to global and can be configured", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig("---\ncoordinator: [\"pi\", \"--model\", \"global\"]\nworker: [\"pi\"]\nreviewer: [\"pi\"]\n---\n")
		f.makeSpace("work")
		path := filepath.Join(f.store, "spaces", "work.md")
		text := strings.Replace(string(mustRead(t, path)), "herdr_space:", "coordinator: []\nherdr_space:", 1)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		f.ok("space", "start", "work")
		payload := namedPayload(t, f, "tab.new", "Assistant")
		wantField(t, payload, "argv", []any{"pi", "--model", "global"})
		f.ok("space", "configure", "work", "--worker", `["claude", "--model", "opus"]`, "--expect-folder", f.repo)
		wantField(t, f.spaceHeader("work"), "worker", []any{"claude", "--model", "opus"})
		f.ok("space", "configure", "work", "--clear-coordinator", "--expect-folder", f.repo)
		if _, ok := f.spaceHeader("work")["coordinator"]; ok {
			t.Errorf("empty legacy coordinator was not cleared")
		}
	})

	t.Run("stored coordinator keeps legacy string-list values including empty arguments", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		path := filepath.Join(f.store, "spaces", "work.md")
		text := strings.Replace(string(mustRead(t, path)), "herdr_space:", `coordinator: ["wrapper", "", "model"]`+"\nherdr_space:", 1)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		f.ok("space", "configure", "work", "--worker", `["claude", "--model", "opus"]`, "--expect-folder", f.repo)
		h := f.spaceHeader("work")
		wantField(t, h, "coordinator", []any{"wrapper", "", "model"})
		wantField(t, h, "worker", []any{"claude", "--model", "opus"})
		f.ok("space", "configure", "work", "--clear-coordinator", "--expect-folder", f.repo)
		if _, ok := f.spaceHeader("work")["coordinator"]; ok {
			t.Errorf("coordinator was not cleared")
		}
	})

	t.Run("configure can repair a malformed override but refuses unrelated bad fields", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		path := filepath.Join(f.store, "spaces", "work.md")
		text := string(mustRead(t, path))
		write := func(field string) {
			if err := os.WriteFile(path, []byte(strings.Replace(text, "herdr_space:", field+"\nherdr_space:", 1)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		write(`worker: []`)
		if got := f.refused("space", "configure", "work"); !strings.Contains(got, "worker is an argv list") {
			t.Errorf("read-only validation became lenient: %q", got)
		}
		f.ok("space", "configure", "work", "--clear-worker", "--expect-folder", f.repo)
		if _, ok := f.spaceHeader("work")["worker"]; ok {
			t.Errorf("malformed worker was not cleared")
		}
		write(`worker: []
checks: "not a list"`)
		before := string(mustRead(t, path))
		got := f.refused("space", "configure", "work", "--worker", `["claude"]`)
		wantIn(t, got, "checks is argv lists")
		if after := string(mustRead(t, path)); after != before {
			t.Errorf("configure wrote despite an unrelated malformed field:\n%s", after)
		}
	})

	t.Run("malformed stored overrides fail before launch, resume or review", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig("---\nworker: [\"pi\"]\nreviewer: [\"pi\"]\ncoordinator: [\"pi\"]\n---\n")
		f.makeSpace("work")
		path := filepath.Join(f.store, "spaces", "work.md")
		text := string(mustRead(t, path))
		write := func(field string) {
			if err := os.WriteFile(path, []byte(strings.Replace(text, "herdr_space:", field+"\nherdr_space:", 1)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		starting := f.addTask("bad start")
		write(`worker: [""]`)
		launches := len(f.appCalls("space.new"))
		got := f.refused("start", starting)
		wantIn(t, got, "worker is an argv list")
		if calls := f.appCalls("space.new"); len(calls) != launches {
			t.Errorf("malformed worker launched: %v", calls[launches:])
		}

		// Start another task while the space is valid so it has a worktree.
		write(`worker: ["pi"]`)
		id := f.addTask("bad review")
		f.ok("start", id)
		worktree := f.worktree(id)
		f.commit(worktree, "feature.txt", "x\n")
		tabsBefore := len(f.appCalls("tab.new"))
		write(`reviewer: ["pi", "bad\narg"]`)
		got = f.refused("review", id)
		wantIn(t, got, "reviewer is an argv list")
		if calls := f.appCalls("tab.new"); len(calls) != tabsBefore {
			t.Errorf("malformed reviewer launched: %v", calls[tabsBefore:])
		}

		write(`worker: [""]`)
		f.transcript(worktree, "s-bad", "You are the worker for task "+id+" in space work.", time.Hour)
		f.fact("ls.json", map[string]any{"terminals": []any{
			shell("t6", map[string]any{"herdr.role": "worker", "herdr.task": id}),
		}})
		res := f.shp("", "resume")
		if res.code == 0 {
			t.Fatalf("resume accepted a malformed worker override: %s", res.stdout)
		}
		wantIn(t, res.stdout, id+": could not: its space work will not read")
		if len(f.sent("t6")) != 0 {
			t.Errorf("resume typed into a malformed space's worker: %q", f.sent("t6"))
		}
	})
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// namedPayload is the last herdr-app call's payload for a command, optionally
// narrowed to a decoded name field (Assistant or Review).
func namedPayload(t *testing.T, f *fixture, command, name string) map[string]any {
	t.Helper()
	var found map[string]any
	for _, payload := range f.appCalls(command) {
		if name == "" || payload["name"] == name {
			found = payload
		}
	}
	if found == nil {
		t.Fatalf("no %s payload named %q", command, name)
	}
	return found
}

func TestRolePrecedence(t *testing.T) {
	t.Run("worker launch uses the task agent, then the space, then the global config", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		f.writeConfig("---\nworker: [\"pi\", \"--model\", \"global\"]\nreviewer: [\"pi\"]\ncoordinator: [\"pi\"]\n---\n")
		f.ok("space", "configure", "work", "--worker", `["claude", "--model", "opus"]`)
		id := f.addTask("uses the space worker")
		f.ok("start", id)
		payload := namedPayload(t, f, "space.new", "")
		wantField(t, payload, "argv", []any{"claude", "--model", "opus"})

		second := f.addTask("uses the task agent", "--agent", `["codex", "--model", "gpt-6"]`)
		f.ok("start", second)
		payload = namedPayload(t, f, "space.new", "")
		wantField(t, payload, "argv", []any{"codex", "--model", "gpt-6"})
	})

	t.Run("review launch uses the space reviewer over the global config", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig("---\nworker: [\"claude\"]\nreviewer: [\"pi\"]\ncoordinator: [\"pi\"]\n---\n")
		f.makeSpace("work")
		f.ok("space", "configure", "work", "--reviewer", `["codex", "--model", "gpt-6"]`)
		f.report(0, 0, 0)
		id := f.addTask("review me")
		f.ok("start", id)
		worktree := f.worktree(id)
		f.commit(worktree, "feature.txt", "x\n")
		f.ok("review", id)
		payload := namedPayload(t, f, "tab.new", "Review")
		wantField(t, payload, "argv", []any{"codex", "--model", "gpt-6"})
	})

	t.Run("coordinator launch uses the space coordinator over the global config", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig("---\ncoordinator: [\"pi\"]\nworker: [\"pi\"]\nreviewer: [\"pi\"]\n---\n")
		f.makeSpace("work")
		f.ok("space", "configure", "work", "--coordinator", `["claude", "--model", "opus"]`)
		f.ok("space", "start", "work")
		payload := namedPayload(t, f, "tab.new", "Assistant")
		wantField(t, payload, "argv", []any{"claude", "--model", "opus"})
	})

	t.Run("queued launches keep distinct space overrides and fall back to config", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig("---\nworker: [\"pi\", \"--model\", \"global\"]\nreviewer: [\"pi\"]\ncoordinator: [\"pi\"]\nmax_running: 10\n---\n")
		repos := map[string]string{}
		for _, name := range []string{"one", "two", "three"} {
			repos[name] = f.makeRepo(name)
			f.ok("space", "add", name, "--folder", repos[name])
		}
		f.ok("space", "configure", "one", "--worker", `["claude", "--model", "one"]`)
		f.ok("space", "configure", "two", "--worker", `["codex", "--model", "two"]`)
		one := strings.TrimSpace(f.ok("add", "one task", "--space", "one", "--status", "queued"))
		two := strings.TrimSpace(f.ok("add", "two task", "--space", "two", "--status", "queued"))
		f.ok("tick")
		wantLaunch(t, f, one, []any{"claude", "--model", "one"})
		wantLaunch(t, f, two, []any{"codex", "--model", "two"})

		// Clearing one space's override leaves the other alone and uses config.
		f.ok("space", "configure", "two", "--clear-worker")
		three := strings.TrimSpace(f.ok("add", "three task", "--space", "three", "--status", "queued"))
		twoAgain := strings.TrimSpace(f.ok("add", "two again", "--space", "two", "--status", "queued"))
		oneAgain := strings.TrimSpace(f.ok("add", "one again", "--space", "one", "--status", "queued"))
		f.ok("tick")
		wantLaunch(t, f, three, []any{"pi", "--model", "global"})
		wantLaunch(t, f, twoAgain, []any{"pi", "--model", "global"})
		wantLaunch(t, f, oneAgain, []any{"claude", "--model", "one"})
	})

	t.Run("resume prefers a task's agent over the space worker", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig("---\nworker: [\"claude\", \"--model\", \"global\", \"--permission-mode\", \"auto\"]\n---\n")
		f.makeSpace("work")
		f.ok("space", "configure", "work", "--worker", `["claude", "--model", "space", "--permission-mode", "auto"]`)
		id := f.addTask("resume task agent", "--agent", `["claude", "--model", "task", "--permission-mode", "auto"]`)
		f.setStatus(id, "working")
		worktree := f.worktree(id)
		if err := os.MkdirAll(worktree, 0o755); err != nil {
			t.Fatal(err)
		}
		f.transcript(worktree, "s-task", "You are the worker for task "+id+" in space work.", time.Hour)
		f.fact("ls.json", map[string]any{"terminals": []any{
			shell("t8", map[string]any{"herdr.role": "worker", "herdr.task": id}),
		}})
		f.ok("resume")
		got := f.sent("t8")
		if len(got) != 2 || got[0] != "claude --model task --permission-mode auto --resume s-task" {
			t.Fatalf("typed into the worker: %q", got)
		}
	})

	t.Run("resume uses the space worker and refuses an unreadable space instead of the global one", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig("---\nworker: [\"claude\", \"--model\", \"global\", \"--permission-mode\", \"auto\"]\n---\n")
		f.makeSpace("work")
		f.ok("space", "configure", "work", "--worker", `["claude", "--model", "space", "--permission-mode", "auto"]`)
		id := f.addTask("resume me")
		f.setStatus(id, "working")
		worktree := f.worktree(id)
		if err := os.MkdirAll(worktree, 0o755); err != nil {
			t.Fatal(err)
		}
		f.transcript(worktree, "s-worker", "You are the worker for task "+id+" in space work.", time.Hour)
		f.fact("ls.json", map[string]any{"terminals": []any{
			shell("t6", map[string]any{"herdr.role": "worker", "herdr.task": id}),
		}})
		f.ok("resume")
		got := f.sent("t6")
		if len(got) != 2 || got[0] != "claude --model space --permission-mode auto --resume s-worker" {
			t.Fatalf("typed into the worker: %q", got)
		}

		// A space whose worker setting is malformed must not fall back to the global worker.
		spaceFile := filepath.Join(f.store, "spaces", "work.md")
		text := strings.Replace(string(mustRead(t, spaceFile)),
			`worker: ["claude", "--model", "space", "--permission-mode", "auto"]`, `worker: "claude"`, 1)
		if err := os.WriteFile(spaceFile, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		res := f.shp("", "resume")
		if res.code == 0 {
			t.Fatalf("resume accepted an unreadable space: %s", res.stdout)
		}
		wantIn(t, res.stdout, id+": could not: its space work will not read")
		if len(f.sent("t6")) != 2 {
			t.Errorf("the global worker was typed into an unreadable space's task: %q", f.sent("t6"))
		}
	})
}

// wantLaunch checks the argv of the space.new launch for task id.
func wantLaunch(t *testing.T, f *fixture, id string, argv []any) {
	t.Helper()
	for _, payload := range f.appCalls("space.new") {
		name, _ := payload["name"].(string)
		if strings.HasPrefix(name, id+" ") {
			wantField(t, payload, "argv", argv)
			return
		}
	}
	t.Fatalf("no launch for %s", id)
}

func TestSpaceConfigureHelp(t *testing.T) {
	f := newFixture(t)
	out := f.ok("space", "configure", "--help")
	wantIn(t, out, "usage: shp space configure")
	wantIn(t, f.ok("space", "--help"), "configure")
	got := f.shp("", "space")
	if got.code != 2 || !strings.Contains(got.stderr, "configure") {
		t.Errorf("missing space command diagnostic: %d %q", got.code, got.stderr)
	}
}
