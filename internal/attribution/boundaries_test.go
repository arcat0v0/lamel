package attribution

import (
	"math"
	"testing"
)

func TestMergeKnownLengthOfOneSidedNote(t *testing.T) {
	doc := ownerNote("p", Actor{Kind: KindHuman}, [][]string{{"id"}})
	doc.Files["p"] = FileAttribution{Spans: []Span{{Start: 2, End: math.MaxInt32, ActorID: "id"}}}
	for _, count := range []int{0, 1, 5} {
		merged, err := MergeNoteDocsWithLineCounts(doc, &NoteDoc{}, map[string]int{"p": count})
		if err != nil {
			t.Fatal(err)
		}
		if count < 2 {
			equal(t, merged, nil)
		} else {
			equal(t, merged.Files["p"].Spans[0].End, count)
		}
	}
}

func TestStructuredEditsKeepUneditedDuplicate(t *testing.T) {
	baseline := "key\nsame\nend"
	stacks := [][]string{{"key"}, {"original"}, {"end"}}
	for _, tc := range []struct {
		after string
		edits []TextEdit
		want  [][]string
	}{
		{"key\nsame\nsame\nend", []TextEdit{{"key\n", "key\nsame\n"}}, [][]string{{"key"}, {"agent"}, {"original"}, {"end"}}},
		{baseline, []TextEdit{{"same", "intermediate"}, {"intermediate", "same"}}, stacks},
		{"key\nsame\nend", []TextEdit{{"E", "e"}}, stacks},
	} {
		equal(t, ProjectStructuredEdits(baseline, tc.after, stacks, tc.edits, "agent"), tc.want)
	}
}

func TestCanonicalMergeCollision(t *testing.T) {
	a := ownerNote("p", Actor{Kind: KindHuman, SessionID: "x\x00y", TaskID: "z"}, [][]string{{"id"}})
	b := ownerNote("p", Actor{Kind: KindHuman, SessionID: "x", TaskID: "y\x00z"}, [][]string{{"id"}})
	equal(t, a.Actors["id"].CanonicalKey(), b.Actors["id"].CanonicalKey())
	left, err := MergeNoteDocs(a, b)
	if err != nil {
		t.Fatal(err)
	}
	right, err := MergeNoteDocs(b, a)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, left, right)
}
