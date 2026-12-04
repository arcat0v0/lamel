package attribution

import (
	"slices"
	"strings"
)

func normalizeNewlines(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

func SplitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(normalizeNewlines(string(data)), "\n"), "\n")
}

type DiffHunk struct {
	OldStart int
	OldCount int
	NewStart int
	NewCount int
}

type TextEdit struct {
	OldString string `json:"old_string"`
	NewString string `json:"new_string"`
}

type frontier struct {
	furthest []int
	center   int
}

func newFrontier(limit int) frontier {
	positions := make([]int, 2*limit+3)
	for i := range positions {
		positions[i] = -1
	}
	positions[limit+2] = 0
	return frontier{positions, limit + 1}
}

func (f frontier) advance(diagonal, depth int) int {
	i := f.center + diagonal
	if diagonal == -depth || diagonal != depth && f.furthest[i-1] < f.furthest[i+1] {
		return f.furthest[i+1]
	}
	return f.furthest[i-1] + 1
}

func (f frontier) meets(diagonal, depth, distance int) bool {
	return diagonal >= -depth && diagonal <= depth && f.furthest[f.center+diagonal] >= distance
}

func middleSplit(a, b []string) (int, int) {
	n, m := len(a), len(b)
	limit := (n + m + 1) / 2
	forward, backward := newFrontier(limit), newFrontier(limit)
	delta := n - m
	for depth := 0; depth <= limit; depth++ {
		for k := -depth; k <= depth; k += 2 {
			x := forward.advance(k, depth)
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			forward.furthest[forward.center+k] = x
			if delta%2 != 0 && backward.meets(delta-k, depth-1, n-x) {
				return x, y
			}
		}
		for k := -depth; k <= depth; k += 2 {
			x := backward.advance(k, depth)
			y := x - k
			for x < n && y < m && a[n-1-x] == b[m-1-y] {
				x++
				y++
			}
			backward.furthest[backward.center+k] = x
			if delta%2 == 0 && forward.meets(delta-k, depth, n-x) {
				return n - x, m - y
			}
		}
	}
	panic("diff frontiers did not intersect")
}

func DiffLines(oldLines, newLines []string) []DiffHunk {
	var hunks []DiffHunk
	var diff func([]string, []string, int, int)
	diff = func(a, b []string, oldStart, newStart int) {
		for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
			a = a[1:]
			b = b[1:]
			oldStart++
			newStart++
		}
		for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
			a = a[:len(a)-1]
			b = b[:len(b)-1]
		}
		if len(a) > 0 && len(b) > 0 {
			x, y := middleSplit(a, b)
			diff(a[:x], b[:y], oldStart, newStart)
			diff(a[x:], b[y:], oldStart+x, newStart+y)
			return
		}
		if len(a)+len(b) == 0 {
			return
		}
		if len(hunks) > 0 {
			last := &hunks[len(hunks)-1]
			if last.OldStart+last.OldCount == oldStart && last.NewStart+last.NewCount == newStart {
				last.OldCount += len(a)
				last.NewCount += len(b)
				return
			}
		}
		hunks = append(hunks, DiffHunk{oldStart, len(a), newStart, len(b)})
	}
	diff(oldLines, newLines, 0, 0)
	return hunks
}

func unchangedIndices(oldLines, newLines []string) []int {
	origins := make([]int, len(newLines))
	old, next := 0, 0
	for _, h := range DiffLines(oldLines, newLines) {
		for next < h.NewStart {
			origins[next] = old
			old++
			next++
		}
		for range h.NewCount {
			origins[next] = -1
			next++
		}
		old = h.OldStart + h.OldCount
	}
	for next < len(origins) {
		origins[next] = old
		old++
		next++
	}
	return origins
}

func cloneAt[T any](stacks [][]T, index int) []T {
	if index < 0 || index >= len(stacks) {
		return nil
	}
	return slices.Clone(stacks[index])
}

func ProjectUntracked(oldLines, newLines []string, oldStacks [][]string) [][]string {
	return ProjectAttributed(oldLines, newLines, oldStacks, "")
}

func ProjectAttributed(oldLines, newLines []string, oldStacks [][]string, actorID string) [][]string {
	result := make([][]string, len(newLines))
	for i, old := range unchangedIndices(oldLines, newLines) {
		if old >= 0 {
			result[i] = cloneAt(oldStacks, old)
		} else if actorID != "" {
			result[i] = []string{actorID}
		}
	}
	return result
}

func ProjectStructuredEdits(baselineText, currentText string, oldStacks [][]string, edits []TextEdit, actorID string) [][]string {
	current := normalizeNewlines(currentText)
	baseline, after := SplitLines([]byte(baselineText)), SplitLines([]byte(current))
	if len(edits) == 0 {
		return ProjectAttributed(baseline, after, oldStacks, actorID)
	}
	anchors := make([]int, len(after))
	for i := range anchors {
		anchors[i] = i
	}
	before := current
	for i := len(edits) - 1; i >= 0; i-- {
		old, newText := normalizeNewlines(edits[i].OldString), normalizeNewlines(edits[i].NewString)
		if old == newText {
			continue
		}
		pos := strings.Index(before, newText)
		if pos < 0 || newText == "" && before != "" || newText != "" && strings.Contains(before[pos+1:], newText) {
			return ProjectAttributed(baseline, after, oldStacks, actorID)
		}
		prefix, suffix := before[:pos], before[pos+len(newText):]
		before = prefix + old + suffix
		head := strings.Count(prefix, "\n")
		atBoundary := func(fragment string) bool {
			if fragment != "" {
				return strings.HasSuffix(fragment, "\n")
			}
			return prefix == "" || strings.HasSuffix(prefix, "\n")
		}
		if !atBoundary(old) || !atBoundary(newText) {
			_, suffix, _ = strings.Cut(suffix, "\n")
		}
		tail := lineCount(suffix)
		previous := make([]int, lineCount(before))
		copy(previous[:head], anchors[:head])
		for j := head; j < len(previous)-tail; j++ {
			previous[j] = -1
		}
		copy(previous[len(previous)-tail:], anchors[len(anchors)-tail:])
		anchors = previous
	}
	preEdit := SplitLines([]byte(before))
	prior := ProjectUntracked(baseline, preEdit, oldStacks)
	result := make([][]string, len(after))
	oldStart, newStart := 0, 0
	for i, anchor := range append(anchors, len(after)) {
		if anchor < 0 {
			continue
		}
		if i > oldStart || anchor > newStart {
			copy(result[newStart:anchor], ProjectAttributed(preEdit[oldStart:i], after[newStart:anchor], prior[oldStart:i], actorID))
		}
		if i < len(prior) {
			result[anchor] = prior[i]
		}
		oldStart, newStart = i+1, anchor+1
	}
	return result
}

func lineCount(text string) int {
	count := strings.Count(text, "\n")
	if text != "" && !strings.HasSuffix(text, "\n") {
		count++
	}
	return count
}

func SettlePartialCommit(baselineLines, committedLines, worktreeLines []string, worktreeStacks [][]string) ([][]string, [][]string) {
	baseline := unchangedIndices(baselineLines, committedLines)
	committed := make([][]string, len(committedLines))
	remaining := make([][]string, len(worktreeLines))
	for i, index := range unchangedIndices(committedLines, worktreeLines) {
		if index < 0 {
			remaining[i] = cloneAt(worktreeStacks, i)
		} else if baseline[index] < 0 {
			committed[index] = cloneAt(worktreeStacks, i)
		}
	}
	return committed, remaining
}
