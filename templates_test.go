package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGuides(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".config", "herdr-core", "templates")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("worker", "---\nname: worker\ncommand: claude\n---\nWork {{id}} in {{space}}.\n")
	r, err := loadRole("worker", true)
	if err != nil {
		t.Fatal(err)
	}
	got := fillGuide(r.body, "{{id}}", "APP-1", "{{space}}", "work")
	if got != "Work APP-1 in work.\n" {
		t.Errorf("the edited worker guide is %q", got)
	}
	if err := os.Remove(filepath.Join(dir, "worker.md")); err != nil {
		t.Fatal(err)
	}
	if r, err := loadRole("worker", false); err != nil || r.body != workerGuide {
		t.Error("a missing guide file did not fall back to the embedded guide")
	}

	write("assistant", "---\nname: assistant\ncommand: claude\n---\nGeneric guide.\n")
	r, err = loadRole("assistant", false)
	if err != nil {
		t.Fatal(err)
	}
	prompt := coordinatorPrompt("home", header{fields: []field{{"folder", "~"}}}, "~/.herdr/simple/spaces/home.md", r.body)
	for _, want := range []string{"Generic guide.", "Read the space file ~/.herdr/simple/spaces/home.md"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the Assistant prompt lacks %q:\n%s", want, prompt)
		}
	}
}
