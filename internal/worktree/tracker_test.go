package worktree

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	a "github.com/arcat0v0/lamel/internal/attribution"
	"github.com/arcat0v0/lamel/internal/gitcli"
)

var ai = a.Actor{Kind: a.KindAI, Agent: "demo", Model: "one"}
var human = a.Actor{Kind: a.KindHuman}
var unknown = a.Actor{Kind: a.KindUnknown}

type fixture struct {
	*testing.T
	dir string
	*Tracker
	ctx context.Context
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) *fixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES"} {
		old, ok := os.LookupEnv(k)
		if ok {
			t.Setenv(k, old)
			must(t, os.Unsetenv(k))
		}
	}
	dir := t.TempDir()
	f := &fixture{t, dir, NewTracker(gitcli.NewRepo(dir, nil)), t.Context()}
	f.git("init", "-q")
	f.git("config", "user.name", "Tester")
	f.git("config", "user.email", "test@example.test")
	f.git("config", "core.autocrlf", "false")
	return f
}
func (f *fixture) git(args ...string) {
	f.Helper()
	cmd := exec.CommandContext(f.ctx, "git", args...)
	cmd.Dir = f.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.Fatalf("git %v: %v %s", args, err, out)
	}
}
func (f *fixture) put(path, content string) {
	f.Helper()
	must(f.T, os.WriteFile(filepath.Join(f.dir, path), []byte(content), 0600))
}
func (f *fixture) stateDir(path string) string {
	return filepath.Join(f.dir, ".git", "lamel", "files", fmt.Sprintf("%x", sha256.Sum256([]byte(path))))
}
func (f *fixture) state(path string) FileState {
	f.Helper()
	b, e := os.ReadFile(filepath.Join(f.stateDir(path), "state.json"))
	must(f.T, e)
	var s FileState
	must(f.T, json.Unmarshal(b, &s))
	return s
}
func (f *fixture) post(path string, actor a.Actor, edits ...a.TextEdit) {
	f.Helper()
	must(f.T, f.RecordPost(f.ctx, path, actor, edits))
}
func (f *fixture) commit() *a.NoteDoc {
	f.Helper()
	f.git("commit", "-qm", "test")
	d, e := f.SettleCommit(f.ctx, "HEAD")
	must(f.T, e)
	return d
}
func absent(t *testing.T, path string) {
	t.Helper()
	if _, e := os.Stat(path); !errors.Is(e, os.ErrNotExist) {
		t.Fatalf("expected absent %s, got %v", path, e)
	}
}
func checkLine(t *testing.T, d *a.NoteDoc, path string, line int, kind a.Kind) {
	t.Helper()
	if d == nil {
		t.Fatal("expected note")
	}
	id := d.Files[path].LineActor(line)
	if d.Actors[id].Kind != kind {
		t.Fatalf("%s line %d: %v", path, line, d)
	}
}

func TestPartialAndRootCommits(t *testing.T) {
	f := setup(t)
	f.put("x", "first\n")
	f.post("x", ai)
	f.git("add", "x")
	f.put("x", "first\nsecond\n")
	f.post("x", human)
	d := f.commit()
	checkLine(t, d, "x", 1, a.KindAI)
	s := f.state("x")
	if s.File.LineActor(1) != "" || s.File.LineActor(2) == "" || len(s.Actors) != 1 {
		t.Fatal(s)
	}
	f.git("add", "x")
	d = f.commit()
	checkLine(t, d, "x", 1, "")
	checkLine(t, d, "x", 2, a.KindHuman)
	absent(t, f.stateDir("x"))
}

func TestCheckpointProjection(t *testing.T) {
	f := setup(t)
	f.put("x", "before\nbase\n")
	f.git("add", "x")
	if f.commit() != nil {
		t.Fatal("unexpected note")
	}
	f.put("x", "outside\ntracked\n")
	f.post("x", ai, a.TextEdit{OldString: "base", NewString: "tracked"})
	s := f.state("x")
	if s.Path != "x" || s.Version != 1 || s.LineCount != 2 || s.File.LineActor(1) != "" || s.File.LineActor(2) == "" {
		t.Fatal(s)
	}
	f.put("x", "outside\nmanual\n")
	must(t, f.RecordPre(f.ctx, "x"))
	s = f.state("x")
	if !s.File.IsEmpty() || len(s.Actors) != 0 {
		t.Fatal(s)
	}
	f.put("x", "A\nB\n")
	f.post("x", ai)
	f.put("x", "A\nC\n")
	f.post("x", unknown)
	f.put("x", "D\nC\n")
	f.git("add", "x")
	if d := f.commit(); d != nil {
		t.Fatal(d)
	}
	absent(t, f.stateDir("x"))
}

func TestRenameAndDeletion(t *testing.T) {
	f := setup(t)
	f.put("old", "1\n2\n3\n4\n5\n")
	f.git("add", "old")
	f.commit()
	f.put("old", "1\n2\n3\n4\nnew\n")
	f.post("old", ai)
	f.git("mv", "old", "new")
	f.git("add", "new")
	d := f.commit()
	checkLine(t, d, "new", 5, a.KindAI)
	absent(t, f.stateDir("old"))
	absent(t, f.stateDir("new"))
	must(t, f.RecordPre(f.ctx, "new"))
	f.git("rm", "new")
	if f.commit() != nil {
		t.Fatal("note for deletion")
	}
	absent(t, f.stateDir("new"))
	must(t, f.RecordPre(f.ctx, "missing"))
	f.post("missing", human)
	absent(t, f.stateDir("missing"))
}

func TestLocksAndPathBoundaries(t *testing.T) {
	f := setup(t)
	for _, path := range []string{t.TempDir(), filepath.Join(".git", "objects", "missing"), ".git"} {
		_, _, in, e := f.ResolveRepoPath(f.ctx, path)
		must(t, e)
		if in {
			t.Fatal(path)
		}
	}
	if f.RecordPost(f.ctx, "missing", a.Actor{}, nil) == nil {
		t.Fatal("invalid actor accepted")
	}
	dir := f.stateDir("x")
	must(t, os.MkdirAll(dir, 0700))
	lock := filepath.Join(dir, "lock")
	must(t, os.WriteFile(lock, nil, 0600))
	tracker := f.WithLockTimeout(20 * time.Millisecond)
	if e := tracker.RecordPre(f.ctx, "x"); !errors.Is(e, ErrLockTimeout) {
		t.Fatal(e)
	}
	past := time.Now().Add(-time.Minute)
	must(t, os.Chtimes(lock, past, past))
	must(t, tracker.RecordPre(f.ctx, "x"))
	absent(t, lock)
	must(t, tracker.ClearAll(f.ctx))
	absent(t, filepath.Join(f.dir, ".git", "lamel"))
}

func TestLinkedWorktree(t *testing.T) {
	f := setup(t)
	f.put("x", "base\n")
	f.git("add", "x")
	f.commit()
	linked := filepath.Join(t.TempDir(), "linked")
	f.git("worktree", "add", "--detach", linked)
	f.put("x", "main\n")
	f.post("x", human)
	repo := gitcli.NewRepo(linked, nil)
	tr := NewTracker(repo)
	must(t, os.WriteFile(filepath.Join(linked, "x"), []byte("linked\n"), 0600))
	must(t, tr.RecordPost(f.ctx, "x", ai, nil))
	f.git("-C", linked, "commit", "-qam", "linked")
	d, e := tr.SettleCommit(f.ctx, "HEAD")
	must(t, e)
	checkLine(t, d, "x", 1, a.KindAI)
	f.git("add", "x")
	checkLine(t, f.commit(), "x", 1, a.KindHuman)
}

func TestSymlinkBoundary(t *testing.T) {
	f := setup(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(f.dir, "alias")); err != nil {
		if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "New-Item -ItemType Junction -Path alias -Target $env:LAMEL_TEST_TARGET")
		cmd.Dir = f.dir
		cmd.Env = append(os.Environ(), "LAMEL_TEST_TARGET="+outside)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("create junction: %v %s", err, output)
		}
	}
	_, _, in, e := f.ResolveRepoPath(f.ctx, filepath.Join("alias", "missing"))
	must(t, e)
	if in {
		t.Fatal("followed external directory")
	}
}
