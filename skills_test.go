package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func installSkills(t *testing.T, home string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{"scripts/install-skills.sh"}, args...)...)
	cmd.Env = append(os.Environ(), "HOME="+home)
	out, err := cmd.CombinedOutput()
	code := 0
	if exitErr, ok := err.(*exec.ExitError); ok {
		code = exitErr.ExitCode()
	} else if err != nil {
		t.Fatalf("install-skills.sh: %v", err)
	}
	return string(out), code
}

func TestInstallSkills(t *testing.T) {
	names := []string{"coordinator-mode", "implementer-mode", "reviewer-mode", "shp-project-init"}
	arguments := map[string]string{
		"coordinator-mode": "work",
		"implementer-mode": "WORK-3",
		"reviewer-mode":    "WORK-3 /tmp/report.md",
		"shp-project-init": "~/work/app",
	}

	t.Run("installs all four skills for all five harnesses and repeats safely", func(t *testing.T) {
		home := t.TempDir()
		out, code := installSkills(t, home)
		if code != 0 || strings.Contains(out, "conflict") {
			t.Fatalf("install exited %d:\n%s", code, out)
		}
		for _, name := range names {
			src, err := os.ReadFile(filepath.Join("skills", name, "SKILL.md"))
			if err != nil {
				t.Fatal(err)
			}
			text := string(src)
			for _, want := range []string{"name: " + name + "\n", "description: "} {
				if !strings.Contains(text, want) {
					t.Errorf("%s SKILL.md lacks %q", name, want)
				}
			}
			for _, bad := range []string{"disable-model-invocation", "user-invocable"} {
				if strings.Contains(text, bad) {
					t.Errorf("%s SKILL.md carries nonportable frontmatter %q", name, bad)
				}
			}
			for _, target := range []string{
				filepath.Join(home, ".agents", "skills", name, "SKILL.md"),
				filepath.Join(home, ".claude", "skills", name, "SKILL.md"),
			} {
				info, err := os.Lstat(target)
				if err != nil {
					t.Fatalf("%s: %v", target, err)
				}
				if info.Mode()&os.ModeSymlink != 0 {
					t.Errorf("%s is a symlink; installed files must be copies", target)
				}
				got, err := os.ReadFile(target)
				if err != nil || string(got) != text {
					t.Errorf("%s does not match its source", target)
				}
			}
			adapterPath := filepath.Join(home, ".pi", "agent", "prompts", name+".md")
			adapter, err := os.ReadFile(adapterPath)
			if err != nil {
				t.Fatalf("%s: %v", adapterPath, err)
			}
			own := "~/.agents/skills/" + name + "/SKILL.md"
			front, body, ok := strings.Cut(string(adapter), "\n---\n")
			if !strings.HasPrefix(front, "---\n") || !ok {
				t.Fatalf("Pi adapter %s has no clear frontmatter/body split", name)
			}
			if !strings.Contains(front, "argument-hint:") || !strings.Contains(body, "$ARGUMENTS") || !strings.Contains(body, own) {
				t.Errorf("Pi adapter %s must put the skill path and $ARGUMENTS in its prompt body", name)
			}
			// Each adapter forwards its role's arguments (space, task/report, folder)
			// to its own skill from the prompt body, including the empty invocation.
			for _, arg := range []string{arguments[name], ""} {
				got := strings.ReplaceAll(body, "$ARGUMENTS", arg)
				if strings.Contains(got, "$ARGUMENTS") || !strings.Contains(got, own) {
					t.Errorf("Pi adapter %s does not forward %q to %s", name, arg, own)
				}
				if arg != "" && !strings.Contains(got, arg) {
					t.Errorf("Pi adapter %s dropped its arguments %q", name, arg)
				}
				for _, other := range names {
					if other != name && strings.Contains(got, other) {
						t.Errorf("Pi adapter %s mentions %s", name, other)
					}
				}
			}
		}

		// Previewing removal writes nothing.
		before := snapshotSkills(t, home)
		out, code = installSkills(t, home, "--remove", "--check")
		if code == 0 || !strings.Contains(out, "would remove "+filepath.Join(home, ".agents", "skills", "coordinator-mode", "SKILL.md")) {
			t.Fatalf("remove preview exited %d:\n%s", code, out)
		}
		if after := snapshotSkills(t, home); after != before {
			t.Errorf("remove preview changed files")
		}

		// Repeat install is a no-op and reports identical.
		before = snapshotSkills(t, home)
		out, code = installSkills(t, home)
		if code != 0 || !strings.Contains(out, "same "+filepath.Join(home, ".claude", "skills", "coordinator-mode", "SKILL.md")) {
			t.Fatalf("repeat install exited %d:\n%s", code, out)
		}
		if after := snapshotSkills(t, home); after != before {
			t.Errorf("repeat install changed files")
		}
	})

	t.Run("keeps a conflicting customization, and a manual move aside lets it update", func(t *testing.T) {
		home := t.TempDir()
		installSkills(t, home)
		custom := filepath.Join(home, ".claude", "skills", "reviewer-mode", "SKILL.md")
		if err := os.WriteFile(custom, []byte("my custom reviewer\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, code := installSkills(t, home, "--check"); code == 0 || !strings.Contains(out, "conflict: "+custom+" differs") {
			t.Errorf("--check exited %d:\n%s", code, out)
		}
		if got, _ := os.ReadFile(custom); string(got) != "my custom reviewer\n" {
			t.Errorf("--check wrote to %s", custom)
		}
		// Make one missing prompt to check that a conflict does not stop other files.
		prompt := filepath.Join(home, ".pi", "agent", "prompts", "reviewer-mode.md")
		if err := os.Remove(prompt); err != nil {
			t.Fatal(err)
		}
		out, code := installSkills(t, home)
		if code == 0 || !strings.Contains(out, "conflict: kept "+custom) {
			t.Fatalf("conflict install exited %d:\n%s", code, out)
		}
		if got, _ := os.ReadFile(custom); string(got) != "my custom reviewer\n" {
			t.Errorf("conflict overwrote the customization: %q", got)
		}
		if _, err := os.Stat(prompt); err != nil {
			t.Errorf("install stopped at the conflict: %v", err)
		}
		if out, code := installSkills(t, home, "--force"); code != 2 || !strings.Contains(out, "unknown option") {
			t.Fatalf("--force is gone: exited %d:\n%s", code, out)
		}
		// Compare, move the conflict aside, and reinstall: the backup stays.
		backup := custom + ".bak"
		if err := os.Rename(custom, backup); err != nil {
			t.Fatal(err)
		}
		if out, code := installSkills(t, home); code != 0 || !strings.Contains(out, "installed "+custom) {
			t.Fatalf("reinstall after moving aside exited %d:\n%s", code, out)
		}
		src, _ := os.ReadFile(filepath.Join("skills", "reviewer-mode", "SKILL.md"))
		if got, _ := os.ReadFile(custom); string(got) != string(src) {
			t.Errorf("reinstall did not install %s", custom)
		}
		if got, _ := os.ReadFile(backup); string(got) != "my custom reviewer\n" {
			t.Errorf("backup lost: %q", got)
		}
	})

	t.Run("removal removes only unmodified files and keeps unrelated skills", func(t *testing.T) {
		home := t.TempDir()
		installSkills(t, home)
		other := filepath.Join(home, ".agents", "skills", "other-skill", "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(other), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(other, []byte("mine\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		custom := filepath.Join(home, ".agents", "skills", "reviewer-mode", "SKILL.md")
		if err := os.WriteFile(custom, []byte("customized\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		out, code := installSkills(t, home, "--remove")
		if code == 0 || !strings.Contains(out, "conflict: kept "+custom) || !strings.Contains(out, "removed "+filepath.Join(home, ".pi", "agent", "prompts", "reviewer-mode.md")) {
			t.Fatalf("remove with customization exited %d:\n%s", code, out)
		}
		if got, _ := os.ReadFile(custom); string(got) != "customized\n" {
			t.Errorf("remove clobbered a customization: %q", got)
		}
		for _, name := range names {
			for _, path := range []string{
				filepath.Join(home, ".agents", "skills", name, "SKILL.md"),
				filepath.Join(home, ".claude", "skills", name, "SKILL.md"),
				filepath.Join(home, ".pi", "agent", "prompts", name+".md"),
			} {
				if path == custom {
					continue
				}
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Errorf("%s was not removed", path)
				}
			}
			if name == "reviewer-mode" {
				// The customization was kept, so its folder remains.
				if _, err := os.Stat(filepath.Join(home, ".agents", "skills", name)); err != nil {
					t.Errorf("customized skill folder was removed: %v", err)
				}
				continue
			}
			if _, err := os.Stat(filepath.Join(home, ".agents", "skills", name)); !os.IsNotExist(err) {
				t.Errorf("empty skill folder for %s was not removed", name)
			}
		}
		if got, _ := os.ReadFile(custom); string(got) != "customized\n" {
			t.Errorf("customized copy changed: %q", got)
		}
		if got, err := os.ReadFile(other); err != nil || string(got) != "mine\n" {
			t.Errorf("removal touched an unrelated skill: %v %q", err, got)
		}
	})

	t.Run("skills carry the role rules, invocation examples and no machine paths", func(t *testing.T) {
		wants := map[string][]string{
			"coordinator-mode": {"/coordinator-mode work", "Never write or edit code", "Only the person accepts", "shp say", "shp list --space", "folder-only", "pwd -P", "git-common-dir", "rev-parse --show-toplevel", "disagree"},
			"implementer-mode": {"/implementer-mode WORK-3", "Never self-review", "Never accept, merge", "shp status", "shp ask", "shp review", "shp ready", "Only the person accepts", "herdr.role=worker", "sole live terminal", "shp say", "PAUSED:", "STOPPED:", "git-common-dir", "checkout root"},
			"reviewer-mode":    {"/reviewer-mode WORK-3", "blocker: <n>", "major: <n>", "minor: <n>", "Never edit files", "self-review", "/tmp/report.md", "git status --porcelain --untracked-files=normal", "pinned", "named commit", "--commit", "person or the shp review prompt", "git-common-dir", "checkout"},
			"shp-project-init": {"/shp-project-init", "--expect-folder", "--worker", "--reviewer", "--coordinator", "do not start any tasks", "global config", "folder-only", "worktree", "--model", "explicit path", "shp space --help", "path-format=absolute", "common dir", "git-common-dir", "worktree list --porcelain"},
		}
		for name, lists := range wants {
			data, err := os.ReadFile(filepath.Join("skills", name, "SKILL.md"))
			if err != nil {
				t.Fatal(err)
			}
			text := string(data)
			for _, want := range lists {
				if !strings.Contains(text, want) {
					t.Errorf("%s skill lacks %q", name, want)
				}
			}
			for _, bad := range []string{"/home/", "/Users/", "192.168.", "TODO"} {
				if strings.Contains(text, bad) {
					t.Errorf("%s skill carries %q", name, bad)
				}
			}
		}
	})
}

func TestInstallSkillsSafety(t *testing.T) {
	t.Run("refuses a symlinked destination or parent and skips its Pi prompt", func(t *testing.T) {
		home := t.TempDir()
		outside := t.TempDir()
		target := filepath.Join(outside, "target.md")
		if err := os.WriteFile(target, []byte("outside\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(home, ".claude", "skills", "coordinator-mode", "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		out, code := installSkills(t, home)
		if code == 0 || !strings.Contains(out, "conflict: kept "+link) || !strings.Contains(out, "symlink") {
			t.Fatalf("install through symlink exited %d:\n%s", code, out)
		}
		if got, _ := os.ReadFile(target); string(got) != "outside\n" {
			t.Errorf("install wrote through the symlink: %q", got)
		}
		// Shared skill did install, so its Pi prompt is fine for this case.
		if _, err := os.Stat(filepath.Join(home, ".pi", "agent", "prompts", "coordinator-mode.md")); err != nil {
			t.Errorf("prompt missing when shared skill was installed: %v", err)
		}

		// A symlinked shared skill directory must receive no files and no Pi prompt.
		home2 := t.TempDir()
		dirTarget := filepath.Join(t.TempDir(), "outside-dir")
		if err := os.MkdirAll(dirTarget, 0o755); err != nil {
			t.Fatal(err)
		}
		dirLink := filepath.Join(home2, ".agents", "skills", "shp-project-init")
		if err := os.MkdirAll(filepath.Dir(dirLink), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(dirTarget, dirLink); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		out, code = installSkills(t, home2)
		if code == 0 || !strings.Contains(out, "conflict: kept "+filepath.Join(dirLink, "SKILL.md")) {
			t.Fatalf("install into symlinked dir exited %d:\n%s", code, out)
		}
		if _, err := os.Stat(filepath.Join(dirTarget, "SKILL.md")); !os.IsNotExist(err) {
			t.Errorf("install wrote into the symlinked directory")
		}
		if _, err := os.Stat(filepath.Join(home2, ".pi", "agent", "prompts", "shp-project-init.md")); !os.IsNotExist(err) {
			t.Errorf("Pi prompt installed without its shared skill")
		}
	})

	t.Run("never installs a Pi prompt whose shared skill is a customization", func(t *testing.T) {
		home := t.TempDir()
		shared := filepath.Join(home, ".agents", "skills", "reviewer-mode", "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(shared), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(shared, []byte("my custom shared skill\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		out, code := installSkills(t, home)
		if code == 0 || !strings.Contains(out, "conflict: kept "+shared) || !strings.Contains(out, "skipped "+filepath.Join(home, ".pi", "agent", "prompts", "reviewer-mode.md")) {
			t.Fatalf("install with custom shared skill exited %d:\n%s", code, out)
		}
		if got, _ := os.ReadFile(shared); string(got) != "my custom shared skill\n" {
			t.Errorf("shared customization changed: %q", got)
		}
		if _, err := os.Stat(filepath.Join(home, ".pi", "agent", "prompts", "reviewer-mode.md")); !os.IsNotExist(err) {
			t.Errorf("Pi prompt points at a custom shared skill")
		}
		// Other roles still installed their prompts.
		if _, err := os.Stat(filepath.Join(home, ".pi", "agent", "prompts", "implementer-mode.md")); err != nil {
			t.Errorf("other prompts were skipped: %v", err)
		}
	})

	t.Run("never treats a directory at a destination as a regular file", func(t *testing.T) {
		home := t.TempDir()
		dir := filepath.Join(home, ".agents", "skills", "reviewer-mode", "SKILL.md")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		out, code := installSkills(t, home)
		if code == 0 || !strings.Contains(out, "conflict: kept "+dir) || !strings.Contains(out, "directory") {
			t.Fatalf("install over directory exited %d:\n%s", code, out)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("directory destination was removed: %v", err)
		}
		if out, code := installSkills(t, home, "--remove"); code == 0 || !strings.Contains(out, "conflict: kept "+dir) {
			t.Fatalf("remove over directory exited %d:\n%s", code, out)
		}
	})

	t.Run("refuses empty or relative HOME for install and remove", func(t *testing.T) {
		dir := t.TempDir()
		script, err := filepath.Abs(filepath.Join("scripts", "install-skills.sh"))
		if err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{}, {"--remove"}} {
			for _, home := range []string{"", "relative-home"} {
				cmd := exec.Command("sh", append([]string{script}, args...)...)
				cmd.Env = append(os.Environ(), "HOME="+home)
				cmd.Dir = dir
				out, err := cmd.CombinedOutput()
				if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 2 || !strings.Contains(string(out), "HOME must be an absolute path") {
					t.Errorf("HOME=%q args=%v: code=%v out=%s", home, args, err, out)
				}
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "relative-home")); !os.IsNotExist(err) {
			t.Errorf("relative HOME wrote inside the working directory")
		}
	})

	t.Run("remove leaves pre-existing empty skill folders alone when no file existed", func(t *testing.T) {
		home := t.TempDir()
		emptyAgent := filepath.Join(home, ".agents", "skills", "coordinator-mode")
		emptyClaude := filepath.Join(home, ".claude", "skills", "coordinator-mode")
		for _, dir := range []string{emptyAgent, emptyClaude} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		out, code := installSkills(t, home, "--remove")
		if code != 0 || strings.Contains(out, "removed") {
			t.Fatalf("remove before install exited %d:\n%s", code, out)
		}
		for _, dir := range []string{emptyAgent, emptyClaude} {
			if _, err := os.Stat(dir); err != nil {
				t.Errorf("pre-existing empty folder was removed: %v", err)
			}
		}
	})

	t.Run("reports a blocked parent and skips its Pi prompt", func(t *testing.T) {
		home := t.TempDir()
		if err := os.MkdirAll(filepath.Join(home, ".agents"), 0o755); err != nil {
			t.Fatal(err)
		}
		// A regular file where the skills directory should be makes mkdir and cp fail.
		if err := os.WriteFile(filepath.Join(home, ".agents", "skills"), []byte("blocked\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		shared := filepath.Join(home, ".agents", "skills", "coordinator-mode", "SKILL.md")
		out, code := installSkills(t, home, "--check")
		if code == 0 || !strings.Contains(out, "parent path is not a directory") || strings.Contains(out, "would install "+shared) {
			t.Fatalf("blocked parent check exited %d:\n%s", code, out)
		}
		out, code = installSkills(t, home)
		if code == 0 || !strings.Contains(out, "conflict: kept "+shared) || !strings.Contains(out, "parent path is not a directory") {
			t.Fatalf("blocked parent install exited %d:\n%s", code, out)
		}
		if strings.Contains(out, "installed "+shared) {
			t.Errorf("failed write was reported as installed: %s", out)
		}
		if _, err := os.Stat(filepath.Join(home, ".pi", "agent", "prompts", "coordinator-mode.md")); !os.IsNotExist(err) {
			t.Errorf("Pi prompt installed despite failed shared skill")
		}
	})

	t.Run("remove keeps a symlinked destination, its target and linked external folders", func(t *testing.T) {
		home := t.TempDir()
		outside := t.TempDir()
		target := filepath.Join(outside, "target.md")
		if err := os.WriteFile(target, []byte("outside\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(home, ".pi", "agent", "prompts", "reviewer-mode.md")
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		out, code := installSkills(t, home, "--remove")
		if code == 0 || !strings.Contains(out, "conflict: kept "+link) {
			t.Fatalf("remove symlink exited %d:\n%s", code, out)
		}
		if got, err := os.ReadFile(target); err != nil || string(got) != "outside\n" {
			t.Errorf("remove touched the symlink target: %v %q", err, got)
		}

		// A linked parent must not have empty folders removed from outside HOME.
		home2 := t.TempDir()
		external := filepath.Join(t.TempDir(), "external-skills")
		emptyDir := filepath.Join(external, "coordinator-mode")
		if err := os.MkdirAll(emptyDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(home2, ".agents"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(external, filepath.Join(home2, ".agents", "skills")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		out, code = installSkills(t, home2, "--remove")
		if code == 0 || !strings.Contains(out, "conflict: kept "+filepath.Join(home2, ".agents", "skills", "coordinator-mode", "SKILL.md")) {
			t.Fatalf("remove through linked parent exited %d:\n%s", code, out)
		}
		if _, err := os.Stat(emptyDir); err != nil {
			t.Errorf("remove deleted an external empty folder: %v", err)
		}
	})
}

func snapshotSkills(t *testing.T, home string) string {
	t.Helper()
	var out strings.Builder
	err := filepath.Walk(home, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out.WriteString(path + "\n" + string(data) + "\n")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out.String()
}
