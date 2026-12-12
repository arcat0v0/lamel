package cli_test

import (
	"bytes"
	"encoding/json"
	"github.com/arcat0v0/lamel/internal/cli"
	"github.com/arcat0v0/lamel/internal/crypto"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type fixture struct {
	t         *testing.T
	dir, home string
	app       *cli.App
	out, diag bytes.Buffer
}

func isolated(t *testing.T) *fixture {
	f := &fixture{t: t, dir: t.TempDir(), home: t.TempDir()}
	for k, v := range map[string]string{"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": filepath.Join(f.home, "gitconfig"), "HOME": f.home, "USERPROFILE": f.home, "LAMEL_AGE_KEY": "", "LAMEL_AGE_KEY_FILE": ""} {
		t.Setenv(k, v)
	}
	f.app = cli.NewApp("test", &f.out, &f.diag).WithWorkDir(f.dir).WithHomeDir(f.home)
	return f
}

func (f *fixture) git(args ...string) string {
	f.t.Helper()
	c := exec.Command("git", args...)
	c.Dir = f.dir
	data, e := c.CombinedOutput()
	if e != nil {
		f.t.Fatalf("git %v: %v: %s", args, e, data)
	}
	return strings.TrimSpace(string(data))
}

func (f *fixture) repo() {
	f.git("init", "-b", "main")
	f.git("config", "user.name", "Tester")
	f.git("config", "user.email", "test@example.com")
}

func (f *fixture) run(code int, args ...string) string {
	f.t.Helper()
	f.out.Reset()
	f.diag.Reset()
	if got := f.app.Run(args); got != code {
		f.t.Fatalf("%v: exit %d want %d; stderr=%s", args, got, code, f.diag.String())
	}
	if code != 0 && f.diag.Len() == 0 {
		f.t.Fatalf("%v: missing diagnostic", args)
	}
	return f.out.String()
}

func (f *fixture) json(args ...string) map[string]any {
	f.t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(f.run(0, append(args, "--json")...)), &v); err != nil {
		f.t.Fatal(err)
	}
	return v
}

func TestProtocolAndArguments(t *testing.T) {
	f := isolated(t)
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"record", "--adapter", "no-such"}, 2},
		{[]string{"record", "--kind", "ai", "--file", "x"}, 2},
		{[]string{"record", "--kind", "human"}, 2},
		{[]string{"record", "--kind", "human", "--file", "a"}, 1},
		{[]string{"history", "a", "4:1"}, 2},
		{[]string{"ci", "merge", "--base", "HEAD"}, 2},
		{[]string{"init"}, 1},
		{[]string{"keys", "add", "invalid"}, 2},
	} {
		f.run(tc.code, tc.args...)
	}
	for _, name := range []string{"gemini-cli", "codex-cli", "cursor", "claude-code", "antigravity"} {
		f.app.WithStdin(strings.NewReader("bad"))
		want := "{}\n"
		if name == "antigravity" {
			want = "{\"decision\":\"allow\"}\n"
		}
		if got := f.run(0, "record", "--adapter", name, "--phase", "pre"); got != want || f.diag.Len() == 0 {
			t.Fatalf("%s: %q %q", name, got, f.diag.String())
		}
	}
	f.app.WithStdin(strings.NewReader(`{"file_path":"x","model":"test"}`))
	if got := f.run(0, "record", "--adapter", "cursor"); got != "{}\n" || f.diag.Len() != 0 {
		t.Fatalf("outside repo: %q %q", got, f.diag.String())
	}
	f.run(0, "hook", "post-commit")
}

func TestSetupAndKeys(t *testing.T) {
	f := isolated(t)
	var changes []map[string]any
	if err := json.Unmarshal([]byte(f.run(0, "setup", "--agent", "cursor,claude-code", "--agent", "gemini-cli", "--dry-run", "--json")), &changes); err != nil || len(changes) != 3 {
		t.Fatalf("changes %v %v", changes, err)
	}
	if got := f.run(0, "setup", "--agent", "cursor"); !strings.Contains(got, "hooks.json") {
		t.Fatal(got)
	}
	path := filepath.Join(f.home, "second")
	f.json("keys", "init", "--file", path)
	f.run(1, "keys", "init", "--file", path)
	second, err := crypto.PublicKeyFromIdentityFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f.repo()
	f.run(1, "init", "--encrypt")
	f.json("init", "--generate-key", "--encrypt")
	f.json("init", "--generate-key", "--encrypt")
	first, err := crypto.PublicKeyFromIdentityFile(crypto.DefaultIdentityPath(f.home))
	if err != nil {
		t.Fatal(err)
	}
	f.json("keys", "add", second, "--label", "two")
	if got := f.run(0, "keys", "list"); !strings.Contains(got, "two") || !strings.Contains(got, first) {
		t.Fatal(got)
	}
	f.json("keys", "remove", second)
	f.run(1, "keys", "remove", first)
	f.json("keys", "remove", first, "--disable-encryption")
	if got := f.json("keys", "list")["encryption"]; got != "none" {
		t.Fatal(got)
	}
}

func TestAttributionWorkflow(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "lamel.exe")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/lamel").CombinedOutput(); err != nil {
		t.Fatalf("build %s %v", out, err)
	}
	f := isolated(t)
	f.repo()
	remote := t.TempDir()
	f.git("init", "--bare", remote)
	f.git("remote", "add", "origin", remote)
	f.app.WithExecutable(bin)
	t.Setenv("LAMEL_BIN", bin)
	f.git("commit", "--allow-empty", "-m", "base")
	base := f.git("rev-parse", "HEAD")
	f.json("init", "--generate-key", "--encrypt")
	if specs := f.git("config", "--get-all", "remote.origin.fetch"); !strings.Contains(specs, "refs/notes/lamel-config") {
		t.Fatal(specs)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "a"), []byte("line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f.json("record", "--file", "a", "--agent", "writer", "--model", "m", "--kind", "ai")
	f.git("add", "a")
	f.git("commit", "-m", "tracked")
	if got := f.run(0, "blame", "a", "--rev", "HEAD"); !strings.Contains(got, "ai:writer/m") || !strings.Contains(got, "1L") {
		t.Fatal(got)
	}
	f.json("blame", "--no-ignore-ws", "a")
	if got := f.run(0, "history", "a", "1:1"); !strings.Contains(got, "tracked") {
		t.Fatal(got)
	}
	f.json("history", "a", "1")
	second := filepath.Join(f.home, "reader")
	f.app.WithWorkDir(f.home)
	key := f.json("keys", "init", "--file", second)["public_key"].(string)
	f.app.WithWorkDir(f.dir)
	t.Setenv("LAMEL_AGE_KEY_FILE", second)
	f.run(1, "blame", "a")
	t.Setenv("LAMEL_AGE_KEY_FILE", "")
	f.json("keys", "add", key)
	t.Setenv("LAMEL_AGE_KEY_FILE", second)
	f.json("blame", "a")
	f.json("keys", "remove", key)
	f.run(1, "blame", "a")
	t.Setenv("LAMEL_AGE_KEY_FILE", "")
	if v := f.json("ci", "merge", "--base", base, "--head", "HEAD", "--merged", "HEAD", "--no-push"); v["commits_processed"] != float64(1) {
		t.Fatal(v)
	}
	f.run(1, "blame", "a", "--rev", "missing")
	f.run(1, "sync", "--remote", "missing")
	f.run(0, "sync", "--remote", "missing", "--best-effort")
	if f.diag.Len() == 0 {
		t.Fatal("missing warning")
	}
	f.json("sync", "--remote", "missing", "--best-effort")
	if res := f.json("sync"); res["pushed"] != true {
		t.Fatal(res)
	}
	if got := f.git("--git-dir", remote, "rev-parse", "refs/notes/lamel"); got != f.git("rev-parse", "refs/notes/lamel") {
		t.Fatal("remote notes differ")
	}
	f.git("update-ref", "refs/notes/lamel-config", "HEAD")
	if res := f.json("sync", "--best-effort"); res["warnings"] == nil {
		t.Fatal("missing config warning")
	}
}

func TestEnableDisableStatusAndAutoHooks(t *testing.T) {
	f := isolated(t)
	st := f.json("status")
	if st["enabled"] != false || st["source"] != "default" || st["in_repo"] != false {
		t.Fatalf("initial outside status: %v", st)
	}
	f.run(1, "enable")
	f.run(1, "disable")

	en := f.json("enable", "--global")
	if en["scope"] != "global" || en["enabled"] != true {
		t.Fatalf("enable --global: %v", en)
	}
	st = f.json("status")
	if st["enabled"] != true || st["source"] != "global" || st["in_repo"] != false {
		t.Fatalf("outside enabled status: %v", st)
	}

	f.repo()
	st = f.json("status")
	if st["enabled"] != true || st["source"] != "global" || st["in_repo"] != true || st["hooks_installed"] != false {
		t.Fatalf("uninitialized repo status: %v", st)
	}

	file := filepath.Join(f.dir, "app.go")
	if err := os.WriteFile(file, []byte("package main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f.git("add", "app.go")
	f.git("commit", "-m", "base")
	if err := os.WriteFile(file, []byte("package main\nfunc main() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{"file_path": "app.go", "model": "gpt-5.4", "workspace_roots": []string{f.dir}})
	if err != nil {
		t.Fatal(err)
	}
	f.app.WithStdin(bytes.NewReader(payload))
	if got := f.run(0, "record", "--adapter", "cursor"); got != "{}\n" || f.diag.Len() != 0 {
		t.Fatalf("auto-hook record: out=%q diag=%q", got, f.diag.String())
	}
	for _, name := range []string{"post-commit", "post-rewrite", "pre-push"} {
		data, err := os.ReadFile(filepath.Join(f.dir, ".git", "hooks", name))
		if err != nil || !strings.Contains(string(data), "lamel hook") {
			t.Fatalf("missing auto-installed hook %s: %v", name, err)
		}
	}
	st = f.json("status")
	if st["hooks_installed"] != true {
		t.Fatalf("expected hooks_installed=true: %v", st)
	}
	f.git("add", "app.go")
	f.git("commit", "-m", "ai change")
	f.run(0, "hook", "post-commit")
	if got := f.run(0, "blame", "app.go"); !strings.Contains(got, "ai:cursor/gpt-5.4") {
		t.Fatalf("blame after auto-hook: %s", got)
	}

	dis := f.json("disable")
	if dis["scope"] != "local" || dis["enabled"] != false {
		t.Fatalf("local disable: %v", dis)
	}
	st = f.json("status")
	if st["enabled"] != false || st["source"] != "local" {
		t.Fatalf("local disabled status: %v", st)
	}
	if err := os.WriteFile(file, []byte("package main\nfunc main() {}\n// ignored\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f.app.WithStdin(bytes.NewReader(payload))
	f.run(0, "record", "--adapter", "cursor")
	if _, err := os.Stat(filepath.Join(f.dir, ".git", "lamel", "files")); !os.IsNotExist(err) {
		entries, _ := os.ReadDir(filepath.Join(f.dir, ".git", "lamel", "files"))
		if len(entries) > 0 {
			t.Fatalf("locally disabled repo should not record files: %v", entries)
		}
	}

	customDir := t.TempDir()
	f.dir = customDir
	f.app.WithWorkDir(customDir)
	f.repo()
	husky := filepath.Join(customDir, ".husky")
	if err := os.MkdirAll(husky, 0755); err != nil {
		t.Fatal(err)
	}
	f.git("config", "core.hooksPath", ".husky")
	customFile := filepath.Join(customDir, "main.go")
	if err := os.WriteFile(customFile, []byte("package main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f.git("add", "main.go")
	f.git("commit", "-m", "base")
	if err := os.WriteFile(customFile, []byte("package main\nvar x = 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	customPayload, err := json.Marshal(map[string]any{"file_path": "main.go", "model": "gpt-5.4", "workspace_roots": []string{customDir}})
	if err != nil {
		t.Fatal(err)
	}
	f.app.WithStdin(bytes.NewReader(customPayload))
	if got := f.run(0, "record", "--adapter", "cursor"); got != "{}\n" {
		t.Fatalf("custom hooksPath record: %q", got)
	}
	if !strings.Contains(f.diag.String(), "core.hooksPath") {
		t.Fatalf("expected custom hooksPath warning once, got %q", f.diag.String())
	}
	if _, err := os.Stat(filepath.Join(husky, "post-commit")); !os.IsNotExist(err) {
		t.Fatalf("custom hooksPath should remain untouched: %v", err)
	}
	f.app.WithStdin(bytes.NewReader(customPayload))
	f.run(0, "record", "--adapter", "cursor")
	if strings.Contains(f.diag.String(), "core.hooksPath") {
		t.Fatalf("custom hooksPath warning should not repeat, got %q", f.diag.String())
	}

	disGlobal := f.json("disable", "--global")
	if disGlobal["scope"] != "global" || disGlobal["enabled"] != false {
		t.Fatalf("disable --global: %v", disGlobal)
	}
	freshDir := t.TempDir()
	f.dir = freshDir
	f.app.WithWorkDir(freshDir)
	f.repo()
	st = f.json("status")
	if st["enabled"] != false || st["source"] != "global" {
		t.Fatalf("fresh repo after global disable: %v", st)
	}
	enLocal := f.json("enable")
	if enLocal["scope"] != "local" || enLocal["enabled"] != true {
		t.Fatalf("local enable: %v", enLocal)
	}
	st = f.json("status")
	if st["enabled"] != true || st["source"] != "local" || st["hooks_installed"] != true {
		t.Fatalf("fresh repo after local enable: %v", st)
	}
}
