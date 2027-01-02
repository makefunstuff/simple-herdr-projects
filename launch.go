package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// holdingStatuses are the statuses whose task takes a running slot.
var holdingStatuses = map[string]bool{
	"working": true,
	"needs":   true,
	"ready":   true,
	"merging": true,
}

// noSlot is a queued task that has to wait for a free slot.
type noSlot string

func (n noSlot) Error() string { return string(n) }

// workerTerminal is the live terminal of a task's worker, if any.
func workerTerminal(id string) (string, error) {
	alive, err := liveTerminals("herdr.role=worker", "herdr.task="+id)
	if err != nil {
		return "", err
	}
	if len(alive) > 1 {
		return "", refuse("%s has %d live workers: %s", id, len(alive), strings.Join(alive, ", "))
	}
	if len(alive) == 0 {
		return "", nil
	}
	return alive[0], nil
}

func taskSeparate(t task) (bool, error) {
	if t.head.text("workflow") == "" {
		return false, nil
	}
	wf, err := workflowForTask(t)
	return err == nil && wf.mode == "separate", err
}

// currentTerminal is the terminal to talk to for a task: exactly one live
// terminal for its current workflow stage, or the worker otherwise.
func currentTerminal(id string) (string, error) {
	t, err := loadTask(id)
	if err != nil {
		return "", err
	}
	separate, err := taskSeparate(t)
	if err != nil {
		return "", err
	}
	if separate {
		stage := t.head.text("stage")
		if stage == "" {
			wf, err := workflowForTask(t)
			if err != nil {
				return "", err
			}
			stage = wf.steps[0]
		}
		labels := []string{"herdr.task=" + id, "herdr.stage=" + stage}
		if launch := t.head.text("launch_id"); launch != "" {
			labels = append(labels, "herdr.launch="+launch)
		}
		found, err := liveTerminals(labels...)
		if err != nil {
			return "", err
		}
		if len(found) > 1 {
			return "", refuse("%s has %d live terminals for stage %s", id, len(found), stage)
		}
		if len(found) == 1 {
			return found[0], nil
		}
		return "", nil
	}
	return workerTerminal(id)
}

// liveTerminals are the addresses of the live terminals with all these labels.
func liveTerminals(labels ...string) ([]string, error) {
	argv := []string{"ls"}
	for _, label := range labels {
		argv = append(argv, "--label", label)
	}
	found, err := hcJSON(argv...)
	if err != nil {
		return nil, err
	}
	terminals, ok := found["terminals"].([]any)
	if !ok {
		return nil, refuse("hc ls returned no terminal list")
	}
	// An entry shp cannot read might be a live agent: refuse rather than
	// act as if it were not there.
	var alive []string
	for _, item := range terminals {
		terminal, _ := item.(map[string]any)
		address, _ := terminal["address"].(string)
		state, _ := terminal["state"].(string)
		switch {
		case state == "":
			return nil, refuse("hc ls listed a terminal without a state")
		case state == "live" && address == "":
			return nil, refuse("hc ls listed a live terminal without an address")
		case state == "live" && strings.Contains(address, "/"):
			// local terminals only; machine-qualified ones belong elsewhere
		case state == "live":
			alive = append(alive, address)
		}
	}
	return alive, nil
}

// branchExists reports whether a repo has a local branch.
func branchExists(repo, branch string) bool {
	_, _, err := run("git", "-C", repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

// commonDir is where a checkout's shared git objects live.
func commonDir(path string) (string, error) {
	text, err := git("-C", path, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", err
	}
	text = strings.TrimSpace(text)
	if !filepath.IsAbs(text) {
		text = filepath.Join(path, text)
	}
	return resolveDir(text)
}

// verifyWorktree checks an existing checkout is the task's own branch in the
// space's repo.
func verifyWorktree(spaceHead header, t task) error {
	repo, err := resolveDir(expand(spaceHead.text("folder")))
	if err != nil {
		return err
	}
	worktree := expand(t.head.text("worktree"))
	branch := t.head.text("branch")
	if !exists(worktree) {
		return refuse("%s has no worktree at %s", t.id, tilde(worktree))
	}
	where, err := resolveDir(worktree)
	if err != nil {
		return err
	}
	if repo == where {
		return refuse("%s: its worktree is the repo itself", t.id)
	}
	top, err := git("-C", worktree, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	if top, err := resolveDir(strings.TrimSpace(top)); err != nil || top != where {
		return refuse("%s is not the top of a checkout", tilde(worktree))
	}
	current, err := git("-C", worktree, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return err
	}
	if current = strings.TrimSpace(current); current != branch {
		return refuse("%s exists on %s, not %s", tilde(worktree), current, branch)
	}
	here, err := commonDir(worktree)
	if err != nil {
		return err
	}
	there, err := commonDir(repo)
	if err != nil {
		return err
	}
	if here != there {
		return refuse("%s belongs to another repo, not %s", tilde(worktree), tilde(repo))
	}
	return nil
}

// makeWorktree creates a task's worktree, or checks the one it has.
func makeWorktree(spaceHead header, t task) error {
	repo, err := resolveDir(expand(spaceHead.text("folder")))
	if err != nil {
		return err
	}
	worktree := expand(t.head.text("worktree"))
	branch := t.head.text("branch")
	if exists(worktree) {
		return verifyWorktree(spaceHead, t)
	}
	if branchExists(repo, branch) {
		return refuse("branch %s already exists", branch)
	}
	startRef := spaceHead.text("base")
	if spaceHead.text("merge") == "pr" {
		syncBase(repo, startRef)
		// Use the full remote ref only when it exists, differs from the
		// local base, and the local base can fast-forward to it. This
		// avoids --track on the new task branch.
		remoteRef := "refs/remotes/origin/" + startRef
		localHead, localErr := git("-C", repo, "rev-parse", "--verify", "--quiet", startRef+"^{commit}")
		remoteHead, remoteErr := git("-C", repo, "rev-parse", "--verify", "--quiet", remoteRef+"^{commit}")
		if localErr == nil && remoteErr == nil &&
			strings.TrimSpace(localHead) != strings.TrimSpace(remoteHead) {
			if _, err := git("-C", repo, "merge-base", "--is-ancestor", startRef, remoteRef); err == nil {
				startRef = remoteRef
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		return wrap(filepath.Dir(worktree), err)
	}
	_, err = git("-C", repo, "worktree", "add", "--no-track", "-b", branch, worktree, startRef)
	return err
}

// start makes the worktree and launches the worker; a queued start also takes a slot.
func start(id string, queued bool) (task, error) {
	operation, err := taskOperation(id)
	if err != nil {
		return task{}, err
	}
	defer operation()
	routing, err := lockTaskFile(id, "routing", false)
	if err != nil {
		return task{}, err
	}
	defer routing()
	t, err := loadTask(id)
	if err != nil {
		return task{}, err
	}
	for _, key := range []string{"title", "branch", "worktree"} {
		if t.head.text(key) == "" {
			return task{}, refuse("%s has no %s", tilde(t.path), key)
		}
	}
	if err := startable(t); err != nil {
		return task{}, err
	}
	_, spaceHead, _, err := loadSpace(t.space)
	if err != nil {
		return task{}, err
	}
	if err := needRepo(t.space, spaceHead); err != nil {
		return task{}, err
	}
	plan, err := prepareLaunch(t, spaceHead)
	if err != nil {
		return task{}, err
	}
	if err := noSuccessor(t); err != nil {
		return task{}, err
	}
	if err := noOrphan(t); err != nil {
		return task{}, err
	}
	if err := noUncertain(t); err != nil {
		return task{}, err
	}
	if err := noPendingLaunch(t); err != nil {
		return task{}, err
	}
	if plan.separate {
		live, err := liveTerminals("herdr.task="+id, "herdr.stage="+plan.role)
		if err != nil {
			return task{}, err
		}
		if len(live) > 0 {
			return task{}, refuse("%s already has a live worker for stage %s (%s); close it before restarting", id, plan.role, strings.Join(live, ", "))
		}
	} else {
		live, err := workerTerminal(id)
		if err != nil {
			return task{}, err
		}
		if live != "" {
			return task{}, refuse("%s already has a live worker (%s); say to it, or kill it first", id, live)
		}
	}
	// An interrupt, as from Ctrl-C, must not leave the task working with no
	// worker: hold it until the launch ends, put the task back, then stop shp.
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(interrupt)
	t, previous, err := claim(t, queued)
	if err != nil {
		return task{}, err
	}
	oldSpace := t.head.text("workspace")
	workspace, terminal, err := launch(spaceHead, t, plan)
	interrupted := len(interrupt) > 0
	if err == nil && interrupted {
		err = refuse("%s: interrupted while starting", id)
	}
	if err != nil {
		var unknown uncertainLaunch
		if errors.As(err, &unknown) {
			saveErr := markUncertain(id, unknown.reason)
			msg := refuse("%s: launch outcome is unknown (%s); check Herdr for a new workspace or tab, close it, then remove pending_launch and uncertain from %s and set the task to todo", id, unknown.reason, tilde(t.path))
			if saveErr != nil {
				return task{}, errors.Join(msg, saveErr)
			}
			if interrupted {
				fmt.Fprintf(os.Stderr, "shp: %v\n", msg)
				os.Exit(130)
			}
			return task{}, msg
		}
		if undoErr := release(t, previous, workspace, terminal, plan.launchID); undoErr != nil {
			fmt.Fprintf(os.Stderr, "shp: %s was not put back to %s: %v\n", id, previous, undoErr)
			err = errors.Join(err, undoErr)
		}
		if interrupted {
			fmt.Fprintf(os.Stderr, "shp: %v\n", err)
			os.Exit(130) // a stopped tick starts nothing more
		}
		return task{}, err
	}

	// Earlier launches' argv goes only once nothing can roll back to it.
	pruneLaunchArgv(id, plan.launchID)
	t, err = loadTask(id)
	if err != nil {
		return task{}, err
	}
	// A restarted task's old space goes only once the new one is recorded:
	// closing it may end the shell this runs in.
	if oldSpace != workspace {
		closeSpace(id, oldSpace)
	}
	return t, nil
}

// startable refuses a task that is not todo or queued.
func startable(t task) error {
	if status := t.head.text("status"); status != "todo" && status != "queued" {
		return refuse("%s is %s; only todo or queued starts (edit %s)", t.id, status, tilde(t.path))
	}
	return nil
}

// claim marks a task working under the lock, so no other start takes it, and
// returns the status it had. A queued task also needs a free slot.
func claim(before task, queued bool) (task, string, error) {
	unlock, err := lock()
	if err != nil {
		return task{}, "", err
	}
	defer unlock()
	t, err := loadTask(before.id)
	if err != nil {
		return task{}, "", err
	}
	if err := startable(t); err != nil {
		return task{}, "", err
	}
	// The prompt and argv were prepared from this task. Do not launch them
	// against a different role, stage, worktree or waiting state.
	for _, key := range []string{"role", "workflow", "workflow_mode", "workflow_steps", "stage", "launch_id", "agent", "branch", "worktree", "asks", "step"} {
		if quote(t.head.val(key)) != quote(before.head.val(key)) {
			return task{}, "", refuse("%s changed while preparing its launch; start again", t.id)
		}
	}
	if queued {
		cfg, err := config()
		if err != nil {
			return task{}, "", err
		}
		maxRunning, _ := cfg.number("max_running")
		running := 0
		tasks, _ := allTasks()
		for _, held := range tasks {
			if holdingStatuses[held.head.text("status")] {
				running++
			}
		}
		if running >= maxRunning {
			return task{}, "", noSlot(fmt.Sprintf("%s waits: max_running is %d", t.id, maxRunning))
		}
	}
	previous := t.head.text("status")
	t.head.set("status", "working")
	if err := writeText(t.path, render(t.head, t.body)); err != nil {
		return task{}, "", err
	}
	return t, previous, nil
}

// launchArgvPath keys a launch's argv by its launch id, so a new launch
// never replaces the snapshot the persisted task still selects.
func launchArgvPath(id, launch string) string {
	if launch == "" {
		launch = "none"
	}
	return filepath.Join(store(), "."+id+".launch-"+launch+".argv.json")
}

func removeLaunchArgv(id, launch string) {
	if launch != "" {
		_ = os.Remove(launchArgvPath(id, launch))
	}
}

// launchArgvFiles lists the argv every launch of a task left, including
// launches whose outcome was never settled.
func launchArgvFiles(id string) []string {
	if !taskID.MatchString(id) {
		return nil
	}
	paths, _ := filepath.Glob(filepath.Join(store(), "."+id+".launch-*.argv.json"))
	return paths
}

// pruneLaunchArgv removes every argv a task's launches left but keep's.
func pruneLaunchArgv(id, keep string) {
	for _, path := range launchArgvFiles(id) {
		if path != launchArgvPath(id, keep) {
			_ = os.Remove(path)
		}
	}
}

// removeFiles removes files listed earlier, such as the argv of a finished
// task's launches taken before it was marked done: a reopen may launch again
// meanwhile, and its argv must stay.
func removeFiles(paths []string) {
	for _, path := range paths {
		_ = os.Remove(path)
	}
}

// taskArgv uses the launch snapshot for live routing and resume. Role edits
// apply on the next launch, not to an agent which is already running.
func taskArgv(t task) ([]string, error) {
	if launch := t.head.text("launch_id"); launch != "" {
		argv, ok, err := readArgvFile(launchArgvPath(t.id, launch))
		if err != nil {
			return nil, err
		}
		if ok {
			return argv, nil
		}
	}
	// Tasks launched before argv snapshots keep the agent they were launched
	// with: their own override or the worker setting, never a newer role
	// file. Only they need the space and config to read.
	if t.head.text("launch_id") == "" && t.head.text("workflow") == "" && t.head.text("role") == "" {
		argv := t.head.words("agent")
		if len(argv) == 0 {
			// A space that will not read must not quietly fall back to the
			// global worker, which could run the wrong agent.
			_, space, _, err := loadSpace(t.space)
			if err != nil {
				return nil, refuse("%s: its space %s will not read: %v", t.id, t.space, err)
			}
			argv = space.words("worker")
		}
		if len(argv) == 0 {
			cfg, err := config()
			if err != nil {
				return nil, err
			}
			argv = cfg.words("worker")
		}
		return argv, checkArgv(t.id, argv)
	}
	if launch := t.head.text("launch_id"); launch != "" {
		return nil, refuse("%s: its launch %s has no saved argv; close its tab, set the task to todo and run shp start %s", t.id, launch, t.id)
	}
	return nil, refuse("%s: its role is unknown; reset the task to todo and run shp start %s", t.id, t.id)
}

func standaloneRole(t task) (roleDef, error) {
	name := t.head.text("role")
	if err := validateTaskRole(name, "", ""); err != nil {
		return roleDef{}, err
	}
	if name != "" {
		return loadRole(name, true)
	}
	return loadRole("worker", false)
}

func workerStage(t task, wf workflow) (string, error) {
	stage := t.head.text("stage")
	if err := validateTaskRole(t.head.text("role"), wf.name, stage); err != nil {
		return "", err
	}
	if wf.mode == "separate" && len(t.head.words("agent")) != 0 {
		return "", refuse("%s: separate workflows use per-role argv, not a task agent override", t.id)
	}
	if stage != "" && (!slices.Contains(wf.steps, stage) || stage == "reviewer") {
		return "", refuse("%s: saved stage %q is not a worker step of %s", t.id, stage, wf.name)
	}
	if stage == "" {
		stage = wf.steps[0]
	}
	return stage, nil
}

type workerLaunch struct {
	role, prompt, launchID string
	argv, labels           []string
	separate               bool
}

func prepareLaunch(t task, spaceHead header) (workerLaunch, error) {
	p := workerLaunch{labels: []string{"herdr.role=worker"}}
	cfg, err := config()
	if err != nil {
		return p, err
	}
	p.launchID, err = newLaunchID(t.head.text("launch_id"))
	if err != nil {
		return p, err
	}
	var selected roleDef
	if t.head.text("workflow") == "" {
		selected, err = standaloneRole(t)
		if err != nil {
			return p, err
		}
		p.prompt = workerContract(t, p.launchID) + "\n" + ownInstructions(selected, t, p.launchID)
	} else {
		wf, err := workflowForTask(t)
		if err != nil {
			return p, err
		}
		stage, err := workerStage(t, wf)
		if err != nil {
			return p, err
		}
		p.separate = wf.mode == "separate"
		if err := resolveRoles(&wf); err != nil {
			return p, err
		}
		if err := validateWorkflowAgents(wf, t.head.words("agent"), spaceHead, cfg); err != nil {
			return p, err
		}
		selected = wf.roles[stage]
		if !p.separate {
			selected = wf.roles[wf.steps[0]]
		}
		if p.separate {
			var previous string
			if index := slices.Index(wf.steps, stage); index > 0 {
				want := fmt.Sprintf("%s.handoff-%s.md", t.id, wf.steps[index-1])
				if saved := t.head.text("handoff_in"); saved != "" && saved != want {
					return p, refuse("%s: saved input %q is not for stage %s", t.id, saved, wf.steps[index-1])
				}
				if regular, err := regularFile(filepath.Join(filepath.Dir(t.path), want)); err != nil || !regular {
					if err == nil {
						err = refuse("%s: its saved input %s is missing", t.id, want)
					}
					return p, err
				}
				previous = tilde(filepath.Join(filepath.Dir(t.path), want))
			}
			p.prompt = stepPrompt(t, selected, previous, stage == lastWorkingStep(wf), p.launchID, "")
			p.labels = []string{"herdr.role=" + stage, "herdr.stage=" + stage, "herdr.launch=" + p.launchID}
		} else {
			p.prompt = workerContract(t, p.launchID) + "\nFollow these steps in order. As you begin each one, run: shp status " + t.id + " --stage <step> --launch " + p.launchID + "\n"
			if saved := t.head.text("stage"); saved != "" {
				p.prompt += "An earlier session had reached " + saved + "; check its work and continue from there.\n"
			}
			var parts []string
			for _, name := range wf.steps {
				parts = append(parts, "Step "+name+":\n"+ownInstructions(wf.roles[name], t, p.launchID))
			}
			p.prompt += "\n" + strings.Join(parts, "\n---\n")
		}
	}
	if paused(t.head.text("step")) || len(t.head.list("asks")) > 0 {
		opening, rest, _ := strings.Cut(p.prompt, "\n")
		p.prompt = opening + "\nThis task is paused or waiting for an answer. Do not work or hand off until the person tells you to continue.\n" + rest
	}
	if t.head.text("workflow") == "" {
		reviewer, err := loadRole("reviewer", false)
		if err != nil {
			return p, err
		}
		if err := validateStandaloneAgents(selected, reviewer, t.head.words("agent"), spaceHead, cfg); err != nil {
			return p, err
		}
	}
	p.role = selected.name
	p.argv = roleAgent(p.role, selected, t.head.words("agent"), spaceHead, cfg)
	return p, checkArgv(p.role, p.argv)
}

// launch makes the worktree and opens the worker in its own Herdr space.
func launch(spaceHead header, t task, plan workerLaunch) (string, string, error) {
	if err := makeWorktree(spaceHead, t); err != nil {
		return "", "", err
	}
	if err := writeArgvFile(launchArgvPath(t.id, plan.launchID), plan.argv); err != nil {
		return "", "", err
	}
	if previous := t.head.text("previous_stage"); plan.separate && previous != "" {
		if err := stopStage(t.id, previous, t.head.text("previous_launch")); err != nil {
			return "", "", err
		}
	}
	if t.head.text("workspace") != "" {
		killTerminals(t.id)
	}
	if _, err := update(t.id, func(cur *task) error {
		// Nothing launches for a task changed meanwhile, as by shp done.
		if status := cur.head.text("status"); status != "working" {
			return refuse("%s changed during launch (now %s)", t.id, status)
		}
		stage := plan.role
		if saved := cur.head.text("stage"); saved != "" && cur.head.text("workflow") != "" && !plan.separate {
			stage = saved // one session does every step, and reports which
		}
		if cur.head.text("workflow") != "" || cur.head.text("role") != "" {
			cur.head.set("role", stage)
			cur.head.set("stage", stage)
		}
		cur.head.set("launch_id", plan.launchID)
		cur.head.set("pending_launch", plan.launchID)
		cur.head.set("orphan", nil)
		cur.head.set("orphan_workspace", nil)
		return nil
	}); err != nil {
		return "", "", err
	}
	reply, err := herdrApp("space.new", map[string]any{
		"name":   t.id + " · " + t.head.text("title"),
		"folder": expand(t.head.text("worktree")),
		"tab":    "Chat",
		"argv":   plan.argv,
		"task":   plan.prompt,
		"focus":  false,
	})
	terminal, _ := reply["terminal"].(string)
	workspace, _ := reply["space"].(string)
	if err != nil {
		if terminal != "" || workspace != "" {
			// Partial creation: keep the IDs so release can clean it up.
			return workspace, terminal, err
		}
		var reported herdrError
		if errors.As(err, &reported) && reported.structured {
			return "", "", err
		}
		return "", "", uncertainLaunch{"herdr-app gave no definite reply"}
	}
	if terminal == "" {
		// A reply that names no terminal is an unknown outcome: the launcher
		// may have opened the tab. Never put this back for an automatic retry.
		return workspace, terminal, uncertainLaunch{"herdr-app named no terminal"}
	}
	if plan.separate && workspace == "" {
		return "", terminal, refuse("herdr-app made no workspace for %s's separate workflow", t.id)
	}
	// A terminal that did not take its task is stopped at once, before its
	// space is closed.
	stop := func(err error) (string, string, error) {
		kill([]string{terminal})
		return workspace, terminal, err
	}
	exited := refuse("%s: the worker exited right after launch", t.id)
	if _, err := hc(append([]string{"label", terminal, "herdr.task=" + t.id}, plan.labels...)...); err != nil {
		return stop(err)
	}
	if _, err := update(t.id, func(cur *task) error {
		status := cur.head.text("status")
		if (status != "working" && status != "needs") || plan.separate && cur.head.text("launch_id") != plan.launchID {
			return refuse("%s changed during launch; closing the new workspace", t.id)
		}
		var recorded any
		if workspace != "" {
			recorded = workspace
		}
		cur.head.set("workspace", recorded)
		cur.head.set("orphan", nil)
		cur.head.set("prompt_sha", textHash(plan.prompt))
		cur.head.set("resumed_session", nil)
		return nil
	}); err != nil {
		return workspace, terminal, err
	}
	worker := agent{argv: plan.argv, folder: expand(t.head.text("worktree"))}
	attempts := deliveryAttempts
	if plan.separate {
		attempts = successorAttempts
	}
	delivered, err := awaitMessage(terminal, t.id, worker, plan.prompt, attempts, reply)
	if err != nil {
		var quiet quietExit
		if errors.As(err, &quiet) && quiet.exited() {
			err = exited
		}
		return stop(err)
	}
	reply, err = hcJSON("get", terminal)
	if err != nil {
		return stop(err)
	}
	worker.promptHash = textHash(plan.prompt)
	if !delivered.holds(worker, reply) {
		if reply["state"] != "live" || bareShell(reply) {
			return stop(exited)
		}
		return stop(refuse("%s: the worker is not running the acknowledged agent", t.id))
	}
	if len(t.head.list("asks")) > 0 {
		if _, err := update(t.id, func(cur *task) error {
			if cur.head.text("status") == "working" && len(cur.head.list("asks")) > 0 {
				cur.head.set("status", "needs")
			}
			return nil
		}); err != nil {
			return workspace, terminal, err
		}
	}
	if workspace != "" {
		openTaskTabs(t, workspace)
	}
	// The agent may have exited while its tabs opened.
	reply, err = hcJSON("get", terminal)
	if err != nil {
		killTerminals(t.id) // also the shells opened for this task's tabs
		return workspace, terminal, err
	}
	if !delivered.holds(worker, reply) {
		killTerminals(t.id)
		return workspace, terminal, refuse("%s: the worker exited during launch", t.id)
	}
	if _, err := update(t.id, func(cur *task) error {
		cur.head.set("pending_launch", nil)
		cur.head.set("uncertain", nil)
		setAgent(&cur.head, delivered.pid, delivered.program)
		return nil
	}); err != nil {
		return workspace, terminal, err
	}
	return workspace, terminal, nil
}

// uncertainLaunch is a space.new reply shp cannot trust; the task stays
// working and out of the queue until a person checks for the workspace.
type uncertainLaunch struct{ reason string }

func (u uncertainLaunch) Error() string { return u.reason }

func markUncertain(id, msg string) error {
	_, err := update(id, func(cur *task) error {
		cur.head.set("uncertain", msg)
		return nil
	})
	return err
}

func noPendingLaunch(t task) error {
	launch := t.head.text("pending_launch")
	if launch == "" {
		return nil
	}
	if orphan := t.head.text("orphan"); orphan != "" {
		if err := confirmStopped(orphan); err != nil {
			return refuse("%s: its launch %s has not been confirmed; close terminal %s, then clear pending_launch, orphan and orphan_workspace in %s", t.id, launch, orphan, tilde(t.path))
		}
	}
	oldWorkspace := t.head.text("orphan_workspace")
	if oldWorkspace != "" {
		open, err := openSpace(oldWorkspace)
		if err != nil {
			return refuse("%s: cannot confirm workspace %s is closed: %v", t.id, oldWorkspace, err)
		}
		if open != nil {
			return refuse("%s: workspace %s from its failed launch is still open; close it before retrying", t.id, oldWorkspace)
		}
	}
	if t.head.text("orphan") == "" && oldWorkspace == "" {
		return refuse("%s: its launch %s has not been confirmed; check Herdr for its workspace or tab, close it, then remove the pending_launch line from %s", t.id, launch, tilde(t.path))
	}
	return nil
}

func noUncertain(t task) error {
	if msg := t.head.text("uncertain"); msg != "" {
		return refuse("%s: its last launch outcome is unknown (%s); check Herdr for its workspace, close it, then remove the pending_launch and uncertain lines from %s", t.id, msg, tilde(t.path))
	}
	return nil
}

// markOrphan names a terminal a failed launch could not stop, so no retry
// starts another writer while it may still be live.
func markOrphans(id, terminal, workspace string, workspaceOpen bool) error {
	_, err := update(id, func(cur *task) error {
		if terminal != "" {
			cur.head.set("orphan", terminal)
		}
		if workspaceOpen && workspace != "" {
			cur.head.set("orphan_workspace", workspace)
		}
		return nil
	})
	return err
}

func noOrphan(t task) error {
	terminal := t.head.text("orphan")
	if terminal == "" {
		return nil
	}
	if err := confirmStopped(terminal); err != nil {
		return refuse("%s: an unfinished launch left terminal %s: %v", t.id, terminal, err)
	}
	return nil
}

// launchConfirmed refuses work on a task whose launch was never confirmed.
func launchConfirmed(t task) error {
	if t.head.text("pending_launch") != "" || t.head.text("uncertain") != "" || t.head.text("orphan") != "" || t.head.text("orphan_workspace") != "" {
		return refuse("%s: its launch is not confirmed; check Herdr for its workspace or tab, close it, then clear pending_launch, uncertain, orphan and orphan_workspace in %s and restart", t.id, tilde(t.path))
	}
	return nil
}

// cleanupTerminal stops a partially created terminal and names it if it will
// not stop.
func cleanupTerminal(terminal string, cause error) error {
	if terminal == "" {
		return cause
	}
	if err := stopTerminal(terminal); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

// stopTerminal kills a terminal and confirms it is gone, so nothing else is
// started beside an agent that may still be writing.
func stopTerminal(terminal string) error {
	if _, err := hc("kill", terminal); err != nil {
		return refuse("cannot stop %s: %v; close it before retrying", terminal, err)
	}
	return confirmStopped(terminal)
}

func confirmStopped(terminal string) error {
	live, err := liveTerminals()
	if err != nil {
		return refuse("cannot confirm %s stopped: %v", terminal, err)
	}
	if slices.Contains(live, terminal) {
		return refuse("%s is still live; close it before retrying", terminal)
	}
	return nil
}

// release undoes a failed launch: it closes the space and puts the task back,
// unless the worker got far enough to ask something. Closing is best effort:
// the space may already be gone.
func release(before task, previous, workspace, terminal, launchID string) error {
	var err error
	var closeErr, termErr error
	if workspace != "" {
		_, closeErr = herdrApp("space.close", map[string]any{"id": workspace, "confirmed": true})
		if closeErr == nil {
			if open, lsErr := openSpace(workspace); lsErr != nil {
				closeErr = lsErr
			} else if open != nil {
				closeErr = refuse("workspace %s is still open", workspace)
			}
		}
	}
	// Checked by address: a failed launch may never have gained its labels.
	if terminal != "" {
		if closeErr == nil && workspace != "" {
			if cErr := confirmStopped(terminal); cErr != nil {
				termErr = stopTerminal(terminal)
			}
		} else {
			termErr = stopTerminal(terminal)
		}
	}
	if closeErr != nil || termErr != nil {
		err := errors.Join(closeErr, termErr)
		if orphanErr := markOrphans(before.id, terminal, workspace, closeErr != nil); orphanErr != nil {
			err = errors.Join(err, orphanErr)
		}
		return err
	}
	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	t, err := loadTask(before.id)
	if err != nil {
		return err
	}
	if t.head.text("launch_id") != launchID {
		if t.head.text("status") == "working" && t.head.text("pending_launch") == "" &&
			t.head.text("launch_id") == before.head.text("launch_id") {
			t.head.set("status", previous)
			if err := writeText(t.path, render(t.head, t.body)); err != nil {
				return err
			}
			removeLaunchArgv(before.id, launchID)
		}
		return nil
	}
	for _, key := range []string{"workspace", "role", "stage", "launch_id", "orphan", "orphan_workspace", "pending_launch", "prompt_sha", "resumed_session", "agent_pid", "agent_program"} {
		if before.head.has(key) {
			t.head.set(key, before.head.val(key))
			continue
		}
		for i, f := range t.head.fields {
			if f.key == key {
				t.head.fields = append(t.head.fields[:i], t.head.fields[i+1:]...)
				break
			}
		}
	}
	// This launch set working, or needs again for a question it kept open.
	if status := t.head.text("status"); status == "working" || status == "needs" && previous != "needs" {
		t.head.set("status", previous)
	}
	if err := writeText(t.path, render(t.head, t.body)); err != nil {
		return err
	}
	removeLaunchArgv(before.id, launchID)
	return nil
}

func startCmd(raw []string) error {
	a, err := parseArgs(raw, nil, nil)
	if err != nil {
		return err
	}
	if len(a.words) != 1 {
		return usage("start takes one task id")
	}
	t, err := start(a.words[0], false)
	if err != nil {
		return err
	}
	fmt.Println(taskLine(t.head))
	return nil
}

// gatesClear says a task's parent and every after task are done.
func gatesClear(t task, byID map[string]header) bool {
	waiting := append([]string(nil), t.head.words("after")...)
	if parent := t.head.text("parent"); parent != "" {
		waiting = append(waiting, parent)
	}
	for _, reference := range waiting {
		if byID[reference].text("status") != "done" {
			return false
		}
	}
	return true
}

func tickCmd(raw []string) error {
	if len(raw) > 0 {
		return usage("tick takes no arguments")
	}
	if _, err := config(); err != nil { // a bad config names its file before tick does anything
		return err
	}
	tasks, problems := allTasks()
	for _, problem := range problems {
		fmt.Fprintf(os.Stderr, "shp: %v\n", problem)
	}
	problems = append(problems, followMerges(tasks)...)
	tasks, _ = allTasks() // a merge may have cleared a gate
	for _, id := range closeDoneSpaces(tasks) {
		fmt.Printf("%s: closing the space it left open\n", id)
	}
	byID := map[string]header{}
	for _, t := range tasks {
		byID[t.id] = t.head
	}
	var started []string
	for _, t := range tasks {
		if t.head.text("status") != "queued" || !gatesClear(t, byID) {
			continue
		}
		if _, spaceHead, _, err := loadSpace(t.space); err == nil && spaceHead.text("base") == "" {
			fmt.Fprintf(os.Stderr, "shp: %s is queued in folder space %s, which has no base; set it to todo or give the space a base\n", t.id, t.space)
			continue
		}
		if _, err := start(t.id, true); err != nil {
			if errors.As(err, new(noSlot)) {
				break
			}
			// Another tick may hold this task's launch; report errors only
			// for work still waiting or left in an unknown state.
			if errors.As(err, new(busy)) {
				continue
			}
			if current, readErr := loadTask(t.id); readErr == nil &&
				(current.head.text("status") == "queued" || current.head.text("uncertain") != "" ||
					current.head.text("orphan") != "" || current.head.text("pending_launch") != "") {
				fmt.Fprintf(os.Stderr, "shp: %v\n", err)
				problems = append(problems, err)
			}
			continue
		}
		started = append(started, t.id)
	}
	for _, id := range started {
		fmt.Println(id)
	}
	if len(problems) > 0 {
		return exitCode(1)
	}
	return nil
}

// deliveryState is the status state a terminal reported when its first
// message was delivered, if any.
func deliveryState(reply map[string]any) string {
	if status, _ := reply["status"].(map[string]any); status != nil {
		if state, _ := status["state"].(string); state != "" {
			return state
		}
	}
	if state, _ := reply["status"].(string); state != "" { // hc send's reply
		return state
	}
	return ""
}
