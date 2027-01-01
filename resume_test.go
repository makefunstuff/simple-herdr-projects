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

// piTranscript writes a pi session for a folder whose first user message is
// prompt, aged so later ones are newer.
func (f *fixture) piTranscript(folder, session, prompt string, age time.Duration) {
	f.t.Helper()
	real, err := filepath.EvalSymlinks(folder)
	if err != nil {
		real = folder
	}
	abs, err := filepath.Abs(real)
	if err != nil {
		abs = real
	}
	sanitized := strings.ReplaceAll(strings.TrimPrefix(abs, "/"), "/", "-")
	dir := filepath.Join(f.home, ".pi", "agent", "sessions", "--"+sanitized+"--")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	head, _ := json.Marshal(map[string]any{"type": "session", "version": 3, "id": session, "cwd": abs})
	msg, _ := json.Marshal(map[string]any{"type": "message", "message": map[string]any{"role": "user", "content": prompt}})
	text := string(head) + "\n" + string(msg) + "\n"
	path := filepath.Join(dir, session+".jsonl")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(path, when, when); err != nil {
		f.t.Fatal(err)
	}
}

// agyTranscript writes an agy conversation transcript whose first user
// request contains prompt, aged so later ones are newer.
func (f *fixture) agyTranscript(id, prompt string, age time.Duration) {
	f.t.Helper()
	dir := filepath.Join(f.home, ".gemini", "antigravity-cli", "brain", id, ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	entry, _ := json.Marshal(map[string]any{
		"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT",
		"content": "<USER_REQUEST>\n" + prompt + "\n</USER_REQUEST>",
	})
	path := filepath.Join(dir, "transcript_full.jsonl")
	if err := os.WriteFile(path, append(entry, '\n'), 0o644); err != nil {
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

const piConfig = `---
coordinator: ["pi", "--model", "muse-glimmer-1.5"]
worker: ["pi", "--provider", "basalt", "--model", "muse-glimmer-1.5"]
---
`

const agyConfig = `---
coordinator: ["agy", "--model", "gemini-4-neon-high", "--mode", "auto", "--prompt-interactive"]
worker: ["agy", "--model", "gemini-4-neon-high", "--mode", "auto"]
---
`

func TestResumePi(t *testing.T) {
	t.Run("brings back a bare pi Assistant and worker on their sessions", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig(piConfig)
		f.makeSpace("work")
		id := f.addTask("fix it with pi")
		f.setStatus(id, "working")
		worktree := f.worktree(id)
		if err := os.MkdirAll(worktree, 0o755); err != nil {
			t.Fatal(err)
		}
		f.piTranscript(f.repo, "p-assistant", "You are the Assistant for the space work, working in it.", 2*time.Hour)
		f.piTranscript(f.repo, "p-other", "what does this repo do?", time.Minute)
		f.piTranscript(worktree, "p-worker", "You are the worker for task "+id+" in space work.", time.Hour)
		f.fact("ls.json", map[string]any{"terminals": []any{
			shell("t5", map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo"}),
			shell("t6", map[string]any{"herdr.role": "worker", "herdr.task": id}),
		}})

		out := f.ok("resume")
		wantIn(t, out, "space work's Assistant: resumed session")
		wantIn(t, out, "p-assistant.jsonl")
		wantIn(t, out, id+": resumed session")
		wantIn(t, out, "p-worker.jsonl")
		got := f.sent("t5")
		if len(got) != 2 || !strings.HasPrefix(got[0], "pi --model muse-glimmer-1.5 --session ") ||
			!strings.HasSuffix(got[0], "p-assistant.jsonl") {
			t.Fatalf("typed into the Assistant: %q", got)
		}
		wantIn(t, got[1], "The machine restarted")
		got = f.sent("t6")
		if len(got) != 2 || !strings.HasPrefix(got[0], "pi --provider basalt --model muse-glimmer-1.5 --session ") ||
			!strings.HasSuffix(got[0], "p-worker.jsonl") {
			t.Fatalf("typed into the worker: %q", got)
		}
		wantIn(t, got[1], "re-run what was in flight")
	})

	t.Run("leaves running pi agents alone", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig(piConfig)
		f.makeSpace("work")
		f.piTranscript(f.repo, "p-assistant", "You are the Assistant for the space work.", time.Hour)
		running := shell("t5", map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo"})
		running["foreground"] = map[string]any{"pid": 2, "name": "pi", "argv": []any{"pi", "--model", "muse-glimmer-1.5"}}
		running["status"] = map[string]any{"app": "pi"}
		f.fact("ls.json", map[string]any{"terminals": []any{
			running,
			shell("t7", map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo"}),
		}})

		out := f.ok("resume")
		wantIn(t, out, "space work's Assistant: skipped, pi runs in t5")
		wantIn(t, out, "space work's Assistant: skipped t7, its session already runs in t5")
		if sent := f.sent("t5"); len(sent) > 0 {
			t.Errorf("typed into a running pi Assistant: %q", sent)
		}
		if sent := f.sent("t7"); len(sent) > 0 {
			t.Errorf("resumed a second tab on one session: %q", sent)
		}
	})
}

func TestResumeAgy(t *testing.T) {
	t.Run("brings back a bare agy Assistant on its conversation", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig(agyConfig)
		f.makeSpace("work")
		f.agyTranscript("conv-assistant", "You are the Assistant for the space work, working in it.", 2*time.Hour)
		f.agyTranscript("conv-other", "what does this repo do?", time.Minute)
		f.fact("ls.json", map[string]any{"terminals": []any{
			shell("t5", map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo"}),
		}})

		out := f.ok("resume")
		wantIn(t, out, "space work's Assistant: resumed session conv-assistant in t5")
		got := f.sent("t5")
		// --prompt-interactive is stripped; --conversation takes the id.
		if len(got) != 2 || got[0] != "agy --model gemini-4-neon-high --mode auto --conversation conv-assistant" {
			t.Fatalf("typed into the Assistant: %q", got)
		}
		wantIn(t, got[1], "The machine restarted")
	})

	t.Run("brings back a bare agy worker on its conversation", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig(agyConfig)
		f.makeSpace("work")
		id := f.addTask("fix it with agy")
		f.setStatus(id, "working")
		worktree := f.worktree(id)
		if err := os.MkdirAll(worktree, 0o755); err != nil {
			t.Fatal(err)
		}
		f.agyTranscript("conv-worker", "You are the worker for task "+id+" in space work.", time.Hour)
		f.fact("ls.json", map[string]any{"terminals": []any{
			shell("t6", map[string]any{"herdr.role": "worker", "herdr.task": id}),
		}})

		out := f.ok("resume")
		wantIn(t, out, id+": resumed session conv-worker in t6")
		got := f.sent("t6")
		if len(got) != 2 || got[0] != "agy --model gemini-4-neon-high --mode auto --conversation conv-worker" {
			t.Fatalf("typed into the worker: %q", got)
		}
		wantIn(t, got[1], "re-run what was in flight")
	})

	t.Run("leaves running agy agents alone", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig(agyConfig)
		f.makeSpace("work")
		f.agyTranscript("conv-assistant", "You are the Assistant for the space work.", time.Hour)
		running := shell("t5", map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo"})
		running["foreground"] = map[string]any{"pid": 2, "name": "agy", "argv": []any{"agy", "--model", "gemini-4-neon-high"}}
		running["status"] = map[string]any{"app": "antigravity"}
		f.fact("ls.json", map[string]any{"terminals": []any{
			running,
			shell("t7", map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo"}),
		}})

		out := f.ok("resume")
		wantIn(t, out, "space work's Assistant: skipped, agy runs in t5")
		wantIn(t, out, "space work's Assistant: skipped t7, its session already runs in t5")
		if sent := f.sent("t5"); len(sent) > 0 {
			t.Errorf("typed into a running agy Assistant: %q", sent)
		}
		if sent := f.sent("t7"); len(sent) > 0 {
			t.Errorf("resumed a second tab on one session: %q", sent)
		}
	})

	t.Run("matches the right conversation by opening text", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig(agyConfig)
		f.makeSpace("work")
		f.ok("space", "add", "other", "--folder", f.repo, "--prefix", "OTH")
		f.ok("space", "start", "work")
		// Multiple agy conversations; the labelled opening picks the right one.
		f.agyTranscript("conv-work", "You are the Assistant for the space work, working in it.", 2*time.Hour)
		f.agyTranscript("conv-other", "You are the Assistant for the space other, working in it.", time.Hour)
		f.agyTranscript("conv-personal", "what does this repo do?", time.Minute)
		f.fact("ls.json", map[string]any{"terminals": []any{
			shell("t5", map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo", "herdr.space_name": "work"}),
		}})

		out := f.ok("resume")
		// The work space's Assistant should match conv-work, not the newer ones.
		wantIn(t, out, "space work's Assistant: resumed session conv-work in t5")
	})
}

func TestResumePiTitleRewrite(t *testing.T) {
	t.Run("resumes pi even when it rewrites its title to just pi", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig(piConfig)
		f.makeSpace("work")
		id := f.addTask("fix it with pi")
		f.setStatus(id, "working")
		worktree := f.worktree(id)
		if err := os.MkdirAll(worktree, 0o755); err != nil {
			t.Fatal(err)
		}
		f.piTranscript(worktree, "p-worker", "You are the worker for task "+id+" in space work.", time.Hour)
		f.fact("ls.json", map[string]any{"terminals": []any{
			shell("t6", map[string]any{"herdr.role": "worker", "herdr.task": id}),
		}})
		// After the resume command is sent, pi rewrites its title to just "pi".
		f.fact("pi-title-rewrite-t6", true)

		out := f.ok("resume")
		wantIn(t, out, id+": resumed session")
		wantIn(t, out, "p-worker.jsonl")
		// shp say should also work: the title-rewrite branch in runsIn handles
		// the resumedSession case via PID and app checks.
		f.ok("say", id, "continue please")
		sent := f.sent("t6")
		if len(sent) < 2 || !strings.Contains(sent[len(sent)-1], "continue please") {
			t.Errorf("say message was not delivered: %q", sent)
		}
	})
}

func TestResumeAgyResumeThenSay(t *testing.T) {
	t.Run("shp say works after resuming an agy worker with --prompt-interactive", func(t *testing.T) {
		f := newFixture(t)
		// Worker argv ends with --prompt-interactive so resumeArgv stripping is exercised.
		f.writeConfig(`---
coordinator: ["agy", "--model", "gemini-4-neon-high", "--mode", "auto", "--prompt-interactive"]
worker: ["agy", "--model", "gemini-4-neon-high", "--mode", "auto", "--prompt-interactive"]
---
`)
		f.makeSpace("work")
		id := f.addTask("fix it with agy")
		f.setStatus(id, "working")
		worktree := f.worktree(id)
		if err := os.MkdirAll(worktree, 0o755); err != nil {
			t.Fatal(err)
		}
		f.agyTranscript("conv-worker", "You are the worker for task "+id+" in space work.", time.Hour)
		f.fact("ls.json", map[string]any{"terminals": []any{
			shell("t6", map[string]any{"herdr.role": "worker", "herdr.task": id}),
		}})

		f.ok("resume")
		// The fake hc set agy-in-t6 and agy-cmd-t6 when resume sent the command.
		// shp say should now work: the argv matching uses the stripped argv.
		f.ok("say", id, "continue please")
		// Verify the say message was delivered.
		sent := f.sent("t6")
		if len(sent) < 2 || !strings.Contains(sent[len(sent)-1], "continue please") {
			t.Errorf("say message was not delivered: %q", sent)
		}
	})
}

func TestAgyFirstPromptSkipsSystemMessage(t *testing.T) {
	t.Run("agy transcript starting with SYSTEM_MESSAGE still finds USER_INPUT", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig(agyConfig)
		f.makeSpace("work")
		// Write a transcript with SYSTEM_MESSAGE at line 0.
		dir := filepath.Join(f.home, ".gemini", "antigravity-cli", "brain", "conv-sys", ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		sysMsg, _ := json.Marshal(map[string]any{"step_index": 0, "type": "SYSTEM_MESSAGE", "content": "system prompt"})
		userMsg, _ := json.Marshal(map[string]any{
			"step_index": 1, "source": "USER_EXPLICIT", "type": "USER_INPUT",
			"content": "<USER_REQUEST>\nYou are the Assistant for the space work, working in it.\n</USER_REQUEST>",
		})
		path := filepath.Join(dir, "transcript_full.jsonl")
		content := append([]byte(string(sysMsg)+"\n"), append(userMsg, '\n')...)
		if err := os.WriteFile(path, content, 0o644); err != nil {
			t.Fatal(err)
		}
		f.fact("ls.json", map[string]any{"terminals": []any{
			shell("t5", map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo"}),
		}})

		out := f.ok("resume")
		wantIn(t, out, "space work's Assistant: resumed session conv-sys in t5")
	})
}

func TestAgySessionForRejectsMidPromptQuote(t *testing.T) {
	t.Run("a newer conversation quoting the opening mid-prompt is not matched", func(t *testing.T) {
		f := newFixture(t)
		f.writeConfig(agyConfig)
		f.makeSpace("work")
		// The right conversation (older).
		f.agyTranscript("conv-right", "You are the Assistant for the space work, working in it.", 2*time.Hour)
		// A newer conversation that quotes the opening mid-prompt.
		f.agyTranscript("conv-hijack", "Can you help me? The guide says \"You are the Assistant for the space work,\" but I need something else.", time.Minute)
		f.fact("ls.json", map[string]any{"terminals": []any{
			shell("t5", map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo"}),
		}})

		out := f.ok("resume")
		// HasPrefix should match conv-right, not conv-hijack.
		wantIn(t, out, "space work's Assistant: resumed session conv-right in t5")
	})
}
