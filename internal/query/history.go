package query

import (
	"context"
	"fmt"
	"slices"

	"lamel/internal/attribution"
	"lamel/internal/gitcli"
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

func (s *Service) History(ctx context.Context, filePath string, startLine, endLine int, rev string) (*HistoryResult, error) {
	if startLine < 1 || endLine < startLine {
		return nil, fmt.Errorf("invalid line range %d:%d", startLine, endLine)
	}
	q, err := s.open(ctx, filePath, rev)
	if err != nil {
		return nil, err
	}
	lines, err := q.lines(ctx, q.rev, q.path)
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
	entries, err := q.repo.LogFollow(ctx, q.rev, q.path)
	if err != nil {
		return nil, err
	}
	result := &HistoryResult{File: q.path, Rev: q.rev, StartLine: startLine, EndLine: endLine, Layers: []HistoryLayer{}}
	for _, entry := range entries {
		after, err := q.lines(ctx, entry.SHA, entry.Path)
		if err != nil {
			return nil, err
		}
		if len(after) != len(active) {
			return nil, fmt.Errorf("inconsistent file history at %s", entry.SHA)
		}
		var before []string
		if entry.ParentSHA != "" && entry.Status != "A" {
			path := entry.Path
			if entry.PrevPath != "" {
				path = entry.PrevPath
			}
			before, err = q.lines(ctx, entry.ParentSHA, path)
			if err != nil {
				return nil, err
			}
		}
		hunks := attribution.DiffLines(comparisonLines(before, true), comparisonLines(after, true))
		parent, touched := projectRange(active, len(before), hunks)
		if len(touched) > 0 {
			doc, err := q.note(ctx, entry.SHA)
			if err != nil {
				return nil, err
			}
			layers := commitLayers(entry, doc, touched)
			slices.Reverse(layers)
			result.Layers = append(result.Layers, layers...)
		}
		active = parent
		if !slices.Contains(active, true) {
			break
		}
	}
	slices.Reverse(result.Layers)
	return result, nil
}
