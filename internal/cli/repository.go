package cli

import (
	"context"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/arcat0v0/lamel/internal/adapter"
	"github.com/arcat0v0/lamel/internal/attribution"
	"github.com/arcat0v0/lamel/internal/hook"
	"github.com/arcat0v0/lamel/internal/query"
	"github.com/arcat0v0/lamel/internal/rewrite"
)

func (a *App) setup(_ context.Context, args []string) error {
	f := options("setup")
	opts := adapter.SetupOptions{HomeDir: a.homeDir}
	f.BoolVar(&opts.DryRun, "dry-run", false, "preview changes")
	f.StringVar(&opts.LamelBin, "bin", "lamel", "executable")
	f.Func("agent", "agent names", func(v string) error {
		for _, s := range strings.Split(v, ",") {
			opts.Agents = append(opts.Agents, strings.TrimSpace(s))
		}
		return nil
	})
	if err := f.parse(args, 0); err != nil {
		return err
	}
	changes, err := adapter.InstallHooks(opts)
	if err != nil {
		return err
	}
	if *f.json {
		return a.output(changes)
	}
	for _, c := range changes {
		fmt.Fprintln(a.stdout, c.Agent, c.Action, c.ConfigPath)
		if opts.DryRun && c.Preview != "" {
			fmt.Fprintln(a.stdout, c.Preview)
		}
	}
	return nil
}

func label(kind attribution.Kind, actor *attribution.Actor) string {
	base := string(kind)
	if kind == attribution.KindAI && actor != nil {
		base = "ai:" + actor.Agent + "/" + actor.Model
	}
	if actor != nil && actor.Inferred {
		return base + " (inferred)"
	}
	return base
}

func (a *App) blame(ctx context.Context, args []string) error {
	f := options("blame")
	rev := f.String("rev", "HEAD", "revision")
	noWS := f.Bool("no-ignore-ws", false, "include whitespace changes")
	if err := f.parse(args, 1); err != nil {
		return err
	}
	res, err := query.NewService(a.repo(), nil, a.homeDir).Blame(ctx, f.Arg(0), *rev, !*noWS)
	if err != nil {
		return err
	}
	if *f.json {
		return a.output(res)
	}
	w := tabwriter.NewWriter(a.stdout, 0, 4, 2, ' ', 0)
	for _, line := range res.Lines {
		fmt.Fprintf(w, "%d\t%.8s\t%s\t%dL\t%s\n", line.Line, line.Commit, label(line.Kind, line.Actor), line.Layers, line.Content)
	}
	return w.Flush()
}

func (a *App) history(ctx context.Context, args []string) error {
	f := options("history")
	rev := f.String("rev", "HEAD", "revision")
	if err := f.parse(args, 2); err != nil {
		return err
	}
	start, end, err := query.ParseLineRange(f.Arg(1))
	if err != nil {
		return usageError{err}
	}
	res, err := query.NewService(a.repo(), nil, a.homeDir).History(ctx, f.Arg(0), start, end, *rev)
	if err != nil {
		return err
	}
	if *f.json {
		return a.output(res)
	}
	for i, l := range res.Layers {
		fmt.Fprintf(a.stdout, "%d  %.8s  %s  %s:%d-%d  %s <%s>  %s  %s\n", i+1, l.Commit, label(l.Actor.Kind, &l.Actor), l.Path, l.StartLine, l.EndLine, l.AuthorName, l.AuthorEmail, l.AuthorTime.Format(time.RFC3339), l.Subject)
	}
	return nil
}

func (a *App) sync(ctx context.Context, args []string) error {
	f := options("sync")
	opts := rewrite.SyncOptions{}
	f.StringVar(&opts.Remote, "remote", "origin", "remote")
	f.BoolVar(&opts.BestEffort, "best-effort", false, "warn on failure")
	if err := f.parse(args, 0); err != nil {
		return err
	}
	res, err := a.services(a.repo()).engine.Sync(ctx, opts)
	if err != nil {
		if !opts.BestEffort {
			return err
		}
		res.Warnings = append(res.Warnings, err.Error())
	}
	if *f.json {
		return a.output(res)
	}
	for _, s := range res.Warnings {
		fmt.Fprintln(a.stderr, "lamel: warning:", s)
	}
	fmt.Fprintf(a.stdout, "Remote %s, notes merged %d, config merged %t, pushed %t\n", res.Remote, res.NotesMerged, res.ConfigMerged, res.Pushed)
	return nil
}

func (a *App) ci(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "merge" {
		return usage("expected ci merge")
	}
	f := options("ci merge")
	opts := rewrite.CIMergeOptions{}
	f.StringVar(&opts.BaseSHA, "base", "", "base commit")
	f.StringVar(&opts.HeadSHA, "head", "", "head commit")
	f.StringVar(&opts.MergedSHA, "merged", "", "merged commit")
	f.StringVar(&opts.Remote, "remote", "origin", "remote")
	noPush := f.Bool("no-push", false, "skip push")
	if err := f.parse(args[1:], 0); err != nil {
		return err
	}
	if opts.BaseSHA == "" || opts.HeadSHA == "" || opts.MergedSHA == "" {
		return usage("ci merge requires --base, --head and --merged")
	}
	opts.Push = !*noPush
	res, err := a.services(a.repo()).engine.CIMerge(ctx, opts)
	if err != nil {
		return err
	}
	if *f.json {
		return a.output(res)
	}
	fmt.Fprintf(a.stdout, "Merge %s, commits processed %d, files attributed %d, pushed %t\n", res.MergedSHA, res.CommitsProcessed, res.FilesAttributed, res.Pushed)
	return nil
}

func (a *App) hook(ctx context.Context, args []string) error {
	manager := a.services(a.repo()).hooks
	name, arg := "", ""
	if len(args) > 0 {
		name = args[0]
	}
	if len(args) > 1 {
		arg = args[1]
	}
	switch name {
	case hook.HookPostCommit:
		manager.RunPostCommit(ctx, a.stderr)
	case hook.HookPostRewrite:
		r := a.stdin
		if r == nil {
			r = strings.NewReader("")
		}
		manager.RunPostRewrite(ctx, arg, r, a.stderr)
	case hook.HookPrePush:
		manager.RunPrePush(ctx, arg, a.stderr)
	default:
		fmt.Fprintf(a.stderr, "lamel: warning: unknown hook %q\n", name)
	}
	return nil
}
