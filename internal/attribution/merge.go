package attribution

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
)

func MergeNoteDocs(ours, theirs *NoteDoc) (*NoteDoc, error) {
	return MergeNoteDocsWithLineCounts(ours, theirs, nil)
}

func MergeNoteDocsWithLineCounts(ours, theirs *NoteDoc, lineCounts map[string]int) (*NoteDoc, error) {
	for path, count := range lineCounts {
		if count < 0 {
			return nil, fmt.Errorf("negative line count for %q", path)
		}
	}
	for _, doc := range []*NoteDoc{ours, theirs} {
		if !doc.IsEmpty() {
			if err := doc.Validate(); err != nil {
				return nil, err
			}
		}
	}
	if ours.IsEmpty() {
		ours, theirs = theirs, ours
	}
	if ours.IsEmpty() {
		return nil, nil
	}
	if theirs.IsEmpty() {
		if len(lineCounts) == 0 {
			clone := ours.Clone()
			clone.Prune()
			return clone, nil
		}
		theirs = NewNoteDoc()
	}
	builder := newNoteBuilder()
	for _, doc := range []*NoteDoc{ours, theirs} {
		for _, a := range doc.Actors {
			builder.intern(a)
		}
	}
	paths := maps.Clone(ours.Files)
	maps.Copy(paths, theirs.Files)
	for path := range paths {
		length, known := lineCounts[path]
		a, b := ours.Files[path], theirs.Files[path]
		whole := a.All != "" || len(a.AllStack) > 0 || b.All != "" || len(b.AllStack) > 0
		if !known {
			if whole {
				length = math.MaxInt32
			}
			for _, f := range []FileAttribution{a, b} {
				if n := len(f.Spans); n > 0 {
					length = max(length, f.Spans[n-1].End)
				}
			}
		}
		ends := []int{length}
		for _, f := range []FileAttribution{a, b} {
			for _, sp := range f.Spans {
				if sp.Start > 1 && sp.Start <= length {
					ends = append(ends, sp.Start-1)
				}
				if sp.End < length {
					ends = append(ends, sp.End)
				}
			}
		}
		slices.Sort(ends)
		var spans []Span
		previousEnd := 0
		for _, end := range slices.Compact(ends) {
			if end == 0 {
				continue
			}
			start := previousEnd + 1
			previousEnd = end
			stack := preferredStack(resolve(ours, path, start), resolve(theirs, path, start))
			if len(stack) == 0 {
				continue
			}
			keys := builder.keys(stack)
			if n := len(spans); n > 0 && spans[n-1].End == start-1 && slices.Equal(spans[n-1].EffectiveStack(), keys) {
				spans[n-1].End = end
				continue
			}
			sp := Span{Start: start, End: end}
			if len(keys) == 1 {
				sp.ActorID = keys[0]
			} else {
				sp.Stack = keys
			}
			spans = append(spans, sp)
		}
		file := FileAttribution{Spans: spans}
		if (known || whole) && len(spans) == 1 && spans[0].Start == 1 && spans[0].End == length {
			file = FileAttribution{All: spans[0].ActorID, AllStack: spans[0].Stack}
		}
		builder.files[path] = file
	}
	return builder.finish(), nil
}

func preferredStack(a, b []Actor) []Actor {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	ta, tb := a[len(a)-1].Timestamp.UTC(), b[len(b)-1].Timestamp.UTC()
	if ta.After(tb) {
		return a
	}
	if tb.After(ta) {
		return b
	}
	if slices.CompareFunc(a, b, func(x, y Actor) int { return strings.Compare(x.CanonicalKey(), y.CanonicalKey()) }) >= 0 {
		return a
	}
	return b
}
