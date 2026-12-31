package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

// role is a resolved role: its prompt body (frontmatter stripped) and the
// agent argv its file asked for, or nil.
type roleDef struct {
	name  string
	body  string
	agent []string
}

// loadRole resolves a role by name. explicit means the person named it, so a
// missing custom role is an error rather than a silent fallback.
// regularFile reports whether a guide, workflow or handoff file exists.
// Only a regular file will do: reading a FIFO would block, maybe under the
// store lock.
func regularFile(path string) (bool, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, wrap(path, err)
	}
	if !info.Mode().IsRegular() {
		return false, refuse("%s: is not a regular file", tilde(path))
	}
	return true, nil
}

func loadRole(name string, explicit bool) (roleDef, error) {
	if err := validName("role", name); err != nil {
		return roleDef{}, err
	}
	path := rolePath(name)
	exists, err := regularFile(path)
	if err != nil {
		return roleDef{}, err
	}
	if exists {
		text, err := readText(path)
		if err != nil {
			return roleDef{}, err
		}
		text = strings.ReplaceAll(text, "\r\n", "\n")
		head, body, perr := parseText(path, text)
		if perr == nil {
			var agent []string
			if head.has("agent") {
				if !validArgvList(head.val("agent")) {
					return roleDef{}, refuse("%s: agent is a JSON argv list like [\"pi\"] with no empty words, line breaks or NUL", tilde(path))
				}
				agent, _ = asStrings(head.val("agent"))
			}
			if strings.TrimSpace(body) == "" {
				return roleDef{}, refuse("%s: role %s has no prompt", tilde(path), name)
			}
			if err := checkArgv(name, agent); err != nil {
				return roleDef{}, err
			}
			return roleDef{name: name, body: body, agent: agent}, nil
		} else if !strings.HasPrefix(strings.TrimSpace(text), "---") {
			if strings.TrimSpace(text) == "" {
				return roleDef{}, refuse("%s: role %s has no prompt", tilde(path), name)
			}
			return roleDef{name: name, body: text}, nil
		}
		return roleDef{}, perr
	}
	// hc metadata describes its own launcher, not shp's argv.
	hcPath := filepath.Join(homeDir(), ".config", "herdr-core", "templates", name+".md")
	exists, err = regularFile(hcPath)
	if err != nil {
		return roleDef{}, err
	}
	if exists {
		text, err := readText(hcPath)
		if err != nil {
			return roleDef{}, err
		}
		text = strings.ReplaceAll(text, "\r\n", "\n")
		body := stripFrontmatter(text)
		if strings.TrimSpace(body) != "" && !(body == text && strings.HasPrefix(text, "---\n")) {
			return roleDef{name: name, body: body}, nil
		}
		if explicit {
			return roleDef{}, refuse("%s: empty guide or malformed frontmatter", tilde(hcPath))
		}
	}
	if embedded := embeddedGuide(name); embedded != "" {
		return roleDef{name: name, body: embedded}, nil
	}
	if explicit {
		return roleDef{}, refuse("no such role %q: create %s with the prompt, or use the built-in worker", name, tilde(rolePath(name)))
	}
	return roleDef{}, refuse("no such role %q", name)
}

func stripFrontmatter(text string) string {
	if rest, ok := strings.CutPrefix(text, "---\n"); ok {
		if after, empty := strings.CutPrefix(rest, "---\n"); empty {
			return after
		}
		if end := strings.Index(rest, "\n---\n"); end >= 0 {
			return rest[end+len("\n---\n"):]
		}
	}
	return text
}

// validateWorkflowAgents checks the argv every launched step (and the
// reviewer) will really use.
func validateWorkflowAgents(wf workflow, override []string, space, cfg header) error {
	for i, step := range wf.steps {
		if wf.mode == "single" && i > 0 {
			continue
		}
		var ov []string
		if wf.mode == "single" {
			ov = override
		}
		if err := checkArgv(step, roleAgent(step, wf.roles[step], ov, space, cfg)); err != nil {
			return err
		}
	}
	return checkArgv("reviewer", roleAgent("reviewer", wf.roles["reviewer"], nil, space, cfg))
}

// validateStandalone resolves a standalone task's worker (the named role, or
// the built-in worker) and the reviewer, and checks their argv.
func validateStandalone(role string, override []string, space, cfg header) error {
	explicit := role != ""
	if role == "" {
		role = "worker"
	}
	worker, err := loadRole(role, explicit)
	if err != nil {
		return err
	}
	reviewer, err := loadRole("reviewer", false)
	if err != nil {
		return err
	}
	return validateStandaloneAgents(worker, reviewer, override, space, cfg)
}

func validateStandaloneAgents(worker, reviewer roleDef, override []string, space, cfg header) error {
	if err := checkArgv(worker.name, roleAgent(worker.name, worker, override, space, cfg)); err != nil {
		return err
	}
	return checkArgv("reviewer", roleAgent("reviewer", reviewer, nil, space, cfg))
}

// checkArgv validates an effective argv: a program first, then any words,
// none with a line break or NUL. Stored settings may keep empty positional
// arguments. It is argv, never a shell string, so nothing is evaluated.
func checkArgv(name string, argv []string) error {
	if argv == nil {
		return nil
	}
	if len(argv) == 0 {
		return refuse("role %s: agent is an empty argv list", name)
	}
	for _, word := range argv {
		if strings.ContainsAny(word, "\n\r\x00") {
			return refuse("role %s: agent has an unsafe word", name)
		}
	}
	// What runs is the program env would run, or argv's own: an agent, not a
	// shell or an interpreter told to read its program from stdin.
	// herdr-app passes the first message as an argument, so nothing is typed
	// at launch; typing later is typeSafe's to allow.
	eff, err := unwrapEnv(argv)
	if err != nil {
		return refuse("role %s: %v", name, err)
	}
	exe := filepath.Base(eff[0])
	switch {
	case strings.TrimSpace(eff[0]) == "":
		return refuse("role %s: agent has no program", name)
	case shellProgram(exe):
		return refuse("role %s: agent %q is an interactive shell, not an agent", name, exe)
	case scriptRuntime(exe):
		for _, word := range eff[1:] {
			if readsTerminal(word, "") {
				return refuse("role %s: agent %s reads its program from stdin", name, exe)
			}
			if !strings.HasPrefix(word, "-") {
				break
			}
		}
	}
	return nil
}

// roleAgent is the argv a role runs. A task's own agent wins. For the
// built-in roles (worker, reviewer, assistant) the space's setting for that
// role comes next, before the global role file's agent; a named custom role's
// own agent comes before the space's worker. The config entry is last.
func roleAgent(name string, r roleDef, taskAgent []string, space, cfg header) []string {
	if len(taskAgent) > 0 {
		return taskAgent
	}
	key := "worker"
	switch name {
	case "reviewer":
		key = "reviewer"
	case "assistant", "coordinator":
		key = "coordinator"
	}
	spaceArgv := space.words(key)
	if embeddedGuide(name) != "" && len(spaceArgv) > 0 {
		return spaceArgv
	}
	if len(r.agent) > 0 {
		return r.agent
	}
	if len(spaceArgv) > 0 {
		return spaceArgv
	}
	return cfg.words(key)
}

// workflow is a named, ordered list of roles.
type workflow struct {
	name  string
	steps []string
	mode  string // "single" or "separate"
	roles map[string]roleDef
}

func loadWorkflow(name string) (workflow, error) {
	if err := validName("workflow", name); err != nil {
		return workflow{}, err
	}
	path := workflowPath(name)
	exists, err := regularFile(path)
	if err != nil {
		return workflow{}, err
	}
	if !exists {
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
	if err := resolveRoles(&wf); err != nil {
		return workflow{}, wrap(path, err)
	}
	return wf, nil
}

// resolveRoles reads every step's guide once, plus the reviewer: explicit when
// the workflow names it as its last step, else the default lookup.
func resolveRoles(wf *workflow) error {
	if wf.roles != nil {
		return nil
	}
	roles := map[string]roleDef{}
	for _, step := range wf.steps {
		r, err := loadRole(step, true)
		if err != nil {
			return err
		}
		roles[step] = r
	}
	if _, ok := roles["reviewer"]; !ok {
		r, err := loadRole("reviewer", false)
		if err != nil {
			return err
		}
		roles["reviewer"] = r
	}
	wf.roles = roles
	return nil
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
func workerOpening(t task, launch string) string {
	return fmt.Sprintf("You are the worker for task %s in space %s. Launch: %s.", t.id, t.space, launch)
}

func workerContract(t task, launch string) string {
	return fmt.Sprintf(
		workerOpening(t, launch)+"\n"+
			"Work only in %s on branch %s; do not start other agents.\n"+
			"Only the person accepts, merges, marks done or removes the worktree.\n"+
			"The task file is %s: its header is the state, the Markdown below is the brief.\n"+
			"Report with: shp status %s --launch %s --progress <0-100> --step \"<what you are doing>\" --left <e.g. 20m>\n"+
			"If you need the person, run: shp ask %s --launch %s \"<your question>\" and wait for the answer here.\n"+
			"When your work is committed, run: shp review %s. Its \"to fix\" count (findings at or above must_fix, stored as blocking in shp show %s --json) is what to fix; commit and review again until it is 0, then run: shp ready %s --summary \"<what the person can now do, with verification evidence and outstanding limitations>\".\n"+
			"Review refuses past the rounds limit; then ask the person: only a person passes --again.\n"+
			"Never write, edit or record a review report yourself; if a round fails, run shp review again or ask the person.%s\n",
		expand(t.head.text("worktree")), t.head.text("branch"), tilde(t.path),
		t.id, launch, t.id, launch, t.id, t.id, t.id, manualRecovery(t))
}

// manualRecovery names who may record a report by hand: on an ordinary task
// the person may; a role's or workflow's verdicts come from shp review only.
func manualRecovery(t task) string {
	if t.head.text("role") != "" || t.head.text("workflow") != "" {
		return ""
	}
	return " Only the person records one by hand, with shp reviewed."
}

// dropLines removes boilerplate lines from a guide; blank runs are kept short.
func dropLines(body string, drop func(string) bool) string {
	var kept []string
	for _, line := range strings.Split(body, "\n") {
		if drop(strings.TrimSpace(line)) {
			continue
		}
		kept = append(kept, line)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// ownInstructions is a role's body without the lifecycle lines shp gives
// itself. An override copied from an earlier shipped guide still has them, and
// they would contradict a separate workflow's handoff.
func ownInstructions(r roleDef, t task, launch string) string {
	contract := map[string]bool{}
	for _, line := range strings.Split(workerContract(t, launch), "\n") {
		contract[strings.TrimSpace(line)] = true
	}
	oldOpening := fmt.Sprintf("You are the worker for task %s in space %s.", t.id, t.space)
	oldWork := fmt.Sprintf("Work only in %s on branch %s; do not start other agents.",
		expand(t.head.text("worktree")), t.head.text("branch"))
	oldReview := fmt.Sprintf("When your work is committed, run: shp review %s. Fix what a round finds, commit and review again.", t.id)
	oldReady := fmt.Sprintf("Once a round leaves nothing to fix, run: shp ready %s --summary \"<what the person can now do>\".", t.id)
	oldStatus := fmt.Sprintf("Report with: shp status %s --progress <0-100> --step \"<what you are doing>\" --left <e.g. 20m>", t.id)
	oldAsk := fmt.Sprintf("If you need the person, run: shp ask %s \"<your question>\" and wait for the answer here.", t.id)
	var own []string
	for _, line := range strings.Split(fillRole(r.body, t), "\n") {
		trimmed := strings.TrimSpace(line)
		old := slices.Contains([]string{oldOpening, oldWork, oldReview, oldReady, oldStatus, oldAsk}, trimmed)
		if trimmed == "" || !contract[trimmed] && !old {
			own = append(own, line)
		}
	}
	return strings.Join(own, "\n")
}

func stageOpening(t task, stage, launch string) string {
	return fmt.Sprintf("You are the %s for task %s in space %s. Launch: %s.\n", stage, t.id, t.space, launch)
}

// stepPrompt is the first message for one step of a separate workflow.
func stepPrompt(t task, r roleDef, previous string, final bool, launchID string, prevStage string) string {
	step := r.name
	head := stageOpening(t, step, launchID)
	if prevStage != "" {
		head += fmt.Sprintf("Before changing files, run: shp retire %s %s %s. If it fails, stop and ask the person; do not begin work.\n", t.id, prevStage, launchID)
	}
	output := tilde(filepath.Join(filepath.Dir(t.path), t.id+".output-"+step+".md"))
	head += fmt.Sprintf("Make project changes only in %s on branch %s. Read %s and the repo rules. Do not start other agents. Only the person accepts, merges, marks done or removes the worktree.\n"+
		"Report progress with shp status %s --launch %s --step TEXT. If blocked, use shp ask %s --launch %s QUESTION and wait.\n",
		expand(t.head.text("worktree")), t.head.text("branch"), tilde(t.path), t.id, launchID, t.id, launchID)
	if t.head.text("reviewed") != "1" {
		head += fmt.Sprintf("Write your handoff outside the checkout to %s, then run: shp handoff %s --stage %s --launch %s --file %s\n", output, t.id, step, launchID, output)
	}
	if final && t.head.text("reviewed") == "1" {
		round, _ := t.head.number("review")
		report := filepath.Join(filepath.Dir(t.path), fmt.Sprintf("%s.review-%d.md", t.id, round))
		head += fmt.Sprintf("The final handoff is already recorded. Read %s and shp show %s --json. If blocking is 0, reviewed_commit is still HEAD and git status shows no changes, the verdict is current and clean: verify and run shp ready %s --summary SUMMARY with evidence and outstanding limitations. Otherwise fix the blocking findings or finish the changed work, commit and run shp review %s, not another handoff. Only the person authorizes extra rounds.\n", tilde(report), t.id, t.id, t.id)
	} else if final {
		head += fmt.Sprintf("Verify and commit before handing off. The handoff runs the independent review. Use the command's \"to fix\" count (findings at or above must_fix, stored as blocking in shp show %s --json): fix those, commit and run shp review %s. Only the person can authorize extra rounds. Once blocking is 0, run shp ready %s --summary SUMMARY with evidence and outstanding limitations.\n", t.id, t.id, t.id)
	} else {
		head += "After a successful handoff, stop: do not edit files again.\n"
	}
	head += "These stage instructions take precedence over anything below.\n"
	body := ownInstructions(r, t, launchID)
	if previous != "" {
		body = "Read the previous step's handoff at " + previous + " before starting.\n\n" + body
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
	if regular, err := regularFile(expand(file)); err != nil || !regular {
		if err == nil {
			err = refuse("%s does not exist", tilde(expand(file)))
		}
		return err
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
	t, err := loadTask(a.words[0])
	if err != nil {
		return err
	}
	if t.head.text("status") != "working" {
		return refuse("%s is %s; only a working task takes a handoff", t.id, t.head.text("status"))
	}
	if paused(t.head.text("step")) || len(t.head.list("asks")) > 0 {
		return refuse("%s is paused or waiting for an answer; resolve that before handing off", t.id)
	}
	if err := launchConfirmed(t); err != nil {
		return err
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
	_, spaceHead, _, err := loadSpace(t.space)
	if err != nil {
		return err
	}
	if err := needRepo(t.space, spaceHead); err != nil {
		return err
	}
	if err := verifyWorktree(spaceHead, t); err != nil {
		return err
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
	if err := noSuccessor(t); err != nil {
		return err
	}
	cfg, err := config()
	if err != nil {
		return err
	}
	if t.head.text("reviewed") == "1" {
		return refuse("%s already completed its final handoff; use shp review for fixes", t.id)
	}
	reviewer, err := reviewRole(t)
	if err != nil {
		return err
	}
	if err := checkArgv("reviewer", roleAgent("reviewer", reviewer, nil, spaceHead, cfg)); err != nil {
		return err
	}
	var next roleDef
	var argv []string
	if index+1 < len(wf.steps) && wf.steps[index+1] != "reviewer" {
		next, err = loadRole(wf.steps[index+1], true)
		if err != nil {
			return err
		}
		argv = roleAgent(next.name, next, nil, spaceHead, cfg)
		if err := checkArgv(next.name, argv); err != nil {
			return err
		}
	} else {
		next = reviewer
	}
	if _, err := update(t.id, func(cur *task) error {
		if err := checkHandoffState(t, *cur); err != nil {
			return err
		}
		kept := filepath.Join(filepath.Dir(cur.path), fmt.Sprintf("%s.handoff-%s.md", cur.id, wantStage))
		if err := writeText(kept, string(data)); err != nil {
			return err
		}
		cur.head.set("handoff", filepath.Base(kept))
		return nil
	}); err != nil {
		return err
	}
	handoffPath := tilde(filepath.Join(filepath.Dir(t.path), fmt.Sprintf("%s.handoff-%s.md", t.id, wantStage)))
	if next.name == "reviewer" {
		err = runReview(t.id, a.bools["again"], true, next, cfg)
	} else {
		err = launchNext(t, wf, next, argv, handoffPath)
	}
	if err != nil {
		return err
	}
	fmt.Printf("%s: %s handed off successfully\n", t.id, wantStage)
	return nil
}

func checkHandoffState(before, current task) error {
	if current.head.text("status") != "working" || paused(current.head.text("step")) || len(current.head.list("asks")) > 0 ||
		current.head.text("stage") != before.head.text("stage") || current.head.text("launch_id") != before.head.text("launch_id") {
		return refuse("%s changed while preparing the handoff; check its status and try again", before.id)
	}
	return nil
}

// launchNext uses Herdr's agent-aware first message, never a raw terminal
// send. The successor's first instruction waits for the transfer to finish,
// then retires the predecessor before editing.
func launchNext(t task, wf workflow, r roleDef, argv []string, previous string) error {
	id := t.id
	routing, err := lockTaskFile(id, "routing", false)
	if err != nil {
		return err
	}
	defer routing()
	current, err := loadTask(id)
	if err != nil {
		return err
	}
	if err := checkHandoffState(t, current); err != nil {
		return err
	}
	step := r.name
	previousStage := t.head.text("stage")
	workspace := t.head.text("workspace")
	if workspace == "" {
		return refuse("%s has no workspace yet; start it first", id)
	}
	launchID, err := newAskID()
	if err != nil {
		return err
	}
	prompt := stepPrompt(t, r, previous, step == lastWorkingStep(wf), launchID, previousStage)
	prevLaunchID := t.head.text("launch_id")
	// Record the pending successor before asking Herdr for its tab, so a
	// lost reply or crash cannot lead to a second successor on retry.
	if err := setSuccessor(id, "pending"); err != nil {
		removeLaunchArgv(id, launchID)
		return err
	}
	terminal, tabReply, err := openStepTab(t, step, argv, workspace, prompt)
	if err != nil {
		var reported herdrError
		if terminal != "" {
			if stopErr := stopTerminal(terminal); stopErr != nil {
				_ = setSuccessorUncertain(id, "herdr-app gave no definite reply")
				return refuse("%s: the successor launch failed and its terminal %s could not be stopped: %v; close it, then remove the successor and successor_uncertain lines from %s and retry", id, terminal, stopErr, tilde(t.path))
			}
			_ = setSuccessor(id, "")
			removeLaunchArgv(id, launchID)
			return err
		}
		if errors.As(err, &reported) && reported.structured {
			_ = setSuccessor(id, "")
			removeLaunchArgv(id, launchID)
			return err
		}
		_ = setSuccessorUncertain(id, "herdr-app gave no definite reply")
		return refuse("%s: the successor launch outcome is unknown; check Herdr for a new %s tab, close it, then remove the successor and successor_uncertain lines from %s and retry the handoff", id, step, tilde(t.path))
	}
	// Until it takes over, the task names the new terminal, so no retry
	// starts a second successor beside one that would not stop.
	if err := setSuccessor(id, terminal); err != nil {
		removeLaunchArgv(id, launchID)
		if stopErr := stopTerminal(terminal); stopErr != nil {
			return errors.Join(err, stopErr)
		}
		return err
	}
	fail := func(err error) error {
		if stopErr := stopTerminal(terminal); stopErr != nil {
			return errors.Join(err, stopErr)
		}
		removeLaunchArgv(id, launchID)
		return errors.Join(err, setSuccessor(id, ""))
	}
	if _, err := hc("label", terminal, "herdr.task="+t.id, "herdr.role="+step, "herdr.stage="+step, "herdr.launch="+launchID); err != nil {
		return fail(err)
	}
	successor := agent{argv: argv, folder: expand(t.head.text("worktree"))}
	delivered, err := awaitMessage(terminal, id, successor, prompt, successorAttempts, tabReply)
	if err != nil {
		return fail(err)
	}
	live, err := hcJSON("get", terminal)
	if err != nil {
		return fail(err)
	}
	successor.promptHash = textHash(prompt)
	if !delivered.holds(successor, live) {
		return fail(refuse("%s: the successor is not running the acknowledged agent", id))
	}
	if err := writeArgvFile(launchArgvPath(id, launchID), argv); err != nil {
		return fail(err)
	}
	if _, err := update(id, func(cur *task) error {
		if err := checkHandoffState(t, *cur); err != nil {
			return err
		}
		cur.head.set("stage", step)
		cur.head.set("role", step)
		cur.head.set("launch_id", launchID)
		cur.head.set("successor", nil)
		cur.head.set("successor_uncertain", nil)
		cur.head.set("previous_stage", previousStage)
		cur.head.set("previous_launch", prevLaunchID)
		cur.head.set("handoff_in", fmt.Sprintf("%s.handoff-%s.md", t.id, previousStage))
		cur.head.set("step", "workflow "+wf.name+": "+step)
		cur.head.set("prompt_sha", textHash(prompt))
		cur.head.set("resumed_session", nil)
		setAgent(&cur.head, delivered.pid, delivered.program)
		return nil
	}); err != nil {
		return fail(err)
	}
	removeLaunchArgv(id, prevLaunchID)
	return nil
}

func setSuccessorUncertain(id, msg string) error {
	_, err := update(id, func(cur *task) error {
		cur.head.set("successor", "pending")
		cur.head.set("successor_uncertain", msg)
		return nil
	})
	return err
}

func setSuccessor(id, terminal string) error {
	_, err := update(id, func(cur *task) error {
		if terminal == "" {
			cur.head.set("successor", nil)
		} else {
			cur.head.set("successor", terminal)
		}
		return nil
	})
	return err
}

// noSuccessor refuses while a successor that never took over is still live.
func noSuccessor(t task) error {
	terminal := t.head.text("successor")
	if terminal == "pending" || t.head.text("successor_uncertain") != "" {
		msg := t.head.text("successor_uncertain")
		if msg == "" {
			msg = "the launch did not finish"
		}
		return refuse("%s: a successor launch has an unknown outcome (%s); check Herdr for a new tab, close it, then remove the successor and successor_uncertain lines from %s and retry the handoff", t.id, msg, tilde(t.path))
	}
	if terminal == "" {
		return nil
	}
	if err := confirmStopped(terminal); err != nil {
		return refuse("%s: an unfinished handoff left its successor: %v", t.id, err)
	}
	return nil
}

func openStepTab(t task, step string, argv []string, workspace, prompt string) (string, map[string]any, error) {
	reply, err := herdrApp("tab.new", map[string]any{
		"name":   strings.ToUpper(step[:1]) + step[1:],
		"space":  workspace,
		"folder": expand(t.head.text("worktree")),
		"argv":   argv,
		"task":   prompt,
	})
	terminal, _ := reply["terminal"].(string)
	if err != nil {
		return terminal, reply, err
	}
	if terminal == "" {
		return "", reply, refuse("herdr-app made no terminal for %s's %s step", t.id, step)
	}
	return terminal, reply, nil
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
	unlock, err := lockTaskFile(id, "operation", true)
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
	if status := t.head.text("status"); status != "working" {
		return refuse("%s is %s; wait before starting work", id, status)
	}
	if err := notWaiting(t); err != nil {
		return err
	}
	if err := stopStage(id, stage, t.head.text("previous_launch")); err != nil {
		return err
	}
	current, err := loadTask(id)
	if err != nil {
		return err
	}
	return checkHandoffState(t, current)
}
