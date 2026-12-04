package rewrite

import (
	"context"
	"crypto/rand"
	"fmt"

	"github.com/arcat0v0/lamel/internal/attribution"
	"github.com/arcat0v0/lamel/internal/config"
	"github.com/arcat0v0/lamel/internal/crypto"
	"github.com/arcat0v0/lamel/internal/gitcli"
)

type NoteStore struct {
	repo    *gitcli.Repo
	cfg     *config.Store
	homeDir string
	lookup  *crypto.IdentityLookupOptions
}

func NewNoteStore(repo *gitcli.Repo, cfgStore *config.Store, homeDir string) *NoteStore {
	return &NoteStore{repo: repo, cfg: cfgStore, homeDir: homeDir}
}

func (s NoteStore) WithIdentityLookup(opts crypto.IdentityLookupOptions) *NoteStore {
	s.lookup = &opts
	return &s
}

func (s *NoteStore) LoadNote(ctx context.Context, sha string) (*attribution.NoteDoc, bool, error) {
	raw, ok, err := s.repo.ReadNote(ctx, config.NotesRef, sha)
	if err != nil || !ok {
		return nil, false, err
	}
	d, err := s.DecodeNoteBytes(ctx, raw)
	return d, true, err
}

func (s *NoteStore) SaveNote(ctx context.Context, sha string, doc *attribution.NoteDoc) error {
	if doc.IsEmpty() {
		return s.repo.RemoveNote(ctx, config.NotesRef, sha)
	}
	cfg, _, err := s.cfg.Load(ctx)
	if err != nil {
		return err
	}
	raw, err := s.EncodeNoteBytes(ctx, cfg, doc)
	if err != nil {
		return err
	}
	return s.repo.WriteNote(ctx, config.NotesRef, sha, raw)
}

func (s *NoteStore) decrypter(ctx context.Context) (*crypto.AgeCodec, error) {
	if s.lookup != nil {
		ids, _, err := crypto.LoadIdentities(*s.lookup)
		if err != nil {
			return nil, err
		}
		return crypto.NewAgeCodec(nil, ids)
	}
	path, _, err := s.cfg.IdentityFile(ctx)
	if err != nil {
		return nil, err
	}
	ids, _, err := crypto.LoadIdentitiesFromEnv(path, s.homeDir)
	if err != nil {
		return nil, err
	}
	return crypto.NewAgeCodec(nil, ids)
}

func (s *NoteStore) DecodeNoteBytes(ctx context.Context, raw []byte) (*attribution.NoteDoc, error) {
	if crypto.IsAgeEncrypted(raw) {
		codec, err := s.decrypter(ctx)
		if err != nil {
			return nil, err
		}
		raw, err = codec.Decode(raw)
		if err != nil {
			return nil, err
		}
	}
	return attribution.DecodeJSON(raw)
}

func (s *NoteStore) EncodeNoteBytes(ctx context.Context, cfg config.RepoConfig, doc *attribution.NoteDoc) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, fmt.Errorf("missing note document")
	}
	d := doc.Clone()
	d.Prune()
	raw, err := d.EncodeJSON()
	if err != nil || cfg.Encryption != config.EncryptionAge {
		return raw, err
	}
	codec, err := crypto.NewAgeCodec(cfg.RecipientKeys(), nil)
	if err != nil {
		return nil, err
	}
	return codec.Encode(raw)
}

func (s *NoteStore) readBlob(ctx context.Context, oid string) (*attribution.NoteDoc, error) {
	data, ok, err := s.repo.ReadBlob(ctx, oid)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("missing note blob %s", oid)
	}
	return s.DecodeNoteBytes(ctx, data)
}

func (s *NoteStore) hashDoc(ctx context.Context, cfg config.RepoConfig, d *attribution.NoteDoc) (string, error) {
	raw, err := s.EncodeNoteBytes(ctx, cfg, d)
	if err != nil {
		return "", err
	}
	return s.repo.HashObject(ctx, raw)
}

func temporaryRef() string { return "refs/notes/lamel-sync/" + rand.Text() }
func publish(ctx context.Context, repo *gitcli.Repo, ref, tip, expected string) error {
	_, _, err := repo.Runner().Run(ctx, repo.Dir(), nil, "update-ref", ref, tip, expected)
	return err
}

func (s *NoteStore) writeTree(ctx context.Context, entries map[string]string, parents []string, message string) error {
	ref := temporaryRef()
	defer s.repo.DeleteRef(context.WithoutCancel(ctx), ref)
	if err := s.repo.WriteNotesTree(ctx, ref, parents, entries, message); err != nil {
		return err
	}
	return publish(ctx, s.repo, config.NotesRef, ref, parents[0])
}

func (s *NoteStore) ReencryptAll(ctx context.Context) (int, error) {
	tip, ok, err := s.repo.ResolveRef(ctx, config.NotesRef)
	if err != nil || !ok {
		return 0, err
	}
	cfg, _, err := s.cfg.Load(ctx)
	if err != nil {
		return 0, err
	}
	entries, err := s.repo.ListNotes(ctx, config.NotesRef)
	if err != nil || len(entries) == 0 {
		return 0, err
	}
	for sha, blob := range entries {
		d, err := s.readBlob(ctx, blob)
		if err != nil {
			return 0, fmt.Errorf("read note on %s: %w", sha, err)
		}
		entries[sha], err = s.hashDoc(ctx, cfg, d)
		if err != nil {
			return 0, err
		}
	}
	if err = s.writeTree(ctx, entries, []string{tip}, "Reencode lamel attribution notes"); err != nil {
		return 0, err
	}
	return len(entries), nil
}
