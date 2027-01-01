package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// space is one git repo with the prefix its task ids start with.
type space struct {
	name string
	head header
}

var (
	spaceName  = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
	prefixForm = regexp.MustCompile(`^[A-Z]{2,5}\d*$`)
	wordChars  = regexp.MustCompile(`[A-Za-z0-9]+`)
	notLetters = regexp.MustCompile(`[^A-Za-z]`)
)

func spacePath(name string) string {
	return filepath.Join(store(), "spaces", name+".md")
}

// spaces reads every space file, by name.
func spaces() ([]space, error) {
	dir := filepath.Join(store(), "spaces")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, wrap(dir, err)
	}
	var found []space
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		head, _, err := parseFile(path)
		if err != nil {
			return nil, err
		}
		found = append(found, space{name: strings.TrimSuffix(entry.Name(), ".md"), head: head})
	}
	return found, nil
}

// readSpaceFile reads a space's header and body without checking its fields.
func readSpaceFile(name string) (string, header, string, error) {
	if !spaceName.MatchString(name) {
		return "", header{}, "", refuse("invalid space name %q", name)
	}
	path := spacePath(name)
	if !isFile(path) {
		return "", header{}, "", refuse("there is no space %s", name)
	}
	head, body, err := parseFile(path)
	if err != nil {
		return "", header{}, "", err
	}
	return path, head, body, nil
}

// loadSpace reads one space and checks it names its repo and prefix. A folder
// space has no base; commands that need git call needRepo.
func loadSpace(name string) (string, header, string, error) {
	path, head, body, err := readSpaceFile(name)
	if err != nil {
		return "", header{}, "", err
	}
	if err := checkSpace(path, head); err != nil {
		return "", header{}, "", err
	}
	return path, head, body, nil
}

// checkSpace checks a space header's fields and that it names a folder and prefix.
func checkSpace(path string, head header) error {
	if err := checkFields(path, head, spaceRules); err != nil {
		return err
	}
	for _, key := range []string{"folder", "prefix"} {
		if head.text(key) == "" {
			return refuse("%s has no %s", tilde(path), key)
		}
	}
	return nil
}

// needRepo refuses a space that is not a git repo: it has no base branch.
func needRepo(name string, head header) error {
	if head.text("base") == "" {
		return refuse("space %s is a folder, not a git repo: it has no base", name)
	}
	return nil
}

// oneSpace is the space to use when the command did not name one.
func oneSpace() (string, error) {
	found, err := spaces()
	if err != nil {
		return "", err
	}
	if len(found) == 1 {
		return found[0].name, nil
	}
	if len(found) == 0 {
		return "", refuse("there are no spaces yet; shp space add makes one")
	}
	names := make([]string, len(found))
	for i, s := range found {
		names[i] = s.name
	}
	return "", refuse("there are %d spaces; pass --space (%s)", len(names), strings.Join(names, ", "))
}

// initials makes a space's prefix from its name: one letter per word, or four.
func initials(name string) string {
	words := wordChars.FindAllString(name, -1)
	stem := ""
	switch {
	case len(words) > 1:
		for _, word := range words {
			stem += word[:1]
		}
	case len(words) == 1:
		stem = words[0][:min(4, len(words[0]))]
	}
	stem = strings.ToUpper(notLetters.ReplaceAllString(stem, ""))
	for len(stem) < 2 {
		stem += "X"
	}
	return stem[:min(5, len(stem))]
}

// freshPrefix keeps a prefix unique by adding a digit.
func freshPrefix(base string, used map[string]bool) string {
	prefix := base
	for number := 2; used[prefix]; number++ {
		prefix = base + strconv.Itoa(number)
	}
	return prefix
}

func spaceAdd(raw []string) error {
	a, err := parseArgs(raw, []string{"folder", "base", "merge", "checks", "prefix", "brief"}, nil)
	if err != nil {
		return err
	}
	if len(a.words) != 1 {
		return usage("space add takes one name")
	}
	name := a.words[0]
	if !spaceName.MatchString(name) {
		return refuse("a space name is lowercase letters, digits, - and _")
	}
	folderFlag, ok := a.value("folder")
	if !ok {
		return usage("space add needs --folder")
	}
	folder, err := resolveDir(folderFlag)
	if err != nil {
		return err
	}
	top, _, err := run("git", "-C", folder, "rev-parse", "--show-toplevel")
	if err != nil {
		return refuse("%s is not a git repo", tilde(folder))
	}
	if top := strings.TrimSpace(top); top != folder {
		return refuse("%s is not the repo root; use %s", tilde(folder), tilde(top))
	}
	base := "main"
	if given, ok := a.value("base"); ok {
		base = given
	}
	if _, err := git("-C", folder, "rev-parse", "--verify", base+"^{commit}"); err != nil {
		return err
	}
	merge := "local"
	if given, ok := a.value("merge"); ok {
		merge = given
	}
	if merge != "local" && merge != "pr" {
		return usage("--merge is local or pr")
	}
	checks, err := checksFlag(a)
	if err != nil {
		return err
	}
	brief, err := readBrief(a.optional("brief"))
	if err != nil {
		return err
	}

	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	if err := ensureStore(); err != nil {
		return err
	}
	if exists(spacePath(name)) {
		return refuse("space %s already exists", name)
	}
	found, err := spaces()
	if err != nil {
		return err
	}
	for _, s := range found {
		if raw := s.head.text("folder"); raw != "" {
			if other, err := resolveDir(raw); err == nil && other == folder {
				return refuse("%s already has space %s", tilde(folder), s.name)
			}
		}
	}
	used := map[string]bool{}
	for _, s := range found {
		if prefix := s.head.text("prefix"); prefix != "" {
			used[prefix] = true
		}
	}
	prefix := ""
	if given, ok := a.value("prefix"); ok {
		prefix = strings.ToUpper(given)
		if used[prefix] {
			taken := make([]string, 0, len(used))
			for p := range used {
				taken = append(taken, p)
			}
			sort.Strings(taken)
			return refuse("prefix %s is used by another space: %s", prefix, strings.Join(taken, ", "))
		}
	} else {
		prefix = freshPrefix(initials(name), used)
	}
	if !prefixForm.MatchString(prefix) {
		return refuse("--prefix is 2 to 5 letters")
	}
	head := header{fields: []field{
		{"folder", tilde(folder)},
		{"prefix", prefix},
		{"base", base},
		{"merge", merge},
		{"checks", checks},
		{"next", json.Number("1")},
	}}
	if id, err := repoSpace(name, folder); err != nil {
		fmt.Fprintf(os.Stderr, "shp: %v; space %s has no Herdr space yet\n", err, name)
	} else {
		head.set("herdr_space", id)
	}
	if err := writeText(spacePath(name), render(head, brief)); err != nil {
		return err
	}
	fmt.Printf("space %s: %s, %s on %s\n", name, prefix, tilde(folder), base)
	return nil
}

// spaceConfigure sets or clears a space's coordinator, worker or reviewer
// argv. It changes only that space's file, under the store's lock, and keeps
// the body and every other field as they are. Values are stored as JSON argv
// lists and never evaluated.
func spaceConfigure(raw []string) error {
	a, err := parseArgs(raw,
		[]string{"coordinator", "worker", "reviewer", "expect-folder"},
		[]string{"clear-coordinator", "clear-worker", "clear-reviewer"})
	if err != nil {
		return err
	}
	if len(a.words) != 1 {
		return usage("space configure takes one space name")
	}
	name := a.words[0]
	if !spaceName.MatchString(name) {
		return refuse("a space name is lowercase letters, digits, - and _")
	}
	roles := []string{"coordinator", "worker", "reviewer"}
	set := map[string][]any{} // nil means clear
	for _, role := range roles {
		value, given := a.value(role)
		cleared := a.bools["clear-"+role]
		if given && cleared {
			return usage("pass --%s or --clear-%s, not both", role, role)
		}
		if !given && !cleared {
			continue
		}
		if cleared {
			set[role] = nil
			continue
		}
		words, err := argvFlag(value)
		if err != nil {
			return err
		}
		set[role] = words
	}
	update := len(set) > 0
	if update {
		unlock, err := lock()
		if err != nil {
			return err
		}
		defer unlock()
	}
	path, head, body, err := readSpaceFile(name)
	if err != nil {
		return err
	}
	for _, role := range roles {
		words, given := set[role]
		if !given {
			continue
		}
		if words == nil {
			removeField(&head, role)
			continue
		}
		head.set(role, words)
	}
	if err := checkSpace(path, head); err != nil {
		return err
	}
	if expected, ok := a.value("expect-folder"); ok {
		if err := expectFolder(name, head, expected); err != nil {
			return err
		}
	}
	cfg, err := config()
	if err != nil {
		return err
	}
	choices, err := spaceRoleChoices(head, cfg)
	if err != nil {
		return err
	}
	if update {
		if err := writeText(path, render(head, body)); err != nil {
			return err
		}
	}
	for _, c := range choices {
		fmt.Printf("%s %s: %s (%s)\n", name, c.key, shellLine(c.argv), c.source)
	}
	return nil
}

// expectFolder refuses a configure aimed at a space that lives elsewhere.
// It compares the folders the filesystem resolves, so a symlink followed by
// .. cannot make a wrong folder look like the space's own.
func expectFolder(name string, head header, flag string) error {
	if strings.TrimSpace(flag) == "" {
		return refuse("--expect-folder needs a folder")
	}
	want, err := os.Stat(expand(flag))
	if err != nil {
		return refuse("--expect-folder %s: %v", flag, err)
	}
	if !want.IsDir() {
		return refuse("--expect-folder %s is not a folder", flag)
	}
	folder := expand(head.text("folder"))
	got, err := os.Stat(folder)
	if err != nil {
		return refuse("space %s's folder %s: %v", name, tilde(folder), err)
	}
	if !os.SameFile(want, got) {
		return refuse("space %s is %s, not %s; refusing to configure the wrong space", name, tilde(folder), flag)
	}
	return nil
}

// validStoredArgv checks a stored argv list: the first word must be a
// non-empty program, later words may be empty positional arguments, and none
// may contain a line break or NUL.
func validStoredArgv(value any) bool {
	words, ok := value.([]any)
	if !ok || len(words) == 0 {
		return false
	}
	for i, item := range words {
		word, ok := item.(string)
		if !ok || strings.ContainsAny(word, "\n\r\x00") || (i == 0 && word == "") {
			return false
		}
	}
	return true
}

// validArgvList is the strict check for a new argv flag value.
func validArgvList(value any) bool {
	words, ok := value.([]any)
	if !ok || len(words) == 0 {
		return false
	}
	for _, item := range words {
		word, ok := item.(string)
		if !ok || word == "" || strings.ContainsAny(word, "\n\r\x00") {
			return false
		}
	}
	return true
}

// isArgvOrNil keeps missing stored overrides compatible while refusing bad ones.
func isArgvOrNil(value any) bool { return value == nil || validStoredArgv(value) }

// argvFlag reads an argv JSON list, kept as the header stores it.
func argvFlag(text string) ([]any, error) {
	var parsed any
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		return nil, refuse("argv is JSON like [\"claude\", \"--model\", \"opus\"]")
	}
	if !validArgvList(parsed) {
		return nil, refuse("argv is a non-empty JSON list of strings without empty words, line breaks or NUL")
	}
	return parsed.([]any), nil
}

// removeField drops a header key, keeping the order of the rest.
func removeField(h *header, key string) {
	h.fields = slices.DeleteFunc(h.fields, func(f field) bool { return f.key == key })
}

// roleChoice is the argv a launch would use for one of a space's roles, and
// where it comes from: the space, the global role file or the config.
type roleChoice struct {
	key, source string
	argv        []string
}

// spaceRoleChoices resolves each role as a launch would and checks its argv.
func spaceRoleChoices(head, cfg header) ([]roleChoice, error) {
	var choices []roleChoice
	for _, setting := range []struct{ key, role string }{{"coordinator", "assistant"}, {"worker", "worker"}, {"reviewer", "reviewer"}} {
		r, err := loadRole(setting.role, false)
		if err != nil {
			return nil, err
		}
		argv := roleAgent(setting.role, r, nil, head, cfg)
		if err := checkArgv(setting.role, argv); err != nil {
			return nil, err
		}
		source := "config"
		switch {
		case len(head.words(setting.key)) > 0:
			source = "space"
		case len(r.agent) > 0:
			source = "roles/" + setting.role + ".md"
		}
		choices = append(choices, roleChoice{key: setting.key, source: source, argv: argv})
	}
	return choices, nil
}

// resolveDir makes a path absolute and follows symlinks as far as it can.
func resolveDir(path string) (string, error) {
	abs, err := filepath.Abs(expand(path))
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real, nil
	}
	return abs, nil
}

func checksFlag(a *args) ([]any, error) {
	text, ok := a.value("checks")
	if !ok {
		return []any{}, nil
	}
	var parsed any
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		return nil, refuse("--checks is JSON like [[\"make\", \"check\"]]")
	}
	checks, ok := parsed.([]any)
	if !ok || !isArgvList(checks) {
		return nil, refuse("--checks is JSON like [[\"make\", \"check\"]]")
	}
	return checks, nil
}
