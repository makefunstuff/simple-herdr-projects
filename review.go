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
	dir, err := os.MkdirTemp("", "shp-round-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(dir) }()
	report := filepath.Join(dir, fmt.Sprintf("shp-review-%s-%d.md", id, round))

	// The last round's reviewer stays with its report until this one is in.
	previous, err := liveTerminals("herdr.task="+id, "herdr.role=reviewer")
	if err != nil {
		return err
	}
	prompt := reviewPrompt(t, spaceHead, head, report, reviewerInstructions(t, reviewer.body), finalHandoff)
	payload := map[string]any{"name": "Review", "folder": worktree, "argv": reviewerArgv, "task": prompt}
	if workspace := t.head.text("workspace"); workspace != "" {
		payload["space"] = workspace
	}
	reply, err := herdrApp("tab.new", payload)
	terminal, _ := reply["terminal"].(string)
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
		quiet := errors.As(err, new(quietExit))
		if quiet && isFile(report) && reviewerExitedAfterDelivery(terminal, reply) {
			// A fast reviewer wrote its report and exited, and nothing said
			// its first message failed.
		} else if quiet && strings.Contains(err.Error(), "exited right after launch") && !isFile(report) {
			return refuse("the reviewer in %s ended without writing %s; no round recorded", terminal, report)
		} else {
			return cleanupTerminal(terminal, err)
		}
	}
	kill(previous)
	fmt.Printf("%s: round %d is with the reviewer in %s\n", id, round, terminal)
	if err := awaitReport(terminal, report, reviewing, delivered); err != nil {
		return err
	}
	if err := reportStands(terminal, reviewing, delivered); err != nil {
		return cleanupTerminal(terminal, err)
	}
	now, err := gitHead(worktree)
	if err != nil {
		return err
	}
	if now != head {
		return refuse("%s moved from %.7s to %.7s during round %d; no round recorded, review again", id, head, now, round)
	}
	if err := recordRound(t, round, head, report, finalHandoff); err != nil {
		return err
	}
	_ = os.Remove(report)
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
// up only when the reviewer has ended without writing one.
func awaitReport(terminal, report string, reviewer agent, delivered delivery) error {
	for !isFile(report) {
		started := time.Now()
		// A report written as the reviewer ended is reviewerWait's to accept;
		// any failure it reports stands, even if a file appears meanwhile.
		if err := reviewerWait(terminal, report, reviewer, delivered); err != nil {
			return err
		}
		if time.Since(started) < 5*time.Second {
			time.Sleep(5 * time.Second) // an idle reviewer ends a wait at once
		}
	}
	return nil
}

// reportStands looks at the reviewer once its report is there: nothing may
// say it never got its first message, neither a failed or malformed
// acknowledgement (unless shp's own retry answered one) nor another program
// in its place. A reviewer that finished or went back to its shell is done.
func reportStands(terminal string, reviewer agent, delivered delivery) error {
	reply, err := hcJSON("get", terminal)
	if err != nil {
		return err
	}
	unconfirmed := refuse("the reviewer in %s did not get its first message; no round recorded", terminal)
	switch {
	case reply["state"] == "finished" || bareShell(reply):
		// Done: only its acknowledgement is left to check.
	case delivered.holds(reviewer, reply):
		return nil
	default:
		return unconfirmed
	}
	if delivered.ackFailed(reply) {
		return unconfirmed
	}
	return nil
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
		if ackVal, present := source["first_message"]; present && ackVal != nil {
			ack, ok := ackVal.(map[string]any)
			sent, boolOK := ack["sent"].(bool)
			if !ok || !boolOK || !sent {
				return false
			}
		}
	}
	return reply["state"] == "finished" || bareShell(reply)
}

// reviewerWait waits once on a reviewer, refusing one that has ended.
func reviewerWait(terminal, report string, reviewer agent, delivered delivery) error {
	reply, err := hcJSON("get", terminal)
	if err != nil {
		return err
	}
	// The process and program seen at delivery, as later reads must show.
	pinned := reviewer
	pinned.pid, pinned.program = delivered.pid, delivered.program
	if reply["state"] != "live" || !pinned.runsIn(reply) {
		switch {
		case delivered.ackFailed(reply):
			return cleanupTerminal(terminal, refuse("the reviewer in %s did not get its first message; no round recorded", terminal))
		case isFile(report): // written just before the reviewer ended
			return nil
		}
		return refuse("the reviewer in %s ended without writing %s; no round recorded", terminal, report)
	}
	if !delivered.holds(reviewer, reply) {
		return cleanupTerminal(terminal, refuse("the reviewer in %s did not get its first message; no round recorded", terminal))
	}
	_, err = hcJSON("wait", terminal, "--timeout", "60")
	return err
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
	unlock, err := taskOperation(id)
	if err != nil {
		return err
	}
	defer unlock()
	t, err := loadTask(id)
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
	return recordRound(t, done+1, head, expand(report), false)
}

// reviewable refuses a task that has no work under way to review.
func reviewable(t task) error {
	if status := t.head.text("status"); status != "working" {
		return refuse("%s is %s; only working tasks are reviewed", t.id, status)
	}
	return launchConfirmed(t)
}

// recordRound copies a report beside its task and records the round's counts
// and the commit it reviewed.
func recordRound(t task, round int, head, report string, finalHandoff bool) error {
	recovery := "run shp review " + t.id + " again, or ask the person: only they record a report by hand"
	if finalHandoff {
		recovery = "retry the final handoff to get an independent report"
	} else if t.head.text("role") != "" || t.head.text("workflow") != "" {
		recovery = "run shp review " + t.id + " to get an independent report"
	}
	counts, text, err := reportCounts(report, recovery)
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

// reportCounts reads a report's blocker, major and minor counts and its text.
func reportCounts(report, recovery string) ([]int, string, error) {
	text, err := readText(report)
	if err != nil {
		return nil, "", err
	}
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

// killTerminals ends a task's live terminals.
func killTerminals(id string) {
	alive, err := liveTerminals("herdr.task=" + id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "shp: %v\n", err)
		return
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
