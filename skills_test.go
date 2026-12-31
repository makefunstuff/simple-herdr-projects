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
			targets := []string{
				filepath.Join(home, ".agents", "skills", name, "SKILL.md"),
				filepath.Join(home, ".claude", "skills", name, "SKILL.md"),
				filepath.Join(home, ".agents", "skills", name, "SKILL.md"),
			}
			for _, target := range targets {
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
			for _, want := range []string{"$ARGUMENTS", "~/.agents/skills/" + name + "/SKILL.md", "argument-hint:"} {
				if !strings.Contains(string(adapter), want) {
					t.Errorf("Pi adapter %s lacks %q", name, want)
				}
			}
			if got := strings.ReplaceAll(string(adapter), "$ARGUMENTS", "WORK-3"); strings.Contains(got, "$ARGUMENTS") || !strings.Contains(got, "WORK-3") {
				t.Errorf("Pi adapter %s did not forward arguments", name)
			}
		}

		// Repeat install is a no-op and reports identical.
		before := snapshotSkills(t, home)
		out, code = installSkills(t, home)
		if code != 0 || !strings.Contains(out, "same "+filepath.Join(home, ".claude", "skills", "coordinator-mode", "SKILL.md")) {
			t.Fatalf("repeat install exited %d:\n%s", code, out)
		}
		if after := snapshotSkills(t, home); after != before {
			t.Errorf("repeat install changed files")
		}
	})

	t.Run("warns on conflicting customization, keeps it without --force, and check writes nothing", func(t *testing.T) {
		home := t.TempDir()
		installSkills(t, home)
		custom := filepath.Join(home, ".claude", "skills", "reviewer-mode", "SKILL.md")
		if err := os.WriteFile(custom, []byte("my custom reviewer\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, code := installSkills(t, home, "--check"); code == 0 || !strings.Contains(out, "would update "+custom) {
			t.Errorf("--check exited %d:\n%s", code, out)
		}
		if got, _ := os.ReadFile(custom); string(got) != "my custom reviewer\n" {
			t.Errorf("--check wrote to %s", custom)
		}
		out, code := installSkills(t, home)
		if code == 0 || !strings.Contains(out, "conflict: kept "+custom) {
			t.Fatalf("conflict install exited %d:\n%s", code, out)
		}
		if got, _ := os.ReadFile(custom); string(got) != "my custom reviewer\n" {
			t.Errorf("conflict overwrote the customization: %q", got)
		}
		// Other missing files were still installed after a conflict.
		if _, err := os.Stat(filepath.Join(home, ".pi", "agent", "prompts", "reviewer-mode.md")); err != nil {
			t.Errorf("install stopped at the conflict: %v", err)
		}
		if out, code := installSkills(t, home, "--force"); code != 0 || !strings.Contains(out, "updated "+custom) {
			t.Fatalf("--force install exited %d:\n%s", code, out)
		}
		src, _ := os.ReadFile(filepath.Join("skills", "reviewer-mode", "SKILL.md"))
		if got, _ := os.ReadFile(custom); string(got) != string(src) {
			t.Errorf("--force did not update %s", custom)
		}
	})

	t.Run("removal removes only our files and keeps unrelated skills", func(t *testing.T) {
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
		// Drop the customized copy, then finish removing the empty folder.
		if err := os.Remove(custom); err != nil {
			t.Fatal(err)
		}
		if out, code := installSkills(t, home, "--remove"); code != 0 {
			t.Fatalf("second remove exited %d:\n%s", code, out)
		}
		for _, name := range names {
			for _, path := range []string{
				filepath.Join(home, ".agents", "skills", name, "SKILL.md"),
				filepath.Join(home, ".claude", "skills", name, "SKILL.md"),
				filepath.Join(home, ".pi", "agent", "prompts", name+".md"),
			} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Errorf("%s was not removed", path)
				}
			}
			if _, err := os.Stat(filepath.Join(home, ".agents", "skills", name)); !os.IsNotExist(err) {
				t.Errorf("empty skill folder for %s was not removed", name)
			}
		}
		if got, err := os.ReadFile(other); err != nil || string(got) != "mine\n" {
			t.Errorf("removal touched an unrelated skill: %v %q", err, got)
		}
	})

	t.Run("skills carry the role rules, invocation examples and no machine paths", func(t *testing.T) {
		wants := map[string][]string{
			"coordinator-mode": {"/coordinator-mode work", "Never write or edit code", "Only the person accepts", "shp say", "shp list --space"},
			"implementer-mode": {"/implementer-mode WORK-3", "Never self-review", "Never accept, merge", "shp status", "shp ask", "shp review", "shp ready", "Only the person accepts"},
			"reviewer-mode":    {"/reviewer-mode WORK-3", "blocker: <n>", "major: <n>", "minor: <n>", "Never edit files", "self-review", "/tmp/report.md"},
			"shp-project-init": {"/shp-project-init", "--expect-folder", "--worker", "--reviewer", "--coordinator", "do not start any tasks", "global config", "folder-only"},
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
	t.Run("refuses to write through a symlinked destination or parent", func(t *testing.T) {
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
		if out, code := installSkills(t, home, "--force"); code == 0 || !strings.Contains(out, "symlink") {
			t.Fatalf("--force through symlink exited %d:\n%s", code, out)
		}
		if got, _ := os.ReadFile(target); string(got) != "outside\n" {
			t.Errorf("--force wrote through the symlink: %q", got)
		}

		// A symlinked skill directory must not receive new files either.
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
		if out, code := installSkills(t, home, "--force"); code == 0 || !strings.Contains(out, "directory") {
			t.Fatalf("--force over directory exited %d:\n%s", code, out)
		}
		if out, code := installSkills(t, home, "--remove"); code == 0 || !strings.Contains(out, "conflict: kept "+dir) {
			t.Fatalf("remove over directory exited %d:\n%s", code, out)
		}
	})

	t.Run("remove keeps a symlinked destination and its target", func(t *testing.T) {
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
		out, code := installSkills(t, home, "--remove", "--force")
		if code == 0 || !strings.Contains(out, "conflict: kept "+link) {
			t.Fatalf("remove symlink exited %d:\n%s", code, out)
		}
		if got, err := os.ReadFile(target); err != nil || string(got) != "outside\n" {
			t.Errorf("remove touched the symlink target: %v %q", err, got)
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
