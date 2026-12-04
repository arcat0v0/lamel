package rewrite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/arcat0v0/lamel/internal/attribution"
	"github.com/arcat0v0/lamel/internal/config"
	"github.com/arcat0v0/lamel/internal/gitcli"
)

type SyncOptions struct {
	Remote     string
	BestEffort bool
}

type SyncResult struct {
	Remote       string   `json:"remote"`
	NotesMerged  int      `json:"notes_merged"`
	ConfigMerged bool     `json:"config_merged"`
	Pushed       bool     `json:"pushed"`
	Warnings     []string `json:"warnings,omitempty"`
}

func (e *Engine) fetch(ctx context.Context, remote, ref, tracking string) (string, error) {
	runner := e.repo.Runner()
	_, _, err := runner.Run(ctx, e.repo.Dir(), nil, "ls-remote", "--exit-code", "--refs", "--", remote, ref)
	var cmdErr *gitcli.CommandError
	if errors.As(err, &cmdErr) && cmdErr.ExitCode == 2 {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	_, _, err = runner.Run(ctx, e.repo.Dir(), nil, "fetch", "--refmap=", "--no-tags", "--no-write-fetch-head", "--", remote, ref+":"+tracking)
	if err != nil {
		return "", err
	}
	tip, ok, err := e.repo.ResolveRef(ctx, tracking)
	if err == nil && !ok {
		return "", fmt.Errorf("fetch did not produce %s", tracking)
	}
	return tip, err
}

func (e *Engine) configAt(ctx context.Context, tip string) (config.RepoConfig, error) {
	var cfg config.RepoConfig
	raw, ok, err := e.repo.ReadRefBlob(ctx, tip, config.ConfigFileName)
	if err != nil {
		return cfg, err
	}
	if !ok {
		return cfg, fmt.Errorf("missing %s at %s", config.ConfigFileName, tip)
	}
	if err = json.Unmarshal(raw, &cfg); err != nil {
		return cfg, err
	}
	return cfg, cfg.Validate()
}

func (e *Engine) mergeConfig(ctx context.Context, local, remote string) error {
	theirs, err := e.configAt(ctx, remote)
	if err != nil {
		return err
	}
	if local == "" {
		return publish(ctx, e.repo, config.ConfigRef, remote, "")
	}
	ours, err := e.configAt(ctx, local)
	if err != nil {
		return err
	}
	merged := config.MergeRepoConfigs(ours, theirs)
	data, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return err
	}
	staged := temporaryRef()
	defer e.repo.DeleteRef(context.WithoutCancel(ctx), staged)
	if err = e.repo.WriteRefBlob(ctx, staged, config.ConfigFileName, data, []string{local, remote}, "Merge lamel configuration"); err != nil {
		return err
	}
	return publish(ctx, e.repo, config.ConfigRef, staged, local)
}

func (e *Engine) mergeConflict(ctx context.Context, cfg config.RepoConfig, sha, local, remote string) (string, error) {
	a, err := e.notes.readBlob(ctx, local)
	if err != nil {
		return "", err
	}
	b, err := e.notes.readBlob(ctx, remote)
	if err != nil {
		return "", err
	}
	if _, ok, err := e.repo.ResolveRef(ctx, sha+"^{commit}"); err != nil {
		return "", err
	} else if !ok {
		return "", fmt.Errorf("missing annotated commit %s", sha)
	}
	selected := paths{}
	selected.addDoc(a)
	selected.addDoc(b)
	counts := map[string]int{}
	for path := range selected {
		lines, _, err := e.fileLines(ctx, sha, path)
		if err != nil {
			return "", err
		}
		counts[path] = len(lines)
	}
	merged, err := attribution.MergeNoteDocsWithLineCounts(a, b, counts)
	if err != nil || merged.IsEmpty() {
		return "", err
	}
	return e.notes.hashDoc(ctx, cfg, merged)
}

func (e *Engine) mergeNotes(ctx context.Context, cfg config.RepoConfig, local, remote, tracking string) (int, error) {
	if local == "" {
		return 0, publish(ctx, e.repo, config.NotesRef, remote, "")
	}
	entries, err := e.repo.ListNotes(ctx, config.NotesRef)
	if err != nil {
		return 0, err
	}
	incoming, err := e.repo.ListNotes(ctx, tracking)
	if err != nil {
		return 0, err
	}
	n := 0
	for sha, blob := range incoming {
		switch existing := entries[sha]; existing {
		case "":
			entries[sha] = blob
		case blob:
		default:
			merged, err := e.mergeConflict(ctx, cfg, sha, existing, blob)
			if err != nil {
				return 0, fmt.Errorf("merge note on %s: %w", sha, err)
			}
			if merged == "" {
				delete(entries, sha)
			} else {
				entries[sha] = merged
			}
			n++
		}
	}
	err = e.notes.writeTree(ctx, entries, []string{local, remote}, "Merge lamel attribution notes")
	if err != nil {
		return 0, err
	}
	return n, nil
}

func (e *Engine) isAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	_, _, err := e.repo.Runner().Run(ctx, e.repo.Dir(), nil, "merge-base", "--is-ancestor", ancestor, descendant)
	var cmdErr *gitcli.CommandError
	if errors.As(err, &cmdErr) && cmdErr.ExitCode == 1 {
		return false, nil
	}
	return err == nil, err
}

func (e *Engine) syncRef(ctx context.Context, res *SyncResult, cfg config.RepoConfig, ref, local, remote, tracking string) error {
	if local != "" {
		ahead, err := e.isAncestor(ctx, remote, local)
		if err != nil || ahead {
			return err
		}
		behind, err := e.isAncestor(ctx, local, remote)
		if err != nil {
			return err
		}
		if behind {
			return publish(ctx, e.repo, ref, remote, local)
		}
	}
	if ref == config.ConfigRef {
		if err := e.mergeConfig(ctx, local, remote); err != nil {
			return err
		}
		res.ConfigMerged = true
		return nil
	}
	var err error
	res.NotesMerged, err = e.mergeNotes(ctx, cfg, local, remote, tracking)
	return err
}

func (e *Engine) Sync(ctx context.Context, opts SyncOptions) (*SyncResult, error) {
	res := &SyncResult{Remote: remoteName(opts.Remote)}
	remoteFailure := func(err error) (*SyncResult, error) {
		if opts.BestEffort {
			res.Warnings = append(res.Warnings, err.Error())
			return res, nil
		}
		return res, err
	}
	ok, err := e.repo.RemoteExists(ctx, res.Remote)
	if err != nil {
		return remoteFailure(err)
	}
	if !ok {
		return remoteFailure(fmt.Errorf("remote %q does not exist", res.Remote))
	}
	var refs []string
	var cfg config.RepoConfig
	for _, ref := range []string{config.ConfigRef, config.NotesRef} {
		tracking := temporaryRef()
		defer e.repo.DeleteRef(context.WithoutCancel(ctx), tracking)
		remote, err := e.fetch(ctx, res.Remote, ref, tracking)
		if err != nil {
			return remoteFailure(err)
		}
		local, _, err := e.repo.ResolveRef(ctx, ref)
		if err != nil {
			return res, err
		}
		if remote != "" && remote != local {
			if err = e.syncRef(ctx, res, cfg, ref, local, remote, tracking); err != nil {
				return res, err
			}
		}
		if ref == config.ConfigRef {
			cfg, _, err = e.cfg.Load(ctx)
			if err != nil {
				return res, err
			}
		}
		if remote != "" || local != "" {
			refs = append(refs, ref)
		}
	}
	if len(refs) > 0 {
		if err = e.repo.Push(ctx, res.Remote, refs...); err != nil {
			return remoteFailure(err)
		}
		res.Pushed = true
	}
	return res, nil
}
