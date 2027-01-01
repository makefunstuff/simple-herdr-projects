package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// spaceStartCmd starts the Assistant of every space, or of the one named.
// A space that already has a live Assistant is left alone.
func spaceStartCmd(raw []string) error {
	a, err := parseArgs(raw, nil, nil)
	if err != nil {
		return err
	}
	if len(a.words) > 1 {
		return usage("space start takes at most one space")
	}
	var names []string
	if len(a.words) == 1 {
		names = a.words
	} else {
		found, err := spaces()
		if err != nil {
			return err
		}
		for _, s := range found {
			names = append(names, s.name)
		}
		slices.Sort(names)
	}
	failed := false
	for _, name := range names {
		if err := startCoordinator(name); err != nil {
			fmt.Fprintf(os.Stderr, "shp: %v\n", err)
			failed = true
		}
	}
	if failed {
		return exitCode(1)
	}
	return nil
}

// Assistant argv is kept like a worker's, so resume keeps the model the
// Assistant was launched with after its role file changes.
func assistantArgvPath(name string) string {
	return filepath.Join(store(), ".assistant-"+name+".argv.json")
}

// coordinatorPrompt is the first message a space's Assistant gets. Lines a
// previous shipped guide repeats from the fixed prompt are dropped.
func coordinatorPrompt(name string, head header, path, body string) string {
	folder := expand(head.text("folder"))
	fixed := fmt.Sprintf("You are the Assistant for the space %s, working in %s.\n", name, tilde(folder)) +
		"Read the space file " + tilde(path) + ": its body is the space's brief.\n" +
		"You never write or edit code, and you never decide acceptance: only the person accepts, marks done, merges or removes a worktree."
	filled := fillGuide(body, "{{space}}", name, "{{folder}}", tilde(folder), "{{file}}", tilde(path))
	legacy := map[string]bool{
		fmt.Sprintf("You are the Assistant for the space %s, working in %s.", name, tilde(folder)):           true,
		"Read the space file " + tilde(path) + ": its body is the space's brief.":                            true,
		"- Only the person accepts a task. Never accept, mark done, merge or remove a worktree on your own.": true,
		"- Never write or edit code yourself; read files, git and tests to plan and check the work.":         true,
	}
	body = dropLines(filled, func(line string) bool { return legacy[line] })
	return fixed + "\n\n" + body
}

// startCoordinator opens a space's Assistant in its Herdr space, in the
// Assistant tab, and points it at the space file.
func startCoordinator(name string) error {
	// One start at a time per space: the live check, the argv snapshot, the
	// launch and any cleanup belong together.
	if !spaceName.MatchString(name) {
		return refuse("invalid space name %q", name)
	}
	unlock, err := lockStoreFile(assistantLock(name), "space "+name, true)
	if err != nil {
		return err
	}
	defer unlock()
	path, head, _, err := loadSpace(name)
	if err != nil {
		return err
	}
	r, err := loadRole("assistant", false)
	if err != nil {
		return err
	}
	cfg, err := config()
	if err != nil {
		return err
	}
	argv := roleAgent("assistant", r, nil, head, cfg)
	if err := checkArgv("assistant", argv); err != nil {
		return err
	}
	folder := expand(head.text("folder"))
	if !exists(folder) {
		return refuse("space %s: its folder %s is gone", name, tilde(folder))
	}
	workspace := head.text("herdr_space")
	if workspace != "" {
		open, err := openSpace(workspace)
		if err != nil {
			return err
		}
		if open == nil {
			workspace = "" // closed by hand: make or find the one at the folder
		}
	}
	if workspace == "" {
		workspace, err = repoSpace(name, folder)
		if err != nil {
			return err
		}
		if err := recordHerdrSpace(name, workspace); err != nil {
			return err
		}
	}
	if err := settlePendingAssistant(name); err != nil {
		return err
	}
	labelled, legacy, err := coordinatorTerminals(workspace, name)
	if err != nil {
		return err
	}
	if len(labelled) > 0 {
		fmt.Printf("space %s: its Assistant is already live in %s\n", name, labelled[0])
		return nil
	}
	if len(legacy) > 0 {
		spacesList, err := spaces()
		if err != nil {
			return err
		}
		sharing := 0
		for _, other := range spacesList {
			if other.head.text("herdr_space") == workspace {
				sharing++
			}
		}
		if sharing > 1 {
			return refuse("space %s: the unlabelled Assistant in %s is ambiguous between %d spaces; close it and run shp space start %s", name, workspace, sharing, name)
		}
		fmt.Printf("space %s: its Assistant is already live in %s\n", name, legacy[0])
		return nil
	}
	if err := writeArgvFile(assistantArgvPath(name), argv); err != nil {
		return err
	}
	// Until the Assistant is labelled and told its task, or known gone, the
	// pending file stops another start from launching a second one.
	pending := assistantPendingPath(name)
	if err := writeText(pending, ""); err != nil {
		return err
	}
	prompt := coordinatorPrompt(name, head, path, r.body)
	reply, err := herdrApp("tab.new", map[string]any{
		"name":   "Assistant",
		"space":  workspace,
		"folder": folder,
		"argv":   argv,
		"task":   prompt,
		"focus":  false,
	})
	terminal, _ := reply["terminal"].(string)
	if terminal != "" {
		if err := writeText(pending, terminal); err != nil {
			return err
		}
	}
	if err != nil {
		var failure herdrError
		if terminal == "" && errors.As(err, &failure) && failure.structured {
			_ = os.Remove(pending) // herdr-app said what failed: nothing started
			return err
		}
		return failedAssistant(terminal, name, err)
	}
	if terminal == "" {
		return refuse("herdr-app made no Assistant terminal for space %s; check workspace %s for a stray Assistant, close it and delete %s", name, workspace, tilde(pending))
	}
	if _, err := hc("label", terminal, "herdr.role=coordinator", "herdr.space_name="+name); err != nil {
		return failedAssistant(terminal, name, err)
	}
	if _, err := awaitMessage(terminal, name, agent{argv: argv, folder: folder}, prompt, deliveryAttempts, reply); err != nil {
		var quiet quietExit
		if errors.As(err, &quiet) && quiet.exited() {
			err = refuse("space %s: the Assistant exited right after launch", name)
		}
		return failedAssistant(terminal, name, err)
	}
	if reply, err := hcJSON("get", terminal); err != nil {
		return failedAssistant(terminal, name, err)
	} else if reply["state"] != "live" || bareShell(reply) {
		return failedAssistant(terminal, name, refuse("space %s: the Assistant exited right after launch", name))
	}
	if err := os.Remove(pending); err != nil {
		return wrap(pending, err)
	}
	fmt.Printf("space %s: its Assistant is in %s\n", name, terminal)
	return nil
}

// assistantUnsettled says why a space's Assistant must not be resumed: a
// start is under way, or an earlier one never confirmed its Assistant.
func assistantUnsettled(name string) string {
	unlock, err := lockStoreFile(assistantLock(name), "space "+name, false)
	if err != nil {
		return err.Error()
	}
	defer unlock()
	if exists(assistantPendingPath(name)) {
		return fmt.Sprintf("an earlier start never confirmed its Assistant; close any Assistant tab of the space and run shp space start %s", name)
	}
	return ""
}

func assistantLock(name string) string { return ".assistant-" + name + ".lock" }

func assistantPendingPath(name string) string {
	return filepath.Join(store(), ".assistant-"+name+".pending")
}

// settlePendingAssistant clears what an earlier start left unresolved once
// its terminal is confirmed gone, and refuses while it may still run.
func settlePendingAssistant(name string) error {
	pending := assistantPendingPath(name)
	data, err := os.ReadFile(pending)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return wrap(pending, err)
	}
	terminal := strings.TrimSpace(string(data))
	if terminal == "" {
		return refuse("space %s: an earlier Assistant launch has no known terminal; close any stray Assistant tab, then delete %s", name, tilde(pending))
	}
	if err := confirmStopped(terminal); err != nil {
		return refuse("space %s: an earlier Assistant in %s was not confirmed closed: %v", name, terminal, err)
	}
	return os.Remove(pending)
}

// coordinatorTerminals splits a Herdr space's live Assistants into those
// labelled for this shp space and legacy unlabelled ones.
func coordinatorTerminals(workspace, space string) (labelled, legacy []string, err error) {
	alive, err := liveTerminals("herdr.role=coordinator", "herdr.space="+workspace)
	if err != nil {
		return nil, nil, err
	}
	for _, address := range alive {
		detail, err := hcJSON("get", address)
		if err != nil {
			return nil, nil, err
		}
		labels, _ := detail["labels"].(map[string]any)
		name, _ := labels["herdr.space_name"].(string)
		switch {
		case name == space:
			labelled = append(labelled, address)
		case name == "":
			legacy = append(legacy, address)
		}
	}
	return labelled, legacy, nil
}

func failedAssistant(terminal, name string, delivery error) error {
	if terminal == "" {
		return fmt.Errorf("%w; the Assistant's terminal is unknown: check for a stray one, close it and delete %s", delivery, tilde(assistantPendingPath(name)))
	}
	if err := stopTerminal(terminal); err != nil {
		return fmt.Errorf("%w; %v", delivery, err)
	}
	_ = os.Remove(assistantArgvPath(name))
	_ = os.Remove(assistantPendingPath(name))
	return delivery
}

// recordHerdrSpace saves the Herdr space a space was found in.
func recordHerdrSpace(name, id string) error {
	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	path, head, body, err := loadSpace(name)
	if err != nil {
		return err
	}
	head.set("herdr_space", id)
	return writeText(path, render(head, body))
}
