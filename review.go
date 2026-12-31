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
func reviewPrompt(t task, spaceHead header, head, report string) string {
	checks := "none"
	if list := spaceHead.list("checks"); len(list) > 0 {
		names := make([]string, len(list))
		for i, argv := range list {
			words, _ := asStrings(argv)
			names[i] = strings.Join(words, " ")
		}
		checks = strings.Join(names, "; ")
	}
	return fmt.Sprintf(
		"You review task %s, %q, read-only: never edit files, commit or push.\n"+
			"%s"+
			"The task file is %s. Review commit %s in %s: git diff %s...HEAD. Checks: %s.\n"+
			"Publish the report atomically: write a sibling temporary file and rename it to the requested path when complete.\n"+
			"Write your report to %s: first a header of counts,\n"+
			"---\nblocker: <n>\nmajor: <n>\nminor: <n>\n---\n"+
			"then each finding with its level, file, line and what to do. Then stop.",
		t.id, t.head.text("title"), guide("reviewer", reviewerGuide), tilde(t.path), head, expand(t.head.text("worktree")),
		spaceHead.text("base"), checks, report)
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
	unlock, err := reviewLock(id)
	if err != nil {
		return err
	}
	defer unlock()
	t, err := loadTask(id) // fresh, under the lock: a rival may have rounded
	if err != nil {
		return err
	}
	if err := reviewable(t); err != nil {
		return err
	}
	cfg, err := config()
	if err != nil {
		return err
	}
	done, _ := t.head.number("review")
	limit, _ := cfg.number("rounds")
	if done >= limit && !a.bools["again"] {
		return refuse("%s has had %d review rounds, the limit; ask the person: only they pass --again", id, done)
	}
	round := done + 1
	_, spaceHead, _, err := loadSpace(t.space)
	if err != nil {
		return err
	}
	if err := needRepo(t.space, spaceHead); err != nil {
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
	argv := spaceHead.words("reviewer")
	if len(argv) == 0 {
		argv = cfg.words("reviewer")
	}
	prompt := reviewPrompt(t, spaceHead, head, report)
	payload := map[string]any{"name": "Review", "folder": worktree, "argv": argv, "task": prompt, "focus": false}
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
	if err != nil {
		return err
	}
	terminal, _ = reply["terminal"].(string)
	if terminal == "" {
		return refuse("herdr-app made no reviewer terminal for %s", id)
	}
	launched = true
	if _, err := hc("label", terminal, "herdr.task="+id, "herdr.role=reviewer"); err != nil {
		kill([]string{terminal})
		return err
	}
	baseline, _, delivery, err := deliver(terminal, prompt, id)
	if err != nil {
		kill([]string{terminal})
		return err
	}
	if self := os.Getenv("HC_TERMINAL_ID"); self != "" {
		previous = slices.DeleteFunc(previous, func(address string) bool { return address == self })
	}
	kill(previous)
	fmt.Printf("%s: round %d is with the reviewer in %s\n", id, round, terminal)
	text, err := awaitReport(terminal, report, baseline, delivery)
	if err != nil {
		if isFile(report) { // offer repair only when the launch commit is still current
			if _, _, cerr := reportCounts(report); cerr != nil {
				if now, herr := gitHead(worktree); herr == nil && now == head {
					fmt.Fprintf(os.Stderr, "shp: kept %s, reviewed commit %s; repair it and shp reviewed --report it\n", report, head)
				}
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
	if err := recordRound(t, round, head, report, text); err != nil {
		return err
	}
	recorded = true
	return nil
}

// awaitReport waits for the reviewer's report however long it takes; it gives
// up only when the reviewer has ended without writing one. A file that has
// just appeared may still be being written, so it must parse cleanly before
// it counts. One poll per iteration: the timeout is short once a file
// exists, long while it is absent.
func awaitReport(terminal, report string, baseline float64, delivery string) (string, error) {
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
		ended, state, turn, err := reviewerWait(terminal, timeout, baseline, delivery, fresh)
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
			idleStreak++ // consecutive settled polls without progress, across status changes
			if state == "idle" {
				if startupSince.IsZero() {
					startupSince = time.Now()
				}
				if time.Since(startupSince) >= startupGrace {
					return "", refuse("the reviewer in %s stayed idle without writing %s; no round recorded", terminal, report)
				}
			} else if idleStreak >= 3 {
				return "", refuse("the reviewer in %s stayed %s without writing %s; no round recorded", terminal, state, report)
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
			if counts, validated, err := reportCounts(report); err == nil {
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
	counts, _, err := reportCountsText(report, text)
	if err != nil {
		return "", refuse("%s has no header of blocker, major and minor counts; no round recorded", tilde(report))
	}
	if counts[0]+counts[1]+counts[2] > 0 && !hasFindings(report, text) {
		return "", refuse("the reviewer in %s ended with counts but no findings in %s; no round recorded", terminal, report)
	}
	return text, nil
}

// reviewerWait waits once on a reviewer, reporting whether it has ended and
// the terminal's last status state ("" when hc reports none), plus the turn.
// "done", "blocked" and "error" end it once the delivery status has moved
// on or the turn has advanced; "idle" only past the delivery turn. A
// definitive result from the wait itself (exit, or a status change) is
// honored before the next get, so a replacement program or a vanished
// terminal cannot mask it.
func reviewerWait(terminal, timeout string, baseline float64, delivery string, fresh bool) (bool, string, float64, error) {
	ended := func(reply map[string]any) bool {
		if reply["state"] != "live" || bareShell(reply) {
			return true
		}
		status, _ := reply["status"].(map[string]any)
		switch status["state"] {
		case "done", "blocked", "error":
			turn, _ := reply["turn"].(float64)
			if status["state"] == "done" && turn == 0 && !fresh {
				return false // a turn cannot have completed yet
			}
			if !fresh && status["state"] == delivery && turn <= baseline {
				return false // unchanged startup status: awaitReport's bounded grace
			}
			return true
		case "idle":
			// Past the observed delivery turn, idle means the turn is
			// over, whether or not the delivery turn was reported.
			turn, _ := reply["turn"].(float64)
			return turn > baseline
		}
		return false
	}
	reply, err := hcJSON("get", terminal)
	if err != nil {
		if terminalGone(err) {
			return false, "", 0, fmt.Errorf("%w: %w", errTerminalGone, err)
		}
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
			if state != "" {
				// Apply the same completion rule as a get observation.
				synthetic := map[string]any{"state": "live", "status": map[string]any{"state": state}, "turn": turn}
				if ended(synthetic) {
					return true, state, turn, nil
				}
			}
		}
	}
	reply, err = hcJSON("get", terminal)
	if err != nil {
		if terminalGone(err) {
			return false, "", 0, fmt.Errorf("%w: %w", errTerminalGone, err)
		}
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
	unlock, err := reviewLock(id)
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
	worktree := expand(t.head.text("worktree"))
	if err := clean(worktree, true); err != nil {
		return err
	}
	head, err := gitHead(worktree)
	if err != nil {
		return err
	}
	done, _ := t.head.number("review")
	text, err := readText(expand(report))
	if err != nil {
		return err
	}
	return recordRound(t, done+1, head, expand(report), text)
}

// reviewable refuses a task that has no work under way to review.
func reviewable(t task) error {
	if status := t.head.text("status"); status != "working" {
		return refuse("%s is %s; only working tasks are reviewed", t.id, status)
	}
	return nil
}

// recordRound copies a report beside its task and records the round's counts
// and the commit it reviewed.
func recordRound(t task, round int, head, report, snapshot string) error {
	counts, text, err := reportCountsText(report, snapshot)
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

// hasFindings reports whether a parseable report has a body after its header.
func hasFindings(report, text string) bool {
	_, body, err := parseText(report, text)
	return err == nil && strings.TrimSpace(body) != ""
}

// reportCounts reads a report file and validates its counts.
func reportCounts(report string) ([]int, string, error) {
	text, err := readText(report)
	if err != nil {
		return nil, "", err
	}
	return reportCountsText(report, text)
}

func readyCmd(raw []string) error {
	a, err := parseArgs(raw, []string{"summary", "proof"}, nil)
	if err != nil {
		return err
	}
	if len(a.words) != 1 {
		return usage("ready takes one task id")
	}
	t, err := loadTask(a.words[0])
	if err != nil {
		return err
	}
	head, err := gitHead(expand(t.head.text("worktree")))
	if err != nil {
		return err
	}
	t, err = update(t.id, func(cur *task) error {
		if status := cur.head.text("status"); status != "working" {
			return refuse("%s is %s; only working tasks get ready", cur.id, status)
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

// reportCountsText is reportCounts on text already read, for a validated snapshot.
func reportCountsText(report, text string) ([]int, string, error) {
	noCounts := refuse("%s has no header of blocker, major and minor counts; no round recorded "+
		"(add one, then shp reviewed --report it)", tilde(report))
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
