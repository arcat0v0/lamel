package hook

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/arcat0v0/lamel/internal/config"
	"github.com/arcat0v0/lamel/internal/gitcli"
	"github.com/arcat0v0/lamel/internal/rewrite"
	"github.com/arcat0v0/lamel/internal/worktree"
)

const (
	HookPostCommit  = "post-commit"
	HookPostRewrite = "post-rewrite"
	HookPrePush     = "pre-push"
	BlockStart      = "# >>> lamel hook >>>"
	BlockEnd        = "# <<< lamel hook <<<"
)

type InstallResult struct {
	Hook   string `json:"hook"`
	Path   string `json:"path"`
	Action string `json:"action"`
}

type AutoInstallResult struct {
	HooksDir  string          `json:"hooks_dir"`
	Installed bool            `json:"installed"`
	Skipped   bool            `json:"skipped"`
	Custom    bool            `json:"custom"`
	Results   []InstallResult `json:"results,omitempty"`
}

type Manager struct {
	repo    *gitcli.Repo
	cfg     *config.Store
	tracker *worktree.Tracker
	engine  *rewrite.Engine
	notes   *rewrite.NoteStore
}

func NewManager(repo *gitcli.Repo, cfg *config.Store, tracker *worktree.Tracker, engine *rewrite.Engine, notes *rewrite.NoteStore) *Manager {
	if cfg == nil {
		cfg = config.NewStore(repo)
	}
	if tracker == nil {
		tracker = worktree.NewTracker(repo)
	}
	if notes == nil {
		home, _ := os.UserHomeDir()
		notes = rewrite.NewNoteStore(repo, cfg, home)
	}
	if engine == nil {
		engine = rewrite.NewEngine(repo, cfg, notes)
	}
	return &Manager{repo, cfg, tracker, engine, notes}
}

func (m *Manager) HooksDir(ctx context.Context) (string, error) {
	path, set, err := m.repo.ConfigGetPath(ctx, "core.hooksPath")
	if err != nil {
		return "", err
	}
	if set {
		if filepath.IsAbs(path) {
			return filepath.Clean(path), nil
		}
		root, err := m.repo.TopLevel(ctx)
		if err != nil {
			return "", err
		}
		return filepath.Join(root, path), nil
	}
	common, err := m.repo.CommonGitDir(ctx)
	if err != nil {
		return "", err
	}
	return filepath.Join(common, "hooks"), nil
}

func (m *Manager) run(ctx context.Context, hook string, stderr io.Writer, work func() error) int {
	enabled, err := m.cfg.IsEnabled(ctx)
	if err == nil && enabled {
		err = work()
	}
	if err != nil {
		warn(stderr, hook, err.Error())
	}
	return 0
}

func warn(w io.Writer, hook, message string) {
	fmt.Fprintf(w, "lamel: warning: %s: %s\n", hook, strings.Join(strings.Fields(message), " "))
}

func (m *Manager) RunPostCommit(ctx context.Context, stderr io.Writer) int {
	return m.run(ctx, HookPostCommit, stderr, func() error {
		sha, err := m.repo.HeadSHA(ctx)
		if err != nil {
			return err
		}
		doc, err := m.tracker.SettleCommit(ctx, sha)
		if err != nil || doc == nil || doc.IsEmpty() {
			return err
		}
		return m.notes.SaveNote(ctx, sha, doc)
	})
}

func (m *Manager) RunPostRewrite(ctx context.Context, kind string, stdin io.Reader, stderr io.Writer) int {
	return m.run(ctx, HookPostRewrite, stderr, func() error {
		pairs, err := rewrite.ParseRewritePairs(stdin)
		if err != nil || len(pairs) == 0 {
			return err
		}
		return m.engine.HandlePostRewrite(ctx, kind, pairs)
	})
}

func (m *Manager) RunPrePush(ctx context.Context, remote string, stderr io.Writer) int {
	return m.run(ctx, HookPrePush, stderr, func() error {
		if remote == "" {
			remote = "origin"
		}
		res, err := m.engine.Sync(ctx, rewrite.SyncOptions{Remote: remote, BestEffort: true})
		if res != nil {
			for _, s := range res.Warnings {
				warn(stderr, HookPrePush, s)
			}
		}
		return err
	})
}
