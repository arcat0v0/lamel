package config

import (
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

func TestConfigRules(t *testing.T) {
	cfg := DefaultRepoConfig()
	check(t, cfg.Validate())
	for _, bad := range []RepoConfig{{Version: 2, Encryption: "none"}, {Version: 1, Encryption: "bad"}, {Version: 1, Encryption: "age"}, {Version: 1, Encryption: "none", Recipients: []Recipient{{Key: ""}}}, {Version: 1, Encryption: "none", Recipients: []Recipient{{Key: "ssh"}}}, {Version: 1, Encryption: "age", Recipients: []Recipient{{Key: "age1a"}, {Key: "age1a"}}}} {
		if bad.Validate() == nil {
			t.Fatal(bad)
		}
	}
	if !cfg.AddRecipient(" age1b ", " Bob ") || !cfg.AddRecipient("age1a", "") || cfg.AddRecipient("age1b", "Bob") || !cfg.AddRecipient("age1b", "B") {
		t.Fatal(cfg)
	}
	other := RepoConfig{Version: 1, Encryption: "age", Recipients: []Recipient{{Key: "age1b", Label: "A"}, {Key: "age1c"}}}
	merged := MergeRepoConfigs(cfg, other)
	if !reflect.DeepEqual(merged, MergeRepoConfigs(other, cfg)) || merged.Encryption != "age" || !reflect.DeepEqual(merged.RecipientKeys(), []string{"age1a", "age1b", "age1c"}) {
		t.Fatal(merged)
	}
	if !cfg.RemoveRecipient("age1a") || cfg.RemoveRecipient("age1a") {
		t.Fatal(cfg)
	}
}

func TestStore(t *testing.T) {
	r := testRepo(t)
	ctx := t.Context()
	s := NewStore(r)
	cfg, ok, err := s.Load(ctx)
	check(t, err)
	if ok || cfg.Encryption != EncryptionNone {
		t.Fatal(cfg, ok)
	}
	enabled, err := s.IsEnabled(ctx)
	check(t, err)
	if enabled {
		t.Fatal(enabled)
	}
	check(t, s.SetEnabled(ctx, true))
	enabled, err = s.IsEnabled(ctx)
	check(t, err)
	if !enabled {
		t.Fatal(enabled)
	}
	check(t, s.SetIdentityFile(ctx, "my key"))
	path, ok, err := s.IdentityFile(ctx)
	check(t, err)
	if !ok || path != "my key" {
		t.Fatal(path, ok)
	}
	cfg.Encryption = EncryptionAge
	if s.Save(ctx, cfg) == nil {
		t.Fatal("accepted invalid config")
	}
	cfg.AddRecipient("age1test", "A")
	check(t, s.Save(ctx, cfg))
	tip := git(t, r, "rev-parse", ConfigRef)
	cfg.AddRecipient("age1other", "B")
	check(t, s.Save(ctx, cfg))
	parents, err := r.CommitParents(ctx, ConfigRef)
	check(t, err)
	if !reflect.DeepEqual(parents, []string{tip}) {
		t.Fatal(parents)
	}
	got, ok, err := s.Load(ctx)
	check(t, err)
	if !ok || !reflect.DeepEqual(got, cfg) {
		t.Fatal(got)
	}
	if status := git(t, r, "status", "--porcelain"); status != "" {
		t.Fatal(status)
	}
	check(t, s.EnsureFetchRefspecs(ctx, "origin"))
	check(t, s.EnsureFetchRefspecs(ctx, "origin"))
	specs, err := r.ConfigGetAll(ctx, "remote.origin.fetch")
	check(t, err)
	if !reflect.DeepEqual(specs, []string{"+" + NotesRef + ":" + NotesRef, "+" + ConfigRef + ":" + ConfigRef}) {
		t.Fatal(specs)
	}
	check(t, r.WriteRefBlob(ctx, ConfigRef, ConfigFileName, []byte("{"), nil, "broken"))
	if _, _, err = s.Load(ctx); err == nil {
		t.Fatal("accepted corrupt config")
	}
}

func TestGlobalAndLocalEnabled(t *testing.T) {
	r := testRepo(t)
	ctx := t.Context()
	s := NewStore(r)

	state, err := s.ResolveEnabledState(ctx, true)
	check(t, err)
	if state.Enabled || state.Source != "default" || state.Global != nil || state.Local != nil || !state.InRepo {
		t.Fatalf("initial state: %+v", state)
	}

	check(t, s.SetGlobalEnabled(ctx, true))
	globalVal, globalSet, err := s.GlobalEnabled(ctx)
	check(t, err)
	if !globalSet || !globalVal {
		t.Fatalf("global enabled: %v %v", globalVal, globalSet)
	}
	enabled, err := s.IsEnabled(ctx)
	check(t, err)
	if !enabled {
		t.Fatal("expected repo to inherit global enabled=true")
	}
	state, err = s.ResolveEnabledState(ctx, true)
	check(t, err)
	if !state.Enabled || state.Source != "global" || state.Global == nil || !*state.Global || state.Local != nil {
		t.Fatalf("inherited state: %+v", state)
	}

	check(t, s.SetEnabled(ctx, false))
	enabled, err = s.IsEnabled(ctx)
	check(t, err)
	if enabled {
		t.Fatal("expected local enabled=false to override global enabled=true")
	}
	state, err = s.ResolveEnabledState(ctx, true)
	check(t, err)
	if state.Enabled || state.Source != "local" || state.Local == nil || *state.Local || state.Global == nil || !*state.Global {
		t.Fatalf("local override state: %+v", state)
	}

	check(t, s.SetGlobalEnabled(ctx, false))
	check(t, s.SetEnabled(ctx, true))
	enabled, err = s.IsEnabled(ctx)
	check(t, err)
	if !enabled {
		t.Fatal("expected local enabled=true to override global enabled=false")
	}
	state, err = s.ResolveEnabledState(ctx, true)
	check(t, err)
	if !state.Enabled || state.Source != "local" || state.Local == nil || !*state.Local || state.Global == nil || *state.Global {
		t.Fatalf("local enable override state: %+v", state)
	}

	outside := gitcli.NewRepo(t.TempDir(), r.Runner())
	outsideStore := NewStore(outside)
	state, err = outsideStore.ResolveEnabledState(ctx, false)
	check(t, err)
	if state.Enabled || state.Source != "global" || state.InRepo || state.Local != nil || state.Global == nil || *state.Global {
		t.Fatalf("outside repo state: %+v", state)
	}

	check(t, outsideStore.SetGlobalEnabled(ctx, true))
	state, err = outsideStore.ResolveEnabledState(ctx, false)
	check(t, err)
	if !state.Enabled || state.Source != "global" || state.InRepo {
		t.Fatalf("outside repo enabled state: %+v", state)
	}

	git(t, r, "config", "--local", "lamel.enabled", "maybe")
	if _, err := s.IsEnabled(ctx); err == nil {
		t.Fatal("expected invalid lamel.enabled error")
	}
}
