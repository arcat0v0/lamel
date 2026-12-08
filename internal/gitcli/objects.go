package gitcli

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

func (r *Repo) objectID(ctx context.Context, data []byte, args ...string) (string, error) {
	out, err := r.run(ctx, data, args...)
	return strings.TrimSpace(string(out)), err
}

func (r *Repo) HashObject(ctx context.Context, data []byte) (string, error) {
	return r.objectID(ctx, data, "hash-object", "-w", "--stdin")
}

func (r *Repo) ReadBlob(ctx context.Context, obj string) ([]byte, bool, error) {
	if strings.ContainsRune(obj, 0) {
		return nil, false, fmt.Errorf("invalid object expression %q", obj)
	}
	out, err := r.run(ctx, []byte(obj+"\x00"), "cat-file", "--batch", "-z")
	if err != nil {
		return nil, false, err
	}
	if string(out) == obj+" missing\n" || string(out) == obj+" missing\r\n" {
		return nil, false, nil
	}
	header, body, ok := bytes.Cut(out, []byte{'\n'})
	fields := strings.Fields(string(header))
	if !ok || len(fields) != 3 || fields[1] != "blob" {
		return nil, false, fmt.Errorf("expected blob for %q, got %q", obj, header)
	}
	size, err := strconv.Atoi(fields[2])
	if err != nil || size < 0 || size >= len(body) || !slices.Contains([]string{"\n", "\r\n"}, string(body[size:])) {
		return nil, false, fmt.Errorf("invalid blob length for %q", obj)
	}
	return body[:size], true, nil
}

func (r *Repo) WriteNote(ctx context.Context, ref, sha string, data []byte) error {
	blob, err := r.HashObject(ctx, data)
	if err != nil {
		return err
	}
	return r.command(ctx, "notes", "--ref="+ref, "add", "-f", "--allow-empty", "-C", blob, sha)
}

func (r *Repo) ReadNote(ctx context.Context, ref, sha string) ([]byte, bool, error) {
	blob, err := r.line(ctx, "notes", "--ref="+ref, "list", sha)
	if exitCode(err, 1) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return r.ReadBlob(ctx, blob)
}

func (r *Repo) RemoveNote(ctx context.Context, ref, sha string) error {
	ok, err := r.RefExists(ctx, ref)
	if !ok || err != nil {
		return err
	}
	return r.command(ctx, "notes", "--ref="+ref, "remove", "--ignore-missing", sha)
}

func (r *Repo) ListNotes(ctx context.Context, ref string) (map[string]string, error) {
	out, err := r.line(ctx, "notes", "--ref="+ref, "list")
	if err != nil {
		return nil, err
	}
	result := make(map[string]string)
	for line := range strings.SplitSeq(out, "\n") {
		if line == "" {
			continue
		}
		pair := strings.Fields(line)
		if len(pair) != 2 {
			return nil, fmt.Errorf("invalid notes entry %q", line)
		}
		result[pair[1]] = pair[0]
	}
	return result, nil
}

func (r *Repo) commitTree(ctx context.Context, tree string, parents []string, message string) (string, error) {
	args := []string{"commit-tree", tree}
	seen := make(map[string]bool)
	for _, p := range parents {
		if p != "" && !seen[p] {
			args = append(args, "-p", p)
			seen[p] = true
		}
	}
	return r.objectID(ctx, []byte(message), args...)
}

func validOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func (r *Repo) WriteNotesTree(ctx context.Context, ref string, parents []string, notes map[string]string, message string) error {
	keys := make([]string, 0, len(notes))
	for key := range notes {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var entries bytes.Buffer
	for _, key := range keys {
		blob := notes[key]
		if !validOID(key) || !validOID(blob) {
			return fmt.Errorf("invalid notes entry %q %q", key, blob)
		}
		fmt.Fprintf(&entries, "100644 blob %s\t%s\n", blob, key)
	}
	tree, err := r.objectID(ctx, entries.Bytes(), "mktree")
	if err != nil {
		return err
	}
	sha, err := r.commitTree(ctx, tree, parents, message)
	if err != nil {
		return err
	}
	return r.UpdateRef(ctx, ref, sha)
}

func (r *Repo) ReadRefBlob(ctx context.Context, ref, name string) ([]byte, bool, error) {
	return r.ReadBlob(ctx, ref+":"+filepath.ToSlash(name))
}

func (r *Repo) WriteRefBlob(ctx context.Context, ref, name string, data []byte, parents []string, message string) error {
	parts := strings.Split(filepath.ToSlash(name), "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsRune(part, 0) {
			return fmt.Errorf("invalid tree path %q", name)
		}
	}
	tip, exists, err := r.ResolveRef(ctx, ref)
	if err != nil {
		return err
	}
	if parents == nil && exists {
		parents = []string{tip}
	}
	id, err := r.HashObject(ctx, data)
	if err != nil {
		return err
	}
	mode := "100644 blob"
	for i := len(parts) - 1; i >= 0; i-- {
		record := fmt.Sprintf("%s %s\t%s\x00", mode, id, parts[i])
		id, err = r.objectID(ctx, []byte(record), "mktree", "-z")
		if err != nil {
			return err
		}
		mode = "040000 tree"
	}
	sha, err := r.commitTree(ctx, id, parents, message)
	if err != nil {
		return err
	}
	return r.command(ctx, "update-ref", ref, sha, tip)
}

func (r *Repo) ShowFileAtRev(ctx context.Context, rev, relPath string) ([]byte, bool, error) {
	return r.ReadRefBlob(ctx, rev, relPath)
}

func (r *Repo) CaptureWorktreeTree(ctx context.Context) (string, error) {
	top, err := r.TopLevel(ctx)
	if err != nil {
		return "", err
	}
	tmpDir, err := os.MkdirTemp("", "lamel-idx-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)
	idx := filepath.Join(tmpDir, "index")
	isolated := (&Repo{dir: top, runner: r.runner}).withEnv("GIT_INDEX_FILE=" + idx)
	if err := isolated.command(ctx, "add", "-A", "--", "."); err != nil {
		return "", err
	}
	tree, err := isolated.objectID(ctx, nil, "write-tree")
	if err != nil {
		return "", err
	}
	if !validOID(tree) {
		return "", fmt.Errorf("invalid tree oid %q", tree)
	}
	return tree, nil
}

func (r *Repo) DiffTreePaths(ctx context.Context, preTree, postTree string) ([]string, error) {
	if preTree == "" || postTree == "" || preTree == postTree {
		return nil, nil
	}
	out, err := r.run(ctx, nil, "diff-tree", "-r", "-z", "--no-renames", "--name-only", "--diff-filter=AMD", preTree, postTree)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	raw := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	paths := make([]string, 0, len(raw))
	for _, p := range raw {
		if p != "" {
			paths = append(paths, filepath.ToSlash(p))
		}
	}
	return paths, nil
}
