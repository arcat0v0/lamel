package gitcli_test

import (
	"bytes"
	"errors"
	"github.com/arcat0v0/lamel/internal/gitcli"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func testRepo(t *testing.T) *gitcli.Repo {
	t.Helper()
	home := t.TempDir()
	var env []string
	for _, item := range os.Environ() {
		key, _, _ := strings.Cut(strings.ToUpper(item), "=")
		if !strings.HasPrefix(key, "GIT_") && key != "HOME" && key != "USERPROFILE" && key != "XDG_CONFIG_HOME" {
			env = append(env, item)
		}
	}
	env = append(env, "HOME="+home, "USERPROFILE="+home, "XDG_CONFIG_HOME="+home, "GIT_CONFIG_GLOBAL="+filepath.Join(home, "gitconfig"), "GIT_CONFIG_NOSYSTEM=1")
	r := gitcli.NewRepo(t.TempDir(), &gitcli.ExecRunner{Env: env})
	git(t, r, "init")
	git(t, r, "config", "user.name", "Test Author")
	git(t, r, "config", "user.email", "test@example.org")
	git(t, r, "config", "core.autocrlf", "false")
	return r
}

func git(t *testing.T, r *gitcli.Repo, args ...string) string {
	t.Helper()
	out, _, err := r.Runner().Run(t.Context(), r.Dir(), nil, args...)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestHistoryAndWorktrees(t *testing.T) {
	r := testRepo(t)
	ctx := t.Context()
	old := "old 文.txt"
	name := "new 文.txt"
	check(t, os.WriteFile(filepath.Join(r.Dir(), old), []byte("alpha\nbeta\n"), 0600))
	git(t, r, "add", "--", old)
	git(t, r, "commit", "-m", "first")
	root, err := r.HeadSHA(ctx)
	check(t, err)
	git(t, r, "mv", "--", old, name)
	git(t, r, "commit", "-m", "move")
	head, err := r.HeadSHA(ctx)
	check(t, err)
	meta, err := r.CommitMeta(ctx, head)
	check(t, err)
	if meta.SHA != head || meta.Subject != "move" || meta.AuthorName != "Test Author" || meta.AuthorEmail != "test@example.org" || meta.AuthorTime.IsZero() {
		t.Fatal(meta)
	}
	changes, err := r.DiffTreeNameStatus(ctx, root)
	check(t, err)
	if !reflect.DeepEqual(changes, []gitcli.FileChange{{Status: "A", Path: old}}) {
		t.Fatal(changes)
	}
	changes, err = r.DiffNameStatus(ctx, root, head)
	check(t, err)
	if !reflect.DeepEqual(changes, []gitcli.FileChange{{Status: "R", Path: name, OldPath: old}}) {
		t.Fatal(changes)
	}
	log, err := r.LogFollow(ctx, head, name)
	check(t, err)
	if len(log) != 2 || log[0].ParentSHA != root || log[0].PrevPath != old || log[0].Path != name || log[0].Status != "R" || log[1].Path != old || log[1].ParentSHA != "" || log[1].Subject != "first" {
		t.Fatal(log)
	}
	lines, err := r.BlamePorcelain(ctx, "HEAD", name, true)
	check(t, err)
	if len(lines) != 2 || lines[1].CommitSHA != root || lines[1].OrigPath != old || lines[1].OrigLine != 2 || lines[1].FinalLine != 2 || lines[1].Content != "beta" || lines[1].AuthorEmail != meta.AuthorEmail || lines[1].AuthorTime.IsZero() {
		t.Fatal(lines)
	}
	got, ok, err := r.ShowFileAtRev(ctx, root, old)
	check(t, err)
	if !ok || string(got) != "alpha\nbeta\n" {
		t.Fatal(got, ok)
	}
	revs, err := r.RevList(ctx, "HEAD")
	check(t, err)
	if !reflect.DeepEqual(revs, []string{root, head}) {
		t.Fatal(revs)
	}
	link := filepath.Join(t.TempDir(), "linked")
	git(t, r, "worktree", "add", "--detach", link, head)
	linked := gitcli.NewRepo(link, r.Runner())
	common, err := linked.CommonGitDir(ctx)
	check(t, err)
	dir, err := linked.GitDir(ctx)
	check(t, err)
	main, err := r.GitDir(ctx)
	check(t, err)
	top, err := linked.TopLevel(ctx)
	check(t, err)
	sameDirectory := func(a, b string) bool {
		first, err := os.Stat(a)
		check(t, err)
		second, err := os.Stat(b)
		check(t, err)
		return os.SameFile(first, second)
	}
	if !sameDirectory(common, main) || sameDirectory(dir, common) || !filepath.IsAbs(dir) || !sameDirectory(top, link) {
		t.Fatal(common, main, dir, top, link)
	}
}

func TestNoteObjectsAndRemote(t *testing.T) {
	r := testRepo(t)
	ctx := t.Context()
	git(t, r, "commit", "--allow-empty", "-m", "first")
	head := git(t, r, "rev-parse", "HEAD")
	ref := "refs/notes/sample"
	_, ok, err := r.ReadNote(ctx, ref, head)
	check(t, err)
	if ok {
		t.Fatal("unexpected note")
	}
	check(t, r.RemoveNote(ctx, ref, head))
	data := []byte{0, 255, '\r', '\n', 1}
	check(t, r.WriteNote(ctx, ref, head, data))
	got, ok, err := r.ReadNote(ctx, ref, head)
	check(t, err)
	if !ok || !bytes.Equal(got, data) {
		t.Fatal(got, ok)
	}
	notes, err := r.ListNotes(ctx, ref)
	check(t, err)
	if notes[head] == "" {
		t.Fatal(notes)
	}
	tip := git(t, r, "rev-parse", ref)
	check(t, r.WriteNotesTree(ctx, ref, []string{tip, "", tip}, notes, "build"))
	ps, err := r.CommitParents(ctx, ref)
	check(t, err)
	if !reflect.DeepEqual(ps, []string{tip}) {
		t.Fatal(ps)
	}
	bare := filepath.Join(t.TempDir(), "remote.git")
	git(t, r, "init", "--bare", bare)
	git(t, r, "remote", "add", "origin", bare)
	exists, err := r.RemoteExists(ctx, "origin")
	check(t, err)
	if !exists {
		t.Fatal("missing remote")
	}
	check(t, r.Push(ctx, "origin", ref+":"+ref))
	check(t, r.DeleteRef(ctx, ref))
	check(t, r.Fetch(ctx, "origin", ref+":"+ref))
	got, ok, err = r.ReadNote(ctx, ref, head)
	check(t, err)
	if !ok || !bytes.Equal(got, data) {
		t.Fatal(got, ok)
	}
	check(t, r.WriteNotesTree(ctx, ref, nil, nil, "empty"))
	notes, err = r.ListNotes(ctx, ref)
	check(t, err)
	if len(notes) != 0 {
		t.Fatal(notes)
	}
	_, _, err = r.Runner().Run(ctx, r.Dir(), nil, "rev-parse", "--verify", "missing")
	var cmdErr *gitcli.CommandError
	if !errors.As(err, &cmdErr) || cmdErr.ExitCode == 0 || cmdErr.Stderr == "" || errors.Unwrap(cmdErr) == nil {
		t.Fatal(err)
	}
}
