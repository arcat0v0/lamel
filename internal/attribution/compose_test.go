package attribution

import (
	"math"
	"testing"
	"time"
)

func ownerNote(path string, actor Actor, lines [][]string) *NoteDoc {
	doc := NewNoteDoc()
	doc.Actors["id"] = actor
	doc.Files[path] = BuildFileAttribution(lines)
	return doc
}

func actorNames(doc *NoteDoc, path string, n int) []string {
	if doc == nil {
		return nil
	}
	var names []string
	for _, id := range doc.Files[path].LineStack(n) {
		a := doc.Actors[id]
		if a.Kind == KindUnknown {
			names = append(names, "unknown")
		} else {
			names = append(names, a.Summary)
		}
	}
	return names
}

func TestComposeHistory(t *testing.T) {
	a := Actor{Kind: KindHuman, Summary: "A"}
	b := Actor{Kind: KindHuman, Summary: "B"}
	base := []string{"keep", "old"}
	first := []string{"keep", "one"}
	second := []string{"keep", "two", "three"}
	third := []string{"keep", "two", "THREE", "new"}
	commits := []SquashCommit{
		{Files: []SquashFileChange{{Path: "p", BeforeLines: base, AfterLines: first}, {Path: "dead", AfterLines: first}}, Note: ownerNote("p", a, [][]string{{"id"}, {"id"}})},
		{Files: []SquashFileChange{{Path: "q", PrevPath: "p", BeforeLines: first, AfterLines: second}, {Path: "dead", Deleted: true}}, Note: ownerNote("q", b, [][]string{nil, {"id"}, {"id"}})},
		{Files: []SquashFileChange{{Path: "q", BeforeLines: second, AfterLines: third}}},
	}
	doc, err := ComposeSquash(commits, map[string][]string{"p": base}, map[string][]string{"q": {"keep", "two", "THREE", "conflict"}})
	if err != nil {
		t.Fatal(err)
	}
	equal(t, len(doc.Files), 1)
	for i, w := range [][]string{nil, {"A", "B"}, {"A", "B", "unknown"}, nil} {
		equal(t, actorNames(doc, "q", i+1), w)
	}
	empty, err := ComposeSquash(commits, nil, map[string][]string{})
	if err != nil {
		t.Fatal(err)
	}
	equal(t, empty, nil)
	unknown := ownerNote("p", Actor{Kind: KindUnknown}, [][]string{{"id"}})
	empty, err = ComposeSquash([]SquashCommit{{Files: []SquashFileChange{{Path: "p", AfterLines: first}}, Note: unknown}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, empty, nil)
}

func TestRewriteOverlay(t *testing.T) {
	a := ownerNote("p", Actor{Kind: KindHuman, Summary: "A"}, [][]string{{"id"}})
	b := ownerNote("p", Actor{Kind: KindHuman, Summary: "B"}, [][]string{nil, {"id"}, {"id"}, nil})
	old := map[string][]string{"p": {"keep", "change", "override"}}
	newFiles := map[string][]string{"p": {"keep", "changed", "override", "insert"}}
	doc, err := ReconcileRewrite(old, newFiles, a, b)
	if err != nil {
		t.Fatal(err)
	}
	for i, w := range [][]string{{"A"}, {"B"}, {"B"}, nil} {
		equal(t, actorNames(doc, "p", i+1), w)
	}
}

func TestMergeFileExtents(t *testing.T) {
	a := ownerNote("p", Actor{Kind: KindHuman, Summary: "Z"}, [][]string{{"id"}})
	b := ownerNote("p", Actor{Kind: KindHuman, Summary: "B", Timestamp: time.Unix(10, 0)}, [][]string{nil, {"id"}, nil})
	for _, tc := range []struct {
		counts map[string]int
		end    int
	}{{nil, math.MaxInt32}, {map[string]int{"p": 10}, 10}} {
		doc, err := MergeNoteDocsWithLineCounts(a, b, tc.counts)
		if err != nil {
			t.Fatal(err)
		}
		rev, err := MergeNoteDocsWithLineCounts(b, a, tc.counts)
		if err != nil {
			t.Fatal(err)
		}
		equal(t, doc, rev)
		for i, w := range [][]string{{"Z"}, {"B"}, {"Z"}} {
			equal(t, actorNames(doc, "p", i+1), w)
		}
		equal(t, doc.Files["p"].Spans[2].End, tc.end)
	}
	b.Actors["id"] = Actor{Kind: KindHuman, Summary: "B"}
	doc, err := MergeNoteDocs(a, b)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, actorNames(doc, "p", 2), []string{"Z"})
	b.Files["p"] = FileAttribution{Spans: []Span{{Start: 1, End: 3, ActorID: "id"}}}
	doc, err = MergeNoteDocs(b, b)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, actorNames(doc, "p", 4), nil)
}

func TestInvalidNotes(t *testing.T) {
	bad := NewNoteDoc()
	bad.Files["p"] = FileAttribution{All: "missing"}
	for _, call := range []func() (*NoteDoc, error){
		func() (*NoteDoc, error) { return MergeNoteDocs(nil, bad) },
		func() (*NoteDoc, error) { return ReconcileRewrite(nil, nil, bad, nil) },
		func() (*NoteDoc, error) { return ComposeSquash([]SquashCommit{{Note: bad}}, nil, nil) },
	} {
		if _, err := call(); err == nil {
			t.Fatal("accepted dangling actor reference")
		}
	}
}
