package infer

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/arcat0v0/lamel/internal/attribution"
	"github.com/arcat0v0/lamel/internal/gitcli"
	"github.com/arcat0v0/lamel/internal/rewrite"
	"github.com/arcat0v0/lamel/internal/worktree"
)

const (
	defaultTimeSkew       = 10 * time.Minute
	maxFallbackAfterCommit = 2 * time.Hour
)

type Options struct {
	HomeDir         string
	RevRange        string
	Limit           int
	Since           time.Time
	Agents          []string
	Apply           bool
	FillUnknown     bool
	IncludeWorktree bool
	TimeSkew        time.Duration
}

type CommitResult struct {
	SHA               string `json:"sha"`
	Subject           string `json:"subject"`
	Status            string `json:"status"` // inferred, merged, skipped_existing, no_match
	FilesAttributed   int    `json:"files_attributed"`
	LinesAttributed   int    `json:"lines_attributed"`
	TotalChangedLines int    `json:"total_changed_lines"`
	Applied           bool   `json:"applied"`
}

type WorktreeResult struct {
	Path              string `json:"path"`
	Untracked         bool   `json:"untracked,omitempty"`
	Status            string `json:"status"` // inferred, merged, skipped_existing, no_match
	LinesAttributed   int    `json:"lines_attributed"`
	TotalChangedLines int    `json:"total_changed_lines"`
	Applied           bool   `json:"applied"`
}

type Result struct {
	Sources         []SourceSummary  `json:"sources"`
	Commits         []CommitResult   `json:"commits,omitempty"`
	Worktree        []WorktreeResult `json:"worktree,omitempty"`
	TotalEvents     int              `json:"total_events"`
	CommitsMatched  int              `json:"commits_matched"`
	CommitsApplied  int              `json:"commits_applied"`
	WorktreeMatched int              `json:"worktree_matched"`
	WorktreeApplied int              `json:"worktree_applied"`
	LinesAttributed int              `json:"lines_attributed"`
	DryRun          bool             `json:"dry_run"`
}

type Engine struct {
	repo     *gitcli.Repo
	notes    *rewrite.NoteStore
	tracker  *worktree.Tracker
	registry *Registry
}

func NewEngine(repo *gitcli.Repo, notes *rewrite.NoteStore, tracker *worktree.Tracker) *Engine {
	return &Engine{
		repo:     repo,
		notes:    notes,
		tracker:  tracker,
		registry: NewRegistry(),
	}
}

func (e *Engine) Run(ctx context.Context, opts Options) (*Result, error) {
	if opts.TimeSkew <= 0 {
		opts.TimeSkew = defaultTimeSkew
	}
	sources, err := e.registry.Select(opts.Agents)
	if err != nil {
		return nil, err
	}
	repoRoots, err := e.repo.WorktreeRoots(ctx)
	if err != nil {
		return nil, err
	}
	topLevel, err := e.repo.TopLevel(ctx)
	if err != nil {
		return nil, err
	}

	res := &Result{DryRun: !opts.Apply}
	var allEvents []EditEvent
	loadOpts := LoadOptions{
		HomeDir:   opts.HomeDir,
		RepoRoots: repoRoots,
		Agents:    opts.Agents,
		Since:     opts.Since,
	}
	for _, src := range sources {
		evs, loadErr := src.Load(ctx, loadOpts)
		summary := SourceSummary{Agent: src.Name(), EventsFound: len(evs)}
		if loadErr != nil {
			summary.Error = loadErr.Error()
		}
		res.Sources = append(res.Sources, summary)
		allEvents = append(allEvents, evs...)
	}

	slices.SortStableFunc(allEvents, func(a, b EditEvent) int {
		if a.Timestamp.Before(b.Timestamp) {
			return -1
		}
		if a.Timestamp.After(b.Timestamp) {
			return 1
		}
		return cmp.Compare(a.Path, b.Path)
	})
	res.TotalEvents = len(allEvents)

	eventsByPath := make(map[string][]int)
	for i, ev := range allEvents {
		eventsByPath[ev.Path] = append(eventsByPath[ev.Path], i)
	}
	consumed := make([]bool, len(allEvents))

	// 1. Infer committed Git history.
	commits, err := e.repo.RevListFirstParent(ctx, opts.RevRange, opts.Limit)
	if err != nil {
		return nil, err
	}

	var prevCommitTime time.Time
	var headTime time.Time
	for _, sha := range commits {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		meta, err := e.repo.CommitMeta(ctx, sha)
		if err != nil {
			return nil, err
		}
		commitTime := meta.AuthorTime
		headTime = commitTime

		if !opts.Since.IsZero() && commitTime.Before(opts.Since) {
			prevCommitTime = commitTime
			continue
		}

		existingDoc, hasExisting, err := e.notes.LoadNote(ctx, sha)
		if err != nil {
			return nil, err
		}
		if hasExisting && !opts.FillUnknown {
			res.Commits = append(res.Commits, CommitResult{
				SHA:     sha,
				Subject: meta.Subject,
				Status:  "skipped_existing",
			})
			prevCommitTime = commitTime
			continue
		}

		cr, doc, err := e.inferCommit(ctx, sha, meta, prevCommitTime, commitTime, opts.TimeSkew, allEvents, eventsByPath, consumed)
		if err != nil {
			return nil, err
		}
		prevCommitTime = commitTime

		if doc == nil || doc.IsEmpty() {
			res.Commits = append(res.Commits, cr)
			continue
		}

		finalDoc := doc
		if hasExisting {
			merged, addedLines := mergeFillUnknown(ctx, e.repo, sha, existingDoc, doc)
			if addedLines == 0 {
				cr.Status = "skipped_existing"
				cr.FilesAttributed = 0
				cr.LinesAttributed = 0
				res.Commits = append(res.Commits, cr)
				continue
			}
			finalDoc = merged
			cr.Status = "merged"
			cr.LinesAttributed = addedLines
		} else {
			cr.Status = "inferred"
		}

		res.CommitsMatched++
		res.LinesAttributed += cr.LinesAttributed
		if opts.Apply {
			if err := e.notes.SaveNote(ctx, sha, finalDoc); err != nil {
				return nil, err
			}
			cr.Applied = true
			res.CommitsApplied++
		}
		res.Commits = append(res.Commits, cr)
	}

	// 2. Infer uncommitted working tree changes.
	if opts.IncludeWorktree {
		if err := e.inferWorktree(ctx, topLevel, headTime, opts, allEvents, eventsByPath, consumed, res); err != nil {
			return nil, err
		}
	}

	return res, nil
}

func (e *Engine) inferCommit(
	ctx context.Context,
	sha string,
	meta gitcli.CommitMetadata,
	prevTime, commitTime time.Time,
	skew time.Duration,
	allEvents []EditEvent,
	eventsByPath map[string][]int,
	consumed []bool,
) (CommitResult, *attribution.NoteDoc, error) {
	cr := CommitResult{SHA: sha, Subject: meta.Subject, Status: "no_match"}
	parents, err := e.repo.CommitParents(ctx, sha)
	if err != nil {
		return cr, nil, err
	}
	parent := ""
	if len(parents) > 0 {
		parent = parents[0]
	}
	var changes []gitcli.FileChange
	if len(parents) > 1 {
		changes, err = e.repo.DiffNameStatus(ctx, parent, sha)
	} else {
		changes, err = e.repo.DiffTreeNameStatus(ctx, sha)
	}
	if err != nil {
		return cr, nil, err
	}

	doc := attribution.NewNoteDoc()
	for _, ch := range changes {
		if ch.Status == "D" {
			continue
		}
		relPath := attribution.NormalizePath(ch.Path)
		indices := eventsByPath[relPath]
		if len(indices) == 0 && ch.Status == "R" && ch.OldPath != "" {
			indices = eventsByPath[attribution.NormalizePath(ch.OldPath)]
		}
		if len(indices) == 0 {
			continue
		}

		var parentBytes []byte
		if parent != "" && ch.Status != "A" {
			pPath := ch.Path
			if ch.Status == "R" && ch.OldPath != "" {
				pPath = ch.OldPath
			}
			parentBytes, _, err = e.repo.ShowFileAtRev(ctx, parent, pPath)
			if err != nil {
				return cr, nil, err
			}
		}
		targetBytes, ok, err := e.repo.ShowFileAtRev(ctx, sha, ch.Path)
		if err != nil || !ok {
			if err != nil {
				return cr, nil, err
			}
			continue
		}

		candidates := selectCandidates(indices, allEvents, consumed, prevTime, commitTime, skew)
		inf := inferFileLines(attribution.SplitLines(parentBytes), attribution.SplitLines(targetBytes), candidates, doc)
		cr.TotalChangedLines += inf.changedLines
		if inf.attributedLines == 0 || inf.file.IsEmpty() {
			continue
		}
		doc.Files[relPath] = inf.file
		cr.FilesAttributed++
		cr.LinesAttributed += inf.attributedLines
		for _, idx := range inf.matchedEvents {
			consumed[idx] = true
		}
	}
	doc.Prune()
	if doc.IsEmpty() {
		return cr, nil, nil
	}
	return cr, doc, nil
}

func (e *Engine) inferWorktree(
	ctx context.Context,
	topLevel string,
	headTime time.Time,
	opts Options,
	allEvents []EditEvent,
	eventsByPath map[string][]int,
	consumed []bool,
	res *Result,
) error {
	dirty, err := e.repo.DirtyFiles(ctx)
	if err != nil {
		return err
	}
	_, hasHead, err := e.repo.ResolveRef(ctx, "HEAD")
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, df := range dirty {
		if err := ctx.Err(); err != nil {
			return err
		}
		relPath := attribution.NormalizePath(df.Path)
		indices := eventsByPath[relPath]
		if len(indices) == 0 {
			continue
		}
		absPath := filepath.Join(topLevel, filepath.FromSlash(relPath))
		disk, err := os.ReadFile(absPath)
		if err != nil {
			continue
		}
		var baseBytes []byte
		if hasHead && !df.Untracked {
			baseBytes, _, err = e.repo.ShowFileAtRev(ctx, "HEAD", relPath)
			if err != nil {
				return err
			}
		}

		candidates := selectCandidates(indices, allEvents, consumed, headTime, now, opts.TimeSkew)
		doc := attribution.NewNoteDoc()
		inf := inferFileLines(attribution.SplitLines(baseBytes), attribution.SplitLines(disk), candidates, doc)
		wr := WorktreeResult{
			Path:              relPath,
			Untracked:         df.Untracked,
			Status:            "no_match",
			LinesAttributed:   inf.attributedLines,
			TotalChangedLines: inf.changedLines,
		}
		if inf.attributedLines == 0 || inf.file.IsEmpty() {
			res.Worktree = append(res.Worktree, wr)
			continue
		}
		doc.Files[relPath] = inf.file
		doc.Prune()

		wr.Status = "inferred"
		for _, idx := range inf.matchedEvents {
			consumed[idx] = true
		}
		res.WorktreeMatched++
		res.LinesAttributed += wr.LinesAttributed
		if opts.Apply {
			seeded, err := e.tracker.SeedInferredFile(ctx, relPath, disk, doc, opts.FillUnknown)
			if err != nil {
				return err
			}
			if seeded {
				wr.Applied = true
				res.WorktreeApplied++
			} else {
				wr.Status = "skipped_existing"
			}
		}
		res.Worktree = append(res.Worktree, wr)
	}
	return nil
}

func selectCandidates(indices []int, allEvents []EditEvent, consumed []bool, prevTime, commitTime time.Time, skew time.Duration) []indexedEvent {
	var out []indexedEvent
	for _, idx := range indices {
		if consumed[idx] {
			continue
		}
		ev := allEvents[idx]
		inWindow := true
		if !ev.Timestamp.IsZero() {
			// An edit recorded well after a commit cannot have authored that earlier commit.
			if !commitTime.IsZero() && ev.Timestamp.After(commitTime.Add(maxFallbackAfterCommit)) {
				continue
			}
			if !prevTime.IsZero() && ev.Timestamp.Before(prevTime.Add(-skew)) {
				inWindow = false
			}
			if !commitTime.IsZero() && ev.Timestamp.After(commitTime.Add(skew)) {
				inWindow = false
			}
		}
		out = append(out, indexedEvent{index: idx, inWindow: inWindow, event: ev})
	}
	return out
}

func mergeFillUnknown(ctx context.Context, repo *gitcli.Repo, sha string, existing, inferred *attribution.NoteDoc) (*attribution.NoteDoc, int) {
	merged := existing.Clone()
	if merged == nil {
		merged = attribution.NewNoteDoc()
	}
	addedTotal := 0
	for path, infFile := range inferred.Files {
		if infFile.IsEmpty() {
			continue
		}
		exFile, hasEx := merged.Files[path]
		if !hasEx || exFile.IsEmpty() {
			// Entire file was unknown in existing note; copy inferred spans directly.
			data, ok, err := repo.ShowFileAtRev(ctx, sha, path)
			lineCount := 0
			if err == nil && ok {
				lineCount = len(attribution.SplitLines(data))
			}
			if lineCount == 0 {
				lineCount = maxFileLine(infFile)
			}
			infStacks := infFile.Expand(lineCount)
			mapped := make([][]string, lineCount)
			for i, st := range infStacks {
				if len(st) == 0 {
					continue
				}
				for _, id := range st {
					if a, ok := inferred.Actors[id]; ok {
						mapped[i] = append(mapped[i], merged.PutActor(a))
					}
				}
				if len(mapped[i]) > 0 {
					addedTotal++
				}
			}
			merged.Files[path] = attribution.BuildFileAttribution(mapped)
			continue
		}

		data, ok, err := repo.ShowFileAtRev(ctx, sha, path)
		if err != nil || !ok {
			continue
		}
		lineCount := len(attribution.SplitLines(data))
		exStacks := exFile.Expand(lineCount)
		infStacks := infFile.Expand(lineCount)
		changed := false
		for i := range lineCount {
			if len(exStacks[i]) > 0 || i >= len(infStacks) || len(infStacks[i]) == 0 {
				continue
			}
			for _, id := range infStacks[i] {
				if a, ok := inferred.Actors[id]; ok {
					exStacks[i] = append(exStacks[i], merged.PutActor(a))
				}
			}
			if len(exStacks[i]) > 0 {
				addedTotal++
				changed = true
			}
		}
		if changed {
			merged.Files[path] = attribution.BuildFileAttribution(exStacks)
		}
	}
	merged.Prune()
	return merged, addedTotal
}

func maxFileLine(f attribution.FileAttribution) int {
	m := 0
	for _, s := range f.Spans {
		if s.End > m {
			m = s.End
		}
	}
	return m
}
