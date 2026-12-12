package infer

import (
	"slices"
	"strings"
	"unicode"

	"github.com/arcat0v0/lamel/internal/attribution"
)

type indexedEvent struct {
	index    int
	inWindow bool
	event    EditEvent
}

type fileInference struct {
	file            attribution.FileAttribution
	matchedEvents   []int
	attributedLines int
	changedLines    int
}

func inferFileLines(parentLines, targetLines []string, candidates []indexedEvent, doc *attribution.NoteDoc) fileInference {
	changed := make([]bool, len(targetLines))
	changedCount := 0
	for _, h := range attribution.DiffLines(parentLines, targetLines) {
		for i := h.NewStart; i < h.NewStart+h.NewCount && i < len(targetLines); i++ {
			changed[i] = true
			changedCount++
		}
	}
	if changedCount == 0 || len(candidates) == 0 {
		return fileInference{changedLines: changedCount}
	}

	matchedSet := make(map[int]bool)

	// Layer 1: Sequential in-memory replay from parentLines using in-window events.
	curLines := slices.Clone(parentLines)
	curStacks := make([][]string, len(parentLines))
	anyApplied := false
	for _, cand := range candidates {
		if !cand.inWindow {
			continue
		}
		nextLines, ok := applyEventToLines(curLines, cand.event)
		if !ok {
			continue
		}
		actorID := doc.PutActor(cand.event.Actor)
		curStacks = projectStacked(curLines, nextLines, curStacks, actorID)
		curLines = nextLines
		anyApplied = true
		matchedSet[cand.index] = true
	}

	resultStacks := make([][]string, len(targetLines))
	if anyApplied {
		// Lines in targetLines that survived unchanged from the replayed state keep their exact stack.
		oldIdx, newIdx := 0, 0
		for _, h := range attribution.DiffLines(curLines, targetLines) {
			for newIdx < h.NewStart {
				if changed[newIdx] && oldIdx < len(curStacks) && len(curStacks[oldIdx]) > 0 {
					resultStacks[newIdx] = slices.Clone(curStacks[oldIdx])
				}
				oldIdx++
				newIdx++
			}
			oldIdx = h.OldStart + h.OldCount
			newIdx = h.NewStart + h.NewCount
		}
		for newIdx < len(targetLines) && oldIdx < len(curStacks) {
			if changed[newIdx] && len(curStacks[oldIdx]) > 0 {
				resultStacks[newIdx] = slices.Clone(curStacks[oldIdx])
			}
			oldIdx++
			newIdx++
		}
		if hasUnattributedChanged(changed, resultStacks) {
			compactCur := stripWhitespaceLines(curLines)
			compactTarget := stripWhitespaceLines(targetLines)
			alignByCompactDiff(compactCur, compactTarget, curStacks, changed, resultStacks)
			if hasUnattributedChanged(changed, resultStacks) {
				alignByCompactSplit(compactCur, compactTarget, curStacks, changed, resultStacks)
			}
		}
	}

	// Layer 2: Content-block fallback for any changed lines still unknown.
	if hasUnattributedChanged(changed, resultStacks) {
		normTarget := normalizeLinesForMatch(targetLines)
		for _, cand := range candidates {
			added := cand.event.AddedLines()
			if len(added) == 0 {
				continue
			}
			normAdded := normalizeLinesForMatch(added)
			hits := matchContentBlocks(normTarget, changed, resultStacks, normAdded, cand.inWindow)
			if len(hits) == 0 {
				continue
			}
			actorID := doc.PutActor(cand.event.Actor)
			for _, lineIdx := range hits {
				resultStacks[lineIdx] = appendActor(resultStacks[lineIdx], actorID)
			}
			matchedSet[cand.index] = true
		}
	}
	if hasUnattributedChanged(changed, resultStacks) {
		compactTarget := stripWhitespaceLines(targetLines)
		for _, cand := range candidates {
			added := cand.event.AddedLines()
			if len(added) == 0 {
				continue
			}
			compactAdded := stripWhitespaceLines(added)
			hits := matchContentBlocks(compactTarget, changed, resultStacks, compactAdded, cand.inWindow)
			if cand.inWindow {
				hits = append(hits, matchCompactSplits(compactTarget, changed, resultStacks, compactAdded)...)
			}
			if len(hits) == 0 {
				continue
			}
			actorID := doc.PutActor(cand.event.Actor)
			for _, lineIdx := range hits {
				resultStacks[lineIdx] = appendActor(resultStacks[lineIdx], actorID)
			}
			matchedSet[cand.index] = true
		}
	}

	attributed := 0
	for i := range resultStacks {
		if len(resultStacks[i]) > 0 {
			attributed++
		}
	}
	var matched []int
	for idx := range matchedSet {
		matched = append(matched, idx)
	}
	slices.Sort(matched)

	return fileInference{
		file:            attribution.BuildFileAttribution(resultStacks),
		matchedEvents:   matched,
		attributedLines: attributed,
		changedLines:    changedCount,
	}
}

func hasUnattributedChanged(changed []bool, stacks [][]string) bool {
	for i, ch := range changed {
		if ch && len(stacks[i]) == 0 {
			return true
		}
	}
	return false
}

func appendActor(stack []string, actorID string) []string {
	if len(stack) > 0 && stack[len(stack)-1] == actorID {
		return stack
	}
	return append(slices.Clone(stack), actorID)
}

func projectStacked(oldLines, newLines []string, oldStacks [][]string, actorID string) [][]string {
	result := make([][]string, len(newLines))
	oldIdx, newIdx := 0, 0
	for _, h := range attribution.DiffLines(oldLines, newLines) {
		for newIdx < h.NewStart {
			if oldIdx < len(oldStacks) && len(oldStacks[oldIdx]) > 0 {
				result[newIdx] = slices.Clone(oldStacks[oldIdx])
			}
			oldIdx++
			newIdx++
		}
		for k := range h.NewCount {
			var base []string
			if h.OldCount > 0 {
				src := h.OldStart + min(k, h.OldCount-1)
				if src < len(oldStacks) {
					base = oldStacks[src]
				}
			}
			result[h.NewStart+k] = appendActor(base, actorID)
		}
		oldIdx = h.OldStart + h.OldCount
		newIdx = h.NewStart + h.NewCount
	}
	for newIdx < len(newLines) {
		if oldIdx < len(oldStacks) && len(oldStacks[oldIdx]) > 0 {
			result[newIdx] = slices.Clone(oldStacks[oldIdx])
		}
		oldIdx++
		newIdx++
	}
	return result
}

func applyEventToLines(curLines []string, ev EditEvent) ([]string, bool) {
	if ev.FullContent != nil {
		return attribution.SplitLines([]byte(*ev.FullContent)), true
	}
	if len(ev.Edits) > 0 {
		text := strings.Join(curLines, "\n")
		applied := false
		for _, ed := range ev.Edits {
			if ed.OldString == "" {
				if text == "" {
					text = ed.NewString
				} else {
					text += "\n" + ed.NewString
				}
				applied = true
				continue
			}
			oldNorm := strings.ReplaceAll(ed.OldString, "\r\n", "\n")
			newNorm := strings.ReplaceAll(ed.NewString, "\r\n", "\n")
			if idx := strings.Index(text, oldNorm); idx >= 0 {
				text = text[:idx] + newNorm + text[idx+len(oldNorm):]
				applied = true
				continue
			}
			// Fallback: line-trimmed subsequence replacement.
			if replaced, ok := replaceByTrimmedLines(attribution.SplitLines([]byte(text)), attribution.SplitLines([]byte(oldNorm)), attribution.SplitLines([]byte(newNorm))); ok {
				text = strings.Join(replaced, "\n")
				applied = true
			} else if replaced, ok := replaceSubsliceCompact(attribution.SplitLines([]byte(text)), attribution.SplitLines([]byte(oldNorm)), attribution.SplitLines([]byte(newNorm))); ok {
				text = strings.Join(replaced, "\n")
				applied = true
			}
		}
		if !applied {
			return nil, false
		}
		return attribution.SplitLines([]byte(text)), true
	}
	if len(ev.PatchHunks) > 0 {
		lines := slices.Clone(curLines)
		applied := false
		for _, hunk := range ev.PatchHunks {
			var expected, replacement []string
			for _, pl := range hunk.Lines {
				switch pl.Op {
				case ' ':
					expected = append(expected, pl.Text)
					replacement = append(replacement, pl.Text)
				case '-':
					expected = append(expected, pl.Text)
				case '+':
					replacement = append(replacement, pl.Text)
				}
			}
			if len(expected) == 0 {
				lines = append(lines, replacement...)
				applied = true
				continue
			}
			if next, ok := replaceSubslice(lines, expected, replacement, false); ok {
				lines = next
				applied = true
			} else if next, ok := replaceSubslice(lines, expected, replacement, true); ok {
				lines = next
				applied = true
			} else if next, ok := replaceSubsliceCompact(lines, expected, replacement); ok {
				lines = next
				applied = true
			}
		}
		if !applied {
			return nil, false
		}
		return lines, true
	}
	return nil, false
}

func replaceByTrimmedLines(lines, expected, replacement []string) ([]string, bool) {
	return replaceSubslice(lines, expected, replacement, true)
}

func replaceSubslice(lines, expected, replacement []string, trim bool) ([]string, bool) {
	if len(expected) == 0 || len(expected) > len(lines) {
		return nil, false
	}
	eq := func(a, b string) bool {
		if trim {
			return strings.TrimSpace(a) == strings.TrimSpace(b)
		}
		return a == b
	}
	for i := 0; i <= len(lines)-len(expected); i++ {
		match := true
		for j := range expected {
			if !eq(lines[i+j], expected[j]) {
				match = false
				break
			}
		}
		if match {
			out := make([]string, 0, len(lines)-len(expected)+len(replacement))
			out = append(out, lines[:i]...)
			out = append(out, replacement...)
			out = append(out, lines[i+len(expected):]...)
			return out, true
		}
	}
	return nil, false
}

func normalizeLinesForMatch(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = strings.TrimSpace(l)
	}
	return out
}

func matchContentBlocks(normTarget []string, changed []bool, existing [][]string, normAdded []string, inWindow bool) []int {
	addedIdx := make(map[string][]int)
	for j, line := range normAdded {
		if line == "" {
			continue
		}
		addedIdx[line] = append(addedIdx[line], j)
	}
	hit := make([]bool, len(normTarget))

	// Pass 1: Contiguous runs of >= 2 non-empty matching lines (works both in-window and out-of-window).
	for i := 0; i < len(normTarget); i++ {
		if !changed[i] || len(existing[i]) > 0 || hit[i] || normTarget[i] == "" {
			continue
		}
		positions := addedIdx[normTarget[i]]
		if len(positions) == 0 {
			continue
		}
		bestLen := 0
		for _, startJ := range positions {
			tPos, aPos := i, startJ
			nonEmpty := 0
			runLen := 0
			for tPos < len(normTarget) && aPos < len(normAdded) && changed[tPos] && len(existing[tPos]) == 0 {
				if normTarget[tPos] != normAdded[aPos] {
					break
				}
				if normTarget[tPos] != "" {
					nonEmpty++
				}
				runLen++
				tPos++
				aPos++
			}
			if nonEmpty >= 2 && runLen > bestLen {
				bestLen = runLen
			}
		}
		if bestLen > 0 {
			for k := 0; k < bestLen; k++ {
				hit[i+k] = true
			}
			i += bestLen - 1
		}
	}

	// Pass 2 (in-window only): Single-line high-entropy matches for 1-line edits.
	if inWindow {
		for i := 0; i < len(normTarget); i++ {
			if !changed[i] || len(existing[i]) > 0 || hit[i] {
				continue
			}
			if isHighEntropyLine(normTarget[i]) && len(addedIdx[normTarget[i]]) > 0 {
				hit[i] = true
			}
		}
	}

	var out []int
	for i, ok := range hit {
		if ok {
			out = append(out, i)
		}
	}
	return out
}

func isHighEntropyLine(trimmed string) bool {
	if len(trimmed) < 12 {
		return false
	}
	switch trimmed {
	case "return nil", "return err", "return true", "return false", "returnnil", "returnerr", "returntrue", "returnfalse":
		return false
	}
	return true
}

func stripWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if !unicode.IsSpace(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func stripWhitespaceLines(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = stripWhitespace(l)
	}
	return out
}

func replaceSubsliceCompact(lines, expected, replacement []string) ([]string, bool) {
	if len(expected) == 0 || len(expected) > len(lines) {
		return nil, false
	}
	compactLines := stripWhitespaceLines(lines)
	compactExpected := stripWhitespaceLines(expected)
	for i := 0; i <= len(lines)-len(expected); i++ {
		match := true
		for j := range expected {
			if compactLines[i+j] != compactExpected[j] {
				match = false
				break
			}
		}
		if match {
			out := make([]string, 0, len(lines)-len(expected)+len(replacement))
			out = append(out, lines[:i]...)
			out = append(out, replacement...)
			out = append(out, lines[i+len(expected):]...)
			return out, true
		}
	}
	return nil, false
}

func alignByCompactDiff(compactCur, compactTarget []string, curStacks [][]string, changed []bool, resultStacks [][]string) {
	oldIdx, newIdx := 0, 0
	for _, h := range attribution.DiffLines(compactCur, compactTarget) {
		for newIdx < h.NewStart {
			if changed[newIdx] && len(resultStacks[newIdx]) == 0 && oldIdx < len(curStacks) && len(curStacks[oldIdx]) > 0 {
				resultStacks[newIdx] = slices.Clone(curStacks[oldIdx])
			}
			oldIdx++
			newIdx++
		}
		oldIdx = h.OldStart + h.OldCount
		newIdx = h.NewStart + h.NewCount
	}
	for newIdx < len(compactTarget) && oldIdx < len(curStacks) {
		if changed[newIdx] && len(resultStacks[newIdx]) == 0 && len(curStacks[oldIdx]) > 0 {
			resultStacks[newIdx] = slices.Clone(curStacks[oldIdx])
		}
		oldIdx++
		newIdx++
	}
}

func alignByCompactSplit(compactCur, compactTarget []string, curStacks [][]string, changed []bool, resultStacks [][]string) {
	sourceByCompact := make(map[string][]string)
	for i, line := range compactCur {
		if len(line) < 12 || i >= len(curStacks) || len(curStacks[i]) == 0 {
			continue
		}
		sourceByCompact[line] = curStacks[i]
	}
	if len(sourceByCompact) == 0 {
		return
	}
	const maxSpan = 12
	for i := 0; i < len(compactTarget); i++ {
		if !changed[i] || len(resultStacks[i]) > 0 || compactTarget[i] == "" {
			continue
		}
		var b strings.Builder
		for j := i; j < len(compactTarget) && j-i < maxSpan; j++ {
			if !changed[j] || len(resultStacks[j]) > 0 {
				break
			}
			b.WriteString(compactTarget[j])
			if j == i {
				continue
			}
			if st, ok := sourceByCompact[b.String()]; ok {
				for k := i; k <= j; k++ {
					resultStacks[k] = slices.Clone(st)
				}
				i = j
				break
			}
		}
	}
}

func matchCompactSplits(compactTarget []string, changed []bool, existing [][]string, compactAdded []string) []int {
	addedSet := make(map[string]bool)
	for _, line := range compactAdded {
		if len(line) >= 12 {
			addedSet[line] = true
		}
	}
	if len(addedSet) == 0 {
		return nil
	}
	const maxSpan = 12
	var out []int
	for i := 0; i < len(compactTarget); i++ {
		if !changed[i] || len(existing[i]) > 0 || compactTarget[i] == "" {
			continue
		}
		var b strings.Builder
		for j := i; j < len(compactTarget) && j-i < maxSpan; j++ {
			if !changed[j] || len(existing[j]) > 0 {
				break
			}
			b.WriteString(compactTarget[j])
			if j == i {
				continue
			}
			if addedSet[b.String()] {
				for k := i; k <= j; k++ {
					out = append(out, k)
				}
				i = j
				break
			}
		}
	}
	return out
}
