package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	unlock, err := lockStoreFile(".assistant-"+name+".lock", "space "+name, true)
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
	prompt := coordinatorPrompt(name, head, path, r.body)
	reply, err := herdrApp("tab.new", map[string]any{
		"name":   "Assistant",
		"space":  workspace,
		"folder": folder,
		"argv":   argv,
		"task":   prompt,
	})
	terminal, _ := reply["terminal"].(string)
	if err != nil {
		return cleanupTerminal(terminal, err)
	}
	if terminal == "" {
		return refuse("herdr-app made no Assistant terminal for space %s", name)
	}
	if _, err := hc("label", terminal, "herdr.role=coordinator", "herdr.space_name="+name); err != nil {
		return failedAssistant(terminal, name, err)
	}
	if _, err := awaitMessage(terminal, name, agent{argv: argv, folder: folder}, prompt, deliveryAttempts, reply); err != nil {
		return failedAssistant(terminal, name, err)
	}

	fmt.Printf("space %s: its Assistant is in %s\n", name, terminal)
	return nil
}

// coordinatorTerminals splits a Herdr space's live Assistants into those
// labelled for this shp space and legacy unlabelled ones.
func coordinatorTerminals(workspace, space string) (labelled, legacy []string, err error) {
	reply, err := hcJSON("ls", "--label", "herdr.role=coordinator", "--label", "herdr.space="+workspace)
	if err != nil {
		return nil, nil, err
	}
	terminals, ok := reply["terminals"].([]any)
	if !ok {
		return nil, nil, refuse("hc ls returned no terminal list")
	}
	for _, item := range terminals {
		terminal, _ := item.(map[string]any)
		address, _ := terminal["address"].(string)
		if terminal["state"] != "live" || address == "" {
			continue
		}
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
	if err := stopTerminal(terminal); err != nil {
		return fmt.Errorf("%w; %v", delivery, err)
	}
	_ = os.Remove(assistantArgvPath(name))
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
