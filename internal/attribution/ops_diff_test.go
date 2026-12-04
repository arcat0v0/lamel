package attribution

import (
	"reflect"
	"slices"
	"testing"
)

func equal[T any](t *testing.T, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestLineAndDocumentOperations(t *testing.T) {
	for _, tc := range []struct {
		file FileAttribution
		want [][]string
	}{
		{FileAttribution{}, [][]string{nil, nil, nil}},
		{FileAttribution{All: "b"}, [][]string{{"b"}, {"b"}, {"b"}}},
		{FileAttribution{AllStack: []string{"a", "", "a", "b"}}, [][]string{{"a", "b"}, {"a", "b"}, {"a", "b"}}},
		{FileAttribution{Spans: []Span{{Start: 2, End: 8, Stack: []string{"a", "a", "b"}}}}, [][]string{nil, {"a", "b"}, {"a", "b"}}},
	} {
		equal(t, tc.file.Expand(3), tc.want)
		equal(t, tc.file.Expand(0), nil)
		equal(t, tc.file.LineStack(0), nil)
		for i, s := range tc.want {
			equal(t, tc.file.LineStack(i+1), s)
			var last string
			if len(s) > 0 {
				last = s[len(s)-1]
			}
			equal(t, tc.file.LineActor(i+1), last)
		}
	}
	var doc *NoteDoc
	equal(t, doc.IsEmpty(), true)
	equal(t, doc.Clone(), nil)
	doc.Prune()
	doc = NewNoteDoc()
	doc.Actors["a"] = Actor{Kind: KindHuman, Operator: &Operator{Name: "A"}}
	doc.Actors["b"] = Actor{Kind: KindUnknown}
	doc.Actors["unused"] = Actor{Kind: KindUnknown}
	doc.Files["empty"] = FileAttribution{}
	equal(t, doc.IsEmpty(), true)
	doc.Files["p"] = FileAttribution{Spans: []Span{{Start: 1, End: 2, Stack: []string{"a", "b"}}}}
	doc.Files["whole"] = FileAttribution{AllStack: []string{"a", "b"}}
	clone := doc.Clone()
	equal(t, clone, doc)
	clone.Prune()
	equal(t, len(clone.Actors), 2)
	equal(t, len(clone.Files), 2)
	clone.Files["p"].Spans[0].Stack[0] = "x"
	clone.Files["whole"].AllStack[0] = "y"
	clone.Actors["a"].Operator.Name = "Z"
	equal(t, doc.Files["p"].LineStack(1), []string{"a", "b"})
	equal(t, doc.Files["whole"].AllStack[0], "a")
	equal(t, doc.Actors["a"].Operator.Name, "A")
	for raw, want := range map[string]string{"": "", "./a\\b/" + "/c": "a/b/c", "/a/../b": "b", ".hidden": ".hidden"} {
		equal(t, NormalizePath(raw), want)
	}
}

func TestSplitLines(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		lines []string
	}{
		{"", nil}, {"\n", []string{""}}, {"a\n\n", []string{"a", ""}}, {"a\r\nb\r\n", []string{"a", "b"}}, {"a\nb", []string{"a", "b"}}, {"x\ry", []string{"x\ry"}},
	} {
		equal(t, SplitLines([]byte(tc.raw)), tc.lines)
	}
}

func TestDiffMinimality(t *testing.T) {
	inputs := [][]string{nil}
	for i := 0; i < 31; i++ {
		for _, letter := range []string{"a", "b"} {
			inputs = append(inputs, append(slices.Clone(inputs[i]), letter))
		}
	}
	for _, a := range inputs {
		for _, b := range inputs {
			costs := make([]int, len(b)+1)
			for j := range costs {
				costs[j] = j
			}
			for i, x := range a {
				prev := costs[0]
				costs[0] = i + 1
				for j, y := range b {
					next := costs[j+1]
					if x == y {
						costs[j+1] = prev
					} else {
						costs[j+1] = 1 + min(next, costs[j])
					}
					prev = next
				}
			}
			old, newPos, cost := 0, 0, 0
			hunks := DiffLines(a, b)
			equal(t, DiffLines(a, b), hunks)
			for _, h := range hunks {
				if h.OldCount+h.NewCount == 0 || !slices.Equal(a[old:h.OldStart], b[newPos:h.NewStart]) {
					t.Fatalf("invalid hunk %v", h)
				}
				old = h.OldStart + h.OldCount
				newPos = h.NewStart + h.NewCount
				cost += h.NewCount + h.OldCount
			}
			if !slices.Equal(a[old:], b[newPos:]) || cost != costs[len(b)] {
				t.Fatalf("nonminimal diff %v -> %v: %v", a, b, hunks)
			}
		}
	}
}

func TestProjectionAndSettlement(t *testing.T) {
	old := []string{"a", "b", "c"}
	current := []string{"a", "B", "c", "d"}
	stacks := [][]string{{"1"}, {"2"}, {"3"}}
	equal(t, ProjectUntracked(old, current, stacks), [][]string{{"1"}, nil, {"3"}, nil})
	equal(t, ProjectAttributed(old, current, stacks, "4"), [][]string{{"1"}, {"4"}, {"3"}, {"4"}})
	equal(t, ProjectAttributed(old, current, nil, ""), make([][]string, 4))
	for _, tc := range []struct {
		edits []TextEdit
		want  [][]string
	}{
		{[]TextEdit{{"c\r\nd", "C\r\nd"}, {"C", "cc"}}, [][]string{nil, {"2"}, {"agent"}, nil}},
		{nil, [][]string{{"agent"}, {"2"}, {"agent"}, {"agent"}}},
		{[]TextEdit{{"before", "absent"}}, [][]string{{"agent"}, {"2"}, {"agent"}, {"agent"}}},
	} {
		equal(t, ProjectStructuredEdits("a\nb\nc", "A\r\nb\r\ncc\r\nd", stacks, tc.edits, "agent"), tc.want)
	}
	committed, remaining := SettlePartialCommit(old, []string{"a", "B", "c"}, current, [][]string{{"1"}, {"2"}, {"3"}, {"4"}})
	equal(t, committed, [][]string{nil, {"2"}, nil})
	equal(t, remaining, [][]string{nil, nil, nil, {"4"}})
}
