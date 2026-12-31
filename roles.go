package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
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
		head, body, perr := parseText(path, text)
		if perr == nil {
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
			if strings.TrimSpace(text) == "" {
				return roleDef{}, refuse("%s: role %s has no prompt", tilde(path), name)
			}
			return roleDef{name: name, body: text, from: tilde(path)}, nil
		}
		return roleDef{}, perr
	}
	// hc metadata describes its own launcher, not shp's argv.
	path := filepath.Join(homeDir(), ".config", "herdr-core", "templates", name+".md")
	if text, err := readText(path); err == nil {
		body := stripFrontmatter(text)
		if strings.TrimSpace(body) != "" && !(body == text && strings.HasPrefix(text, "---\n")) {
			return roleDef{name: name, body: body, from: tilde(path)}, nil
		}
		if explicit {
			return roleDef{}, refuse("%s: empty guide or malformed frontmatter", tilde(path))
		}
	} else if explicit && !errors.Is(err, os.ErrNotExist) {
		return roleDef{}, err
	}
	if embedded := embeddedGuide(name); embedded != "" {
		return roleDef{name: name, body: embedded, from: "embedded"}, nil
	}
	if explicit {
		return roleDef{}, refuse("no such role %q: create %s with the prompt, or use worker, reviewer or assistant", name, tilde(rolePath(name)))
	}
	return roleDef{}, refuse("no such role %q", name)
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
	wf, err := validateWorkflow(path, name, mode, steps)
	if err != nil {
		return workflow{}, err
	}
	for _, step := range wf.steps {
		if _, err := loadRole(step, true); err != nil {
			return workflow{}, wrap(path, err)
		}
	}
	return wf, nil
}

func validateWorkflow(path, name, mode string, steps []string) (workflow, error) {
	if len(steps) == 0 {
		return workflow{}, refuse("%s: workflow has no steps", tilde(path))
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
func stepPrompt(t task, r roleDef, previous string, final bool, launchID string, prevStage string) string {
	step := r.name
	head := fmt.Sprintf("You are the %s for task %s in space %s.\n", step, t.id, t.space)
	if prevStage != "" {
		head += fmt.Sprintf("Before changing files, run: shp retire %s %s %s. If it fails, stop and ask the person; do not begin work.\n", t.id, prevStage, launchID)
	}
	output := tilde(filepath.Join(filepath.Dir(t.path), t.id+".output-"+step+".md"))
	head += fmt.Sprintf("Work only in %s on branch %s. Read %s and the repo rules. Do not start other agents.\n"+
		"Report progress with shp status %s --step TEXT. If blocked, use shp ask %s QUESTION and wait.\n",
		expand(t.head.text("worktree")), t.head.text("branch"), tilde(t.path), t.id, t.id)
	if t.head.text("reviewed") != "1" {
		head += fmt.Sprintf("Write your handoff outside the checkout to %s, then run: shp handoff %s --stage %s --launch %s --file %s\n", output, t.id, step, launchID, output)
	}
	if final && t.head.text("reviewed") == "1" {
		round, _ := t.head.number("review")
		report := filepath.Join(filepath.Dir(t.path), fmt.Sprintf("%s.review-%d.md", t.id, round))
		head += fmt.Sprintf("The final handoff is already recorded. Read %s. Fix blocking findings, commit and run shp review %s, not another handoff. Only the person authorizes extra rounds. After a clean round on your commit, run shp ready %s --summary SUMMARY.\n", tilde(report), t.id, t.id)
	} else if final {
		head += fmt.Sprintf("Verify and commit before handing off. The handoff runs the independent review. Read the report, fix blocking findings, commit and run shp review %s. Only the person can authorize extra rounds. After a clean round, run shp ready %s --summary SUMMARY with evidence.\n", t.id, t.id)
	} else {
		head += "After a successful handoff, stop: do not edit files again.\n"
	}
	body := fillRole(r.body, t)
	if previous != "" {
		body = "Previous step's handoff:\n" + previous + "\n\n" + body
	}
	return head + "\n" + body
}

// workflowForTask returns a task's workflow from its stored snapshot when
// present, so editing the file does not change a running task.
func workflowForTask(t task) (workflow, error) {
	if t.head.has("workflow_steps") || t.head.has("workflow_mode") {
		return validateWorkflow(t.path, t.head.text("workflow"), t.head.text("workflow_mode"), t.head.words("workflow_steps"))
	}
	return loadWorkflow(t.head.text("workflow"))
}

func lastWorkingStep(wf workflow) string {
	if last := wf.steps[len(wf.steps)-1]; last == "reviewer" && len(wf.steps) > 1 {
		return wf.steps[len(wf.steps)-2]
	}
	return wf.steps[len(wf.steps)-1]
}

// handoffCmd is how a separate-workflow step hands its output to the next
// agent: shp copies the file beside the task, claims the transition with a
// unique token and launches the next step, or the usual review when no step
// is left. A wrong or repeated stage refuses.
func handoffCmd(raw []string) error {
	a, err := parseArgs(raw, []string{"file", "stage", "launch"}, []string{"again"})
	if err != nil {
		return err
	}
	file, ok := a.value("file")
	wantStage, hasStage := a.value("stage")
	launchID, hasLaunch := a.value("launch")
	if len(a.words) != 1 || !ok || !hasStage || !hasLaunch {
		return usage("handoff takes one task id, --stage STAGE, --launch LAUNCH and --file FILE")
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
	operation, err := taskOperation(a.words[0])
	if err != nil {
		return err
	}
	defer operation()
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
	if launchID != t.head.text("launch_id") {
		return refuse("%s: launch %q is not the current launch for %s; a stale handoff was refused", t.id, launchID, wantStage)
	}
	if t.head.text("workflow") == "" {
		return refuse("%s has no workflow; handoff is for separate workflows", t.id)
	}
	wf, err := workflowForTask(t)
	if err != nil {
		return err
	}
	if wf.mode != "separate" {
		return refuse("%s's workflow %s is single-worker; there is no next step", t.id, wf.name)
	}
	index := -1
	for i, step := range wf.steps {
		if step == wantStage {
			index = i
		}
	}
	if index < 0 {
		return refuse("%s is at stage %q, not a step of workflow %s", t.id, wantStage, wf.name)
	}
	if previous := t.head.text("previous_stage"); previous != "" {
		live, err := liveTerminals("herdr.task="+t.id, "herdr.stage="+previous, "herdr.launch="+t.head.text("previous_launch"))
		if err != nil {
			return err
		}
		if len(live) > 0 {
			return refuse("%s: retire the previous stage before handing off", t.id)
		}
	}
	if a.bools["again"] && wantStage != lastWorkingStep(wf) {
		return refuse("--again is for a person's authorization of the final review")
	}
	if t.head.text("reviewed") == "1" {
		return refuse("%s already completed its final handoff; use shp review for fixes", t.id)
	}
	if index+1 < len(wf.steps) && wf.steps[index+1] != "reviewer" {
		live, err := liveTerminals("herdr.task="+t.id, "herdr.stage="+wf.steps[index+1])
		if err != nil {
			return err
		}
		if len(live) > 0 {
			return refuse("%s: successor already exists in %s; close it before retrying the handoff", t.id, strings.Join(live, ", "))
		}
	}
	kept := filepath.Join(filepath.Dir(t.path), fmt.Sprintf("%s.handoff-%s.md", t.id, wantStage))
	if err := writeText(kept, string(data)); err != nil {
		return err
	}
	token, err := newAskID()
	if err != nil {
		return err
	}
	t.head.set("handoff", filepath.Base(kept))
	t.head.set("handoff_claim", wantStage+"@"+token)
	if err := writeText(t.path, render(t.head, t.body)); err != nil {
		return err
	}
	fmt.Printf("%s: %s handed off; starting the next step\n", t.id, wantStage)
	unlock()
	if err := advance(t.id, wf, index, token, a.bools["again"]); err != nil {
		// Only the owning attempt clears its claim.
		_, _ = update(t.id, func(cur *task) error {
			if cur.head.text("handoff_claim") == wantStage+"@"+token {
				cur.head.set("handoff_claim", nil)
			}
			return nil
		})
		return err
	}
	return nil
}

// advance launches the step after index, or the usual review when the
// workflow is finished. Only the attempt holding the claim may advance.
func advance(id string, wf workflow, index int, token string, again bool) error {
	claim := wf.steps[index] + "@" + token
	cur, err := loadTask(id)
	if err != nil {
		return err
	}
	if cur.head.text("status") != "working" || paused(cur.head.text("step")) || cur.head.text("handoff_claim") != claim {
		return refuse("%s: the handoff claim for %q is no longer held; the advance was refused", id, wf.steps[index])
	}
	if index+1 >= len(wf.steps) || wf.steps[index+1] == "reviewer" {
		return runReview(id, again, claim)
	}
	return launchNext(id, wf, index+1, token)
}

// launchNext opens the next separate-workflow step in the task's workspace,
// retiring the previous stage's terminals first.
func launchNext(id string, wf workflow, index int, token string) error {
	t, err := loadTask(id)
	if err != nil {
		return err
	}
	claim := wf.steps[index-1] + "@" + token
	if t.head.text("status") != "working" || paused(t.head.text("step")) || t.head.text("handoff_claim") != claim {
		return refuse("%s: the handoff claim for %q is no longer held", id, wf.steps[index-1])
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
	if err := checkArgv(step, argv); err != nil {
		return err
	}
	var previous string
	if name := t.head.text("handoff"); name != "" {
		want := fmt.Sprintf("%s.handoff-%s.md", t.id, wf.steps[index-1])
		if name != want {
			return refuse("%s: recorded handoff %q is not for stage %s", id, name, wf.steps[index-1])
		}
		data, err := os.ReadFile(filepath.Join(filepath.Dir(t.path), name))
		if err != nil {
			return refuse("%s: recorded handoff %s cannot be read: %v", id, name, err)
		}
		previous = string(data)
	}
	workspace := t.head.text("workspace")
	if workspace == "" {
		return refuse("%s has no workspace yet; start it first", id)
	}
	launchID, err := newAskID()
	if err != nil {
		return err
	}
	prompt := stepPrompt(t, r, previous, step == lastWorkingStep(wf), launchID, wf.steps[index-1])
	prevLaunchID := t.head.text("launch_id")
	terminal, err := openStepTab(t, step, argv, workspace)
	if err != nil {
		return err
	}
	fail := func(err error) error {
		kill([]string{terminal})
		return err
	}
	if _, err := hc("label", terminal, "herdr.task="+t.id, "herdr.role="+step, "herdr.stage="+step, "herdr.launch="+launchID); err != nil {
		return fail(err)
	}
	// Publish the new owner before delivering its prompt, so an ask from
	// the successor routes to it, not to the outgoing stage.
	if _, err := update(id, func(cur *task) error {
		if cur.head.text("status") != "working" || paused(cur.head.text("step")) || cur.head.text("handoff_claim") != claim {
			return refuse("%s: state changed while launching %s; the new tab was retired", id, step)
		}
		cur.head.set("stage", step)
		cur.head.set("role", step)
		cur.head.set("launch_id", launchID)
		cur.head.set("previous_stage", wf.steps[index-1])
		cur.head.set("previous_launch", prevLaunchID)
		cur.head.set("handoff_in", fmt.Sprintf("%s.handoff-%s.md", t.id, wf.steps[index-1]))
		cur.head.set("step", "workflow "+wf.name+": "+step)
		return nil
	}); err != nil {
		return fail(err)
	}
	rollback := func(err error) error {
		if stopErr := stopStage(id, step, launchID); stopErr != nil {
			return fmt.Errorf("%w; could not roll back: %v", err, stopErr)
		}
		_, saveErr := update(id, func(cur *task) error {
			if cur.head.text("launch_id") == launchID && cur.head.text("handoff_claim") == claim {
				cur.head.set("stage", wf.steps[index-1])
				cur.head.set("role", wf.steps[index-1])
				if index > 1 {
					cur.head.set("handoff_in", fmt.Sprintf("%s.handoff-%s.md", t.id, wf.steps[index-2]))
				} else {
					cur.head.set("handoff_in", nil)
				}
				if !paused(cur.head.text("step")) {
					cur.head.set("step", "workflow "+wf.name+": "+wf.steps[index-1])
				}
				cur.head.set("handoff_claim", nil)
				cur.head.set("launch_id", prevLaunchID)
				cur.head.set("previous_stage", t.head.val("previous_stage"))
				cur.head.set("previous_launch", t.head.val("previous_launch"))
			}
			return nil
		})
		if saveErr != nil {
			return fmt.Errorf("%w; could not roll back: %v", err, saveErr)
		}
		return err
	}
	// The successor retires the outgoing owner on its first instruction:
	// shp handoff itself runs inside the outgoing tab, so it cannot kill
	// that tab before delivering the prompt.
	if err := awaitStageAgent(terminal, filepath.Base(argv[0])); err != nil {
		return rollback(err)
	}
	if _, err := update(id, func(cur *task) error {
		if cur.head.text("status") != "working" || paused(cur.head.text("step")) || cur.head.text("handoff_claim") != claim || cur.head.text("launch_id") != launchID {
			return refuse("%s changed before delivery to %s", id, step)
		}
		return nil
	}); err != nil {
		return rollback(err)
	}
	if _, err := hc("send", "--", terminal, prompt); err != nil {
		return rollback(err)
	}
	_, err = update(id, func(cur *task) error {
		if cur.head.text("launch_id") == launchID && cur.head.text("handoff_claim") == claim {
			cur.head.set("handoff_claim", nil)
		}
		return nil
	})
	return err
}

// openStepTab opens a step's tab without its prompt: the caller publishes
// the new owner and retires the old one, then delivers the prompt.
func openStepTab(t task, step string, argv []string, workspace string) (string, error) {
	reply, err := herdrApp("tab.new", map[string]any{
		"name":   strings.ToUpper(step[:1]) + step[1:],
		"space":  workspace,
		"folder": expand(t.head.text("worktree")),
		"argv":   argv,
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

// awaitStageAgent keeps a handoff out of the shell if the agent never starts.
func awaitStageAgent(terminal, agent string) error {
	for range 30 {
		reply, err := hcJSON("get", terminal)
		if err != nil {
			return err
		}
		if reply["state"] != "live" {
			break
		}
		status, _ := reply["status"].(map[string]any)
		if program := foreground(reply); status["state"] != "blocked" && program != "" && (program == agent || status["app"] == agent || agent == "claude" && status["app"] == "claude-code") {
			return nil
		}
		time.Sleep(time.Second)
	}
	return refuse("%s: %s did not start in the successor terminal", terminal, agent)
}

func stopStage(id, stage, launch string) error {
	labels := []string{"herdr.task=" + id, "herdr.stage=" + stage, "herdr.launch=" + launch}
	alive, err := liveTerminals(labels...)
	if err != nil {
		return err
	}
	for _, terminal := range alive {
		if _, err := hc("kill", terminal); err != nil {
			return err
		}
	}
	alive, err = liveTerminals(labels...)
	if err != nil {
		return err
	}
	if len(alive) > 0 {
		return refuse("%s: %s is still live in %s", id, stage, strings.Join(alive, ", "))
	}
	return nil
}

// retireCmd verifies and retires the previous launch, never the active one.
func retireCmd(raw []string) error {
	if len(raw) != 3 {
		return usage("retire takes a task id, predecessor stage and current launch id")
	}
	id, stage, launch := raw[0], raw[1], raw[2]
	unlock, err := lockTaskOperation(id, true)
	if err != nil {
		return err
	}
	defer unlock()
	t, err := loadTask(id)
	if err != nil {
		return err
	}
	if t.head.text("launch_id") != launch || t.head.text("previous_stage") != stage || t.head.text("previous_launch") == "" {
		return refuse("%s: no matching predecessor for this launch", id)
	}
	return stopStage(id, stage, t.head.text("previous_launch"))
}
