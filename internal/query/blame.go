package query

import (
	"context"
	"slices"
	"strings"

	"github.com/arcat0v0/lamel/internal/attribution"
)

func comparisonLines(lines []string, ignoreWS bool) []string {
	if !ignoreWS {
		return lines
	}
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = strings.Join(strings.Fields(line), "")
	}
	return out
}

func (q *fileQuery) depths(ctx context.Context, ignoreWS bool) ([]int, error) {
	entries, err := q.repo.LogFollow(ctx, q.rev, q.path)
	if err != nil {
		return nil, err
	}
	slices.Reverse(entries)
	var before []string
	var depths []int
	for _, entry := range entries {
		if entry.Status == "A" || entry.Status == "D" {
			before, depths = nil, nil
		}
		if entry.Status == "D" {
			continue
		}
		lines, err := q.lines(ctx, entry.SHA, entry.Path)
		if err != nil {
			return nil, err
		}
		after := comparisonLines(lines, ignoreWS)
		next := make([]int, len(after))
		old, newPos := 0, 0
		for _, h := range attribution.DiffLines(before, after) {
			copy(next[newPos:h.NewStart], depths[old:h.OldStart])
			if h.NewCount > 0 {
				doc, err := q.note(ctx, entry.SHA)
				if err != nil {
					return nil, err
				}
				file := doc.Files[attribution.NormalizePath(entry.Path)]
				for k := range h.NewCount {
					i := h.NewStart + k
					next[i] = max(1, len(file.LineStack(i+1)))
					if h.OldCount > 0 {
						next[i] += depths[h.OldStart+min(k, h.OldCount-1)]
					}
				}
			}
			old, newPos = h.OldStart+h.OldCount, h.NewStart+h.NewCount
		}
		copy(next[newPos:], depths[old:])
		before, depths = after, next
	}
	return depths, nil
}

func (s *Service) Blame(ctx context.Context, filePath, rev string, ignoreWS bool) (*BlameResult, error) {
	q, err := s.open(ctx, filePath, rev)
	if err != nil {
		return nil, err
	}
	lines, err := q.repo.BlamePorcelain(ctx, q.rev, q.path, ignoreWS)
	if err != nil {
		return nil, err
	}
	depths, err := q.depths(ctx, ignoreWS)
	if err != nil {
		return nil, err
	}
	result := &BlameResult{File: q.path, Rev: q.rev, Lines: make([]BlameLineResult, 0, len(lines))}
	for _, line := range lines {
		doc, err := q.note(ctx, line.CommitSHA)
		if err != nil {
			return nil, err
		}
		path := attribution.NormalizePath(line.OrigPath)
		if path == "" {
			path = q.path
		}
		stack := doc.Files[path].LineStack(line.OrigLine)
		r := BlameLineResult{Line: line.FinalLine, Commit: line.CommitSHA, Kind: attribution.KindUnknown, Layers: len(stack), Content: line.Content}
		if len(stack) > 0 {
			a := doc.Actors[stack[len(stack)-1]]
			if a.Operator != nil {
				op := *a.Operator
				a.Operator = &op
			}
			r.Kind, r.Actor = a.Kind, &a
		}
		if r.Line > 0 && r.Line <= len(depths) {
			r.Layers = max(r.Layers, depths[r.Line-1])
		}
		result.Lines = append(result.Lines, r)
	}
	return result, nil
}
