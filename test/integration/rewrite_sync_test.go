package integration_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arcat0v0/lamel/internal/attribution"
	"github.com/arcat0v0/lamel/internal/query"
	"github.com/arcat0v0/lamel/internal/rewrite"
)

const rsNotes = "refs/notes/lamel"
const rsClaude = "claude-code"
const rsCodex = "codex-cli"

type rsRepo struct {
	t        *testing.T
	dir, bin string
	env      []string
}

func rsNew(t *testing.T) rsRepo {
	t.Helper()
	dir, env := initIsolatedRepo(t)
	bin := buildLamelBinary(t)
	r := rsRepo{t, dir, bin, append(env, "LAMEL_BIN="+filepath.ToSlash(bin), "LAMEL_PRE_PUSH_ACTIVE=", "GIT_AUTHOR_DATE=2024-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2024-01-01T00:00:00Z")}
	r.git("config", "--global", "user.name", "Test Developer")
	r.git("config", "--global", "user.email", "dev@example.com")
	r.git("config", "--global", "core.autocrlf", "false")
	r.cli("init")
	return r
}

func (r rsRepo) run(bin string, args ...string) string {
	r.t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir, cmd.Env = r.dir, r.env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil || strings.Contains(stderr.String(), "lamel: warning:") {
		r.t.Fatalf("%s %v in %s: %v\n%s%s", bin, args, r.dir, err, out, &stderr)
	}
	return strings.TrimSpace(string(out))
}

func (r rsRepo) git(args ...string) string {
	r.t.Helper()
	return r.run("git", args...)
}

func (r rsRepo) cli(args ...string) string {
	r.t.Helper()
	return r.run(r.bin, args...)
}

func rsDecode[T any](t *testing.T, data string) T {
	t.Helper()
	var result T
	if err := json.Unmarshal([]byte(data), &result); err != nil {
		t.Fatalf("decoding %q: %v", data, err)
	}
	return result
}

func (r rsRepo) write(file, content string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, file), []byte(content), 0600); err != nil {
		r.t.Fatal(err)
	}
}

func (r rsRepo) edit(file, content, actor string) {
	r.t.Helper()
	args := []string{"record", "--file", file}
	if actor == "human" {
		args = append(args, "--kind", "human")
	} else {
		args = append(args, "--kind", "ai", "--agent", actor, "--model", "test-model")
	}
	r.cli(append(args, "--phase", "pre")...)
	r.write(file, content)
	r.cli(append(args, "--phase", "post")...)
	r.git("add", file)
}

func (r rsRepo) commit(message string) string {
	r.t.Helper()
	r.git("commit", "--allow-empty", "-m", message)
	return r.git("rev-parse", "HEAD")
}

func (r rsRepo) remote() string {
	r.t.Helper()
	dir := filepath.Join(r.t.TempDir(), "remote.git")
	r.git("init", "--bare", "-b", "main", dir)
	r.git("remote", "add", "origin", dir)
	return dir
}

func (r rsRepo) clone(remote string) rsRepo {
	r.t.Helper()
	dir := filepath.Join(r.t.TempDir(), "clone")
	r.git("clone", remote, dir)
	r.dir = dir
	r.cli("init")
	return r
}

func rsActor(a attribution.Actor) string {
	if a.Kind == attribution.KindAI {
		return a.Agent
	}
	return string(a.Kind)
}

func (r rsRepo) blame(file, rev string, actors ...string) []query.BlameLineResult {
	r.t.Helper()
	result := rsDecode[query.BlameResult](r.t, r.cli("blame", file, "--rev", rev, "--json"))
	if len(result.Lines) != len(actors) {
		r.t.Fatalf("%s at %s: got %d lines, want %d", file, rev, len(result.Lines), len(actors))
	}
	for i, line := range result.Lines {
		if line.Line != i+1 || line.Actor == nil || rsActor(*line.Actor) != actors[i] {
			r.t.Errorf("%s at %s line %d: got %+v, want %s", file, rev, i+1, line, actors[i])
		}
	}
	return result.Lines
}

func (r rsRepo) history(file, line string, actors ...string) {
	r.t.Helper()
	res := rsDecode[query.HistoryResult](r.t, r.cli("history", file, line, "--json"))
	var got []string
	for _, layer := range res.Layers {
		got = append(got, rsActor(layer.Actor))
	}
	if !slices.Equal(got, actors) {
		r.t.Errorf("history %s:%s = %v, want %v", file, line, got, actors)
	}
}

func TestE2EAmendAndRebaseRewriteHooks(t *testing.T) {
	t.Parallel()
	r := rsNew(t)
	const first = "package app\nconst A = 1\nconst B = 2\n"
	r.edit("app.go", first, rsClaude)
	r.commit("initial")
	r.edit("app.go", first+"const C = 3\n", rsCodex)
	r.git("commit", "--amend", "--no-edit")
	amended := r.git("rev-parse", "HEAD")
	for _, line := range r.blame("app.go", amended, rsClaude, rsClaude, rsClaude, rsCodex) {
		if line.Commit != amended {
			t.Errorf("line %d belongs to %s, want %s", line.Line, line.Commit, amended)
		}
	}
	r.write("main.txt", "upstream\n")
	r.git("add", "main.txt")
	upstream := r.commit("main change")
	r.git("checkout", "-b", "feat", amended)
	r.edit("feat.go", "package feat\n", rsClaude)
	oldFirst := r.commit("create feature")
	r.edit("feat.go", "package feat\nconst F = 1\n", rsCodex)
	oldSecond := r.commit("extend feature")
	r.git("rebase", "main")
	newFirst, newSecond := r.git("rev-parse", "HEAD^"), r.git("rev-parse", "HEAD")
	if oldFirst == newFirst || oldSecond == newSecond || r.git("rev-parse", "HEAD~2") != upstream {
		t.Fatal("feature commits were not replayed onto main")
	}
	r.blame("feat.go", newFirst, rsClaude)
	lines := r.blame("feat.go", newSecond, rsClaude, rsCodex)
	if lines[0].Commit != newFirst || lines[1].Commit != newSecond {
		t.Errorf("unexpected rebased origins: %+v", lines)
	}
}

func TestE2EInteractiveSquashRebaseStacking(t *testing.T) {
	t.Parallel()
	r := rsNew(t)
	base := r.commit("base")
	r.git("checkout", "-b", "feat")
	r.edit("calc.go", "package calc\nconst N = 1\nconst M = 3\n", rsClaude)
	r.commit("create calc")
	r.edit("calc.go", "package calc\nconst N = 2\nconst M = 3\n", rsCodex)
	r.commit("update calc")
	editor := filepath.Join(t.TempDir(), "squash.sh")
	if err := os.WriteFile(editor, []byte("sed '2s/^pick /squash /' \"$1\" > \"$1.tmp\" && mv \"$1.tmp\" \"$1\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	r.env = append(r.env, "GIT_EDITOR=true", "GIT_SEQUENCE_EDITOR=sh '"+strings.ReplaceAll(filepath.ToSlash(editor), "'", "'\\''")+"'")
	r.git("rebase", "-i", base)
	if r.git("rev-parse", "HEAD^") != base {
		t.Fatal("expected a single squashed commit")
	}
	doc := rsDecode[attribution.NoteDoc](t, r.git("notes", "--ref="+rsNotes, "show", "HEAD"))
	var stack []string
	for _, span := range doc.Files["calc.go"].Spans {
		if span.Start <= 2 && span.End >= 2 {
			for _, id := range span.Stack {
				stack = append(stack, rsActor(doc.Actors[id]))
			}
		}
	}
	if !slices.Equal(stack, []string{rsClaude, rsCodex}) {
		t.Errorf("squash note line 2 stack = %v", stack)
	}
	lines := r.blame("calc.go", "HEAD", rsClaude, rsCodex, rsClaude)
	if lines[1].Layers < 2 {
		t.Errorf("squash line 2 layers = %d", lines[1].Layers)
	}
	r.history("calc.go", "2", rsClaude, rsCodex)
}

func TestE2ECIMergeSquashAndRebaseMerge(t *testing.T) {
	t.Parallel()
	r := rsNew(t)
	remote := r.remote()
	base := r.commit("base")
	r.git("push", "origin", "main")
	r.git("checkout", "-b", "pr")
	for _, change := range []struct{ actor, content string }{
		{rsClaude, "const N = 1\n"},
		{rsCodex, "const N = 2\n"},
		{"human", "const N = 3\n"},
	} {
		r.edit("pr.go", change.content, change.actor)
		r.commit(change.actor)
	}
	head := r.git("rev-parse", "HEAD")
	r.git("push", "origin", "pr")
	r.cli("sync")
	disabled := "core.hooksPath=" + filepath.ToSlash(t.TempDir())
	for _, strategy := range []string{"squash", "rebase"} {
		t.Run(strategy, func(t *testing.T) {
			repo := r
			repo.t = t
			var merged string
			if strategy == "squash" {
				repo.git("checkout", "main")
				repo.git("-c", disabled, "merge", "--squash", "pr")
				repo.git("-c", disabled, "commit", "--no-verify", "-m", "merge PR")
				merged = repo.git("rev-parse", "HEAD")
				repo.git("-c", disabled, "push", "origin", "main")
			} else {
				repo.git("checkout", "-b", "rebase-main", base)
				upstream := repo.commit("parallel main change")
				repo.git("checkout", "-b", "replayed", head)
				repo.git("-c", disabled, "rebase", "--onto", upstream, base)
				repo.git("checkout", "rebase-main")
				repo.git("merge", "--ff-only", "replayed")
				merged = repo.git("rev-parse", "HEAD")
				if merged == head || repo.git("rev-parse", "HEAD~3") != upstream {
					t.Fatal("expected three replayed commits on the destination branch")
				}
			}
			before := repo.git("ls-remote", "origin", rsNotes)
			args := []string{"ci", "merge", "--base", base, "--head", head, "--merged", merged, "--json"}
			if strategy == "rebase" {
				args = append(args, "--no-push")
			}
			result := rsDecode[rewrite.CIMergeResult](t, repo.cli(args...))
			if result.MergedSHA != merged || result.CommitsProcessed != 3 || result.FilesAttributed != 1 || result.Pushed != (strategy == "squash") {
				t.Errorf("unexpected CI merge result: %+v", result)
			}
			after := repo.git("ls-remote", "origin", rsNotes)
			if strategy == "squash" {
				if before == after || !strings.HasPrefix(after, repo.git("rev-parse", rsNotes)+"\t") {
					t.Fatal("CI did not publish the merged notes tip")
				}
				repo = repo.clone(remote)
				repo.cli("sync")
			} else if before != after {
				t.Error("--no-push modified remote notes")
			}
			if repo.git("rev-parse", "HEAD") != merged {
				t.Fatal("destination is not on the merged commit")
			}
			lines := repo.blame("pr.go", "HEAD", "human")
			if lines[0].Layers != 3 {
				t.Errorf("merged line layers = %d, want 3", lines[0].Layers)
			}
			repo.history("pr.go", "1", rsClaude, rsCodex, "human")
		})
	}
}

func TestE2EMultiCloneConcurrentNotesSync(t *testing.T) {
	t.Parallel()
	seed := rsNew(t)
	remote := seed.remote()
	base := seed.commit("base")
	seed.git("push", "origin", "main")
	a, b := seed.clone(remote), seed.clone(remote)
	a.git("checkout", "-b", "branch-a")
	a.edit("a.go", "package a\n", rsClaude)
	commitA := a.commit("A")
	a.git("push", "origin", "branch-a")
	tipA := a.git("rev-parse", rsNotes)
	if !strings.HasPrefix(a.git("ls-remote", "origin", rsNotes), tipA+"\t") {
		t.Fatal("clone A pre-push did not publish its notes")
	}
	b.git("checkout", "-b", "branch-b")
	b.edit("b.go", "package b\n", rsCodex)
	commitB := b.commit("B")
	tipB := b.git("rev-parse", rsNotes)
	b.git("push", "origin", "branch-b")
	for _, parent := range []string{tipA, tipB} {
		b.git("merge-base", "--is-ancestor", parent, rsNotes)
	}
	if tipA == tipB || !strings.HasPrefix(b.git("ls-remote", "origin", rsNotes), b.git("rev-parse", rsNotes)+"\t") {
		t.Fatal("clone B pre-push did not publish both divergent note histories")
	}
	a.cli("sync", "--json")
	a.git("fetch", "--refmap=", "origin", "refs/heads/branch-b")
	b.git("fetch", "--refmap=", "origin", "refs/heads/branch-a")
	for _, repo := range []rsRepo{a, b} {
		repo.blame("a.go", commitA, rsClaude)
		repo.blame("b.go", commitB, rsCodex)
	}
	makeShared := func(repo rsRepo, tracked, other, actor string) string {
		t.Helper()
		repo.git("checkout", "-b", "shared", base)
		repo.edit(tracked, "package shared\n", actor)
		repo.write(other, "package shared\n")
		repo.git("add", other)
		return repo.commit("same tree and metadata")
	}
	shared := makeShared(a, "left.go", "right.go", rsClaude)
	if makeShared(b, "right.go", "left.go", rsCodex) != shared {
		t.Fatal("shared commit fixture produced different SHAs")
	}
	if a.git("notes", "--ref="+rsNotes, "show", shared) == b.git("notes", "--ref="+rsNotes, "show", shared) {
		t.Fatal("expected divergent notes on the shared commit")
	}
	a.cli("sync", "--json")
	result := rsDecode[rewrite.SyncResult](t, b.cli("sync", "--json"))
	if result.NotesMerged != 1 || !result.Pushed {
		t.Errorf("same-commit sync: %+v", result)
	}
	a.cli("sync", "--json")
	for _, repo := range []rsRepo{a, b} {
		repo.blame("left.go", shared, rsClaude)
		repo.blame("right.go", shared, rsCodex)
	}
	if a.git("notes", "--ref="+rsNotes, "show", shared) != b.git("notes", "--ref="+rsNotes, "show", shared) {
		t.Error("clones did not converge on the same note payload")
	}
}
