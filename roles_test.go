package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLoadRoleAndWorkflow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	write := func(rel, text string) {
		p := filepath.Join(home, ".herdr", "simple", rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("roles/planner.md", "---\nagent: [\"pi\", \"--model\", \"plan\"]\n---\nPlan {{id}}.\n")
	r, err := loadRole("planner", true)
	if err != nil || strings.TrimSpace(r.body) != "Plan {{id}}." || len(r.agent) != 3 {
		t.Fatalf("planner role: %+v, %v", r, err)
	}
	if _, err := loadRole("../etc", true); err == nil {
		t.Error("path traversal role name accepted")
	}
	if _, err := loadRole("missing", true); err == nil || !strings.Contains(err.Error(), "no such role") {
		t.Errorf("missing role: %v", err)
	}
	// A local file shadows the embedded worker guide.
	write("roles/worker.md", "Local worker.\n")
	if r, err := loadRole("worker", true); err != nil || r.body != "Local worker.\n" {
		t.Fatalf("worker shadow: %+v, %v", r, err)
	}
	write("workflows/plan-build.md", "---\nsteps: [\"planner\", \"worker\"]\nmode: separate\n---\n")
	if wf, err := loadWorkflow("plan-build"); err != nil || wf.mode != "separate" || len(wf.steps) != 2 {
		t.Fatalf("workflow: %+v, %v", wf, err)
	}
	write("workflows/bad.md", "---\nsteps: [\"planner\", \"ghost\"]\n---\n")
	if _, err := loadWorkflow("bad"); err == nil {
		t.Error("workflow with unknown step accepted")
	}
	write("workflows/dup.md", "---\nsteps: [\"planner\", \"planner\"]\n---\n")
	if _, err := loadWorkflow("dup"); err == nil {
		t.Error("duplicate step accepted")
	}
	if _, err := loadWorkflow("nope"); err == nil {
		t.Error("missing workflow accepted")
	}
}

func TestSingleAndSeparateWorkflows(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	roles := filepath.Join(f.store, "roles")
	wfs := filepath.Join(f.store, "workflows")
	if err := os.MkdirAll(roles, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wfs, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(roles, "planner.md"), []byte("---\nagent: [\"plan-agent\"]\n---\nFIRST-STEP-PLAN {{id}}\n"), 0o644)
	os.WriteFile(filepath.Join(roles, "builder.md"), []byte("SECOND-STEP-BUILD {{id}}\n"), 0o644)
	os.WriteFile(filepath.Join(wfs, "one.md"), []byte("---\nsteps: [\"planner\", \"builder\"]\nmode: single\n---\n"), 0o644)
	os.WriteFile(filepath.Join(wfs, "two.md"), []byte("---\nsteps: [\"planner\", \"builder\"]\nmode: separate\n---\n"), 0o644)

	if got := f.refused("add", "X", "--space", "work", "--role", "ghost"); !strings.Contains(got, "no such role") {
		t.Errorf("bad --role: %s", got)
	}
	if got := f.refused("add", "X", "--space", "work", "--workflow", "two", "--agent", `["x"]`); !strings.Contains(got, "ambiguous") {
		t.Errorf("--agent with separate: %s", got)
	}
	if got := f.refused("add", "X", "--space", "work", "--role", "planner", "--workflow", "one"); !strings.Contains(got, "ambiguous") {
		t.Errorf("--role with --workflow: %s", got)
	}

	// Single: one launch, both steps in order, lifecycle intact.
	id := f.addTask("Single flow", "--workflow", "one")
	f.ok("start", id)
	apps := f.calls("app.log")
	launches := 0
	for _, call := range apps {
		if len(call) > 1 && call[1] == "space.new" && strings.Contains(strings.Join(call, " "), "FIRST-STEP-PLAN") {
			launches++
			joined := strings.Join(call, " ")
			if strings.Index(joined, "FIRST-STEP-PLAN") > strings.Index(joined, "SECOND-STEP-BUILD") {
				t.Error("single workflow steps out of order")
			}
			if !strings.Contains(joined, "shp review") || !strings.Contains(joined, "You are the worker for task") {
				t.Errorf("single prompt lost lifecycle contract: %s", joined)
			}
		}
	}
	if launches != 1 || countLaunches(apps) != 1 {
		t.Errorf("single workflow must start exactly one worker: %v", apps)
	}
	wantField(t, f.launch(), "argv", []any{"plan-agent"})
	if got := f.header(id); got["workflow"] != "one" {
		t.Errorf("header workflow: %v", got)
	}
	if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\nClean.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantIn(t, f.refused("review", id), "through \"builder\"")
	f.ok("status", id, "--stage", "builder", "--launch", fmt.Sprint(f.header(id)["launch_id"]))
	f.ok("review", id)
	f.ok("status", id, "--step", "STOPPED: keep this open")
	for _, cmd := range []string{"review", "ready"} {
		if got := f.refused(cmd, id); !strings.Contains(got, "paused") {
			t.Errorf("single workflow %s while paused: %s", cmd, got)
		}
	}

	// Standalone --role: its prompt and agent reach the launch.
	os.WriteFile(filepath.Join(roles, "solo.md"), []byte("---\nagent: [\"solo-agent\"]\n---\nSOLO-ROLE {{id}}\n"), 0o644)
	idSolo := f.addTask("Solo role", "--role", "solo", "--agent", `["override-agent"]`)
	f.ok("start", idSolo)
	found := false
	for _, call := range f.calls("app.log") {
		joined := strings.Join(call, " ")
		if strings.Contains(joined, "SOLO-ROLE") && strings.Contains(joined, "override-agent") {
			found = true
		}
	}
	if !found {
		t.Errorf("standalone role not launched with its prompt/agent: %v", f.calls("app.log"))
	}

	// Separate: first step launches, handoff launches the second, then
	// a final handoff runs the usual review.
	id2 := f.addTask("Separate flow", "--workflow", "two")
	f.ok("start", id2)
	if got := f.header(id2); got["stage"] != "planner" {
		t.Fatalf("stage after start: %v", got)
	}
	plan := filepath.Join(f.state, "plan.md")
	os.WriteFile(plan, []byte("the plan\n"), 0o644)
	if got := f.refused("handoff", id2, "--stage", "builder", "--launch", "x", "--file", plan); !strings.Contains(got, "stale") {
		t.Errorf("wrong-stage handoff: %s", got)
	}
	plannerLaunch := fmt.Sprint(f.header(id2)["launch_id"])
	transition := []string{"handoff", id2, "--stage", "planner", "--launch", plannerLaunch, "--file", plan}
	f.fact("successor_exits", true)
	if got := f.refused(transition...); !strings.Contains(got, "exited right after launch") {
		t.Errorf("exit during launch: %s", got)
	}
	if got := f.header(id2); got["stage"] != "planner" || got["launch_id"] != plannerLaunch {
		t.Fatalf("failed delivery changed owner: %v", got)
	}
	if len(f.sent("t11")) != 0 {
		t.Fatal("shp typed into the successor instead of using native delivery")
	}
	if err := os.Remove(filepath.Join(f.state, "successor_exits")); err != nil {
		t.Fatal(err)
	}
	f.ok(transition...)
	if got := f.header(id2); got["stage"] != "builder" {
		t.Fatalf("stage after handoff: %v", got)
	}
	builderLaunch := fmt.Sprint(f.header(id2)["launch_id"])
	if got := f.refused("handoff", id2, "--stage", "builder", "--launch", plannerLaunch, "--file", plan); !strings.Contains(got, "stale handoff") {
		t.Errorf("old launch ID accepted: %s", got)
	}
	names, prompts := f.agentLaunches(id2)
	// The first Builder is the attempt whose fake terminal exited before
	// acknowledging its prompt; the second is the successful retry.
	if !slices.Equal(names, []string{"Chat", "Builder", "Builder"}) {
		t.Fatalf("launches before review: %v", names)
	}
	if prompts[1] == prompts[2] || !strings.Contains(prompts[2], "Launch: "+builderLaunch) {
		t.Errorf("retry is not a fresh launch: %q", prompts[2])
	}
	delivered := prompts[2]
	var builderArgv []string
	if got := fact(f.state, "argv-t11"); got != nil {
		builderArgv, _ = asStrings(got)
	}
	if fmt.Sprint(builderArgv) != "[pi]" {
		t.Errorf("builder argv: %v", builderArgv)
	}
	for _, want := range []string{"You are the builder for task " + id2, id2 + ".handoff-planner.md", "SECOND-STEP-BUILD " + id2,
		"shp retire " + id2 + " planner " + builderLaunch, "--stage builder --launch " + builderLaunch} {
		if !strings.Contains(delivered, want) {
			t.Errorf("builder did not receive %q: %s", want, delivered)
		}
	}
	f.fact("ls.json", map[string]any{"terminals": []any{
		map[string]any{"address": "t9", "state": "live", "labels": map[string]string{"herdr.task": id2, "herdr.stage": "planner", "herdr.launch": plannerLaunch}},
		map[string]any{"address": "t11", "state": "live", "pid": 1, "foreground": map[string]any{"pid": 2, "name": "pi"}, "labels": map[string]string{"herdr.task": id2, "herdr.stage": "builder", "herdr.launch": builderLaunch}},
	}})
	f.fact("track_kills", true)
	for _, call := range [][]string{
		{"label", "t9", "herdr.task=" + id2, "herdr.role=planner", "herdr.stage=planner", "herdr.launch=" + plannerLaunch},
		{"label", "t11", "herdr.task=" + id2, "herdr.role=builder", "herdr.stage=builder", "herdr.launch=" + builderLaunch},
	} {
		if !hasCall(f.calls("hc.log"), call...) {
			t.Errorf("missing launch labels: %v", call)
		}
	}
	f.ok("status", id2, "--step", "PAUSED: before retirement")
	if got := f.refused("retire", id2, "planner", builderLaunch); !strings.Contains(got, "paused") {
		t.Errorf("retirement while paused: %s", got)
	}
	if hasCall(f.calls("hc.log"), "kill", "t9") {
		t.Fatal("retirement killed the planner while paused")
	}
	f.ok("status", id2, "--step", "Resumed")
	f.ok("retire", id2, "planner", builderLaunch)
	if !hasCall(f.calls("hc.log"), "kill", "t9") {
		t.Fatalf("retirement did not target the planner")
	}
	f.ok("ask", id2, "--launch", builderLaunch, "Which proof?")
	for _, reply := range []map[string]any{
		shell("t11", nil),
		{"state": "live"},
		{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 2, "name": "vim"}},
	} {
		f.fact("get.json", reply)
		if got := f.refused("say", id2, "Use the checks"); !strings.Contains(got, "shp resume") {
			t.Errorf("message to a non-agent: %s", got)
		}
	}
	if got := f.header(id2); got["status"] != "needs" || len(f.sent("t11")) != 0 {
		t.Fatalf("bare shell received answer or lost ask: %v", got)
	}
	if err := os.Remove(filepath.Join(f.state, "get.json")); err != nil {
		t.Fatal(err)
	}
	f.ok("say", id2, "Use the checks")
	if !hasCall(f.calls("hc.log"), "send", "--", "t11", "Use the checks") {
		t.Error("answer did not reach the current launch")
	}
	if got := f.refused("ready", id2); !strings.Contains(got, "finish the steps") {
		t.Errorf("ready before review: %s", got)
	}
	// The builder commits, then hands off; no step is left, so review runs.
	worktree, _ := f.header(id2)["worktree"].(string)
	worktree = strings.Replace(worktree, "~", f.home, 1)
	os.WriteFile(filepath.Join(worktree, "change.txt"), []byte("built\n"), 0o644)
	f.gitAt(worktree, "add", ".")
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "built")
	factReport := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	factReport("---\nblocker: 0\nmajor: 1\nminor: 0\n---\nMajor: add a verification note.\n")
	build := filepath.Join(f.state, "build.md")
	os.WriteFile(build, []byte("built it\n"), 0o644)
	f.writeConfig("---\nrounds: 0\n---\n")
	final := []string{"handoff", id2, "--stage", "builder", "--launch", builderLaunch, "--file", build}
	if got := f.refused(final...); !strings.Contains(got, "limit") {
		t.Errorf("final handoff without authorization: %s", got)
	}
	f.ok(append(final, "--again")...)
	if got := f.header(id2); got["review"] != float64(1) {
		t.Errorf("final handoff did not run review: %v", got)
	}
	names, prompts = f.agentLaunches(id2)
	if !slices.Equal(names, []string{"Chat", "Builder", "Builder", "Review"}) {
		t.Fatalf("launches after review: %v", names)
	}
	wantIn(t, prompts[3], id2+".handoff-builder.md")
	if !strings.HasSuffix(prompts[3], "Then stop.") {
		t.Errorf("reviewer instructions do not end with stop: %s", prompts[3])
	}
	if got := f.refused("handoff", id2, "--stage", "builder", "--launch", builderLaunch, "--file", build); !strings.Contains(got, "already completed") {
		t.Errorf("repeated final handoff: %s", got)
	}
	if got := f.refused("ready", id2); !strings.Contains(got, "findings to fix") {
		t.Errorf("blocking review allowed ready: %s", got)
	}
	// Lose the builder terminal and relaunch the saved stage, not planning.
	f.fact("ls.json", map[string]any{"terminals": []any{}})
	f.setStatus(id2, "todo")
	f.ok("start", id2)
	if got := f.header(id2); got["stage"] != "builder" || got["launch_id"] == builderLaunch {
		t.Fatalf("wrong restart state: %v", got)
	}
	launchCalls := f.calls("app.log")
	var restarted string
	for _, call := range launchCalls {
		if isLaunch(call) {
			restarted = call[2]
		}
	}
	for _, want := range []string{id2 + ".handoff-planner.md", "The final handoff is already recorded", id2 + ".review-1.md"} {
		if !strings.Contains(restarted, want) {
			t.Errorf("restart missing %q: %s", want, restarted)
		}
	}
	f.gitAt(worktree, "-c", "user.name=Test", "-c", "user.email=[EMAIL]", "commit", "--allow-empty", "-qm", "addressed review")
	factReport("---\nblocker: 0\nmajor: 0\nminor: 0\n---\nClean.\n")
	f.ok("status", id2, "--step", "PAUSED: waiting for a decision")
	if got := f.refused("review", id2, "--again"); !strings.Contains(got, "paused") {
		t.Errorf("paused review: %s", got)
	}
	f.ok("status", id2, "--step", "Resumed")
	f.ok("review", id2, "--again")
	f.ok("status", id2, "--step", "STOPPED: hold publication")
	if got := f.refused("ready", id2); !strings.Contains(got, "paused") {
		t.Errorf("paused ready: %s", got)
	}
	f.ok("status", id2, "--step", "Resumed")
	f.ok("ready", id2, "--summary", "Built and reviewed")
}

func TestSeparateStartDoesNotTypeIntoShell(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	path := filepath.Join(f.store, "workflows", "one.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\nsteps: [\"worker\"]\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	id := f.addTask("Native launch", "--workflow", "one")
	f.fact("ls.json", map[string]any{"terminals": []any{
		shell("t9", map[string]any{"herdr.task": id, "herdr.stage": "worker"}),
	}})
	if got := f.refused("start", id); !strings.Contains(got, "already has a live worker") {
		t.Fatalf("unrecorded live stage was not detected: %s", got)
	}
	f.fact("ls.json", map[string]any{"terminals": []any{}})
	f.fact("get.json", map[string]any{"state": "live", "first_message": map[string]any{"sent": false, "reason": "agent exited"}})
	if got := f.refused("start", id); !strings.Contains(got, "first message was not sent") {
		t.Fatalf("failed launch: %s", got)
	}
	if got := f.header(id); got["status"] != "todo" || got["stage"] != nil || len(f.sent("t9")) != 0 {
		t.Fatalf("unsafe launch recovery: %v, sends %v", got, f.sent("t9"))
	}
	bare := shell("t9", nil)
	bare["first_message"] = map[string]any{"sent": true}
	f.fact("get.json", bare)
	if got := f.refused("start", id); !strings.Contains(got, "agent is no longer running") {
		t.Fatalf("historical acknowledgement on a bare shell: %s", got)
	}
	if err := os.Remove(filepath.Join(f.state, "get.json")); err != nil {
		t.Fatal(err)
	}
	f.ok("start", id)
	id = f.addTask("Unclean partial launch", "--workflow", "one", "--status", "queued")
	f.fact("missing_workspace", true)
	f.fact("kill_fails", true)
	if got := f.refused("start", id); !strings.Contains(got, "cannot stop t9") {
		t.Fatalf("cleanup failure hid the terminal: %s", got)
	}
	if got := f.header(id); got["status"] != "working" {
		t.Fatalf("failed launch with an unconfirmed terminal returned to queue: %v", got)
	}
}

func TestSayUsesLaunchArgvAndRejectsInterpreterREPL(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	path := filepath.Join(f.store, "roles", "builder.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\nagent: [\"node\", \"agent.js\"]\n---\nBuild it.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	id := f.addTask("Interpreter role", "--role", "builder")
	f.ok("start", id)
	f.worker(id)
	f.ok("ask", id, "Which check?")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	front := map[string]any{"pid": 2, "name": "node", "argv": []string{"node"}}
	reply := map[string]any{"state": "live", "pid": 1, "foreground": front}
	f.fact("get.json", reply)
	if got := f.refused("say", id, "Use tests"); !strings.Contains(got, "no confirmed agent") {
		t.Fatalf("interpreter REPL accepted input: %s", got)
	}
	if f.header(id)["status"] != "needs" || len(f.sent("t9")) != 0 {
		t.Fatal("answer went to the REPL or closed the ask")
	}
	front["argv"] = []string{"node", "agent.js"}
	f.fact("get.json", reply)
	f.ok("say", id, "Use tests")
	if !hasCall(f.calls("hc.log"), "send", "--", "t9", "Use tests") {
		t.Error("answer did not go to the launched script after role removal")
	}
}

func TestTaskOperationExcludesReviewAndReady(t *testing.T) {
	f := newFixture(t)
	f.makeSpace("work")
	id := f.addTask("Exclusive review")
	f.ok("start", id)
	t.Setenv("HOME", f.home)
	unlock, err := taskOperation(id)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	for _, cmd := range [][]string{{"review", id, "--again"}, {"reviewed", id, "--report", "unused"}, {"ready", id}} {
		if got := f.refused(cmd...); !strings.Contains(got, "operation in progress") {
			t.Errorf("%v: %s", cmd, got)
		}
	}
	f.worker(id)
	f.ok("say", id, "allowed during review")
	routing, err := lockTaskFile(id, "routing", false)
	if err != nil {
		t.Fatal(err)
	}
	defer routing()
	if got := f.refused("say", id, "not during transfer"); !strings.Contains(got, "operation in progress") {
		t.Errorf("say during transfer: %s", got)
	}
}
