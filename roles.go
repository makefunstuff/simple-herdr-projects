package main

import (
	"crypto/sha256"
	"encoding/hex"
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
			if err := checkArgv(name, nil); err != nil {
				return roleDef{}, err
			}
			if strings.TrimSpace(text) == "" {
				return roleDef{}, refuse("%s: role %s has no prompt", tilde(path), name)
			}
			return roleDef{name: name, body: text, from: tilde(path)}, nil
		}
		return roleDef{}, refuse("%s: %v", tilde(path), perr)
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
func stepPrompt(t task, step string, previous string, final bool, launchID string, prevStage string) string {
	r, err := loadRole(step, true)
	if err != nil {
		return ""
	}
	var head string
	if prevStage != "" {
		head = fmt.Sprintf("First, retire your predecessor: shp retire %s %s\n", t.id, prevStage)
	}
	if step == "worker" {
		head = fmt.Sprintf("You are the worker for task %s in space %s.\n"+
			"Work only in %s on branch %s; do not start other agents.\n"+
			"The task file is %s: its header is the state, the Markdown below is the brief.\n"+
			"When done, write your output to ~/.herdr/simple/handoffs/%s-%s.md and hand it on with: shp handoff %s --stage %s --launch %s --file ~/.herdr/simple/handoffs/%s-%s.md\n"+
			"If you need the person, run: shp ask %s \"<your question>\" and wait for the answer here.\n",
			t.id, t.space, expand(t.head.text("worktree")), t.head.text("branch"), tilde(t.path), t.id, step, t.id, step, launchID, t.id, step, t.id)
	} else {
		head = fmt.Sprintf("You are the %s for task %s in space %s.\n"+
			"Work only in %s on branch %s; do not start other agents.\n"+
			"The task file is %s: its header is the state, the Markdown below is the brief.\n"+
			"When done, write your output to ~/.herdr/simple/handoffs/%s-%s.md and hand it on with: shp handoff %s --stage %s --launch %s --file ~/.herdr/simple/handoffs/%s-%s.md\n"+
			"If you need the person, run: shp ask %s \"<your question>\" and wait for the answer here.\n",
			step, t.id, t.space, expand(t.head.text("worktree")), t.head.text("branch"), tilde(t.path), t.id, step, t.id, step, launchID, t.id, step, t.id)
	}
	if final {
		head += "This is the final step: verify and commit your change, then hand off. The handoff runs the independent review.\n" +
			"Fix findings, commit and hand off new output within the rounds limit; at the limit ask the person.\n" +
			"Once a round leaves nothing to fix, run: shp ready %s --summary \"<what the person can now do>\".\n"
		head = fmt.Sprintf(head, t.id)
	}
	if !final {
		head += "After a successful handoff, stop: do not edit files again.\n"
	} else {
		head += "After handing off, read the review report from the round output. Fix findings, commit and hand off new output; at the rounds limit, ask the person.\n"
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
	if steps := t.head.words("workflow_steps"); len(steps) > 0 {
		mode := t.head.text("workflow_mode")
		if mode != "single" && mode != "separate" {
			return workflow{}, refuse("%s: workflow_mode is %q, not single or separate", tilde(t.path), mode)
		}
		seen := map[string]bool{}
		for i, step := range steps {
			if err := validName("role", step); err != nil {
				return workflow{}, refuse("%s: %v", tilde(t.path), err)
			}
			if seen[step] {
				return workflow{}, refuse("%s: workflow step %q appears twice", tilde(t.path), step)
			}
			seen[step] = true
			if step == "reviewer" && (i != len(steps)-1 || len(steps) == 1) {
				return workflow{}, refuse("%s: reviewer is only a final independent review after a working step", tilde(t.path))
			}
			if step == "assistant" || step == "coordinator" {
				return workflow{}, refuse("%s: assistant is a space role, not a task step", tilde(t.path))
			}
		}
		return workflow{name: t.head.text("workflow"), steps: steps, mode: mode}, nil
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
	a, err := parseArgs(raw, []string{"file", "stage", "launch"}, nil)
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
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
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
	if hash == t.head.text("last_handoff_sha") && t.head.text("reviewed") == "1" && t.head.text("handoff_claim") == "" {
		return refuse("%s already handed off %s with this output; fix and hand off new output, or run shp review %s", t.id, wantStage, t.id)
	}
	retry := false
	if claim := t.head.text("handoff_claim"); claim != "" {
		// A claim is live while it is young. An older claim with no
		// next-stage terminal and no review in flight is abandoned.
		age := time.Since(claimTime(t.head.text("handoff_claim_at")))
		next := ""
		if index+1 < len(wf.steps) {
			next = wf.steps[index+1]
		}
		live, _ := liveTerminals("herdr.task="+t.id, "herdr.stage="+next)
		if age < time.Minute || len(live) > 0 || t.head.text("pending_review") == "1" {
			return refuse("%s already has a handoff in flight for %s; wait for it to finish", t.id, claim)
		}
		retry = hash == t.head.text("last_handoff_sha")
		t.head.set("handoff_claim", nil)
		t.head.set("handoff_claim_at", nil)
		if !retry {
			t.head.set("handoff", nil)
		}
	}
	if !retry {
		kept := filepath.Join(filepath.Dir(t.path), fmt.Sprintf("%s.handoff-%s.md", t.id, wantStage))
		if err := writeText(kept, string(data)); err != nil {
			return err
		}
		t.head.set("handoff", filepath.Base(kept))
		if index+1 < len(wf.steps) && wf.steps[index+1] != "reviewer" {
			t.head.set("last_handoff_sha", hash)
		}
	}
	token, err := newAskID()
	if err != nil {
		return err
	}
	t.head.set("handoff_claim", wantStage+"@"+token)
	t.head.set("handoff_claim_at", time.Now().UTC().Format(time.RFC3339))
	if err := writeText(t.path, render(t.head, t.body)); err != nil {
		return err
	}
	fmt.Printf("%s: %s handed off; starting the next step\n", t.id, wantStage)
	unlock()
	if err := advance(t.id, wf, index, token); err != nil {
		// Only the owning attempt clears its claim.
		_, _ = update(t.id, func(cur *task) error {
			if cur.head.text("handoff_claim") == wantStage+"@"+token {
				cur.head.set("handoff_claim", nil)
				cur.head.set("handoff_claim_at", nil)
				cur.head.set("pending_review", nil)
			}
			return nil
		})
		return err
	}
	return nil
}

// advance launches the step after index, or the usual review when the
// workflow is finished. Only the attempt holding the claim may advance.
func advance(id string, wf workflow, index int, token string) error {
	claim := wf.steps[index] + "@" + token
	cur, err := loadTask(id)
	if err != nil {
		return err
	}
	if cur.head.text("status") != "working" || paused(cur.head.text("step")) || cur.head.text("handoff_claim") != claim {
		return refuse("%s: the handoff claim for %q is no longer held; the advance was refused", id, wf.steps[index])
	}
	if index+1 >= len(wf.steps) || wf.steps[index+1] == "reviewer" {
		if _, err := update(id, func(cur *task) error {
			if cur.head.text("pending_review") == "1" {
				return refuse("%s is mid-review; wait for that round", id)
			}
			if cur.head.text("handoff_claim") != claim {
				return refuse("%s: handoff claim lost before review", id)
			}
			cur.head.set("pending_review", "1")
			cur.head.set("pending_at", time.Now().UTC().Format(time.RFC3339))
			return nil
		}); err != nil {
			return err
		}
		if err := runReview([]string{id}, true); err != nil {
			_, _ = update(id, func(cur *task) error {
				if cur.head.text("handoff_claim") == claim {
					cur.head.set("pending_review", nil)
					cur.head.set("handoff_claim", nil)
				}
				return nil
			})
			return err
		}
		_, err = update(id, func(cur *task) error {
			if cur.head.text("handoff_claim") != claim {
				return refuse("%s: handoff claim lost during review", id)
			}
			if data, rerr := os.ReadFile(filepath.Join(filepath.Dir(cur.path), cur.head.text("handoff"))); rerr == nil {
				sum := sha256.Sum256(data)
				cur.head.set("last_handoff_sha", hex.EncodeToString(sum[:]))
			}
			cur.head.set("reviewed", "1")
			cur.head.set("pending_review", nil)
			cur.head.set("handoff_claim", nil)
			return nil
		})
		return err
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
	prompt := stepPrompt(t, step, previous, step == lastWorkingStep(wf), launchID, wf.steps[index-1])
	prevLaunchID := t.head.text("launch_id")
	terminal, err := openStepTab(t, step, argv, workspace)
	if err != nil {
		return err
	}
	fail := func(err error) error {
		kill([]string{terminal})
		return err
	}
	if _, err := hc("label", terminal, "herdr.task="+t.id, "herdr.role="+step, "herdr.stage="+step); err != nil {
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
		cur.head.set("handoff_in", fmt.Sprintf("%s.handoff-%s.md", t.id, wf.steps[index-1]))
		cur.head.set("handoff_claim", nil)
		cur.head.set("step", "workflow "+wf.name+": "+step)
		return nil
	}); err != nil {
		return fail(err)
	}
	rollback := func(err error) error {
		kill([]string{terminal})
		_, _ = update(id, func(cur *task) error {
			if cur.head.text("stage") == step {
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
				cur.head.set("handoff_claim_at", nil)
				cur.head.set("launch_id", prevLaunchID)
			}
			return nil
		})
		return err
	}
	// The successor retires the outgoing owner on its first instruction:
	// shp handoff itself runs inside the outgoing tab, so it cannot kill
	// that tab before delivering the prompt.
	if _, _, err := run("hc", "send", "--", terminal, prompt); err != nil {
		return rollback(refuse("%s: the %s prompt did not go in: %s", t.id, step, reason(err.Error(), "")))
	}
	if reply, err := hcJSON("get", terminal); err != nil || reply["state"] != "live" {
		return rollback(refuse("%s: the %s step exited right after launch", t.id, step))
	}
	return nil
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

// claimTime parses a handoff claim's timestamp; a missing or bad one is old.
func claimTime(text string) time.Time {
	t, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return time.Time{}
	}
	return t
}

// reconcilePending clears a pending_review whose reviewer is gone, so a
// process killed mid-review does not strand the task forever.
func reconcilePending(id string) {
	t, err := loadTask(id)
	if err != nil || t.head.text("pending_review") != "1" {
		return
	}
	if time.Since(claimTime(t.head.text("pending_at"))) < time.Minute {
		return
	}
	if live, err := liveTerminals("herdr.task="+id, "herdr.role=reviewer"); err == nil && len(live) == 0 {
		_, _ = update(id, func(cur *task) error {
			cur.head.set("pending_review", nil)
			cur.head.set("pending_at", nil)
			cur.head.set("handoff_claim", nil)
			cur.head.set("handoff_claim_at", nil)
			return nil
		})
	}
}

// retireCmd ends a previous stage's terminals once the successor owns the
// task. The successor runs it first, from its own prompt.
func retireCmd(raw []string) error {
	if len(raw) != 2 {
		return usage("retire takes a task id and a stage")
	}
	id, stage := raw[0], raw[1]
	t, err := loadTask(id)
	if err != nil {
		return err
	}
	if stage == t.head.text("stage") {
		return refuse("%s is still the current stage; nothing to retire", stage)
	}
	alive, err := liveTerminals("herdr.task="+id, "herdr.stage="+stage)
	if err != nil {
		return err
	}
	kill(alive)
	fmt.Printf("%s: retired %d %s terminal(s)\n", id, len(alive), stage)
	return nil
}
