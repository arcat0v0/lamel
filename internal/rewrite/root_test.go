package rewrite

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/arcat0v0/lamel/internal/attribution"
	"github.com/arcat0v0/lamel/internal/config"
	"github.com/arcat0v0/lamel/internal/crypto"
)

func TestRootSquashWithFileReplacedByDirectory(t *testing.T) {
	f := fresh(t)
	f.file("item", "before")
	a := f.commit("initial")
	must(t, f.notes.SaveNote(f.ctx, a, doc("item", "old", 1, 1)))
	f.git("rm", "item")
	must(t, os.Mkdir(filepath.Join(f.repo.Dir(), "item"), 0700))
	f.file("item/child", "after")
	b := f.commit("fixup! initial")
	must(t, f.notes.SaveNote(f.ctx, b, doc("item/child", "new", 1, 1)))
	f.git("-c", "sequence.editor=true", "rebase", "-i", "--root", "--autosquash")
	tip := f.git("rev-parse", "HEAD")
	must(t, f.engine.HandlePostRewrite(f.ctx, "rebase", []RewritePair{{a, tip}, {b, tip}}))
	f.expect(tip, "item/child", 1, "new")
}

func TestEncryptedCIExistingStack(t *testing.T) {
	f := fresh(t)
	f.file("base", "base")
	base := f.commit("base")
	key, err := crypto.GenerateIdentity()
	must(t, err)
	cfg := config.DefaultRepoConfig()
	cfg.Encryption = config.EncryptionAge
	cfg.AddRecipient(key.PublicKey, "")
	must(t, f.cfg.Save(f.ctx, cfg))
	f.notes = f.notes.WithIdentityLookup(crypto.IdentityLookupOptions{EnvKey: key.PrivateKey})
	f.engine = NewEngine(f.repo, f.cfg, f.notes)
	f.git("switch", "-c", "topic")
	f.file("f", "line")
	head := f.commit("stack")
	d := doc("f", "first", 1, 1)
	d.Files["f"] = attribution.FileAttribution{AllStack: []string{d.Files["f"].LineActor(1), d.PutActor(attribution.Actor{Kind: attribution.KindAI, Agent: "second", Model: "test"})}}
	must(t, f.notes.SaveNote(f.ctx, head, d))
	f.git("switch", "main")
	f.git("merge", "--squash", "topic")
	merged := f.commit("merge")
	_, err = f.engine.CIMerge(f.ctx, CIMergeOptions{BaseSHA: base, HeadSHA: head, MergedSHA: merged})
	must(t, err)
	data, ok, err := f.repo.ReadNote(f.ctx, config.NotesRef, merged)
	must(t, err)
	if !ok || !crypto.IsAgeEncrypted(data) {
		t.Fatal("missing encrypted merge note")
	}
	f.expect(merged, "f", 1, "first", "second")
}
