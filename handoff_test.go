package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
	info, err := os.Stat(filepath.Join(f.store, "."+id+".argv.json"))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("the launch argv is readable by others: %v", mode)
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
	wantIn(t, f.refused("status", id, "--stage", "reviewer"), "not a step")
	f.ok("status", id, "--stage", "worker")
	wantField(t, f.header(id), "stage", "worker")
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
