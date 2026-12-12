package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/arcat0v0/lamel/internal/adapter"
	"github.com/arcat0v0/lamel/internal/attribution"
	"github.com/arcat0v0/lamel/internal/config"
	"github.com/arcat0v0/lamel/internal/gitcli"
	"github.com/arcat0v0/lamel/internal/hook"
	"github.com/arcat0v0/lamel/internal/worktree"
)

func (a *App) recordInput() ([]byte, error) {
	if a.stdin == nil {
		return nil, nil
	}
	if f, ok := a.stdin.(*os.File); ok {
		info, err := f.Stat()
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeCharDevice != 0 {
			return nil, nil
		}
	}
	return io.ReadAll(a.stdin)
}

func (a *App) record(ctx context.Context, args []string) error {
	f := options("record")
	name := f.String("adapter", "generic", "adapter name")
	phase := f.String("phase", "", "pre or post")
	var g adapter.GenericOptions
	f.StringVar(&g.Kind, "kind", "", "actor kind")
	f.StringVar(&g.Agent, "agent", "", "agent name")
	f.StringVar(&g.Model, "model", "", "model name")
	f.StringVar(&g.OperatorName, "operator-name", "", "operator name")
	f.StringVar(&g.OperatorEmail, "operator-email", "", "operator email")
	f.StringVar(&g.SessionID, "session-id", "", "session ID")
	f.StringVar(&g.TaskID, "task-id", "", "task ID")
	f.StringVar(&g.Summary, "summary", "", "summary")
	f.Func("file", "edited file", func(s string) error { g.Files = append(g.Files, s); return nil })
	if err := f.parse(args, -1); err != nil {
		return err
	}
	adp, ok := adapter.NewRegistry().Get(*name)
	if !ok {
		return usage("unknown adapter %q", *name)
	}
	manual := *name == "generic"
	if manual && f.NArg() != 0 {
		return usage("record expects --file for each path")
	}
	in := adapter.ParseInput{Phase: adapter.Phase(*phase), Args: f.Args(), HomeDir: a.homeDir, Now: time.Now().UTC(), GenericFlags: &g}
	var err error
	in.Stdin, err = a.recordInput()
	var event *adapter.CheckpointEvent
	if err == nil {
		event, err = adp.Parse(in)
	}
	if err != nil {
		if manual {
			return usageError{err}
		}
		fmt.Fprintln(a.stderr, "lamel: warning:", err)
		a.stdout.Write(adp.DefaultStdout(in.Phase))
		return nil
	}
	if !event.Skip {
		if len(event.Files) > 0 {
			for _, file := range event.Files {
				if err := a.recordFile(ctx, event, file, manual); err != nil {
					if manual {
						return err
					}
					fmt.Fprintln(a.stderr, "lamel: warning:", err)
				}
			}
		} else if event.WorkspaceDiff {
			if err := a.recordWorkspace(ctx, event); err != nil {
				fmt.Fprintln(a.stderr, "lamel: warning:", err)
			}
		}
	}
	if !manual {
		a.stdout.Write(event.StdoutPayload)
		return nil
	}
	if *f.json {
		return a.output(map[string]any{"phase": event.Phase, "files": len(event.Files)})
	}
	return nil
}

func (a *App) recordFile(ctx context.Context, event *adapter.CheckpointEvent, file adapter.FileEdit, manual bool) error {
	var dirs []string
	if filepath.IsAbs(file.Path) {
		dirs = append(dirs, filepath.Dir(file.Path))
	}
	if event.CWD != "" {
		dirs = append(dirs, a.path(event.CWD))
	}
	for _, root := range event.WorkspaceRoots {
		if root != "" {
			dirs = append(dirs, a.path(root))
		}
	}
	dirs = append(dirs, a.workDir)
	for _, dir := range dirs {
		r := gitcli.NewRepo(dir, nil)
		if _, err := r.TopLevel(ctx); err != nil {
			continue
		}
		if !manual {
			enabled, err := config.NewStore(r).IsEnabled(ctx)
			if err != nil || !enabled {
				return err
			}
			a.ensureAutoHooks(ctx, r)
		}
		tracker := worktree.NewTracker(r)
		if manual {
			_, _, inside, err := tracker.ResolveRepoPath(ctx, file.Path)
			if err != nil {
				return err
			}
			if !inside {
				return fmt.Errorf("%q is outside the trackable working tree", file.Path)
			}
		}
		if event.Phase == adapter.PhasePre {
			return tracker.RecordPre(ctx, file.Path)
		}
		edits := make([]attribution.TextEdit, len(file.Edits))
		for i, e := range file.Edits {
			edits[i] = attribution.TextEdit(e)
		}
		return tracker.RecordPost(ctx, file.Path, event.Actor, edits)
	}
	if manual {
		return errors.New("record requires a Git repository")
	}
	return nil
}

func (a *App) recordWorkspace(ctx context.Context, event *adapter.CheckpointEvent) error {
	var dirs []string
	if event.CWD != "" {
		dirs = append(dirs, a.path(event.CWD))
	}
	for _, root := range event.WorkspaceRoots {
		if root != "" {
			dirs = append(dirs, a.path(root))
		}
	}
	dirs = append(dirs, a.workDir)
	callKey := event.CallID
	if callKey == "" {
		callKey = event.Adapter + ":" + event.Actor.SessionID
	}
	for _, dir := range dirs {
		r := gitcli.NewRepo(dir, nil)
		if _, err := r.TopLevel(ctx); err != nil {
			continue
		}
		enabled, err := config.NewStore(r).IsEnabled(ctx)
		if err != nil || !enabled {
			return err
		}
		a.ensureAutoHooks(ctx, r)
		tracker := worktree.NewTracker(r)
		if event.Phase == adapter.PhasePre {
			return tracker.RecordWorkspacePre(ctx, callKey)
		}
		_, err = tracker.RecordWorkspacePost(ctx, callKey, event.Actor)
		return err
	}
	return nil
}

func (a *App) ensureAutoHooks(ctx context.Context, r *gitcli.Repo) {
	res, err := hook.NewManager(r, nil, nil, nil, nil).EnsureDefaultHooks(ctx, a.executable)
	if err != nil {
		fmt.Fprintln(a.stderr, "lamel: warning:", err)
		return
	}
	if !res.Skipped || !res.Custom {
		return
	}
	gitDir, err := r.GitDir(ctx)
	if err != nil {
		return
	}
	marker := filepath.Join(gitDir, "lamel", "hooks-warned")
	if prev, err := os.ReadFile(marker); err == nil && strings.TrimSpace(string(prev)) == res.HooksDir {
		return
	}
	_ = os.MkdirAll(filepath.Dir(marker), 0755)
	_ = os.WriteFile(marker, []byte(res.HooksDir+"\n"), 0600)
	fmt.Fprintf(a.stderr, "lamel: warning: skipping auto-install of Git hooks because core.hooksPath is set to %q; run \"lamel init\" to chain hooks\n", res.HooksDir)
}
