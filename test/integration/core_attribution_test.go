package integration_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arcat0v0/lamel/internal/attribution"
	"github.com/arcat0v0/lamel/internal/query"
)

type coreRepo struct {
	t        *testing.T
	dir, bin string
	env      []string
}

func newCoreRepo(t *testing.T) coreRepo {
	t.Helper()
	dir, env := initIsolatedRepo(t)
	bin := buildLamelBinary(t)
	return coreRepo{t, dir, bin, append(env, "LAMEL_BIN="+filepath.ToSlash(bin))}
}

func (r coreRepo) run(input, program string, args ...string) string {
	r.t.Helper()
	cmd := exec.Command(program, args...)
	cmd.Dir, cmd.Env, cmd.Stdin = r.dir, r.env, strings.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		r.t.Fatalf("%s %v: %v\n%s", program, args, err, stderr.String())
	}
	return strings.TrimSuffix(string(out), "\n")
}

func (r coreRepo) git(args ...string) string { r.t.Helper(); return r.run("", "git", args...) }
func (r coreRepo) cli(args ...string) string { r.t.Helper(); return r.run("", r.bin, args...) }

func (r coreRepo) write(path, content string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, path), []byte(content), 0644); err != nil {
		r.t.Fatal(err)
	}
}

const coreClaude = "claude-code"
const coreCodex = "codex-cli"

func (r coreRepo) edit(path, owner, content string) {
	r.t.Helper()
	args := []string{"record", "--file", path}
	if owner == "human" {
		args = append(args, "--kind", "human")
	} else {
		args = append(args, "--kind", "ai", "--agent", owner, "--model", "test-model")
	}
	r.cli(append(args, "--phase", "pre")...)
	r.write(path, content)
	r.cli(append(args, "--phase", "post")...)
}

func (r coreRepo) commit(msg string) string {
	r.t.Helper()
	r.git("commit", "-m", msg)
	return r.git("rev-parse", "HEAD")
}

func (r coreRepo) note(sha string) attribution.NoteDoc {
	r.t.Helper()
	raw := r.git("notes", "--ref=refs/notes/lamel", "show", sha)
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(raw)); err != nil || compact.String() != raw {
		r.t.Fatalf("expected compact JSON note, got %q (%v)", raw, err)
	}
	var doc attribution.NoteDoc
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		r.t.Fatal(err)
	}
	if doc.Version != 1 {
		r.t.Fatalf("note version = %d", doc.Version)
	}
	return doc
}

type coreOwner struct {
	owner, sha string
	layers     int
}

func coreActorName(t *testing.T, kind attribution.Kind, actor *attribution.Actor) string {
	t.Helper()
	if kind == attribution.KindUnknown && actor == nil {
		return "unknown"
	}
	if actor == nil || actor.Kind != kind {
		t.Fatalf("kind %q has inconsistent actor %+v", kind, actor)
	}
	if kind == attribution.KindAI {
		return actor.Agent
	}
	return string(kind)
}

func (r coreRepo) checkBlame(path string, flags []string, want ...coreOwner) {
	r.t.Helper()
	raw := r.cli(append([]string{"blame", path, "--json"}, flags...)...)
	var result query.BlameResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		r.t.Fatal(err)
	}
	if result.File != path || len(result.Lines) != len(want) {
		r.t.Fatalf("unexpected blame: %s", raw)
	}
	for i, line := range result.Lines {
		got := coreOwner{coreActorName(r.t, line.Kind, line.Actor), line.Commit, line.Layers}
		if line.Line != i+1 || got != want[i] {
			r.t.Errorf("%s line %d: got %+v (line %d), want %+v", path, i+1, got, line.Line, want[i])
		}
	}
}

func (r coreRepo) checkHistory(path string, line int, want ...coreOwner) {
	r.t.Helper()
	raw := r.cli("history", path, fmt.Sprint(line), "--json")
	var result query.HistoryResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		r.t.Fatal(err)
	}
	if result.File != path || result.StartLine != line || result.EndLine != line || len(result.Layers) != len(want) {
		r.t.Fatalf("unexpected history: %s", raw)
	}
	for i, l := range result.Layers {
		if l.Commit != want[i].sha || coreActorName(r.t, l.Actor.Kind, &l.Actor) != want[i].owner || l.StartLine != line || l.EndLine != line {
			r.t.Errorf("layer %d = %+v, want %+v at line %d", i, l, want[i], line)
		}
	}
}

func TestE2ESingleCommitMixedAttributionAndCompactNotes(t *testing.T) {
	r := newCoreRepo(t)
	hook := filepath.Join(r.dir, ".git", "hooks", "post-commit")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho ran > .git/original-hook-ran\n"), 0755); err != nil {
		t.Fatal(err)
	}
	r.cli("init")
	const path = "file.go"
	r.edit(path, coreClaude, "first\nsecond\nfourth\n")
	r.edit(path, coreCodex, "first\nsecond\nthird\nfourth\n")
	r.write(path, "first\nsecond\nthird\nfourth\nfifth\n")
	r.git("add", path)
	sha := r.commit("mixed ownership")
	if _, err := os.Stat(filepath.Join(r.dir, ".git", "original-hook-ran")); err != nil {
		t.Fatal(err)
	}
	doc := r.note(sha)
	spans := doc.Files[path].Spans
	if len(doc.Actors) != 2 || len(spans) != 3 {
		t.Fatalf("unexpected mixed note: %+v", doc)
	}
	claude, codex := spans[0].ActorID, spans[1].ActorID
	wantSpans := []attribution.Span{{Start: 1, End: 2, ActorID: claude}, {Start: 3, End: 3, ActorID: codex}, {Start: 4, End: 4, ActorID: claude}}
	if !slices.EqualFunc(spans, wantSpans, func(a, b attribution.Span) bool {
		return a.Start == b.Start && a.End == b.End && a.ActorID == b.ActorID && len(a.Stack) == 0
	}) || doc.Actors[claude].Agent != coreClaude || doc.Actors[codex].Agent != coreCodex {
		t.Fatalf("unexpected note: %+v", doc)
	}
	if err := doc.Validate(); err != nil {
		t.Fatal(err)
	}
	c, x, u := coreOwner{coreClaude, sha, 1}, coreOwner{coreCodex, sha, 1}, coreOwner{"unknown", sha, 1}
	r.checkBlame(path, nil, c, c, x, c, u)
	text := strings.Split(r.cli("blame", path), "\n")
	labels := []string{coreClaude, coreClaude, coreCodex, coreClaude, "unknown"}
	contents := []string{"first", "second", "third", "fourth", "fifth"}
	if len(text) != len(labels) {
		t.Fatalf("unexpected text blame: %v", text)
	}
	for i, label := range labels {
		if label != "unknown" {
			label = "ai:" + label + "/test-model"
		}
		want := []string{fmt.Sprint(i + 1), sha[:8], label, "1L", contents[i]}
		if !slices.Equal(strings.Fields(text[i]), want) {
			t.Errorf("text blame line %d: %q, want %v", i+1, text[i], want)
		}
	}
	r.checkHistory(path, 3, x)
	history := r.cli("history", path, "3")
	if !strings.HasPrefix(strings.Join(strings.Fields(history), " "), "1 "+sha[:8]+" ai:codex-cli/test-model file.go:3-3 ") || !strings.HasSuffix(history, "mixed ownership") || strings.Contains(history, "\n") {
		t.Errorf("unexpected text history: %q", history)
	}
	r.edit("owned.go", coreClaude, "alpha\nbeta\n")
	r.git("add", "owned.go")
	owned := r.note(r.commit("single owner"))
	file := owned.Files["owned.go"]
	if len(file.Spans) != 0 || len(file.AllStack) != 0 || owned.Actors[file.All].Agent != coreClaude {
		t.Errorf("expected whole-file Claude attribution: %+v", owned)
	}
}

func TestE2ECrossCommitStackedHistoryWhitespaceAndRename(t *testing.T) {
	r := newCoreRepo(t)
	r.cli("init")
	const path = "auth.go"
	save := func(owner, value string) coreOwner {
		t.Helper()
		r.edit(path, owner, "package auth\n"+value+"\nvar id = 3\nvar tag = 4\n")
		r.git("add", path)
		return coreOwner{owner, r.commit(owner), 1}
	}
	c := save(coreClaude, "var key = 1")
	x := save(coreCodex, "var key = 2")
	h := save("human", "var key = 3")
	h.layers = 3
	r.write(path, "package auth\nvar   key = 3\nvar id = 3\nvar tag = 4\n")
	r.git("add", path)
	ws := coreOwner{"unknown", r.commit("format"), 4}
	r.git("mv", path, "session.go")
	r.commit("rename")
	r.checkBlame("session.go", nil, c, h, c, c)
	r.checkBlame("session.go", []string{"--no-ignore-ws"}, c, ws, c, c)
	r.checkHistory("session.go", 2, c, x, h)
}

func TestE2EPartialStagingSettlement(t *testing.T) {
	r := newCoreRepo(t)
	r.cli("init")
	const path = "service.go"
	const base = "one\ntwo\nthree\nfour\nfive\nsix\n"
	r.write(path, base)
	r.git("add", path)
	original := coreOwner{"unknown", r.commit("initial service"), 1}
	staged := strings.Replace(base, "two", "changed two", 1)
	r.edit(path, coreClaude, strings.Replace(staged, "six", "changed six", 1))
	blob := r.run(staged, "git", "hash-object", "-w", "--stdin")
	r.git("update-index", "--cacheinfo", "100644,"+blob+","+path)
	first := coreOwner{coreClaude, r.commit("commit hunk 1"), 2}
	r.git("add", path)
	second := coreOwner{coreClaude, r.commit("commit hunk 2"), 2}
	for i, owner := range []coreOwner{first, second} {
		line := []int{2, 6}[i]
		doc := r.note(owner.sha)
		file := doc.Files[path]
		if len(file.Spans) != 1 || file.Spans[0].Start != line || file.Spans[0].End != line || doc.Actors[file.Spans[0].ActorID].Agent != coreClaude {
			t.Errorf("expected only line %d in note: %+v", line, doc)
		}
	}
	r.checkBlame(path, nil, original, first, original, original, original, second)
}

func TestE2ELinkedGitWorktreeIsolation(t *testing.T) {
	main := newCoreRepo(t)
	const path = "shared.go"
	main.write(path, "original\n")
	main.git("add", path)
	main.commit("base")
	main.cli("init")
	feat := main
	feat.dir = filepath.Join(t.TempDir(), "feat")
	main.git("worktree", "add", "-b", "feat", feat.dir)
	main.edit(path, coreClaude, "main change\n")
	feat.edit(path, coreCodex, "feature change\n")
	main.git("add", path)
	mainSHA := main.commit("main edit")
	feat.git("add", path)
	featSHA := feat.commit("feature edit")
	main.checkBlame(path, nil, coreOwner{coreClaude, mainSHA, 2})
	feat.checkBlame(path, nil, coreOwner{coreCodex, featSHA, 2})
}
