package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// agentLaunches are the agent tabs opened for a task, in order, by tab name.
func (f *fixture) agentLaunches(id string) (names, prompts []string) {
	f.t.Helper()
	for _, call := range f.calls("app.log") {
		if len(call) != 3 || call[1] != "tab.new" && call[1] != "space.new" {
			continue
		}
		var tab struct{ Name, Tab, Folder, Task string }
		if err := json.Unmarshal([]byte(call[2]), &tab); err != nil {
			f.t.Fatal(err)
		}
		if tab.Task == "" || tab.Folder != f.worktree(id) {
			continue
		}
		if call[1] == "space.new" {
			tab.Name = tab.Tab
		}
		names, prompts = append(names, tab.Name), append(prompts, tab.Task)
	}
	return names, prompts
}

func (f *fixture) writeStore(name, text string) {
	f.t.Helper()
	if err := writeText(filepath.Join(f.store, name), text); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) unset(name string) {
	f.t.Helper()
	if err := os.Remove(filepath.Join(f.state, name)); err != nil {
		f.t.Fatal(err)
	}
}

// startPlanned starts a planner/worker task and returns it with its handoff command.
func startPlanned(t *testing.T) (f *fixture, id string, handoff []string) {
	t.Helper()
	f = newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/planner.md", "Plan it.\n")
	f.writeStore("workflows/two.md", "---\nsteps: [\"planner\", \"worker\"]\n---\n")
	id = f.addTask("Two steps", "--workflow", "two")
	f.ok("start", id)
	plan := filepath.Join(f.state, "plan.md")
	if err := os.WriteFile(plan, []byte("the plan\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return f, id, []string{"handoff", id, "--stage", "planner", "--launch", fmt.Sprint(f.header(id)["launch_id"]), "--file", plan}
}

func TestHandoffNeedsARunningAgent(t *testing.T) {
	for name, front := range map[string]any{
		"an editor":      map[string]any{"pid": 2, "name": "vim"},
		"a nested shell": map[string]any{"pid": 2, "name": "bash"},
		"nothing known":  nil,
	} {
		t.Run(name, func(t *testing.T) {
			f, id, handoff := startPlanned(t)
			before := f.header(id)
			f.fact("get.json", map[string]any{"state": "live", "pid": 1, "foreground": front,
				"first_message": map[string]any{"sent": true}})
			wantIn(t, f.refused(handoff...), "agent is no longer running")
			for _, key := range []string{"stage", "role", "launch_id"} {
				wantField(t, f.header(id), key, before[key])
			}
			f.unset("get.json")
			f.ok(handoff...)
			wantField(t, f.header(id), "stage", "worker")
		})
	}
}

func TestUnlabelledSuccessorBlocksARetry(t *testing.T) {
	f, id, handoff := startPlanned(t)
	f.fact("label_fails", true)
	f.fact("kill_fails", true)
	wantIn(t, f.refused(handoff...), "cannot stop t11")
	f.unset("label_fails")
	f.unset("kill_fails")

	f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{"address": "t11", "state": "live"}}})
	wantIn(t, f.refused(handoff...), "t11 is still live")
	if names, _ := f.agentLaunches(id); !slices.Equal(names, []string{"Chat", "Worker"}) {
		t.Errorf("a retry opened another agent: %v", names)
	}
	f.fact("ls.json", map[string]any{"terminals": []any{}})
	f.ok(handoff...)
	wantField(t, f.header(id), "stage", "worker")
}

func TestLaunchesRunInOrder(t *testing.T) {
	f, id, handoff := startPlanned(t)
	f.ok(handoff...)
	if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.ok("handoff", id, "--stage", "worker", "--launch", fmt.Sprint(f.header(id)["launch_id"]), "--file", handoff[len(handoff)-1])
	names, prompts := f.agentLaunches(id)
	if !slices.Equal(names, []string{"Chat", "Worker", "Review"}) {
		t.Fatalf("agents launched: %v", names)
	}
	wantIn(t, prompts[1], "the plan")
	wantIn(t, prompts[2], id+".handoff-worker.md")
	if !strings.HasSuffix(prompts[2], "Then stop.") {
		t.Errorf("the reviewer is not told to stop last: %s", prompts[2])
	}
}

func TestLaunchArgvStaysPrivate(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeConfig("---\nworker: [\"env\", \"TOKEN=placeholder\", \"pi\"]\n---\n")
	id := f.addTask("Private argv")
	f.ok("start", id)
	for _, args := range [][]string{{"show", id}, {"show", id, "--json"}, {"list", "--json"}} {
		if out := f.ok(args...); strings.Contains(out, "placeholder") {
			t.Errorf("shp %v prints the launch argv: %s", args, out)
		}
	}
	override := f.addTask("Explicit override", "--agent", `["claude","--token=placeholder"]`)
	wantIn(t, f.ok("show", override), "placeholder") // documented: --agent is public
	path := filepath.Join(f.store, "."+id+".launch-"+fmt.Sprint(f.header(id)["launch_id"])+".argv.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("the launch argv is readable by others: %v", mode)
	}
	f.ok("done", id)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("done kept the launch argv: %v", err)
	}
}

func TestPausedRoleDoesNotAdvance(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/builder.md", "Build it.\n")
	id := f.addTask("Role", "--role", "builder")
	f.ok("start", id)
	if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.ok("review", id)
	f.ok("status", id, "--step", "STOPPED: hold it")
	wantIn(t, f.refused("review", id), "paused")
	wantIn(t, f.refused("ready", id), "paused")
	f.ok("status", id, "--step", "Resumed")
	f.ok("ready", id)
}

func TestStageReporting(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/planner.md", "Plan it.\n")
	f.writeStore("workflows/one.md", "---\nsteps: [\"planner\", \"worker\"]\nmode: single\n---\n")
	id := f.addTask("One session", "--workflow", "one")
	f.ok("start", id)
	wantField(t, f.header(id), "stage", "planner")
	wantIn(t, f.refused("status", id, "--stage", "reviewer"), "can report planner or worker")
	wantIn(t, f.refused("review", id), "report \"worker\"")
	f.ok("status", id, "--stage", "worker")
	wantField(t, f.header(id), "stage", "worker")
	wantIn(t, f.refused("status", id, "--stage", "planner"), "report worker")
	draft := f.addTask("Not started", "--workflow", "one")
	wantIn(t, f.refused("status", draft, "--stage", "worker"), "only active work")
	names, prompts := f.agentLaunches(id)
	if !slices.Equal(names, []string{"Chat"}) {
		t.Errorf("agents launched: %v", names)
	}
	wantIn(t, prompts[0], "shp status "+id+" --stage <step>")

	f, id, _ = startPlanned(t)
	wantIn(t, f.refused("status", id, "--stage", "worker"), "shp handoff")
}

func TestOldWorkerGuideKeepsOnlyItsAdditions(t *testing.T) {
	old := "You are the worker for task {{id}} in space {{space}}.\n" +
		"Work only in {{worktree}} on branch {{branch}}; do not start other agents.\n" +
		"When your work is committed, run: shp review {{id}}. Fix what a round finds, commit and review again.\n" +
		"Always update the changelog.\n"
	f := newFixture(t)
	f.makeSpace("work")
	guide := filepath.Join(f.home, ".config", "herdr-core", "templates", "worker.md")
	if err := writeText(guide, old); err != nil {
		t.Fatal(err)
	}
	f.writeStore("workflows/sep.md", "---\nsteps: [\"worker\"]\n---\n")
	plain := f.addTask("Plain")
	f.ok("start", plain)
	_, prompts := f.agentLaunches(plain)
	wantIn(t, prompts[0], "Always update the changelog.")
	if n := strings.Count(prompts[0], "You are the worker"); n != 1 {
		t.Errorf("the opening appears %d times: %s", n, prompts[0])
	}
	separate := f.addTask("Separate", "--workflow", "sep")
	f.ok("start", separate)
	_, prompts = f.agentLaunches(separate)
	wantIn(t, prompts[0], "Always update the changelog.")
	if strings.Contains(prompts[0], "When your work is committed, run: shp review") {
		t.Errorf("a separate step is told to skip its handoff: %s", prompts[0])
	}
	if text, err := os.ReadFile(guide); err != nil || string(text) != old {
		t.Errorf("the person's guide was changed: %q, %v", text, err)
	}
}

func TestMismatchedAgentIsNotSentAQuestion(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	task := f.addTask("Plain worker")
	f.ok("start", task)
	f.worker(task)
	f.ok("ask", task, "Which check?")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "claude"},
		"status":     map[string]any{"app": "claude-code"}})
	wantIn(t, f.refused("say", task, "Use tests"), "no confirmed agent")
	if f.header(task)["status"] != "needs" || len(f.sent("t9")) != 0 {
		t.Fatal("answer went to a different agent or closed the ask")
	}

	f2, separate, handoff := startPlanned(t)
	before := f2.header(separate)
	f2.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground":    map[string]any{"pid": 2, "name": "claude"},
		"status":        map[string]any{"app": "claude-code"},
		"first_message": map[string]any{"sent": true}})
	wantIn(t, f2.refused(handoff...), "agent is no longer running")
	for _, key := range []string{"stage", "role", "launch_id"} {
		wantField(t, f2.header(separate), key, before[key])
	}
}

func TestAcceptedTaskLeavesNoArgvSnapshot(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeConfig("---\nworker: [\"env\", \"TOKEN=placeholder\", \"pi\"]\n---\n")
	id := f.addTask("Accepted")
	f.ok("start", id)
	launch := fmt.Sprint(f.header(id)["launch_id"])
	path := filepath.Join(f.store, "."+id+".launch-"+launch+".argv.json")
	worktree := f.worktree(id)
	if err := os.WriteFile(filepath.Join(worktree, "change.txt"), []byte("done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "work")
	if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\nClean.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.ok("review", id)
	f.ok("ready", id, "--summary", "Accepted work")
	f.ok("accept", id, "--yes")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("accept left the launch argv behind: %v", err)
	}
}

func TestLegacyShippedGuidesAreNotRepeated(t *testing.T) {
	oldCoordinator := "You are the Assistant for the space {{space}}, working in {{folder}}.\n" +
		"Read the space file {{file}}: its body is the space's brief.\n\n" +
		"How the work runs:\n" +
		"- Turn what the person asks for into tasks with: shp add \"<title>\" --space {{space}} --brief <file>\n" +
		"- Only the person accepts a task. Never accept, mark done, merge or remove a worktree on your own.\n" +
		"- Never write or edit code yourself; read files, git and tests to plan and check the work.\n" +
		"Keep the changelog current.\n"
	oldReviewer := "You review one task's work before it can merge. Read only: never edit files, commit or push.\n" +
		"- Read the task, then the diff of its branch against its base, and run the project's checks.\n" +
		"- Report each finding with a level: blocker (wrong, breaks something, or unsafe), major (should be fixed before merging), minor (a nit or a later improvement).\n" +
		"- Be concrete: file, line, what is wrong and what to do instead. No praise, no summaries of the diff.\n" +
		"Check the API docs too.\n"
	f := newFixture(t)
	f.makeSpace("work")
	templates := filepath.Join(f.home, ".config", "herdr-core", "templates")
	if err := writeText(filepath.Join(templates, "assistant.md"), oldCoordinator); err != nil {
		t.Fatal(err)
	}
	if err := writeText(filepath.Join(templates, "reviewer.md"), oldReviewer); err != nil {
		t.Fatal(err)
	}
	f.ok("space", "start", "work")
	var assistant string
	for _, call := range f.calls("app.log") {
		if len(call) == 3 && call[1] == "tab.new" && strings.Contains(call[2], `"name":"Assistant"`) {
			var payload struct{ Task string }
			_ = json.Unmarshal([]byte(call[2]), &payload)
			assistant = payload.Task
		}
	}
	if n := strings.Count(assistant, "You are the Assistant for the space work"); n != 1 {
		t.Errorf("the Assistant opening appears %d times: %s", n, assistant)
	}
	if n := strings.Count(assistant, "Read the space file"); n != 1 {
		t.Errorf("the space file instruction appears %d times: %s", n, assistant)
	}
	if strings.Contains(assistant, "Never accept, mark done, merge or remove a worktree on your own.") {
		t.Errorf("legacy acceptance rule kept: %s", assistant)
	}
	wantIn(t, assistant, "Keep the changelog current.")

	reviewer := f.addTask("Reviewed")
	f.ok("start", reviewer)
	worktree := f.worktree(reviewer)
	if err := os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
	if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.ok("review", reviewer)
	_, prompts := f.agentLaunches(reviewer)
	review := prompts[len(prompts)-1]
	if strings.Contains(review, "You review one task's work before it can merge") {
		t.Errorf("legacy reviewer ban kept: %s", review)
	}
	for _, want := range []string{
		"Read only: never edit files except the requested report",
		"Read the task, then the diff",
		"blocker (wrong, breaks something, or unsafe)",
		"Be concrete",
		"Check the API docs too.",
	} {
		wantIn(t, review, want)
	}
}

func TestResumeUsesSavedAssistantArgv(t *testing.T) {
	f := newFixture(t)
	f.writeConfig(claudeConfig)
	f.makeSpace("work")
	f.writeStore("roles/assistant.md", "---\nagent: [\"claude\", \"--model\", \"role-model\"]\n---\nAssistant helper.\n")
	f.ok("space", "start", "work")
	spaceHead, _, err := parseFile(filepath.Join(f.store, "spaces", "work.md"))
	if err != nil {
		t.Fatal(err)
	}
	workspace := spaceHead.text("herdr_space")
	if err := os.Remove(filepath.Join(f.store, "roles", "assistant.md")); err != nil {
		t.Fatal(err)
	}
	f.transcript(f.repo, "s-assistant", "You are the Assistant for the space work.", time.Hour)
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t20", map[string]any{"herdr.role": "coordinator", "herdr.space": workspace}),
	}})
	wantIn(t, f.ok("resume"), "resumed session s-assistant in t20")
	wantIn(t, f.sent("t20")[0], "claude --model role-model --resume s-assistant")
}

func TestMalformedLaunchIDCannotEscapeTheStore(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	secret := filepath.Join(f.store, ".assistant-work.argv.json")
	if err := os.WriteFile(secret, []byte(`["claude","--token=placeholder"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.writeTask("WORK-1", "---\nid: WORK-1\ntitle: Bad id\nstatus: todo\nbranch: task/1-bad\nworktree: ~/.herdr/worktrees/work/task-1-bad\nlaunch_id: x/../.assistant-work\n---\nBad.\n")
	for _, cmd := range [][]string{{"show", "WORK-1"}, {"done", "WORK-1"}} {
		if got := f.refused(cmd...); !strings.Contains(got, "launch_id") {
			t.Errorf("%v: %s", cmd, got)
		}
	}
	if _, err := os.Stat(secret); err != nil {
		t.Errorf("malformed launch_id removed another argv file: %v", err)
	}
}

func TestOrphanedWorkerBlocksRestartUntilStopped(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Orphan")
	f.fact("label_fails", true)
	f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{"address": "t9", "state": "live"}}})
	wantIn(t, f.refused("start", id), "still live")
	if got := f.header(id); got["status"] != "working" || got["orphan"] != "t9" {
		t.Fatalf("orphan not recorded: %v", got)
	}
	f.setStatus(id, "todo")
	wantIn(t, f.refused("start", id), "unfinished launch left terminal")
	f.fact("ls.json", map[string]any{"terminals": []any{}})
	f.unset("label_fails")
	f.ok("start", id)
	if got := f.header(id); got["status"] != "working" || got["orphan"] != nil {
		t.Errorf("restart did not clear the orphan: %v", got)
	}
}

func TestFastReviewerReportStillRecords(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Fast reviewer")
	f.ok("start", id)
	worktree := f.worktree(id)
	if err := os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
	if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\nClean.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.fact("reviewer_exited", true)
	f.ok("review", id)
	wantField(t, f.header(id), "review", float64(1))
}

func TestSingleWorkflowRequiresConfirmedAgentOnStart(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("workflows/one.md", "---\nsteps: [\"worker\"]\nmode: single\n---\n")
	id := f.addTask("Single shell", "--workflow", "one")
	shellReply := shell("t9", nil)
	shellReply["first_message"] = map[string]any{"sent": true}
	f.fact("get.json", shellReply)
	wantIn(t, f.refused("start", id), "no longer running")
	if len(f.sent("t9")) != 0 || f.header(id)["status"] != "todo" {
		t.Fatal("single worker prompt reached a shell or task was not restored")
	}
}

func TestLegacyWorkerUsesConfigNotNewRoleOverride(t *testing.T) {
	f := newFixture(t)
	f.writeConfig("---\nworker: [\"pi\"]\n---\n")
	f.makeSpace("work")
	f.writeStore("roles/worker.md", "---\nagent: [\"claude\",\"--model\",\"other\"]\n---\nNew guide.\n")
	id := f.addTask("Legacy worker")
	f.setStatus(id, "working")
	f.worker(id)
	f.ok("ask", id, "Which check?")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "pi", "argv": []any{"pi"}}})
	f.ok("say", id, "Use tests")
	if !hasCall(f.calls("hc.log"), "send", "--", "t9", "Use tests") {
		t.Error("legacy worker was not answered with its launch argv")
	}
}

func TestLegacyAssistantUsesConfigNotNewRoleOverride(t *testing.T) {
	f := newFixture(t)
	f.writeConfig(claudeConfig)
	f.makeSpace("work")
	f.ok("space", "start", "work")
	if err := os.Remove(filepath.Join(f.store, ".assistant-work.argv.json")); err != nil {
		t.Fatal(err)
	}
	f.writeStore("roles/assistant.md", "---\nagent: [\"pi\"]\n---\nNew guide.\n")
	spaceHead, _, err := parseFile(filepath.Join(f.store, "spaces", "work.md"))
	if err != nil {
		t.Fatal(err)
	}
	workspace := spaceHead.text("herdr_space")
	f.transcript(f.repo, "s-assistant", "You are the Assistant for the space work.", time.Hour)
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t20", map[string]any{"herdr.role": "coordinator", "herdr.space": workspace}),
	}})
	wantIn(t, f.ok("resume"), "resumed session s-assistant in t20")
	wantIn(t, f.sent("t20")[0], "claude --model opus --permission-mode auto --resume s-assistant")
}

func TestInvalidSingleStageRefusedBeforeLaunch(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("workflows/one.md", "---\nsteps: [\"planner\", \"worker\"]\nmode: single\n---\n")
	f.writeStore("roles/planner.md", "Plan it.\n")
	id := f.addTask("Bad stage", "--workflow", "one")
	data, err := os.ReadFile(f.taskPath(id))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(data), "status: todo\n", "status: todo\nstage: ghost\n", 1)
	if err := os.WriteFile(f.taskPath(id), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	wantIn(t, f.refused("start", id), "not a worker step")
	if worktree := f.worktree(id); exists(worktree) {
		t.Errorf("refused start created worktree %s", worktree)
	}
}

func TestResumeSingleWorkflowMatchesLaunchID(t *testing.T) {
	f := newFixture(t)
	f.writeConfig(claudeConfig)
	f.makeSpace("work")
	f.writeStore("workflows/one.md", "---\nsteps: [\"planner\", \"worker\"]\nmode: single\n---\n")
	f.writeStore("roles/planner.md", "Plan it.\n")
	id := f.addTask("Single resume", "--workflow", "one")
	f.ok("start", id)
	_, prompts := f.agentLaunches(id)
	firstLine, _, _ := strings.Cut(prompts[0], "\n")
	f.transcript(f.worktree(id), "s-old", "You are the worker for task "+id+" in space work.", time.Minute)
	f.transcript(f.worktree(id), "s-single", firstLine+".\n", time.Hour)
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t9", map[string]any{"herdr.role": "worker", "herdr.task": id}),
	}})
	wantIn(t, f.ok("resume"), "resumed session s-single in t9")
}

func TestStandaloneRoleResumeMatchesLaunchID(t *testing.T) {
	f := newFixture(t)
	f.writeConfig(claudeConfig)
	f.makeSpace("work")
	f.writeStore("roles/builder.md", "---\nagent: [\"claude\",\"--model\",\"build-model\"]\n---\nBuild.\n")
	id := f.addTask("Standalone resume", "--role", "builder")
	f.ok("start", id)
	_, prompts := f.agentLaunches(id)
	firstLine, _, _ := strings.Cut(prompts[0], "\n")
	f.transcript(f.worktree(id), "s-old", "You are the worker for task "+id+" in space work.", time.Minute)
	f.transcript(f.worktree(id), "s-role", firstLine+".\n", time.Hour)
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t9", map[string]any{"herdr.role": "worker", "herdr.task": id}),
	}})
	wantIn(t, f.ok("resume"), "resumed session s-role in t9")
	wantIn(t, f.sent("t9")[0], "claude --model build-model --resume s-role")
}
