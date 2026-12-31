package main

import (
	"encoding/json"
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

	t.Run("read-only call prints effective choices", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		f.writeConfig("---\nworker: [\"pi\", \"--model\", \"small\"]\n---\n")
		out := f.ok("space", "configure", "work")
		wantIn(t, out, "work worker: pi --model small (config)")
		wantIn(t, out, "work reviewer: pi (config)")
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
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// launchArgv is the argv of the last space.new launch (a worker) or tab.new
// (a reviewer or Assistant).
func (f *fixture) launchArgv(t *testing.T, command string) []any {
	t.Helper()
	var argv []any
	for _, call := range f.calls("app.log") {
		if len(call) != 3 || call[1] != command {
			continue
		}
		var payload map[string]any
		if err := jsonUnmarshal(call[2], &payload); err != nil {
			continue
		}
		if command == "space.new" && payload["argv"] != nil {
			argv, _ = payload["argv"].([]any)
		}
		if command == "tab.new" && strings.Contains(call[2], `"name":"Review"`) {
			argv, _ = payload["argv"].([]any)
		}
	}
	return argv
}

func jsonUnmarshal(text string, value any) error {
	return json.Unmarshal([]byte(text), value)
}

func TestRolePrecedence(t *testing.T) {
	t.Run("worker launch uses the task agent, then the space, then the global config", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		f.writeConfig("---\nworker: [\"pi\", \"--model\", \"global\"]\nreviewer: [\"pi\"]\ncoordinator: [\"pi\"]\n---\n")
		f.ok("space", "configure", "work", "--worker", `["claude", "--model", "opus"]`)
		id := f.addTask("uses the space worker")
		f.ok("start", id)
		got := f.launchArgv(t, "space.new")
		wantField(t, map[string]any{"argv": got}, "argv", []any{"claude", "--model", "opus"})

		second := f.addTask("uses the task agent", "--agent", `["codex", "--model", "gpt-6"]`)
		f.ok("start", second)
		got = f.launchArgv(t, "space.new")
		wantField(t, map[string]any{"argv": got}, "argv", []any{"codex", "--model", "gpt-6"})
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
		got := f.launchArgv(t, "tab.new")
		wantField(t, map[string]any{"argv": got}, "argv", []any{"codex", "--model", "gpt-6"})
	})

	t.Run("coordinator launch uses the space coordinator over the global config", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig("---\ncoordinator: [\"pi\"]\nworker: [\"pi\"]\nreviewer: [\"pi\"]\n---\n")
		f.makeSpace("work")
		f.ok("space", "configure", "work", "--coordinator", `["claude", "--model", "opus"]`)
		f.ok("space", "start", "work")
		var argv []any
		for _, call := range f.calls("app.log") {
			if len(call) == 3 && call[1] == "tab.new" && strings.Contains(call[2], `"name":"Assistant"`) {
				var payload map[string]any
				if err := jsonUnmarshal(call[2], &payload); err == nil {
					argv, _ = payload["argv"].([]any)
				}
			}
		}
		wantField(t, map[string]any{"argv": argv}, "argv", []any{"claude", "--model", "opus"})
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

func TestSpaceConfigureHelp(t *testing.T) {
	f := newFixture(t)
	out := f.ok("space", "configure", "--help")
	wantIn(t, out, "usage: shp space configure")
	wantIn(t, f.ok("space", "--help"), "configure")
}
