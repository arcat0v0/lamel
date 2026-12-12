package hook

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcat0v0/lamel/internal/config"
	"github.com/arcat0v0/lamel/internal/gitcli"
	"github.com/arcat0v0/lamel/internal/worktree"
)

func TestMain(m *testing.M) {
	if len(os.Args) >= 3 && os.Args[1] == "hook" {
		manager := NewManager(gitcli.NewRepo(".", nil), nil, nil, nil, nil)
		ctx := context.Background()
		switch os.Args[2] {
		case HookPostCommit:
			os.Exit(manager.RunPostCommit(ctx, os.Stderr))
		case HookPostRewrite:
			os.Exit(manager.RunPostRewrite(ctx, os.Args[3], os.Stdin, os.Stderr))
		case HookPrePush:
			os.Exit(manager.RunPrePush(ctx, os.Args[3], os.Stderr))
		}
	}
	os.Exit(m.Run())
}

func samePath(t *testing.T, a, b string) bool {
	t.Helper()
	if strings.EqualFold(filepath.Clean(a), filepath.Clean(b)) {
		return true
	}
	if fa, err := os.Stat(a); err == nil {
		if fb, err := os.Stat(b); err == nil {
			return os.SameFile(fa, fb)
		}
	}
	ra, ea := filepath.EvalSymlinks(a)
	rb, eb := filepath.EvalSymlinks(b)
	return ea == nil && eb == nil && strings.EqualFold(ra, rb)
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func repository(t *testing.T) (*gitcli.Repo, *Manager) {
	t.Helper()
	dir := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("LAMEL_BIN", "")
	git(t, dir, "init", "-b", "main")
	git(t, dir, "config", "user.name", "Test")
	git(t, dir, "config", "user.email", "test@example.invalid")
	repo := gitcli.NewRepo(dir, nil)
	return repo, NewManager(repo, nil, nil, nil, nil)
}

func TestHookLifecycle(t *testing.T) {
	repo, m := repository(t)
	dir := repo.Dir()
	ctx := t.Context()
	bin, err := os.Executable()
	check(t, err)
	t.Setenv("LAMEL_BIN", filepath.ToSlash(bin))
	results, err := m.Install(ctx, "")
	check(t, err)
	for _, result := range results {
		if result.Action != "created" {
			t.Fatal(results)
		}
	}
	git(t, dir, "commit", "--allow-empty", "-m", "initial")
	linked := filepath.Join(t.TempDir(), "linked")
	git(t, dir, "worktree", "add", "--detach", linked)
	linkedDir, err := NewManager(gitcli.NewRepo(linked, nil), nil, nil, nil, nil).HooksDir(ctx)
	check(t, err)
	if !samePath(t, linkedDir, filepath.Join(dir, ".git", "hooks")) {
		t.Fatal(linkedDir)
	}
	check(t, config.NewStore(repo).SetEnabled(ctx, true))
	check(t, os.WriteFile(filepath.Join(dir, "file"), []byte("tracked\n"), 0644))
	actor := worktree.FileState{}.Actors["human"]
	actor.Kind = "human"
	check(t, worktree.NewTracker(repo).RecordPost(ctx, "file", actor, nil))
	git(t, dir, "add", "file")
	git(t, dir, "commit", "-m", "tracked")
	note := git(t, dir, "notes", "--ref=lamel", "show", "HEAD")
	git(t, dir, "config", "notes.rewrite.amend", "false")
	git(t, dir, "commit", "--amend", "-m", "rewritten")
	if got := git(t, dir, "notes", "--ref=lamel", "show", "HEAD"); got != note || !strings.Contains(note, "human") {
		t.Fatal(got)
	}
	remote := t.TempDir()
	git(t, remote, "init", "--bare")
	git(t, dir, "remote", "add", "origin", remote)
	git(t, dir, "push", "origin", "main")
	if got := git(t, remote, "notes", "--ref=lamel", "show", "main"); got != note {
		t.Fatal(got)
	}
	git(t, dir, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "offline"))
	git(t, dir, "remote", "set-url", "--push", "origin", remote)
	git(t, dir, "commit", "--allow-empty", "-m", "next")
	if out := git(t, dir, "push", "origin", "main"); !strings.Contains(out, "lamel: warning: pre-push:") {
		t.Fatal(out)
	}
	git(t, dir, "config", "lamel.enabled", "broken")
	if out := git(t, dir, "commit", "--allow-empty", "-m", "broken"); !strings.Contains(out, "lamel: warning: post-commit:") {
		t.Fatal(out)
	}
	if out := git(t, dir, "push", "origin", "main"); !strings.Contains(out, "lamel: warning: pre-push:") {
		t.Fatal(out)
	}
}

func TestPreserveUneditableHooks(t *testing.T) {
	for _, original := range []string{
		"#!/usr/bin/env python3\nprint('custom')\n",
		"\x7fELF\x00binary",
		"#!/bin/sh\n" + BlockStart + "\ncustom\n",
		"#!/bin/sh\n" + BlockEnd + "\n",
	} {
		path := filepath.Join(t.TempDir(), HookPostCommit)
		check(t, os.WriteFile(path, []byte(original), 0755))
		if _, err := installHook(path, HookPostCommit, "lamel"); err == nil {
			t.Errorf("installed into %q", original)
		}
		data, err := os.ReadFile(path)
		check(t, err)
		if string(data) != original {
			t.Errorf("changed %q", original)
		}
	}
}

func pathWithoutLamel() string {
	var kept []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		if hasBinary(dir, "lamel") || hasBinary(dir, "lamel.exe") {
			continue
		}
		kept = append(kept, dir)
	}
	return strings.Join(kept, string(os.PathListSeparator))
}

func hasBinary(dir, name string) bool {
	info, err := os.Stat(filepath.Join(dir, name))
	return err == nil && !info.IsDir()
}

func TestChaining(t *testing.T) {
	gitPath, err := exec.LookPath("git")
	check(t, err)
	repo, m := repository(t)
	t.Setenv("PATH", pathWithoutLamel())
	dir := repo.Dir()
	git(t, dir, "config", "core.hooksPath", "custom hooks")
	hooks := filepath.Join(dir, "custom hooks")
	check(t, os.Mkdir(hooks, 0755))
	fallback := filepath.Join(dir, "tool's path")
	check(t, os.WriteFile(fallback, []byte("#!/bin/sh\necho \"$@\"\nexit 3\n"), 0755))
	path := filepath.Join(hooks, HookPrePush)
	for _, tc := range []struct {
		script  string
		invoked bool
		code    int
	}{
		{"echo custom\nexit 0\n# tail", true, 0}, {"echo custom\nexit 17\n", false, 17}, {"echo custom\nfalse\nexit $?\n", false, 1}, {"echo custom\nfalse", false, 1}, {"echo custom", true, 0},
	} {
		check(t, os.WriteFile(path, []byte("#!/bin/sh\n"+tc.script), 0755))
		results, err := m.Install(t.Context(), fallback)
		check(t, err)
		if results[2].Action != "chained" || !samePath(t, results[2].Path, path) {
			t.Fatal(results)
		}
		results, err = m.Install(t.Context(), fallback)
		check(t, err)
		for _, r := range results {
			if r.Action != "unchanged" {
				t.Fatal(results)
			}
		}
		cmd := exec.Command(gitPath, "hook", "run", HookPrePush, "--", "one", "two")
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if (err != nil) != (tc.code != 0) || cmd.ProcessState.ExitCode() != tc.code || !strings.Contains(string(out), "custom") || strings.Contains(string(out), "hook pre-push one two") != tc.invoked {
			t.Fatalf("%q: %s (%v)", tc.script, out, err)
		}
	}
	results, err := m.Install(t.Context(), fallback+"2")
	check(t, err)
	for _, r := range results {
		if r.Action != "updated" {
			t.Fatal(results)
		}
	}
}

func TestRewriteDiagnostics(t *testing.T) {
	repo, m := repository(t)
	var out bytes.Buffer
	run := func(input string) string {
		out.Reset()
		if code := m.RunPostRewrite(t.Context(), "amend", strings.NewReader(input), &out); code != 0 {
			t.Fatal(code)
		}
		return out.String()
	}
	if got := run("invalid"); got != "" {
		t.Fatal(got)
	}
	check(t, config.NewStore(repo).SetEnabled(t.Context(), true))
	if got := run(""); got != "" {
		t.Fatal(got)
	}
	if got := run("invalid"); !strings.HasPrefix(got, "lamel: warning: post-rewrite:") {
		t.Fatal(got)
	}
	if code := m.RunPrePush(t.Context(), "", &out); code != 0 || !strings.Contains(out.String(), "origin") {
		t.Fatal(out.String())
	}
}

func TestEnsureDefaultHooks(t *testing.T) {
	_, m := repository(t)
	ctx := t.Context()

	installed, _, custom, err := m.Status(ctx)
	check(t, err)
	if installed || custom {
		t.Fatalf("initial status: installed=%v custom=%v", installed, custom)
	}

	res, err := m.EnsureDefaultHooks(ctx, "lamel")
	check(t, err)
	if !res.Installed || res.Skipped || res.Custom || len(res.Results) != 3 {
		t.Fatalf("first auto-install: %+v", res)
	}

	res, err = m.EnsureDefaultHooks(ctx, "lamel")
	check(t, err)
	if !res.Installed || res.Skipped || len(res.Results) != 0 {
		t.Fatalf("second auto-install should be no-op: %+v", res)
	}

	installed, _, custom, err = m.Status(ctx)
	check(t, err)
	if !installed || custom {
		t.Fatalf("installed status: installed=%v custom=%v", installed, custom)
	}

	customRepo, customMgr := repository(t)
	huskyDir := filepath.Join(customRepo.Dir(), ".husky")
	check(t, os.MkdirAll(huskyDir, 0755))
	git(t, customRepo.Dir(), "config", "core.hooksPath", ".husky")

	res, err = customMgr.EnsureDefaultHooks(ctx, "lamel")
	check(t, err)
	if res.Installed || !res.Skipped || !res.Custom {
		t.Fatalf("custom hooksPath should be skipped: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(huskyDir, HookPostCommit)); !os.IsNotExist(err) {
		t.Fatalf("custom hooksPath should not be modified: %v", err)
	}
	if status := git(t, customRepo.Dir(), "status", "--porcelain"); status != "" {
		t.Fatalf("working tree should stay clean, got %q", status)
	}

	_, err = customMgr.Install(ctx, "lamel")
	check(t, err)
	res, err = customMgr.EnsureDefaultHooks(ctx, "lamel")
	check(t, err)
	if !res.Installed || res.Skipped || !res.Custom {
		t.Fatalf("already-installed custom hooksPath should report installed: %+v", res)
	}
}
