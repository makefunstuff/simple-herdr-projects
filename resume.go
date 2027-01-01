package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// agentTab is a kept Assistant or worker terminal and how to bring its agent
// session back.
type agentTab struct {
	who      string   // "space work's Assistant" or a task id
	taskID   string   // the task, when this is a worker tab
	launchID string   // the task launch this tab belongs to
	terminal string   // its hc address
	folder   string   // where its agent ran, so where it kept the session
	argv     []string // the role's argv
	opening  string   // how the session's first prompt starts
	ready    bool     // leave it awaiting acceptance if a session is missing
	message  string   // what it is told once it is back
}

// detectCLI tells which supported agent CLI an argv runs, by its executable.
func detectCLI(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	switch filepath.Base(argv[0]) {
	case "claude":
		return "claude"
	case "pi":
		return "pi"
	case "agy":
		return "agy"
	}
	return ""
}

// statusAppFor is the status.app value hc reports for a running CLI.
func statusAppFor(cli string) string {
	switch cli {
	case "claude":
		return "claude-code"
	case "pi":
		return "pi"
	case "agy":
		return "antigravity"
	}
	return ""
}

// resumeFlagFor is the flag that takes a session id on resume.
func resumeFlagFor(cli string) string {
	switch cli {
	case "claude":
		return "--resume"
	case "pi":
		return "--session"
	case "agy":
		return "--conversation"
	}
	return ""
}

// resumeArgv returns the argv actually typed on resume: agy drops a trailing
// --prompt-interactive / -i, which expects a prompt argument that a bare
// resume does not have.
func resumeArgv(cli string, argv []string) []string {
	out := slices.Clone(argv)
	if cli == "agy" {
		for len(out) > 0 && (out[len(out)-1] == "--prompt-interactive" || out[len(out)-1] == "-i") {
			out = out[:len(out)-1]
		}
	}
	return out
}

// restarted opens every message a resumed agent gets.
const restarted = "The machine restarted and whatever ran here was killed."

// resumeStatuses are the statuses whose worker is brought back.
var resumeStatuses = map[string]bool{"working": true, "needs": true, "ready": true}

var nonAlnum = regexp.MustCompile(`[^A-Za-z0-9]`)

// resumeCmd brings back the agent session in every Assistant tab, and in every
// working, needs or ready task's Chat tab, whose terminal is a bare shell again,
// as herdr-core leaves kept terminals after a reboot or a lost login. A tab
// with anything running in it is left alone, so it is safe to run any time.
func resumeCmd(raw []string) error {
	if len(raw) > 0 {
		return usage("resume takes no arguments")
	}
	unlock, err := resumeLock()
	if err != nil {
		return err
	}
	defer unlock()
	tabs, failed, err := agentTabs()
	if err != nil {
		return err
	}
	// Every tab of one Assistant or task maps to the same session, which can
	// run in one tab only: note which already have their agent up before resuming.
	agentIn := map[string]string{}
	resumed := map[string]string{} // by session: two spaces can share a folder
	var bare []agentTab
	for _, tab := range tabs {
		reply, err := hcJSON("get", tab.terminal)
		if err != nil {
			fmt.Printf("%s: could not: %v\n", tab.who, err)
			failed = true
			continue
		}
		if bareShell(reply) {
			bare = append(bare, tab)
			continue
		}
		program := foreground(reply)
		if program == "" {
			program = "a program hc does not name"
		}
		cli := detectCLI(tab.argv)
		app := statusAppFor(cli)
		if status, _ := reply["status"].(map[string]any); program == cli || (app != "" && status["app"] == app) {
			agentIn[tab.who] = tab.terminal
		}
		fmt.Printf("%s: skipped, %s runs in %s\n", tab.who, program, tab.terminal)
	}
	for _, tab := range bare {
		if other, ok := agentIn[tab.who]; ok {
			fmt.Printf("%s: skipped %s, its session already runs in %s\n", tab.who, tab.terminal, other)
			continue
		}
		cli := detectCLI(tab.argv)
		session, err := sessionForCLI(cli, tab)
		if err != nil {
			advice := "close the bare tab, set the task to todo and run shp start " + tab.who
			if tab.ready {
				advice = "leave this ready task awaiting acceptance; run shp reopen " + tab.who + " only if it needs more work"
			} else if strings.HasPrefix(tab.who, "space ") {
				name := strings.TrimSuffix(strings.TrimPrefix(tab.who, "space "), "'s Assistant")
				advice = "close the bare Assistant tab and run shp space start " + name
			}
			fmt.Printf("%s: could not: %v; %s\n", tab.who, err, advice)
			failed = true
			continue
		}
		if other, ok := resumed[session]; ok {
			fmt.Printf("%s: skipped, its session %s is already in %s\n", tab.who, session, other)
			continue
		}
		// An earlier resume may have taken minutes: look again before typing.
		reply, err := hcJSON("get", tab.terminal)
		if err != nil {
			fmt.Printf("%s: could not: %v\n", tab.who, err)
			failed = true
			continue
		}
		if program := foreground(reply); program != "" {
			fmt.Printf("%s: skipped, %s started in %s meanwhile\n", tab.who, program, tab.terminal)
			continue
		}
		agentIn[tab.who] = tab.terminal // even if it fails from here, the agent may be up on its session
		resumed[session] = tab.terminal
		if err := resume(tab, session); err != nil {
			fmt.Printf("%s: could not: %v\n", tab.who, err)
			failed = true
			continue
		}
		fmt.Printf("%s: resumed session %s in %s\n", tab.who, session, tab.terminal)
	}
	if failed {
		return exitCode(1)
	}
	return nil
}

// agentTabs finds every space's Assistant terminals and the worker terminals
// of the tasks that resume, by the labels shp gave them. A task that should
// resume but has no terminal is named, and failed reports it.
func agentTabs() (tabs []agentTab, failed bool, err error) {
	found, err := spaces()
	if err != nil {
		return nil, false, err
	}
	folderCount := map[string]int{}
	workspaceCount := map[string]int{}
	for _, s := range found {
		folderCount[expand(s.head.text("folder"))]++
		if workspace := s.head.text("herdr_space"); workspace != "" {
			workspaceCount[workspace]++
		}
	}
	for _, s := range found {
		workspace := s.head.text("herdr_space")
		if workspace == "" {
			continue
		}
		if why := assistantUnsettled(s.name); why != "" {
			fmt.Printf("space %s's Assistant: could not: %s\n", s.name, why)
			failed = true
			continue
		}
		labelled, legacy, err := coordinatorTerminals(workspace, s.name)
		if err != nil {
			return nil, false, err
		}
		newAssistant := true
		alive := labelled
		if len(alive) == 0 && len(legacy) > 0 {
			if workspaceCount[workspace] > 1 {
				fmt.Printf("space %s's Assistant: could not: its terminal in %s has no space label and is ambiguous; run shp space start %s after closing it\n", s.name, workspace, s.name)
				failed = true
				continue
			}
			alive, newAssistant = legacy, false
		}
		if len(alive) == 0 {
			continue
		}
		folder := expand(s.head.text("folder"))
		argv, ok, err := readArgvFile(assistantArgvPath(s.name))
		if err != nil {
			fmt.Printf("space %s's Assistant: could not: %v\n", s.name, err)
			failed = true
			continue
		}
		opening := "You are the Assistant for" // legacy sessions, when unambiguous
		if ok || newAssistant || folderCount[folder] > 1 {
			opening = "You are the Assistant for the space " + s.name + ","
		}
		if !ok {
			if newAssistant {
				fmt.Printf("space %s's Assistant: could not: its labelled terminal %s has no saved argv; close it and run shp space start %s\n", s.name, alive[0], s.name)
				failed = true
				continue
			}
			// Legacy Assistant: its space override or the coordinator config.
			argv = s.head.words("coordinator")
			if len(argv) == 0 {
				cfg, err := config()
				if err != nil {
					fmt.Printf("space %s's Assistant: could not: %v\n", s.name, err)
					failed = true
					continue
				}
				argv = cfg.words("coordinator")
			}
		}
		for _, terminal := range alive {
			tabs = append(tabs, agentTab{
				who:      "space " + s.name + "'s Assistant",
				terminal: terminal,
				folder:   folder,
				argv:     argv,
				opening:  opening,
				message:  fmt.Sprintf("%s Check your space with shp list --space %s and re-run what was in flight.", restarted, s.name),
			})
		}
	}
	tasks, problems := allTasks()
	for _, problem := range problems {
		fmt.Fprintf(os.Stderr, "shp: %v\n", problem)
		failed = true // its worker may be one to resume
	}
	for _, t := range tasks {
		status := t.head.text("status")
		if !resumeStatuses[status] {
			continue
		}
		labels := []string{"herdr.role=worker", "herdr.task=" + t.id}
		opening := "You are the worker for task " + t.id + " "
		if launch := t.head.text("launch_id"); launch != "" {
			opening = workerOpening(t, launch)
		}
		separate, err := taskSeparate(t)
		if err != nil {
			fmt.Printf("%s: could not: %v\n", t.id, err)
			failed = true
			continue
		}
		if separate && t.head.text("stage") != "" {
			labels = []string{"herdr.stage=" + t.head.text("stage"), "herdr.task=" + t.id}
			if launch := t.head.text("launch_id"); launch != "" {
				labels = append(labels, "herdr.launch="+launch)
			}
			if launch := t.head.text("launch_id"); launch != "" {
				opening = stageOpening(t, t.head.text("stage"), launch)
			} else {
				opening = "You are the " + t.head.text("stage") + " for task " + t.id + " "
			}
		}
		alive, err := liveTerminals(labels...)
		if err != nil {
			return nil, false, err
		}
		if len(alive) == 0 {
			fmt.Printf("%s: could not: it is %s but has no live worker terminal\n", t.id, status)
			failed = true
			continue
		}
		if err := launchConfirmed(t); err != nil {
			fmt.Printf("%s: could not: %v\n", t.id, err)
			failed = true
			continue
		}
		// A space that will not read is the person's to fix before anything
		// is typed into its workers.
		if _, _, _, err := loadSpace(t.space); err != nil {
			fmt.Printf("%s: could not: its space %s will not read: %v\n", t.id, t.space, err)
			failed = true
			continue
		}
		argv, err := taskArgv(t)
		if err != nil {
			fmt.Printf("%s: could not: %v\n", t.id, err)
			failed = true
			continue
		}
		for _, terminal := range alive {
			tabs = append(tabs, agentTab{
				who:      t.id,
				taskID:   t.id,
				launchID: t.head.text("launch_id"),
				ready:    status == "ready",
				terminal: terminal,
				folder:   expand(t.head.text("worktree")),
				argv:     argv,
				opening:  opening, // the current stage guide's first words
				message:  resumeMessage(t),
			})
		}
	}
	return tabs, failed, nil
}

// resumeMessage is what a resumed task's agent is told, from its latest state.
func resumeMessage(t task) string {
	if t.head.text("status") != "working" || paused(t.head.text("step")) || len(t.head.list("asks")) > 0 {
		return fmt.Sprintf("%s Task %s waits for the person: stay paused and do nothing.", restarted, t.id)
	}
	return fmt.Sprintf("%s Check task %s with shp show %s and re-run what was in flight.", restarted, t.id, t.id)
}

// bareShell reports a live terminal whose own process is a recognized shell.
func bareShell(reply map[string]any) bool {
	if reply["state"] != "live" {
		return false
	}
	front, _ := reply["foreground"].(map[string]any)
	if front == nil {
		return false
	}
	name, _ := front["name"].(string)
	pid := foregroundPID(reply)
	shellPID, _ := front["pid"].(float64)
	termPID, _ := reply["pid"].(float64)
	return shellProgram(name) && pid > 0 && shellPID == termPID && shellPID > 0
}

// shellIdentity is the name and PID of the program in a terminal's front.
func shellIdentity(reply map[string]any) (string, int) {
	front, _ := reply["foreground"].(map[string]any)
	name, _ := front["name"].(string)
	return name, foregroundPID(reply)
}

// posixShell reports a shell that reads shellLine's quoting as argv.
func posixShell(name string) bool {
	switch filepath.Base(name) {
	case "bash", "sh", "dash", "zsh", "ksh", "ash", "mksh", "yash":
		return true
	}
	return false
}

// foreground is the program running in a terminal's shell, empty only when
// the shell itself is in front.
func foreground(reply map[string]any) string {
	front, _ := reply["foreground"].(map[string]any)
	if bareShell(reply) {
		return ""
	}
	if program, _ := front["name"].(string); program != "" {
		return program
	}
	return "a program hc does not name"
}

// sessionForCLI finds the newest session of the given CLI for a tab whose
// first prompt starts with the tab's opening.
func sessionForCLI(cli string, tab agentTab) (string, error) {
	switch cli {
	case "claude":
		return claudeSessionFor(tab.folder, tab.opening)
	case "pi":
		return piSessionFor(tab.folder, tab.opening)
	case "agy":
		return agySessionFor(tab)
	}
	return "", refuse("its agent is not claude, pi or agy, which alone resume a session")
}

// claudeSessionFor is the newest Claude session kept for a folder whose first
// prompt starts with opening. Claude keeps a folder's sessions in
// ~/.claude/projects/<the folder's path, each other character a dash>.
func claudeSessionFor(folder, opening string) (string, error) {
	real, err := resolveDir(folder)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(homeDir(), ".claude", "projects", nonAlnum.ReplaceAllString(real, "-"))
	paths, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	modified := map[string]time.Time{}
	for _, path := range paths {
		if info, err := os.Stat(path); err == nil {
			modified[path] = info.ModTime()
		}
	}
	slices.SortFunc(paths, func(a, b string) int { return modified[b].Compare(modified[a]) })
	for _, path := range paths {
		prompt, err := firstPrompt(path)
		if err != nil {
			return "", err
		}
		if strings.HasPrefix(prompt, opening) {
			return strings.TrimSuffix(filepath.Base(path), ".jsonl"), nil
		}
	}
	return "", refuse("no Claude session in %s starts with %q", tilde(dir), opening)
}

// piSessionFor is the newest pi session kept for a folder whose first user
// message starts with opening. pi keeps sessions in
// ~/.pi/agent/sessions/--<path with / as ->--/<id>.jsonl, named after the
// folder's path with the leading / stripped. The first line of a session
// records its cwd; the first user message holds the opening. Returns the
// .jsonl path (not the id) so pi never treats a symlinked folder as a
// cross-project session and prompts to fork.
func piSessionFor(folder, opening string) (string, error) {
	real, err := resolveDir(folder)
	if err != nil {
		return "", err
	}
	seen := map[string]bool{}
	var dirs []string
	for _, path := range []string{real, folder} {
		abs, err := filepath.Abs(expand(path))
		if err != nil {
			continue
		}
		sanitized := strings.ReplaceAll(strings.TrimPrefix(abs, "/"), "/", "-")
		dir := filepath.Join(homeDir(), ".pi", "agent", "sessions", "--"+sanitized+"--")
		if !seen[dir] {
			seen[dir] = true
			dirs = append(dirs, dir)
		}
	}
	modified := map[string]time.Time{}
	var paths []string
	for _, dir := range dirs {
		found, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
		for _, path := range found {
			if info, err := os.Stat(path); err == nil {
				modified[path] = info.ModTime()
				paths = append(paths, path)
			}
		}
	}
	slices.SortFunc(paths, func(a, b string) int { return modified[b].Compare(modified[a]) })
	for _, path := range paths {
		prompt, err := piFirstPrompt(path)
		if err != nil {
			return "", err
		}
		if strings.HasPrefix(prompt, opening) {
			return path, nil
		}
	}
	return "", refuse("no pi session for %s starts with %q", tilde(folder), opening)
}

// piFirstPrompt is the text of the first user message in a pi session.
func piFirstPrompt(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", wrap(path, err)
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	for {
		line, err := reader.ReadBytes('\n')
		var entry struct {
			Type    string
			Message struct {
				Role    string
				Content json.RawMessage
			}
		}
		if json.Unmarshal(line, &entry) == nil && entry.Type == "message" && entry.Message.Role == "user" {
			return messageText(entry.Message.Content), nil
		}
		if errors.Is(err, io.EOF) {
			return "", nil
		}
		if err != nil {
			return "", wrap(path, err)
		}
	}
}

// agySessionFor is the newest agy conversation whose first user request
// starts with the tab's opening. agy keeps every conversation under one brain
// directory, ~/.gemini/antigravity-cli/brain/<id>/.system_generated/logs/
// transcript_full.jsonl, so the folder does not narrow the search; the opening
// text does. A legacy opening ("You are the Assistant for" without a space
// name) is ambiguous across spaces, so the space name must also appear.
func agySessionFor(tab agentTab) (string, error) {
	brain := filepath.Join(homeDir(), ".gemini", "antigravity-cli", "brain")
	paths, _ := filepath.Glob(filepath.Join(brain, "*", ".system_generated", "logs", "transcript_full.jsonl"))
	modified := map[string]time.Time{}
	for _, path := range paths {
		if info, err := os.Stat(path); err == nil {
			modified[path] = info.ModTime()
		}
	}
	slices.SortFunc(paths, func(a, b string) int { return modified[b].Compare(modified[a]) })
	spaceName := ""
	if strings.HasPrefix(tab.who, "space ") && strings.HasSuffix(tab.who, "'s Assistant") {
		spaceName = strings.TrimSuffix(strings.TrimPrefix(tab.who, "space "), "'s Assistant")
	}
	legacyOpening := tab.opening == "You are the Assistant for"
	for _, path := range paths {
		prompt, err := agyFirstPrompt(path)
		if err != nil {
			return "", err
		}
		if !strings.HasPrefix(prompt, tab.opening) {
			continue
		}
		if legacyOpening && spaceName != "" && !strings.Contains(prompt, "the space "+spaceName+",") &&
			!strings.Contains(prompt, "Your space is "+spaceName+" ") {
			continue
		}
		return filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(path)))), nil
	}
	return "", refuse("no agy conversation starts with %q", tab.opening)
}

// agyFirstPrompt is the content of the first USER_INPUT line of an agy
// transcript, with the <USER_REQUEST> wrapper stripped. Real transcripts may
// start with a SYSTEM_MESSAGE before the first USER_INPUT, so scan until one
// is found.
func agyFirstPrompt(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", wrap(path, err)
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	for {
		line, err := reader.ReadBytes('\n')
		var entry struct {
			StepIndex int    `json:"step_index"`
			Source    string `json:"source"`
			Type      string `json:"type"`
			Content   string `json:"content"`
		}
		if json.Unmarshal(line, &entry) == nil && entry.Type == "USER_INPUT" {
			content := entry.Content
			content = strings.TrimPrefix(content, "<USER_REQUEST>\n")
			content = strings.TrimSuffix(content, "\n</USER_REQUEST>")
			return content, nil
		}
		if errors.Is(err, io.EOF) {
			return "", nil
		}
		if err != nil {
			return "", wrap(path, err)
		}
	}
}

// firstPrompt is the text of the first user message in a Claude transcript,
// one JSON entry per line.
func firstPrompt(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", wrap(path, err)
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	for {
		line, err := reader.ReadBytes('\n') // a line can be far longer than a Scanner's buffer
		var entry struct {
			Type    string
			Message struct{ Content json.RawMessage }
		}
		if json.Unmarshal(line, &entry) == nil && entry.Type == "user" {
			return messageText(entry.Message.Content), nil
		}
		if errors.Is(err, io.EOF) {
			return "", nil
		}
		if err != nil {
			return "", wrap(path, err)
		}
	}
}

// messageText is a message's content: a string, or the first of its text blocks.
func messageText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var blocks []struct{ Type, Text string }
	_ = json.Unmarshal(content, &blocks)
	for _, block := range blocks {
		if block.Type == "text" {
			return block.Text
		}
	}
	return ""
}

// resume types the role's command with its session flag into a tab's shell,
// waits for the agent to come up and tells it what happened.
func resume(tab agentTab, session string) error {
	cli := detectCLI(tab.argv)
	if cli == "" {
		return refuse("its agent is not claude, pi or agy, which alone resume a session")
	}
	if cli == "claude" && !slices.ContainsFunc(tab.argv, func(arg string) bool { return arg == "--model" || strings.HasPrefix(arg, "--model=") }) {
		return refuse("its agent has no --model") // it would run on the default model
	}
	if tab.taskID != "" {
		// Held throughout, so no handoff, ask or pause changes the task's
		// owner or state between these checks and the restart message.
		unlock, err := lockTaskFile(tab.taskID, "routing", true)
		if err != nil {
			return err
		}
		defer unlock()
		current, err := loadTask(tab.taskID)
		if err != nil {
			return err
		}
		if err := tabOwnsTask(tab, current); err != nil {
			return err
		}
		owner, err := currentTerminal(tab.taskID)
		if err != nil || owner != tab.terminal {
			return refuse("%s is not task %s's one current terminal; not resuming into it", tab.terminal, tab.taskID)
		}
	}
	beforeResume, err := hcJSON("get", tab.terminal)
	if err != nil {
		return refuse("could not check %s before resuming: %v", tab.terminal, err)
	}
	shell, shellPID := shellIdentity(beforeResume)
	if !bareShell(beforeResume) || !posixShell(shell) {
		return refuse("%s is not a bare POSIX shell; not resuming into it", tab.terminal)
	}
	// A half-typed line would prefix the command, so clear it first.
	if _, err := hc("keys", tab.terminal, "ctrl+e", "ctrl+u"); err != nil {
		return err
	}
	again, err := hcJSON("get", tab.terminal)
	if err != nil {
		return refuse("could not recheck %s before resuming: %v", tab.terminal, err)
	}
	againShell, againPID := shellIdentity(again)
	if !bareShell(again) || againShell != shell || againPID != shellPID {
		return refuse("%s changed before the resume command; not typing into it", tab.terminal)
	}
	argv := resumeArgv(cli, tab.argv)
	command := append(argv, resumeFlagFor(cli), session)
	if _, err := hc("send", "--", tab.terminal, shellLine(command)); err != nil {
		return err
	}
	// From here the agent may be up, and a later run skips the tab: every
	// error says the message is missing, for the person to send it.
	app := statusAppFor(cli)
	if err := awaitAgent(tab.terminal, app); err != nil {
		return refuse("typed the resume of %s, but %v; it was not told of the restart", session, err)
	}
	_, _ = hcJSON("wait", tab.terminal, "--timeout", "60") // a resume still loading only delays the message
	// Verify against the argv actually typed, not the saved one.
	effective := tab
	effective.argv = argv
	resumed, err := verifyResumedForeground(effective, session, cli, true, 0)
	if err != nil {
		return err
	}
	pid := foregroundPID(resumed)
	message := tab.message
	if tab.taskID != "" {
		// Record the resumed owner before anything else can fail, so answers
		// reach it once a startup dialog is cleared.
		if _, err := update(tab.taskID, func(cur *task) error {
			if err := tabOwnsTask(tab, *cur); err != nil {
				return err
			}
			message = resumeMessage(*cur)
			cur.head.set("resumed_session", session)
			name, _ := shellIdentity(resumed)
			setAgent(&cur.head, pid, name)
			return nil
		}); err != nil {
			return refuse("it is back on %s, but its session could not be recorded: %v", session, err)
		}
	}
	// The last read before typing: the same session and process, and no
	// dialog in front.
	reply, err := verifyResumedForeground(effective, session, cli, true, pid)
	if err != nil {
		return err
	}
	if status, _ := reply["status"].(map[string]any); status["app"] != app || status["state"] == "blocked" {
		return refuse("it is back on %s, but the agent is gone or waits on a dialog; it was not told of the restart", session)
	}
	if _, err := hc("send", "--", tab.terminal, message); err != nil {
		return refuse("it is back on %s, but was not told of the restart: %v", session, err)
	}
	return nil
}

// tabOwnsTask checks a resumed tab still belongs to its task's current launch
// and that the task still resumes.
func tabOwnsTask(tab agentTab, t task) error {
	if tab.launchID != "" && t.head.text("launch_id") != tab.launchID {
		return refuse("task %s changed owner; %s was not resumed", tab.taskID, tab.terminal)
	}
	if !resumeStatuses[t.head.text("status")] {
		return refuse("task %s is now %s; %s was not resumed", tab.taskID, t.head.text("status"), tab.terminal)
	}
	return launchConfirmed(t)
}

// verifyResumedForeground reads the terminal and checks it runs the resumed
// session: by argv, or, when hc omits argv after shp's own typed command, by
// name and app. A nonzero pid must match too.
func verifyResumedForeground(tab agentTab, session, cli string, startedBare bool, pid int) (map[string]any, error) {
	reply, err := hcJSON("get", tab.terminal)
	if err != nil {
		return nil, err
	}
	if pid > 0 && foregroundPID(reply) != pid {
		return nil, refuse("%s is no longer running the resumed session; it was not told of the restart", tab.terminal)
	}
	app := statusAppFor(cli)
	ok := agent{argv: tab.argv, folder: tab.folder, resumedSession: session, resumeFlag: resumeFlagFor(cli)}.runsIn(reply)
	if !ok && startedBare && reply["state"] == "live" {
		front, _ := reply["foreground"].(map[string]any)
		status, _ := reply["status"].(map[string]any)
		name, _ := front["name"].(string)
		rawArgv, hasArgv := front["argv"]
		actual, _ := asStrings(rawArgv)
		// Older hc replies may omit argv; pi may rewrite its title to just
		// "pi". A verified shell-to-agent transition of our own typed command
		// is positive evidence, from a real process other than the shell.
		titleOnly := cli == "pi" && hasArgv && len(actual) == 1 && filepath.Base(actual[0]) == "pi"
		ok = (!hasArgv || titleOnly) && name == filepath.Base(tab.argv[0]) && status["app"] == app &&
			foregroundPID(reply) > 0 && front["pid"] != reply["pid"]
	}
	if !ok {
		return nil, refuse("typed the resume of %s, but %s is not running the resumed session; it was not told of the restart", session, tab.terminal)
	}
	return reply, nil
}

// awaitAgent waits up to a minute for a terminal to report the given app.
func awaitAgent(terminal, app string) error {
	for range 60 {
		reply, err := hcJSON("get", terminal)
		if err != nil {
			return err
		}
		if status, _ := reply["status"].(map[string]any); status["app"] == app {
			return nil
		}
		time.Sleep(time.Second)
	}
	return refuse("%s did not come up within a minute", app)
}

// plainWord is a word a shell reads as itself.
var plainWord = regexp.MustCompile(`^[A-Za-z0-9_./:=@%+-]+$`)

// shellLine is a command line a POSIX shell reads back as argv.
func shellLine(argv []string) string {
	words := make([]string, len(argv))
	for i, word := range argv {
		if plainWord.MatchString(word) {
			words[i] = word
		} else {
			words[i] = "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
		}
	}
	return strings.Join(words, " ")
}

// paused reports whether a working task's step marks its worker as stopped to
// wait for the person, as in "PAUSED: dropped by the redesign".
func paused(step string) bool {
	return strings.HasPrefix(step, "PAUSED:") || strings.HasPrefix(step, "STOPPED:")
}

// resumeLock lets one resume run at a time, so two never type into the same
// tabs. It is not the store's lock, which a resume would hold for minutes.
func resumeLock() (func(), error) {
	dir := store()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, wrap(dir, err)
	}
	path := filepath.Join(dir, ".resume.lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, wrap(path, err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, refuse("another shp resume is running")
	}
	return func() { file.Close() }, nil
}
