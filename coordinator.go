package main

import (
	"fmt"
	"os"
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

// coordinatorPrompt is the first message a space's Assistant gets. A guide
// without placeholders is hc's own assistant template; the space's details
// are appended for it.
func coordinatorPrompt(name string, head header, path string) string {
	body := coordinatorGuide
	if r, err := loadRole("assistant", false); err == nil && r.from != "embedded" {
		body = r.body
	}
	folder := expand(head.text("folder"))
	prompt := fmt.Sprintf("You are the Assistant for the space %s, working in %s.\n", name, tilde(folder)) +
		"Read the space file " + tilde(path) + ": its body is the space's brief.\n" +
		"You never write or edit code, and you never decide acceptance: only the person accepts, marks done, merges or removes a worktree.\n\n" + body
	if !strings.Contains(body, "{{") {
		prompt += fmt.Sprintf("\nYour space is %s at %s; its file is %s.\n", name, tilde(folder), tilde(path))
	}
	return fillGuide(prompt, "{{space}}", name, "{{folder}}", tilde(folder), "{{file}}", tilde(path))
}

// startCoordinator opens a space's Assistant in its Herdr space, in the
// Assistant tab, and points it at the space file.
func startCoordinator(name string) error {
	path, head, _, err := loadSpace(name)
	if err != nil {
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
	alive, err := liveTerminals("herdr.role=coordinator", "herdr.space="+workspace)
	if err != nil {
		return err
	}
	if len(alive) > 0 {
		fmt.Printf("space %s: its Assistant is already live in %s\n", name, alive[0])
		return nil
	}
	argv := head.words("coordinator")
	if len(argv) == 0 {
		cfg, err := config()
		if err != nil {
			return err
		}
		if r, err := loadRole("assistant", false); err == nil && len(r.agent) > 0 {
			argv = r.agent
		} else {
			argv = cfg.words("coordinator")
		}
	}
	prompt := coordinatorPrompt(name, head, path)
	reply, err := herdrApp("tab.new", map[string]any{
		"name":   "Assistant",
		"space":  workspace,
		"folder": folder,
		"argv":   argv,
		"task":   prompt,
	})
	if err != nil {
		return err
	}
	terminal, _ := reply["terminal"].(string)
	if terminal == "" {
		return refuse("herdr-app made no Assistant terminal for space %s", name)
	}
	if _, err := hc("label", terminal, "herdr.role=coordinator"); err != nil {
		return err
	}
	if err := deliver(terminal, prompt, name); err != nil {
		return err
	}
	fmt.Printf("space %s: its Assistant is in %s\n", name, terminal)
	return nil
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
