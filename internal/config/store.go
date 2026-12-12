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

type EnabledState struct {
	Enabled bool   `json:"enabled"`
	Source  string `json:"source"`
	Local   *bool  `json:"local,omitempty"`
	Global  *bool  `json:"global,omitempty"`
	InRepo  bool   `json:"in_repo"`
}

func parseBool(key, value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "true", "yes", "on", "1":
		return true, nil
	case "false", "no", "off", "0", "":
		return false, nil
	}
	return false, fmt.Errorf("invalid %s value %q", key, value)
}

func (s *Store) IsEnabled(ctx context.Context) (bool, error) {
	value, ok, err := s.repo.ConfigGet(ctx, "lamel.enabled")
	if !ok || err != nil {
		return false, err
	}
	return parseBool("lamel.enabled", value)
}

func (s *Store) SetEnabled(ctx context.Context, enabled bool) error {
	return s.repo.ConfigSet(ctx, "lamel.enabled", strconv.FormatBool(enabled))
}

func (s *Store) GlobalEnabled(ctx context.Context) (bool, bool, error) {
	value, ok, err := s.repo.ConfigGetGlobal(ctx, "lamel.enabled")
	if !ok || err != nil {
		return false, false, err
	}
	v, err := parseBool("lamel.enabled", value)
	return v, true, err
}

func (s *Store) SetGlobalEnabled(ctx context.Context, enabled bool) error {
	return s.repo.ConfigSetGlobal(ctx, "lamel.enabled", strconv.FormatBool(enabled))
}

func (s *Store) LocalEnabled(ctx context.Context) (bool, bool, error) {
	value, ok, err := s.repo.ConfigGetLocal(ctx, "lamel.enabled")
	if !ok || err != nil {
		return false, false, err
	}
	v, err := parseBool("lamel.enabled", value)
	return v, true, err
}

func (s *Store) ResolveEnabledState(ctx context.Context, inRepo bool) (EnabledState, error) {
	state := EnabledState{Source: "default", InRepo: inRepo}
	if globalVal, ok, err := s.GlobalEnabled(ctx); err != nil {
		return EnabledState{}, err
	} else if ok {
		v := globalVal
		state.Global = &v
		state.Enabled = v
		state.Source = "global"
	}
	if !inRepo {
		return state, nil
	}
	if localVal, ok, err := s.LocalEnabled(ctx); err != nil {
		return EnabledState{}, err
	} else if ok {
		v := localVal
		state.Local = &v
		state.Enabled = v
		state.Source = "local"
		return state, nil
	}
	if state.Global == nil {
		enabled, err := s.IsEnabled(ctx)
		if err != nil {
			return EnabledState{}, err
		}
		if enabled {
			state.Enabled = true
			state.Source = "inherited"
		}
	}
	return state, nil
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
