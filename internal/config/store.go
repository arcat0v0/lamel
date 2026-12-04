package config

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/arcat0v0/lamel/internal/gitcli"
	"slices"
	"strconv"
	"strings"
)

type Store struct{ repo *gitcli.Repo }

func NewStore(r *gitcli.Repo) *Store { return &Store{r} }

func (s *Store) Load(ctx context.Context) (RepoConfig, bool, error) {
	tip, ok, err := s.repo.ResolveRef(ctx, ConfigRef)
	if err != nil {
		return RepoConfig{}, false, err
	}
	if !ok {
		return DefaultRepoConfig(), false, nil
	}
	data, ok, err := s.repo.ReadRefBlob(ctx, tip, ConfigFileName)
	if err != nil {
		return RepoConfig{}, false, err
	}
	if !ok {
		return RepoConfig{}, false, fmt.Errorf("%s is missing from %s", ConfigFileName, ConfigRef)
	}
	var cfg RepoConfig
	if err = json.Unmarshal(data, &cfg); err != nil {
		return RepoConfig{}, false, err
	}
	if err = cfg.Validate(); err != nil {
		return RepoConfig{}, false, err
	}
	return cfg, true, nil
}

func (s *Store) Save(ctx context.Context, cfg RepoConfig, parents ...string) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return s.repo.WriteRefBlob(ctx, ConfigRef, ConfigFileName, data, parents, "Update lamel configuration")
}

func (s *Store) IsEnabled(ctx context.Context) (bool, error) {
	value, ok, err := s.repo.ConfigGet(ctx, "lamel.enabled")
	if !ok || err != nil {
		return false, err
	}
	switch strings.ToLower(value) {
	case "true", "yes", "on", "1":
		return true, nil
	case "false", "no", "off", "0", "":
		return false, nil
	}
	return false, fmt.Errorf("invalid lamel.enabled value %q", value)
}

func (s *Store) SetEnabled(ctx context.Context, enabled bool) error {
	return s.repo.ConfigSet(ctx, "lamel.enabled", strconv.FormatBool(enabled))
}

func (s *Store) IdentityFile(ctx context.Context) (string, bool, error) {
	return s.repo.ConfigGetPath(ctx, "lamel.identityFile")
}

func (s *Store) SetIdentityFile(ctx context.Context, path string) error {
	return s.repo.ConfigSet(ctx, "lamel.identityFile", path)
}

func (s *Store) EnsureFetchRefspecs(ctx context.Context, remote string) error {
	key := "remote." + remote + ".fetch"
	existing, err := s.repo.ConfigGetAll(ctx, key)
	if err != nil {
		return err
	}
	for _, ref := range []string{NotesRef, ConfigRef} {
		spec := "+" + ref + ":" + ref
		if !slices.Contains(existing, spec) {
			if err := s.repo.ConfigAdd(ctx, key, spec); err != nil {
				return err
			}
		}
	}
	return nil
}
