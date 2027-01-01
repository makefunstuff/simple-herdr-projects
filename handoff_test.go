package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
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

// setHeader changes task header fields through the store's own parser and
// renderer, so values keep their stored form.
func (f *fixture) setHeader(id string, fields map[string]any) {
	f.t.Helper()
	path := f.taskPath(id)
	head, body, err := parseFile(path)
	if err != nil {
		f.t.Fatal(err)
	}
	for key, value := range fields {
		head.set(key, value)
	}
	if err := writeText(path, render(head, body)); err != nil {
		f.t.Fatal(err)
	}
}

// setLaunchArgv replaces the private argv a task's current launch ran.
func (f *fixture) setLaunchArgv(id string, argv []any) {
	f.t.Helper()
	data, err := json.Marshal(argv)
	if err != nil {
		f.t.Fatal(err)
	}
	path := filepath.Join(f.store, "."+id+".launch-"+fmt.Sprint(f.header(id)["launch_id"])+".argv.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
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
	wantIn(t, prompts[1], "Read the previous step's handoff at ~/.herdr/simple/spaces/work/"+id+".handoff-planner.md")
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
	launch := fmt.Sprint(f.header(id)["launch_id"])
	wantIn(t, f.refused("status", id, "--stage", "reviewer", "--launch", launch), "can report planner or worker")
	wantIn(t, f.refused("review", id), "through \"worker\"")
	f.ok("status", id, "--stage", "worker", "--launch", launch)
	wantField(t, f.header(id), "stage", "worker")
	wantIn(t, f.refused("status", id, "--stage", "planner", "--launch", launch), "report worker")
	wantIn(t, f.refused("status", id, "--stage", "planner", "--launch", "aaaaaa"), "is not current")
	wantIn(t, f.refused("status", id, "--stage", "worker"), "--stage needs --launch")
	draft := f.addTask("Not started", "--workflow", "one")
	wantIn(t, f.refused("status", draft, "--stage", "worker"), "--stage needs --launch")
	names, prompts := f.agentLaunches(id)
	if !slices.Equal(names, []string{"Chat"}) {
		t.Errorf("agents launched: %v", names)
	}
	wantIn(t, prompts[0], "shp status "+id+" --stage <step>")

	f, id, _ = startPlanned(t)
	wantIn(t, f.refused("status", id, "--stage", "worker", "--launch", fmt.Sprint(f.header(id)["launch_id"])), "shp handoff")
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
	f.transcript(f.repo, "s-assistant", "You are the Assistant for the space work, working in it.", time.Hour)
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
	f.fact("review_at_launch", true)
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
	wantIn(t, f.refused("start", id), "exited right after launch")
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
	f.transcript(f.repo, "s-assistant", "You are the Assistant for the space work, working in it.", time.Hour)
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

func TestWorkerPromptSubstitutesEveryValueOnce(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/planner.md", "Plan it.\n")
	f.writeStore("roles/solo.md", "Solo it.\n")
	f.writeStore("workflows/one.md", "---\nsteps: [\"planner\", \"worker\"]\nmode: single\n---\n")
	ids := []string{
		f.addTask("Plain prompt"),
		f.addTask("Single prompt", "--workflow", "one"),
		f.addTask("Solo prompt", "--role", "solo"),
	}
	for _, id := range ids {
		f.ok("start", id)
		header := f.header(id)
		_, prompts := f.agentLaunches(id)
		prompt := prompts[0]
		task := f.taskPath(id)
		task = strings.Replace(task, f.home, "~", 1)
		worktree := strings.Replace(f.worktree(id), f.home, "~", 1)
		for _, want := range []string{
			"You are the worker for task " + id + " in space work. Launch: " + fmt.Sprint(header["launch_id"]) + ".",
			"Work only in " + f.worktree(id) + " on branch " + fmt.Sprint(header["branch"]) + "; do not start other agents.",
			"The task file is " + task + ": its header is the state, the Markdown below is the brief.",
			"Report with: shp status " + id + " --launch " + fmt.Sprint(header["launch_id"]) + " --progress <0-100> --step \"<what you are doing>\" --left <e.g. 20m>",
			"If you need the person, run: shp ask " + id + " --launch " + fmt.Sprint(header["launch_id"]) + " \"<your question>\" and wait for the answer here.",
			"When your work is committed, run: shp review " + id + ".",
			"Its \"to fix\" count (findings at or above must_fix, stored as blocking in shp show " + id + " --json) is what to fix; commit and review again until it is 0, then run: shp ready " + id + " --summary",
		} {
			wantIn(t, prompt, want)
		}
		if strings.Contains(prompt, "%!") || strings.Contains(prompt, worktree+" on branch work") {
			t.Errorf("%s prompt has shifted substitutions: %s", id, prompt)
		}
	}
}

func TestSpaceStartRejectsTraversalBeforeWrite(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	sentinel := filepath.Join(f.home, ".herdr", "spaces", "work.argv.json")
	if err := os.MkdirAll(filepath.Dir(sentinel), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sentinel, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantIn(t, f.refused("space", "start", "x/../../spaces/work"), "invalid space name")
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "keep\n" {
		t.Fatalf("traversal altered %s: %q, %v", sentinel, data, err)
	}
	for _, call := range f.calls("app.log") {
		if len(call) == 3 && call[1] == "tab.new" && strings.Contains(call[2], `"name":"Assistant"`) {
			t.Errorf("invalid space name launched an Assistant: %v", call)
		}
	}
}

func TestOrphanRecordedWhenWorkerAlreadyAsked(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Asks before labelling")
	f.fact("app_slow", true)
	f.fact("label_fails", true)
	f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{"address": "t9", "state": "live"}}})
	starting := f.startBackground("start", id)
	deadline := time.Now().Add(2 * time.Second)
	for countLaunches(f.calls("app.log")) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	f.ok("ask", id, "Which check should I run?")
	if got := f.waitBackground(starting); got.code != 1 || !strings.Contains(got.stderr, "still live") {
		t.Fatalf("start: %+v", got)
	}
	header := f.header(id)
	if header["status"] != "needs" || header["orphan"] != "t9" || len(header["asks"].([]any)) != 1 {
		t.Fatalf("ask or orphan lost: %v", header)
	}
	f.setStatus(id, "todo")
	wantIn(t, f.refused("start", id), "unfinished launch left terminal")
	f.fact("ls.json", map[string]any{"terminals": []any{}})
	f.unset("label_fails")
	f.ok("start", id)
}

func TestSingleRestartKeepsFirstRoleAgent(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeConfig("---\nworker: [\"pi\"]\n---\n")
	f.writeStore("roles/planner.md", "---\nagent: [\"plan-agent\"]\n---\nPlan it.\n")
	f.writeStore("workflows/one.md", "---\nsteps: [\"planner\", \"worker\"]\nmode: single\n---\n")
	id := f.addTask("Single restart", "--workflow", "one")
	f.ok("start", id)
	first := fmt.Sprint(f.header(id)["launch_id"])
	f.ok("status", id, "--stage", "worker", "--launch", fmt.Sprint(f.header(id)["launch_id"]))
	f.fact("ls.json", map[string]any{"terminals": []any{}})
	f.setStatus(id, "todo")
	f.ok("start", id)
	header := f.header(id)
	if header["stage"] != "worker" || header["launch_id"] == first {
		t.Fatalf("restart state: %v", header)
	}
	var last []string
	for _, call := range f.calls("app.log") {
		if len(call) == 3 && call[1] == "space.new" {
			var payload struct{ Argv []string }
			_ = json.Unmarshal([]byte(call[2]), &payload)
			last = payload.Argv
		}
	}
	if fmt.Sprint(last) != "[plan-agent]" {
		t.Errorf("single restart used %v, want the first role's agent", last)
	}
}

func TestLegacyFilterKeepsCustomScopedLines(t *testing.T) {
	custom := "Work only in docs/; do not start other agents.\nKeep changelog entries short.\n"
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/worker.md", custom)
	f.writeStore("workflows/one.md", "---\nsteps: [\"worker\"]\nmode: single\n---\n")
	f.writeStore("workflows/two.md", "---\nsteps: [\"worker\"]\n---\n")
	for _, extra := range [][]string{nil, {"--workflow", "one"}, {"--workflow", "two"}} {
		id := f.addTask("Scoped", extra...)
		f.ok("start", id)
		_, prompts := f.agentLaunches(id)
		wantIn(t, prompts[0], "Work only in docs/; do not start other agents.")
		wantIn(t, prompts[0], "Keep changelog entries short.")
	}
}

func TestSeparateStartAcceptsLateAcknowledgement(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("workflows/one.md", "---\nsteps: [\"worker\"]\nmode: separate\n---\n")
	id := f.addTask("Late ack", "--workflow", "one")
	agent := map[string]any{"pid": 2, "name": "pi", "argv": []any{"pi"}}
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "foreground": agent,
		"first_message": map[string]any{"sent": false, "reason": "timeout"}})
	f.fact("get_after_wait.json", map[string]any{"state": "live", "pid": 1, "foreground": agent,
		"first_message": map[string]any{"sent": true}})
	f.ok("start", id)
	if got := f.header(id); got["stage"] != "worker" || got["status"] != "working" {
		t.Fatalf("late acknowledgement not accepted: %v", got)
	}
	if sends := f.sent("t9"); len(sends) > 0 {
		t.Errorf("prompt was sent again: %v", sends)
	}
}

func TestHandoffAcceptsLateAcknowledgement(t *testing.T) {
	f, id, _ := startPlanned(t)
	// Start states use the launched argv; a transient timeout clears on wait.
	agent := map[string]any{"pid": 2, "name": "pi", "argv": []any{"pi"}}
	plan := filepath.Join(f.state, "plan.md")
	if err := os.WriteFile(plan, []byte("the plan\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "foreground": agent,
		"first_message": map[string]any{"sent": false, "reason": "timeout"}})
	f.fact("get_after_wait.json", map[string]any{"state": "live", "pid": 1, "foreground": agent,
		"first_message": map[string]any{"sent": true}})
	launch := fmt.Sprint(f.header(id)["launch_id"])
	f.ok("handoff", id, "--stage", "planner", "--launch", launch, "--file", plan)
	if got := f.header(id); got["stage"] != "worker" {
		t.Fatalf("late successor acknowledgement was rejected: %v", got)
	}
	if sends := f.sent("t11"); len(sends) > 0 {
		t.Errorf("handoff prompt was typed again: %v", sends)
	}
}

func TestRoleDirectoryPreventsTaskCreation(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	if err := os.MkdirAll(filepath.Join(f.store, "roles", "solo.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	wantIn(t, f.refused("add", "Bad role", "--role", "solo"), "is not a regular file")
	if exists(f.taskPath("WORK-1")) {
		t.Error("invalid role still created a task")
	}
}

func TestConflictingForegroundOverridesStaleStatusApp(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/builder.md", "---\nagent: [\"claude\",\"--model\",\"x\"]\n---\nBuild it.\n")
	id := f.addTask("Claude role", "--role", "builder")
	f.ok("start", id)
	f.worker(id)
	f.ok("ask", id, "Which check?")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "nu"},
		"status":     map[string]any{"app": "claude-code"}})
	wantIn(t, f.refused("say", id, "Use tests"), "no confirmed agent")
	if len(f.sent("t9")) != 0 || f.header(id)["status"] != "needs" {
		t.Fatal("answer went into a conflicting process or closed the ask")
	}

	f2, separate, handoff := startPlanned(t)
	before := f2.header(separate)
	f2.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground":    map[string]any{"pid": 2, "name": "nu"},
		"status":        map[string]any{"app": "claude-code"},
		"first_message": map[string]any{"sent": true}})
	wantIn(t, f2.refused(handoff...), "no longer running")
	for _, key := range []string{"stage", "role", "launch_id"} {
		wantField(t, f2.header(separate), key, before[key])
	}
}

func TestConfirmedNonDeliveryRetriesOnceAgentReady(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Late ready")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground":    map[string]any{"pid": 2, "name": "pi", "argv": []any{"pi"}},
		"first_message": map[string]any{"sent": false, "reason": "timeout"}})
	f.ok("start", id)
	if got := f.header(id); got["status"] != "working" {
		t.Fatalf("task not working after verified retry: %v", got)
	}
	sends := f.sent("t9")
	if len(sends) != 1 || !strings.Contains(sends[0], id) {
		t.Errorf("expected one bounded retry to the verified agent, got %q", sends)
	}
}

func TestMissingArgvSnapshotRefusesInsteadOfRerouting(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Missing snapshot")
	f.ok("start", id)
	f.worker(id)
	launch := fmt.Sprint(f.header(id)["launch_id"])
	path := filepath.Join(f.store, "."+id+".launch-"+launch+".argv.json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	f.ok("ask", id, "Which check?")
	got := f.refused("say", id, "Use tests")
	wantIn(t, got, "no saved argv")
	wantIn(t, got, "shp start "+id)
	if f.header(id)["status"] != "needs" || len(f.sent("t9")) != 0 {
		t.Fatal("missing snapshot closed the ask or sent a message")
	}
}

func TestFailedLaunchKeepsSnapshotUntilStopped(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Keep snapshot")
	f.fact("label_fails", true)
	f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{"address": "t9", "state": "live"}}})
	f.refused("start", id)
	launch := fmt.Sprint(f.header(id)["launch_id"])
	path := filepath.Join(f.store, "."+id+".launch-"+launch+".argv.json")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("failed launch deleted its argv snapshot before stopping the terminal: %v", err)
	}
}

func TestHandoffRefusesWrongBranch(t *testing.T) {
	f, id, handoff := startPlanned(t)
	worktree := f.worktree(id)
	f.gitAt(worktree, "checkout", "-q", "-b", "other")
	before := f.header(id)
	wantIn(t, f.refused(handoff...), "exists on other")
	for _, key := range []string{"stage", "role", "launch_id"} {
		wantField(t, f.header(id), key, before[key])
	}
	if names, _ := f.agentLaunches(id); !slices.Equal(names, []string{"Chat"}) {
		t.Errorf("a new agent launched on the wrong branch: %v", names)
	}
}

func TestAddValidatesInheritedAgentConfig(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeConfig("---\nworker: []\n---\n")
	f.writeStore("roles/planner.md", "Plan it.\n")
	f.writeStore("workflows/one.md", "---\nsteps: [\"planner\", \"worker\"]\n---\n")
	before, _, err := parseFile(filepath.Join(f.store, "spaces", "work.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "Bad role", "--space", "work", "--role", "planner"},
		{"add", "Bad workflow", "--space", "work", "--workflow", "one"},
	} {
		wantIn(t, f.refused(args...), "argv")
	}
	if exists(f.taskPath("WORK-1")) {
		t.Error("invalid inherited argv still wrote a task")
	}
	after, _, err := parseFile(filepath.Join(f.store, "spaces", "work.md"))
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(after.val("next")) != fmt.Sprint(before.val("next")) {
		t.Errorf("next advanced from %v to %v", before.val("next"), after.val("next"))
	}
}

func TestAssistantResumeMatchesSpaceLabel(t *testing.T) {
	f := newFixture(t)
	f.writeConfig(claudeConfig)
	f.makeSpace("work")
	f.ok("space", "add", "other", "--folder", f.repo, "--prefix", "OTH")
	f.ok("space", "start", "work")
	f.ok("space", "start", "other")
	repo := f.repo
	f.transcript(repo, "s-other", "You are the Assistant for the space other, working in "+repo+".", time.Hour)
	f.transcript(repo, "s-work", "You are the Assistant for the space work, working in "+repo+".", 2*time.Hour)
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t20", map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo", "herdr.space_name": "work"}),
		shell("t21", map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo", "herdr.space_name": "other"}),
	}})
	out := f.ok("resume")
	wantIn(t, out, "space work's Assistant: resumed session s-work in t20")
	wantIn(t, out, "space other's Assistant: resumed session s-other in t21")
}

func TestAssistantStartUsesAndMatchesSpaceLabel(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.ok("space", "add", "other", "--folder", f.repo, "--prefix", "OTH")
	f.ok("space", "start", "work")
	if !hasCall(f.calls("hc.log"), "label", "t20", "herdr.role=coordinator", "herdr.space_name=work") {
		t.Errorf("Assistant was not labelled for its space: %v", f.calls("hc.log"))
	}
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t20", map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo", "herdr.space_name": "work"}),
	}})
	f.ok("space", "start", "other")
	count := 0
	for _, call := range f.calls("app.log") {
		if len(call) == 3 && call[1] == "tab.new" && strings.Contains(call[2], `"name":"Assistant"`) {
			count++
		}
	}
	if count != 2 {
		t.Errorf("the second space did not start its own Assistant: %d launches", count)
	}
}

func TestAmbiguousLegacyAssistantIsRefused(t *testing.T) {
	f := newFixture(t)
	f.writeConfig(claudeConfig)
	f.makeSpace("work")
	f.ok("space", "add", "other", "--folder", f.repo, "--prefix", "OTH")
	repo := f.repo
	f.transcript(repo, "s-other", "You are the Assistant for the space other, working in "+repo+".", time.Hour)
	f.transcript(repo, "s-work", "You are the Assistant for the space work, working in "+repo+".", 2*time.Hour)
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t20", map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo"}),
	}})
	got := f.shp("", "resume")
	if got.code != 1 || !strings.Contains(got.stdout, "ambiguous") {
		t.Fatalf("ambiguous legacy Assistant: %+v", got)
	}
	if len(f.sent("t20")) != 0 {
		t.Errorf("resumed an ambiguous legacy Assistant: %v", f.sent("t20"))
	}
}

func TestCRLFGuideStripsLegacyLinesKeepingAdditions(t *testing.T) {
	old := "---\r\nname: worker\r\ncommand: pi\r\n---\r\n" +
		"You are the worker for task {{id}} in space {{space}}.\r\n" +
		"Work only in {{worktree}} on branch {{branch}}; do not start other agents.\r\n" +
		"When your work is committed, run: shp review {{id}}. Fix what a round finds, commit and review again.\r\n" +
		"Custom CRLF addition.\r\n"
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/planner.md", old)
	f.writeStore("workflows/two.md", "---\nsteps: [\"planner\", \"worker\"]\n---\n")
	id := f.addTask("CRLF planner", "--workflow", "two")
	f.ok("start", id)
	_, prompts := f.agentLaunches(id)
	prompt := prompts[0]
	for _, gone := range []string{"name: worker", "command: pi", "When your work is committed, run: shp review", "\r"} {
		if strings.Contains(prompt, gone) {
			t.Errorf("planner prompt kept %q: %s", gone, prompt)
		}
	}
	wantIn(t, prompt, "You are the planner for task "+id+" in space work.")
	wantIn(t, prompt, "Custom CRLF addition.")
	if data, err := os.ReadFile(filepath.Join(f.store, "roles", "planner.md")); err != nil || !strings.Contains(string(data), "\r\n") {
		t.Error("reading the CRLF guide rewrote it")
	}
}

func TestReviewerOverrideUsesArgvAndPlaceholders(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/reviewer.md", "---\nagent: [\"rev-agent\", \"--check\"]\n---\nCUSTOM REVIEW {{id}} {{task}} {{space}}\n")
	id := f.addTask("Reviewer override")
	f.ok("start", id)
	commit := func(name string) {
		t.Helper()
		worktree := f.worktree(id)
		if err := os.WriteFile(filepath.Join(worktree, name), []byte(name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		f.gitAt(worktree, "add", ".")
		f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", name)
	}
	writeReport := func() {
		t.Helper()
		if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\nClean.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit("one.txt")
	writeReport()
	f.ok("review", id)
	commit("two.txt")
	writeReport()
	f.ok("review", id)
	reviews := 0
	for _, call := range f.calls("app.log") {
		if len(call) != 3 || call[1] != "tab.new" {
			continue
		}
		var payload struct {
			Name, Task string
			Argv       []string
		}
		if err := json.Unmarshal([]byte(call[2]), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Name != "Review" {
			continue
		}
		reviews++
		if fmt.Sprint(payload.Argv) != "[rev-agent --check]" {
			t.Errorf("review %d argv: %v", reviews, payload.Argv)
		}
		wantIn(t, payload.Task, "CUSTOM REVIEW "+id)
		wantIn(t, payload.Task, "First a header of counts")
		wantIn(t, payload.Task, ".md.tmp, then rename it to ")
		wantIn(t, payload.Task, "except the requested report and its temporary file")
		if strings.Contains(payload.Task, "{{") {
			t.Errorf("reviewer placeholders left literal: %s", payload.Task)
		}
	}
	if reviews != 2 {
		t.Errorf("review tabs: %d", reviews)
	}
}

func TestShellAndInterpreterAgentsAreRejected(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	for _, agent := range []string{`["nu"]`, `["python3","-","agent.py"]`, `["python3","--","-"]`, `["env","--","FLAG=1","sh"]`} {
		got := f.refused("add", "Bad agent", "--space", "work", "--agent", agent)
		if !strings.Contains(got, "shell") && !strings.Contains(got, "stdin") && !strings.Contains(got, "not supported") {
			t.Errorf("--agent %s: %s", agent, got)
		}
	}
	if exists(f.taskPath("WORK-1")) {
		t.Error("a refused agent created a task")
	}
}

func TestEnvOptionsFindTheRealAgent(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/builder.md", "---\nagent: [\"env\", \"-u\", \"DEBUG\", \"--\", \"pi\"]\n---\nBuild it.\n")
	id := f.addTask("Env options", "--role", "builder")
	f.ok("start", id)
	f.worker(id)
	f.ok("ask", id, "Which check?")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "pi", "argv": []any{"pi"}}})
	f.ok("say", id, "Use tests")
	if !hasCall(f.calls("hc.log"), "send", "--", "t9", "Use tests") {
		t.Error("answer did not reach pi behind env options")
	}
}

func TestUncertainLaunchIsNotQueued(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Lost reply", "--status", "queued")
	f.fact("lost_reply", true)
	got := f.refused("start", id)
	if !strings.Contains(got, "outcome is unknown") || !strings.Contains(got, "uncertain") {
		t.Fatalf("lost reply: %s", got)
	}
	header := f.header(id)
	if header["status"] != "working" || header["uncertain"] == nil {
		t.Fatalf("uncertain launch state: %v", header)
	}
	launches := countLaunches(f.calls("app.log"))
	f.ok("tick")
	if countLaunches(f.calls("app.log")) != launches {
		t.Error("tick retried an uncertain launch")
	}
	f.setStatus(id, "todo")
	wantIn(t, f.refused("start", id), "launch outcome is unknown")
	if countLaunches(f.calls("app.log")) != launches {
		t.Error("second start retried an uncertain launch")
	}
}

func TestMalformedAcknowledgementNeverRetries(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Malformed ack")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground":    map[string]any{"pid": 2, "name": "pi", "argv": []any{"pi"}},
		"first_message": map[string]any{}})
	wantIn(t, f.refused("start", id), "malformed first-message acknowledgement")
	if len(f.sent("t9")) != 0 || f.header(id)["status"] != "todo" {
		t.Fatal("malformed acknowledgement retried or kept the launch")
	}

	f2, separate, handoff := startPlanned(t)
	before := f2.header(separate)
	f2.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground":    map[string]any{"pid": 2, "name": "pi", "argv": []any{"pi"}},
		"first_message": map[string]any{"sent": "yes"}})
	wantIn(t, f2.refused(handoff...), "malformed first-message acknowledgement")
	if got := f2.header(separate); got["stage"] != before["stage"] || got["launch_id"] != before["launch_id"] {
		t.Fatalf("malformed acknowledgement advanced the workflow: %v", got)
	}
	if len(f2.sent("t11")) != 0 {
		t.Fatal("malformed acknowledgement typed a prompt to the successor")
	}
}

func TestLostReplyWithErrorOrInterruptIsUncertain(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Lost error reply", "--status", "queued")
	f.fact("lost_reply_error", true)
	wantIn(t, f.refused("start", id), "outcome is unknown")
	if got := f.header(id); got["status"] != "working" || got["uncertain"] == nil {
		t.Fatalf("nonzero lost reply returned to queue: %v", got)
	}

	f2 := newFixture(t)
	f2.makeSpace("work")
	id2 := f2.addTask("Interrupted lost reply", "--status", "queued")
	f2.fact("lost_reply", true)
	f2.fact("app_slow", true)
	starting := f2.startBackground("start", id2)
	deadline := time.Now().Add(2 * time.Second)
	for countLaunches(f2.calls("app.log")) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if err := starting.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	got := f2.waitBackground(starting)
	if got.code != 130 || !strings.Contains(got.stderr, "outcome is unknown") {
		t.Fatalf("interrupted lost reply: %+v", got)
	}
	if header := f2.header(id2); header["status"] != "working" || header["uncertain"] == nil {
		t.Fatalf("interrupted launch returned to queue: %v", header)
	}
}

func TestNativeAgentArgvMustMatchForeground(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Native argv", "--agent", `["claude","--model","opus"]`)
	f.ok("start", id)
	f.worker(id)
	f.ok("ask", id, "Which check?")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "claude", "argv": []any{"claude", "--model", "haiku"}}})
	wantIn(t, f.refused("say", id, "Use tests"), "no confirmed agent")
	if len(f.sent("t9")) != 0 || f.header(id)["status"] != "needs" {
		t.Fatal("answer reached a conflicting claude session or closed the ask")
	}
	// An unrelated resumed session is refused even when the model matches.
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "claude",
			"argv": []any{"claude", "--model", "opus", "--resume", "unrelated"}}})
	wantIn(t, f.refused("say", id, "Use tests"), "no confirmed agent")
	if f.header(id)["status"] != "needs" || len(f.sent("t9")) != 0 {
		t.Fatal("answer reached an unrelated resumed session or closed the ask")
	}
	// The exact launched prompt appended by Herdr is recognised.
	_, prompts := f.agentLaunches(id)
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "claude",
			"argv": []any{"claude", "--model", "opus", prompts[0]}}})
	f.ok("say", id, "Use tests")
}

func TestTickReportsUncertainLaunch(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Tick lost reply", "--status", "queued")
	f.fact("lost_reply", true)
	got := f.shp("", "tick")
	if got.code != 1 || !strings.Contains(got.stderr, "outcome is unknown") {
		t.Fatalf("tick: %+v", got)
	}
	if header := f.header(id); header["status"] != "working" || header["uncertain"] == nil {
		t.Fatalf("tick lost reply state: %v", header)
	}
	launches := countLaunches(f.calls("app.log"))
	if second := f.shp("", "tick"); second.code != 0 {
		t.Fatalf("second tick: %+v", second)
	}
	if countLaunches(f.calls("app.log")) != launches {
		t.Error("second tick retried an uncertain task")
	}
}

func TestSuccessorMissingTerminalReplyBlocksRetry(t *testing.T) {
	f, id, handoff := startPlanned(t)
	f.fact("tab_missing_terminal", true)
	wantIn(t, f.refused(handoff...), "unknown")
	if got := f.header(id); got["stage"] != "planner" || got["successor"] != "pending" || got["successor_uncertain"] == nil {
		t.Fatalf("successor unknown state: %v", got)
	}
	names, _ := f.agentLaunches(id)
	if !slices.Equal(names, []string{"Chat", "Worker"}) {
		t.Fatalf("first handoff launches: %v", names)
	}
	wantIn(t, f.refused(handoff...), "unknown outcome")
	names, _ = f.agentLaunches(id)
	if !slices.Equal(names, []string{"Chat", "Worker"}) {
		t.Fatalf("retry opened another successor: %v", names)
	}
}

func TestEnvSplitStringRejected(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	for _, agent := range []string{`["env","-S","sh","pi"]`, `["env","-Ssh"]`, `["env","--split-string=sh pi"]`} {
		wantIn(t, f.refused("add", "Split", "--space", "work", "--agent", agent), "not supported")
	}
	if exists(f.taskPath("WORK-1")) {
		t.Error("env split-string created a task")
	}
}

func TestLabelledAssistantWithoutSnapshotRefusesResume(t *testing.T) {
	f := newFixture(t)
	f.writeConfig(claudeConfig)
	f.makeSpace("work")
	f.ok("space", "start", "work")
	if err := os.Remove(filepath.Join(f.store, ".assistant-work.argv.json")); err != nil {
		t.Fatal(err)
	}
	space, _, err := parseFile(filepath.Join(f.store, "spaces", "work.md"))
	if err != nil {
		t.Fatal(err)
	}
	f.transcript(f.repo, "s-assistant", "You are the Assistant for the space work, working in it.", time.Hour)
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t20", map[string]any{"herdr.role": "coordinator", "herdr.space": space.text("herdr_space"), "herdr.space_name": "work"}),
	}})
	got := f.shp("", "resume")
	if got.code != 1 || !strings.Contains(got.stdout, "no saved argv") || !strings.Contains(got.stdout, "shp space start work") {
		t.Fatalf("missing Assistant snapshot: %+v", got)
	}
	if len(f.sent("t20")) != 0 {
		t.Error("labelled Assistant resumed without its saved argv")
	}
}

func TestFailedAssistantKeepsSnapshotUntilStopped(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "first_message": map[string]any{"sent": false, "reason": "timeout"}})
	f.fact("kill_fails", true)
	if got := f.refused("space", "start", "work"); !strings.Contains(got, "is still live") && !strings.Contains(got, "first message") {
		t.Fatalf("failed Assistant launch: %s", got)
	}
	if _, err := os.Stat(filepath.Join(f.store, ".assistant-work.argv.json")); err != nil {
		t.Errorf("failed Assistant launch removed its argv before stopping the terminal: %v", err)
	}
}

func TestInvalidImplicitReviewerBlocksWorkflow(t *testing.T) {
	bad := "---\nagent: []\n---\nReview it.\n"
	for _, mode := range []string{"single", "separate"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			f.makeSpace("work")
			f.writeStore("roles/planner.md", "Plan it.\n")
			f.writeStore("workflows/one.md", "---\nsteps: [\"planner\", \"worker\"]\nmode: "+mode+"\n---\n")
			f.writeStore("roles/reviewer.md", bad)
			wantIn(t, f.refused("add", "Bad reviewer", "--space", "work", "--workflow", "one"), "agent is a JSON argv list")
			if exists(f.taskPath("WORK-1")) {
				t.Fatal("invalid reviewer still created a task")
			}
		})
	}
	for _, mode := range []string{"single", "separate"} {
		t.Run("launch "+mode, func(t *testing.T) {
			f := newFixture(t)
			f.makeSpace("work")
			f.writeStore("roles/planner.md", "Plan it.\n")
			f.writeStore("workflows/two.md", "---\nsteps: [\"planner\", \"worker\"]\nmode: "+mode+"\n---\n")
			id := f.addTask("Late bad reviewer", "--workflow", "two")
			f.writeStore("roles/reviewer.md", bad)
			wantIn(t, f.refused("start", id), "agent is a JSON argv list")
			if worktree := f.worktree(id); exists(worktree) {
				t.Errorf("worktree created before reviewer validation: %s", worktree)
			}
		})
	}
}

func TestLegacyFilterTrimsTrailingSpaceAndKeepsCustomLine(t *testing.T) {
	guide := "You are the worker for task {{id}} in space {{space}}.  \n" +
		"Work only in {{worktree}} on branch {{branch}}; do not start other agents.  \n" +
		"When your work is committed, run: shp review {{id}}. Fix what a round finds, commit and review again.  \n" +
		"Keep changelog entries short.  \n"
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/planner.md", guide)
	f.writeStore("workflows/two.md", "---\nsteps: [\"planner\", \"worker\"]\n---\n")
	id := f.addTask("Trailing spaces", "--workflow", "two")
	f.ok("start", id)
	_, prompts := f.agentLaunches(id)
	prompt := prompts[0]
	if strings.Contains(prompt, "When your work is committed, run: shp review") {
		t.Errorf("legacy review line with trailing spaces kept: %s", prompt)
	}
	if strings.Count(prompt, "You are the worker for task") != 0 {
		t.Errorf("legacy worker opening kept in planner prompt: %s", prompt)
	}
	wantIn(t, prompt, "Keep changelog entries short.  ")
}

func TestKilledStarterLeavesPendingLaunchMarker(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Killed starter", "--status", "queued")
	f.fact("app_slow", true)
	starting := f.startBackground("start", id)
	deadline := time.Now().Add(2 * time.Second)
	for countLaunches(f.calls("app.log")) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if err := starting.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = f.waitBackground(starting)
	header := f.header(id)
	if header["pending_launch"] == nil || header["status"] != "working" {
		t.Fatalf("killed starter left no pending marker: %v", header)
	}
	f.ok("ask", id, "Are you there?") // proves it is still working
	wantIn(t, f.refused("say", id, "Yes"), "pending_launch")
	f.setStatus(id, "todo")
	wantIn(t, f.refused("start", id), "pending_launch")
	if countLaunches(f.calls("app.log")) != 1 {
		t.Error("retry started a second writer despite pending launch")
	}
}

func TestPartialLauncherReplyAndMissingBinary(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Partial reply", "--status", "queued")
	f.fact("error_with_terminal", true)
	f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{"address": "t9", "state": "live"}}})
	f.fact("track_kills", true)
	wantIn(t, f.refused("start", id), "partial failure")
	if header := f.header(id); header["status"] != "queued" || header["pending_launch"] != nil || header["orphan"] != nil {
		t.Fatalf("partial reply not rolled back: %v", header)
	}
	if !hasCall(f.calls("hc.log"), "kill", "t9") {
		t.Error("partial terminal was not stopped")
	}

	f2 := newFixture(t)
	f2.makeSpace("work")
	id2 := f2.addTask("No herdr-app", "--status", "queued")
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	limited := filepath.Join(f2.root, "limited-path")
	if err := os.MkdirAll(limited, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(gitPath, filepath.Join(limited, "git")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f2.bin, "herdr-app")); err != nil {
		t.Fatal(err)
	}
	for i, entry := range f2.env {
		if strings.HasPrefix(entry, "PATH=") {
			f2.env[i] = "PATH=" + f2.bin + ":" + limited
		}
	}
	if got := f2.refused("start", id2); !strings.Contains(got, "herdr-app") {
		t.Errorf("missing launcher: %s", got)
	}
	if header := f2.header(id2); header["status"] != "queued" || header["pending_launch"] != nil {
		t.Fatalf("missing launcher left a pending state: %v", header)
	}
}

func TestSuccessorPartialTabReplyIsCleaned(t *testing.T) {
	f, id, handoff := startPlanned(t)
	f.fact("tab_error_with_terminal", true)
	f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{"address": "t11", "state": "live"}}})
	f.fact("track_kills", true)
	wantIn(t, f.refused(handoff...), "partial tab")
	if got := f.header(id); got["stage"] != "planner" || got["successor"] != nil || got["successor_uncertain"] != nil {
		t.Fatalf("partial successor not rolled back: %v", got)
	}
	if !hasCall(f.calls("hc.log"), "kill", "t11") {
		t.Error("partial successor terminal was not stopped")
	}
}

func TestTickReportsOrphanCleanupFailure(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Tick orphan", "--status", "queued")
	f.fact("label_fails", true)
	f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{"address": "t9", "state": "live"}}})
	got := f.shp("", "tick")
	if got.code != 1 || !strings.Contains(got.stderr, "still live") {
		t.Fatalf("tick orphan: %+v", got)
	}
	header := f.header(id)
	if header["status"] != "working" || header["orphan"] != "t9" {
		t.Fatalf("orphan state: %v", header)
	}
	launches := countLaunches(f.calls("app.log"))
	if second := f.shp("", "tick"); second.code != 0 {
		t.Fatalf("second tick: %+v", second)
	}
	if countLaunches(f.calls("app.log")) != launches {
		t.Error("second tick relaunched an orphaned task")
	}
}

func TestLargeHandoffPassesPathNotContent(t *testing.T) {
	f, id, handoff := startPlanned(t)
	big := filepath.Join(f.state, "big-plan.md")
	data := strings.Repeat("plan ", 50000) // 250 KiB
	if err := os.WriteFile(big, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	handoff[len(handoff)-1] = big
	f.ok(handoff...)
	if got := f.header(id); got["stage"] != "worker" {
		t.Fatalf("large handoff did not advance: %v", got)
	}
	_, prompts := f.agentLaunches(id)
	if len(prompts) < 2 || len(prompts[1]) > 64*1024 {
		t.Fatalf("large handoff was embedded in the prompt (%d bytes)", len(prompts[len(prompts)-1]))
	}
	wantIn(t, prompts[1], id+".handoff-planner.md")
}

func TestResumeMessageFollowsLatestPause(t *testing.T) {
	f := newFixture(t)
	f.writeConfig(claudeConfig)
	f.makeSpace("work")
	id := f.addTask("Pause during resume")
	f.setStatus(id, "working")
	worktree := f.worktree(id)
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	f.transcript(worktree, "s-worker", "You are the worker for task "+id+" in space work.", time.Hour)
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t6", map[string]any{"herdr.role": "worker", "herdr.task": id}),
	}})
	f.fact("claude_slow", true)
	resuming := f.startBackground("resume")
	deadline := time.Now().Add(3 * time.Second)
	for !exists(filepath.Join(f.state, "claude-in-t6")) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	// shp status waits for resume's routing lock; a person's direct edit
	// lands meanwhile, and the restart message must follow it.
	data, err := os.ReadFile(f.taskPath(id))
	if err != nil {
		t.Fatal(err)
	}
	paused := strings.Replace(string(data), "status: working\n", "status: working\nstep: \"PAUSED: hold while resuming\"\n", 1)
	if err := os.WriteFile(f.taskPath(id), []byte(paused), 0o644); err != nil {
		t.Fatal(err)
	}
	f.fact("claude-ready", true)
	if got := f.waitBackground(resuming); got.code != 0 {
		t.Fatalf("resume: %+v", got)
	}
	sends := f.sent("t6")
	if len(sends) < 2 || !strings.Contains(sends[1], "waits for the person") || strings.Contains(sends[1], "re-run") {
		t.Fatalf("resume message ignored the pause: %q", sends)
	}
}

func TestResumeOwnershipChangeDoesNotTellOldAgentToRerun(t *testing.T) {
	f := newFixture(t)
	f.writeConfig(claudeConfig)
	f.makeSpace("work")
	f.writeStore("roles/planner.md", "Plan it.\n")
	f.writeStore("workflows/two.md", "---\nsteps: [\"planner\", \"worker\"]\n---\n")
	id := f.addTask("Owner changes", "--workflow", "two")
	f.ok("start", id)
	launch := fmt.Sprint(f.header(id)["launch_id"])
	_, prompts := f.agentLaunches(id)
	firstLine, _, _ := strings.Cut(prompts[0], "\n")
	f.transcript(f.worktree(id), "s-planner", firstLine+"\n", time.Hour)
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t9", map[string]any{"herdr.task": id, "herdr.stage": "planner", "herdr.launch": launch}),
		shell("t12", map[string]any{"herdr.task": id, "herdr.stage": "builder", "herdr.launch": "abcdef"}),
	}})
	f.fact("claude_slow", true)
	resuming := f.startBackground("resume")
	deadline := time.Now().Add(3 * time.Second)
	for !exists(filepath.Join(f.state, "claude-in-t9")) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	newLaunch := "abcdef"
	if launch == newLaunch {
		newLaunch = "fedcba"
	}
	f.setHeader(id, map[string]any{"stage": "builder", "launch_id": newLaunch})
	if got := f.header(id); got["stage"] != "builder" || got["launch_id"] != newLaunch {
		t.Fatalf("owner change was not stored: %v", got)
	}
	f.fact("claude-ready", true)
	got := f.waitBackground(resuming)
	if got.code != 1 || !strings.Contains(got.stdout, "changed owner") {
		t.Fatalf("ownership change resume: %+v", got)
	}
	for _, sent := range f.sent("t9") {
		if strings.Contains(sent, "re-run") {
			t.Errorf("old owner was told to rerun: %q", sent)
		}
	}
}

func TestSuccessorPromptHashAllowsSay(t *testing.T) {
	f, id, handoff := startPlanned(t)
	f.ok(handoff...)
	launch := fmt.Sprint(f.header(id)["launch_id"])
	_, prompts := f.agentLaunches(id)
	f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{
		"address": "t11", "state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "pi", "argv": []any{"pi", prompts[1]}},
		"labels":     map[string]any{"herdr.task": id, "herdr.stage": "worker", "herdr.launch": launch},
	}}})
	f.ok("ask", id, "--launch", launch, "Which check?")
	f.ok("say", id, "Use tests")
	if !hasCall(f.calls("hc.log"), "send", "--", "t11", "Use tests") {
		t.Error("answer to the handoff successor failed")
	}
}

func TestWorkspaceOnlyErrorStaysUncertainWhenCloseLeavesItOpen(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Workspace only", "--status", "queued")
	f.fact("workspace_only_error", true)
	f.fact("spaces.json", map[string]any{"spaces": []any{map[string]any{"id": "sp-test", "folder": f.repo}}})
	got := f.refused("start", id)
	if !strings.Contains(got, "still open") && !strings.Contains(got, "partial workspace") {
		t.Fatalf("workspace-only error: %s", got)
	}
	if header := f.header(id); header["status"] != "working" || header["pending_launch"] == nil {
		t.Fatalf("open workspace was requeued: %v", header)
	}
}

func TestOrphanClearedBeforeNewPendingLaunch(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Orphan retry")
	f.fact("label_fails", true)
	f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{"address": "t9", "state": "live"}}})
	f.refused("start", id)
	if f.header(id)["orphan"] != "t9" {
		t.Fatalf("no orphan recorded: %v", f.header(id))
	}
	f.fact("ls.json", map[string]any{"terminals": []any{}})
	f.unset("label_fails")
	f.setStatus(id, "todo")
	f.fact("app_slow", true)
	starting := f.startBackground("start", id)
	deadline := time.Now().Add(2 * time.Second)
	for countLaunches(f.calls("app.log")) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if err := starting.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = f.waitBackground(starting)
	header := f.header(id)
	if header["orphan"] != nil || header["pending_launch"] == nil {
		t.Fatalf("old orphan not cleared with new pending launch: %v", header)
	}
	f.setStatus(id, "todo")
	f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{"address": "t9", "state": "live"}}})
	wantIn(t, f.refused("start", id), "pending_launch")
}

func TestPythonModuleEntryAndAnswer(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/mod.md", "---\nagent: [\"python3\", \"-m\", \"agent\"]\n---\nBuild it.\n")
	id := f.addTask("Python module", "--role", "mod")
	f.ok("start", id)
	// A real package in the checkout: agent/ is a directory, not a terminal.
	if err := os.MkdirAll(filepath.Join(f.worktree(id), "agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.worktree(id), "agent", "__main__.py"), []byte("print(1)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.worker(id)
	f.ok("ask", id, "Which check?")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "python3", "argv": []any{"python3", "-m", "agent"}}})
	f.ok("say", id, "Use tests")
}

func TestLegacySuffixIdentity(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeConfig("---\nworker: [\"claude\"]\n---\n")
	id := f.addTask("Legacy suffix")
	f.setStatus(id, "working")
	f.worker(id)
	worktree := f.worktree(id)
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	f.transcript(worktree, "s-legacy", "You are the worker for task "+id+" in space work.", time.Hour)
	f.ok("ask", id, "Which check?")
	opening := "You are the worker for task " + id + " in space work."
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "claude", "argv": []any{"claude", opening + "\nThe brief."}}})
	f.ok("say", id, "Use tests")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "claude", "argv": []any{"claude", "--resume", "other-task-session"}}})
	wantIn(t, f.refused("say", id, "Again"), "no confirmed agent")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "claude", "argv": []any{"claude", "--resume", "s-legacy"}}})
	f.ok("say", id, "Again")
}

func TestFailureMarkersDoNotLeakLauncherDiagnostics(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Loud failure")
	f.fact("loud_failure", true)
	f.refused("start", id)
	for _, args := range [][]string{{"show", id}, {"list", "--json"}} {
		if out := f.ok(args...); strings.Contains(out, "placeholder") {
			t.Errorf("shp %v leaked launcher diagnostics: %s", args, out)
		}
	}
	if header := f.header(id); header["uncertain"] == nil || strings.Contains(fmt.Sprint(header["uncertain"]), "placeholder") {
		t.Fatalf("unsafe uncertain marker: %v", header)
	}
}

func TestFailedLaunchBlocksHandoffAndReview(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("workflows/one.md", "---\nsteps: [\"worker\"]\n---\n")
	id := f.addTask("Unconfirmed", "--workflow", "one")
	f.fact("label_fails", true)
	f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{"address": "t9", "state": "live"}}})
	f.refused("start", id)
	plan := filepath.Join(f.state, "plan.md")
	os.WriteFile(plan, []byte("p\n"), 0o644)
	launch := fmt.Sprint(f.header(id)["launch_id"])
	wantIn(t, f.refused("handoff", id, "--stage", "worker", "--launch", launch, "--file", plan), "not confirmed")
	wantIn(t, f.refused("review", id), "not confirmed")
	wantIn(t, f.refused("ready", id), "not confirmed")
}

func TestConflictingReviewerDeliveryRejectsReport(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Reviewer conflict")
	f.ok("start", id)
	worktree := f.worktree(id)
	os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644)
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
	os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\nClean.\n"), 0o644)
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground":    map[string]any{"pid": 2, "name": "bash"},
		"first_message": map[string]any{"sent": false}})
	got := f.refused("review", id)
	if !strings.Contains(got, "first message") {
		t.Fatalf("contradictory reviewer delivery: %s", got)
	}
	if f.header(id)["review"] != nil {
		t.Fatalf("contradictory delivery recorded a round: %v", f.header(id))
	}
}

func TestTickReportsWorkspaceOnlyPartialFailure(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Tick partial workspace", "--status", "queued")
	f.fact("workspace_only_error", true)
	f.fact("spaces.json", map[string]any{"spaces": []any{map[string]any{"id": "sp-test", "folder": f.repo}}})
	got := f.shp("", "tick")
	if got.code != 1 || (!strings.Contains(got.stderr, "still open") && !strings.Contains(got.stderr, "partial workspace")) {
		t.Fatalf("tick partial workspace: %+v", got)
	}
	if header := f.header(id); header["status"] != "working" || header["pending_launch"] == nil {
		t.Fatalf("partial workspace state: %v", header)
	}
}

func TestNestedEnvRejectedBeforeTask(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	got := f.refused("add", "Nested env", "--space", "work", "--agent", `["env","env","sh","-c","echo example"]`)
	if !strings.Contains(got, "shell") {
		t.Errorf("nested env: %s", got)
	}
	if exists(f.taskPath("WORK-1")) {
		t.Error("nested env created a task")
	}
}

func TestResumeRejectsConflictingForeground(t *testing.T) {
	f := newFixture(t)
	f.writeConfig(claudeConfig)
	f.makeSpace("work")
	id := f.addTask("Resume conflict")
	f.setStatus(id, "working")
	worktree := f.worktree(id)
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	f.transcript(worktree, "s-worker", "You are the worker for task "+id+" in space work.", time.Hour)
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t6", map[string]any{"herdr.role": "worker", "herdr.task": id}),
	}})
	f.fact("claude_conflict", true)
	got := f.shp("", "resume")
	if got.code != 1 || !strings.Contains(got.stdout, "not running the resumed session") {
		t.Fatalf("resume conflict: %+v", got)
	}
	for _, sent := range f.sent("t6") {
		if strings.Contains(sent, "The machine restarted") {
			t.Errorf("restart message went to a conflicting foreground: %q", sent)
		}
	}
}

func TestBranchCollisionFailureLeavesQueuedThroughTick(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Branch collision", "--status", "queued")
	title := "Branch collision"
	branch := "task/1-" + slug(title)
	f.gitAt(f.repo, "branch", branch)
	got := f.shp("", "tick")
	if got.code != 1 || !strings.Contains(got.stderr, "already exists") {
		t.Fatalf("tick branch collision: %+v", got)
	}
	if status := f.header(id)["status"]; status != "queued" {
		t.Fatalf("failed launch before publishing left status %v", status)
	}
}

func TestPendingLaunchBlocksSayAndResume(t *testing.T) {
	f := newFixture(t)
	f.writeConfig(claudeConfig)
	f.makeSpace("work")
	id := f.addTask("Pending orphan")
	f.setStatus(id, "working")
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t6", map[string]any{"herdr.role": "worker", "herdr.task": id}),
	}})
	path := f.taskPath(id)
	data, _ := os.ReadFile(path)
	text := strings.Replace(string(data), "status: working", "status: working\npending_launch: abcdef", 1)
	os.WriteFile(path, []byte(text), 0o644)
	worktree := f.worktree(id)
	os.MkdirAll(worktree, 0o755)
	f.transcript(worktree, "s-worker", "You are the worker for task "+id+" in space work.", time.Hour)
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 2, "name": "claude"},
		"status": map[string]any{"app": "claude-code"}})
	if got := f.shp("", "resume"); got.code != 1 || !strings.Contains(got.stdout, "not confirmed") {
		t.Fatalf("resume pending: %+v", got)
	}
	if len(f.sent("t6")) != 0 {
		t.Fatal("resume typed into a pending launch")
	}
	f.ok("ask", id, "Which check?")
	wantIn(t, f.refused("say", id, "Use tests"), "not confirmed")
	if f.header(id)["status"] != "needs" {
		t.Fatal("pending launch ask closed")
	}
}

func TestCustomWorkerGuideKeepsManualRecovery(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/worker.md", "Custom worker.\n")
	id := f.addTask("Implicit custom")
	f.ok("start", id)
	if got := f.header(id); got["role"] != nil || got["stage"] != nil {
		t.Fatalf("a worker guide made an ordinary task a role task: %v", got)
	}
	worktree := f.worktree(id)
	if err := os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
	report := filepath.Join(f.state, "manual.md")
	if err := os.WriteFile(report, []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\nClean.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.ok("reviewed", id, "--report", report)
	wantField(t, f.header(id), "review", float64(1))
}

func TestStageChangeRefusesUnconfirmedLaunch(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("workflows/one.md", "---\nsteps: [\"planner\", \"worker\"]\nmode: single\n---\n")
	f.writeStore("roles/planner.md", "Plan it.\n")
	id := f.addTask("Stage pending", "--workflow", "one")
	f.fact("label_fails", true)
	f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{"address": "t9", "state": "live"}}})
	f.refused("start", id)
	f.setStatus(id, "working")
	wantIn(t, f.refused("status", id, "--stage", "worker", "--launch", fmt.Sprint(f.header(id)["launch_id"])), "not confirmed")
	wantField(t, f.header(id), "stage", "planner")
}

func TestLegacySuffixRejectsAnotherTaskPrompt(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeConfig("---\nworker: [\"pi\"]\n---\n")
	id := f.addTask("Legacy other")
	f.setStatus(id, "working")
	f.worker(id)
	f.ok("ask", id, "Which check?")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "pi", "argv": []any{"pi", "You are the worker for task OTHER-2 in space work."}}})
	wantIn(t, f.refused("say", id, "Use tests"), "no confirmed agent")
	if f.header(id)["status"] != "needs" || len(f.sent("t9")) != 0 {
		t.Fatal("answer went to another task's session or closed the ask")
	}
}

func TestWorkspaceFailureWithTerminalKilledKeepsWorkspaceMarker(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Workspace marker", "--status", "queued")
	f.fact("error_with_terminal", true)
	f.fact("spaces.json", map[string]any{"spaces": []any{map[string]any{"id": "sp-test", "folder": f.repo}}})
	f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{"address": "t9", "state": "live"}}})
	got := f.refused("start", id)
	if !strings.Contains(got, "still open") {
		t.Fatalf("workspace failure lost: %s", got)
	}
	header := f.header(id)
	if header["status"] != "working" || header["orphan_workspace"] != "sp-test" || header["pending_launch"] == nil {
		t.Fatalf("open workspace not retained: %v", header)
	}
}

func TestInterpreterOptionsLaunchButAreNotTypedInto(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	argv := []any{"node", "--trace-deprecation", "agent.js"}
	f.writeConfig("---\ncoordinator: [\"env\", \"--unset=DEBUG\", \"pi\"]\nworker: [\"node\", \"--trace-deprecation\", \"agent.js\"]\n---\n")
	id := f.addTask("Unlisted flag")
	f.ok("start", id)
	f.worker(id)
	f.ok("ask", id, "Which check?")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "node", "argv": argv}})
	wantIn(t, f.refused("say", id, "Use tests"), "script comes first")
	if len(f.sent("t9")) != 0 || f.header(id)["status"] != "needs" {
		t.Error("an answer was typed into an interpreter shp cannot read")
	}
	f.setLaunchArgv(id, []any{"env", "NODE_OPTIONS=--trace-deprecation", "node", "agent.js"})
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "node", "argv": []any{"node", "agent.js"}}})
	f.ok("say", id, "Use tests")
}

func TestReviewerShellAfterReportStillRecords(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Fast shell reviewer")
	f.ok("start", id)
	worktree := f.worktree(id)
	os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644)
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
	os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\nClean.\n"), 0o644)
	f.fact("review_at_launch", true)
	f.fact("reviewer_shell", true)
	f.ok("review", id)
	wantField(t, f.header(id), "review", float64(1))
	// The same with hc confirming delivery before the reviewer left.
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "--allow-empty", "-qm", "y")
	f.fact("reviewer_acked", true)
	f.ok("review", id)
	wantField(t, f.header(id), "review", float64(2))
}

func TestEmptyFrontmatterKeepsGuide(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	guide := filepath.Join(f.home, ".config", "herdr-core", "templates", "solo.md")
	os.MkdirAll(filepath.Dir(guide), 0o755)
	os.WriteFile(guide, []byte("---\n---\nEmpty frontmatter guide.\n"), 0o644)
	f.writeStore("workflows/one.md", "---\nsteps: [\"solo\"]\nmode: single\n---\n")
	id := f.addTask("Empty FM", "--workflow", "one")
	f.ok("start", id)
	_, prompts := f.agentLaunches(id)
	wantIn(t, prompts[0], "Empty frontmatter guide.")
	if strings.Contains(prompts[0], "---") {
		t.Errorf("frontmatter leaked into prompt: %s", prompts[0])
	}
}

func TestLegacyEqualsResumeSessionRefused(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeConfig("---\nworker: [\"claude\"]\n---\n")
	id := f.addTask("Legacy equals resume")
	f.setStatus(id, "working")
	f.worker(id)
	f.ok("ask", id, "Which check?")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "claude", "argv": []any{"claude", "--resume=other"}}})
	wantIn(t, f.refused("say", id, "Use tests"), "no confirmed agent")
	if f.header(id)["status"] != "needs" || len(f.sent("t9")) != 0 {
		t.Fatal("answer reached an unrelated --resume= session or closed the ask")
	}
}

func TestFastReviewerWithFailedLaunchIsNotRecorded(t *testing.T) {
	for name, terminal := range map[string]map[string]any{
		"finished":   {"state": "finished"},
		"empty JSON": {},
	} {
		t.Run(name, func(t *testing.T) {
			f, id, handoff := startPlanned(t)
			f.ok(handoff...)
			worktree := f.worktree(id)
			if err := os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			f.gitAt(worktree, "add", ".")
			f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
			if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			f.fact("review_at_launch", true)
			f.fact("review_launch_unsent", true)
			f.fact("get.json", terminal)
			launch := fmt.Sprint(f.header(id)["launch_id"])
			f.refused("handoff", id, "--stage", "worker", "--launch", launch, "--file", handoff[len(handoff)-1])
			if got := f.header(id); got["review"] != nil || got["reviewed"] != nil {
				t.Fatalf("a failed reviewer launch recorded a round: %v", got)
			}
		})
	}
}

func TestInterpreterShebangScriptAgent(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	script := filepath.Join(f.bin, "myagent")
	if err := os.WriteFile(script, []byte("#!/usr/bin/env python3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.writeStore("roles/scripted.md", "---\nagent: [\"myagent\", \"--fast\"]\n---\nDo it.\n")
	id := f.addTask("Scripted agent", "--role", "scripted")
	under := map[string]any{"state": "live", "pid": 1,
		"foreground":    map[string]any{"pid": 2, "name": "python3", "argv": []any{"python3", script, "--fast"}},
		"first_message": map[string]any{"sent": true}}
	f.fact("get.json", under)
	f.ok("start", id)
	f.worker(id)
	f.ok("ask", id, "Which check?")
	f.fact("get.json", under)
	f.ok("say", id, "Use tests")

	other := filepath.Join(f.root, "elsewhere", "myagent")
	if err := os.MkdirAll(filepath.Dir(other), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("#!/usr/bin/env python3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.ok("ask", id, "Again?")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "python3", "argv": []any{"python3", other, "--fast"}}})
	wantIn(t, f.refused("say", id, "No"), "no confirmed agent")
}

func TestEmptyPositionalArgvInSettingsStillLaunches(t *testing.T) {
	f := newFixture(t)
	f.writeConfig("---\ncoordinator: [\"wrapper\", \"\", \"model\"]\nworker: [\"wrapper\", \"\", \"model\"]\n---\n")
	f.makeSpace("work")
	f.ok("space", "start", "work")
	id := f.addTask("Empty positional")
	f.ok("start", id)
	if got := f.header(id); got["status"] != "working" {
		t.Fatalf("empty positional argv did not start: %v", got)
	}
}

func TestNestedWorktreeDirectoryRefused(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/builder.md", "Build it.\n")
	id := f.addTask("Nested", "--role", "builder")
	f.ok("start", id)
	worktree := f.worktree(id)
	if err := os.MkdirAll(filepath.Join(worktree, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := f.taskPath(id)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rel := strings.Replace(worktree, f.home, "~", 1)
	text := strings.Replace(string(data), "worktree: "+rel, "worktree: "+rel+"/docs", 1)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	wantIn(t, f.refused("review", id), "not the top of a checkout")
	wantIn(t, f.refused("ready", id), "not the top of a checkout")
}

func TestResumeOnlyTypesIntoUnchangedPOSIXShell(t *testing.T) {
	for name, tc := range map[string]struct{ first, after map[string]any }{
		"unsupported shell": {
			first: map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 1, "name": "fish"}},
		},
		"same PID different shell": {
			first: map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 1, "name": "bash"}},
			after: map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 1, "name": "zsh"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.writeConfig(claudeConfig)
			f.makeSpace("work")
			id := f.addTask("Shell check")
			f.setStatus(id, "working")
			worktree := f.worktree(id)
			if err := os.MkdirAll(worktree, 0o755); err != nil {
				t.Fatal(err)
			}
			f.transcript(worktree, "s-worker", "You are the worker for task "+id+" in space work.", time.Hour)
			labelled := map[string]any{"address": "t6", "labels": map[string]any{"herdr.role": "worker", "herdr.task": id}}
			for k, v := range tc.first {
				labelled[k] = v
			}
			f.fact("ls.json", map[string]any{"terminals": []any{labelled}})
			f.fact("get.json", tc.first)
			if tc.after != nil {
				f.fact("get_after_keys.json", tc.after)
			}
			got := f.shp("", "resume")
			if got.code == 0 {
				t.Fatalf("resume typed into a changed or unsupported shell: %+v", got)
			}
			if len(f.sent("t6")) != 0 {
				t.Errorf("command typed: %q", f.sent("t6"))
			}
		})
	}
}

func TestNegativeAckThenOmittedNeedsConfirmedRetry(t *testing.T) {
	f, id, handoff := startPlanned(t)
	before := f.header(id)
	agent := map[string]any{"pid": 2, "name": "pi", "argv": []any{"pi"}}
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "foreground": agent,
		"first_message": map[string]any{"sent": false, "reason": "timeout"}})
	f.fact("get_after_wait.json", map[string]any{"state": "live", "pid": 1, "foreground": agent})
	f.fact("message_fails", true)
	f.refused(handoff...)
	for _, key := range []string{"stage", "role", "launch_id"} {
		wantField(t, f.header(id), key, before[key])
	}
}

func TestResumeRefusesAmbiguousTabsBeforeTyping(t *testing.T) {
	f := newFixture(t)
	f.writeConfig(claudeConfig)
	f.makeSpace("work")
	id := f.addTask("Two tabs")
	f.setStatus(id, "working")
	worktree := f.worktree(id)
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	f.transcript(worktree, "s-worker", "You are the worker for task "+id+" in space work.", time.Hour)
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t6", map[string]any{"herdr.role": "worker", "herdr.task": id}),
		shell("t7", map[string]any{"herdr.role": "worker", "herdr.task": id}),
	}})
	got := f.shp("", "resume")
	if got.code == 0 {
		t.Fatalf("resume accepted ambiguous tabs: %+v", got)
	}
	for _, call := range f.calls("hc.log") {
		if len(call) > 1 && (call[0] == "keys" || call[0] == "send") && (call[1] == "t6" || call[1] == "t7" || len(call) > 2 && (call[2] == "t6" || call[2] == "t7")) {
			t.Errorf("typed into an ambiguous tab: %v", call)
		}
	}
}

func TestResumeRecordsOwnerBehindDialog(t *testing.T) {
	f := newFixture(t)
	f.writeConfig(claudeConfig)
	f.makeSpace("work")
	id := f.addTask("Dialog")
	f.setStatus(id, "working")
	worktree := f.worktree(id)
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	f.transcript(worktree, "s-worker", "You are the worker for task "+id+" in space work.", time.Hour)
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t6", map[string]any{"herdr.role": "worker", "herdr.task": id}),
	}})
	f.fact("claude_blocked", true)
	got := f.shp("", "resume")
	if got.code == 0 || !strings.Contains(got.stdout, "waits on a dialog") {
		t.Fatalf("resume behind a dialog: %+v", got)
	}
	if header := f.header(id); header["resumed_session"] != "s-worker" || header["agent_pid"] == nil {
		t.Fatalf("resumed owner not recorded: %v", header)
	}
	f.unset("claude_blocked")
	f.ok("ask", id, "Which check?")
	f.ok("say", id, "Use tests")
	if !hasCall(f.calls("hc.log"), "send", "--", "t6", "Use tests") {
		t.Error("answer did not reach the resumed session after its dialog cleared")
	}
}

func TestDelayedPredecessorCommandsAreStale(t *testing.T) {
	f, id, handoff := startPlanned(t)
	old := fmt.Sprint(f.header(id)["launch_id"])
	f.ok(handoff...)
	wantIn(t, f.refused("ask", id, "--launch", old, "Late question"), "stale ask")
	wantIn(t, f.refused("status", id, "--launch", old, "--step", "late"), "stale status report")
	if got := f.header(id); got["status"] != "working" || got["step"] == "late" {
		t.Fatalf("stale predecessor changed the task: %v", got)
	}
	current := fmt.Sprint(f.header(id)["launch_id"])
	f.ok("status", id, "--launch", current, "--step", "building")
	_, prompts := f.agentLaunches(id)
	wantIn(t, prompts[len(prompts)-1], "shp ask "+id+" --launch "+current)
}

func TestSpaceConfigureShowsLaunchPrecedence(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/reviewer.md", "---\nagent: [\"rev-role\"]\n---\nReview.\n")
	out := f.ok("space", "configure", "work")
	wantIn(t, out, "work reviewer: rev-role (roles/reviewer.md)")
	out = f.ok("space", "configure", "work", "--reviewer", `["rev-space"]`)
	wantIn(t, out, "work reviewer: rev-space (space)")
	out = f.ok("space", "configure", "work", "--clear-reviewer")
	wantIn(t, out, "work reviewer: rev-role (roles/reviewer.md)")
	id := f.addTask("Reviewed by the role agent")
	f.ok("start", id)
	worktree := f.worktree(id)
	if err := os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
	if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.ok("review", id)
	wantField(t, namedPayload(t, f, "tab.new", "Review"), "argv", []any{"rev-role"})
}

func TestFolderNoteSkipsImplicitGuides(t *testing.T) {
	f := newFixture(t)
	f.shepherdr(map[string]any{"home": f.homeProject()}, roleSettings)
	f.ok("import")
	f.writeStore("roles/reviewer.md", "---\nagent: []\n---\nReview.\n")
	f.ok("add", "A plain note", "--space", "home")
	f.writeStore("roles/planner.md", "---\nagent: []\n---\nPlan.\n")
	wantIn(t, f.refused("add", "An explicit role", "--space", "home", "--role", "planner"), "agent is a JSON argv list")
}

func TestLauncherOptionsAreLeftToTheInterpreter(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	for _, agent := range []string{
		`["node","--max-old-space-size=4096","agent.js"]`,
		`["python3","-X","utf8","agent.py"]`,
		`["python3","-u","-m","agent"]`,
		`["node","--require","fs"]`,
	} {
		f.ok("add", "Valid "+agent, "--space", "work", "--agent", agent)
	}
	f.refused("add", "Invalid", "--space", "work", "--agent", `["env","-0","pi"]`)
}

func TestTypingNeedsTheScriptFirst(t *testing.T) {
	for _, argv := range [][]any{
		{"python3", "-X", "agent.py"}, {"python3", "-uX", "agent.py"}, {"python3", "-i", "agent.py"},
		{"lua", "-i", "agent.lua"}, {"node", "--report-filename", "agent.js"}, {"node", "--env-file-if-exists", "agent.js"},
		{"python3.12", "-i", "agent.py"}, {"deno", "agent.ts"}, {"bun", "repl"}, {"python3"},
	} {
		f := newFixture(t)
		f.makeSpace("work")
		id := f.addTask("Waiting", "--agent", `["python3","agent.py"]`)
		f.ok("start", id)
		f.worker(id)
		f.ok("ask", id, "Which check?")
		f.setLaunchArgv(id, argv)
		f.fact("get.json", map[string]any{"state": "live", "pid": 1,
			"foreground": map[string]any{"pid": 2, "name": argv[0], "argv": argv}})
		wantIn(t, f.refused("say", id, "print(1)"), "script comes first")
		if len(f.sent("t9")) != 0 || f.header(id)["status"] != "needs" {
			t.Errorf("%v: text was typed or the ask closed", argv)
		}
	}
}

func TestResumeFinalReadMustStillBeTheSession(t *testing.T) {
	f := newFixture(t)
	f.writeConfig(claudeConfig)
	f.makeSpace("work")
	id := f.addTask("Exits before the message")
	f.setStatus(id, "working")
	worktree := f.worktree(id)
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	f.transcript(worktree, "s-worker", "You are the worker for task "+id+" in space work.", time.Hour)
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t6", map[string]any{"herdr.role": "worker", "herdr.task": id}),
	}})
	f.fact("claude_exits_at", 3)
	got := f.shp("", "resume")
	if got.code == 0 || !strings.Contains(got.stdout, "no longer running the resumed session") {
		t.Fatalf("resume after Claude exited: %+v", got)
	}
	sent := f.sent("t6")
	if len(sent) != 1 || !strings.Contains(sent[0], "--resume s-worker") {
		t.Errorf("only the resume command may be typed: %q", sent)
	}
}

func TestPromptlessLaunchIsNotDelivery(t *testing.T) {
	f, id, handoff := startPlanned(t)
	before := f.header(id)
	f.fact("promptless", true)
	f.refused(handoff...)
	for _, key := range []string{"stage", "role", "launch_id"} {
		wantField(t, f.header(id), key, before[key])
	}

	f2 := newFixture(t)
	f2.makeSpace("work")
	f2.fact("promptless", true)
	other := f2.addTask("Promptless start")
	wantIn(t, f2.refused("start", other), "no evidence")
	if got := f2.header(other)["status"]; got != "todo" {
		t.Errorf("promptless launch left status %v", got)
	}
}

func TestSpaceConfigureValidatesBeforeWriting(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	path := filepath.Join(f.store, "spaces", "work.md")
	before := string(mustRead(t, path))
	wantIn(t, f.refused("space", "configure", "work", "--worker", `["bash"]`), "interactive shell")
	if after := string(mustRead(t, path)); after != before {
		t.Errorf("configure saved a worker launch refuses:\n%s", after)
	}
	f.writeStore("roles/reviewer.md", "---\nagent: []\n---\nReview.\n")
	f.refused("space", "configure", "work", "--worker", `["claude"]`)
	if after := string(mustRead(t, path)); after != before {
		t.Errorf("configure wrote despite an invalid reviewer guide:\n%s", after)
	}
}

func TestEmptyRoleFlagIsRefused(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	next := f.spaceHeader("work")["next"]
	wantIn(t, f.refused("add", "Empty role", "--space", "work", "--role="), "invalid role name")
	wantIn(t, f.refused("add", "Empty role", "--space", "work", "--role", ""), "invalid role name")
	if exists(f.taskPath("WORK-1")) || f.spaceHeader("work")["next"] != next {
		t.Error("an empty --role created a task or advanced next")
	}
}

func TestLaunchScopedProgressCannotClearPause(t *testing.T) {
	f, id, handoff := startPlanned(t)
	launch := fmt.Sprint(f.header(id)["launch_id"])
	f.ok("status", id, "--step", "PAUSED: hold")
	wantIn(t, f.refused("status", id, "--launch", launch, "--step", "building"), "paused")
	wantField(t, f.header(id), "step", "PAUSED: hold")
	wantIn(t, f.refused(handoff...), "paused")
	f.ok("status", id, "--step", "Resumed by the person")
	f.ok("status", id, "--launch", launch, "--step", "building")
}

func TestImplementerSkillKnowsSeparateStageOwners(t *testing.T) {
	text := string(mustRead(t, filepath.Join("skills", "implementer-mode", "SKILL.md")))
	for _, want := range []string{"herdr.stage=<stage>", "herdr.launch=<launch_id>", "shp handoff", "--launch <launch_id>"} {
		wantIn(t, text, want)
	}
}

func TestSayWaitsForResumedDialog(t *testing.T) {
	f := newFixture(t)
	f.writeConfig(claudeConfig)
	f.makeSpace("work")
	id := f.addTask("Dialog answer")
	f.setStatus(id, "working")
	worktree := f.worktree(id)
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	f.transcript(worktree, "s-worker", "You are the worker for task "+id+" in space work.", time.Hour)
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t6", map[string]any{"herdr.role": "worker", "herdr.task": id}),
	}})
	f.fact("claude_blocked", true)
	f.shp("", "resume")
	f.ok("ask", id, "Which check?")
	wantIn(t, f.refused("say", id, "Use tests"), "dialog")
	if hasCall(f.calls("hc.log"), "send", "--", "t6", "Use tests") {
		t.Error("an answer was typed into a dialog")
	}
	if asks := f.header(id)["asks"]; asks == nil || len(asks.([]any)) != 1 {
		t.Errorf("the ask was closed: %v", asks)
	}
	f.unset("claude_blocked")
	f.ok("say", id, "Use tests")
}

func TestRelativeShebangAgentResolvesInWorktree(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/scripted.md", "---\nagent: [\"./tools/agent\"]\n---\nDo it.\n")
	// A tracked script: the worktree has its own copy.
	if err := os.MkdirAll(filepath.Join(f.repo, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, "tools", "agent"), []byte("#!/usr/bin/env python3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.gitAt(f.repo, "add", "tools/agent")
	f.gitAt(f.repo, "commit", "-qm", "agent")
	id := f.addTask("Relative script", "--role", "scripted")
	under := map[string]any{"state": "live", "pid": 1,
		"foreground":    map[string]any{"pid": 2, "name": "python3", "argv": []any{"python3", "./tools/agent"}},
		"first_message": map[string]any{"sent": true}}
	f.fact("get.json", under)
	f.ok("start", id) // shp runs from the test's own folder, not the worktree
	f.worker(id)
	f.ok("ask", id, "Which check?")
	f.fact("get.json", under)
	f.ok("say", id, "Use tests")
	if !hasCall(f.calls("hc.log"), "send", "--", "t9", "Use tests") {
		t.Error("answer did not reach the relative shebang agent")
	}
}

func TestConcurrentAssistantStartsLaunchOne(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.fact("track_labels", true)
	f.fact("app_slow", true)
	first := f.startBackground("space", "start", "work")
	time.Sleep(200 * time.Millisecond)
	second := f.shp("", "space", "start", "work")
	if got := f.waitBackground(first); got.code != 0 {
		t.Fatalf("first start: %+v", got)
	}
	if second.code != 0 || !strings.Contains(second.stdout, "already live") {
		t.Fatalf("second start: %+v", second)
	}
	count := 0
	for _, call := range f.calls("app.log") {
		if len(call) == 3 && call[1] == "tab.new" && strings.Contains(call[2], `"name":"Assistant"`) {
			count++
		}
	}
	if count != 1 {
		t.Errorf("concurrent starts launched %d Assistants", count)
	}
	if !exists(filepath.Join(f.store, ".assistant-work.argv.json")) {
		t.Error("the Assistant's argv snapshot is gone")
	}
}

func TestDenoAndBunRunScripts(t *testing.T) {
	for _, argv := range [][]any{{"deno", "run", "--allow-read", "agent.ts"}, {"bun", "run", "agent.ts"}, {"bun", "agent.ts"}} {
		f := newFixture(t)
		f.makeSpace("work")
		data, _ := json.Marshal(argv)
		id := f.addTask("Runtime", "--agent", string(data))
		f.ok("start", id)
		f.worker(id)
		f.ok("ask", id, "Which check?")
		f.fact("get.json", map[string]any{"state": "live", "pid": 1,
			"foreground": map[string]any{"pid": 2, "name": argv[0], "argv": argv}})
		f.ok("say", id, "Use tests")
	}
}

func TestRetryWaitsForDialog(t *testing.T) {
	f, id, handoff := startPlanned(t)
	before := f.header(id)
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "argv": []any{"pi", "x"},
		"status":        map[string]any{"app": "pi", "state": "blocked"},
		"first_message": map[string]any{"sent": false, "reason": "not ready"},
		"foreground":    map[string]any{"pid": 2, "name": "pi", "argv": []any{"pi"}}})
	wantIn(t, f.refused(handoff...), "waits on a dialog")
	for _, key := range []string{"stage", "launch_id"} {
		wantField(t, f.header(id), key, before[key])
	}
	for _, call := range f.calls("hc.log") {
		if len(call) > 1 && call[0] == "send" {
			t.Errorf("a first message was typed into a dialog: %v", call)
		}
	}
}

func TestLegacyCustomPromptFromLaunchRecord(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeConfig("---\nworker: [\"pi\"]\n---\n")
	id := f.addTask("Legacy custom")
	f.setStatus(id, "working")
	f.worker(id)
	f.ok("ask", id, "Which check?")
	custom := "Work " + id + " in work."
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "argv": []any{"pi", custom},
		"foreground": map[string]any{"pid": 2, "name": "pi", "argv": []any{"pi", custom}}})
	f.ok("say", id, "Use tests")
	f.ok("ask", id, "Again?")
	other := "Work " + id + "0 in work."
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "argv": []any{"pi", other},
		"foreground": map[string]any{"pid": 2, "name": "pi", "argv": []any{"pi", other}}})
	wantIn(t, f.refused("say", id, "Again"), "no confirmed agent")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "argv": []any{"pi", custom},
		"foreground": map[string]any{"pid": 2, "name": "pi", "argv": []any{"pi", other}}})
	wantIn(t, f.refused("say", id, "Again"), "no confirmed agent")
}

func TestIncompleteTerminalListingRefuses(t *testing.T) {
	f, id, handoff := startPlanned(t)
	f.ok(handoff...)
	launch := fmt.Sprint(f.header(id)["launch_id"])
	labels := map[string]any{"herdr.task": id, "herdr.stage": "planner", "herdr.launch": fmt.Sprint(f.header(id)["previous_launch"])}
	f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{"state": "live", "labels": labels}}})
	wantIn(t, f.refused("retire", id, "planner", launch), "without an address")
	f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{"address": "t9", "labels": labels}}})
	wantIn(t, f.refused("retire", id, "planner", launch), "without a state")
	f.fact("ls.json", map[string]any{"terminals": []any{}})
	f.ok("retire", id, "planner", launch)
}

func TestFastReviewerAfterFailedAckIsNotRecorded(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Fast after failure")
	f.ok("start", id)
	worktree := f.worktree(id)
	if err := os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
	if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.fact("review_at_launch", true)
	_ = os.Remove(filepath.Join(f.state, "waited"))
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"first_message": map[string]any{"sent": false, "reason": "not ready"},
		"foreground":    map[string]any{"pid": 2, "name": "claude"}})
	f.fact("get_after_wait.json", map[string]any{"state": "finished"})
	f.refused("review", id)
	if got := f.header(id); got["review"] != nil || got["reviewed_commit"] != nil {
		t.Fatalf("a reviewer whose first message failed recorded a round: %v", got)
	}
}

func TestAssistantListingWithoutAddressRefuses(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.ok("space", "start", "work")
	snapshot := string(mustRead(t, filepath.Join(f.store, ".assistant-work.argv.json")))
	f.writeConfig("---\ncoordinator: [\"claude\"]\n---\n")
	f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{"state": "live",
		"labels": map[string]any{"herdr.role": "coordinator", "herdr.space": "sp-repo", "herdr.space_name": "work"}}}})
	wantIn(t, f.refused("space", "start", "work"), "without an address")
	count := 0
	for _, call := range f.calls("app.log") {
		if len(call) == 3 && call[1] == "tab.new" && strings.Contains(call[2], `"name":"Assistant"`) {
			count++
		}
	}
	if count != 1 {
		t.Errorf("an incomplete listing launched another Assistant: %d", count)
	}
	if got := string(mustRead(t, filepath.Join(f.store, ".assistant-work.argv.json"))); got != snapshot {
		t.Errorf("the Assistant snapshot changed: %s", got)
	}
}

func TestReviewedFinalStageRestartKnowsCleanVerdict(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/planner.md", "Plan it.\n")
	f.writeStore("workflows/two.md", "---\nsteps: [\"planner\", \"worker\"]\n---\n")
	id := f.addTask("Clean verdict", "--workflow", "two")
	f.setHeader(id, map[string]any{"stage": "worker", "reviewed": "1", "review": 1})
	f.writeStore("spaces/work/"+id+".handoff-planner.md", "Plan.\n")
	f.ok("start", id)
	_, prompts := f.agentLaunches(id)
	wantIn(t, prompts[len(prompts)-1], "git status shows no changes")
}

func TestFailedAckThenReadErrorIsNotAFastReviewer(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Read error")
	f.ok("start", id)
	worktree := f.worktree(id)
	if err := os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
	if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.fact("review_at_launch", true)
	_ = os.Remove(filepath.Join(f.state, "waited"))
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"first_message": map[string]any{"sent": false, "reason": "not ready"},
		"foreground":    map[string]any{"pid": 2, "name": "claude"}})
	f.fact("read_fails", true)
	f.fact("get_after_wait.json", map[string]any{"state": "finished"})
	f.refused("review", id)
	if got := f.header(id); got["review"] != nil || got["reviewed_commit"] != nil {
		t.Fatalf("a failed acknowledgement then a read error recorded a round: %v", got)
	}
}

func TestSeparateStageAskNeedsLaunch(t *testing.T) {
	f, id, handoff := startPlanned(t)
	f.ok(handoff...)
	wantIn(t, f.refused("ask", id, "Late planner question"), "--launch")
	if got := f.header(id); got["status"] != "working" || got["asks"] != nil && len(got["asks"].([]any)) != 0 {
		t.Fatalf("an unscoped ask changed the successor's task: %v", got)
	}
	f.ok("ask", id, "--launch", fmt.Sprint(f.header(id)["launch_id"]), "Builder question")
}

func TestReadyRefusesUncommittedWorkOnRoleTask(t *testing.T) {
	for _, change := range []string{"tracked", "untracked"} {
		t.Run(change, func(t *testing.T) {
			f := newFixture(t)
			f.makeSpace("work")
			f.writeStore("roles/solo.md", "Solo it.\n")
			id := f.addTask("Dirty ready", "--role", "solo")
			f.ok("start", id)
			worktree := f.worktree(id)
			if err := os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			f.gitAt(worktree, "add", ".")
			f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
			if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			f.ok("review", id)
			name := "x.txt"
			if change == "untracked" {
				name = "new.txt"
			}
			if err := os.WriteFile(filepath.Join(worktree, name), []byte("changed\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			wantIn(t, f.refused("ready", id, "--summary", "done"), "uncommitted")
			wantField(t, f.header(id), "status", "working")
		})
	}
}

func TestUnlabelledAssistantBlocksASecondStart(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.fact("label_fails", true)
	f.fact("kill_fails", true)
	f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{"address": "t20", "state": "live"}}})
	f.refused("space", "start", "work")
	f.unset("label_fails")
	wantIn(t, f.refused("space", "start", "work"), "not confirmed closed")
	count := 0
	for _, call := range f.calls("app.log") {
		if len(call) == 3 && call[1] == "tab.new" && strings.Contains(call[2], `"name":"Assistant"`) {
			count++
		}
	}
	if count != 1 {
		t.Errorf("a second Assistant launched beside an unlabelled one: %d", count)
	}
	// Once the person closes it, a start goes ahead.
	f.fact("ls.json", map[string]any{"terminals": []any{}})
	f.unset("kill_fails")
	f.ok("space", "start", "work")
}

func TestPythonPrefixedToolIsNotAnInterpreter(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Tool", "--agent", `["python-agent","--model","example"]`)
	f.ok("start", id)
	f.worker(id)
	f.ok("ask", id, "Which?")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "python-agent", "argv": []any{"python-agent", "--model", "example"}}})
	f.ok("say", id, "This")
}

func TestLaunchAckDoesNotOutliveATerminalFailure(t *testing.T) {
	f, id, handoff := startPlanned(t)
	before := f.header(id)
	agent := map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 2, "name": "pi"}}
	failed := map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 2, "name": "pi"},
		"first_message": map[string]any{"sent": false, "reason": "not ready"}}
	f.fact("launch_acked", true)
	f.fact("get_sequence.json", []any{failed, agent})
	f.fact("send_fails", true)
	f.refused(handoff...)
	for _, key := range []string{"stage", "launch_id"} {
		wantField(t, f.header(id), key, before[key])
	}
}

func TestFinishedReviewerWithFailedAckIsNotRecorded(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Finished failure")
	f.ok("start", id)
	worktree := f.worktree(id)
	if err := os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
	if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.fact("review_at_launch", true)
	f.fact("get_sequence.json", []any{
		map[string]any{"state": "finished", "first_message": map[string]any{"sent": false}},
		map[string]any{"state": "finished"},
	})
	f.refused("review", id)
	if got := f.header(id); got["review"] != nil || got["reviewed_commit"] != nil {
		t.Fatalf("a finished reviewer whose message failed recorded a round: %v", got)
	}
}

func TestResumeSkipsUnconfirmedAssistant(t *testing.T) {
	f := newFixture(t)
	f.writeConfig(claudeConfig)
	f.makeSpace("work")
	f.fact("message_fails", true)
	f.fact("kill_fails", true)
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 2, "name": "claude"},
		"first_message": map[string]any{"sent": false}})
	f.refused("space", "start", "work")
	f.unset("message_fails")
	f.unset("kill_fails")
	f.unset("get.json")
	spaceHead, _, err := parseFile(filepath.Join(f.store, "spaces", "work.md"))
	if err != nil {
		t.Fatal(err)
	}
	f.transcript(f.repo, "s-old", "You are the Assistant for the space work, working in it.", time.Hour)
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t20", map[string]any{"herdr.role": "coordinator", "herdr.space": spaceHead.text("herdr_space"), "herdr.space_name": "work"}),
	}})
	before := len(f.calls("hc.log"))
	got := f.shp("", "resume")
	wantIn(t, got.stdout, "never confirmed its Assistant")
	for _, call := range f.calls("hc.log")[before:] {
		if call[0] == "send" || call[0] == "keys" {
			t.Errorf("resume typed into an unconfirmed Assistant: %v", call)
		}
	}
}

func TestExtensionlessScriptAgent(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	argv := []any{"python3", "tools/agent"}
	id := f.addTask("Extensionless", "--agent", `["python3","tools/agent"]`)
	f.ok("start", id)
	f.worker(id)
	f.ok("ask", id, "Which check?")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "python3", "argv": argv}})
	f.ok("say", id, "Use tests")
}

func TestReviewPromptQuotesChecks(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work", "--checks", `[["go","test","-run","TestA|TestB","./..."],["make","check it"]]`)
	id := f.addTask("Quoted checks")
	f.ok("start", id)
	worktree := f.worktree(id)
	if err := os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
	if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.ok("review", id)
	var prompt string
	for _, call := range f.calls("app.log") {
		if len(call) == 3 && strings.Contains(call[2], `"name":"Review"`) {
			var payload struct{ Task string }
			_ = json.Unmarshal([]byte(call[2]), &payload)
			prompt = payload.Task
		}
	}
	wantIn(t, prompt, "git diff main...HEAD\nChecks, one shell command line each, run as written:\ngo test -run 'TestA|TestB' ./...\nmake 'check it'\n")
}

func TestThreeStagesRetireOnlyTheirPredecessor(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/planner.md", "Plan it.\n")
	f.writeStore("roles/builder.md", "Build it.\n")
	f.writeStore("workflows/three.md", "---\nsteps: [\"planner\", \"builder\", \"worker\"]\n---\n")
	id := f.addTask("Three", "--workflow", "three")
	f.fact("track_labels", true)
	f.fact("track_kills", true)
	f.ok("start", id)
	plan := filepath.Join(f.state, "out.md")
	if err := os.WriteFile(plan, []byte("out\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ stage, terminal, predecessor string }{{"planner", "t11", "t9"}, {"builder", "t12", "t11"}} {
		launch := fmt.Sprint(f.header(id)["launch_id"])
		f.ok("handoff", id, "--stage", step.stage, "--launch", launch, "--file", plan)
		current := fmt.Sprint(f.header(id)["launch_id"])
		f.ok("retire", id, step.stage, current)
		if !exists(filepath.Join(f.state, "killed-"+step.predecessor)) {
			t.Fatalf("%s's retirement did not stop %s", step.stage, step.predecessor)
		}
		if exists(filepath.Join(f.state, "killed-"+step.terminal)) {
			t.Fatalf("retiring %s stopped its successor %s", step.stage, step.terminal)
		}
	}
	f.ok("ask", id, "--launch", fmt.Sprint(f.header(id)["launch_id"]), "Which?")
	f.ok("say", id, "This")
	if !hasCall(f.calls("hc.log"), "send", "--", "t12", "This") {
		t.Error("the answer did not reach the last stage")
	}
}

func TestLateFailureReportBlocksTheTransfer(t *testing.T) {
	agent := map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 2, "name": "pi"}}
	failed := map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 2, "name": "pi"},
		"first_message": map[string]any{"sent": false}}
	t.Run("handoff", func(t *testing.T) {
		f, id, handoff := startPlanned(t)
		before := f.header(id)
		f.fact("launch_acked", true)
		f.fact("get_sequence.json", []any{agent, failed})
		f.refused(handoff...)
		for _, key := range []string{"stage", "launch_id"} {
			wantField(t, f.header(id), key, before[key])
		}
	})
	t.Run("start", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id := f.addTask("Late failure")
		f.fact("launch_acked", true)
		f.fact("get_sequence.json", []any{agent, failed})
		f.refused("start", id)
		if got := f.header(id); got["status"] == "working" && got["pending_launch"] == nil {
			t.Fatalf("a failed delivery became the owner: %v", got)
		}
	})
}

func TestTypingRefusalsKeepArgvPrivate(t *testing.T) {
	const sentinel = "placeholder-sentinel"
	argv := []any{"env", "TOKEN=" + sentinel, "node", "--trace-deprecation", "agent.js"}
	f := newFixture(t)
	f.makeSpace("work")
	f.writeConfig("---\nworker: [\"env\", \"TOKEN=" + sentinel + "\", \"node\", \"--trace-deprecation\", \"agent.js\"]\n---\n")
	id := f.addTask("Private argv")
	// The first message fails, so shp would retry by typing: it refuses.
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "first_message": map[string]any{"sent": false},
		"foreground": map[string]any{"pid": 2, "name": "node", "argv": argv[2:]}})
	got := f.shp("", "start", id)
	if got.code == 0 || strings.Contains(got.stdout+got.stderr, sentinel) {
		t.Fatalf("retry refusal: %+v", got)
	}
	f.unset("get.json")
	f.ok("start", id)
	f.worker(id)
	f.ok("ask", id, "Which?")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "node", "argv": argv[2:]}})
	got = f.shp("", "say", id, "This")
	if got.code == 0 || strings.Contains(got.stdout+got.stderr, sentinel) || len(f.sent("t9")) != 0 {
		t.Fatalf("say refusal: %+v", got)
	}
}

func TestReviewerLosingItsMessageRecordsNoRound(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Lost review")
	f.ok("start", id)
	worktree := f.worktree(id)
	if err := os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
	f.fact("reviewer_ack_lost", true)
	wantIn(t, f.refused("review", id), "did not get its first message")
	if got := f.header(id); got["review"] != nil {
		t.Fatalf("a round was recorded: %v", got)
	}
}

func TestFinalPollFailureNeedsAReadBeforeRetyping(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Late failure")
	agent := map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 2, "name": "pi"}}
	failed := map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 2, "name": "pi"},
		"first_message": map[string]any{"sent": false}}
	f.fact("get_sequence.json", []any{agent, agent, agent, failed})
	f.fact("read_fails", true)
	f.refused("start", id)
	if len(f.sent("t9")) != 0 {
		t.Errorf("the first message was retyped without reading the terminal: %v", f.sent("t9"))
	}
}

func TestUntypeableAgentRecoversThroughRestart(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeConfig("---\nworker: [\"node\", \"--trace-deprecation\", \"agent.js\"]\n---\n")
	id := f.addTask("Restart to answer")
	f.ok("start", id)
	f.worker(id)
	f.ok("ask", id, "Which?")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "node", "argv": []any{"node", "--trace-deprecation", "agent.js"}}})
	wantIn(t, f.refused("say", id, "This"), "set its status to todo and run shp start")
	// The person fixes the argv, closes the terminal and restarts the task.
	f.writeConfig("---\nworker: [\"env\", \"NODE_OPTIONS=--trace-deprecation\", \"node\", \"agent.js\"]\n---\n")
	f.unset("get.json")
	f.fact("ls.json", map[string]any{"terminals": []any{}})
	f.setStatus(id, "todo")
	f.ok("start", id)
	if got := f.header(id); got["status"] != "needs" {
		t.Fatalf("the open question was lost on restart: %v", got)
	}
	f.worker(id)
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"foreground": map[string]any{"pid": 2, "name": "node", "argv": []any{"node", "agent.js"}}})
	f.ok("say", id, "This")
}

func TestWorkerNeverRecordsItsOwnVerdict(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Own verdict")
	f.ok("start", id)
	_, prompts := f.agentLaunches(id)
	wantIn(t, prompts[0], "Never write, edit or record a review report yourself")
	worktree := f.worktree(id)
	if err := os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
	if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("no header\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := f.refused("review", id)
	wantIn(t, got, "ask the person")
	if strings.Contains(got, "shp reviewed --report") {
		t.Errorf("the worker was told to record a report itself: %s", got)
	}
}

func TestWrapperThatExecsTheAgent(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeConfig("---\nworker: [\"pi-wrapper\"]\n---\n")
	f.fact("wrapper_execs_pi", true)
	id := f.addTask("Wrapped")
	f.ok("start", id)
	f.ok("ask", id, "Which?")
	f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{"address": "t9", "state": "live",
		"labels": map[string]any{"herdr.role": "worker", "herdr.task": id}}}})
	f.ok("say", id, "This")
	if !hasCall(f.calls("hc.log"), "send", "--", "t9", "This") {
		t.Error("the answer did not reach the wrapped agent")
	}
	// Another prompt in front, or another process, is not the agent.
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "argv": []any{"pi-wrapper", "other prompt"},
		"foreground": map[string]any{"pid": 2, "name": "pi", "argv": []any{"pi", "other prompt"}}})
	f.ok("ask", id, "Again?")
	wantIn(t, f.refused("say", id, "That"), "no confirmed agent")
}

func TestRetryNeverTypesIntoANewProcess(t *testing.T) {
	f, id, handoff := startPlanned(t)
	before := f.header(id)
	first := map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 2, "name": "pi"},
		"first_message": map[string]any{"sent": false}}
	other := map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 3, "name": "pi"},
		"first_message": map[string]any{"sent": false}}
	f.fact("get_sequence.json", []any{first, other})
	f.refused(handoff...)
	if len(f.sent("t11")) != 0 {
		t.Errorf("the prompt was typed into another process: %v", f.sent("t11"))
	}
	for _, key := range []string{"stage", "launch_id"} {
		wantField(t, f.header(id), key, before[key])
	}
}

func TestMalformedFinalAckNeverRetypes(t *testing.T) {
	for _, final := range []any{map[string]any{}, map[string]any{"sent": "yes"}} {
		f := newFixture(t)
		f.makeSpace("work")
		id := f.addTask("Malformed final")
		failed := map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 2, "name": "pi"},
			"first_message": map[string]any{"sent": false}}
		last := map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 2, "name": "pi"},
			"first_message": final}
		f.fact("get_sequence.json", []any{failed, failed, failed, failed, last})
		wantIn(t, f.refused("start", id), "malformed")
		if len(f.sent("t9")) != 0 {
			t.Errorf("%v: the prompt was retyped", final)
		}
	}
}

func TestInterruptedRestartKeepsTheQuestion(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Interrupted restart")
	f.ok("start", id)
	f.worker(id)
	f.ok("ask", id, "Which?")
	oldLaunch := fmt.Sprint(f.header(id)["launch_id"])
	f.fact("ls.json", map[string]any{"terminals": []any{}})
	f.setStatus(id, "todo")
	f.fact("app_slow", true)
	restarting := f.startBackground("start", id)
	time.Sleep(500 * time.Millisecond)
	if err := restarting.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	f.waitBackground(restarting)
	f.unset("app_slow")
	got := f.header(id)
	if got["status"] != "todo" || got["launch_id"] != oldLaunch {
		t.Fatalf("interrupted restart left %v", got)
	}
	if !exists(filepath.Join(f.store, "."+id+".launch-"+oldLaunch+".argv.json")) {
		t.Fatal("the old launch's argv went with the interrupted restart")
	}
	f.ok("start", id)
	f.worker(id)
	f.ok("say", id, "This")
}

func TestLateReportAfterFailedDeliveryRecordsNoRound(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Late report")
	f.ok("start", id)
	worktree := f.worktree(id)
	if err := os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
	if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.fact("review_late", true)
	f.fact("reviewer_ack_lost", true)
	f.fact("report_on_kill", true)
	f.refused("review", id)
	if got := f.header(id); got["review"] != nil {
		t.Fatalf("a report published during cleanup recorded a round: %v", got)
	}
}

func TestReviewPromptWithoutChecks(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("No checks")
	f.ok("start", id)
	worktree := f.worktree(id)
	if err := os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
	if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.ok("review", id)
	for _, call := range f.calls("app.log") {
		if len(call) == 3 && strings.Contains(call[2], `"name":"Review"`) {
			var payload struct{ Task string }
			_ = json.Unmarshal([]byte(call[2]), &payload)
			wantIn(t, payload.Task, "git diff main...HEAD\nNo checks configured.\n")
			if strings.Contains(payload.Task, "run as written") {
				t.Error("an empty check list still asks to run commands")
			}
		}
	}
}

func TestChangedProgramUnderTheSamePIDIsRefused(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeConfig("---\nworker: [\"pi-wrapper\"]\n---\n")
	f.fact("wrapper_execs_pi", true)
	id := f.addTask("Changed program")
	f.ok("start", id)
	f.ok("ask", id, "Which?")
	record := fakeTerminal(f.state, "t9")
	record["foreground"] = map[string]any{"pid": 2, "name": "claude", "argv": []any{"claude", "another prompt"}}
	record["labels"] = map[string]any{"herdr.role": "worker", "herdr.task": id}
	record["address"] = "t9"
	f.fact("ls.json", map[string]any{"terminals": []any{record}})
	wantIn(t, f.refused("say", id, "This"), "no confirmed agent")
	if len(f.sent("t9")) != 0 || f.header(id)["status"] != "needs" {
		t.Error("an answer reached a different program")
	}
}

func TestMalformedForegroundPIDIsNoAgent(t *testing.T) {
	for _, pid := range []any{0, 2.5, "2"} {
		f := newFixture(t)
		f.makeSpace("work")
		id := f.addTask("Bad PID")
		f.fact("get.json", map[string]any{"state": "live", "pid": 1, "first_message": map[string]any{"sent": true},
			"foreground": map[string]any{"pid": pid, "name": "pi"}})
		f.refused("start", id)
		if got := f.header(id); got["status"] == "working" && got["pending_launch"] == nil {
			t.Errorf("pid %v confirmed a launch: %v", pid, got)
		}
	}
}

func TestImmediateReportWithLostDeliveryRecordsNoRound(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Immediate report")
	f.ok("start", id)
	worktree := f.worktree(id)
	if err := os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
	if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.fact("review_at_launch", true)
	f.fact("reviewer_ack_lost", true)
	wantIn(t, f.refused("review", id), "did not get its first message")
	if got := f.header(id); got["review"] != nil {
		t.Fatalf("a report beside a lost delivery recorded a round: %v", got)
	}
	f.refused("ready", id, "--summary", "x")
}

func TestEnvWithoutProgramIsRefused(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	next := f.spaceHeader("work")["next"]
	f.refused("add", "Blank", "--space", "work", "--agent", `["env","FLAG=1","  "]`)
	f.writeStore("roles/blank.md", "---\nagent: [\"env\", \"FLAG=1\", \"  \"]\n---\nBlank.\n")
	wantIn(t, f.refused("add", "Blank role", "--space", "work", "--role", "blank"), "no program")
	f.writeConfig("---\nworker: [\"env\", \"FLAG=1\", \"  \"]\n---\n")
	f.refused("add", "Blank worker", "--space", "work")
	if exists(f.taskPath("WORK-1")) || f.spaceHeader("work")["next"] != next {
		t.Error("a blank program created a task or advanced next")
	}
}

func TestSayReadsTheSnapshotFirst(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Snapshot first")
	f.ok("start", id)
	f.worker(id)
	f.ok("ask", id, "Which?")
	f.writeConfig("---\nworker: [\"pi\"]\nreviewer: []\n---\n")
	f.ok("say", id, "This")
}

func TestPythonInspectIsNeverTypedInto(t *testing.T) {
	argv := []any{"env", "A=1", "env", "PYTHONINSPECT=1", "python3", "-m", "agent"}
	front := map[string]any{"pid": 2, "name": "python3", "argv": []any{"python3", "-m", "agent"}}
	f := newFixture(t)
	f.makeSpace("work")
	f.writeConfig("---\nworker: [\"env\", \"PYTHONINSPECT=1\", \"python3\", \"-m\", \"agent\"]\n---\n")
	id := f.addTask("Inspect")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "first_message": map[string]any{"sent": false}, "foreground": front})
	wantIn(t, f.refused("start", id), "PYTHONINSPECT")
	if len(f.sent("t9")) != 0 {
		t.Errorf("the first message was typed into an inspecting python: %v", f.sent("t9"))
	}
	f.unset("get.json")
	f.ok("start", id)
	f.worker(id)
	f.ok("ask", id, "Which?")
	f.setLaunchArgv(id, argv)
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "foreground": front})
	wantIn(t, f.refused("say", id, "print(1)"), "PYTHONINSPECT")
	if len(f.sent("t9")) != 0 || f.header(id)["status"] != "needs" {
		t.Error("an answer was typed into an inspecting python")
	}
}

func TestResumeWithoutArgvNeedsARealPID(t *testing.T) {
	for _, pid := range []any{0, 1, 2.5} {
		f := newFixture(t)
		f.writeConfig(claudeConfig)
		f.makeSpace("work")
		id := f.addTask("Old hc")
		f.setStatus(id, "working")
		worktree := f.worktree(id)
		if err := os.MkdirAll(worktree, 0o755); err != nil {
			t.Fatal(err)
		}
		f.transcript(worktree, "s-worker", "You are the worker for task "+id+" in space work.", time.Hour)
		f.fact("ls.json", map[string]any{"terminals": []any{
			shell("t6", map[string]any{"herdr.role": "worker", "herdr.task": id}),
		}})
		f.fact("claude_pid.json", map[string]any{"pid": pid})
		got := f.shp("", "resume")
		if got.code == 0 {
			t.Errorf("pid %v: resume succeeded: %s", pid, got.stdout)
		}
		if f.header(id)["resumed_session"] != nil {
			t.Errorf("pid %v: an unverified process was recorded as the owner", pid)
		}
		if sent := f.sent("t6"); len(sent) > 1 {
			t.Errorf("pid %v: the restart message was sent: %q", pid, sent)
		}
	}
}

func TestReportBesideAnUnknownReviewerStateRecordsNoRound(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Unknown state")
	f.ok("start", id)
	worktree := f.worktree(id)
	if err := os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
	if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.fact("review_at_launch", true)
	f.fact("reviewer_then_empty", true)
	wantIn(t, f.refused("review", id), "unknown state")
	if got := f.header(id); got["review"] != nil {
		t.Fatalf("a round was recorded: %v", got)
	}
}

func TestWrappedPiTitleRewriteAndProgramSwitch(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeConfig("---\nworker: [\"pi-wrapper\"]\n---\n")
	f.fact("wrapper_execs_pi", true)
	id := f.addTask("Title rewrite")
	f.ok("start", id)
	f.ok("ask", id, "Which?")
	record := fakeTerminal(f.state, "t9")
	record["address"] = "t9"
	record["labels"] = map[string]any{"herdr.role": "worker", "herdr.task": id}
	front := record["foreground"].(map[string]any)
	prompt := front["argv"].([]string)[1]
	record["foreground"] = map[string]any{"pid": 2, "name": "pi", "argv": []any{"pi"}}
	f.fact("ls.json", map[string]any{"terminals": []any{record}})
	f.ok("say", id, "This")
	f.ok("ask", id, "Again?")
	record["foreground"] = map[string]any{"pid": 2, "name": "claude", "argv": []any{"claude", prompt}}
	f.fact("ls.json", map[string]any{"terminals": []any{record}})
	wantIn(t, f.refused("say", id, "That"), "no confirmed agent")
}

func TestResumeIgnoresUnrelatedConfigTrouble(t *testing.T) {
	f := newFixture(t)
	f.writeConfig(claudeConfig)
	f.makeSpace("work")
	id := f.addTask("Unrelated config")
	f.ok("start", id)
	_, prompts := f.agentLaunches(id)
	firstLine, _, _ := strings.Cut(prompts[0], "\n")
	f.transcript(f.worktree(id), "s-worker", firstLine+"\n", time.Hour)
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t9", map[string]any{"herdr.role": "worker", "herdr.task": id}),
	}})
	f.writeConfig(claudeConfig[:len(claudeConfig)-4] + "reviewer: []\n---\n")
	wantIn(t, f.ok("resume"), "resumed session s-worker in t9")
}

func TestPythonInspectShebangScript(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	script := filepath.Join(f.bin, "myagent")
	if err := os.WriteFile(script, []byte("#!/usr/bin/env python3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.writeConfig("---\nworker: [\"env\", \"PYTHONINSPECT=1\", \"myagent\"]\n---\n")
	id := f.addTask("Inspecting shebang")
	front := map[string]any{"pid": 2, "name": "python3", "argv": []any{"python3", script}}
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "first_message": map[string]any{"sent": false}, "foreground": front})
	wantIn(t, f.refused("start", id), "PYTHONINSPECT")
	if len(f.sent("t9")) != 0 {
		t.Errorf("the first message was typed: %v", f.sent("t9"))
	}
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "first_message": map[string]any{"sent": true}, "foreground": front})
	f.ok("start", id)
	f.worker(id)
	f.ok("ask", id, "Which?")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "foreground": front})
	wantIn(t, f.refused("say", id, "print(1)"), "PYTHONINSPECT")
	if len(f.sent("t9")) != 0 || f.header(id)["status"] != "needs" {
		t.Error("an answer was typed into an inspecting python")
	}
}

func TestPiNodeScriptSetsItsTitle(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	if err := os.WriteFile(filepath.Join(f.bin, "pi"), []byte("#!/usr/bin/env node\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.fact("node_then_pi", true)
	id := f.addTask("Node then pi")
	f.ok("start", id)
	if got := f.header(id); fmt.Sprint(got["agent_program"]) != "node" {
		t.Fatalf("delivery pinned %v", got["agent_program"])
	}
	f.ok("ask", id, "Which?")
	f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{"address": "t9", "state": "live",
		"labels": map[string]any{"herdr.role": "worker", "herdr.task": id}}}})
	f.ok("say", id, "This")
	// Another program at that PID is still refused.
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 2, "name": "claude", "argv": []any{"claude"}}})
	f.ok("ask", id, "Again?")
	wantIn(t, f.refused("say", id, "That"), "no confirmed agent")
}

func TestUnsettledLaunchArgvIsPrunedOnRestart(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Lost restart")
	f.ok("start", id)
	f.fact("ls.json", map[string]any{"terminals": []any{}})
	f.setStatus(id, "todo")
	f.fact("lost_reply", true)
	f.refused("start", id)
	f.unset("lost_reply")
	snapshots := func() []string {
		paths, _ := filepath.Glob(filepath.Join(f.store, "."+id+".launch-*.argv.json"))
		return paths
	}
	if len(snapshots()) < 2 {
		t.Fatalf("expected the old and the unsettled launch's argv: %v", snapshots())
	}
	// The person checks Herdr and clears the markers, as the refusal says.
	f.setHeader(id, map[string]any{"pending_launch": nil, "uncertain": nil, "status": "todo"})
	f.ok("start", id)
	if got := snapshots(); len(got) != 1 {
		t.Fatalf("a confirmed restart kept stale argv: %v", got)
	}
	f.ok("done", id)
	if got := snapshots(); len(got) != 0 {
		t.Fatalf("done kept argv: %v", got)
	}
}

func TestTerminalScriptPathsAreNeverTypedInto(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	for _, agent := range []string{`["python3","/dev/stdin"]`, `["python3","-u","/dev/tty"]`, `["node","/proc/self/fd/0"]`} {
		wantIn(t, f.refused("add", "Stdin", "--space", "work", "--agent", agent), "stdin")
	}
	argv := []any{"python3", "/dev/stdin"}
	id := f.addTask("Waiting", "--agent", `["python3","agent.py"]`)
	f.ok("start", id)
	f.worker(id)
	f.ok("ask", id, "Which?")
	f.setLaunchArgv(id, argv)
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 2, "name": "python3", "argv": argv}})
	wantIn(t, f.refused("say", id, "print(1)"), "from the terminal")
	if len(f.sent("t9")) != 0 || f.header(id)["status"] != "needs" {
		t.Error("an answer was typed into python reading the terminal")
	}
}

func TestFIFOGuideIsRefusedPromptly(t *testing.T) {
	for _, path := range []string{"roles/worker.md", "workflows/pipe.md"} {
		f := newFixture(t)
		f.makeSpace("work")
		fifo := filepath.Join(f.store, path)
		if err := os.MkdirAll(filepath.Dir(fifo), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(fifo, 0o644); err != nil {
			t.Fatal(err)
		}
		args := []string{"add", "Piped", "--space", "work"}
		if strings.HasPrefix(path, "workflows/") {
			args = append(args, "--workflow", "pipe")
		}
		wantIn(t, f.refused(args...), "is not a regular file")
		if exists(f.taskPath("WORK-1")) || f.spaceHeader("work")["next"] != float64(1) && f.spaceHeader("work")["next"] != nil {
			t.Errorf("%s: a FIFO guide consumed a task id: %v", path, f.spaceHeader("work")["next"])
		}
	}
}

func TestWrappedReviewerKeepsItsIdentityWhileWorking(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeConfig("---\nworker: [\"pi\"]\nreviewer: [\"pi-wrapper\"]\n---\n")
	id := f.addTask("Wrapped reviewer")
	f.ok("start", id)
	worktree := f.worktree(id)
	if err := os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
	if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.fact("wrapper_execs_pi", true)
	f.fact("title_rewrite", true)
	f.fact("review_late", true)
	f.ok("review", id)
	wantField(t, f.header(id), "review", float64(1))
}

func TestTerminalPathSpellingsAndSymlinks(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	wantIn(t, f.refused("add", "Stdin", "--space", "work", "--agent", `["python3","/./dev/stdin"]`), "stdin")
	// A tracked symlink to the terminal, found from the worktree.
	if err := os.MkdirAll(filepath.Join(f.repo, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/stdin", filepath.Join(f.repo, "tools", "in")); err != nil {
		t.Fatal(err)
	}
	f.gitAt(f.repo, "add", "tools/in")
	f.gitAt(f.repo, "commit", "-qm", "link")
	argv := []any{"python3", "tools/in"}
	id := f.addTask("Linked", "--agent", `["python3","tools/in"]`)
	f.ok("start", id)
	f.worker(id)
	f.ok("ask", id, "Which?")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 2, "name": "python3", "argv": argv}})
	wantIn(t, f.refused("say", id, "print(1)"), "from the terminal")
	if len(f.sent("t9")) != 0 || f.header(id)["status"] != "needs" {
		t.Error("an answer was typed into python reading the terminal")
	}
}

func TestReportDuringAFailingPollRecordsNoRound(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Failing poll")
	f.ok("start", id)
	worktree := f.worktree(id)
	if err := os.WriteFile(filepath.Join(worktree, "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "-qm", "x")
	if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.fact("review_late", true)
	f.fact("reviewer_fail_then_quiet", true)
	wantIn(t, f.refused("review", id), "did not get its first message")
	if got := f.header(id); got["review"] != nil {
		t.Fatalf("a round was recorded: %v", got)
	}
}

func TestDoneAndAReopenDoNotRace(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Done then reopened")
	f.ok("start", id)
	f.fact("ls.json", map[string]any{"terminals": []any{}})
	f.fact("ls_slow", true)
	finishing := f.startBackground("done", id)
	time.Sleep(700 * time.Millisecond)
	// Meanwhile neither a reopen nor a start can begin until its cleanup ends.
	wantIn(t, f.refused("reopen", id), "in progress")
	if got := f.waitBackground(finishing); got.code != 0 {
		t.Fatalf("done: %+v", got)
	}
	f.unset("ls_slow")
	f.ok("reopen", id) // starts it again
	current := filepath.Join(f.store, "."+id+".launch-"+fmt.Sprint(f.header(id)["launch_id"])+".argv.json")
	if !exists(current) {
		t.Error("the reopened launch lost its argv")
	}
	f.worker(id)
	f.ok("ask", id, "Which?")
	f.ok("say", id, "This")
}

func TestStandaloneRoleChangeTakesItsOwnStage(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/planner.md", "Plan it.\n")
	f.writeStore("roles/builder.md", "Build it.\n")
	id := f.addTask("Changed role", "--role", "planner")
	f.ok("start", id)
	f.fact("ls.json", map[string]any{"terminals": []any{}})
	f.setHeader(id, map[string]any{"role": "builder", "status": "todo"})
	f.ok("start", id)
	if got := f.header(id); got["role"] != "builder" || got["stage"] != "builder" {
		t.Fatalf("the restart kept the old role's stage: %v", got)
	}
}

func TestManualRecoveryNamedOnlyForOrdinaryTasks(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/solo.md", "Solo it.\n")
	plain := f.addTask("Plain")
	solo := f.addTask("Solo", "--role", "solo")
	f.ok("start", plain)
	f.ok("start", solo)
	_, plainPrompts := f.agentLaunches(plain)
	_, soloPrompts := f.agentLaunches(solo)
	wantIn(t, plainPrompts[0], "Only the person records one by hand, with shp reviewed.")
	wantIn(t, soloPrompts[0], "Never write, edit or record a review report yourself")
	if strings.Contains(soloPrompts[0], "shp reviewed") {
		t.Error("a role's prompt offers manual verdicts")
	}
}

func TestHandoffDuringDoneLeavesNothing(t *testing.T) {
	f, id, handoff := startPlanned(t)
	f.fact("ls.json", map[string]any{"terminals": []any{}})
	f.fact("ls_slow", true)
	finishing := f.startBackground("done", id)
	time.Sleep(700 * time.Millisecond)
	f.refused(handoff...)
	if got := f.waitBackground(finishing); got.code != 0 {
		t.Fatalf("done: %+v", got)
	}
	if got := f.header(id); got["status"] != "done" {
		t.Fatalf("status %v", got["status"])
	}
	if paths, _ := filepath.Glob(filepath.Join(f.store, "."+id+".launch-*.argv.json")); len(paths) != 0 {
		t.Errorf("argv left behind: %v", paths)
	}
}

func TestEnvChdirInterpreterIsNotTypedInto(t *testing.T) {
	argv := []any{"env", "-C", "/dev", "python3", "tty"}
	front := map[string]any{"pid": 2, "name": "python3", "argv": []any{"python3", "tty"}}
	f := newFixture(t)
	f.makeSpace("work")
	f.writeConfig("---\nworker: [\"env\", \"-C\", \"/dev\", \"python3\", \"tty\"]\n---\n")
	id := f.addTask("Chdir")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "first_message": map[string]any{"sent": false}, "foreground": front})
	wantIn(t, f.refused("start", id), "another folder")
	if len(f.sent("t9")) != 0 {
		t.Errorf("the first message was typed: %v", f.sent("t9"))
	}
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "first_message": map[string]any{"sent": true}, "foreground": front})
	f.ok("start", id)
	f.worker(id)
	f.ok("ask", id, "Which?")
	f.setLaunchArgv(id, argv)
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "foreground": front})
	wantIn(t, f.refused("say", id, "print(1)"), "another folder")
	if len(f.sent("t9")) != 0 || f.header(id)["status"] != "needs" {
		t.Error("an answer was typed")
	}
}

func TestAgentFlagKeepsBlankArguments(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Blank arg", "--agent", `["pi","--prefix",""]`)
	f.ok("start", id)
	names, _ := f.agentLaunches(id)
	if len(names) == 0 {
		t.Fatal("no launch")
	}
	var payload struct{ Argv []string }
	for _, call := range f.calls("app.log") {
		if isLaunch(call) {
			_ = json.Unmarshal([]byte(call[2]), &payload)
		}
	}
	if !slices.Equal(payload.Argv, []string{"pi", "--prefix", ""}) {
		t.Errorf("launch argv %q", payload.Argv)
	}
	f.refused("add", "Blank program", "--space", "work", "--agent", `["  ","x"]`)
}

func TestFIFOHandoffFilesAreRefused(t *testing.T) {
	f, id, handoff := startPlanned(t)
	fifo := filepath.Join(f.state, "pipe.md")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatal(err)
	}
	args := append(slices.Clone(handoff[:len(handoff)-1]), fifo)
	wantIn(t, f.refused(args...), "is not a regular file")
	f.ok(handoff...)
	saved := filepath.Join(f.store, "spaces", "work", id+".handoff-planner.md")
	if err := os.Remove(saved); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(saved, 0o644); err != nil {
		t.Fatal(err)
	}
	f.fact("ls.json", map[string]any{"terminals": []any{}})
	f.setHeader(id, map[string]any{"status": "todo"})
	wantIn(t, f.refused("start", id), "is not a regular file")
}

func TestDoneDuringWorktreeCreationLaunchesNothing(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Cancelled early")
	// git runs this as it checks out the new worktree.
	hook := filepath.Join(f.repo, ".git", "hooks", "post-checkout")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\n[ -e '"+filepath.Join(f.state, "git_slow")+"' ] && sleep 2\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.fact("git_slow", true)
	starting := f.startBackground("start", id)
	time.Sleep(700 * time.Millisecond)
	f.ok("done", id)
	f.unset("git_slow")
	if got := f.waitBackground(starting); got.code == 0 {
		t.Fatalf("start went on: %+v", got)
	}
	if countLaunches(f.calls("app.log")) != 0 {
		t.Error("a worker was launched for a task marked done")
	}
	wantField(t, f.header(id), "status", "done")
}

func TestAdoptedInvocationMustBeTypeSafe(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeConfig("---\nworker: [\"python3\", \"agent.py\"]\n---\n")
	id := f.addTask("Adopted inspect")
	f.setStatus(id, "working")
	f.worker(id)
	f.ok("ask", id, "Which?")
	prompt := "Work on " + id + " please."
	invocation := []any{"python3", "-i", "agent.py", prompt}
	f.fact("get.json", map[string]any{"state": "live", "pid": 1,
		"argv":       append([]any{"/usr/bin/bash", "-ic", "x", "/usr/bin/bash"}, invocation...),
		"foreground": map[string]any{"pid": 2, "name": "python3", "argv": invocation}})
	wantIn(t, f.refused("say", id, "print(1)"), "script comes first")
	if len(f.sent("t9")) != 0 || f.header(id)["status"] != "needs" {
		t.Error("an answer was typed into an interactive python")
	}
}

func TestParentStepsInScriptPathsAreRefused(t *testing.T) {
	for _, script := range []string{"/var/run/../dev/stdin", "tools/../../dev/stdin"} {
		f := newFixture(t)
		f.makeSpace("work")
		argv := []any{"python3", script}
		id := f.addTask("Parent step", "--agent", `["python3","agent.py"]`)
		f.ok("start", id)
		f.worker(id)
		f.ok("ask", id, "Which?")
		f.setLaunchArgv(id, argv)
		f.fact("get.json", map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 2, "name": "python3", "argv": argv}})
		wantIn(t, f.refused("say", id, "print(1)"), "from the terminal")
		if len(f.sent("t9")) != 0 || f.header(id)["status"] != "needs" {
			t.Errorf("%s: an answer was typed", script)
		}
	}
}

func TestReopenWithAMissingRoleChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	f.writeStore("roles/solo.md", "Solo it.\n")
	id := f.addTask("Gone role", "--role", "solo")
	f.ok("start", id)
	f.fact("ls.json", map[string]any{"terminals": []any{}})
	f.setHeader(id, map[string]any{"reviewed_commit": "abc1234"})
	f.ok("done", id)
	if err := os.RemoveAll(f.worktree(id)); err != nil {
		t.Fatal(err)
	}
	f.gitAt(f.repo, "worktree", "prune")
	f.gitAt(f.repo, "branch", "-D", fmt.Sprint(f.header(id)["branch"]))
	before := f.header(id)
	worktrees := f.gitAt(f.repo, "worktree", "list")
	if err := os.Remove(filepath.Join(f.store, "roles", "solo.md")); err != nil {
		t.Fatal(err)
	}
	f.refused("reopen", id)
	after := f.header(id)
	for _, key := range []string{"status", "branch", "worktree", "reviewed_commit"} {
		if fmt.Sprint(after[key]) != fmt.Sprint(before[key]) {
			t.Errorf("%s changed: %v -> %v", key, before[key], after[key])
		}
	}
	if got := f.gitAt(f.repo, "worktree", "list"); got != worktrees {
		t.Errorf("worktrees changed:\n%s\n%s", worktrees, got)
	}
}

func TestMalformedForegroundArgvIsNoAgent(t *testing.T) {
	for _, argv := range []any{[]any{"claude", "--resume", "other", nil}, []any{}, nil} {
		f := newFixture(t)
		f.makeSpace("work")
		f.writeConfig("---\nworker: [\"claude\"]\n---\n")
		id := f.addTask("Malformed argv")
		f.ok("start", id)
		f.worker(id)
		f.ok("ask", id, "Which?")
		f.fact("get.json", map[string]any{"state": "live", "pid": 1, "status": map[string]any{"app": "claude-code"},
			"foreground": map[string]any{"pid": 2, "name": "claude", "argv": argv}})
		wantIn(t, f.refused("say", id, "Use tests"), "no confirmed agent")
		if len(f.sent("t9")) != 0 || f.header(id)["status"] != "needs" {
			t.Errorf("argv %v: an answer was sent or the ask closed", argv)
		}
	}
	// An older hc that leaves argv out still identifies the agent by name.
	f := newFixture(t)
	f.makeSpace("work")
	f.writeConfig("---\nworker: [\"claude\"]\n---\n")
	id := f.addTask("No argv")
	f.ok("start", id)
	f.worker(id)
	f.ok("ask", id, "Which?")
	f.fact("get.json", map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 2, "name": "claude"}})
	f.ok("say", id, "Use tests")
}

func TestAdoptedProgramOnlyWorkerAnswersByItsLaunchRecord(t *testing.T) {
	answer := func(t *testing.T, record, front []any) (*fixture, string, result) {
		f := newFixture(t)
		f.makeSpace("work")
		f.writeTask("WORK-1", "---\nid: WORK-1\ntitle: Adopted\nstatus: working\nbranch: task/1-adopted\nworktree: ~/.herdr/worktrees/work/task-1-adopted\nagent: [\"node\"]\n---\nAdopted.\n")
		if err := os.MkdirAll(filepath.Join(f.home, ".herdr", "worktrees", "work", "task-1-adopted"), 0o755); err != nil {
			t.Fatal(err)
		}
		f.ok("ask", "WORK-1", "Which?")
		reply := map[string]any{"address": "t5", "state": "live", "pid": 1,
			"argv":       append([]any{"/usr/bin/bash", "-ic", "x", "/usr/bin/bash"}, record...),
			"foreground": map[string]any{"pid": 2, "name": "node", "argv": front},
			"labels":     map[string]any{"herdr.role": "worker", "herdr.task": "WORK-1"}}
		f.fact("ls.json", map[string]any{"terminals": []any{reply}})
		return f, "WORK-1", f.shp("", "say", "WORK-1", "Use tests")
	}
	prompt := "Work on WORK-1 in space work."
	whole := []any{"node", "agent.js", prompt}
	f, id, got := answer(t, whole, whole)
	if got.code != 0 || !hasCall(f.calls("hc.log"), "send", "--", "t5", "Use tests") {
		t.Fatalf("the adopted node worker was not answered: %+v", got)
	}
	wantField(t, f.header(id), "status", "working")
	for name, c := range map[string]struct {
		record, front []any
		want          string
	}{
		"bare interpreter":  {[]any{"node", prompt}, []any{"node", prompt}, "script comes first"},
		"unsafe option":     {[]any{"node", "-i", "agent.js", prompt}, []any{"node", "-i", "agent.js", prompt}, "script comes first"},
		"mismatched record": {[]any{"node", "other.js", prompt}, whole, "put its whole command in the task's agent field"},
	} {
		f, id, got := answer(t, c.record, c.front)
		if got.code == 0 || !strings.Contains(got.stderr, c.want) {
			t.Errorf("%s: %+v", name, got)
		}
		if len(f.sent("t5")) != 0 || f.header(id)["status"] != "needs" {
			t.Errorf("%s: an answer was sent or the ask closed", name)
		}
	}
}

func TestFailedReopenKeepsItsFreshCheckoutForTheRetry(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Reopen twice")
	f.ok("start", id)
	f.fact("ls.json", map[string]any{"terminals": []any{}})
	f.ok("done", id)
	if err := os.RemoveAll(f.worktree(id)); err != nil {
		t.Fatal(err)
	}
	f.gitAt(f.repo, "worktree", "prune")
	f.gitAt(f.repo, "branch", "-D", fmt.Sprint(f.header(id)["branch"]))
	f.fact("app_fails", true)
	f.refused("reopen", id)
	f.unset("app_fails")
	header := f.header(id)
	wantField(t, header, "status", "done")
	fresh := fmt.Sprint(header["worktree"])
	if !strings.HasSuffix(fresh, "-2") || !exists(f.worktree(id)) {
		t.Fatalf("the fresh checkout is not the task's: %v", header)
	}
	f.ok("reopen", id)
	if got := fmt.Sprint(f.header(id)["worktree"]); got != fresh {
		t.Errorf("the retry took another checkout: %s, not %s", got, fresh)
	}
	if list := f.gitAt(f.repo, "worktree", "list"); strings.Count(list, "\n") != 2 || strings.Contains(list, "-3") {
		t.Errorf("checkouts after the retry:\n%s", list)
	}
}

func TestFinishedReviewerIsNotKilled(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id, _ := f.working("Finished reviewer")
	f.report(0, 0, 0)
	f.fact("review_never", true)
	f.fact("get.json", map[string]any{"state": "finished"})
	wantIn(t, f.refused("review", id), "ended without writing")
	if hasCall(f.calls("hc.log"), "kill", "t10") {
		t.Error("shp tried to stop a reviewer whose terminal had finished")
	}
}

func TestStepTabsDoNotTakeFocus(t *testing.T) {
	f, _, handoff := startPlanned(t)
	f.ok(handoff...)
	for _, call := range f.calls("app.log") {
		if len(call) == 3 && call[1] == "tab.new" && strings.Contains(call[2], `"argv"`) && !strings.Contains(call[2], `"focus":false`) {
			t.Errorf("a step tab takes focus: %s", call[2])
		}
	}
}
