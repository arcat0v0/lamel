package query

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/arcat0v0/lamel/internal/attribution"
	"github.com/arcat0v0/lamel/internal/gitcli"
)

func projectRange(active []bool, oldCount int, hunks []attribution.DiffHunk) (parent []bool, touched []int) {
	parent = make([]bool, oldCount)
	old, next := 0, 0
	for _, h := range hunks {
		copy(parent[old:h.OldStart], active[next:h.NewStart])
		tracked := false
		for i := h.NewStart; i < h.NewStart+h.NewCount; i++ {
			if active[i] {
				touched = append(touched, i+1)
				tracked = true
			}
		}
		if tracked {
			for i := h.OldStart; i < h.OldStart+h.OldCount; i++ {
				parent[i] = true
			}
		}
		old, next = h.OldStart+h.OldCount, h.NewStart+h.NewCount
	}
	copy(parent[old:], active[next:])
	return parent, touched
}

func commitLayers(entry gitcli.LogEntry, doc *attribution.NoteDoc, touched []int) []HistoryLayer {
	path := attribution.NormalizePath(entry.Path)
	file := doc.Files[path]
	var layers []HistoryLayer
	for i := 0; i < len(touched); {
		start := touched[i]
		stack := file.LineStack(start)
		i++
		for i < len(touched) && touched[i] == touched[i-1]+1 && slices.Equal(stack, file.LineStack(touched[i])) {
			i++
		}
		end := touched[i-1]
		if len(stack) == 0 {
			stack = []string{""}
		}
		for _, id := range stack {
			actor := attribution.Actor{Kind: attribution.KindUnknown}
			if id != "" {
				actor = doc.Actors[id]
			}
			if len(layers) > 0 && layers[len(layers)-1].Actor.CanonicalKey() == actor.CanonicalKey() {
				layers[len(layers)-1].EndLine = end
				continue
			}
			layers = append(layers, HistoryLayer{Commit: entry.SHA, AuthorName: entry.AuthorName, AuthorEmail: entry.AuthorEmail, AuthorTime: entry.AuthorTime, Subject: entry.Subject, Path: path, StartLine: start, EndLine: end, Actor: actor})
		}
	}
	return layers
}

type fileVersion struct{ sha, path string }

type historyWalk struct {
	entries map[fileVersion]gitcli.LogEntry
	pending map[string]map[string][]int
}

func (w *historyWalk) track(sha, path string, line int) {
	paths := w.pending[sha]
	if paths == nil {
		paths = make(map[string][]int)
		w.pending[sha] = paths
	}
	paths[path] = append(paths[path], line)
}

func (w *historyWalk) trace(ctx context.Context, repo *gitcli.Repo, rev, path string, active []bool) error {
	if !slices.Contains(active, true) {
		return nil
	}
	if _, ok := w.entries[fileVersion{rev, path}]; ok {
		for i, tracked := range active {
			if tracked {
				w.track(rev, path, i+1)
			}
		}
		return nil
	}
	lines, err := repo.BlamePorcelain(ctx, rev, path, true)
	if err != nil {
		return err
	}
	for _, line := range lines {
		if active[line.FinalLine-1] {
			w.track(line.CommitSHA, line.OrigPath, line.OrigLine)
		}
	}
	return nil
}

func (q *fileQuery) originEntry(ctx context.Context, sha, path string) (gitcli.LogEntry, error) {
	meta, err := q.repo.CommitMeta(ctx, sha)
	if err != nil {
		return gitcli.LogEntry{}, err
	}
	entry := gitcli.LogEntry{SHA: sha, Path: path, AuthorName: meta.AuthorName, AuthorEmail: meta.AuthorEmail, AuthorTime: meta.AuthorTime, Subject: meta.Subject}
	parents, err := q.repo.CommitParents(ctx, sha)
	if err != nil || len(parents) == 0 {
		return entry, err
	}
	entry.ParentSHA = parents[0]
	changes, err := q.repo.DiffNameStatus(ctx, parents[0], sha)
	for _, change := range changes {
		if change.Path == path {
			entry.Status, entry.PrevPath = change.Status, change.OldPath
			break
		}
	}
	return entry, err
}

func (q *fileQuery) traceEntry(ctx context.Context, entry gitcli.LogEntry, origins []int, walk *historyWalk) ([]HistoryLayer, error) {
	after, err := q.lines(ctx, entry.SHA, entry.Path)
	if err != nil {
		return nil, err
	}
	active := make([]bool, len(after))
	for _, line := range origins {
		active[line-1] = true
	}
	path := entry.Path
	if entry.PrevPath != "" {
		path = entry.PrevPath
	}
	var before []string
	if entry.ParentSHA != "" && entry.Status != "A" {
		before, err = q.lines(ctx, entry.ParentSHA, path)
		if err != nil {
			return nil, err
		}
	}
	hunks := attribution.DiffLines(comparisonLines(before, true), comparisonLines(after, true))
	parent, touched := projectRange(active, len(before), hunks)
	if err := walk.trace(ctx, q.repo, entry.ParentSHA, path, parent); err != nil {
		return nil, err
	}
	if len(touched) == 0 {
		return nil, nil
	}
	doc, err := q.note(ctx, entry.SHA)
	if err != nil {
		return nil, err
	}
	return commitLayers(entry, doc, touched), nil
}

func (s *Service) History(ctx context.Context, filePath string, startLine, endLine int, rev string) (*HistoryResult, error) {
	if startLine < 1 || endLine < startLine {
		return nil, fmt.Errorf("invalid line range %d:%d", startLine, endLine)
	}
	q, err := s.open(ctx, filePath, rev)
	if err != nil {
		return nil, err
	}
	tip, exists, err := q.repo.ResolveRef(ctx, q.rev+"^{commit}")
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, fmt.Errorf("unknown revision %q", q.rev)
	}
	lines, err := q.lines(ctx, tip, q.path)
	if err != nil {
		return nil, err
	}
	if endLine > len(lines) {
		return nil, fmt.Errorf("line %d exceeds %s length %d", endLine, q.path, len(lines))
	}
	active := make([]bool, len(lines))
	for i := startLine - 1; i < endLine; i++ {
		active[i] = true
	}
	entries, err := q.repo.LogFollow(ctx, tip, q.path)
	if err != nil {
		return nil, err
	}
	walk := historyWalk{entries: make(map[fileVersion]gitcli.LogEntry, len(entries)), pending: make(map[string]map[string][]int)}
	for _, entry := range entries {
		walk.entries[fileVersion{entry.SHA, entry.Path}] = entry
	}
	if err := walk.trace(ctx, q.repo, tip, q.path, active); err != nil {
		return nil, err
	}
	order, _, err := q.repo.Runner().Run(ctx, q.repo.Dir(), nil, "rev-list", "--topo-order", tip, "--")
	if err != nil {
		return nil, err
	}
	result := &HistoryResult{File: q.path, Rev: q.rev, StartLine: startLine, EndLine: endLine, Layers: []HistoryLayer{}}
	for sha := range strings.FieldsSeq(string(order)) {
		paths := walk.pending[sha]
		for _, path := range slices.Sorted(maps.Keys(paths)) {
			entry, ok := walk.entries[fileVersion{sha, path}]
			if !ok {
				entry, err = q.originEntry(ctx, sha, path)
				if err != nil {
					return nil, err
				}
			}
			layers, err := q.traceEntry(ctx, entry, paths[path], &walk)
			if err != nil {
				return nil, err
			}
			slices.Reverse(layers)
			result.Layers = append(result.Layers, layers...)
		}
		delete(walk.pending, sha)
		if len(walk.pending) == 0 {
			break
		}
	}
	if len(walk.pending) > 0 {
		return nil, fmt.Errorf("line origins outside history of %s", q.rev)
	}
	slices.Reverse(result.Layers)
	return result, nil
}
