package rewrite

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arcat0v0/lamel/internal/attribution"
	"github.com/arcat0v0/lamel/internal/config"
	"github.com/arcat0v0/lamel/internal/crypto"
	"github.com/arcat0v0/lamel/internal/gitcli"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type fixture struct {
	t      *testing.T
	ctx    context.Context
	repo   *gitcli.Repo
	cfg    *config.Store
	notes  *NoteStore
	engine *Engine
}

func fixtureAt(t *testing.T, dir string) *fixture {
	t.Helper()
	home := t.TempDir()
	env := []string{"HOME=" + home, "USERPROFILE=" + home, "GIT_CONFIG_GLOBAL=" + filepath.Join(home, "gitconfig"), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "GIT_AUTHOR_NAME=Tester", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_NAME=Tester", "GIT_COMMITTER_EMAIL=test@example.invalid"}
	for _, key := range []string{"PATH", "SystemRoot", "TEMP", "TMP", "TMPDIR", "COMSPEC", "PATHEXT"} {
		if v, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+v)
		}
	}
	repo := gitcli.NewRepo(dir, gitcli.ExecRunner{Env: env})
	cfg := config.NewStore(repo)
	notes := NewNoteStore(repo, cfg, home).WithIdentityLookup(crypto.IdentityLookupOptions{HomeDir: home})
	return &fixture{t, t.Context(), repo, cfg, notes, NewEngine(repo, cfg, notes)}
}

func fresh(t *testing.T) *fixture {
	f := fixtureAt(t, t.TempDir())
	f.git("init", "-b", "main")
	return f
}

func (f *fixture) git(args ...string) string {
	f.t.Helper()
	data, _, err := f.repo.Runner().Run(f.ctx, f.repo.Dir(), nil, args...)
	must(f.t, err)
	return strings.TrimSpace(string(data))
}

func (f *fixture) file(name, body string) {
	f.t.Helper()
	must(f.t, os.WriteFile(filepath.Join(f.repo.Dir(), name), []byte(body), 0600))
}

func (f *fixture) commit(message string) string {
	f.t.Helper()
	f.git("add", "-A")
	f.git("commit", "-m", message)
	return f.git("rev-parse", "HEAD")
}

func doc(path, agent string, start, end int) *attribution.NoteDoc {
	d := attribution.NewNoteDoc()
	id := d.PutActor(attribution.Actor{Kind: attribution.KindAI, Agent: agent, Model: "test"})
	d.Files[path] = attribution.FileAttribution{Spans: []attribution.Span{{Start: start, End: end, ActorID: id}}}
	return d
}

func (f *fixture) expect(sha, path string, line int, agents ...string) {
	f.t.Helper()
	d, ok, err := f.notes.LoadNote(f.ctx, sha)
	must(f.t, err)
	if !ok {
		f.t.Fatal("missing note", sha)
	}
	var got []string
	for _, id := range d.Files[path].LineStack(line) {
		got = append(got, d.Actors[id].Agent)
	}
	if !slices.Equal(got, agents) {
		f.t.Fatalf("%s line %d got %v want %v", path, line, got, agents)
	}
}

func TestParseRewritePairs(t *testing.T) {
	got, err := ParseRewritePairs(strings.NewReader("\nold new extra\r\n\tbefore after\n"))
	must(t, err)
	if !slices.Equal(got, []RewritePair{{"old", "new"}, {"before", "after"}}) {
		t.Fatal(got)
	}
	if _, err = ParseRewritePairs(strings.NewReader("old\n")); err == nil {
		t.Fatal("incomplete pair accepted")
	}
}

func TestAmendAndRebase(t *testing.T) {
	f := fresh(t)
	f.file("base", "base")
	base := f.commit("base")
	f.git("switch", "-c", "topic")
	f.file("f", "old\n")
	old := f.commit("topic")
	must(t, f.notes.SaveNote(f.ctx, old, doc("f", "old", 1, 1)))
	f.file("f", "new\nold\n")
	f.git("commit", "-am", "amended", "--amend")
	amend := f.git("rev-parse", "HEAD")
	must(t, f.notes.SaveNote(f.ctx, amend, doc("f", "overlay", 1, 1)))
	must(t, f.engine.HandlePostRewrite(f.ctx, "amend", []RewritePair{{old, amend}}))
	f.expect(amend, "f", 1, "overlay")
	f.expect(amend, "f", 2, "old")
	f.git("switch", "main")
	f.file("other", "different")
	f.commit("advance")
	f.git("rebase", "--onto", "main", base, "topic")
	rebased := f.git("rev-parse", "HEAD")
	must(t, f.engine.HandlePostRewrite(f.ctx, "rebase", []RewritePair{{amend, rebased}}))
	f.expect(rebased, "f", 2, "old")
}

func TestSquashAndCI(t *testing.T) {
	f := fresh(t)
	f.file("base", "base")
	base := f.commit("base")
	f.git("switch", "-c", "topic")
	f.file("old", "1\n2\n3\n4\n5\n")
	f.file("gone", "x")
	a := f.commit("first")
	d := doc("old", "first", 1, 5)
	d.Files["gone"] = d.Files["old"]
	must(t, f.notes.SaveNote(f.ctx, a, d))
	f.git("mv", "old", "new")
	f.git("rm", "gone")
	f.file("new", "1\nchanged\n3\n4\n5\n")
	b := f.commit("fixup! first")
	must(t, f.notes.SaveNote(f.ctx, b, doc("new", "second", 2, 2)))
	f.git("branch", "pr", b)
	f.git("-c", "sequence.editor=true", "rebase", "-i", "--autosquash", base)
	squashed := f.git("rev-parse", "HEAD")
	must(t, f.engine.HandlePostRewrite(f.ctx, "rebase", []RewritePair{{a, squashed}, {b, squashed}}))
	f.expect(squashed, "new", 2, "first", "second")
	f.git("switch", "main")
	f.git("merge", "--squash", "pr")
	merged := f.commit("integration")
	bare := t.TempDir()
	f.git("init", "--bare", bare)
	f.git("remote", "add", "origin", bare)
	res, err := f.engine.CIMerge(f.ctx, CIMergeOptions{base, "pr", "HEAD", "", true})
	must(t, err)
	if res.MergedSHA != merged || res.FilesAttributed != 1 || res.CommitsProcessed != 2 || !res.Pushed {
		t.Fatal(res)
	}
	f.expect(merged, "new", 1, "first")
	f.expect(merged, "new", 2, "first", "second")
	if _, err = f.engine.CIMerge(f.ctx, CIMergeOptions{BaseSHA: "missing"}); err == nil {
		t.Fatal("unresolved ref accepted")
	}
}

func TestCIMergeWithUpstream(t *testing.T) {
	for _, strategy := range []string{"rebase", "squash"} {
		t.Run(strategy, func(t *testing.T) {
			f := fresh(t)
			f.file("base", "base")
			base := f.commit("base")
			f.git("switch", "-c", "pr")
			f.file("first", "one")
			first := f.commit("first")
			must(t, f.notes.SaveNote(f.ctx, first, doc("first", "one", 1, 1)))
			f.file("second", "two")
			head := f.commit("second")
			must(t, f.notes.SaveNote(f.ctx, head, doc("second", "two", 1, 1)))
			f.git("switch", "main")
			f.file("upstream", "unrelated")
			upstream := f.commit("first")
			if strategy == "rebase" {
				f.git("cherry-pick", first, head)
			} else {
				f.git("merge", "--squash", "pr")
				f.commit("second")
			}
			res, err := f.engine.CIMerge(f.ctx, CIMergeOptions{BaseSHA: base, HeadSHA: head, MergedSHA: "HEAD"})
			must(t, err)
			if res.FilesAttributed != 2 || res.CommitsProcessed != 2 {
				t.Fatal(res)
			}
			f.expect("HEAD", "second", 1, "two")
			if strategy == "rebase" {
				f.expect("HEAD^", "first", 1, "one")
			} else {
				f.expect("HEAD", "first", 1, "one")
			}
			_, ok, err := f.notes.LoadNote(f.ctx, upstream)
			must(t, err)
			if ok {
				t.Fatal("unrelated upstream commit acquired a note")
			}
		})
	}
}

func TestSyncRevokedRecipient(t *testing.T) {
	bob := fresh(t)
	bare := t.TempDir()
	bob.git("init", "--bare", "-b", "main", bare)
	bob.git("remote", "add", "origin", bare)
	bob.file("f", "one")
	sha := bob.commit("base")
	bob.git("push", "origin", "main")
	alice := fixtureAt(t, t.TempDir())
	alice.git("clone", bare, ".")
	cfg := config.DefaultRepoConfig()
	cfg.Encryption = config.EncryptionAge
	var keys []string
	for _, peer := range []*fixture{bob, alice} {
		key, err := crypto.GenerateIdentity()
		must(t, err)
		cfg.AddRecipient(key.PublicKey, "")
		keys = append(keys, key.PublicKey)
		peer.notes = peer.notes.WithIdentityLookup(crypto.IdentityLookupOptions{EnvKey: key.PrivateKey})
		peer.engine = NewEngine(peer.repo, peer.cfg, peer.notes)
	}
	must(t, bob.cfg.Save(bob.ctx, cfg))
	must(t, bob.notes.SaveNote(bob.ctx, sha, doc("f", "one", 1, 1)))
	for _, peer := range []*fixture{bob, alice} {
		_, err := peer.engine.Sync(peer.ctx, SyncOptions{})
		must(t, err)
	}
	alice.expect(sha, "f", 1, "one")
	cfg.RemoveRecipient(keys[1])
	must(t, bob.cfg.Save(bob.ctx, cfg, bob.git("rev-parse", config.ConfigRef)))
	_, err := bob.notes.ReencryptAll(bob.ctx)
	must(t, err)
	configTip := bob.git("rev-parse", config.ConfigRef)
	notesTip := bob.git("rev-parse", config.NotesRef)
	for _, peer := range []*fixture{bob, alice} {
		_, err := peer.engine.Sync(peer.ctx, SyncOptions{})
		must(t, err)
		got, _, err := peer.cfg.Load(peer.ctx)
		must(t, err)
		if !slices.Equal(got.RecipientKeys(), keys[:1]) {
			t.Fatal("sync restored a removed recipient")
		}
		if peer.git("rev-parse", config.ConfigRef) != configTip || peer.git("rev-parse", config.NotesRef) != notesTip {
			t.Fatal("sync did not preserve the rotated ref tips")
		}
	}
	bob.expect(sha, "f", 1, "one")
	if _, _, err := alice.notes.LoadNote(alice.ctx, sha); !errors.Is(err, crypto.ErrDecryptFailed) {
		t.Fatalf("revoked identity got %v, want decryption failure", err)
	}
}

func TestReencryptAll(t *testing.T) {
	f := fresh(t)
	f.file("f", "line")
	sha := f.commit("first")
	d := doc("f", "alpha", 1, 1)
	d.PutActor(attribution.Actor{Kind: attribution.KindUnknown})
	must(t, f.notes.SaveNote(f.ctx, sha, d))
	if len(d.Actors) != 2 {
		t.Fatal("input mutated")
	}
	key, err := crypto.GenerateIdentity()
	must(t, err)
	cfg := config.DefaultRepoConfig()
	cfg.Encryption = config.EncryptionAge
	cfg.AddRecipient(key.PublicKey, "one")
	must(t, f.cfg.Save(f.ctx, cfg))
	n, err := f.notes.ReencryptAll(f.ctx)
	must(t, err)
	if n != 1 {
		t.Fatal(n)
	}
	raw, _, err := f.repo.ReadNote(f.ctx, config.NotesRef, sha)
	must(t, err)
	if !crypto.IsAgeEncrypted(raw) {
		t.Fatal("expected ciphertext")
	}
	if _, _, err = f.notes.LoadNote(f.ctx, sha); !errors.Is(err, crypto.ErrIdentityNotFound) {
		t.Fatal(err)
	}
	wrong, err := crypto.GenerateIdentity()
	must(t, err)
	other := f.notes.WithIdentityLookup(crypto.IdentityLookupOptions{EnvKey: wrong.PrivateKey})
	if _, _, err = other.LoadNote(f.ctx, sha); !errors.Is(err, crypto.ErrDecryptFailed) {
		t.Fatal(err)
	}
	tip := f.git("rev-parse", config.NotesRef)
	if n, err = other.ReencryptAll(f.ctx); err == nil || n != 0 || f.git("rev-parse", config.NotesRef) != tip {
		t.Fatal("failed rewrite changed ref")
	}
	f.notes = f.notes.WithIdentityLookup(crypto.IdentityLookupOptions{EnvKey: key.PrivateKey})
	f.expect(sha, "f", 1, "alpha")
	must(t, f.cfg.Save(f.ctx, config.DefaultRepoConfig()))
	n, err = f.notes.ReencryptAll(f.ctx)
	must(t, err)
	raw, _, err = f.repo.ReadNote(f.ctx, config.NotesRef, sha)
	must(t, err)
	if n != 1 || crypto.IsAgeEncrypted(raw) {
		t.Fatal("expected plaintext")
	}
	must(t, f.notes.SaveNote(f.ctx, sha, nil))
	_, ok, err := f.notes.LoadNote(f.ctx, sha)
	must(t, err)
	if ok {
		t.Fatal("note survived removal")
	}
}

func TestSyncAcrossClones(t *testing.T) {
	a := fresh(t)
	bare := t.TempDir()
	a.git("init", "--bare", "-b", "main", bare)
	a.git("remote", "add", "origin", bare)
	a.file("f", "1\n2\n")
	sha := a.commit("base")
	var oneSided []string
	for _, label := range []string{"remote only", "local only", "shared"} {
		a.git("commit", "--allow-empty", "-m", label)
		oneSided = append(oneSided, a.git("rev-parse", "HEAD"))
	}
	a.git("push", "origin", "main")
	b := fixtureAt(t, t.TempDir())
	b.git("clone", bare, ".")
	keyA, err := crypto.GenerateIdentity()
	must(t, err)
	keyB, err := crypto.GenerateIdentity()
	must(t, err)
	for i, f := range []*fixture{a, b} {
		key := []*crypto.GeneratedKey{keyA, keyB}[i]
		cfg := config.DefaultRepoConfig()
		cfg.Encryption = config.EncryptionAge
		cfg.AddRecipient(key.PublicKey, "")
		must(t, f.cfg.Save(f.ctx, cfg))
		must(t, f.cfg.EnsureFetchRefspecs(f.ctx, "origin"))
		f.notes = f.notes.WithIdentityLookup(crypto.IdentityLookupOptions{EnvKey: keyA.PrivateKey + "\n" + keyB.PrivateKey})
		f.engine = NewEngine(f.repo, f.cfg, f.notes)
		end := []int{1, 10}[i]
		must(t, f.notes.SaveNote(f.ctx, sha, doc("f", []string{"one", "two"}[i], i+1, end)))
		must(t, f.notes.SaveNote(f.ctx, oneSided[i], doc("f", "single", 1, 1)))
		raw, err := doc("f", "equal", 2, 2).EncodeJSON()
		must(t, err)
		must(t, f.repo.WriteNote(f.ctx, config.NotesRef, oneSided[2], raw))
	}
	wantBlobs := make([]string, 3)
	for i, source := range []*fixture{a, b, b} {
		wantBlobs[i] = source.git("notes", "--ref="+config.NotesRef, "list", oneSided[i])
	}
	_, err = a.engine.Sync(a.ctx, SyncOptions{})
	must(t, err)
	local := b.git("rev-parse", config.NotesRef)
	remote := a.git("rev-parse", config.NotesRef)
	res, err := b.engine.Sync(b.ctx, SyncOptions{})
	must(t, err)
	if res.NotesMerged != 1 || !res.ConfigMerged || !res.Pushed || len(res.Warnings) > 0 {
		t.Fatal(res)
	}
	if b.git("show", "-s", "--format=%P", config.NotesRef) != local+" "+remote {
		t.Fatal("incorrect parents")
	}
	if refs := b.git("for-each-ref", "--format=%(refname)", "refs/notes"); len(strings.Fields(refs)) != 2 {
		t.Fatal(refs)
	}
	c := fixtureAt(t, t.TempDir())
	c.git("clone", bare, ".")
	_, err = c.engine.Sync(c.ctx, SyncOptions{})
	must(t, err)
	raw, _, err := c.repo.ReadNote(c.ctx, config.NotesRef, sha)
	must(t, err)
	if !crypto.IsAgeEncrypted(raw) {
		t.Fatal("expected ciphertext")
	}
	for _, k := range []*crypto.GeneratedKey{keyA, keyB} {
		c.notes = c.notes.WithIdentityLookup(crypto.IdentityLookupOptions{EnvKey: k.PrivateKey})
		c.expect(sha, "f", 1, "one")
		c.expect(sha, "f", 2, "two")
		c.expect(sha, "f", 3)
	}
	for i, commit := range oneSided {
		if got := c.git("notes", "--ref="+config.NotesRef, "list", commit); got != wantBlobs[i] {
			t.Fatalf("note blob for %s changed to %s", commit, got)
		}
	}
}

func TestBestEffort(t *testing.T) {
	f := fresh(t)
	check := func() {
		t.Helper()
		res, err := f.engine.Sync(f.ctx, SyncOptions{BestEffort: true})
		must(t, err)
		if len(res.Warnings) == 0 || res.Pushed {
			t.Fatal(res)
		}
		if _, err = f.engine.Sync(f.ctx, SyncOptions{}); err == nil {
			t.Fatal("expected strict sync to fail")
		}
	}
	check()
	f.git("remote", "add", "origin", filepath.Join(t.TempDir(), "missing"))
	check()
	bare := t.TempDir()
	f.git("init", "--bare", bare)
	f.git("remote", "set-url", "origin", bare)
	f.git("remote", "set-url", "--push", "origin", filepath.Join(t.TempDir(), "missing"))
	must(t, f.cfg.Save(f.ctx, config.DefaultRepoConfig()))
	check()
}
