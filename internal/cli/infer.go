package cli

import (
	"context"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/arcat0v0/lamel/internal/infer"
	"github.com/arcat0v0/lamel/internal/worktree"
)

func (a *App) infer(ctx context.Context, args []string) error {
	f := options("infer")
	opts := infer.Options{
		HomeDir:         a.homeDir,
		IncludeWorktree: true,
	}
	var sinceStr string
	noWorktree := false
	f.BoolVar(&opts.Apply, "apply", false, "write inferred attribution to notes and worktree state")
	f.BoolVar(&opts.FillUnknown, "fill-unknown", false, "fill unknown lines in commits/files with existing attribution")
	f.StringVar(&opts.RevRange, "range", "HEAD", "Git revision range to analyze")
	f.IntVar(&opts.Limit, "limit", 0, "maximum number of commits to inspect")
	f.StringVar(&sinceStr, "since", "", "only consider commits/events since RFC3339 timestamp or YYYY-MM-DD")
	f.BoolVar(&noWorktree, "no-worktree", false, "skip analyzing uncommitted working tree changes")
	f.Func("agent", "comma-separated local agent sources (claude-code,codex-cli,opencode,gemini-cli,antigravity)", func(v string) error {
		for _, s := range strings.Split(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				opts.Agents = append(opts.Agents, s)
			}
		}
		return nil
	})
	if err := f.parse(args, 0); err != nil {
		return err
	}
	opts.IncludeWorktree = !noWorktree
	if sinceStr != "" {
		parsed, err := parseSinceFlag(sinceStr)
		if err != nil {
			return usage("invalid --since %q: %v", sinceStr, err)
		}
		opts.Since = parsed
	}

	repo := a.repo()
	svc := a.services(repo)
	engine := infer.NewEngine(repo, svc.notes, worktree.NewTracker(repo))
	res, err := engine.Run(ctx, opts)
	if err != nil {
		return err
	}
	if *f.json {
		return a.output(res)
	}

	var srcParts []string
	for _, s := range res.Sources {
		if s.Error != "" {
			srcParts = append(srcParts, fmt.Sprintf("%s(err: %s)", s.Agent, s.Error))
		} else {
			srcParts = append(srcParts, fmt.Sprintf("%s:%d", s.Agent, s.EventsFound))
		}
	}
	fmt.Fprintf(a.stdout, "Sources: %s (total %d events)\n", strings.Join(srcParts, ", "), res.TotalEvents)

	if len(res.Commits) > 0 {
		w := tabwriter.NewWriter(a.stdout, 0, 4, 2, ' ', 0)
		for _, c := range res.Commits {
			if c.Status == "no_match" {
				continue
			}
			fmt.Fprintf(w, "commit\t%.8s\t%s\t%d files\t%d/%d lines\t%s\n", c.SHA, c.Status, c.FilesAttributed, c.LinesAttributed, c.TotalChangedLines, c.Subject)
		}
		_ = w.Flush()
	}

	if len(res.Worktree) > 0 {
		w := tabwriter.NewWriter(a.stdout, 0, 4, 2, ' ', 0)
		for _, wt := range res.Worktree {
			if wt.Status == "no_match" {
				continue
			}
			kind := "worktree"
			if wt.Untracked {
				kind = "untracked"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%d/%d lines\n", kind, wt.Path, wt.Status, wt.LinesAttributed, wt.TotalChangedLines)
		}
		_ = w.Flush()
	}

	mode := "dry-run"
	if !res.DryRun {
		mode = "applied"
	}
	fmt.Fprintf(a.stdout, "Summary (%s): %d commits matched (%d applied), %d worktree files matched (%d applied), %d lines attributed\n",
		mode, res.CommitsMatched, res.CommitsApplied, res.WorktreeMatched, res.WorktreeApplied, res.LinesAttributed)
	if res.DryRun && (res.CommitsMatched > 0 || res.WorktreeMatched > 0) {
		fmt.Fprintln(a.stdout, "Run with --apply to write inferred attribution to refs/notes/lamel and worktree state.")
	}
	return nil
}

func parseSinceFlag(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("expected RFC3339 or YYYY-MM-DD")
}
