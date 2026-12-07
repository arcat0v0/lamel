package gitcli

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type CommitMetadata struct {
	SHA, AuthorName, AuthorEmail, Subject string
	AuthorTime                            time.Time
}

type FileChange struct{ Status, OldPath, Path string }

type BlameLine struct {
	CommitSHA, OrigPath, Author, AuthorEmail, Content string
	OrigLine, FinalLine                               int
	AuthorTime                                        time.Time
}

type LogEntry struct {
	SHA, ParentSHA, Path, PrevPath, Status, AuthorName, AuthorEmail, Subject string
	AuthorTime                                                               time.Time
}

func unixTime(s string) (time.Time, error) {
	seconds, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(seconds, 0).UTC(), nil
}

func (r *Repo) CommitParents(ctx context.Context, sha string) ([]string, error) {
	s, err := r.line(ctx, "show", "-s", "--format=%P", sha, "--")
	return strings.Fields(s), err
}

const metaFormat = "%H%x00%an%x00%ae%x00%at%x00%s"

func metadata(fields []string) (CommitMetadata, error) {
	if len(fields) != 5 {
		return CommitMetadata{}, fmt.Errorf("expected five commit fields, got %d", len(fields))
	}
	at, err := unixTime(fields[3])
	if err != nil {
		return CommitMetadata{}, err
	}
	return CommitMetadata{SHA: fields[0], AuthorName: fields[1], AuthorEmail: fields[2], AuthorTime: at, Subject: fields[4]}, nil
}

func (r *Repo) CommitMeta(ctx context.Context, sha string) (CommitMetadata, error) {
	s, err := r.line(ctx, "show", "-s", "--no-show-signature", "--format="+metaFormat, sha, "--")
	if err != nil {
		return CommitMetadata{}, err
	}
	return metadata(strings.Split(s, "\x00"))
}

func nulFields(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
}

func nextChange(fields []string) (FileChange, []string, error) {
	if len(fields) < 2 || fields[0] == "" || fields[1] == "" {
		return FileChange{}, nil, fmt.Errorf("incomplete name-status record")
	}
	change := FileChange{Status: fields[0][:1], Path: fields[1]}
	fields = fields[2:]
	if change.Status == "R" || change.Status == "C" {
		if len(fields) == 0 || fields[0] == "" {
			return FileChange{}, nil, fmt.Errorf("missing destination for %q", change.Path)
		}
		change.OldPath, change.Path = change.Path, fields[0]
		fields = fields[1:]
	}
	return change, fields, nil
}

func (r *Repo) changes(ctx context.Context, args ...string) ([]FileChange, error) {
	out, err := r.run(ctx, nil, args...)
	if err != nil {
		return nil, err
	}
	var changes []FileChange
	for fields := nulFields(out); len(fields) > 0; {
		var change FileChange
		change, fields, err = nextChange(fields)
		if err != nil {
			return nil, err
		}
		changes = append(changes, change)
	}
	return changes, nil
}

func (r *Repo) DiffTreeNameStatus(ctx context.Context, sha string) ([]FileChange, error) {
	return r.changes(ctx, "diff-tree", "--no-commit-id", "-r", "--root", "--name-status", "-M", "-z", sha, "--")
}

func (r *Repo) DiffNameStatus(ctx context.Context, base, head string) ([]FileChange, error) {
	return r.changes(ctx, "diff", "--name-status", "-M", "-z", base, head, "--")
}

func (r *Repo) RevList(ctx context.Context, revRange string) ([]string, error) {
	s, err := r.line(ctx, "rev-list", "--reverse", revRange, "--")
	return strings.Fields(s), err
}

func (r *Repo) RevListFirstParent(ctx context.Context, revRange string, limit int) ([]string, error) {
	args := []string{"rev-list", "--first-parent", "--reverse"}
	if limit > 0 {
		args = append(args, "-n", strconv.Itoa(limit))
	}
	if strings.TrimSpace(revRange) == "" {
		revRange = "HEAD"
	}
	args = append(args, revRange, "--")
	s, err := r.line(ctx, args...)
	if exitCode(err, 128) && revRange == "HEAD" {
		// Unborn HEAD (empty repository with no commits yet).
		if _, ok, _ := r.ResolveRef(ctx, "HEAD"); !ok {
			return nil, nil
		}
	}
	return strings.Fields(s), err
}

func (r *Repo) WorktreeRoots(ctx context.Context) ([]string, error) {
	out, err := r.run(ctx, nil, "worktree", "list", "--porcelain")
	if err != nil {
		top, topErr := r.TopLevel(ctx)
		if topErr != nil {
			return nil, err
		}
		return []string{top}, nil
	}
	var roots []string
	seen := make(map[string]bool)
	for raw := range strings.SplitSeq(string(out), "\n") {
		line := strings.TrimSuffix(raw, "\r")
		if path, ok := strings.CutPrefix(line, "worktree "); ok {
			path = strings.TrimSpace(path)
			if path != "" && !seen[path] {
				seen[path] = true
				roots = append(roots, path)
			}
		}
	}
	if len(roots) == 0 {
		if top, err := r.TopLevel(ctx); err == nil && top != "" {
			roots = append(roots, top)
		}
	}
	return roots, nil
}

type DirtyFile struct {
	Path      string
	Untracked bool
}

func (r *Repo) DirtyFiles(ctx context.Context) ([]DirtyFile, error) {
	out, err := r.run(ctx, nil, "status", "--porcelain=v1", "-z", "-uall")
	if err != nil {
		return nil, err
	}
	var files []DirtyFile
	fields := nulFields(out)
	for i := 0; i < len(fields); i++ {
		entry := fields[i]
		if len(entry) < 4 {
			continue
		}
		x, y := entry[0], entry[1]
		path := entry[3:]
		if x == 'R' || x == 'C' || y == 'R' || y == 'C' {
			// In -z porcelain v1, rename/copy is followed by the original path NUL-entry.
			i++
		}
		if x == '!' && y == '!' {
			continue
		}
		if y == 'D' || (x == 'D' && y == ' ') {
			continue
		}
		files = append(files, DirtyFile{
			Path:      filepath.ToSlash(path),
			Untracked: x == '?' && y == '?',
		})
	}
	return files, nil
}

func (r *Repo) LogFollow(ctx context.Context, rev, relPath string) ([]LogEntry, error) {
	args := []string{"--literal-pathspecs", "log", "--follow", "--no-show-signature", "--name-status", "-M", "-z", "--format=%x00%P%x00" + metaFormat}
	if rev != "" {
		args = append(args, rev)
	}
	args = append(args, "--", filepath.ToSlash(relPath))
	out, err := r.run(ctx, nil, args...)
	if err != nil {
		return nil, err
	}
	var result []LogEntry
	for fields := nulFields(out); len(fields) > 0; {
		if len(fields) < 7 || fields[0] != "" {
			return nil, fmt.Errorf("invalid log header")
		}
		parent, _, _ := strings.Cut(fields[1], " ")
		meta, err := metadata(fields[2:7])
		if err != nil {
			return nil, err
		}
		entry := LogEntry{SHA: meta.SHA, ParentSHA: parent, AuthorName: meta.AuthorName, AuthorEmail: meta.AuthorEmail, AuthorTime: meta.AuthorTime, Subject: meta.Subject}
		fields = fields[7:]
		for len(fields) > 0 && fields[0] != "" {
			fields[0] = strings.TrimLeft(fields[0], "\r\n")
			var change FileChange
			change, fields, err = nextChange(fields)
			if err != nil {
				return nil, err
			}
			entry.Path, entry.PrevPath, entry.Status = change.Path, change.OldPath, change.Status
			result = append(result, entry)
		}
	}
	return result, nil
}

func (r *Repo) BlamePorcelain(ctx context.Context, rev, relPath string, ignoreWS bool) ([]BlameLine, error) {
	args := []string{"blame", "--line-porcelain"}
	if ignoreWS {
		args = append(args, "-w")
	}
	args = append(args, "-M")
	if rev != "" {
		args = append(args, rev)
	}
	args = append(args, "--", filepath.ToSlash(relPath))
	data, err := r.run(ctx, nil, args...)
	if err != nil {
		return nil, err
	}
	return parseBlame(string(data))
}

func parseBlame(data string) ([]BlameLine, error) {
	lines := make([]BlameLine, 0)
	var current BlameLine
	for raw := range strings.SplitSeq(strings.TrimSuffix(data, "\n"), "\n") {
		s := strings.TrimSuffix(raw, "\r")
		if current.CommitSHA == "" {
			if s == "" {
				continue
			}
			fields := strings.Fields(s)
			if len(fields) < 3 || !validOID(fields[0]) {
				return nil, fmt.Errorf("invalid blame header %q", s)
			}
			orig, err := strconv.Atoi(fields[1])
			if err != nil {
				return nil, err
			}
			final, err := strconv.Atoi(fields[2])
			if err != nil {
				return nil, err
			}
			current = BlameLine{CommitSHA: fields[0], OrigLine: orig, FinalLine: final}
			continue
		}
		if content, ok := strings.CutPrefix(s, "\t"); ok {
			current.Content = content
			lines = append(lines, current)
			current = BlameLine{}
			continue
		}
		key, value, _ := strings.Cut(s, " ")
		switch key {
		case "author":
			current.Author = value
		case "author-mail":
			current.AuthorEmail = strings.TrimSuffix(strings.TrimPrefix(value, "<"), ">")
		case "author-time":
			at, err := unixTime(value)
			if err != nil {
				return nil, err
			}
			current.AuthorTime = at
		case "filename":
			if strings.HasPrefix(value, "\"") {
				decoded, err := strconv.Unquote(value)
				if err != nil {
					return nil, err
				}
				value = decoded
			}
			current.OrigPath = value
		}
	}
	if current.CommitSHA != "" {
		return nil, fmt.Errorf("incomplete blame record")
	}
	return lines, nil
}
