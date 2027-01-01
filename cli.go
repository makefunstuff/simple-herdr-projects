package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

// refusal is a command that won't do what was asked, with the reason.
type refusal string

func (r refusal) Error() string { return string(r) }

func refuse(format string, args ...any) error {
	return refusal(fmt.Sprintf(format, args...))
}

// usageError is a command line shp cannot read; it exits 2 after the command's usage line.
type usageError string

func (u usageError) Error() string { return string(u) }

func usage(format string, args ...any) error {
	return usageError(fmt.Sprintf(format, args...))
}

// exitCode is a command's exit code when it has already printed what it had to say.
type exitCode int

func (e exitCode) Error() string { return "" }

// args is a command line after parsing: positional words, option values and flags.
type args struct {
	words  []string
	values map[string][]string
	bools  map[string]bool
}

func (a *args) value(name string) (string, bool) {
	values := a.values[name]
	if len(values) == 0 {
		return "", false
	}
	return values[len(values)-1], true
}

func (a *args) optional(name string) string {
	value, _ := a.value(name)
	return value
}

// parseArgs reads --name VALUE, --name=VALUE and --flag, plus positional words.
func parseArgs(raw, valueFlags, boolFlags []string) (*args, error) {
	knownValue := map[string]bool{}
	for _, name := range valueFlags {
		knownValue[name] = true
	}
	knownBool := map[string]bool{}
	for _, name := range boolFlags {
		knownBool[name] = true
	}
	a := &args{values: map[string][]string{}, bools: map[string]bool{}}
	for i := 0; i < len(raw); i++ {
		word := raw[i]
		switch {
		case word == "--":
			a.words = append(a.words, raw[i+1:]...)
			return a, nil
		case strings.HasPrefix(word, "--"):
			name, value, hasValue := strings.Cut(word[2:], "=")
			if knownBool[name] {
				if hasValue {
					return nil, usage("--%s takes no value", name)
				}
				a.bools[name] = true
				continue
			}
			if !knownValue[name] {
				return nil, usage("unknown option --%s", name)
			}
			if !hasValue {
				i++
				if i == len(raw) {
					return nil, usage("--%s needs a value", name)
				}
				value = raw[i]
			}
			a.values[name] = append(a.values[name], value)
		case strings.HasPrefix(word, "-") && word != "-":
			return nil, usage("unknown option %s", word)
		default:
			a.words = append(a.words, word)
		}
	}
	return a, nil
}

// printJSON prints a value as indented JSON.
func printJSON(value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(data))
	return nil
}

// run runs a program and keeps its output.
func run(name string, args ...string) (stdout, stderr string, err error) {
	return runIn("", name, args...)
}

// runIn runs a program in a folder and keeps its output.
func runIn(dir, name string, args ...string) (stdout, stderr string, err error) {
	var out, errOut bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

func git(args ...string) (string, error) {
	out, errOut, err := run("git", args...)
	if err != nil {
		reason := lastLine(errOut)
		if reason == "" {
			reason = "failed"
		}
		verb := args[0]
		if verb == "-C" && len(args) > 2 {
			verb = args[2]
		}
		return "", refuse("git %s: %s", verb, reason)
	}
	return out, nil
}

func hc(args ...string) (string, error) {
	out, errOut, err := run("hc", args...)
	if err != nil {
		return "", refuse("hc %s: %s", args[0], reason(errOut, out))
	}
	return out, nil
}

func hcJSON(args ...string) (map[string]any, error) {
	out, err := hc(args...)
	if err != nil {
		return nil, err
	}
	var reply map[string]any
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		return nil, refuse("hc %s printed no JSON", args[0])
	}
	return reply, nil
}

// herdrError reports a herdr-app failure; structured means it answered with
// an error object, so no work was started.
type herdrError struct {
	message    string
	structured bool
}

func (e herdrError) Error() string { return e.message }

// herdrApp asks herdr-app to do something and returns its reply.
func herdrApp(command string, payload any) (map[string]any, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	out, errOut, err := run("herdr-app", "do", command, string(data))
	reply := map[string]any{}
	_ = json.Unmarshal([]byte(out), &reply)
	reported := reply["error"]
	if reported == "" {
		reported = nil // an empty error is no error
	}
	if err == nil && reported == nil {
		return reply, nil
	}
	message := reason(errOut, out)
	if reported != nil {
		message = fmt.Sprint(reported)
	}
	definite := reported != nil
	if err != nil && reported == nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			definite = true // the launcher never ran
		}
	}
	return reply, herdrError{message: fmt.Sprintf("herdr-app %s: %s", command, message), structured: definite}
}

// reason is the last useful line of a failed command's output.
func reason(stderr, stdout string) string {
	if line := lastLine(stderr); line != "" {
		return line
	}
	if line := lastLine(stdout); line != "" {
		return line
	}
	return "failed"
}

func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return line
		}
	}
	return ""
}

func configCmd(raw []string) error {
	if len(raw) > 0 {
		return usage("config takes no arguments")
	}
	path := filepath.Join(store(), "config.md")
	if !isFile(path) {
		fmt.Print(render(defaultConfig, ""))
		return nil
	}
	text, err := readText(path)
	if err != nil {
		return err
	}
	fmt.Print(text)
	return nil
}

func spaceCmd(raw []string) error {
	if len(raw) == 0 {
		return usage("space needs a command: add, start or configure")
	}
	switch raw[0] {
	case "add":
		return spaceAdd(raw[1:])
	case "start":
		return spaceStartCmd(raw[1:])
	case "configure":
		return spaceConfigure(raw[1:])
	}
	return usage("unknown space command %s", raw[0])
}

// wantsHelp reports whether -h or --help was asked for; after -- they are values.
func wantsHelp(argv []string) bool {
	for _, arg := range argv {
		if arg == "--" {
			return false
		}
		if arg == "-h" || arg == "--help" {
			return true
		}
	}
	return false
}

func helpText(argv []string) string {
	command := ""
	if len(argv) > 0 {
		command = argv[0]
	}
	if command == "space" && len(argv) > 1 && argv[1] == "add" {
		return spaceAddHelp
	}
	if command == "space" && len(argv) > 1 && argv[1] == "start" {
		return spaceStartHelp
	}
	if command == "space" && len(argv) > 1 && argv[1] == "configure" {
		return spaceConfigureHelp
	}
	switch command {
	case "config":
		return configHelp
	case "space":
		return spaceHelp
	case "add":
		return addHelp
	case "list":
		return listHelp
	case "show":
		return showHelp
	case "start":
		return startHelp
	case "tick":
		return tickHelp
	case "status":
		return statusHelp
	case "ask":
		return askHelp
	case "say":
		return sayHelp
	case "review":
		return reviewHelp
	case "reviewed":
		return reviewedHelp
	case "ready":
		return readyHelp
	case "accept":
		return acceptHelp
	case "reopen":
		return reopenHelp
	case "done":
		return doneHelp
	case "import":
		return importHelp
	case "resume":
		return resumeHelp
	case "handoff":
		return handoffHelp
	case "retire":
		return retireHelp
	}
	return mainHelp
}

const mainHelp = `usage: shp [-h] {config,space,add,list,show,start,tick,status,ask,say,review,reviewed,ready,accept,reopen,done,import,resume,handoff,retire} ...

Spaces and tasks for coding agents on Herdr.

positional arguments:
  {config,space,add,list,show,start,tick,status,ask,say,review,reviewed,ready,accept,reopen,done,import,resume,handoff,retire}
    config              print the config file
    space               spaces are git repos
    add                 add a task
    list                one line per task
    show                print a task
    start               make the worktree and start the worker
    tick                start queued tasks, follow merges, close done tasks' spaces
    status              a worker reports its progress
    ask                 a worker asks the person
    say                 send a person's answer to the worker
    review              have a reviewer review the committed work
    reviewed            record a review round from a report file
    ready               the reviewed work is ready to accept
    accept              check and merge a ready task
    reopen              send a ready or done task back to work
    done                drop a task, keeping its branch and worktree
    import              copy Shepherdr 3.1's spaces, tasks and roles
    resume              bring back the Claude sessions a reboot ended
    handoff             hand a separate-workflow step's output to the next agent
    retire              a new step's agent ends the step before it

options:
  -h, --help            show this help message and exit
`

const configHelp = `usage: shp config [-h]

options:
  -h, --help  show this help message and exit
`

const spaceHelp = `usage: shp space [-h] {add,start,configure} ...

positional arguments:
  {add,start,configure}
    add       add a space
    start     start each space's Assistant, or one space's
    configure set a space's coordinator, worker or reviewer argv

options:
  -h, --help  show this help message and exit
`

const spaceConfigureHelp = `usage: shp space configure [-h] [--coordinator ARGV] [--worker ARGV]
                         [--reviewer ARGV] [--clear-coordinator] [--clear-worker]
                         [--clear-reviewer] [--expect-folder FOLDER] name

positional arguments:
  name

options:
  -h, --help            show this help message and exit
  --coordinator ARGV    JSON argv list, e.g. ["claude", "--model", "opus"]
  --worker ARGV         JSON argv list for this space's workers
  --reviewer ARGV       JSON argv list for this space's reviewer
  --clear-coordinator   drop this space's coordinator argv
  --clear-worker        drop this space's worker argv
  --clear-reviewer      drop this space's reviewer argv
  --expect-folder FOLDER
                        refuse when the space is in another folder

A set value wins over the role file and the global config for that role;
clearing falls back to the role file's agent, then the config. Only this space's file changes, under the store's lock. With no role
flags it only prints the effective choices.
`

const spaceStartHelp = `usage: shp space start [-h] [name]

positional arguments:
  name        one space; every space when left out

options:
  -h, --help  show this help message and exit
`

const spaceAddHelp = `usage: shp space add [-h] --folder FOLDER [--base BASE] [--merge {local,pr}]
                     [--checks CHECKS] [--prefix PREFIX] [--brief BRIEF]
                     name

positional arguments:
  name

options:
  -h, --help          show this help message and exit
  --folder FOLDER
  --base BASE
  --merge {local,pr}
  --checks CHECKS     JSON argv lists, e.g. [["make", "check"]]
  --prefix PREFIX     2-5 letters; derived from the name when left out
  --brief BRIEF       its brief file, - for stdin
`

const addHelp = `usage: shp add [-h] [--space SPACE] [--brief BRIEF] [--status {todo,queued}]
               [--parent PARENT] [--after AFTER] [--agent AGENT] [--role ROLE]
               [--workflow WORKFLOW]
               title

positional arguments:
  title

options:
  -h, --help            show this help message and exit
  --space SPACE
  --brief BRIEF         its brief file, - for stdin
  --status {todo,queued}
  --parent PARENT
  --after AFTER
  --agent AGENT         the worker's argv JSON, e.g. ["claude"]; [] is the
                        same as omitted. It never selects the reviewer and is
                        not allowed with a separate workflow. Omitted: the
                        built-in worker runs the space's worker, then
                        roles/worker.md, then the config's; a named role runs
                        its own agent, then the space's worker, then the
                        config's
  --role ROLE           a role from ~/.herdr/simple/roles/<ROLE>.md, or
                        the built-in worker
  --workflow WORKFLOW   a workflow from ~/.herdr/simple/workflows/<WORKFLOW>.md
                        (steps + mode: single or separate); not with --role
`

const listHelp = `usage: shp list [-h] [--json] [--space SPACE]

options:
  -h, --help     show this help message and exit
  --json         the header's keys
  --space SPACE
`

const showHelp = `usage: shp show [-h] [--json] id

positional arguments:
  id

options:
  -h, --help  show this help message and exit
  --json      the header's keys
`

const startHelp = `usage: shp start [-h] id

positional arguments:
  id

options:
  -h, --help  show this help message and exit
`

const tickHelp = `usage: shp tick [-h]

options:
  -h, --help  show this help message and exit
`

const statusHelp = `usage: shp status [-h] [--progress PROGRESS] [--step STEP] [--left LEFT]
                  [--stage STAGE] [--launch LAUNCH] id

positional arguments:
  id

options:
  -h, --help           show this help message and exit
  --progress PROGRESS
  --step STEP
  --left LEFT
  --stage STAGE        the step a single-worker workflow is on (needs --launch)
  --launch LAUNCH      the launch id from the agent's prompt; a report from
                       another launch is refused as stale, and so is one
                       while the task is paused
`

const askHelp = `usage: shp ask [-h] [--launch LAUNCH] id text

positional arguments:
  id
  text

options:
  -h, --help       show this help message and exit
  --launch LAUNCH  the launch id from the agent's prompt; a question from
                   another launch is refused as stale. Required for a
                   separate workflow's stages, e.g.
                   shp ask WORK-1 --launch 1a2b3c "Which port?"
`

const sayHelp = `usage: shp say [-h] [--ask ASK] id text

positional arguments:
  id
  text

options:
  -h, --help  show this help message and exit
  --ask ASK   the ask to close; needed when several are open
`

const reviewHelp = `usage: shp review [-h] [--again] id

positional arguments:
  id

options:
  -h, --help  show this help message and exit
  --again     a person's go for a round past the rounds limit
`

const reviewedHelp = `usage: shp reviewed [-h] --report REPORT id

positional arguments:
  id

options:
  -h, --help       show this help message and exit
  --report REPORT  a report file with blocker, major and minor counts
`

const readyHelp = `usage: shp ready [-h] [--summary SUMMARY] [--proof PROOF] id

positional arguments:
  id

options:
  -h, --help         show this help message and exit
  --summary SUMMARY  what the person can now do, in plain words
  --proof PROOF      the Herdr artifact id of its proof
`

const acceptHelp = `usage: shp accept [-h] [--yes] id

positional arguments:
  id

options:
  -h, --help  show this help message and exit
  --yes       accept without asking first
`

const reopenHelp = `usage: shp reopen [-h] id

positional arguments:
  id

options:
  -h, --help  show this help message and exit
`

const doneHelp = `usage: shp done [-h] id

positional arguments:
  id

options:
  -h, --help  show this help message and exit
`

const importHelp = `usage: shp import [-h] [--dry-run]

Reads Shepherdr 3.1's ~/.herdr/tasks and ~/.herdr/shepherdr.json, never
writing to them, and copies every project, task and role into shp. Live old
workers are labelled so shp finds them.

options:
  -h, --help  show this help message and exit
  --dry-run   print the report; write nothing
`

const handoffHelp = `usage: shp handoff [-h] [--again] --stage STAGE --launch LAUNCH --file FILE id

Hands a separate-workflow step's output to the next agent: shp keeps the
file beside the task and launches the next step, or the usual review when
no step is left. Only the current stage may hand off, once.

positional arguments:
  id

options:
  -h, --help  show this help message and exit
  --stage STAGE the current stage, as shp show reports it
  --launch LAUNCH the launch id from the step's prompt
  --again    a person's authorization for the final review past the limit
  --file FILE the step's output
`

const retireHelp = `usage: shp retire [-h] id stage launch

Ends the previous step's agent. A new step's agent runs it first, with the
values in its prompt, and starts work only if it succeeds.

positional arguments:
  id
  stage       the previous step
  launch      the current launch id

options:
  -h, --help  show this help message and exit
`

const resumeHelp = `usage: shp resume [-h]

Brings back each Assistant's Claude session, and that of each working, needs
or ready task's worker, in a kept tab that is a bare shell again, as after a
reboot or a lost login. A tab with anything running in it is left alone, so it
is safe to run any time. Prints one line per tab.

options:
  -h, --help  show this help message and exit
`
