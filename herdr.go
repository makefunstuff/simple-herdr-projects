package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// herdrSpace is a space as herdr-app ls lists it; Machine is empty on this computer.
type herdrSpace struct {
	ID      string
	Folder  string
	Machine string
	Tabs    []struct {
		Name      string
		Terminals []struct {
			Terminal string `json:"terminal"`
		}
	}
}

// taskTabs are the tabs a task's space gets after Chat. The mods follow the
// space's folder; a tab whose mod is not installed is a shell there instead.
var taskTabs = []struct{ name, mod string }{
	{"Terminal", ""},
	{"Files", "px-files"},
	{"Changes", "px-changes"},
}

// herdrSpaces lists the spaces in Herdr's window.
func herdrSpaces() ([]herdrSpace, error) {
	out, errOut, err := run("herdr-app", "ls")
	if err != nil {
		return nil, refuse("herdr-app ls: %s", reason(errOut, out))
	}
	var listed struct{ Spaces *[]herdrSpace }
	if err := json.Unmarshal([]byte(out), &listed); err != nil || listed.Spaces == nil {
		return nil, refuse("herdr-app ls printed no space list")
	}
	return *listed.Spaces, nil
}

// openSpace is the space with this id, or nil when it is not open.
func openSpace(id string) (*herdrSpace, error) {
	listed, err := herdrSpaces()
	if err != nil {
		return nil, err
	}
	for i := range listed {
		if listed[i].ID == id {
			return &listed[i], nil
		}
	}
	return nil, nil
}

// repoSpace is the id of the Herdr space at a repo's checkout, made when
// there is none: Herdr nests each worktree's space under the first space at
// its checkout, so this is what puts task spaces under the repo.
func repoSpace(name, repo string) (string, error) {
	listed, err := herdrSpaces()
	if err != nil {
		return "", err
	}
	for _, s := range listed {
		if s.Machine != "" || s.Folder == "" {
			continue
		}
		if folder, err := resolveDir(s.Folder); err == nil && folder == repo {
			return s.ID, nil
		}
	}
	reply, err := herdrApp("space.new", map[string]any{"name": name, "folder": repo, "focus": false})
	if err != nil {
		return "", err
	}
	id, _ := reply["space"].(string)
	if id == "" {
		return "", refuse("herdr-app made no space for %s", tilde(repo))
	}
	return id, nil
}

// openTab adds a tab to a task's space: the mod when it is installed, else a
// shell in the worktree. The terminal is labelled with the task so
// killTerminals cleans it up too.
func openTab(workspace, worktree, name, mod, id string) error {
	payload := map[string]any{"name": name, "space": workspace, "focus": false}
	if mod != "" && isFile(filepath.Join(appHome(), "mods", mod, "main.js")) {
		payload["mod"] = mod
		payload["props"] = map[string]any{"folder": worktree} // px-pr reads it; the others follow the space
	} else {
		payload["folder"] = worktree
	}
	reply, err := herdrApp("tab.new", payload)
	if err != nil {
		return err
	}
	if terminal, _ := reply["terminal"].(string); terminal != "" {
		if _, err := hc("label", terminal, "herdr.task="+id); err != nil {
			kill([]string{terminal})
			return err
		}
	}
	return nil
}

// appHome is herdr-app's own folder, where its mods are installed.
func appHome() string {
	if home := os.Getenv("HERDR_APP_HOME"); home != "" {
		return home
	}
	return filepath.Join(homeDir(), ".config", "herdr-app")
}

// openTaskTabs gives a new task space its tabs after Chat; one that will not
// open is named and left out.
func openTaskTabs(t task, workspace string) {
	for _, tab := range taskTabs {
		if err := openTab(workspace, expand(t.head.text("worktree")), tab.name, tab.mod, t.id); err != nil {
			fmt.Fprintf(os.Stderr, "shp: %v; %s has no %s tab\n", err, t.id, tab.name)
		}
	}
}

// openPRTab gives a task's space its PR tab, unless it has one.
func openPRTab(t task) error {
	workspace := t.head.text("workspace")
	if workspace == "" {
		return nil
	}
	space, err := openSpace(workspace)
	if err != nil || space == nil {
		return err
	}
	for _, tab := range space.Tabs {
		if tab.Name == "PR" {
			return nil
		}
	}
	return openTab(workspace, expand(t.head.text("worktree")), "PR", "px-pr", t.id)
}

// closeSpace closes a task's Herdr space, if it is still open, ending
// whatever runs in it. Only that one space goes: the repo's and those made by
// hand stay. Callers kill the task's terminals first, so no live task
// terminal holds the space while it goes.
func closeSpace(id, workspace string) {
	if workspace == "" {
		return
	}
	space, err := openSpace(workspace)
	if err == nil && space != nil {
		_, err = herdrApp("space.close", map[string]any{"id": workspace, "confirmed": true})
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "shp: %v; %s's space %s may still be open\n", err, id, workspace)
	}
}

// closeDoneSpaces closes the spaces done tasks left open and returns their
// tasks' ids: herdr-app can answer a close with ok and keep the space, and a
// task imported without a space id never had one closed. A space is a task's
// by its recorded id or, with none recorded, by its folder being the task's
// worktree; only then can one made by hand at that worktree go too. The
// repo's space stays, a worktree never being the checkout, and so does any
// space with a live terminal, except a done task's own bare shells: those
// are killed and the (now empty) space closed on a later tick.
func closeDoneSpaces(tasks []task) []string {
	var done []task
	for _, t := range tasks {
		if t.head.text("status") == "done" {
			done = append(done, t)
		}
	}
	if len(done) == 0 {
		return nil
	}
	listed, err := herdrSpaces()
	if err != nil {
		fmt.Fprintf(os.Stderr, "shp: %v; done tasks' spaces may still be open\n", err)
		return nil
	}
	var closed []string
	for _, s := range listed {
		if s.Machine != "" {
			continue
		}
		for _, t := range done {
			if !ownsSpace(t, s) {
				continue
			}
			if hasTerminal(s) {
				// A space.close that kept the space leaves only the
				// task's own terminals: kill those, then close again.
				// Anything unverified, or a shell with a job running
				// (an accept in progress), keeps the space open.
				alive, err := liveTerminals("herdr.task=" + t.id)
				if err != nil || !allTaskTerminals(s, alive) {
					continue
				}
				shown := spaceTerminals(s)
				if busyShell(shown) {
					continue
				}
				kill(shown) // only the verified space's terminals, never others
				continue    // close on a fresh listing, once they are gone
			}
			if _, err := herdrApp("space.close", map[string]any{"id": s.ID, "confirmed": true}); err != nil {
				fmt.Fprintf(os.Stderr, "shp: %v; %s's space %s may still be open\n", err, t.id, s.ID)
			} else {
				closed = append(closed, t.id) // as herdr-app answered: a space it kept shows again next tick
			}
			break
		}
	}
	return closed
}

// busyShell reports whether any terminal is not positively known to be a
// bare shell: a missing or unknown foreground defers cleanup, so a shell
// running a job (or a terminal being inspected mid-accept) is never killed.
func busyShell(addresses []string) bool {
	for _, address := range addresses {
		reply, err := hcJSON("get", address)
		if err != nil || !bareShell(reply) {
			return true
		}
		// A matching PID alone is not a shell: `exec nvim` keeps the PID.
		// Require a recognized shell name, deferring on anything else.
		if front, _ := reply["foreground"].(map[string]any); !slices.Contains([]string{"bash", "sh", "zsh", "fish"}, fmt.Sprint(front["name"])) {
			return true
		}
	}
	return false
}

// spaceTerminals are the addresses of the terminals shown in a space.
func spaceTerminals(s herdrSpace) []string {
	var shown []string
	for _, tab := range s.Tabs {
		for _, terminal := range tab.Terminals {
			shown = append(shown, terminal.Terminal)
		}
	}
	return shown
}

// allTaskTerminals reports whether every terminal shown in the space is
// one of the task's live terminals.
func allTaskTerminals(s herdrSpace, alive []string) bool {
	shown := spaceTerminals(s)
	return len(shown) > 0 && slices.IndexFunc(shown, func(address string) bool {
		return !slices.Contains(alive, address)
	}) < 0
}

// hasTerminal reports whether a space still shows a terminal in any tab.
func hasTerminal(s herdrSpace) bool {
	for _, tab := range s.Tabs {
		if len(tab.Terminals) > 0 {
			return true
		}
	}
	return false
}

// ownsSpace reports whether a space is a task's own: the one recorded for
// it or, when none is, the one at its worktree.
func ownsSpace(t task, s herdrSpace) bool {
	if workspace := t.head.text("workspace"); workspace != "" {
		return s.ID == workspace
	}
	worktree := t.head.text("worktree")
	if worktree == "" || s.Folder == "" {
		return false
	}
	folder, err := resolveDir(s.Folder)
	if err != nil {
		return false
	}
	own, err := resolveDir(worktree)
	return err == nil && folder == own
}
