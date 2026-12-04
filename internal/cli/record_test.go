package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdapterWorkspaceAndFailOpen(t *testing.T) {
	f := isolated(t)
	f.repo()
	root := f.dir
	file := filepath.Join(root, "example")
	if err := os.WriteFile(file, []byte("one\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f.git("add", "example")
	f.git("commit", "-m", "base")
	f.app.WithWorkDir(f.home)
	record := func(model string) {
		t.Helper()
		data, err := json.Marshal(map[string]any{"file_path": "example", "model": model, "workspace_roots": []string{root}})
		if err != nil {
			t.Fatal(err)
		}
		f.app.WithStdin(bytes.NewReader(data))
		if got := f.run(0, "record", "--adapter", "cursor"); got != "{}\n" {
			t.Fatalf("protocol %q", got)
		}
	}
	record("m")
	if _, err := os.Stat(filepath.Join(root, ".git", "lamel")); !os.IsNotExist(err) {
		t.Fatalf("disabled repo tracking: %v", err)
	}
	f.git("config", "lamel.enabled", "broken")
	record("m")
	if !strings.Contains(f.diag.String(), "warning") {
		t.Fatal("missing config warning")
	}
	f.git("config", "lamel.enabled", "true")
	f.app.WithWorkDir(root)
	f.run(1, "record", "--kind", "human", "--file", ".git/config")
	f.app.WithWorkDir(f.home)
	t.Setenv("CURSOR_MODEL", "")
	record("")
	if _, err := os.Stat(filepath.Join(root, ".git", "lamel")); !os.IsNotExist(err) {
		t.Fatalf("skipped event tracked: %v", err)
	}
	if err := os.WriteFile(file, []byte("two\n"), 0600); err != nil {
		t.Fatal(err)
	}
	record("editor")
	if f.diag.Len() != 0 {
		t.Fatal(f.diag.String())
	}
	f.git("add", "example")
	f.git("commit", "-m", "edit")
	f.app.WithWorkDir(root)
	f.run(0, "hook", "post-commit")
	if got := f.run(0, "blame", "example"); !strings.Contains(got, "ai:cursor/editor") {
		t.Fatal(got)
	}
	f.app.WithStdin(strings.NewReader("malformed"))
	f.run(0, "hook", "post-rewrite", "amend")
	if f.diag.Len() == 0 {
		t.Fatal("missing malformed rewrite warning")
	}
	f.run(0, "hook", "pre-push", "missing")
	if f.diag.Len() == 0 {
		t.Fatal("missing pre-push warning")
	}
}

func TestPrivateKeyRedaction(t *testing.T) {
	f := isolated(t)
	fake := "AGE-SECRET-KEY-" + strings.Repeat("X", 60)
	f.run(2, fake)
	if strings.Contains(f.diag.String(), fake) {
		t.Fatal("unredacted diagnostic")
	}
	f.app.WithWorkDir(f.home)
	v := f.run(0, "keys", "init", "--file", fake, "--json")
	if strings.Contains(v, fake) || !json.Valid([]byte(v)) {
		t.Fatal("invalid public output")
	}
}
