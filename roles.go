package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Roles and workflows are plain files, read on every use and never rewritten:
//
//	~/.herdr/simple/roles/<name>.md       a named prompt, optional agent frontmatter
//	~/.herdr/simple/workflows/<name>.md   an ordered list of roles
//
// A role file's frontmatter may set `agent: ["argv", ...]`; the body is the
// prompt. A workflow file's header sets `steps: ["planner", "worker"]` and
// `mode: single` (one worker does every step) or `mode: separate` (a new
// agent per step, advanced by shp handoff). Built-in roles are worker,
// reviewer and assistant (alias coordinator); a file in roles/ shadows a
// built-in, and ~/.config/herdr-core/templates/<name>.md is the next lookup.

var roleName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// validName refuses names that are not plain words or could escape a folder.
func validName(kind, name string) error {
	if !roleName.MatchString(name) || strings.Contains(name, "..") {
		return refuse("invalid %s name %q: use a lowercase word, digits and dashes, e.g. planner", kind, name)
	}
	return nil
}

func rolePath(name string) string { return filepath.Join(store(), "roles", name+".md") }

func workflowPath(name string) string { return filepath.Join(store(), "workflows", name+".md") }

// embeddedGuide is the shipped guide for a built-in role, or "".
func embeddedGuide(name string) string {
	switch name {
	case "worker":
		return workerGuide
	case "reviewer":
		return reviewerGuide
	case "assistant", "coordinator":
		return coordinatorGuide
	}
	return ""
}

func isBuiltinRole(name string) bool { return embeddedGuide(name) != "" }

// role is a resolved role: its prompt body (frontmatter stripped) and the
// agent argv its file asked for, or nil.
type roleDef struct {
	name  string
	body  string
	agent []string
	from  string // where the body came from, for errors
}

// loadRole resolves a role by name. explicit means the person named it, so a
// missing custom role is an error rather than a silent fallback.
func loadRole(name string, explicit bool) (roleDef, error) {
	if err := validName("role", name); err != nil {
		return roleDef{}, err
	}
	if path := rolePath(name); isFile(path) {
		text, err := readText(path)
		if err != nil {
			return roleDef{}, err
		}
		if head, body, err := parseText(path, text); err == nil {
			var agent []string
			if words, ok := asStrings(head.val("agent")); ok {
				agent = words
			} else if head.has("agent") {
				return roleDef{}, refuse("%s: agent is an argv list like [\"pi\"]", tilde(path))
			}
			if strings.TrimSpace(body) == "" {
				return roleDef{}, refuse("%s: role %s has no prompt", tilde(path), name)
			}
			if err := checkArgv(name, agent); err != nil {
				return roleDef{}, err
			}
			return roleDef{name: name, body: body, agent: agent, from: tilde(path)}, nil
		} else if !strings.HasPrefix(strings.TrimSpace(text), "---") {
			if err := checkArgv(name, nil); err != nil {
				return roleDef{}, err
			}
			if strings.TrimSpace(text) == "" {
				return roleDef{}, refuse("%s: role %s has no prompt", tilde(path), name)
			}
			return roleDef{name: name, body: text, from: tilde(path)}, nil
		}
		return roleDef{}, refuse("%s: %v", tilde(path), err)
	}
	// hc's template folder, the lookup guides have always used.
	if path := filepath.Join(homeDir(), ".config", "herdr-core", "templates", name+".md"); isFile(path) {
		if body := stripFrontmatter(readTextOrEmpty(path)); strings.TrimSpace(body) != "" {
			return roleDef{name: name, body: body, from: tilde(path)}, nil
		}
	}
	if embedded := embeddedGuide(name); embedded != "" {
		return roleDef{name: name, body: embedded, from: "embedded"}, nil
	}
	if explicit {
		return roleDef{}, refuse("no such role %q: create %s with the prompt, or use worker, reviewer or assistant", name, tilde(rolePath(name)))
	}
	return roleDef{}, refuse("no such role %q", name)
}

func readTextOrEmpty(path string) string {
	text, _ := readText(path)
	return text
}

func stripFrontmatter(text string) string {
	if rest, ok := strings.CutPrefix(text, "---\n"); ok {
		if end := strings.Index(rest, "\n---\n"); end >= 0 {
			return rest[end+len("\n---\n"):]
		}
	}
	return text
}

// checkArgv validates a role's agent: a non-empty list of non-empty words.
// It is argv, never a shell string, so nothing is evaluated.
func checkArgv(name string, argv []string) error {
	if argv == nil {
		return nil
	}
	if len(argv) == 0 {
		return refuse("role %s: agent is an empty argv list", name)
	}
	for _, word := range argv {
		if strings.TrimSpace(word) == "" || strings.ContainsAny(word, "\n\r\x00") {
			return refuse("role %s: agent has an empty or unsafe word", name)
		}
	}
	return nil
}

// roleAgent is the argv for a role: its file's agent, else the config entry
// that matches it (worker/reviewer/coordinator), else the worker config.
func roleAgent(name string, r roleDef, taskAgent []string, cfg header) []string {
	if taskAgent != nil && len(taskAgent) > 0 {
		return taskAgent
	}
	if len(r.agent) > 0 {
		return r.agent
	}
	switch name {
	case "reviewer":
		return cfg.words("reviewer")
	case "assistant", "coordinator":
		return cfg.words("coordinator")
	}
	return cfg.words("worker")
}

// workflow is a named, ordered list of roles.
type workflow struct {
	name  string
	steps []string
	mode  string // "single" or "separate"
}

func loadWorkflow(name string) (workflow, error) {
	if err := validName("workflow", name); err != nil {
		return workflow{}, err
	}
	path := workflowPath(name)
	if !isFile(path) {
		return workflow{}, refuse("no such workflow %q: create %s with a steps header, or pass --role instead", name, tilde(path))
	}
	text, err := readText(path)
	if err != nil {
		return workflow{}, err
	}
	head, _, err := parseText(path, text)
	if err != nil {
		return workflow{}, refuse("%s: %v", tilde(path), err)
	}
	steps, ok := asStrings(head.val("steps"))
	if !ok || len(steps) == 0 {
		return workflow{}, refuse("%s: steps is a non-empty list like [\"planner\", \"worker\"]", tilde(path))
	}
	mode := "separate"
	if head.has("mode") {
		mode = head.text("mode")
	}
	if mode != "single" && mode != "separate" {
		return workflow{}, refuse("%s: mode is single or separate", tilde(path))
	}
	seen := map[string]bool{}
	for i, step := range steps {
		if err := validName("role", step); err != nil {
			return workflow{}, refuse("%s: %v", tilde(path), err)
		}
		if seen[step] {
			return workflow{}, refuse("%s: role %q appears twice", tilde(path), step)
		}
		seen[step] = true
		if step == "reviewer" && (i != len(steps)-1 || len(steps) == 1) {
			return workflow{}, refuse("%s: reviewer is only a final independent review after a working step", tilde(path))
		}
		if step == "assistant" || step == "coordinator" {
			return workflow{}, refuse("%s: assistant is a space role, not a task step", tilde(path))
		}
		if step == "reviewer" && mode == "single" {
			return workflow{}, refuse("%s: reviewer is the independent final review, not a single-worker step", tilde(path))
		}
		if _, err := loadRole(step, true); err != nil {
			return workflow{}, refuse("%s: %v", tilde(path), err)
		}
	}
	return workflow{name: name, steps: steps, mode: mode}, nil
}

// fillRole fills a role body with the task's placeholders.
func fillRole(body string, t task) string {
	return fillGuide(body,
		"{{id}}", t.id,
		"{{space}}", t.space,
		"{{worktree}}", expand(t.head.text("worktree")),
		"{{branch}}", t.head.text("branch"),
		"{{task}}", tilde(t.path))
}

// workerContract is the lifecycle every worker-shaped prompt carries, however
// its instructions were written: shp's commands and the review gate stay
// intact when a person replaces the guide.
func workerContract(t task) string {
	return fmt.Sprintf(
		"You are the worker for task %s in space %s.\n"+
			"Work only in %s on branch %s; do not start other agents.\n"+
			"The task file is %s: its header is the state, the Markdown below is the brief.\n"+
			"Report with: shp status %s --progress <0-100> --step \"<what you are doing>\" --left <e.g. 20m>\n"+
			"If you need the person, run: shp ask %s \"<your question>\" and wait for the answer here.\n"+
			"When your work is committed, run: shp review %s. Fix what a round finds, commit and review again.\n"+
			"Once a round leaves nothing to fix, run: shp ready %s --summary \"<what the person can now do>\".\n"+
			"Review refuses past the rounds limit; then ask the person: only a person passes --again.\n",
		t.id, t.space, expand(t.head.text("worktree")), t.head.text("branch"), tilde(t.path),
		t.id, t.id, t.id, t.id)
}

// stepPrompt is the first message for one step of a separate workflow.
func stepPrompt(t task, step string, previous string) string {
	r, err := loadRole(step, true)
	if err != nil {
		return ""
	}
	var head string
	if step == "worker" {
		head = fmt.Sprintf("You are the worker for task %s in space %s.\n"+
			"Work only in %s on branch %s; do not start other agents.\n"+
			"The task file is %s: its header is the state, the Markdown below is the brief.\n"+
			"When done, write your output to ~/.herdr/simple/handoffs/%s-%s.md and hand it on with: shp handoff %s --stage %s --file ~/.herdr/simple/handoffs/%s-%s.md\n"+
			"If you need the person, run: shp ask %s \"<your question>\" and wait for the answer here.\n",
			t.id, t.space, expand(t.head.text("worktree")), t.head.text("branch"), tilde(t.path), t.id, step, t.id, step, t.id, step, t.id)
	} else {
		head = fmt.Sprintf("You are the %s for task %s in space %s.\n"+
			"Work only in %s on branch %s; do not start other agents.\n"+
			"The task file is %s: its header is the state, the Markdown below is the brief.\n"+
			"When done, write your output to ~/.herdr/simple/handoffs/%s-%s.md and hand it on with: shp handoff %s --stage %s --file ~/.herdr/simple/handoffs/%s-%s.md\n"+
			"If you need the person, run: shp ask %s \"<your question>\" and wait for the answer here.\n",
			step, t.id, t.space, expand(t.head.text("worktree")), t.head.text("branch"), tilde(t.path), t.id, step, t.id, step, t.id, step, t.id)
	}
	body := fillRole(r.body, t)
	if previous != "" {
		body = "Previous step's handoff:\n" + previous + "\n\n" + body
	}
	return head + "\n" + body
}

// handoffCmd is how a separate-workflow step hands its output to the next
// agent: shp copies the file beside the task and launches the next step, or
// the usual review when no step is left. A wrong or repeated stage refuses.
func handoffCmd(raw []string) error {
	a, err := parseArgs(raw, []string{"file", "stage"}, nil)
	if err != nil {
		return err
	}
	file, ok := a.value("file")
	wantStage, hasStage := a.value("stage")
	if len(a.words) != 1 || !ok || !hasStage {
		return usage("handoff takes one task id, --stage STAGE and --file FILE")
	}
	if !taskID.MatchString(a.words[0]) {
		return refuse("%s is not a task id", a.words[0])
	}
	data, err := os.ReadFile(expand(file))
	if err != nil {
		return wrap(file, err)
	}
	if strings.TrimSpace(string(data)) == "" {
		return refuse("%s is empty: a handoff needs the step's output", tilde(file))
	}
	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	t, err := loadTask(a.words[0])
	if err != nil {
		return err
	}
	if t.head.text("status") != "working" {
		return refuse("%s is %s; only a working task takes a handoff", t.id, t.head.text("status"))
	}
	if paused(t.head.text("step")) {
		return refuse("%s is paused; unpause it before handing off", t.id)
	}
	if wantStage == "reviewer" {
		return refuse("%s: reviewer is not a handoff step; the implementer hands off, then shp reviews", t.id)
	}
	if wantStage != t.head.text("stage") {
		return refuse("%s is at stage %q, not %q; a stale handoff was refused", t.id, t.head.text("stage"), wantStage)
	}
	if t.head.text("handoff_claim") != "" && t.head.text("handoff") == "" {
		// An interrupted claim with no saved output: clear it and proceed.
		t.head.set("handoff_claim", nil)
		if err := writeText(t.path, render(t.head, t.body)); err != nil {
			return err
		}
	}
	wfName := t.head.text("workflow")
	if wfName == "" {
		return refuse("%s has no workflow; handoff is for separate workflows", t.id)
	}
	wf, err := loadWorkflow(wfName)
	if err != nil {
		return err
	}
	if wf.mode != "separate" {
		return refuse("%s's workflow %s is single-worker; there is no next step", t.id, wfName)
	}
	stage := t.head.text("stage")
	index := -1
	for i, step := range wf.steps {
		if step == stage {
			index = i
		}
	}
	if index < 0 {
		return refuse("%s is at stage %q, not a step of workflow %s", t.id, stage, wfName)
	}
	if t.head.text("handoff") == "" {
		kept := filepath.Join(filepath.Dir(t.path), fmt.Sprintf("%s.handoff-%s.md", t.id, stage))
		if err := writeText(kept, string(data)); err != nil {
			return err
		}
		t.head.set("handoff", filepath.Base(kept))
		sum := sha256.Sum256(data)
		t.head.set("last_handoff_sha", hex.EncodeToString(sum[:]))
		t.head.set("handoff_claim", stage)
		if err := writeText(t.path, render(t.head, t.body)); err != nil {
			return err
		}
	} else {
		sum := sha256.Sum256(data)
		if t.head.text("last_handoff_sha") == hex.EncodeToString(sum[:]) && t.head.text("handoff_claim") == "" {
			return refuse("%s already handed off %s with this output; fix and hand off new output, or run shp review %s", t.id, stage, t.id)
		}
		// A recorded handoff whose next step failed to start: retry the
		// advance without overwriting the output.
		fmt.Printf("%s: retrying the handoff of %s\n", t.id, stage)
	}
	fmt.Printf("%s: %s handed off; starting the next step\n", t.id, stage)
	// Release the lock before launching: launch takes it again.
	unlock()
	// advance may be called with the lock released; it re-reads the task.
	if err := advance(t.id, wf, index); err != nil {
		// Keep the recorded handoff so the person can see what was handed
		// off; a retry of handoff for this stage is refused until shp
		// clears it, so clear it here to leave a safe recovery path.
		_, _ = update(t.id, func(cur *task) error {
			cur.head.set("handoff", nil)
			cur.head.set("handoff_claim", nil)
			cur.head.set("pending_review", nil)
			return nil
		})
		return err
	}
	return nil
}

// advance launches the step after index, or the usual review when the
// workflow is finished. The final step's reviewer, if named, goes through
// the same review command as any other review.
func advance(id string, wf workflow, index int) error {
	cur, err := loadTask(id)
	if err != nil {
		return err
	}
	if cur.head.text("status") != "working" || paused(cur.head.text("step")) {
		return refuse("%s is %s or paused; the handoff was not advanced", id, cur.head.text("status"))
	}
	if cur.head.text("handoff_claim") != wf.steps[index] {
		return refuse("%s: handoff claim for %q is no longer held; the advance was refused", id, wf.steps[index])
	}
	if index+1 >= len(wf.steps) || wf.steps[index+1] == "reviewer" {
		if _, err := update(id, func(cur *task) error {
			cur.head.set("pending_review", "1")
			return nil
		}); err != nil {
			return err
		}
		if err := runReview([]string{id}, true); err != nil {
			_, _ = update(id, func(cur *task) error {
				cur.head.set("pending_review", nil)
				cur.head.set("handoff_claim", nil)
				return nil
			})
			return err
		}
		// Keep the implementer as stage owner so say/handoff reach it for
		// fixes; reviewed marks that a round exists for the gate.
		_, _ = update(id, func(cur *task) error {
			cur.head.set("reviewed", "1")
			cur.head.set("handoff", nil)
			cur.head.set("pending_review", nil)
			cur.head.set("handoff_claim", nil)
			return nil
		})
		return nil
	}
	return launchNext(id, wf, index+1)
}

// launchNext opens the next separate-workflow step in the task's workspace.
func launchNext(id string, wf workflow, index int) error {
	t, err := loadTask(id)
	if err != nil {
		return err
	}
	_, spaceHead, _, err := loadSpace(t.space)
	if err != nil {
		return err
	}
	if t.head.text("status") != "working" || paused(t.head.text("step")) {
		return refuse("%s is %s or paused; the next step was not launched", id, t.head.text("status"))
	}
	step := wf.steps[index]
	r, err := loadRole(step, true)
	if err != nil {
		return err
	}
	cfg, err := config()
	if err != nil {
		return err
	}
	argv := roleAgent(step, r, nil, cfg)
	var previous string
	if name := t.head.text("handoff"); name != "" {
		if want := fmt.Sprintf("%s.handoff-%s.md", t.id, wf.steps[index-1]); name != want {
			return refuse("%s: recorded handoff %q is not for stage %s", id, name, wf.steps[index-1])
		}
		data, err := os.ReadFile(filepath.Join(filepath.Dir(t.path), name))
		if err != nil {
			return refuse("%s: recorded handoff %s cannot be read: %v", id, name, err)
		}
		previous = string(data)
	}
	prompt := stepPrompt(t, step, previous)
	workspace := t.head.text("workspace")
	if workspace == "" {
		return refuse("%s has no workspace yet; start it first", id)
	}
	terminal, err := openStepTab(t, spaceHead, step, argv, prompt, workspace)
	if err != nil {
		return err
	}
	fail := func(err error) error {
		kill([]string{terminal}) // a half-launched step must not keep writing
		return err
	}
	if _, err := hc("label", terminal, "herdr.task="+t.id, "herdr.role="+step, "herdr.stage="+step); err != nil {
		return fail(err)
	}
	if err := deliver(terminal, prompt, t.id); err != nil {
		return fail(err)
	}
	if reply, err := hcJSON("get", terminal); err != nil || reply["state"] != "live" {
		return fail(refuse("%s: the %s step exited right after launch", t.id, step))
	}
	if _, err = update(id, func(cur *task) error {
		cur.head.set("stage", step)
		cur.head.set("handoff", nil)
		cur.head.set("handoff_claim", nil)
		cur.head.set("step", "workflow "+wf.name+": "+step)
		return nil
	}); err != nil {
		return fail(err)
	}
	return nil
}

func openStepTab(t task, spaceHead header, step string, argv []string, prompt, workspace string) (string, error) {
	reply, err := herdrApp("tab.new", map[string]any{
		"name":   strings.ToUpper(step[:1]) + step[1:],
		"space":  workspace,
		"folder": expand(t.head.text("worktree")),
		"argv":   argv,
		"task":   prompt,
	})
	if err != nil {
		return "", err
	}
	terminal, _ := reply["terminal"].(string)
	if terminal == "" {
		return "", refuse("herdr-app made no terminal for %s's %s step", t.id, step)
	}
	return terminal, nil
}
