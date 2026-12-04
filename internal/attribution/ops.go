package attribution

import (
	"maps"
	"path"
	"slices"
	"sort"
	"strings"
)

func (f FileAttribution) stackAt(line int) []string {
	if line < 1 {
		return nil
	}
	if f.All != "" {
		return []string{f.All}
	}
	if len(f.AllStack) > 0 {
		return f.AllStack
	}
	i := sort.Search(len(f.Spans), func(i int) bool { return f.Spans[i].End >= line })
	if i < len(f.Spans) && f.Spans[i].Start <= line {
		return f.Spans[i].EffectiveStack()
	}
	return nil
}

func (f FileAttribution) LineStack(line int) []string { return normalizeStack(f.stackAt(line)) }
func (f FileAttribution) LineActor(line int) string {
	stack := f.stackAt(line)
	for i := len(stack) - 1; i >= 0; i-- {
		if stack[i] != "" {
			return stack[i]
		}
	}
	return ""
}

func (f FileAttribution) Expand(totalLines int) [][]string {
	if totalLines <= 0 {
		return nil
	}
	lines := make([][]string, totalLines)
	if f.All != "" || len(f.AllStack) > 0 {
		stack := f.stackAt(1)
		for i := range lines {
			lines[i] = normalizeStack(stack)
		}
	} else {
		for _, s := range f.Spans {
			stack := s.EffectiveStack()
			for i := max(1, s.Start) - 1; i < min(s.End, totalLines); i++ {
				lines[i] = normalizeStack(stack)
			}
		}
	}
	return lines
}

func (d *NoteDoc) IsEmpty() bool {
	if d != nil {
		for _, f := range d.Files {
			if !f.IsEmpty() {
				return false
			}
		}
	}
	return true
}

func (d *NoteDoc) Prune() {
	if d == nil {
		return
	}
	used := map[string]bool{}
	for p, f := range d.Files {
		if f.IsEmpty() {
			delete(d.Files, p)
			continue
		}
		if f.All != "" {
			used[f.All] = true
		}
		for _, id := range f.AllStack {
			used[id] = true
		}
		for _, s := range f.Spans {
			for _, id := range s.EffectiveStack() {
				used[id] = true
			}
		}
	}
	for id := range d.Actors {
		if !used[id] {
			delete(d.Actors, id)
		}
	}
}

func (a Actor) clone() Actor {
	if a.Operator != nil {
		op := *a.Operator
		a.Operator = &op
	}
	return a
}

func (d *NoteDoc) Clone() *NoteDoc {
	if d == nil {
		return nil
	}
	out := &NoteDoc{Version: d.Version, Actors: maps.Clone(d.Actors), Files: maps.Clone(d.Files)}
	for id, a := range d.Actors {
		out.Actors[id] = a.clone()
	}
	for p, f := range d.Files {
		f.AllStack = slices.Clone(f.AllStack)
		f.Spans = slices.Clone(f.Spans)
		for i := range f.Spans {
			f.Spans[i].Stack = slices.Clone(f.Spans[i].Stack)
		}
		out.Files[p] = f
	}
	return out
}

func NormalizePath(raw string) string {
	return strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(raw, "\\", "/")), "/")
}
