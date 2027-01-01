package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var reportPath = regexp.MustCompile(`\S*shp-review-\S+\.md`)

// reviewerAt is a live reviewer's hc reply as a fixture scripts it, with the
// agent in front of its shell, as hc always reports one.
func reviewerAt(reply map[string]any) map[string]any {
	reply["pid"] = 1
	reply["foreground"] = map[string]any{"pid": 2, "name": "pi"}
	return reply
}

// fakeReviewer opens a Review tab and records where its report goes. Launch
// only creates an explicitly staged partial file; complete reports land on waits.
func fakeReviewer(state, payload string) int {
	var args map[string]any
	if err := json.Unmarshal([]byte(payload), &args); err != nil {
		return 2
	}
	task, _ := args["task"].(string)
	path := reportPath.FindString(task) // the report, not its temporary file
	if path == "" {
		return 1
	}
	if err := os.WriteFile(filepath.Join(state, "report_path"), []byte(path), 0o644); err != nil {
		return 1
	}
	if exists(filepath.Join(state, "move_head")) {
		folder, _ := args["folder"].(string)
		if err := exec.Command("git", "-C", folder, "commit", "-q", "--allow-empty", "-m", "moved").Run(); err != nil {
			return 1
		}
	}
	if exists(filepath.Join(state, "review_hold")) {
		time.Sleep(2 * time.Second)
	}
	var launch string
	switch {
	case exists(filepath.Join(state, "review_at_launch")): // a reviewer that is done at once
		if report, err := os.ReadFile(filepath.Join(state, "review.md")); err == nil {
			launch = string(report)
		}
	case exists(filepath.Join(state, "review_header_staged")):
		launch = "---\nblocker: 1\n"
	case exists(filepath.Join(state, "review_header_then_body")):
		launch = "---\nblocker: 1\nmajor: 0\nminor: 0\n---\n"
	case exists(filepath.Join(state, "review_partial")) && !exists(filepath.Join(state, "review_partial_late")):
		launch = "partial\n"
	}
	if launch != "" {
		if err := os.WriteFile(path, []byte(launch), 0o644); err != nil {
			return 1
		}
	}
	reply := map[string]any{"space": args["space"], "tab": "tb-review", "terminal": "t10"}
	if exists(filepath.Join(state, "review_launch_unsent")) {
		reply["first_message"] = map[string]any{"sent": false, "reason": "timeout"}
	}
	printJSON(reply)
	return 0
}

// writeReport advances the fake reviewer by one wait and publishes the next
// staged report content. Each wait increments the counter exactly once.
func writeReport(state string) int {
	if exists(filepath.Join(state, "review_never")) || (exists(filepath.Join(state, "wait_exit")) && !exists(filepath.Join(state, "wait_exit_report")) && !exists(filepath.Join(state, "review_header_staged"))) {
		return 0
	}
	path, err := os.ReadFile(filepath.Join(state, "report_path"))
	if err != nil || len(path) == 0 {
		return 0
	}
	count := 0
	if data, err := os.ReadFile(filepath.Join(state, "wait_count")); err == nil {
		fmt.Sscanf(string(data), "%d", &count)
	}
	count++
	if err := os.WriteFile(filepath.Join(state, "wait_count"), []byte(fmt.Sprint(count)), 0o644); err != nil {
		return 1
	}
	write := func(text string) int {
		if err := os.WriteFile(string(path), []byte(text), 0o644); err != nil {
			return 1
		}
		return 0
	}
	complete := func() int {
		report, err := os.ReadFile(filepath.Join(state, "review.md"))
		if err != nil {
			return 0
		}
		if code := write(string(report)); code != 0 {
			return code
		}
		// A scripted working reviewer finishes when its report lands.
		if listed, _ := fact(state, "ls.json").(map[string]any); listed != nil {
			if all, _ := listed["terminals"].([]any); all != nil {
				for _, item := range all {
					if terminal, _ := item.(map[string]any); terminal["address"] == "t10" {
						if status, _ := terminal["status"].(map[string]any); status != nil && status["state"] == "working" {
							turn, _ := terminal["turn"].(float64)
							terminal["status"] = map[string]any{"state": "done"}
							terminal["turn"] = turn + 1
							data, _ := json.Marshal(map[string]any{"terminals": all})
							if err := os.WriteFile(filepath.Join(state, "ls.json"), data, 0o644); err != nil {
								return 1
							}
						}
					}
				}
			}
		}
		return 0
	}
	hasBody := func() bool {
		data, err := os.ReadFile(string(path))
		return err == nil && strings.Contains(string(data), "Findings.")
	}
	switch {
	case exists(filepath.Join(state, "review_partial_late")):
		if count < 4 {
			return 0
		}
		if count == 4 {
			return write("partial\n")
		}
		return complete()
	case exists(filepath.Join(state, "review_partial_working")):
		if count < 5 || hasBody() {
			return 0
		}
		return complete()
	case exists(filepath.Join(state, "review_header_staged")):
		if count == 1 {
			return write("---\nblocker: 1\nmajor: 0\nminor: 0\n---\n")
		}
		if hasBody() {
			return 0
		}
		return complete()
	case exists(filepath.Join(state, "review_partial")):
		return complete()
	case exists(filepath.Join(state, "review_header_then_body")):
		threshold := 2
		if exists(filepath.Join(state, "review_header_slow")) {
			threshold = 4
		}
		if count < threshold || hasBody() {
			return 0
		}
		return complete()
	default:
		if exists(string(path)) {
			return 0
		}
		return complete()
	}
}

// fakeGH answers pr view from gh_view.json (none: no pull request), creates
// pull request 7 and merges unless gh_merge_fails is set.
func fakeGH(state string, args []string) int {
	if len(args) < 2 || args[0] != "pr" {
		return 2
	}
	switch args[1] {
	case "view":
		view, err := os.ReadFile(filepath.Join(state, "gh_view.json"))
		if err != nil {
			fmt.Fprintln(os.Stderr, "no pull requests found")
			return 1
		}
		fmt.Println(string(view))
	case "create":
		fmt.Println("https://github.com/example/app/pull/7")
	case "merge":
		if exists(filepath.Join(state, "gh_merge_fails")) {
			fmt.Fprintln(os.Stderr, "auto-merge is not allowed for this repository")
			return 1
		}
	}
	return 0
}

// commit writes a file in a checkout and commits it.
func (f *fixture) commit(dir, name, text string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
	f.gitAt(dir, "add", name)
	f.gitAt(dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "change "+name)
}

// report is what the fake reviewer writes next.
func (f *fixture) report(blocker, major, minor int) {
	f.t.Helper()
	text := fmt.Sprintf("---\nblocker: %d\nmajor: %d\nminor: %d\n---\nFindings.\n", blocker, major, minor)
	if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) worktree(id string) string {
	f.t.Helper()
	return expandIn(f.home, fmt.Sprint(f.header(id)["worktree"]))
}

func expandIn(home, path string) string {
	return strings.Replace(path, "~", home, 1)
}

func (f *fixture) head(dir string) string {
	f.t.Helper()
	return strings.TrimSpace(f.gitAt(dir, "rev-parse", "HEAD"))
}

// working starts a task with one commit on its branch.
func (f *fixture) working(title string) (string, string) {
	f.t.Helper()
	id := f.addTask(title)
	f.ok("start", id)
	worktree := f.worktree(id)
	f.commit(worktree, "feature.txt", title+"\n")
	return id, worktree
}

// readyTask is a working task whose clean round made it ready.
func (f *fixture) readyTask(title string) (string, string) {
	f.t.Helper()
	id, worktree := f.working(title)
	f.report(0, 0, 1)
	f.ok("review", id)
	f.ok("ready", id, "--summary", "It works")
	return id, worktree
}

func wantIn(t *testing.T, got, want string) {
	t.Helper()
	if !strings.Contains(got, want) {
		t.Errorf("%q lacks %q", got, want)
	}
}

func wantField(t *testing.T, head map[string]any, key string, want any) {
	t.Helper()
	if got := fmt.Sprint(head[key]); got != fmt.Sprint(want) {
		t.Errorf("%s is %s, want %v", key, got, want)
	}
}

func TestReview(t *testing.T) {
	t.Run("a round launches a labelled reviewer and records its counts", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work", "--checks", `[["go", "test", "./..."]]`)
		id, worktree := f.working("Search box")
		f.report(1, 2, 3)
		out := f.ok("review", id)
		wantIn(t, out, "round 1: 1 blocker, 2 major, 3 minor; 3 to fix")
		head := f.header(id)
		wantField(t, head, "review", 1)
		wantField(t, head, "blocking", 3)
		wantField(t, head, "reviewed_commit", f.head(worktree))
		kept, err := os.ReadFile(filepath.Join(f.store, "spaces", "work", id+".review-1.md"))
		if err != nil {
			t.Fatal(err)
		}
		wantIn(t, string(kept), "Findings.")

		var payload map[string]any
		for _, call := range f.calls("app.log") {
			if len(call) == 3 && call[1] == "tab.new" && strings.Contains(call[2], `"name":"Review"`) {
				_ = json.Unmarshal([]byte(call[2]), &payload)
			}
		}
		wantField(t, payload, "name", "Review")
		wantField(t, payload, "space", "sp-test")
		wantField(t, payload, "folder", worktree)
		wantField(t, payload, "argv", []any{"pi"})
		prompt := fmt.Sprint(payload["task"])
		for _, want := range []string{"git diff main...HEAD", "go test ./...", "Read only: never edit files", "blocker: <n>", "shp-review-" + id + "-1.md"} {
			wantIn(t, prompt, want)
		}
		if !hasCall(f.calls("hc.log"), "label", "t10", "herdr.task="+id, "herdr.role=reviewer") {
			t.Errorf("reviewer not labelled: %v", f.calls("hc.log"))
		}
	})

	t.Run("a blocker stops ready", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(1, 0, 0)
		f.ok("review", id)
		wantIn(t, f.refused("ready", id), "left 1 findings to fix")
		wantField(t, f.header(id), "status", "working")
	})

	t.Run("must_fix blocker lets majors through", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		f.writeConfig("---\nmust_fix: blocker\n---\n")
		id, _ := f.working("Search box")
		f.report(0, 2, 0)
		f.ok("review", id)
		f.ok("ready", id)
		wantField(t, f.header(id), "status", "ready")
	})

	t.Run("no round refuses ready", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		wantIn(t, f.refused("ready", id), "has no review round")
	})

	t.Run("a commit after the round refuses ready", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, worktree := f.working("Search box")
		f.report(0, 0, 0)
		f.ok("review", id)
		f.commit(worktree, "later.txt", "later\n")
		wantIn(t, f.refused("ready", id), "round 1 of "+id+" is stale")
	})

	t.Run("a HEAD moved during the round records no round", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("move_head", true)
		stderr := f.refused("review", id)
		wantIn(t, stderr, "during round 1; no round recorded")
		if strings.Contains(stderr, "shp reviewed") {
			t.Errorf("moved HEAD offered a manual import: %s", stderr)
		}
		if _, ok := f.header(id)["review"]; ok {
			t.Error("a round was recorded")
		}
	})

	t.Run("uncommitted changes refuse a round", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, worktree := f.working("Search box")
		if err := os.WriteFile(filepath.Join(worktree, "feature.txt"), []byte("edited\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		wantIn(t, f.refused("review", id), "uncommitted changes")
	})

	t.Run("a slow reviewer is waited for", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("review_late", true)
		f.ok("review", id)
		wantField(t, f.header(id), "review", 1)
		if !hasCall(f.calls("hc.log"), "wait", "t10") {
			t.Errorf("no wait: %v", f.calls("hc.log"))
		}
	})

	t.Run("a reviewer that ends without a report records no round", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("review_late", true)
		f.fact("get.json", map[string]any{"state": "finished", "first_message": map[string]any{"sent": true}})
		wantIn(t, f.refused("review", id), "ended without writing")
	})

	t.Run("a reviewer back at a bare shell or settled without a report fails", func(t *testing.T) {
		for _, get := range []map[string]any{
			{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 1, "name": "bash"}, "first_message": map[string]any{"sent": true}},
			reviewerAt(map[string]any{"state": "live", "status": map[string]any{"state": "done"}, "turn": 1, "first_message": map[string]any{"sent": true}}),
		} {
			f := newFixture(t)
			f.makeSpace("work")
			id, _ := f.working("Search box")
			f.report(0, 0, 0)
			f.fact("review_never", true)
			f.fact("get.json", get)
			wantIn(t, f.refused("review", id), "without writing")
		}
	})

	t.Run("a report written incrementally is not raced into a parse error", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("review_partial", true)
		f.ok("review", id)
		wantField(t, f.header(id), "review", 1)
	})

	t.Run("space.new and tab.new do not take focus", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.ok("review", id)
		seen := 0
		for _, call := range f.calls("app.log") {
			if len(call) == 3 && (call[1] == "space.new" || call[1] == "tab.new") {
				seen++
				if !strings.Contains(call[2], `"focus":false`) {
					t.Errorf("%s without focus:false: %s", call[1], call[2])
				}
			}
		}
		if seen == 0 {
			t.Fatal("no space.new/tab.new calls")
		}
	})

	t.Run("a concurrent review is refused", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("review_hold", true)
		first := f.startBackground("review", id)
		deadline := time.Now().Add(5 * time.Second)
		for !exists(filepath.Join(f.state, "report_path")) && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if !exists(filepath.Join(f.state, "report_path")) {
			t.Fatal("first review never opened a reviewer")
		}
		wantIn(t, f.refused("review", id), "already running")
		f.waitBackground(first)
		wantField(t, f.header(id), "review", 1)
	})

	t.Run("a failed deliver kills the reviewer", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("send_fails", true)
		f.fact("get.json", map[string]any{"state": "live", "first_message": map[string]any{"sent": false}})
		_ = f.refused("review", id)
		if !hasCall(f.calls("hc.log"), "kill", "t10") {
			t.Errorf("reviewer not killed: %v", f.calls("hc.log"))
		}
	})

	t.Run("a closed workspace does not break review", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("spaces.json", map[string]any{"spaces": []any{map[string]any{"id": "sp-remote", "folder": f.root, "machine": "machine-a"}}})
		f.ok("review", id)
		for _, call := range f.calls("app.log") {
			if len(call) == 3 && call[1] == "tab.new" && strings.Contains(call[2], `"name":"Review"`) {
				var payload map[string]any
				_ = json.Unmarshal([]byte(call[2]), &payload)
				wantField(t, payload, "space", "sp-repo")
			}
		}
	})

	t.Run("the Terminal tab is labelled and killed on done", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		if !hasCall(f.calls("hc.log"), "label", "t-Terminal", "herdr.task="+id) {
			t.Fatalf("Terminal not labelled: %v", f.calls("hc.log"))
		}
		f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{
			"address": "t-Terminal", "state": "live",
			"labels": map[string]any{"herdr.task": id},
		}}})
		f.ok("done", id)
		if !hasCall(f.calls("hc.log"), "kill", "t-Terminal") {
			t.Errorf("Terminal not killed: %v", f.calls("hc.log"))
		}
	})

	t.Run("a worker back at a bare shell right after launch is released", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id := f.addTask("Search box")
		f.fact("get.json", map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 1, "name": "bash"}, "first_message": map[string]any{"sent": true}})
		wantIn(t, f.refused("start", id), "exited right after launch")
		wantField(t, f.header(id), "status", "todo")
		killed := f.order("hc", "kill", "t9")
		closed := f.order("herdr-app", "do", "space.close", `{"confirmed":true,"id":"sp-test"}`)
		if killed < 0 || closed < killed {
			t.Errorf("kill at %d, close at %d: %v", killed, closed, f.calls("all.log"))
		}
	})

	t.Run("startup idle before the first turn is not a finished reviewer", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("review_never", true)
		f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{
			"address": "t10", "state": "live", "status": map[string]any{"state": "idle"}, "turn": 0,
			"first_message": map[string]any{"sent": true},
		}}})
		first := f.startBackground("review", id)
		deadline := time.Now().Add(5 * time.Second)
		for !exists(filepath.Join(f.state, "report_path")) && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if !exists(filepath.Join(f.state, "report_path")) {
			t.Fatal("first review never opened a reviewer")
		}
		wantIn(t, f.refused("review", id), "already running") // first still waiting on idle, not refused
		if err := os.Remove(filepath.Join(f.state, "review_never")); err != nil {
			t.Fatal(err)
		}
		deadline = time.Now().Add(15 * time.Second)
		for fmt.Sprint(f.header(id)["review"]) != "1" && time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
		}
		if fmt.Sprint(f.header(id)["review"]) != "1" {
			_ = first.cmd.Process.Kill()
			got := f.waitBackground(first)
			t.Fatalf("first review did not record a round: %s %s", got.stdout, got.stderr)
		}
		got := f.waitBackground(first)
		if got.code != 0 {
			t.Fatalf("first review exited %d: %s", got.code, got.stderr)
		}
	})

	t.Run("a partial report after several wait cycles still waits", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("review_partial", true)
		f.fact("review_partial_late", true)
		f.ok("review", id)
		wantField(t, f.header(id), "review", 1)
		kept, err := os.ReadFile(filepath.Join(f.store, "spaces", "work", id+".review-1.md"))
		if err != nil {
			t.Fatal(err)
		}
		wantIn(t, string(kept), "Findings.")
	})

	t.Run("an exit from hc wait ends the reviewer even if a program replaces it", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("wait_exit", true)
		f.fact("get.json", reviewerAt(map[string]any{"state": "live", "status": map[string]any{"state": "working"}, "first_message": map[string]any{"sent": true}}))
		wantIn(t, f.refused("review", id), "ended without writing")
	})

	t.Run("a working reviewer with a slow body is not cut off by the stable fallback", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(1, 0, 0)
		f.fact("review_header_then_body", true)
		f.fact("review_header_slow", true)
		f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{
			"address": "t10", "state": "live", "status": map[string]any{"state": "working"},
			"first_message": map[string]any{"sent": true},
		}}})
		f.ok("review", id)
		kept, err := os.ReadFile(filepath.Join(f.store, "spaces", "work", id+".review-1.md"))
		if err != nil {
			t.Fatal(err)
		}
		wantIn(t, string(kept), "Findings.")
		wantField(t, f.header(id), "blocking", 1)
	})

	t.Run("a statusless reviewer with a stable complete report finishes", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(1, 0, 0)
		f.fact("review_header_then_body", true)
		f.fact("review_header_slow", true)
		f.fact("get.json", reviewerAt(map[string]any{"state": "live", "first_message": map[string]any{"sent": true}}))
		f.ok("review", id)
		waits := 0
		for _, call := range f.calls("hc.log") {
			if len(call) >= 4 && call[0] == "wait" {
				waits++
				if call[2] != "--timeout" || call[3] != "5" {
					t.Errorf("report-present waits should be short: %v", call)
				}
			}
		}
		if waits == 0 {
			t.Fatal("no waits recorded")
		}
		kept, err := os.ReadFile(filepath.Join(f.store, "spaces", "work", id+".review-1.md"))
		if err != nil {
			t.Fatal(err)
		}
		wantIn(t, string(kept), "Findings.")
	})

	t.Run("a moved HEAD with a malformed report gets no import advice", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("Looks fine.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		f.fact("move_head", true)
		stderr := f.refused("review", id)
		wantIn(t, stderr, "no header of blocker, major and minor counts")
		if strings.Contains(stderr, "shp reviewed") {
			t.Errorf("moved HEAD offered a manual import: %s", stderr)
		}
	})

	t.Run("an exit with a report survives the terminal disappearing", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("review_late", true)
		f.fact("wait_exit_report", true)
		f.fact("get_fails_after_wait", true)
		f.fact("get.json", reviewerAt(map[string]any{"state": "live", "status": map[string]any{"state": "working"}, "first_message": map[string]any{"sent": true}}))
		f.ok("review", id)
		wantField(t, f.header(id), "review", 1)
	})

	t.Run("a report written on an exit wait is recorded, not lost to a replacement", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("review_late", true)
		f.fact("wait_exit_report", true)
		f.fact("get.json", reviewerAt(map[string]any{"state": "live", "status": map[string]any{"state": "working"}, "first_message": map[string]any{"sent": true}}))
		f.ok("review", id)
		wantField(t, f.header(id), "review", 1)
	})

	t.Run("reviewed under a waiting review is refused", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("review_hold", true)
		first := f.startBackground("review", id)
		deadline := time.Now().Add(5 * time.Second)
		for !exists(filepath.Join(f.state, "report_path")) && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if !exists(filepath.Join(f.state, "report_path")) {
			t.Fatal("first review never opened a reviewer")
		}
		report := filepath.Join(f.root, "manual.md")
		if err := os.WriteFile(report, []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\nManual.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		wantIn(t, f.refused("reviewed", id, "--report", report), "already running")
		f.waitBackground(first)
		wantField(t, f.header(id), "review", 1)
	})

	t.Run("a crash right after the header does not consume a round", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(1, 0, 0)
		f.fact("review_header_then_body", true)
		f.fact("get.json", map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 1, "name": "bash"}, "first_message": map[string]any{"sent": true}})
		wantIn(t, f.refused("review", id), "counts but no findings")
		if _, ok := f.header(id)["review"]; ok {
			t.Error("a round was recorded")
		}
	})

	t.Run("a definitive status result from the wait ends the reviewer", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("review_late", true)
		f.fact("wait_status_done", true)
		f.fact("get_fails_after_wait", true)
		f.fact("get_unavailable", true)
		f.fact("get.json", reviewerAt(map[string]any{"state": "live", "status": map[string]any{"state": "idle"}, "turn": 0, "first_message": map[string]any{"sent": true}}))
		f.ok("review", id)
		wantField(t, f.header(id), "review", 1)
	})

	t.Run("a header advancing over several waits is not cut off", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(1, 0, 0)
		f.fact("review_header_staged", true)
		f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{
			"address": "t10", "state": "live", "status": map[string]any{"state": "working"},
			"first_message": map[string]any{"sent": true},
		}}})
		f.ok("review", id)
		kept, err := os.ReadFile(filepath.Join(f.store, "spaces", "work", id+".review-1.md"))
		if err != nil {
			t.Fatal(err)
		}
		wantIn(t, string(kept), "Findings.")
	})

	t.Run("idle at the delivery turn does not end the review", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("review_never", true)
		f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{
			"address": "t10", "state": "live", "status": map[string]any{"state": "idle"}, "turn": 1,
			"first_message": map[string]any{"sent": true, "turn": 1},
		}}})
		first := f.startBackground("review", id)
		deadline := time.Now().Add(5 * time.Second)
		for !exists(filepath.Join(f.state, "report_path")) && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if !exists(filepath.Join(f.state, "report_path")) {
			t.Fatal("first review never opened a reviewer")
		}
		// Hold the known delivery turn through three waits: no streak may end it.
		deadline = time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			waits := 0
			for _, call := range f.calls("hc.log") {
				if len(call) > 0 && call[0] == "wait" {
					waits++
				}
			}
			if waits >= 3 {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		_ = os.Remove(filepath.Join(f.state, "review_never"))
		deadline = time.Now().Add(30 * time.Second)
		for fmt.Sprint(f.header(id)["review"]) != "1" && time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
		}
		if fmt.Sprint(f.header(id)["review"]) != "1" {
			_ = first.cmd.Process.Kill()
			got := f.waitBackground(first)
			t.Fatalf("review did not record a round: %s %s", got.stdout, got.stderr)
		}
		got := f.waitBackground(first)
		if got.code != 0 {
			t.Fatalf("review exited %d: %s", got.code, got.stderr)
		}
	})

	t.Run("an unchanged partial header is not cut off while working", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("review_partial", true)
		f.fact("review_partial_working", true)
		f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{
			"address": "t10", "state": "live", "status": map[string]any{"state": "working"},
			"first_message": map[string]any{"sent": true},
		}}})
		f.ok("review", id)
		wantField(t, f.header(id), "review", 1)
	})

	t.Run("a final snapshot that lost its body does not record the earlier draft", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(1, 0, 0)
		f.fact("review_header_staged", true)
		f.fact("wait_exit", true)
		f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{
			"address": "t10", "state": "live", "status": map[string]any{"state": "working"},
			"first_message": map[string]any{"sent": true},
		}}})
		wantIn(t, f.refused("review", id), "counts but no findings")
		if _, ok := f.header(id)["review"]; ok {
			t.Error("a round was recorded")
		}
	})

	t.Run("an already-finished reviewer with no delivery turn is refused, not waited on", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("review_never", true)
		f.fact("get.json", reviewerAt(map[string]any{"state": "live", "status": map[string]any{"state": "idle"}, "turn": 1, "first_message": map[string]any{"sent": true}}))
		wantIn(t, f.refused("review", id), "without writing")
	})

	t.Run("a complete report survives the terminal vanishing after a wait", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("review_late", true)
		f.fact("get_fails_after_wait", true)
		f.fact("get.json", reviewerAt(map[string]any{"state": "live", "status": map[string]any{"state": "working"}, "first_message": map[string]any{"sent": true}}))
		f.ok("review", id)
		wantField(t, f.header(id), "review", 1)
	})

	t.Run("an unchanged startup done through the first wait does not end the review", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("review_never", true)
		f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{
			"address": "t10", "state": "live", "status": map[string]any{"state": "done"}, "turn": 1,
			"first_message": map[string]any{"sent": true, "turn": 1},
		}}})
		first := f.startBackground("review", id)
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			for _, call := range f.calls("hc.log") {
				if len(call) > 0 && call[0] == "wait" {
					goto switched
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("no wait before the deadline")
	switched:
		f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{
			"address": "t10", "state": "live", "status": map[string]any{"state": "working"}, "turn": 1,
			"first_message": map[string]any{"sent": true, "turn": 1},
		}}})
		_ = os.Remove(filepath.Join(f.state, "review_never"))
		got := f.waitBackground(first)
		if got.code != 0 {
			t.Fatalf("review exited %d: %s", got.code, got.stderr)
		}
		wantField(t, f.header(id), "review", 1)
	})

	t.Run("a block at turn zero after delivery ends the review", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("review_never", true)
		f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{
			"address": "t10", "state": "live", "status": map[string]any{"state": "idle"}, "turn": 0,
			"first_message": map[string]any{"sent": true},
		}}})
		first := f.startBackground("review", id)
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			for _, call := range f.calls("hc.log") {
				if len(call) > 0 && call[0] == "wait" {
					goto blocked
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("no wait before the deadline")
	blocked:
		f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{
			"address": "t10", "state": "live", "status": map[string]any{"state": "blocked"}, "turn": 0,
			"first_message": map[string]any{"sent": true},
		}}})
		got := f.waitBackground(first)
		if got.code == 0 {
			t.Fatalf("review succeeded unexpectedly: %s", got.stdout)
		}
		wantIn(t, got.stderr, "ended without writing")
	})

	t.Run("an unavailable follow-up get does not record a draft", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("review_late", true)
		f.fact("get_fails_after_wait", true)
		f.fact("get_unavailable", true)
		f.fact("get.json", reviewerAt(map[string]any{"state": "live", "status": map[string]any{"state": "working"}, "first_message": map[string]any{"sent": true}}))
		wantIn(t, f.refused("review", id), "unavailable")
		if _, ok := f.header(id)["review"]; ok {
			t.Error("a round was recorded")
		}
	})

	t.Run("idle past an unreported delivery turn ends a reportless review", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("review_never", true)
		f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{
			"address": "t10", "state": "live", "status": map[string]any{"state": "working"}, "turn": 0,
			"first_message": map[string]any{"sent": true},
		}}})
		first := f.startBackground("review", id)
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			for _, call := range f.calls("hc.log") {
				if len(call) > 0 && call[0] == "wait" {
					goto finished
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("no wait before the deadline")
	finished:
		f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{
			"address": "t10", "state": "live", "status": map[string]any{"state": "idle"}, "turn": 1,
			"first_message": map[string]any{"sent": true},
		}}})
		got := f.waitBackground(first)
		if got.code == 0 {
			t.Fatalf("review succeeded without a report: %s", got.stdout)
		}
		wantIn(t, got.stderr, "ended without writing")
	})

	t.Run("a retry uses its own report file, not a refused attempt's", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(1, 0, 0)
		f.fact("review_never", true)
		f.fact("get.json", reviewerAt(map[string]any{"state": "live", "status": map[string]any{"state": "blocked"}, "turn": 1, "first_message": map[string]any{"sent": true}}))
		wantIn(t, f.refused("review", id), "without writing")
		_ = os.Remove(filepath.Join(f.state, "review_never"))
		firstPath, _ := os.ReadFile(filepath.Join(f.state, "report_path"))
		_ = os.Remove(filepath.Join(f.state, "get.json"))
		f.report(0, 0, 0)
		f.ok("review", id)
		secondPath, _ := os.ReadFile(filepath.Join(f.state, "report_path"))
		if string(firstPath) == string(secondPath) {
			t.Errorf("both attempts used %s", firstPath)
		}
		wantField(t, f.header(id), "blocking", 0)
	})

	t.Run("a failed label kills the reviewer", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(0, 0, 0)
		f.fact("label_fails", true)
		_ = f.refused("review", id)
		if !hasCall(f.calls("hc.log"), "kill", "t10") {
			t.Errorf("reviewer not killed: %v", f.calls("hc.log"))
		}
	})

	t.Run("a bare-shell agent is refused without sending its prompt", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id := f.addTask("Search box")
		f.fact("get.json", map[string]any{"state": "live", "pid": 1, "foreground": map[string]any{"pid": 1, "name": "bash"}, "first_message": map[string]any{"sent": false}})
		wantIn(t, f.refused("start", id), "first message was not sent")
		for _, call := range f.calls("hc.log") {
			if len(call) > 0 && call[0] == "send" {
				t.Errorf("prompt sent into a bare shell: %v", call)
			}
		}
	})

	t.Run("a header before the findings is not recorded until the turn ends", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(1, 0, 0)
		f.fact("review_header_then_body", true)
		f.ok("review", id)
		kept, err := os.ReadFile(filepath.Join(f.store, "spaces", "work", id+".review-1.md"))
		if err != nil {
			t.Fatal(err)
		}
		wantIn(t, string(kept), "Findings.")
		wantField(t, f.header(id), "blocking", 1)
	})

	t.Run("a report without counts records no round until reviewed records it", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, worktree := f.working("Search box")
		if err := os.WriteFile(filepath.Join(f.state, "review.md"), []byte("Looks fine.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		wantIn(t, f.refused("review", id), "no header of blocker, major and minor counts")
		if _, ok := f.header(id)["review"]; ok {
			t.Error("a round was recorded")
		}
		kept, err := os.ReadFile(filepath.Join(f.state, "report_path"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(string(kept), []byte("---\nblocker: 0\nmajor: 0\nminor: 0\n---\nLooks fine.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		f.ok("reviewed", id, "--report", string(kept))
		head := f.header(id)
		wantField(t, head, "review", 1)
		wantField(t, head, "reviewed_commit", f.head(worktree))
		f.ok("ready", id)
	})

	t.Run("past the rounds limit only --again reviews", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		f.writeConfig("---\nrounds: 1\n---\n")
		id, _ := f.working("Search box")
		f.report(1, 0, 0)
		f.ok("review", id)
		wantIn(t, f.refused("review", id), "only they pass --again")
		f.report(0, 0, 0)
		f.ok("review", id, "--again")
		wantField(t, f.header(id), "review", 2)
	})

	t.Run("the next round ends the last round's reviewer", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.working("Search box")
		f.report(1, 0, 0)
		f.ok("review", id)
		if hasCall(f.calls("hc.log"), "kill") {
			t.Fatal("the first round killed a terminal")
		}
		f.fact("ls.json", map[string]any{"terminals": []any{map[string]any{
			"address": "t10", "state": "live",
			"labels": map[string]any{"herdr.role": "reviewer", "herdr.task": id},
		}}})
		f.ok("review", id)
		if !hasCall(f.calls("hc.log"), "kill", "t10") {
			t.Errorf("no kill: %v", f.calls("hc.log"))
		}
	})

	t.Run("round 2 is ready and accepts", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, worktree := f.working("Search box")
		f.report(1, 0, 0)
		f.ok("review", id)
		f.commit(worktree, "fix.txt", "fixed\n")
		f.report(0, 0, 2)
		f.ok("review", id)
		f.ok("ready", id, "--summary", "A search box", "--proof", "art-1")
		head := f.header(id)
		wantField(t, head, "status", "ready")
		wantField(t, head, "summary", "A search box")
		wantField(t, head, "proof", "art-1")
		branchHead := f.head(worktree)
		f.ok("accept", id, "--yes")
		head = f.header(id)
		wantField(t, head, "status", "done")
		wantField(t, head, "merged", f.head(f.repo))
		f.gitAt(f.repo, "merge-base", "--is-ancestor", branchHead, "main")
		if exists(worktree) {
			t.Error("the worktree was kept")
		}
		if branches := f.gitAt(f.repo, "branch", "--list", fmt.Sprint(head["branch"])); branches != "" {
			t.Errorf("the branch was kept: %q", branches)
		}
	})
}

func TestAccept(t *testing.T) {
	t.Run("it asks first unless --yes", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.readyTask("Search box")
		got := f.shp("n\n", "accept", id)
		if got.code != 1 {
			t.Fatalf("exit %d: %s", got.code, got.stderr)
		}
		wantIn(t, got.stdout, "Merge "+id)
		wantIn(t, got.stderr, "was not accepted")
		wantField(t, f.header(id), "status", "ready")
		f.okIn("y\n", "accept", id)
		wantField(t, f.header(id), "status", "done")
	})

	t.Run("uncommitted changes in the worktree keep it ready", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, worktree := f.readyTask("Search box")
		if err := os.WriteFile(filepath.Join(worktree, "feature.txt"), []byte("edited\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		wantIn(t, f.refused("accept", id, "--yes"), "uncommitted changes")
		wantField(t, f.header(id), "status", "ready")
	})

	t.Run("an untracked file in the worktree keeps it ready", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, worktree := f.readyTask("Search box")
		if err := os.WriteFile(filepath.Join(worktree, "notes.txt"), []byte("stray\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		wantIn(t, f.refused("accept", id, "--yes"), "uncommitted changes")
		wantField(t, f.header(id), "status", "ready")
	})

	t.Run("a main checkout on another branch refuses", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.readyTask("Search box")
		f.gitAt(f.repo, "checkout", "-q", "-b", "elsewhere")
		wantIn(t, f.refused("accept", id, "--yes"), "is on elsewhere, not main")
		wantField(t, f.header(id), "status", "ready")
	})

	t.Run("a dirty main checkout refuses", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.readyTask("Search box")
		if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("edited\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		wantIn(t, f.refused("accept", id, "--yes"), "commit or stash them")
		wantField(t, f.header(id), "status", "ready")
	})

	t.Run("a conflict stays ready and names its files", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, worktree := f.working("Search box")
		f.commit(worktree, "README.md", "from the branch\n")
		f.report(0, 0, 0)
		f.ok("review", id)
		f.ok("ready", id)
		f.commit(f.repo, "README.md", "from main\n")
		wantIn(t, f.refused("accept", id, "--yes"), "conflicts with main in README.md")
		wantField(t, f.header(id), "status", "ready")
		if status := f.gitAt(f.repo, "status", "--porcelain"); status != "" {
			t.Errorf("the merge was not aborted: %q", status)
		}
		if !exists(worktree) {
			t.Error("the worktree went")
		}
	})

	t.Run("failing checks keep it ready with their output", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work", "--checks", `[["sh", "-c", "echo tests failed; exit 1"]]`)
		id, _ := f.readyTask("Search box")
		got := f.refused("accept", id, "--yes")
		wantIn(t, got, "check sh -c")
		wantIn(t, got, "tests failed")
		wantField(t, f.header(id), "status", "ready")
	})

	t.Run("a commit after the round returns it to working", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, worktree := f.readyTask("Search box")
		f.commit(worktree, "later.txt", "later\n")
		wantIn(t, f.refused("accept", id, "--yes"), "it is working again")
		wantField(t, f.header(id), "status", "working")
	})

	t.Run("a commit made during accept stops it", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work", "--checks", `[["sh", "-c", "echo late > late.txt && git add late.txt && git commit -qm late"]]`)
		id, _ := f.readyTask("Search box")
		main := f.head(f.repo)
		wantIn(t, f.refused("accept", id, "--yes"), "it is working again")
		wantField(t, f.header(id), "status", "working")
		if f.head(f.repo) != main {
			t.Error("main moved")
		}
	})

	t.Run("a task dropped during accept is not merged", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work", "--checks", fmt.Sprintf(`[[%q, "done", "WORK-1"]]`, shpBin))
		id, worktree := f.readyTask("Search box")
		main := f.head(f.repo)
		wantIn(t, f.refused("accept", id, "--yes"), "changed while it was being accepted (now done)")
		if f.head(f.repo) != main {
			t.Error("main moved")
		}
		if !exists(worktree) {
			t.Error("the worktree went")
		}
	})

	t.Run("a merge kills the task's terminals", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.readyTask("Search box")
		f.worker(id)
		f.ok("accept", id, "--yes")
		if !hasCall(f.calls("hc.log"), "kill", "t9") {
			t.Errorf("no kill: %v", f.calls("hc.log"))
		}
	})

	t.Run("accept from the task's Terminal tab does not kill itself", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, worktree := f.readyTask("Search box")
		f.fact("ls.json", map[string]any{"terminals": []any{
			map[string]any{"address": "t9", "state": "live", "labels": map[string]any{"herdr.role": "worker", "herdr.task": id}},
			map[string]any{"address": "t-Terminal", "state": "live", "labels": map[string]any{"herdr.task": id}},
		}})
		f.env = append(f.env, "HC_TERMINAL_ID=t-Terminal")
		f.ok("accept", id, "--yes")
		if !hasCall(f.calls("hc.log"), "kill", "t9") {
			t.Errorf("worker not killed: %v", f.calls("hc.log"))
		}
		if hasCall(f.calls("hc.log"), "kill", "t-Terminal") {
			t.Errorf("accept killed its own terminal: %v", f.calls("hc.log"))
		}
		wantField(t, f.header(id), "status", "done")
		if exists(worktree) {
			t.Error("cleanup stopped: the worktree was kept")
		}
	})
}

// prSpace is a pr-merge space whose repo pushes to a bare origin.
func (f *fixture) prSpace() string {
	f.t.Helper()
	origin := filepath.Join(f.root, "origin.git")
	f.gitAt(f.root, "init", "-q", "--bare", origin)
	f.gitAt(f.repo, "remote", "add", "origin", origin)
	f.makeSpace("work", "--merge", "pr")
	return origin
}

func TestPullRequest(t *testing.T) {
	t.Run("accept pushes, opens a pull request and sets merging", func(t *testing.T) {
		f := newFixture(t)
		origin := f.prSpace()
		id, worktree := f.readyTask("Search box")
		f.ok("accept", id, "--yes")
		head := f.header(id)
		wantField(t, head, "status", "merging")
		wantField(t, head, "pr", "https://github.com/example/app/pull/7")
		if got := strings.TrimSpace(f.gitAt(origin, "rev-parse", fmt.Sprint(head["branch"]))); got != f.head(worktree) {
			t.Errorf("origin has %s", got)
		}
		calls := f.calls("gh.log")
		var create []string
		for _, call := range calls {
			if call[1] == "create" {
				create = call
			}
		}
		wantIn(t, strings.Join(create, " "), "--base main")
		wantIn(t, strings.Join(create, " "), "It works")
		wantIn(t, strings.Join(create, " "), "Task: "+id)
		if !hasCall(calls, "pr", "merge", "--auto", "--squash") {
			t.Errorf("no auto merge: %v", calls)
		}
	})

	t.Run("an open pull request is reused", func(t *testing.T) {
		f := newFixture(t)
		f.prSpace()
		id, _ := f.readyTask("Search box")
		f.fact("gh_view.json", map[string]any{"url": "https://github.com/example/app/pull/3", "state": "OPEN"})
		f.ok("accept", id, "--yes")
		wantField(t, f.header(id), "pr", "https://github.com/example/app/pull/3")
		if hasCall(f.calls("gh.log"), "pr", "create") {
			t.Error("a second pull request was opened")
		}
	})

	t.Run("one accept per space", func(t *testing.T) {
		f := newFixture(t)
		f.prSpace()
		first, _ := f.readyTask("First")
		second, _ := f.readyTask("Second")
		f.ok("accept", first, "--yes")
		wantIn(t, f.refused("accept", second, "--yes"), first+" is merging")
	})

	tick := []struct {
		name   string
		view   map[string]any
		status string
		step   string
	}{
		{"a merged pull request is done", map[string]any{"state": "MERGED", "mergeCommit": map[string]any{"oid": "abc1234"}}, "done", ""},
		{"a closed pull request is ready again", map[string]any{"state": "CLOSED"}, "ready", "its pull request was closed; accept again for a new one"},
		{"a conflicting pull request is ready again", map[string]any{"state": "OPEN", "mergeable": "CONFLICTING"}, "ready", "its pull request conflicts with main; reopen, merge main into its branch, commit and review again"},
		{"a pending pull request stays merging", map[string]any{"state": "OPEN", "mergeable": "MERGEABLE", "mergeStateStatus": "BLOCKED"}, "merging", ""},
	}
	for _, c := range tick {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.prSpace()
			id, worktree := f.readyTask("Search box")
			f.ok("accept", id, "--yes")
			f.fact("gh_view.json", c.view)
			f.ok("tick")
			head := f.header(id)
			wantField(t, head, "status", c.status)
			if c.step != "" {
				wantField(t, head, "step", c.step)
			}
			if c.status == "done" {
				wantField(t, head, "merged", "abc1234")
				if exists(worktree) {
					t.Error("the worktree was kept")
				}
			}
		})
	}

	t.Run("tick merges a green pull request GitHub would not auto-merge", func(t *testing.T) {
		f := newFixture(t)
		f.prSpace()
		f.fact("gh_merge_fails", true)
		id, _ := f.readyTask("Search box")
		f.ok("accept", id, "--yes")
		if err := os.Remove(filepath.Join(f.state, "gh_merge_fails")); err != nil {
			t.Fatal(err)
		}
		f.fact("gh_view.json", map[string]any{"state": "OPEN", "mergeable": "MERGEABLE", "mergeStateStatus": "CLEAN"})
		f.ok("tick")
		calls := f.calls("gh.log")
		reviewed := fmt.Sprint(f.header(id)["reviewed_commit"])
		if !hasCall(calls[len(calls)-1:], "pr", "merge", "--squash", "--match-head-commit", reviewed, "https://github.com/example/app/pull/7") {
			t.Errorf("no merge with head commit match: %v", calls)
		}
	})
}

func TestDoneAndReopen(t *testing.T) {
	t.Run("done keeps the branch and worktree and kills terminals", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, worktree := f.working("Search box")
		f.worker(id)
		f.ok("done", id)
		wantField(t, f.header(id), "status", "done")
		if !exists(worktree) {
			t.Error("the worktree went")
		}
		if !hasCall(f.calls("hc.log"), "kill", "t9") {
			t.Errorf("no kill: %v", f.calls("hc.log"))
		}
		wantIn(t, f.refused("done", id), "done already")
	})

	t.Run("a merging task is not dropped", func(t *testing.T) {
		f := newFixture(t)
		f.prSpace()
		id, _ := f.readyTask("Search box")
		f.ok("accept", id, "--yes")
		wantIn(t, f.refused("done", id), "is merging")
	})

	t.Run("reopen with no live worker holds the task as todo", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.readyTask("Search box")
		f.ok("reopen", id)
		head := f.header(id)
		wantField(t, head, "status", "todo")
		wantField(t, head, "reviewed_commit", nil)
		f.ok("start", id)
		wantField(t, f.header(id), "status", "working")
	})

	t.Run("reopen with a live worker sends it back to work", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, _ := f.readyTask("Search box")
		f.worker(id)
		f.ok("reopen", id)
		head := f.header(id)
		wantField(t, head, "status", "working")
		wantField(t, head, "reviewed_commit", nil)
		wantIn(t, f.refused("ready", id), "round 1 of "+id+" is stale")
	})

	t.Run("reopen refuses a ready task with uncommitted changes", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, worktree := f.readyTask("Search box")
		if err := os.WriteFile(filepath.Join(worktree, "feature.txt"), []byte("edited\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		wantIn(t, f.refused("reopen", id), "uncommitted changes")
		wantField(t, f.header(id), "status", "ready")
	})

	t.Run("reopen reuses a done task's worktree", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, worktree := f.working("Search box")
		branch := fmt.Sprint(f.header(id)["branch"])
		f.ok("done", id)
		f.ok("reopen", id)
		head := f.header(id)
		wantField(t, head, "status", "working")
		wantField(t, head, "branch", branch)
		if got := f.worktree(id); got != worktree {
			t.Errorf("worktree %s", got)
		}
		if countLaunches(f.calls("app.log")) != 2 {
			t.Errorf("launches: %v", f.calls("app.log"))
		}
	})

	t.Run("reopen puts a done task's branch back in a worktree", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, worktree := f.working("Search box")
		f.ok("done", id)
		f.gitAt(f.repo, "worktree", "remove", worktree)
		f.ok("reopen", id)
		if strings.TrimSpace(f.gitAt(worktree, "log", "-1", "--format=%s")) != "change feature.txt" {
			t.Error("the branch's commit is missing")
		}
	})

	t.Run("reopen recovers a done task's worktree deleted by hand", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, worktree := f.working("Search box")
		f.ok("done", id)
		if err := os.RemoveAll(worktree); err != nil {
			t.Fatal(err)
		}
		f.ok("reopen", id)
		if !exists(filepath.Join(worktree, "feature.txt")) {
			t.Error("the branch's work is missing")
		}
	})

	t.Run("reopen starts a merged task fresh from the base", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		id, worktree := f.readyTask("Search box")
		branch := fmt.Sprint(f.header(id)["branch"])
		f.ok("accept", id, "--yes")
		f.ok("reopen", id)
		head := f.header(id)
		wantField(t, head, "status", "working")
		wantField(t, head, "branch", branch+"-2")
		if got := f.worktree(id); got != worktree+"-2" {
			t.Errorf("worktree %s", got)
		}
		if got, want := f.head(worktree+"-2"), f.head(f.repo); got != want {
			t.Errorf("fresh worktree on %s, want %s", got, want)
		}

		f.commit(worktree+"-2", "again.txt", "again\n")
		f.ok("review", id)
		f.ok("ready", id)
		f.ok("accept", id, "--yes")
		f.ok("reopen", id)
		wantField(t, f.header(id), "branch", branch+"-2")
	})
}

func TestSHP12Fixes(t *testing.T) {
	t.Run("tick fast-forwards local base after a PR merge", func(t *testing.T) {
		f := newFixture(t)
		origin := f.prSpace()
		id, _ := f.readyTask("Search box")
		f.ok("accept", id, "--yes")
		// Advance origin/main only, from a separate clone.
		f.gitAt(f.repo, "push", "-q", "origin", "main")
		clone := filepath.Join(f.root, "elsewhere")
		f.gitAt(f.root, "clone", "-q", origin, clone)
		f.gitAt(clone, "checkout", "-q", "main")
		f.commit(clone, "upstream.txt", "upstream\n")
		f.gitAt(clone, "push", "-q", "origin", "main")
		want := f.head(clone)
		if f.head(f.repo) == want {
			t.Fatal("local main already advanced")
		}
		f.fact("gh_view.json", map[string]any{"state": "MERGED", "mergeCommit": map[string]any{"oid": "abc1234"}})
		f.ok("tick")
		wantField(t, f.header(id), "status", "done")
		if got := f.head(f.repo); got != want {
			t.Errorf("local main %s, want origin %s", got, want)
		}
	})

	t.Run("followMerge refuses a head past reviewed_commit", func(t *testing.T) {
		f := newFixture(t)
		f.prSpace()
		id, worktree := f.readyTask("Search box")
		f.ok("accept", id, "--yes")
		f.fact("gh_view.json", map[string]any{"state": "OPEN", "mergeable": "MERGEABLE", "mergeStateStatus": "CLEAN", "headRefOid": "deadbeef"})
		_ = worktree
		f.ok("tick")
		head := f.header(id)
		wantField(t, head, "status", "ready")
		wantIn(t, fmt.Sprint(head["step"]), "past its last review round")
	})

	t.Run("cleanUp removes a worktree whose checks left an untracked file", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work", "--checks", `[["sh", "-c", "touch stray.txt"]]`)
		id, worktree := f.readyTask("Search box")
		f.ok("accept", id, "--yes")
		wantField(t, f.header(id), "status", "done")
		if exists(worktree) {
			t.Error("worktree kept despite untracked check artifact")
		}
	})

	t.Run("check artifacts with the same basename in different subdirectories are both moved", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work", "--checks", `[["sh", "-c", "mkdir -p a b && echo A > a/out.txt && echo B > b/out.txt"]]`)
		id, worktree := f.readyTask("Search box")
		f.ok("accept", id, "--yes")
		wantField(t, f.header(id), "status", "done")
		if exists(worktree) {
			t.Error("worktree kept despite check artifacts")
		}
		// Find the artifact directory (sibling of the worktree).
		parent := filepath.Dir(worktree)
		matches, err := filepath.Glob(filepath.Join(parent, ".shp-artifacts-*"))
		if err != nil || len(matches) == 0 {
			t.Fatalf("no artifact directory found next to %s", worktree)
		}
		artifactDir := matches[0]
		for _, tc := range []struct{ path, want string }{{"a/out.txt", "A\n"}, {"b/out.txt", "B\n"}} {
			data, err := os.ReadFile(filepath.Join(artifactDir, tc.path))
			if err != nil {
				t.Errorf("artifact %s missing: %v", tc.path, err)
				continue
			}
			if string(data) != tc.want {
				t.Errorf("artifact %s = %q, want %q", tc.path, string(data), tc.want)
			}
		}
	})

	t.Run("a user file added while waiting on the PR survives cleanup", func(t *testing.T) {
		f := newFixture(t)
		f.prSpace()
		id, worktree := f.readyTask("Search box")
		f.ok("accept", id, "--yes")
		// A user adds a file while the PR is open.
		userFile := filepath.Join(worktree, "user-notes.txt")
		if err := os.WriteFile(userFile, []byte("my notes"), 0o644); err != nil {
			t.Fatal(err)
		}
		// The PR merges on GitHub.
		f.fact("gh_view.json", map[string]any{"state": "MERGED", "mergeCommit": map[string]any{"oid": "abc1234"}})
		f.ok("tick")
		wantField(t, f.header(id), "status", "done")
		// The worktree is kept because of the user's untracked file.
		if !exists(worktree) {
			t.Error("worktree removed despite user file")
		}
		if !exists(userFile) {
			t.Error("user file was deleted")
		}
	})

	t.Run("bad merge value in a space file is refused", func(t *testing.T) {
		f := newFixture(t)
		f.makeSpace("work")
		path := filepath.Join(f.store, "spaces", "work.md")
		data, _ := os.ReadFile(path)
		if err := os.WriteFile(path, []byte(strings.Replace(string(data), "merge: local", "merge: PR", 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		wantIn(t, f.refused("add", "Nope"), "merge")
	})

	t.Run("queued on a folder space is refused", func(t *testing.T) {
		f := newFixture(t)
		f.shepherdr(map[string]any{"home": f.homeProject()}, roleSettings)
		f.ok("import")
		wantIn(t, f.refused("add", "queued folder task", "--space", "home", "--status", "queued"), "folder")
	})
}
