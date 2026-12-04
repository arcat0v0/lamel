package query

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/arcat0v0/lamel/internal/attribution"
	"github.com/arcat0v0/lamel/internal/config"
	"github.com/arcat0v0/lamel/internal/crypto"
	"github.com/arcat0v0/lamel/internal/gitcli"
)

func TestParseLineRange(t *testing.T) {
	for spec, want := range map[string][2]int{"12": {12, 12}, "10:25": {10, 25}, "10-25": {10, 25}} {
		a, b, err := ParseLineRange(spec)
		if err != nil || [2]int{a, b} != want {
			t.Errorf("%q: %d,%d %v", spec, a, b, err)
		}
	}
	for _, spec := range []string{"", "0", "5:3", "1:", "-2", "1-2-3", "a", "2:b", "1.1", "+2"} {
		if _, _, err := ParseLineRange(spec); err == nil {
			t.Errorf("accepted %q", spec)
		}
	}
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type fixture struct {
	t       *testing.T
	repo    *gitcli.Repo
	service *Service
}

func newFixture(t *testing.T) fixture {
	home := t.TempDir()
	var env []string
	for _, item := range os.Environ() {
		key, _, _ := strings.Cut(strings.ToUpper(item), "=")
		if !strings.HasPrefix(key, "GIT_") && !slices.Contains([]string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME"}, key) {
			env = append(env, item)
		}
	}
	env = append(env, "HOME="+home, "USERPROFILE="+home, "XDG_CONFIG_HOME="+home, "GIT_CONFIG_GLOBAL="+filepath.Join(home, "gitconfig"), "GIT_CONFIG_NOSYSTEM=1")
	repo := gitcli.NewRepo(t.TempDir(), gitcli.ExecRunner{Env: env})
	f := fixture{t, repo, NewService(repo, config.NewStore(repo), home).WithIdentityLookup(crypto.IdentityLookupOptions{})}
	f.git("init")
	f.git("config", "user.name", "Tester")
	f.git("config", "user.email", "tester@example.org")
	f.git("config", "core.autocrlf", "false")
	return f
}
func (f fixture) git(args ...string) string {
	f.t.Helper()
	out, _, err := f.repo.Runner().Run(f.t.Context(), f.repo.Dir(), nil, args...)
	check(f.t, err)
	return strings.TrimSpace(string(out))
}
func (f fixture) commit(path, content, msg string) string {
	f.t.Helper()
	check(f.t, os.WriteFile(filepath.Join(f.repo.Dir(), path), []byte(content), 0600))
	f.git("add", "--", path)
	f.git("commit", "-m", msg)
	return f.git("rev-parse", "HEAD")
}

var actors = map[string]attribution.Actor{"c": {Kind: attribution.KindAI, Agent: "claude", Model: "opus"}, "g": {Kind: attribution.KindAI, Agent: "codex", Model: "gpt"}, "h": {Kind: attribution.KindHuman}}

func (f fixture) note(sha, path string, fa attribution.FileAttribution, codec crypto.Codec) {
	f.t.Helper()
	doc := attribution.NewNoteDoc()
	doc.Actors = actors
	doc.Files[path] = fa
	raw, err := doc.EncodeJSON()
	check(f.t, err)
	raw, err = codec.Encode(raw)
	check(f.t, err)
	check(f.t, f.repo.WriteNote(f.t.Context(), config.NotesRef, sha, raw))
}
func TestQueryTimeline(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	path := "old 文.txt"
	plain := crypto.PlaintextCodec{}
	first := f.commit(path, "one\nanchor\nlegacy\n", "first")
	f.note(first, path, attribution.BuildFileAttribution([][]string{{"c", "g"}, {"h"}, nil}), plain)
	history, err := f.service.History(ctx, path, 1, 3, first)
	check(t, err)
	var got []string
	for _, layer := range history.Layers {
		got = append(got, layer.Actor.Agent+string(layer.Actor.Kind))
	}
	if !slices.Equal(got, []string{"claudeai", "codexai", "human", "unknown"}) {
		t.Fatal(history)
	}
	second := f.commit(path, "two\nanchor\nlegacy\n", "second")
	f.note(second, path, attribution.FileAttribution{AllStack: []string{"g", "h"}}, plain)
	fmtSHA := f.commit(path, "  two\nanchor\nlegacy\n", "format")
	f.git("mv", path, "new.txt")
	f.git("commit", "-m", "rename")
	abs := filepath.Join(f.repo.Dir(), "new.txt")
	for _, ignore := range []bool{true, false} {
		b, err := f.service.Blame(ctx, abs, "", ignore)
		check(t, err)
		if b.Rev != "HEAD" || b.File != "new.txt" || len(b.Lines) != 3 {
			t.Fatal(b)
		}
		l := b.Lines[0]
		if l.Content != "  two" || l.Line != 1 || b.Lines[2].Actor != nil || b.Lines[1].Actor.Kind != attribution.KindHuman {
			t.Fatal(b)
		}
		if ignore && (l.Layers != 4 || l.Commit != second || l.Actor == nil || l.Actor.Kind != attribution.KindHuman) {
			t.Fatal(l)
		}
		if !ignore && (l.Layers != 5 || l.Commit != fmtSHA || l.Kind != attribution.KindUnknown || l.Actor != nil) {
			t.Fatal(l)
		}
	}
	history, err = f.service.History(ctx, abs, 1, 1, "")
	check(t, err)
	if len(history.Layers) != 4 {
		t.Fatal(history)
	}
	for i, id := range []string{"c", "g", "g", "h"} {
		l := history.Layers[i]
		want := first
		if i >= 2 {
			want = second
		}
		if l.Commit != want || l.Actor != actors[id] || l.Path != path || l.AuthorName != "Tester" || l.AuthorTime.IsZero() || l.StartLine != 1 || l.EndLine != 1 {
			t.Fatal(l)
		}
	}
	f.commit("new.txt", "inserted\n  two\nlegacy\n", "insert and delete")
	history, err = f.service.History(ctx, "new.txt", 1, 1, "")
	check(t, err)
	if len(history.Layers) != 1 || history.Layers[0].Actor.Kind != attribution.KindUnknown {
		t.Fatal(history)
	}
	history, err = f.service.History(ctx, "new.txt", 2, 3, "")
	check(t, err)
	for _, l := range history.Layers {
		if l.Commit == first && l.Actor.Kind == attribution.KindHuman {
			t.Fatal("included deleted line", l)
		}
	}
	for _, r := range [][2]int{{0, 1}, {3, 2}, {1, 4}} {
		if _, err := f.service.History(ctx, "new.txt", r[0], r[1], ""); err == nil {
			t.Fatal(r)
		}
	}
	if _, err := f.service.History(ctx, "missing.txt", 1, 1, ""); err == nil {
		t.Fatal("missing file accepted")
	}
}

func TestEncryptedHistory(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	sha := f.commit("f", "before", "encrypted")
	key, err := crypto.GenerateIdentity()
	check(t, err)
	other, err := crypto.GenerateIdentity()
	check(t, err)
	codec, err := crypto.NewAgeCodec([]string{key.PublicKey}, nil)
	check(t, err)
	f.note(sha, "f", attribution.FileAttribution{All: "c"}, codec)
	sha = f.commit("f", "after", "plain")
	f.note(sha, "f", attribution.FileAttribution{All: "h"}, crypto.PlaintextCodec{})
	for _, tc := range []struct {
		key string
		err error
	}{{"", crypto.ErrIdentityNotFound}, {other.PrivateKey, crypto.ErrDecryptFailed}, {key.PrivateKey, nil}} {
		s := f.service.WithIdentityLookup(crypto.IdentityLookupOptions{EnvKey: tc.key})
		b, err := s.Blame(ctx, "f", "", true)
		if !errors.Is(err, tc.err) || (err == nil && b.Lines[0].Layers != 2) {
			t.Fatal(b, err)
		}
		h, err := s.History(ctx, "f", 1, 1, "")
		if !errors.Is(err, tc.err) || (err == nil && len(h.Layers) != 2) {
			t.Fatal(h, err)
		}
	}
}

func TestQueriesFromSubdirectoryAfterMerge(t *testing.T) {
	f := newFixture(t)
	path := "sub/shared.txt"
	subdir := filepath.Join(f.repo.Dir(), "sub")
	check(t, os.Mkdir(subdir, 0700))
	f.commit("shared.txt", "root file\n", "root file")
	base := f.commit(path, "alpha\nseparator\nomega\n", "base")
	f.note(base, path, attribution.FileAttribution{All: "c"}, crypto.PlaintextCodec{})
	main := f.git("branch", "--show-current")
	f.git("checkout", "-b", "topic")
	topic := f.commit(path, "alpha\nseparator\nomega\ntopic\n", "append on topic")
	f.note(topic, path, attribution.FileAttribution{All: "g"}, crypto.PlaintextCodec{})
	f.git("checkout", main)
	local := f.commit(path, "main\nalpha\nseparator\nomega\n", "prepend on main")
	f.note(local, path, attribution.FileAttribution{All: "h"}, crypto.PlaintextCodec{})
	f.git("merge", "--no-ff", "--no-commit", "topic")
	merge := f.commit(path, "main\nalpha\nseparator\nomega\ntopic\nmerge-only\n", "merge topic")
	f.note(merge, path, attribution.FileAttribution{All: "h"}, crypto.PlaintextCodec{})
	service := NewService(gitcli.NewRepo(subdir, f.repo.Runner()), nil, "").WithIdentityLookup(crypto.IdentityLookupOptions{})
	t.Run("relative paths", func(t *testing.T) {
		for _, name := range []string{"shared.txt", path} {
			result, err := service.Blame(t.Context(), name, "", true)
			check(t, err)
			if result.File != path || len(result.Lines) != 6 || result.Lines[4].Commit != topic {
				t.Fatal(result)
			}
		}
		result, err := service.History(t.Context(), "shared.txt", 1, 1, topic)
		check(t, err)
		if result.File != path || len(result.Layers) != 1 || result.Layers[0].Commit != base {
			t.Fatal(result)
		}
	})
	t.Run("aliased root paths", func(t *testing.T) {
		aliasRoot := filepath.Join(t.TempDir(), "repo-alias")
		if err := os.Symlink(f.repo.Dir(), aliasRoot); err != nil {
			if runtime.GOOS != "windows" {
				t.Fatal(err)
			}
			cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "New-Item -ItemType Junction -Path $env:LAMEL_ALIAS -Target $env:LAMEL_TARGET")
			cmd.Env = append(os.Environ(), "LAMEL_ALIAS="+aliasRoot, "LAMEL_TARGET="+f.repo.Dir())
			if out, jErr := cmd.CombinedOutput(); jErr != nil {
				t.Fatalf("create junction: %v %s", jErr, out)
			}
		}
		aliasedSub := NewService(gitcli.NewRepo(filepath.Join(aliasRoot, "sub"), f.repo.Runner()), nil, "").WithIdentityLookup(crypto.IdentityLookupOptions{})
		gotSub, err := aliasedSub.Blame(t.Context(), "shared.txt", "", true)
		check(t, err)
		if gotSub.File != path || len(gotSub.Lines) != 6 || gotSub.Lines[4].Commit != topic {
			t.Fatalf("aliased subdir blame: %+v", gotSub)
		}
		gotAbs, err := f.service.Blame(t.Context(), filepath.Join(aliasRoot, "sub", "shared.txt"), "", true)
		check(t, err)
		if gotAbs.File != path || len(gotAbs.Lines) != 6 || gotAbs.Lines[4].Commit != topic {
			t.Fatalf("aliased abs blame: %+v", gotAbs)
		}
	})
	t.Run("merge history", func(t *testing.T) {
		for _, tc := range []struct {
			start, end int
			commits    []string
		}{{1, 1, []string{local}}, {3, 3, []string{base}}, {5, 5, []string{topic}}, {6, 6, []string{merge}}, {1, 5, []string{base, local, topic}}} {
			result, err := f.service.History(t.Context(), path, tc.start, tc.end, "")
			check(t, err)
			got := make([]string, len(result.Layers))
			for i, layer := range result.Layers {
				got[i] = layer.Commit
			}
			if len(got) > 1 && got[0] != base {
				t.Fatal(result)
			}
			slices.Sort(got)
			slices.Sort(tc.commits)
			if !slices.Equal(got, tc.commits) {
				t.Fatalf("range %d-%d: %+v", tc.start, tc.end, result.Layers)
			}
		}
	})
}
