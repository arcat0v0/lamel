package attribution

import (
	"maps"
	"slices"
	"strconv"
)

type SquashFileChange struct {
	Path        string
	PrevPath    string
	BeforeLines []string
	AfterLines  []string
	Deleted     bool
}

type SquashCommit struct {
	Files []SquashFileChange
	Note  *NoteDoc
}

type fileHistory struct {
	lines  []string
	stacks [][]Actor
}

func resolve(doc *NoteDoc, path string, line int) []Actor {
	if doc == nil {
		return nil
	}
	var stack []Actor
	for _, id := range doc.Files[path].stackAt(line) {
		stack = appendActor(stack, doc.Actors[id])
	}
	return stack
}

func appendActor(stack []Actor, a Actor) []Actor {
	if len(stack) == 0 || stack[len(stack)-1].CanonicalKey() != a.CanonicalKey() {
		return append(stack, a)
	}
	return stack
}

func (f fileHistory) project(lines []string) fileHistory {
	if slices.Equal(f.lines, lines) && len(f.stacks) == len(lines) {
		return f
	}
	projected := make([][]Actor, len(lines))
	for i, old := range unchangedIndices(f.lines, lines) {
		if old >= 0 && old < len(f.stacks) {
			projected[i] = f.stacks[old]
		}
	}
	return fileHistory{lines, projected}
}

func (f fileHistory) apply(change SquashFileChange, note *NoteDoc) fileHistory {
	before := f.project(change.BeforeLines)
	stacks := make([][]Actor, len(change.AfterLines))
	old, next := 0, 0
	for _, h := range DiffLines(change.BeforeLines, change.AfterLines) {
		copy(stacks[next:h.NewStart], before.stacks[old:h.OldStart])
		for k := range h.NewCount {
			i := h.NewStart + k
			var stack []Actor
			if h.OldCount > 0 {
				stack = slices.Clone(before.stacks[h.OldStart+min(k, h.OldCount-1)])
			}
			added := resolve(note, change.Path, i+1)
			if len(added) == 0 && len(stack) > 0 {
				stack = appendActor(stack, Actor{Kind: KindUnknown})
			}
			for _, a := range added {
				stack = appendActor(stack, a)
			}
			stacks[i] = stack
		}
		old = h.OldStart + h.OldCount
		next = h.NewStart + h.NewCount
	}
	copy(stacks[next:], before.stacks[old:])
	return fileHistory{change.AfterLines, stacks}
}

type noteBuilder struct {
	actors map[string]Actor
	files  map[string]FileAttribution
}

func newNoteBuilder() noteBuilder {
	return noteBuilder{map[string]Actor{}, map[string]FileAttribution{}}
}

func (b noteBuilder) keys(stack []Actor) []string {
	var keys []string
	for _, a := range stack {
		keys = append(keys, b.intern(a))
	}
	return keys
}

func metadata(a Actor) []string {
	var op Operator
	if a.Operator != nil {
		op = *a.Operator
	}
	return []string{string(a.Kind), a.Agent, a.Model, op.Name, op.Email, a.SessionID, a.TaskID, a.Summary}
}

func (b noteBuilder) intern(a Actor) string {
	key := a.CanonicalKey()
	if existing, ok := b.actors[key]; ok && slices.Compare(metadata(existing), metadata(a)) <= 0 {
		return key
	}
	a = a.clone()
	a.Timestamp = a.Timestamp.UTC()
	if a.Operator != nil && *a.Operator == (Operator{}) {
		a.Operator = nil
	}
	b.actors[key] = a
	return key
}

func (b noteBuilder) putFile(path string, stacks [][]Actor) {
	lines := make([][]string, len(stacks))
	for i, stack := range stacks {
		lines[i] = b.keys(stack)
	}
	b.files[path] = BuildFileAttribution(lines)
}

func (b noteBuilder) finish() *NoteDoc {
	temp := &NoteDoc{Version: SchemaVersion, Actors: b.actors, Files: b.files}
	temp.Prune()
	if temp.IsEmpty() {
		return nil
	}
	doc := NewNoteDoc()
	ids := map[string]string{}
	for i, key := range slices.Sorted(maps.Keys(temp.Actors)) {
		id := "a" + strconv.Itoa(i+1)
		ids[key] = id
		doc.Actors[id] = temp.Actors[key]
	}
	for p, f := range temp.Files {
		f.All = ids[f.All]
		for i, key := range f.AllStack {
			f.AllStack[i] = ids[key]
		}
		for i, s := range f.Spans {
			f.Spans[i].ActorID = ids[s.ActorID]
			for j, key := range s.Stack {
				s.Stack[j] = ids[key]
			}
		}
		doc.Files[p] = f
	}
	return doc
}

func ComposeSquash(commits []SquashCommit, baseFiles, finalFiles map[string][]string) (*NoteDoc, error) {
	histories := map[string]fileHistory{}
	for p, lines := range baseFiles {
		histories[p] = fileHistory{lines: lines}
	}
	for _, commit := range commits {
		if commit.Note != nil {
			if err := commit.Note.Validate(); err != nil {
				return nil, err
			}
		}
		updated := map[string]fileHistory{}
		for _, change := range commit.Files {
			if change.Deleted {
				continue
			}
			source := change.PrevPath
			if source == "" {
				source = change.Path
			}
			updated[change.Path] = histories[source].apply(change, commit.Note)
		}
		for _, change := range commit.Files {
			if change.Deleted {
				delete(histories, change.Path)
			}
			if change.PrevPath != "" {
				delete(histories, change.PrevPath)
			}
		}
		maps.Copy(histories, updated)
	}
	builder := newNoteBuilder()
	for path, f := range histories {
		if finalFiles != nil {
			lines, ok := finalFiles[path]
			if !ok {
				continue
			}
			f = f.project(lines)
		}
		for i, stack := range f.stacks {
			if !slices.ContainsFunc(stack, func(a Actor) bool { return a.Kind != KindUnknown }) {
				f.stacks[i] = nil
			}
		}
		builder.putFile(path, f.stacks)
	}
	return builder.finish(), nil
}

func ReconcileRewrite(oldFiles, newFiles map[string][]string, oldDoc, overlayDoc *NoteDoc) (*NoteDoc, error) {
	for _, doc := range []*NoteDoc{oldDoc, overlayDoc} {
		if doc != nil {
			if err := doc.Validate(); err != nil {
				return nil, err
			}
		}
	}
	builder := newNoteBuilder()
	for p, lines := range newFiles {
		stacks := make([][]Actor, len(lines))
		for i, old := range unchangedIndices(oldFiles[p], lines) {
			stacks[i] = resolve(overlayDoc, p, i+1)
			if len(stacks[i]) == 0 && old >= 0 {
				stacks[i] = resolve(oldDoc, p, old+1)
			}
		}
		builder.putFile(p, stacks)
	}
	return builder.finish(), nil
}
