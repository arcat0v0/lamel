package gitcli_test

import (
	"bytes"
	"github.com/arcat0v0/lamel/internal/gitcli"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestRefBlobsAndMissingObjects(t *testing.T) {
	ctx := t.Context()
	r := testRepo(t)
	ref := "refs/notes/test-config"
	name := filepath.Join("nested", "entry file")
	if data, ok, err := r.ReadRefBlob(ctx, ref, name); data != nil || ok || err != nil {
		t.Fatal(data, ok, err)
	}
	data := []byte{0, '\n', 255, 1}
	check(t, r.WriteRefBlob(ctx, ref, name, data, nil, "one"))
	got, ok, err := r.ReadRefBlob(ctx, ref, name)
	check(t, err)
	if !ok || !bytes.Equal(got, data) {
		t.Fatal(got, ok)
	}
	_, ok, err = r.ReadRefBlob(ctx, ref, "absent")
	check(t, err)
	if ok {
		t.Fatal("unexpected object")
	}
	root, _, err := r.ResolveRef(ctx, ref)
	check(t, err)
	check(t, r.WriteRefBlob(ctx, ref, name, nil, []string{}, "orphan"))
	parents, err := r.CommitParents(ctx, ref)
	check(t, err)
	if len(parents) != 0 {
		t.Fatal(parents)
	}
	tip, _, err := r.ResolveRef(ctx, ref)
	check(t, err)
	check(t, r.WriteRefBlob(ctx, ref, name, data, []string{root, tip, root}, "merge"))
	parents, err = r.CommitParents(ctx, ref)
	check(t, err)
	if !reflect.DeepEqual(parents, []string{root, tip}) {
		t.Fatal(parents)
	}
	if _, _, err = r.ReadBlob(ctx, ref); err == nil {
		t.Fatal("accepted commit as blob")
	}
	if _, _, err = gitcli.NewRepo(t.TempDir(), r.Runner()).ReadBlob(ctx, "HEAD"); err == nil {
		t.Fatal("repository error was lost")
	}
	if status := git(t, r, "status", "--porcelain"); status != "" {
		t.Fatal(status)
	}
}

func TestWorkingTreeBlameAndEmptyNote(t *testing.T) {
	r := testRepo(t)
	ctx := t.Context()
	name := "empty.txt"
	file := filepath.Join(r.Dir(), name)
	check(t, os.WriteFile(file, nil, 0600))
	git(t, r, "add", name)
	git(t, r, "commit", "-m", "empty")
	lines, err := r.BlamePorcelain(ctx, "HEAD", name, false)
	check(t, err)
	if len(lines) != 0 {
		t.Fatal(lines)
	}
	check(t, os.WriteFile(file, []byte("new\n"), 0600))
	lines, err = r.BlamePorcelain(ctx, "", name, false)
	check(t, err)
	if len(lines) != 1 || lines[0].Content != "new" {
		t.Fatal(lines)
	}
	ref := "refs/notes/test"
	check(t, r.WriteNote(ctx, ref, "HEAD", nil))
	data, ok, err := r.ReadNote(ctx, ref, "HEAD")
	check(t, err)
	if !ok || len(data) != 0 {
		t.Fatal(data, ok)
	}
	check(t, r.RemoveNote(ctx, ref, "HEAD"))
	check(t, r.RemoveNote(ctx, ref, "HEAD"))
	data, ok, err = r.ReadNote(ctx, ref, "HEAD")
	check(t, err)
	if ok || data != nil {
		t.Fatal(data, ok)
	}
}
