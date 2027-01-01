package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// levels are a finding's levels, most severe first.
var levels = []string{"blocker", "major", "minor"}

// reviewPrompt is the first message a reviewer gets.
func reviewPrompt(t task, spaceHead header, head, report, reviewer string, finalHandoff bool) string {
	checks := "No checks configured.\n"
	if list := spaceHead.list("checks"); len(list) > 0 {
		checks = "Checks, one shell command line each, run as written:\n"
		for _, argv := range list {
			words, _ := asStrings(argv)
			checks += shellLine(words) + "\n"
		}
	}
	var handoff string
	if finalHandoff {
		handoff = "Read the implementer's handoff alongside the task: " + tilde(filepath.Join(filepath.Dir(t.path), t.id+".handoff-"+t.head.text("stage")+".md")) + "\n"
	}
	return fmt.Sprintf(
		"You review task %s, %q. Read only: never edit files except the requested report and its temporary file; never commit or push.\n"+
			"%s\n"+
			"The task file is %s. Review commit %s in %s: git diff %s\n%s%s"+
			"Write the whole report to %[10]s.tmp, then rename it to %[10]s in one step (mv): shp takes the report the moment that name appears. First a header of counts,\n"+
			"---\nblocker: <n>\nmajor: <n>\nminor: <n>\n---\n"+
			"then each finding with its level, file, line and what to do. The counts must match the listed findings. Then stop.",
		t.id, t.head.text("title"), fillRole(reviewer, t), tilde(t.path), head, expand(t.head.text("worktree")),
		shellLine([]string{spaceHead.text("base") + "...HEAD"}), checks, handoff, report)
}

func reviewCmd(raw []string) error {
	a, err := parseArgs(raw, nil, []string{"again"})
	if err != nil {
		return err
	}
	if len(a.words) != 1 {
		return usage("review takes one task id")
	}
	id := a.words[0]
	if _, err := loadTask(id); err != nil {
		return err
	}
	reviewing, err := reviewLock(id)
	if err != nil {
		return err
	}
	defer reviewing()
	unlock, err := taskOperation(id)
	if err != nil {
		return err
	}
	defer unlock()
	return runReview(id, a.bools["again"], false, roleDef{}, header{})
}

// runReview is called with the task operation lock held. A final handoff
// records the round and workflow completion together.
func runReview(id string, again, finalHandoff bool, reviewer roleDef, cfg header) error {
	t, err := loadTask(id)
	if err != nil {
		return err
	}
	if err := reviewable(t); err != nil {
		return err
	}
	if finalHandoff {
		if err := notWaiting(t); err != nil {
			return err
		}
	} else if err := workflowGate(t); err != nil {
		return err
	}
	if len(cfg.fields) == 0 {
		cfg, err = config()
		if err != nil {
			return err
		}
	}
	_, spaceHead, _, err := loadSpace(t.space)
	if err != nil {
		return err
	}
	if err := needRepo(t.space, spaceHead); err != nil {
		return err
	}
	if reviewer.name == "" {
		reviewer, err = reviewRole(t)
		if err != nil {
			return err
		}
	}
	reviewerArgv := roleAgent("reviewer", reviewer, nil, spaceHead, cfg)
	if err := checkArgv("reviewer", reviewerArgv); err != nil {
		return err
	}
	done, _ := t.head.number("review")
	limit, _ := cfg.number("rounds")
	if done >= limit && !again {
		return refuse("%s has had %d review rounds, the limit; ask the person: only they pass --again", id, done)
	}
	round := done + 1
	if t.head.text("workflow") != "" || t.head.text("role") != "" {
		if err := verifyWorktree(spaceHead, t); err != nil {
			return err
		}
	}
	worktree := expand(t.head.text("worktree"))
	if err := clean(worktree, true); err != nil {
		return err
	}
	head, err := gitHead(worktree)
	if err != nil {
		return err
	}
	// Each attempt gets its own directory: a reviewer left alive by a
	// refused attempt may still write its report, and it must never land
	// in the retry's file.
	dir, err := os.MkdirTemp("", fmt.Sprintf("shp-review-%s-%d-", id, round))
	if err != nil {
		return err
	}
	report := filepath.Join(dir, fmt.Sprintf("shp-review-%s-%d.md", id, round))
	var terminal string
	recorded, launched := false, false
	defer func() { // a live reviewer may still be writing into a failed attempt
		if recorded || !launched {
			os.RemoveAll(dir)
			return
		}
		fmt.Fprintf(os.Stderr, "shp: kept %s for reviewer %s; it may still be writing\n", dir, terminal)
	}()

	// The last round's reviewer stays with its report until this one is in.
	previous, err := liveTerminals("herdr.task="+id, "herdr.role=reviewer")
	if err != nil {
		return err
	}
	prompt := reviewPrompt(t, spaceHead, head, report, reviewerInstructions(t, reviewer.body), finalHandoff)
	payload := map[string]any{"name": "Review", "folder": worktree, "argv": reviewerArgv, "task": prompt, "focus": false}
	workspace := t.head.text("workspace")
	if workspace == "" {
		if repo, err := repoSpace(t.space, expand(spaceHead.text("folder"))); err != nil {
			return err
		} else {
			payload["space"] = repo
		}
	} else if open, err := openSpace(workspace); err != nil {
		return err
	} else if open != nil {
		payload["space"] = workspace
	} else if repo, err := repoSpace(t.space, expand(spaceHead.text("folder"))); err != nil {
		return err
	} else {
		payload["space"] = repo // closed by hand: the local repo space, never the selected one
	}
	reply, err := herdrApp("tab.new", payload)
	terminal, _ = reply["terminal"].(string)
	launched = terminal != ""
	if err != nil {
		return cleanupTerminal(terminal, err)
	}
	if terminal == "" {
		return refuse("herdr-app made no reviewer terminal for %s", id)
	}
	if _, err := hc("label", terminal, "herdr.task="+id, "herdr.role=reviewer"); err != nil {
		return cleanupTerminal(terminal, err)
	}
	reviewing := agent{argv: reviewerArgv, folder: worktree, promptHash: textHash(prompt)}
	delivered, err := awaitMessage(terminal, id, reviewing, prompt, deliveryAttempts, reply)
	if err != nil {
		var quiet quietExit
		switch {
		case !errors.As(err, &quiet):
			return cleanupTerminal(terminal, err)
		case isFile(report) && reviewerExitedAfterDelivery(terminal, reply):
			// A fast reviewer wrote its report and exited, and nothing said
			// its first message failed.
		case quiet.reply["state"] != "live": // finished: nothing left to stop
			return refuse("the reviewer in %s ended without writing %s; no round recorded", terminal, report)
		case quiet.exited():
			return cleanupTerminal(terminal, refuse("the reviewer in %s ended without writing %s; no round recorded", terminal, report))
		default:
			return cleanupTerminal(terminal, err)
		}
	}
	if self := os.Getenv("HC_TERMINAL_ID"); self != "" {
		previous = slices.DeleteFunc(previous, func(address string) bool { return address == self })
	}
	kill(previous)
	fmt.Printf("%s: round %d is with the reviewer in %s\n", id, round, terminal)
	text, err := awaitReport(terminal, report, reviewing, delivered)
	if err != nil {
		if isFile(report) {
			if _, _, cerr := reportCounts(report, ""); cerr != nil {
				// A report shp cannot use: the person may repair it while its
				// commit is current; a role's or workflow's verdicts come from
				// shp review only.
				if now, herr := gitHead(worktree); herr == nil && now == head && t.head.text("role") == "" && t.head.text("workflow") == "" {
					fmt.Fprintf(os.Stderr, "shp: kept %s, reviewed commit %s; only the person may repair it and record it by hand\n", report, head)
				}
				err = fmt.Errorf("%w (%s)", err, reviewRecovery(t, finalHandoff))
			}
		}
		return err
	}
	now, err := gitHead(worktree)
	if err != nil {
		return err
	}
	if now != head {
		return refuse("%s moved from %.7s to %.7s during round %d; no round recorded, review again", id, head, now, round)
	}
	if err := recordRound(t, round, head, report, text, finalHandoff); err != nil {
		return err
	}
	recorded = true
	return nil
}

// The previous shipped reviewer guide is still a local override in some
// homes; its boilerplate conflicts with the fixed rules above it.
func reviewerInstructions(t task, body string) string {
	oldBan := "You review one task's work before it can merge. Read only: never edit files, commit or push."
	return dropLines(body, func(line string) bool { return line == oldBan })
}

// reviewRole treats a reviewer named in a workflow as an explicit selection.
func reviewRole(t task) (roleDef, error) {
	explicit := false
	if t.head.text("workflow") != "" {
		wf, err := workflowForTask(t)
		if err != nil {
			return roleDef{}, err
		}
		explicit = wf.steps[len(wf.steps)-1] == "reviewer"
	}
	return loadRole("reviewer", explicit)
}

// awaitReport waits for the reviewer's report however long it takes; it gives
// up only when the reviewer has ended without writing one. A file that has
// just appeared may still be being written, so it must parse cleanly before
// it counts. One poll per iteration: the timeout is short once a file
// exists, long while it is absent. It returns exactly the text that passed.
func awaitReport(terminal, report string, reviewer agent, delivered delivery) (string, error) {
	baseline, delivery := delivered.turn, delivered.state
	fresh := false  // some status other than the delivery one has been seen
	partial := 0    // unparsable reads of unchanged content only
	stable := 0     // unchanged, parseable reads while settling
	idleStreak := 0 // repeated settled statuses with no turn advance
	var lastBad, lastText string
	var startupSince time.Time
	for {
		timeout := "60"
		if isFile(report) {
			timeout = "5"
		}
		started := time.Now()
		ended, state, turn, err := reviewerWait(terminal, timeout, reviewer, delivered, fresh)
		if state != "" && state != delivery && (state == "working" || turn > 0) {
			fresh = true
		}
		if err != nil {
			if errors.Is(err, errTerminalGone) && isFile(report) {
				return finalSnapshot(report, terminal) // it vanished after writing
			}
			return "", err
		}
		// A settled status that has not advanced the turn counts toward a
		// bounded startup grace, then the review is refused. Idle gets a full
		// normal wait interval because hc may return an idle wait immediately.
		const startupGrace = 65 * time.Second
		settled := state == "idle" || state == "done" || state == "blocked" || state == "error"
		if settled && !isFile(report) && turn <= baseline {
			if state == "idle" || state == "done" {
				if startupSince.IsZero() {
					startupSince = time.Now()
				}
				if time.Since(startupSince) >= startupGrace {
					return "", refuse("the reviewer in %s stayed %s without writing %s; no round recorded", terminal, state, report)
				}
			} else {
				idleStreak++
				if idleStreak >= 3 {
					return "", refuse("the reviewer in %s stayed %s without writing %s; no round recorded", terminal, state, report)
				}
			}
		} else {
			idleStreak, startupSince = 0, time.Time{}
		}
		if ended {
			if isFile(report) {
				return finalSnapshot(report, terminal)
			}
			return "", refuse("the reviewer in %s ended without writing %s; no round recorded", terminal, report)
		}
		if isFile(report) {
			if counts, validated, err := reportCounts(report, ""); err == nil {
				partial, lastBad = 0, "" // a valid snapshot resets malformed reads
				if state == "working" {
					stable, lastText = 0, "" // still rewriting: no stable draft
				}
				// A header can land before the findings: only trust it once
				// the reviewer has finished, or once the file has sat
				// unchanged through two settle waits.
				if state == "" || state == "idle" || state == "done" || state == "blocked" || state == "error" {
					if validated == lastText {
						stable++
					} else {
						lastText, stable = validated, 0
					}
					if stable >= 4 {
						if counts[0]+counts[1]+counts[2] == 0 || hasFindings(report, validated) {
							return validated, nil
						}
					}
					if stable >= 6 && counts[0]+counts[1]+counts[2] > 0 {
						return "", refuse("the reviewer in %s left %s with counts but no findings; no round recorded", terminal, report)
					}
				}
			} else {
				stable, lastText = 0, "" // a changed or invalid snapshot breaks stability
				if state == "working" {
					partial = 0
				}
				if text, err := readText(report); err == nil && text != lastBad {
					lastBad, partial = text, 0 // the file is advancing
				}
				partial++
				if partial > 3 && state != "working" { // unchanged malformed content
					return "", refuse("%s has no header of blocker, major and minor counts; no round recorded", tilde(report))
				}
			}
			time.Sleep(time.Second)
			continue
		}
		stable, partial, lastText, lastBad = 0, 0, "", ""
		if time.Since(started) < 5*time.Second {
			time.Sleep(5 * time.Second) // an idle reviewer ends a wait at once
		}
	}
}

// finalSnapshot validates the report as it stands when the reviewer has
// ended, returning exactly the text that passed.
func finalSnapshot(report, terminal string) (string, error) {
	text, err := readText(report)
	if err != nil {
		return "", err
	}
	counts, _, err := reportCountsText(report, text, "")
	if err != nil {
		return "", refuse("%s has no header of blocker, major and minor counts; no round recorded", tilde(report))
	}
	if counts[0]+counts[1]+counts[2] > 0 && !hasFindings(report, text) {
		return "", refuse("the reviewer in %s ended with counts but no findings in %s; no round recorded", terminal, report)
	}
	return text, nil
}

// reviewerExitedAfterDelivery accepts a fast reviewer that wrote its report
// and ended: neither the launch reply nor the terminal reports a failed or
// malformed first message, and the terminal has finished or is back at its
// original shell.
func reviewerExitedAfterDelivery(terminal string, launchReply map[string]any) bool {
	reply, err := hcJSON("get", terminal)
	if err != nil {
		return false
	}
	for _, source := range []map[string]any{launchReply, reply} {
		if ackVal, present := firstMessage(source); present {
			ack, ok := ackVal.(map[string]any)
			sent, boolOK := ack["sent"].(bool)
			if !ok || !boolOK || !sent {
				return false
			}
		}
	}
	return reply["state"] == "finished" || bareShell(reply)
}

// reviewerWait waits once on a reviewer, reporting whether it has ended and
// the terminal's last status state ("" when hc reports none), plus the turn.
// "done", "blocked" and "error" end it once the delivery status has moved
// on or the turn has advanced; "idle" only past the delivery turn. A
// definitive result from the wait itself (exit, or a status change) is
// honored before the next get, so a replacement program or a vanished
// terminal cannot mask it. Every read must still show the process and
// program seen at delivery, and no report that its first message failed.
func reviewerWait(terminal, timeout string, reviewer agent, delivered delivery, fresh bool) (bool, string, float64, error) {
	baseline, delivery := delivered.turn, delivered.state
	pinned := reviewer
	pinned.pid, pinned.program = delivered.pid, delivered.program
	finished := func(state any, turn float64) bool {
		switch state {
		case "done", "blocked", "error":
			if state == "done" && turn == 0 && !fresh {
				return false // a turn cannot have completed yet
			}
			if !fresh && state == delivery && turn <= baseline {
				return false // unchanged startup status: awaitReport's bounded grace
			}
			return true
		case "idle":
			// Past the observed delivery turn, idle means the turn is
			// over, whether or not the delivery turn was reported.
			return turn > baseline
		}
		return false
	}
	ended := func(reply map[string]any) bool {
		if reply["state"] != "live" || bareShell(reply) || !pinned.runsIn(reply) {
			return true // gone, back at its shell, or another program in its place
		}
		status, _ := reply["status"].(map[string]any)
		turn, _ := reply["turn"].(float64)
		return finished(status["state"], turn)
	}
	read := func() (map[string]any, error) {
		reply, err := hcJSON("get", terminal)
		if err != nil {
			if terminalGone(err) {
				return nil, fmt.Errorf("%w: %w", errTerminalGone, err)
			}
			return nil, err
		}
		if delivered.ackFailed(reply) {
			return nil, cleanupTerminal(terminal, refuse("the reviewer in %s did not get its first message; no round recorded", terminal))
		}
		if state := reply["state"]; state != "live" && state != "finished" {
			return nil, cleanupTerminal(terminal, refuse("the reviewer in %s is in an unknown state; no round recorded", terminal))
		}
		return reply, nil
	}
	reply, err := read()
	if err != nil {
		return false, "", 0, err
	}
	turn, _ := reply["turn"].(float64)
	if ended(reply) {
		return true, deliveryState(reply), turn, nil
	}
	if state := deliveryState(reply); state != "" && state != delivery && (state == "working" || turn > 0) {
		fresh = true // a different status was seen: delivery status is stale
	}
	waited, err := hcJSON("wait", terminal, "--timeout", timeout)
	if err != nil {
		if terminalGone(err) {
			return false, "", 0, fmt.Errorf("%w: %w", errTerminalGone, err)
		}
		return false, "", 0, err
	}
	if endedWait, _ := waited["ended"].(bool); endedWait {
		switch waited["reason"] {
		case "exit":
			return true, "", 0, nil
		case "status":
			state, _ := waited["status"].(string)
			turn, _ := waited["turn"].(float64)
			if state != "" && finished(state, turn) { // the same rule as a get
				return true, state, turn, nil
			}
		}
	}
	reply, err = read()
	if err != nil {
		return false, "", 0, err
	}
	turn, _ = reply["turn"].(float64)
	return ended(reply), deliveryState(reply), turn, nil
}

// terminalGone reports whether hc failed because the terminal is missing.
func terminalGone(err error) bool { return strings.Contains(err.Error(), "not_found") }

// errTerminalGone marks a follow-up get failing after a wait: the terminal
// disappeared, which is an exit, not an unrelated hc failure.
var errTerminalGone = errors.New("terminal gone")

// reviewLock lets one review of a task run at a time, so two never race on
// the same round number or report file.
func reviewLock(id string) (func(), error) {
	dir := store()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, wrap(dir, err)
	}
	path := filepath.Join(dir, ".review-"+id+".lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, wrap(path, err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, refuse("another shp review of %s is already running", id)
		}
		return nil, wrap(path, err)
	}
	return func() { file.Close() }, nil
}

// Role and workflow tasks cannot advance while paused. In separate mode the last
// working stage must also have recorded an independent final-handoff verdict.
func workflowGate(t task) error {
	if err := launchConfirmed(t); err != nil {
		return err
	}
	if t.head.text("workflow") == "" {
		if t.head.text("role") == "" {
			return nil
		}
		return notWaiting(t)
	}
	wf, err := workflowForTask(t)
	if err != nil {
		return err
	}
	if err := notWaiting(t); err != nil {
		return err
	}
	last := lastWorkingStep(wf)
	if wf.mode == "single" {
		if stage := t.head.text("stage"); stage != last {
			next := wf.steps[slices.Index(wf.steps, stage)+1]
			return refuse("%s is at step %q of workflow %s; do the remaining steps in order through %q, reporting each with shp status %s --stage <step> --launch %s (next: %s), then review",
				t.id, stage, wf.name, last, t.id, t.head.text("launch_id"), next)
		}
		return nil
	}
	if t.head.text("stage") == last && t.head.text("reviewed") == "1" {
		return nil
	}
	return refuse("%s is at stage %q of workflow %s; finish the steps with shp handoff before review", t.id, t.head.text("stage"), wf.name)
}

func notWaiting(t task) error {
	if paused(t.head.text("step")) || len(t.head.list("asks")) > 0 {
		return refuse("%s is paused or waiting for an answer", t.id)
	}
	return nil
}

func reviewedCmd(raw []string) error {
	a, err := parseArgs(raw, []string{"report"}, nil)
	if err != nil {
		return err
	}
	report, ok := a.value("report")
	if len(a.words) != 1 || !ok {
		return usage("reviewed takes one task id and --report FILE")
	}
	id := a.words[0]
	if _, err := loadTask(id); err != nil {
		return err
	}
	reviewing, err := reviewLock(id)
	if err != nil {
		return err
	}
	defer reviewing()
	unlock, err := taskOperation(id)
	if err != nil {
		return err
	}
	defer unlock()
	t, err := loadTask(id) // fresh, under the lock: a review may have rounded
	if err != nil {
		return err
	}
	if err := reviewable(t); err != nil {
		return err
	}
	if err := workflowGate(t); err != nil {
		return err
	}
	worktree := expand(t.head.text("worktree"))
	if err := clean(worktree, true); err != nil {
		return err
	}
	head, err := gitHead(worktree)
	if err != nil {
		return err
	}
	// A standalone custom role also needs an independent round first: its
	// worker may not certify its own work with a manual report.
	if t.head.text("workflow") == "" && t.head.text("role") != "" {
		return refuse("%s uses role %s; its verdicts come from shp review, not a manual report", t.id, t.head.text("role"))
	}
	// Workflow tasks get verdicts only from the independent reviewer:
	// a manual report may not replace a round, or start one.
	if t.head.text("workflow") != "" {
		return refuse("%s uses workflow %s; its verdicts come from shp review, not a manual report", t.id, t.head.text("workflow"))
	}
	done, _ := t.head.number("review")
	text, err := readText(expand(report))
	if err != nil {
		return err
	}
	return recordRound(t, done+1, head, expand(report), text, false)
}

// reviewable refuses a task that has no work under way to review.
func reviewable(t task) error {
	if status := t.head.text("status"); status != "working" {
		return refuse("%s is %s; only working tasks are reviewed", t.id, status)
	}
	return launchConfirmed(t)
}

// recordRound copies a report beside its task and records the round's counts
// and the commit it reviewed: exactly the snapshot that was validated.
func recordRound(t task, round int, head, report, snapshot string, finalHandoff bool) error {
	counts, text, err := reportCountsText(report, snapshot, reviewRecovery(t, finalHandoff))
	if err != nil {
		return err
	}
	cfg, err := config()
	if err != nil {
		return err
	}
	atOrAbove := counts[:slices.Index(levels, cfg.text("must_fix"))+1]
	blocking := 0
	for _, n := range atOrAbove {
		blocking += n
	}
	kept := filepath.Join(filepath.Dir(t.path), fmt.Sprintf("%s.review-%d.md", t.id, round))
	_, err = update(t.id, func(cur *task) error {
		if err := reviewable(*cur); err != nil {
			return err
		}
		if cur.head.text("workflow") != "" || cur.head.text("role") != "" {
			if err := notWaiting(*cur); err != nil {
				return err
			}
		}
		if finalHandoff {
			if err := checkHandoffState(t, *cur); err != nil {
				return err
			}
			cur.head.set("reviewed", "1")
		}
		cur.head.set("review", json.Number(strconv.Itoa(round)))
		cur.head.set("reviewed_commit", head)
		cur.head.set("blocking", json.Number(strconv.Itoa(blocking)))
		return writeText(kept, text)
	})
	if err != nil {
		return err
	}
	fmt.Printf("%s: round %d: %d blocker, %d major, %d minor; %d to fix (%s)\n",
		t.id, round, counts[0], counts[1], counts[2], blocking, tilde(kept))
	return nil
}

// reviewRecovery says how to get a usable report after an unusable one.
func reviewRecovery(t task, finalHandoff bool) string {
	switch {
	case finalHandoff:
		return "retry the final handoff to get an independent report"
	case t.head.text("role") != "" || t.head.text("workflow") != "":
		return "run shp review " + t.id + " to get an independent report"
	}
	return "run shp review " + t.id + " again, or ask the person: only they record a report by hand"
}

// hasFindings reports whether a parseable report has a body after its header.
func hasFindings(report, text string) bool {
	_, body, err := parseText(report, text)
	return err == nil && strings.TrimSpace(body) != ""
}

// reportCounts reads a report file and validates its counts.
func reportCounts(report, recovery string) ([]int, string, error) {
	text, err := readText(report)
	if err != nil {
		return nil, "", err
	}
	return reportCountsText(report, text, recovery)
}

// reportCountsText is reportCounts on text already read, for a validated
// snapshot; recovery says how to get a usable report.
func reportCountsText(report, text, recovery string) ([]int, string, error) {
	noCounts := refuse("%s has no header of blocker, major and minor counts; no round recorded (%s)", tilde(report), recovery)
	head, _, err := parseText(report, text)
	if err != nil {
		return nil, "", noCounts
	}
	counts := make([]int, len(levels))
	for i, level := range levels {
		n, ok := head.number(level)
		if !ok || n < 0 {
			return nil, "", noCounts
		}
		counts[i] = n
	}
	return counts, text, nil
}

func readyCmd(raw []string) error {
	a, err := parseArgs(raw, []string{"summary", "proof"}, nil)
	if err != nil {
		return err
	}
	if len(a.words) != 1 {
		return usage("ready takes one task id")
	}
	unlock, err := taskOperation(a.words[0])
	if err != nil {
		return err
	}
	defer unlock()
	t, err := loadTask(a.words[0])
	if err != nil {
		return err
	}
	if t.head.text("workflow") != "" || t.head.text("role") != "" {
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
		// A clean verdict covers commits only: uncommitted work is unreviewed.
		if err := clean(expand(t.head.text("worktree")), true); err != nil {
			return err
		}
	}
	head, err := gitHead(expand(t.head.text("worktree")))
	if err != nil {
		return err
	}
	t, err = update(t.id, func(cur *task) error {
		if status := cur.head.text("status"); status != "working" {
			return refuse("%s is %s; only working tasks get ready", cur.id, status)
		}
		if err := workflowGate(*cur); err != nil {
			return err
		}
		if err := reviewedNow(*cur, head); err != nil {
			return err
		}
		cur.head.set("status", "ready")
		if summary, ok := a.value("summary"); ok {
			cur.head.set("summary", summary)
		}
		if proof, ok := a.value("proof"); ok {
			cur.head.set("proof", proof)
		}
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Println(taskLine(t.head))
	return nil
}

// reviewedNow refuses a task on head whose last round is missing, stale or
// left findings to fix.
func reviewedNow(t task, head string) error {
	round, _ := t.head.number("review")
	if round == 0 {
		return refuse("%s has no review round; run shp review %s", t.id, t.id)
	}
	if head != t.head.text("reviewed_commit") {
		return refuse("round %d of %s is stale (reopened or new commits); review again", round, t.id)
	}
	if blocking, _ := t.head.number("blocking"); blocking > 0 {
		return refuse("round %d of %s left %d findings to fix; fix them, commit and review again", round, t.id, blocking)
	}
	return nil
}

// gitHead is the commit a checkout is on.
func gitHead(dir string) (string, error) {
	out, err := git("-C", dir, "rev-parse", "HEAD")
	return strings.TrimSpace(out), err
}

// clean refuses a checkout with uncommitted changes, counting untracked files
// when asked: they would stay out of a review and block a worktree's removal.
func clean(dir string, untracked bool) error {
	mode := "--untracked-files=no"
	if untracked {
		mode = "--untracked-files=normal"
	}
	out, err := git("-C", dir, "status", "--porcelain", mode)
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) == "" {
		return nil
	}
	if untracked {
		return refuse("%s has uncommitted changes or untracked files", tilde(dir))
	}
	return refuse("%s has uncommitted changes", tilde(dir))
}

// killTerminals ends a task's live terminals, never the one running this
// shp: a Terminal tab is labelled too, and killing it would stop the
// cleanup itself. The final space close ends it instead.
func killTerminals(id string) {
	alive, err := liveTerminals("herdr.task=" + id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "shp: %v\n", err)
		return
	}
	if self := os.Getenv("HC_TERMINAL_ID"); self != "" {
		alive = slices.DeleteFunc(alive, func(address string) bool { return address == self })
	}
	kill(alive)
}

// kill ends terminals; one that will not end is reported and left.
func kill(addresses []string) {
	for _, address := range addresses {
		if _, err := hc("kill", address); err != nil {
			fmt.Fprintf(os.Stderr, "shp: %v\n", err)
		}
	}
}
