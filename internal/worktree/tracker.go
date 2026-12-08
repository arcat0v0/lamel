package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/arcat0v0/lamel/internal/attribution"
	"github.com/arcat0v0/lamel/internal/gitcli"
)

type Tracker struct {
	repo        *gitcli.Repo
	lockTimeout time.Duration
	staleAge    time.Duration
}

func NewTracker(repo *gitcli.Repo) *Tracker {
	return &Tracker{repo: repo, lockTimeout: time.Second, staleAge: 30 * time.Second}
}
func (t Tracker) WithLockTimeout(timeout time.Duration) *Tracker { t.lockTimeout = timeout; return &t }

func resolveExisting(path string) (string, error) {
	return resolveComponents(path, 0)
}

func resolveComponents(path string, links int) (string, error) {
	if links > 64 {
		return "", fmt.Errorf("too many links in %q", path)
	}
	parent := filepath.Dir(path)
	if runtime.GOOS == "windows" && parent != path {
		resolved, err := resolveComponents(parent, links)
		if err != nil {
			return "", err
		}
		path = filepath.Join(resolved, filepath.Base(path))
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&(os.ModeIrregular|os.ModeSymlink) != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return "", err
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(resolved, target)
			}
			return resolveComponents(target, links+1)
		}
	}
	resolved, err := filepath.EvalSymlinks(path)
	if !errors.Is(err, os.ErrNotExist) {
		return resolved, err
	}
	if _, statErr := os.Lstat(path); statErr == nil {
		return "", err
	}
	if parent == path {
		return "", err
	}
	parent, err = resolveComponents(parent, links)
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(path)), nil
}

func (t *Tracker) ResolveRepoPath(ctx context.Context, inputPath string) (relPath, absPath string, inside bool, err error) {
	top, err := t.repo.TopLevel(ctx)
	if err != nil {
		return "", "", false, err
	}
	top, err = resolveExisting(top)
	if err != nil {
		return "", "", false, err
	}
	if !filepath.IsAbs(inputPath) {
		inputPath = filepath.Join(t.repo.Dir(), inputPath)
	}
	absPath, err = filepath.Abs(inputPath)
	if err != nil {
		return "", "", false, err
	}
	absPath, err = resolveExisting(absPath)
	if err != nil {
		return "", "", false, err
	}
	if !strings.EqualFold(filepath.VolumeName(absPath), filepath.VolumeName(top)) {
		return "", absPath, false, nil
	}
	rel, err := filepath.Rel(top, absPath)
	if err != nil {
		return "", "", false, err
	}
	if rel == "." || !filepath.IsLocal(rel) {
		return "", absPath, false, nil
	}
	path := attribution.NormalizePath(filepath.ToSlash(rel))
	for _, part := range strings.Split(path, "/") {
		if strings.EqualFold(part, ".git") {
			return "", absPath, false, nil
		}
	}
	return path, absPath, true, nil
}

func (t *Tracker) stateRoot(ctx context.Context) (string, error) {
	dir, err := t.repo.GitDir(ctx)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "lamel"), nil
}

func (t *Tracker) ClearAll(ctx context.Context) error {
	root, err := t.stateRoot(ctx)
	if err != nil {
		return err
	}
	return os.RemoveAll(root)
}

func (t *Tracker) RecordPre(ctx context.Context, path string) error {
	return t.record(ctx, path, nil, nil)
}

func (t *Tracker) RecordPost(ctx context.Context, path string, actor attribution.Actor, edits []attribution.TextEdit) error {
	if err := actor.Validate(); err != nil {
		return err
	}
	return t.record(ctx, path, &actor, edits)
}

func (t *Tracker) RecordPostWithPreBytes(ctx context.Context, input string, preBytes []byte, actor attribution.Actor) error {
	if err := actor.Validate(); err != nil {
		return err
	}
	path, abs, inside, err := t.ResolveRepoPath(ctx, input)
	if err != nil || !inside {
		return err
	}
	root, err := t.stateRoot(ctx)
	if err != nil {
		return err
	}
	slot := newSlot(root, path)
	unlock, err := t.lock(ctx, slot)
	if err != nil {
		return err
	}
	defer unlock()
	disk, err := os.ReadFile(abs)
	if errors.Is(err, os.ErrNotExist) {
		return slot.clear()
	} else if err != nil {
		return err
	}
	state, baseline, err := slot.load()
	if err != nil {
		return err
	}
	if state == nil {
		baseline, _, err = t.repo.ShowFileAtRev(ctx, "HEAD", path)
		if err != nil {
			return err
		}
		state = &FileState{Version: attribution.SchemaVersion, Path: path, Actors: make(map[string]attribution.Actor)}
	}
	oldLines := attribution.SplitLines(baseline)
	preLines := attribution.SplitLines(preBytes)
	preStacks := state.File.Expand(len(oldLines))
	if !bytes.Equal(baseline, preBytes) {
		preStacks = attribution.ProjectUntracked(oldLines, preLines, preStacks)
	}
	lines := attribution.SplitLines(disk)
	id := ""
	if actor.Kind != attribution.KindUnknown {
		doc := state.document()
		id = doc.PutActor(actor)
		state.Actors = doc.Actors
	}
	stacks := attribution.ProjectAttributed(preLines, lines, preStacks, id)
	return slot.save(state, disk, stacks)
}

func (t *Tracker) record(ctx context.Context, input string, actor *attribution.Actor, edits []attribution.TextEdit) error {
	path, abs, inside, err := t.ResolveRepoPath(ctx, input)
	if err != nil || !inside {
		return err
	}
	root, err := t.stateRoot(ctx)
	if err != nil {
		return err
	}
	slot := newSlot(root, path)
	unlock, err := t.lock(ctx, slot)
	if err != nil {
		return err
	}
	defer unlock()
	disk, err := os.ReadFile(abs)
	if errors.Is(err, os.ErrNotExist) {
		if actor != nil {
			return slot.clear()
		}
		disk = nil
	} else if err != nil {
		return err
	}
	state, baseline, err := slot.load()
	if err != nil {
		return err
	}
	if state == nil {
		baseline, _, err = t.repo.ShowFileAtRev(ctx, "HEAD", path)
		if err != nil {
			return err
		}
		state = &FileState{Version: attribution.SchemaVersion, Path: path, Actors: make(map[string]attribution.Actor)}
	}
	oldLines := attribution.SplitLines(baseline)
	lines := attribution.SplitLines(disk)
	oldStacks := state.File.Expand(len(oldLines))
	var stacks [][]string
	if actor == nil {
		stacks = attribution.ProjectUntracked(oldLines, lines, oldStacks)
	} else {
		id := ""
		if actor.Kind != attribution.KindUnknown {
			doc := state.document()
			id = doc.PutActor(*actor)
			state.Actors = doc.Actors
		}
		if len(edits) > 0 {
			stacks = attribution.ProjectStructuredEdits(string(baseline), string(disk), oldStacks, edits, id)
		} else {
			stacks = attribution.ProjectAttributed(oldLines, lines, oldStacks, id)
		}
	}
	return slot.save(state, disk, stacks)
}

func (t *Tracker) SeedInferredFile(ctx context.Context, relPath string, disk []byte, inferred *attribution.NoteDoc, fillUnknown bool) (bool, error) {
	path := attribution.NormalizePath(relPath)
	if path == "" || inferred == nil {
		return false, nil
	}
	infFile, ok := inferred.Files[path]
	if !ok || infFile.IsEmpty() {
		return false, nil
	}
	root, err := t.stateRoot(ctx)
	if err != nil {
		return false, err
	}
	slot := newSlot(root, path)
	unlock, err := t.lock(ctx, slot)
	if err != nil {
		return false, err
	}
	defer unlock()

	state, baseline, err := slot.load()
	if err != nil {
		return false, err
	}
	if state != nil && !fillUnknown {
		return false, nil
	}

	lines := attribution.SplitLines(disk)
	infStacks := infFile.Expand(len(lines))
	var stacks [][]string
	if state == nil {
		state = &FileState{Version: attribution.SchemaVersion, Path: path, Actors: make(map[string]attribution.Actor)}
		stacks = make([][]string, len(lines))
	} else {
		oldLines := attribution.SplitLines(baseline)
		stacks = attribution.ProjectUntracked(oldLines, lines, state.File.Expand(len(oldLines)))
	}

	doc := state.document()
	changed := false
	for i := range lines {
		if len(stacks[i]) > 0 || i >= len(infStacks) || len(infStacks[i]) == 0 {
			continue
		}
		var mapped []string
		for _, oldID := range infStacks[i] {
			actor, exists := inferred.Actors[oldID]
			if !exists {
				continue
			}
			mapped = append(mapped, doc.PutActor(actor))
		}
		if len(mapped) > 0 {
			stacks[i] = mapped
			changed = true
		}
	}
	if !changed {
		return false, nil
	}
	state.Actors = doc.Actors
	return true, slot.save(state, disk, stacks)
}
