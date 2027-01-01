package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const claudeConfig = `---
coordinator: ["claude", "--model", "opus", "--permission-mode", "auto"]
worker: ["claude", "--model", "opus", "--permission-mode", "auto"]
---
`

// transcript writes a Claude session for a folder whose first prompt is
// prompt, aged so later ones are newer.
func (f *fixture) transcript(folder, session, prompt string, age time.Duration) {
	f.t.Helper()
	real, err := filepath.EvalSymlinks(folder)
	if err != nil {
		real = folder
	}
	dir := filepath.Join(f.home, ".claude", "projects", nonAlnum.ReplaceAllString(real, "-"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	first, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": prompt}})
	text := `{"type":"mode","mode":"normal","sessionId":"` + session + `"}` + "\n" + string(first) + "\n"
	path := filepath.Join(dir, session+".jsonl")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(path, when, when); err != nil {
		f.t.Fatal(err)
	}
}

// shell is a kept terminal with labels and nothing but its shell running.
func shell(address string, labels map[string]any) map[string]any {
	return map[string]any{
		"address": address, "state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 1, "name": "bash"},
		"labels":     labels,
	}
}

// sent is what was typed into a terminal with hc send, in order.
func (f *fixture) sent(terminal string) []string {
	var texts []string
	for _, call := range f.calls("hc.log") {
		if len(call) == 4 && call[0] == "send" && call[2] == terminal {
			texts = append(texts, call[3])
		}
	}
	return texts
}

func TestResumeMatchesWorkflowLaunch(t *testing.T) {
	f := newFixture(t)
	f.writeConfig(claudeConfig)
	f.makeSpace("work")
	path := filepath.Join(f.store, "workflows", "one.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\nsteps: [\"worker\"]\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	id := f.addTask("Restarted workflow", "--workflow", "one")
	f.ok("start", id)
	launch := f.header(id)["launch_id"].(string)
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t9", map[string]any{"herdr.stage": "worker", "herdr.task": id, "herdr.launch": launch}),
	}})
	opening := "You are the worker for task " + id + " in space work. Launch: "
	worktree := f.worktree(id)
	f.transcript(worktree, "s-old", opening+"old.\n", time.Minute)
	failed := f.shp("", "resume")
	if failed.code != 1 || !strings.Contains(failed.stdout, "no Claude session") || len(f.sent("t9")) != 0 {
		t.Fatalf("resume without a matching launch: %+v, sends %v", failed, f.sent("t9"))
	}
	f.transcript(worktree, "s-current", opening+launch+".\n", time.Hour)
	wantIn(t, f.ok("resume"), "resumed session s-current in t9")
}

func TestResume(t *testing.T) {
	t.Run("brings back a bare Assistant and worker on their sessions", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig(claudeConfig)
		f.makeSpace("work")
		id := f.addTask("fix it")
		f.setStatus(id, "working")
		worktree := f.worktree(id)
		if err := os.MkdirAll(worktree, 0o755); err != nil {
			t.Fatal(err)
		}
		f.transcript(f.repo, "s-old", "You are the Assistant for the space work, working in it.", 2*time.Hour)
		f.transcript(f.repo, "s-assistant", "You are the Assistant for one space in Herdr.", time.Hour)
		f.transcript(f.repo, "s-person", "what does this repo do?", time.Minute) // newest, but not the Assistant's
		f.transcript(worktree, "s-worker", "You are the worker for task "+id+" in space work.", time.Hour)
		f.fact("ls.json", map[string]any{"terminals": []any{
			shell("t5", map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo"}),
			shell("t6", map[string]any{"herdr.role": "worker", "herdr.task": id}),
		}})

		out := f.ok("resume")
		wantIn(t, out, "space work's Assistant: resumed session s-assistant in t5")
		wantIn(t, out, id+": resumed session s-worker in t6")
		if !hasCall(f.calls("hc.log"), "keys", "t5", "ctrl+e", "ctrl+u") {
			t.Errorf("the prompt line was not cleared first: %v", f.calls("hc.log"))
		}
		got := f.sent("t5")
		if len(got) != 2 || got[0] != "claude --model opus --permission-mode auto --resume s-assistant" {
			t.Fatalf("typed into the Assistant: %q", got)
		}
		wantIn(t, got[1], "The machine restarted")
		wantIn(t, got[1], "shp list --space work")
		got = f.sent("t6")
		if len(got) != 2 || got[0] != "claude --model opus --permission-mode auto --resume s-worker" {
			t.Fatalf("typed into the worker: %q", got)
		}
		wantIn(t, got[1], "re-run what was in flight")
	})

	t.Run("leaves running agents alone and starts no duplicate", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig(claudeConfig)
		f.makeSpace("work")
		f.transcript(f.repo, "s-assistant", "You are the Assistant for the space work.", time.Hour)
		running := shell("t5", map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo"})
		running["foreground"] = map[string]any{"pid": 2, "name": "claude", "argv": []any{"claude", "--model", "opus"}}
		f.fact("ls.json", map[string]any{"terminals": []any{
			running,
			shell("t7", map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo"}),
		}})

		out := f.ok("resume")
		wantIn(t, out, "space work's Assistant: skipped, claude runs in t5")
		wantIn(t, out, "space work's Assistant: skipped t7, its session already runs in t5")
		if sent := f.sent("t5"); len(sent) > 0 {
			t.Errorf("typed into a running Assistant: %q", sent)
		}
		if sent := f.sent("t7"); len(sent) > 0 {
			t.Errorf("resumed a second tab on one session: %q", sent)
		}
	})

	t.Run("a waiting task stays paused and a done one is left", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig(claudeConfig)
		f.makeSpace("work")
		var terminals []any
		var ids []string
		for i, status := range []string{"needs", "working", "done"} {
			id := f.addTask("task " + status)
			f.setStatus(id, status)
			ids = append(ids, id)
			worktree := f.worktree(id)
			f.transcript(worktree, "s-"+status, "You are the worker for task "+id+" in space work.", time.Hour)
			terminals = append(terminals, shell(fmt.Sprintf("t%d", i+1), map[string]any{"herdr.role": "worker", "herdr.task": id}))
		}
		f.ok("status", ids[1], "--step", "PAUSED: waiting for the owner to close it")
		f.fact("ls.json", map[string]any{"terminals": terminals})

		out := f.ok("resume")
		wantIn(t, out, ids[0]+": resumed session s-needs in t1")
		wantIn(t, out, ids[1]+": resumed session s-working in t2")
		for _, terminal := range []string{"t1", "t2"} {
			if sent := f.sent(terminal); len(sent) != 2 || !strings.Contains(sent[1], "stay paused and do nothing") {
				t.Errorf("%s was not told to stay paused: %q", terminal, sent)
			}
		}
		if strings.Contains(out, ids[2]) || len(f.sent("t3")) > 0 {
			t.Errorf("a done task was resumed: %s", out)
		}
	})

	t.Run("names what it could not resume", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig(`---
coordinator: ["claude", "--permission-mode", "auto"]
worker: ["claude", "--model", "opus"]
---
`)
		f.makeSpace("work")
		f.transcript(f.repo, "s-assistant", "You are the Assistant for the space work.", time.Hour)
		lost := f.addTask("no terminal")
		f.setStatus(lost, "working")
		unknown := f.addTask("no session")
		f.setStatus(unknown, "ready")
		f.fact("ls.json", map[string]any{"terminals": []any{
			shell("t5", map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo"}),
			shell("t6", map[string]any{"herdr.role": "worker", "herdr.task": unknown}),
		}})

		got := f.shp("", "resume")
		if got.code != 1 {
			t.Fatalf("resume exited %d, not 1: %s", got.code, got.stderr)
		}
		wantIn(t, got.stdout, "space work's Assistant: could not: its agent has no --model")
		wantIn(t, got.stdout, lost+": could not: it is working but has no live worker terminal")
		wantIn(t, got.stdout, unknown+": could not: no Claude session in")
		if sent := append(f.sent("t5"), f.sent("t6")...); len(sent) > 0 {
			t.Errorf("typed into a tab it could not resume: %q", sent)
		}
	})
	t.Run("says when a resumed agent was not told of the restart", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig(claudeConfig)
		f.makeSpace("work")
		f.transcript(f.repo, "s-assistant", "You are the Assistant for the space work.", time.Hour)
		f.fact("ls.json", map[string]any{"terminals": []any{
			shell("t5", map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo"}),
			shell("t7", map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo"}),
		}})
		f.fact("message_fails", true)

		got := f.shp("", "resume")
		if got.code != 1 {
			t.Fatalf("resume exited %d, not 1: %s", got.code, got.stderr)
		}
		wantIn(t, got.stdout, "space work's Assistant: could not: it is back on s-assistant, but was not told of the restart")
		wantIn(t, got.stdout, "space work's Assistant: skipped t7, its session already runs in t5")
		if sent := f.sent("t7"); len(sent) > 0 {
			t.Errorf("resumed a second tab on one session: %q", sent)
		}
	})
}

func TestResumeDoesNotPrintArgvSecrets(t *testing.T) {
	f := newFixture(t)
	f.writeConfig("---\nworker: [\"env\", \"TOKEN=placeholder\", \"claude\", \"--model\", \"example\"]\n---\n")
	f.makeSpace("work")
	id := f.addTask("Secret argv")
	f.setStatus(id, "working")
	worktree := f.worktree(id)
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	f.transcript(worktree, "s-worker", "You are the worker for task "+id+" in space work.", time.Hour)
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t6", map[string]any{"herdr.role": "worker", "herdr.task": id}),
	}})
	got := f.shp("", "resume")
	if got.code != 1 || !strings.Contains(got.stdout, "its agent") {
		t.Fatalf("resume: %+v", got)
	}
	if strings.Contains(got.stdout, "placeholder") || strings.Contains(got.stdout, "TOKEN") {
		t.Errorf("resume printed the agent's arguments: %s", got.stdout)
	}
}
