package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// task is one Markdown file in a space: its state and its brief.
type task struct {
	space string
	id    string
	path  string
	head  header
	body  string
}

var (
	taskID  = regexp.MustCompile(`^[A-Za-z]+\d*-\d+$`)
	nonSlug = regexp.MustCompile(`[^a-z0-9]+`)
)

func taskPath(space, id string) string {
	return filepath.Join(store(), "spaces", space, id+".md")
}

// readTask checks a task file's fields and fills in its defaults.
func readTask(path string) (header, string, error) {
	head, body, err := parseFile(path)
	if err != nil {
		return header{}, "", err
	}
	if err := checkFields(path, head, taskRules); err != nil {
		return header{}, "", err
	}
	id := strings.TrimSuffix(filepath.Base(path), ".md")
	if given := head.val("id"); given != nil && given != "" && given != id {
		return header{}, "", refuse("%s says id %v, not %s", tilde(path), given, id)
	}
	if !head.has("id") {
		head.set("id", id)
	}
	if !head.has("status") {
		head.set("status", "todo")
	}
	if !head.has("asks") {
		head.set("asks", []any{})
	}
	return head, body, nil
}

// loadTask finds a task by id in any space.
func loadTask(id string) (task, error) {
	if !taskID.MatchString(id) {
		return task{}, refuse("%s is not a task id", id)
	}
	paths, _ := filepath.Glob(filepath.Join(store(), "spaces", "*", id+".md"))
	found := make([]string, 0, len(paths))
	for _, path := range paths {
		if isFile(path) {
			found = append(found, path)
		}
	}
	if len(found) == 0 {
		return task{}, refuse("there is no task %s", id)
	}
	if len(found) > 1 {
		names := make([]string, len(found))
		for i, path := range found {
			names[i] = filepath.Base(filepath.Dir(path))
		}
		return task{}, refuse("%s is in %d spaces: %s", id, len(found), strings.Join(names, ", "))
	}
	path := found[0]
	head, body, err := readTask(path)
	if err != nil {
		return task{}, err
	}
	return task{space: filepath.Base(filepath.Dir(path)), id: id, path: path, head: head, body: body}, nil
}

// update changes a task under the store's lock and saves it; when change
// refuses, nothing is written.
func update(id string, change func(t *task) error) (task, error) {
	unlock, err := lock()
	if err != nil {
		return task{}, err
	}
	defer unlock()
	t, err := loadTask(id)
	if err != nil {
		return task{}, err
	}
	if err := change(&t); err != nil {
		return task{}, err
	}
	return t, writeText(t.path, render(t.head, t.body))
}

// allTasks reads every task file, with the files that would not read.
func allTasks() ([]task, []error) {
	paths, _ := filepath.Glob(filepath.Join(store(), "spaces", "*", "*.md"))
	var tasks []task
	var problems []error
	for _, path := range paths {
		id := strings.TrimSuffix(filepath.Base(path), ".md")
		if !isFile(path) || !taskID.MatchString(id) {
			continue
		}
		head, body, err := readTask(path)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		tasks = append(tasks, task{
			space: filepath.Base(filepath.Dir(path)),
			id:    id,
			path:  path,
			head:  head,
			body:  body,
		})
	}
	sort.Slice(tasks, func(i, j int) bool {
		if tasks[i].space != tasks[j].space {
			return tasks[i].space < tasks[j].space
		}
		return taskNumber(tasks[i].id) < taskNumber(tasks[j].id)
	})
	return tasks, problems
}

// taskNumber is the number after a task id's last dash.
func taskNumber(id string) int {
	n, _ := strconv.Atoi(id[strings.LastIndex(id, "-")+1:])
	return n
}

// taskLine is one row of shp list.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func taskLine(h header) string {
	text := fmt.Sprintf("%s  %s  %s", h.text("id"), h.text("status"), oneLine(h.text("title")))
	var tail []string
	progress, hasProgress := h.number("progress")
	step := h.text("step")
	if hasProgress || step != "" {
		part := ""
		if hasProgress {
			part = strconv.Itoa(progress) + "%"
		}
		if step != "" {
			step = oneLine(step)
			if part != "" {
				part += " "
			}
			part += step
		}
		tail = append(tail, part)
	}
	if asks := h.list("asks"); len(asks) > 0 {
		quoted := make([]string, len(asks))
		for i, item := range asks {
			ask, _ := item.(map[string]any)
			text, _ := ask["text"].(string)
			quoted[i] = `"` + oneLine(text) + `"`
		}
		tail = append(tail, "asks: "+strings.Join(quoted, " / "))
	}
	if left := oneLine(h.text("left")); left != "" {
		tail = append(tail, left+" left")
	}
	if len(tail) > 0 {
		text += "  ·  " + strings.Join(tail, "  ·  ")
	}
	return text
}

func addCmd(raw []string) error {
	a, err := parseArgs(raw, []string{"space", "brief", "status", "parent", "after", "agent", "role", "workflow"}, nil)
	if err != nil {
		return err
	}
	if len(a.words) != 1 {
		return usage("add takes one title")
	}
	title := strings.TrimSpace(a.words[0])
	if title == "" {
		return refuse("a task needs a title")
	}
	status := "todo"
	if given, ok := a.value("status"); ok {
		if given != "todo" && given != "queued" {
			return usage("--status is todo or queued")
		}
		status = given
	}
	agent, err := agentFlag(a)
	if err != nil {
		return err
	}
	brief, err := readBrief(a.optional("brief"))
	if err != nil {
		return err
	}
	spaceName, _ := a.value("space")
	if spaceName == "" {
		spaceName, err = oneSpace()
		if err != nil {
			return err
		}
	}
	parent := a.optional("parent")
	after := a.values["after"]
	if len(a.values["role"]) > 1 || len(a.values["workflow"]) > 1 || len(a.values["agent"]) > 1 {
		return refuse("choose each of --role, --workflow and --agent at most once")
	}
	chosenRole, hasRole := a.value("role")
	wfName, hasWorkflow := a.value("workflow")
	if hasRole && hasWorkflow {
		return refuse("--role and --workflow are ambiguous; pick one")
	}
	var wf workflow
	if hasWorkflow {
		wf, err = loadWorkflow(wfName)
		if err != nil {
			return err
		}
		if _, hasAgent := a.value("agent"); hasAgent && wf.mode == "separate" {
			return refuse("--agent with a separate workflow is ambiguous; set the agent on each role instead")
		}
	}
	if hasRole {
		if err := validName("role", chosenRole); err != nil {
			return err
		}
		if err := validateTaskRole(chosenRole, "", ""); err != nil {
			return err
		}
	}
	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	path, head, body, err := loadSpace(spaceName)
	if err != nil {
		return err
	}
	if status == "queued" && head.text("base") == "" {
		return refuse("space %s is a folder, not a git repo: queued tasks need a base; use --status todo", spaceName)
	}
	// Resolve each guide this task will launch once, before anything is
	// written, and check the argv each resolves to with the space's settings.
	// A plain note in a folder space never launches, so it needs none.
	if hasRole || hasWorkflow || head.text("base") != "" {
		cfg, err := config()
		if err != nil {
			return err
		}
		words, _ := asStrings(agent)
		if hasWorkflow {
			err = validateWorkflowAgents(wf, words, head, cfg)
		} else {
			err = validateStandalone(chosenRole, words, head, cfg)
		}
		if err != nil {
			return err
		}
	}
	if err := ensureStore(); err != nil {
		return err
	}
	if parent != "" {
		if _, err := loadTask(parent); err != nil {
			return err
		}
	}
	for _, reference := range after {
		if _, err := loadTask(reference); err != nil {
			return err
		}
	}
	number, ok := head.number("next")
	if !ok {
		return refuse("%s has no usable next", tilde(path))
	}
	id, following := nextID(spaceName, head.text("prefix"), number)
	branch := taskBranch(id, title)
	worktree := worktreeFor(spaceName, branch)
	fields := []field{
		{"id", id},
		{"title", title},
		{"status", status},
		{"agent", agent},
		{"branch", branch},
		{"worktree", tilde(worktree)},
		{"asks", []any{}},
	}
	if chosenRole != "" {
		fields = append(fields, field{"role", chosenRole})
	}
	if hasWorkflow {
		steps := make([]any, len(wf.steps))
		for i, step := range wf.steps {
			steps[i] = step
		}
		fields = append(fields, field{"workflow", wf.name}, field{"workflow_steps", steps}, field{"workflow_mode", wf.mode})
	}
	if parent != "" {
		fields = append(fields, field{"parent", parent})
	}
	if len(after) > 0 {
		references := make([]any, len(after))
		for i, reference := range after {
			references[i] = reference
		}
		fields = append(fields, field{"after", references})
	}
	newTask := header{fields: fields}
	taskBody := ""
	if brief != "" {
		taskBody = "\n" + brief
	}
	if err := writeText(taskPath(spaceName, id), render(newTask, taskBody)); err != nil {
		return err
	}
	head.set("next", json.Number(strconv.Itoa(following)))
	if err := writeText(path, render(head, body)); err != nil {
		return err
	}
	fmt.Println(id)
	return nil
}

// A saved workflow's role is display metadata and must name its stage.
func validateTaskRole(role, workflow, stage string) error {
	if workflow != "" && role != "" && role != stage {
		return refuse("saved role %q conflicts with workflow stage %q", role, stage)
	}
	if role == "reviewer" || role == "assistant" || role == "coordinator" {
		return refuse("%s is not a worker role", role)
	}
	return nil
}

func agentFlag(a *args) ([]any, error) {
	text, ok := a.value("agent")
	if !ok {
		return []any{}, nil
	}
	var parsed any
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		return nil, refuse(`--agent is JSON like ["claude"]`)
	}
	words, ok := parsed.([]any)
	if !ok || !isStrings(words) {
		return nil, refuse(`--agent is JSON like ["claude"]`)
	}
	if argv, _ := asStrings(words); len(argv) > 0 {
		if err := checkArgv("agent", argv); err != nil {
			return nil, err
		}
	}
	return words, nil
}

// taskBranch is the branch a task gets: task/<number>-<its title as a slug>.
func taskBranch(id, title string) string {
	return "task/" + id[strings.LastIndex(id, "-")+1:] + "-" + slug(title)
}

// worktreeFor is where a space checks out a task's branch.
func worktreeFor(spaceName, branch string) string {
	return filepath.Join(homeDir(), ".herdr", "worktrees", spaceName, strings.ReplaceAll(branch, "/", "-"))
}

// nextID finds the first free id at or after number.
func nextID(spaceName, prefix string, number int) (string, int) {
	for {
		id := fmt.Sprintf("%s-%d", prefix, number)
		if !exists(taskPath(spaceName, id)) {
			return id, number + 1
		}
		number++
	}
}

// slug is a title as a branch word: lowercase, dashes, at most 48 letters.
func slug(title string) string {
	text := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(text) > 48 {
		text = text[:48]
	}
	text = strings.Trim(text, "-")
	if text == "" {
		return "task"
	}
	return text
}

func listCmd(raw []string) error {
	a, err := parseArgs(raw, []string{"space"}, []string{"json"})
	if err != nil {
		return err
	}
	if len(a.words) > 0 {
		return usage("list takes no arguments")
	}
	tasks, problems := allTasks()
	for _, problem := range problems {
		fmt.Fprintf(os.Stderr, "shp: %v\n", problem)
	}
	only, bySpace := a.value("space")
	var shown []task
	for _, t := range tasks {
		if !bySpace || t.space == only {
			shown = append(shown, t)
		}
	}
	if a.bools["json"] {
		heads := make([]header, len(shown))
		for i, t := range shown {
			heads[i] = t.head
		}
		if err := printJSON(heads); err != nil {
			return err
		}
	} else {
		for _, t := range shown {
			fmt.Println(taskLine(t.head))
		}
	}
	if len(problems) > 0 {
		return exitCode(1)
	}
	return nil
}

func showCmd(raw []string) error {
	a, err := parseArgs(raw, nil, []string{"json"})
	if err != nil {
		return err
	}
	if len(a.words) != 1 {
		return usage("show takes one task id")
	}
	t, err := loadTask(a.words[0])
	if err != nil {
		return err
	}
	if a.bools["json"] {
		return printJSON(t.head)
	}
	text, err := readText(t.path)
	if err != nil {
		return err
	}
	fmt.Print(text)
	return nil
}

func reportCmd(raw []string) error {
	a, err := parseArgs(raw, []string{"progress", "step", "left", "stage", "launch"}, nil)
	if err != nil {
		return err
	}
	if len(a.words) != 1 {
		return usage("status takes one task id")
	}
	progressText, hasProgress := a.value("progress")
	step, hasStep := a.value("step")
	left, hasLeft := a.value("left")
	stage, hasStage := a.value("stage")
	if !hasProgress && !hasStep && !hasLeft && !hasStage {
		return refuse("nothing to set: use --progress, --step, --left or --stage")
	}
	progress := 0
	if hasProgress {
		n, err := strconv.Atoi(progressText)
		if err != nil {
			return usage("--progress is a number")
		}
		if n < 0 || n > 100 {
			return refuse("--progress is 0 to 100")
		}
		progress = n
	}
	routing, err := lockTaskFile(a.words[0], "routing", true)
	if err != nil {
		return err
	}
	defer routing()
	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	t, err := loadTask(a.words[0])
	if err != nil {
		return err
	}
	if launch, ok := a.value("launch"); ok {
		if launch != t.head.text("launch_id") {
			return refuse("%s: launch %q is not current; a stale status report was refused", a.words[0], launch)
		}
		if paused(t.head.text("step")) {
			return refuse("%s is paused (%s); only the person or the coordinator resumes it", a.words[0], t.head.text("step"))
		}
	}
	if hasStage {
		launch, hasLaunch := a.value("launch")
		if !hasLaunch || launch == "" {
			return refuse("%s: --stage needs --launch LAUNCH from the prompt", a.words[0])
		}
		if err := reportStage(&t, stage, launch); err != nil {
			return err
		}
	}
	if hasProgress {
		t.head.set("progress", json.Number(strconv.Itoa(progress)))
	}
	if hasStep {
		t.head.set("step", step)
	}
	if hasLeft {
		t.head.set("left", left)
	}
	if err := writeText(t.path, render(t.head, t.body)); err != nil {
		return err
	}
	fmt.Println(taskLine(t.head))
	return nil
}

// reportStage records the step a single-worker workflow is on. A separate
// workflow changes stage only by a handoff.
func reportStage(t *task, stage, launch string) error {
	if launch == "" || t.head.text("launch_id") == "" || launch != t.head.text("launch_id") {
		return refuse("%s: launch %q is not current; a stale stage report was refused", t.id, launch)
	}
	if err := launchConfirmed(*t); err != nil {
		return err
	}
	if t.head.text("workflow") == "" {
		return refuse("%s has no workflow, so no stage to report", t.id)
	}
	wf, err := workflowForTask(*t)
	if err != nil {
		return err
	}
	if wf.mode != "single" {
		return refuse("%s changes stage with shp handoff", t.id)
	}
	if t.head.text("status") != "working" {
		return refuse("%s is %s; only active work reports its step", t.id, t.head.text("status"))
	}
	if err := notWaiting(*t); err != nil {
		return err
	}
	current := t.head.text("stage")
	at := slices.Index(wf.steps, current)
	if at < 0 {
		return refuse("%s has not started workflow %s", t.id, wf.name)
	}
	next := ""
	if at+1 < len(wf.steps) {
		next = wf.steps[at+1]
	}
	if stage != current && (next == "" || stage != next) {
		allowed := current
		if next != "" {
			allowed = current + " or " + next
		}
		return refuse("%s is at %q; it can report %s, one step at a time", t.id, current, allowed)
	}
	t.head.set("role", stage)
	t.head.set("stage", stage)
	return nil
}

func askCmd(raw []string) error {
	a, err := parseArgs(raw, []string{"launch"}, nil)
	if err != nil {
		return err
	}
	if len(a.words) != 2 {
		return usage("ask takes a task id and a question")
	}
	id := a.words[0]
	text := strings.TrimSpace(a.words[1])
	if text == "" {
		return refuse("an ask needs a question")
	}
	askID, err := newAskID()
	if err != nil {
		return err
	}
	routing, err := lockTaskFile(id, "routing", true)
	if err != nil {
		return err
	}
	defer routing()
	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	t, err := loadTask(id)
	if err != nil {
		return err
	}
	if status := t.head.text("status"); status != "working" && status != "needs" {
		return refuse("%s is %s; only a working worker asks", id, status)
	}
	launch, scoped := a.value("launch")
	if scoped && launch != t.head.text("launch_id") {
		return refuse("%s: launch %q is not current; a stale ask was refused", id, launch)
	}
	if !scoped && t.head.text("workflow") != "" && t.head.text("workflow_mode") != "single" && t.head.text("launch_id") != "" {
		// Stages replace each other: only the launch id says who asks.
		return refuse("%s: a workflow stage asks with --launch <launch_id>", id)
	}
	ask := map[string]any{"id": askID, "text": text, "time": askTime()}
	t.head.set("asks", append(t.head.list("asks"), ask))
	t.head.set("status", "needs")
	if err := writeText(t.path, render(t.head, t.body)); err != nil {
		return err
	}
	fmt.Printf("%s needs you: %s\n", id, text)
	return nil
}

// newAskID is a short random id for an ask.
// newLaunchID is a launch id other than the current one, so a new launch's
// files never take the place of the running one's.
func newLaunchID(current string) (string, error) {
	for {
		id, err := newAskID()
		if err != nil || id != current {
			return id, err
		}
	}
}

func newAskID() (string, error) {
	bytes := make([]byte, 3)
	if _, err := rand.Read(bytes); err != nil {
		return "", fmt.Errorf("making an ask id: %w", err)
	}
	return hex.EncodeToString(bytes), nil
}

// askTime is when an ask was made, in UTC.
func askTime() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05-07:00")
}

// Require a positively identified foreground agent rather than treating any
// live terminal (including editors and nested shells) as a message target.
const (
	// deliveryAttempts bounds waiting for a first-message acknowledgement.
	deliveryAttempts = 4
	// successorAttempts gives a new workflow stage longer to start.
	successorAttempts = 30
)

func foregroundPID(reply map[string]any) int {
	front, _ := reply["foreground"].(map[string]any)
	// Only a positive whole number is a PID; anything else is unknown (0).
	switch pid := front["pid"].(type) {
	case float64:
		if pid > 0 && pid == float64(int(pid)) {
			return int(pid)
		}
	case json.Number:
		if n, err := pid.Int64(); err == nil && n > 0 {
			return int(n)
		}
	}
	return 0
}

// quietExit is an agent that left, or never showed it got its first
// message, with nothing reported against delivery: no failed or malformed
// acknowledgement and no error reading the terminal. Only then may a quick
// reviewer's report stand in for the acknowledgement. It keeps the last
// reply, so a caller can tell a finished terminal from a live one.
type quietExit struct {
	error
	reply map[string]any
}

// exited reports whether the agent is gone: its terminal finished, or its
// shell is back in front.
func (q quietExit) exited() bool {
	return q.reply["state"] != "live" || bareShell(q.reply)
}

// delivery is how a first message reached its agent: the agent's PID, and
// whether shp typed it after hc reported it unsent.
type delivery struct {
	pid     int
	program string
	retried bool
	turn    float64 // the turn the message went in on, for the review's wait
	state   string  // the status the terminal showed then
}

// deliveredTo is the agent in a reply's foreground, as a delivery, with the
// turn its first message took when hc says, else the terminal's turn.
func deliveredTo(reply map[string]any) delivery {
	front, _ := reply["foreground"].(map[string]any)
	program, _ := front["name"].(string)
	turn, _ := reply["turn"].(float64)
	if first, _ := reply["first_message"].(map[string]any); first != nil {
		// A prompt that never started has no turn of its own.
		if started, known := first["started"].(bool); !known || started {
			if at, ok := first["turn"].(float64); ok {
				turn = at
			}
		}
	}
	return delivery{pid: foregroundPID(reply), program: program, turn: turn, state: deliveryState(reply)}
}

// setAgent records the process a task's agent runs as, or forgets it.
func setAgent(h *header, pid int, program string) {
	if pid <= 0 {
		h.set("agent_pid", nil)
		h.set("agent_program", nil)
		return
	}
	h.set("agent_pid", json.Number(strconv.Itoa(pid)))
	h.set("agent_program", program)
}

// holds reports whether a later read still shows the delivered agent: the
// same process, and no new report of a failed first message (one shp's own
// retry answered stays in hc's record).
func (d delivery) holds(who agent, reply map[string]any) bool {
	who.pid, who.program = d.pid, d.program
	return who.runsIn(reply) && !d.ackFailed(reply)
}

// ackFailed reports a failed or malformed acknowledgement in reply that
// shp's own retry did not answer.
func (d delivery) ackFailed(reply map[string]any) bool {
	ackVal, present := firstMessage(reply)
	if !present || d.retried {
		return false
	}
	sent, _, ok := readAck(ackVal)
	return !ok || !sent
}

func awaitMessage(terminal, id string, who agent, text string, attempts int, launchReply map[string]any) (delivery, error) {
	who.promptHash = textHash(text)
	var lastReason string
	// failed: a failure was reported, and only a fresh success clears it.
	// The launch reply speaks for the terminal only until the terminal does.
	failed, terminalSpoke := false, false
	var seen map[string]any // the last reply, for a quiet exit's caller
	for check := range attempts {
		reply, err := hcJSON("get", terminal)
		if err != nil {
			return delivery{}, err
		}
		seen = reply
		ackVal, present := firstMessage(reply)
		if present {
			terminalSpoke = true
		} else if !terminalSpoke {
			ackVal, present = firstMessage(launchReply)
		}
		sent := false
		if present {
			value, why, ok := readAck(ackVal)
			if !ok {
				return delivery{}, refuse("%s: malformed first-message acknowledgement from %s", id, terminal)
			}
			sent, failed = value, !value
			if why != "" {
				lastReason = why
			}
		}
		if reply["state"] != "live" {
			if failed {
				return delivery{}, refuse("%s: the agent exited after its first message was not sent", id)
			}
			return delivery{}, quietExit{refuse("%s: the agent exited right after launch", id), reply}
		}
		// The first process seen as the agent is the one to deliver to.
		if who.pid == 0 && who.runsIn(reply) {
			pinned := deliveredTo(reply)
			who.pid, who.program = pinned.pid, pinned.program
		}
		switch {
		case sent:
			if bareShell(reply) {
				// Back at its own shell: a quick agent that got its message and left.
				return delivery{}, quietExit{refuse("%s: the first message went in but the agent is no longer running", id), reply}
			}
			if !who.runsIn(reply) {
				return delivery{}, refuse("%s: the first message went in but the agent is no longer running", id)
			}
			return deliveredTo(reply), nil
		case !present && !failed && who.runsIn(reply) && launchCarries(reply, launchReply, text):
			// hc keeps first_message only when delivery failed. With none, the
			// launch itself must show the prompt reached the agent: herdr-app
			// passes it in the terminal's argv.
			return deliveredTo(reply), nil
		}
		if check == attempts-1 {
			break
		}
		if failed {
			if _, err := hc("read", terminal); err != nil {
				return delivery{}, err
			}
		}
		if _, err := hcJSON("wait", terminal, "--timeout", "1"); err != nil {
			return delivery{}, err
		}
	}
	if !failed {
		return delivery{}, quietExit{refuse("%s: no evidence the agent in %s received its first message", id, terminal), seen}
	}
	// Before typing it again, read the screen and look once more: delivery,
	// the agent and any dialog are judged on that last reply.
	if _, err := hc("read", terminal); err != nil {
		return delivery{}, err
	}
	last, err := hcJSON("get", terminal)
	if err != nil {
		return delivery{}, err
	}
	if ackVal, present := firstMessage(last); present {
		sent, _, ok := readAck(ackVal)
		if !ok {
			return delivery{}, refuse("%s: malformed first-message acknowledgement from %s", id, terminal)
		}
		if sent && who.runsIn(last) {
			return deliveredTo(last), nil
		}
	}
	if last["state"] == "live" && who.runsIn(last) && text != "" {
		if err := typeSafe(who.argv, who.folder); err != nil {
			return delivery{}, refuse("%s: its first message was not sent, and %v", id, err)
		}
		if status, _ := last["status"].(map[string]any); status["state"] == "blocked" {
			return delivery{}, refuse("%s: the agent in %s waits on a dialog; its first message was not sent", id, terminal)
		}
		retryPID := foregroundPID(last)
		if retryPID <= 0 {
			return delivery{}, refuse("%s: the agent's PID is unknown; not retrying delivery", id)
		}
		before := deliveredTo(last)
		stdout, stderr, err := run("hc", "send", "--", terminal, text)
		if err != nil {
			return delivery{}, refuse("%s: the agent's first message was not sent: %s", id, reason(stderr, stdout))
		}
		who.pid = retryPID
		if reply, err := hcJSON("get", terminal); err == nil && who.runsIn(reply) {
			retried := deliveredTo(reply)
			retried.retried = true
			// The turn and status before the send, unless hc send names the
			// turn the prompt took: the send may already have finished it.
			retried.turn, retried.state = before.turn, before.state
			var sent map[string]any
			if json.Unmarshal([]byte(stdout), &sent) == nil {
				if at, ok := sent["turn"].(float64); ok {
					retried.turn, retried.state = at, deliveryState(sent)
				}
			}
			return retried, nil
		}
		return delivery{}, refuse("%s: the agent took the first message but is no longer running", id)
	}
	why := ""
	if lastReason != "" {
		why = " (" + lastReason + ")"
	}
	return delivery{}, refuse("%s: the agent's first message was not sent%s", id, why)
}

// firstMessage is hc's first_message record in a reply; null is no record.
func firstMessage(reply map[string]any) (any, bool) {
	value := reply["first_message"]
	return value, value != nil
}

// readAck reads hc's first_message record: whether it was sent, and why not.
func readAck(value any) (sent bool, why string, ok bool) {
	ack, isMap := value.(map[string]any)
	sent, isBool := ack["sent"].(bool)
	why, _ = ack["reason"].(string)
	return sent, why, isMap && isBool
}

func shellProgram(name string) bool {
	switch strings.ToLower(filepath.Base(name)) {
	case "bash", "sh", "dash", "zsh", "fish", "ksh", "ash", "mksh", "yash", "csh", "tcsh", "nu", "nushell",
		"pwsh", "powershell", "cmd", "cmd.exe":
		return true
	}
	return false
}

// unwrapEnv skips env's options and assignments to find the command it runs.
func unwrapEnv(argv []string) ([]string, error) {
	if len(argv) == 0 {
		return nil, refuse("agent has no command")
	}
	if filepath.Base(argv[0]) != "env" {
		return argv, nil
	}
	rest := argv[1:]
	afterDD := false
	for len(rest) > 0 {
		arg := rest[0]
		if !afterDD {
			switch {
			case arg == "--":
				afterDD = true
				rest = rest[1:]
				if len(rest) == 0 {
					return nil, refuse("env has no command after --")
				}
				continue
			case arg == "-S" || arg == "--split-string" || strings.HasPrefix(arg, "-S") || strings.HasPrefix(arg, "--split-string="):
				return nil, refuse("env %s is not supported; pass the agent directly", arg)
			case strings.HasPrefix(arg, "--unset=") || strings.HasPrefix(arg, "--chdir=") || (strings.HasPrefix(arg, "-u") && len(arg) > 2) || (strings.HasPrefix(arg, "-C") && len(arg) > 2):
				rest = rest[1:]
				continue
			case arg == "-u" || arg == "--unset" || arg == "-C" || arg == "--chdir":
				if len(rest) < 2 {
					return nil, refuse("env option %s needs a value", arg)
				}
				rest = rest[2:]
				continue
			case arg == "-i" || arg == "-v" || arg == "--ignore-environment" || arg == "--debug":
				rest = rest[1:]
				continue
			case strings.HasPrefix(arg, "-"):
				return nil, refuse("env option %s is not supported; pass the agent directly", arg)
			}
		}
		if strings.Contains(arg, "=") && !strings.HasPrefix(arg, "-") {
			rest = rest[1:]
			continue
		}
		if filepath.Base(rest[0]) == "env" {
			return unwrapEnv(rest)
		}
		return rest, nil
	}
	return nil, refuse("env has no command")
}

// readsTerminal reports whether an interpreter's script argument is its
// standard input or a terminal: "-", or a path that is, or leads to, a
// device, process or other non-regular file, such as /dev/stdin or
// /proc/self/fd/0. A relative path is taken from folder, where the agent
// runs, when it is known.
func readsTerminal(word, folder string) bool {
	if word == "-" || slices.Contains(strings.Split(word, "/"), "..") {
		return true // stdin, or a parent step only the filesystem can resolve
	}
	path := word
	if !filepath.IsAbs(path) {
		if folder == "" {
			return false // nowhere to look it up yet; typeSafe looks again
		}
		path = filepath.Join(folder, path)
	}
	path = filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	for _, special := range []string{"/dev", "/proc"} {
		if path == special || strings.HasPrefix(path, special+"/") {
			return true
		}
	}
	info, err := os.Stat(path)
	return err == nil && !info.Mode().IsRegular()
}

// typeSafe allows typing into an interpreter only when its argv plainly
// names what it runs: the script (python's -m module, or the script after
// deno or bun run) comes right after the interpreter. An option there could
// make it read typed text as code, and shp does not learn each runtime's
// options: they belong in the environment.
func typeSafe(argv []string, folder string) error {
	eff, err := unwrapEnv(argv)
	if err != nil {
		return err
	}
	exe := filepath.Base(eff[0])
	// Python drops into its prompt when the script ends if asked to inspect;
	// any program may be a Python script by its shebang.
	for _, word := range argv[:len(argv)-len(eff)] {
		if name, value, _ := strings.Cut(word, "="); name == "PYTHONINSPECT" && value != "" {
			return refuse("shp does not type into %s run with PYTHONINSPECT, which can leave it at its prompt", exe)
		}
	}
	if !scriptRuntime(exe) {
		return nil
	}
	// env -C moves the interpreter elsewhere: its script cannot be checked.
	for _, word := range argv[:len(argv)-len(eff)] {
		if word == "-C" || word == "--chdir" || strings.HasPrefix(word, "--chdir=") || strings.HasPrefix(word, "-C") && len(word) > 2 {
			return refuse("shp does not type into %s run in another folder by env", exe)
		}
	}
	rest := eff[1:]
	module := false // a module name, not a path
	switch {
	case pythonName.MatchString(exe) && len(rest) > 1 && rest[0] == "-m":
		rest, module = rest[1:], true
	case (exe == "deno" || exe == "bun") && len(rest) > 0 && rest[0] == "run":
		rest = rest[1:]
		for exe == "deno" && len(rest) > 0 && denoPermission.MatchString(rest[0]) {
			rest = rest[1:] // permissions take no separate value
		}
	case exe == "deno":
		rest = nil // deno runs a script only with run
	}
	if len(rest) > 0 && !module && readsTerminal(rest[0], folder) {
		return refuse("shp does not type into %s reading its program from the terminal", exe)
	}
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") || exe == "bun" && !strings.ContainsAny(rest[0], "./") {
		return refuse("shp types into %s only when its script comes first; move interpreter options into the environment (NODE_OPTIONS, PYTHON*)", exe)
	}
	return nil
}

// launchCarries reports whether a launch put the prompt in the agent's
// argv, per the terminal's own record or the launcher's reply.
func launchCarries(reply, launchReply map[string]any, text string) bool {
	for _, source := range []map[string]any{reply, launchReply} {
		if words, ok := asStrings(source["argv"]); ok && text != "" && slices.Contains(words, text) {
			return true
		}
	}
	return false
}

func textHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// agent is what a terminal must be running before shp types into it: the
// launched argv (relative scripts resolved in folder), and what may follow it
// (the prompt, a resumed session, or a legacy worker's opening or session).
type agent struct {
	argv           []string
	folder         string
	promptHash     string
	resumedSession string
	resumeFlag     string // the flag that takes resumedSession; default "--resume"
	legacyOpening  string
	legacyPrompt   string
	program        string // the foreground name seen at delivery, when known
	legacySession  string
	pid            int
}

// runsIn reports whether a terminal reply shows this agent in front.
func (a agent) runsIn(reply map[string]any) bool {
	argv, promptHash, resumedSession, legacyOpening, legacySession, expectedPID :=
		a.argv, a.promptHash, a.resumedSession, a.legacyOpening, a.legacySession, a.pid
	resumeFlag := a.resumeFlag
	if resumeFlag == "" {
		resumeFlag = "--resume"
	}
	front, _ := reply["foreground"].(map[string]any)
	program, _ := front["name"].(string)
	if reply["state"] != "live" || foregroundPID(reply) == 0 || front["pid"] == reply["pid"] || program == "" || len(argv) == 0 {
		return false
	}
	if expectedPID > 0 && foregroundPID(reply) != expectedPID {
		return false
	}
	eff, err := unwrapEnv(argv)
	if err != nil || len(eff) == 0 {
		return false
	}
	name := filepath.Base(eff[0])
	if shellProgram(name) {
		return false
	}
	rawArgv, hasArgv := front["argv"]
	actual, ok := asStrings(rawArgv)
	if hasArgv && (!ok || len(actual) == 0) {
		return false // argv hc could not report cleanly is no evidence
	}
	// The program seen at delivery stays, but for one change at the same
	// process: a script started under its interpreter (node) that then sets
	// its process title to its own name alone, as Pi does.
	if a.program != "" && program != a.program &&
		!(expectedPID > 0 && scriptRuntime(a.program) && program == name && slices.Equal(actual, []string{name})) {
		return false
	}
	// An executable script with an interpreter shebang runs under the
	// interpreter's name; argv must then name the configured script.
	viaInterpreter := program != name && scriptRuntime(program) && ok && len(actual) >= 2 &&
		filepath.Base(actual[0]) == program && sameScript(eff[0], actual[1], a.folder)
	if program != name && !viaInterpreter {
		return a.wrapped(reply, program, actual)
	}
	if !hasArgv {
		if resumedSession != "" {
			status, _ := reply["status"].(map[string]any)
			app := statusAppFor(detectCLI(eff))
			if app != "" && expectedPID > 0 && foregroundPID(reply) == expectedPID && status["app"] == app {
				return true
			}
			return false
		}
		// No argv from hc: only the executable name can be checked, and
		// never for an interpreter.
		return !scriptRuntime(name)
	}
	// Pi rewrites its process title to just "pi", dropping its arguments.
	if name == "pi" && program == "pi" && len(actual) == 1 && filepath.Base(actual[0]) == "pi" {
		if resumedSession != "" {
			// A resumed pi may have dropped --session from its title; the
			// pinned PID and the app are the evidence.
			status, _ := reply["status"].(map[string]any)
			return expectedPID > 0 && foregroundPID(reply) == expectedPID && status["app"] == "pi"
		}
		return expectedPID == 0 || foregroundPID(reply) == expectedPID
	}
	restAt := 0
	if filepath.Base(actual[0]) != name {
		// An executable script may appear as interpreter + script path.
		if !scriptRuntime(filepath.Base(actual[0])) || len(actual) < len(eff)+1 || !sameScript(eff[0], actual[1], a.folder) ||
			!slices.Equal(actual[2:len(eff)+1], eff[1:]) {
			return false
		}
		restAt = len(eff) + 1
	} else {
		if len(actual) < len(eff) || !slices.Equal(actual[1:len(eff)], eff[1:]) {
			return false
		}
		restAt = len(eff)
	}
	rest := actual[restAt:]
	if resumedSession != "" {
		if len(rest) == 2 && rest[0] == resumeFlag && rest[1] == resumedSession {
			return true
		}
		return len(rest) == 3 && rest[0] == resumeFlag && rest[1] == resumedSession &&
			promptHash != "" && textHash(rest[2]) == promptHash
	}
	switch {
	case len(rest) == 0:
		return true
	case len(rest) == 1 && promptHash != "" && textHash(rest[0]) == promptHash:
		return true
	case len(rest) == 1 && legacyOpening != "" && strings.HasPrefix(rest[0], legacyOpening):
		return true
	case len(rest) == 1 && a.legacyPrompt != "" && rest[0] == a.legacyPrompt:
		return true
	case len(rest) == 2 && rest[0] == resumeFlag:
		return legacySession != "" && rest[1] == legacySession
	case len(rest) == 3 && rest[0] == resumeFlag:
		return legacySession != "" && rest[1] == legacySession &&
			(promptHash != "" && textHash(rest[2]) == promptHash ||
				legacyOpening != "" && strings.HasPrefix(rest[2], legacyOpening))
	default:
		return false
	}
}

// wrapped accepts a launcher that exec'd the real agent, so the foreground
// has another name: the terminal's own launch record must show the
// configured argv followed by this prompt, and the foreground must still
// carry that prompt, whatever its PID: a process can change its program.
func (a agent) wrapped(reply map[string]any, program string, actual []string) bool {
	if shellProgram(program) || scriptRuntime(program) || a.promptHash == "" || a.resumedSession != "" {
		return false
	}
	record, _ := asStrings(reply["argv"])
	for i := 0; i+len(a.argv) < len(record); i++ {
		if slices.Equal(record[i:i+len(a.argv)], a.argv) && textHash(record[i+len(a.argv)]) == a.promptHash {
			if len(actual) > 0 && textHash(actual[len(actual)-1]) == a.promptHash {
				return true
			}
			// Pi drops its arguments from its process title: then only the
			// process and program pinned at delivery can vouch for it.
			return a.pid > 0 && a.program == program && slices.Equal(actual, []string{program})
		}
	}
	return false
}

// sameScript reports whether an interpreter's script argument is the
// configured executable: both resolve to the same file. A bare name is
// looked up on PATH as the launcher would; a relative path, and the script
// argument, are taken from folder, where the agent started.
func sameScript(configured, actual, folder string) bool {
	inFolder := func(path string) string {
		if filepath.IsAbs(path) || folder == "" {
			return path
		}
		return filepath.Join(folder, path)
	}
	want := inFolder(configured)
	if !strings.ContainsRune(configured, filepath.Separator) {
		found, err := exec.LookPath(configured)
		if err != nil {
			return false
		}
		want = found
	}
	wantInfo, err := os.Stat(want)
	if err != nil {
		return false
	}
	gotInfo, err := os.Stat(inFolder(actual))
	return err == nil && os.SameFile(wantInfo, gotInfo)
}

func scriptRuntime(name string) bool {
	switch name {
	case "node", "nodejs", "bun", "deno", "ruby", "perl", "php", "lua":
		return true
	}
	return pythonName.MatchString(name)
}

// pythonName is python, python3 or python3.12, not a tool named python-x.
var denoPermission = regexp.MustCompile(`^(-A|--allow-all|--allow-[a-z]+(=.*)?)$`)

var pythonName = regexp.MustCompile(`^python(\d+(\.\d+)*)?$`)

// launchedPrompt is the first message an older shp gave a task's terminal,
// from the terminal's own launch record: its last word, when it names the
// task. A custom guide's prompt is then known without a saved hash.
func launchedPrompt(reply map[string]any, id string) string {
	words, ok := asStrings(reply["argv"])
	if !ok || len(words) == 0 {
		return ""
	}
	prompt := words[len(words)-1]
	if !regexp.MustCompile(`(^|[^\w-])` + regexp.QuoteMeta(id) + `($|[^\w-])`).MatchString(prompt) {
		return ""
	}
	return prompt
}

// launchedArgv recovers an older worker's whole invocation, model flags and
// all, when its task keeps only the program: the foreground must be what
// the task's terminal launched, that program ending with the task's prompt.
func launchedArgv(reply map[string]any, argv []string, prompt string) []string {
	front, _ := reply["foreground"].(map[string]any)
	actual, _ := asStrings(front["argv"])
	record, _ := asStrings(reply["argv"])
	eff, err := unwrapEnv(argv)
	if prompt == "" || err != nil || len(actual) < 2 || actual[len(actual)-1] != prompt ||
		filepath.Base(actual[0]) != filepath.Base(eff[0]) || len(record) < len(actual) ||
		!slices.Equal(record[len(record)-len(actual):], actual) {
		return nil
	}
	return actual[:len(actual)-1]
}

func sayCmd(raw []string) error {
	a, err := parseArgs(raw, []string{"ask"}, nil)
	if err != nil {
		return err
	}
	if len(a.words) != 2 {
		return usage("say takes a task id and a message")
	}
	id, text := a.words[0], a.words[1]
	if strings.TrimSpace(text) == "" {
		return refuse("a message needs text")
	}
	operation, err := lockTaskFile(id, "routing", false)
	if err != nil {
		return err
	}
	defer operation()
	t, err := loadTask(id)
	if err != nil {
		return err
	}
	asks := t.head.list("asks")
	var answer map[string]any
	if chosen, ok := a.value("ask"); ok {
		for _, item := range asks {
			if ask, ok := item.(map[string]any); ok && ask["id"] == chosen {
				answer = ask
				break
			}
		}
		if answer == nil {
			return refuse("%s has no ask %s", id, chosen)
		}
	} else if len(asks) > 1 {
		ids := make([]string, len(asks))
		for i, item := range asks {
			ask, _ := item.(map[string]any)
			ids[i] = fmt.Sprint(ask["id"])
		}
		return refuse("%s has %d asks; pass --ask one of %s", id, len(asks), strings.Join(ids, ", "))
	} else if len(asks) == 1 {
		answer, _ = asks[0].(map[string]any)
	}
	if status := t.head.text("status"); status != "working" && status != "needs" {
		return refuse("%s is %s; a message goes to a working or waiting worker", id, status)
	}
	if err := launchConfirmed(t); err != nil {
		return err
	}
	terminal, err := currentTerminal(id)
	if err != nil {
		return err
	}
	if terminal == "" {
		return refuse("%s has no live worker; edit its status to todo or queued and start it", id)
	}
	argv, err := taskArgv(t)
	if err != nil {
		return err
	}
	legacy := t.head.text("prompt_sha") == "" && t.head.text("launch_id") == ""
	legacyOpening, legacySession := "", ""
	if legacy {
		legacyOpening = "You are the worker for task " + id + " "
		if eff, err := unwrapEnv(argv); err == nil && filepath.Base(eff[0]) == "claude" {
			if session, err := claudeSessionFor(expand(t.head.text("worktree")), legacyOpening); err == nil {
				legacySession = session
			}
		}
	}
	// Everything is resolved: this read, just before typing, decides.
	reply, err := hcJSON("get", terminal)
	if err != nil {
		return err
	}
	legacyPrompt, recorded, checked := "", argv, argv
	if legacy {
		legacyPrompt = launchedPrompt(reply, id)
		// An adopted worker may keep only its program in the task: its
		// terminal's own launch record has the whole invocation, which is
		// judged under the task's env words.
		if full := launchedArgv(reply, argv, legacyPrompt); full != nil {
			eff, _ := unwrapEnv(argv)
			checked = append(slices.Clone(argv[:len(argv)-len(eff)]), full...)
			argv = full
		}
	}
	if err := typeSafe(checked, expand(t.head.text("worktree"))); err != nil {
		restart := "close its terminal, set its status to todo and run shp start " + id
		if eff, _ := unwrapEnv(recorded); legacy && len(eff) == 1 {
			restart = "put its whole command in the task's agent field, then " + restart
		}
		return refuse("%s: %v. Then %s: the question stays open for shp say", id, err, restart)
	}
	expectedPID, _ := t.head.number("agent_pid")
	resumed := t.head.text("resumed_session")
	cli := detectCLI(argv)
	if resumed != "" {
		argv = resumeArgv(cli, argv)
	}
	who := agent{argv: argv, folder: expand(t.head.text("worktree")), promptHash: t.head.text("prompt_sha"),
		resumedSession: resumed, resumeFlag: resumeFlagFor(cli),
		legacyOpening: legacyOpening, legacySession: legacySession,
		legacyPrompt: legacyPrompt, pid: expectedPID, program: t.head.text("agent_program")}
	if !who.runsIn(reply) {
		return refuse("%s has no confirmed agent running in %s; run shp resume or restart the task before sending an answer", id, terminal)
	}
	if status, _ := reply["status"].(map[string]any); status["state"] == "blocked" {
		return refuse("%s waits on a dialog in %s; answer it there, then send again", id, terminal)
	}
	stdout, stderr, err := run("hc", "send", "--", terminal, text)
	if err != nil {
		if t.head.text("status") == "needs" {
			return refuse("the message did not go in: %s; %s still needs you", reason(stderr, stdout), id)
		}
		return refuse("the message did not go in: %s; %s is still %s", reason(stderr, stdout), id, t.head.text("status"))
	}

	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	current, err := loadTask(id)
	if err != nil {
		return err
	}
	if answer != nil {
		kept := []any{}
		for _, item := range current.head.list("asks") {
			if ask, ok := item.(map[string]any); ok && ask["id"] == answer["id"] {
				continue
			}
			kept = append(kept, item)
		}
		current.head.set("asks", kept)
	}
	if current.head.text("status") == "needs" && len(current.head.list("asks")) == 0 {
		current.head.set("status", "working")
	}
	if err := writeText(current.path, render(current.head, current.body)); err != nil {
		return err
	}
	fmt.Printf("%s: message sent", id)
	if answer != nil {
		fmt.Printf(", ask %v closed", answer["id"])
	}
	fmt.Println()
	return nil
}
