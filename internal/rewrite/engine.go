package rewrite

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"maps"
	"strings"

	"github.com/arcat0v0/lamel/internal/attribution"
	"github.com/arcat0v0/lamel/internal/config"
	"github.com/arcat0v0/lamel/internal/gitcli"
)

type RewritePair struct{ OldSHA, NewSHA string }
type CIMergeOptions struct {
	BaseSHA, HeadSHA, MergedSHA, Remote string
	Push                                bool
}

type CIMergeResult struct {
	MergedSHA        string `json:"merged_sha"`
	CommitsProcessed int    `json:"commits_processed"`
	FilesAttributed  int    `json:"files_attributed"`
	Pushed           bool   `json:"pushed"`
}

type Engine struct {
	repo  *gitcli.Repo
	cfg   *config.Store
	notes *NoteStore
}

func NewEngine(repo *gitcli.Repo, cfgStore *config.Store, notes *NoteStore) *Engine {
	return &Engine{repo, cfgStore, notes}
}

func ParseRewritePairs(r io.Reader) ([]RewritePair, error) {
	var pairs []RewritePair
	s := bufio.NewScanner(r)
	for n := 1; s.Scan(); n++ {
		fields := strings.Fields(s.Text())
		if len(fields) == 0 {
			continue
		}
		if len(fields) < 2 {
			return nil, fmt.Errorf("post-rewrite line %d needs old and new commits", n)
		}
		pairs = append(pairs, RewritePair{fields[0], fields[1]})
	}
	return pairs, s.Err()
}

type paths map[string]bool

func (p paths) addChanges(changes []gitcli.FileChange) {
	for _, c := range changes {
		p[c.Path] = true
		if c.OldPath != "" {
			p[c.OldPath] = true
		}
	}
}

func (p paths) addDoc(d *attribution.NoteDoc) {
	if d != nil {
		for path := range d.Files {
			p[path] = true
		}
	}
}

func (e *Engine) fileLines(ctx context.Context, rev, path string) ([]string, bool, error) {
	data, ok, err := e.repo.ShowFileAtRev(ctx, rev, path)
	if err == nil {
		return attribution.SplitLines(data), ok, nil
	}
	kind, _, typeErr := e.repo.Runner().Run(ctx, e.repo.Dir(), nil, "cat-file", "-t", rev+":"+path)
	if typeErr == nil && (strings.TrimSpace(string(kind)) == "tree" || strings.TrimSpace(string(kind)) == "commit") {
		return nil, false, nil
	}
	return nil, false, err
}

func (e *Engine) files(ctx context.Context, rev string, selected paths) (map[string][]string, error) {
	files := map[string][]string{}
	if rev == "" {
		return files, nil
	}
	for path := range selected {
		lines, ok, err := e.fileLines(ctx, rev, path)
		if err != nil {
			return nil, err
		}
		if ok {
			files[path] = lines
		}
	}
	return files, nil
}

func (e *Engine) reconcile(ctx context.Context, old, newSHA string) (*attribution.NoteDoc, error) {
	previous, _, err := e.notes.LoadNote(ctx, old)
	if err != nil {
		return nil, err
	}
	overlay, _, err := e.notes.LoadNote(ctx, newSHA)
	if err != nil {
		return nil, err
	}
	if previous.IsEmpty() && overlay.IsEmpty() {
		return nil, nil
	}
	selected := paths{}
	selected.addDoc(previous)
	selected.addDoc(overlay)
	for _, sha := range []string{old, newSHA} {
		changes, err := e.repo.DiffTreeNameStatus(ctx, sha)
		if err != nil {
			return nil, err
		}
		selected.addChanges(changes)
	}
	before, err := e.files(ctx, old, selected)
	if err != nil {
		return nil, err
	}
	after, err := e.files(ctx, newSHA, selected)
	if err != nil {
		return nil, err
	}
	d, err := attribution.ReconcileRewrite(before, after, previous, overlay)
	if err != nil {
		return nil, err
	}
	return d, e.notes.SaveNote(ctx, newSHA, d)
}

func (e *Engine) firstParent(ctx context.Context, sha string) (string, error) {
	parents, err := e.repo.CommitParents(ctx, sha)
	if err != nil || len(parents) == 0 {
		return "", err
	}
	return parents[0], nil
}

func (e *Engine) squashCommit(ctx context.Context, sha string, selected paths) (attribution.SquashCommit, error) {
	var commit attribution.SquashCommit
	parent, err := e.firstParent(ctx, sha)
	if err != nil {
		return commit, err
	}
	changes, err := e.repo.DiffTreeNameStatus(ctx, sha)
	if err != nil {
		return commit, err
	}
	selected.addChanges(changes)
	commit.Note, _, err = e.notes.LoadNote(ctx, sha)
	if err != nil {
		return commit, err
	}
	for _, c := range changes {
		change := attribution.SquashFileChange{Path: c.Path, PrevPath: c.OldPath, Deleted: c.Status == "D"}
		if parent != "" && c.Status != "A" {
			path := c.Path
			if c.OldPath != "" {
				path = c.OldPath
			}
			change.BeforeLines, _, err = e.fileLines(ctx, parent, path)
			if err != nil {
				return commit, err
			}
		}
		if !change.Deleted {
			change.AfterLines, _, err = e.fileLines(ctx, sha, c.Path)
			if err != nil {
				return commit, err
			}
		}
		commit.Files = append(commit.Files, change)
	}
	return commit, nil
}

func (e *Engine) compose(ctx context.Context, shas []string, base, final string, changes []gitcli.FileChange) (int, error) {
	selected := paths{}
	selected.addChanges(changes)
	commits := make([]attribution.SquashCommit, 0, len(shas))
	for _, sha := range shas {
		commit, err := e.squashCommit(ctx, sha, selected)
		if err != nil {
			return 0, err
		}
		commits = append(commits, commit)
	}
	before, err := e.files(ctx, base, selected)
	if err != nil {
		return 0, err
	}
	after, err := e.files(ctx, final, selected)
	if err != nil {
		return 0, err
	}
	d, err := attribution.ComposeSquash(commits, before, after)
	if err != nil {
		return 0, err
	}
	if err = e.notes.SaveNote(ctx, final, d); err != nil {
		return 0, err
	}
	if d == nil {
		return 0, nil
	}
	return len(d.Files), nil
}

func (e *Engine) HandlePostRewrite(ctx context.Context, kind string, pairs []RewritePair) error {
	var order []string
	groups := map[string][]string{}
	for _, pair := range pairs {
		if _, ok := groups[pair.NewSHA]; !ok {
			order = append(order, pair.NewSHA)
		}
		groups[pair.NewSHA] = append(groups[pair.NewSHA], pair.OldSHA)
	}
	for _, sha := range order {
		olds := groups[sha]
		if len(olds) == 1 {
			if _, err := e.reconcile(ctx, olds[0], sha); err != nil {
				return err
			}
			continue
		}
		base, err := e.firstParent(ctx, olds[0])
		if err != nil {
			return err
		}
		changes, err := e.repo.DiffTreeNameStatus(ctx, sha)
		if err != nil {
			return err
		}
		if _, err = e.compose(ctx, olds, base, sha, changes); err != nil {
			return err
		}
	}
	return nil
}

func remoteName(name string) string {
	if name == "" {
		return "origin"
	}
	return name
}

func (e *Engine) isRebaseReplay(ctx context.Context, commits, replayed []string) (bool, error) {
	for i, sha := range replayed {
		parents, err := e.repo.CommitParents(ctx, sha)
		if err != nil {
			return false, err
		}
		if len(parents) != 1 || (i > 0 && parents[0] != replayed[i-1]) {
			return false, nil
		}
		original, err := e.repo.CommitMeta(ctx, commits[i])
		if err != nil {
			return false, err
		}
		replay, err := e.repo.CommitMeta(ctx, sha)
		if err != nil {
			return false, err
		}
		if original.AuthorEmail != replay.AuthorEmail || original.Subject != replay.Subject {
			return false, nil
		}
		oldChanges, err := e.repo.DiffTreeNameStatus(ctx, commits[i])
		if err != nil {
			return false, err
		}
		newChanges, err := e.repo.DiffTreeNameStatus(ctx, sha)
		if err != nil {
			return false, err
		}
		oldPaths, newPaths := paths{}, paths{}
		oldPaths.addChanges(oldChanges)
		newPaths.addChanges(newChanges)
		if !maps.Equal(oldPaths, newPaths) {
			return false, nil
		}
	}
	return true, nil
}

func (e *Engine) attributeMerge(ctx context.Context, commits []string, base, merged string) (int, error) {
	if len(commits) > 1 {
		destination, err := e.repo.RevList(ctx, base+".."+merged)
		if err != nil {
			return 0, err
		}
		if len(destination) >= len(commits) {
			replayed := destination[len(destination)-len(commits):]
			match, err := e.isRebaseReplay(ctx, commits, replayed)
			if err != nil {
				return 0, err
			}
			if match {
				files := paths{}
				for i, sha := range replayed {
					note, err := e.reconcile(ctx, commits[i], sha)
					if err != nil {
						return 0, err
					}
					files.addDoc(note)
				}
				return len(files), nil
			}
		}
	}
	changes, err := e.repo.DiffNameStatus(ctx, base, merged)
	if err != nil {
		return 0, err
	}
	return e.compose(ctx, commits, base, merged, changes)
}

func (e *Engine) CIMerge(ctx context.Context, opts CIMergeOptions) (*CIMergeResult, error) {
	for _, ref := range []*string{&opts.BaseSHA, &opts.HeadSHA, &opts.MergedSHA} {
		if *ref == "" {
			return nil, fmt.Errorf("CI merge requires base, head and merged commits")
		}
		sha, ok, err := e.repo.ResolveRef(ctx, *ref+"^{commit}")
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("cannot resolve commit %q", *ref)
		}
		*ref = sha
	}
	commits, err := e.repo.RevList(ctx, opts.BaseSHA+".."+opts.HeadSHA)
	if err != nil {
		return nil, err
	}
	n, err := e.attributeMerge(ctx, commits, opts.BaseSHA, opts.MergedSHA)
	if err != nil {
		return nil, err
	}
	result := &CIMergeResult{MergedSHA: opts.MergedSHA, FilesAttributed: n, CommitsProcessed: len(commits)}
	if opts.Push {
		if err = e.repo.Push(ctx, remoteName(opts.Remote), config.NotesRef); err != nil {
			return nil, err
		}
		result.Pushed = true
	}
	return result, nil
}
