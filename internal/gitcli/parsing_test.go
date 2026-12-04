package gitcli

import (
	"reflect"
	"strings"
	"testing"
)

func TestBlamePorcelainRecords(t *testing.T) {
	sha := strings.Repeat("a", 40)
	content := strings.Repeat("x", 100000)
	raw := strings.Join([]string{sha + " 4 8 1", "author Alice Example", "author-mail <alice@example.test>", "author-time 1234", "filename \"space\\tname\"", "\t" + content, ""}, "\r\n")
	lines, err := parseBlame(raw)
	if err != nil || len(lines) != 1 {
		t.Fatal(len(lines), err)
	}
	line := lines[0]
	if line.CommitSHA != sha || line.OrigPath != "space\tname" || line.Author != "Alice Example" || line.AuthorEmail != "alice@example.test" || line.AuthorTime.Unix() != 1234 || line.OrigLine != 4 || line.FinalLine != 8 || line.Content != content {
		t.Fatal("incorrect blame fields")
	}
	lines, err = parseBlame("")
	if len(lines) != 0 || err != nil {
		t.Fatal(lines, err)
	}
	for _, bad := range []string{"bad", sha + " 1 1\nfilename file", sha + " x 1\n", sha + " 1 1\nauthor-time bad\n\tline\n"} {
		if _, err := parseBlame(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestNameStatusRecords(t *testing.T) {
	fields := nulFields([]byte("C090\x00 leading \x00tab\tnewline\n\x00D\x00文\x00"))
	change, fields, err := nextChange(fields)
	if err != nil || change != (FileChange{"C", " leading ", "tab\tnewline\n"}) {
		t.Fatal(change, err)
	}
	change, fields, err = nextChange(fields)
	if err != nil || len(fields) != 0 || !reflect.DeepEqual(change, FileChange{Status: "D", Path: "文"}) {
		t.Fatal(change, fields, err)
	}
	if _, _, err := nextChange([]string{"R100", "old"}); err == nil {
		t.Fatal("accepted truncated rename")
	}
}
