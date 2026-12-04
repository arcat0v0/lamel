package worktree

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/arcat0v0/lamel/internal/attribution"
	"github.com/arcat0v0/lamel/internal/gitcli"
)

type commitSettlement struct {
	tracker  *Tracker
	diskRoot *os.Root
	commit   string
	parent   string
	doc      *attribution.NoteDoc
}
type settlement struct {
	slot      fileSlot
	state     *FileState
	disk      []byte
	remaining [][]string
}

func (t *Tracker) SettleCommit(ctx context.Context, commitSHA string) (*attribution.NoteDoc, error) {
	changes, err := t.repo.DiffTreeNameStatus(ctx, commitSHA)
	if err != nil {
		return nil, err
	}
	parents, err := t.repo.CommitParents(ctx, commitSHA)
	if err != nil {
		return nil, err
	}
	parent := ""
	if len(parents) > 0 {
		parent = parents[0]
	}
	if len(parents) > 1 {
		changes, err = t.repo.DiffNameStatus(ctx, parent, commitSHA)
		if err != nil {
			return nil, err
		}
	}
	root, err := t.stateRoot(ctx)
	if err != nil {
		return nil, err
	}
	top, err := t.repo.TopLevel(ctx)
	if err != nil {
		return nil, err
	}
	diskRoot, err := os.OpenRoot(top)
	if err != nil {
		return nil, err
	}
	defer diskRoot.Close()
	paths, err := trackedPaths(root, changes)
	if err != nil {
		return nil, err
	}
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		unlock, err := t.lock(ctx, newSlot(root, path))
		if err != nil {
			return nil, err
		}
		defer unlock()
	}
	doc := attribution.NewNoteDoc()
	batch := commitSettlement{t, diskRoot, commitSHA, parent, doc}
	var plans []settlement
	for _, change := range changes {
		path := attribution.NormalizePath(change.Path)
		if !paths[path] {
			continue
		}
		slot := newSlot(root, path)
		if change.Status == "D" {
			plans = append(plans, settlement{slot: slot})
			continue
		}
		state, snapshot, err := slot.load()
		if err != nil {
			return nil, err
		}
		parentPath := change.Path
		if change.Status == "R" && change.OldPath != "" {
			parentPath = change.OldPath
			oldSlot := newSlot(root, attribution.NormalizePath(change.OldPath))
			if oldSlot != slot {
				if state == nil {
					state, snapshot, err = oldSlot.load()
					if err != nil {
						return nil, err
					}
				}
				plans = append(plans, settlement{slot: oldSlot})
			}
		}
		if state == nil {
			continue
		}
		plan, err := batch.settleFile(ctx, parentPath, change, slot, state, snapshot)
		if err != nil {
			return nil, err
		}
		plans = append(plans, plan)
	}
	for _, plan := range plans {
		if plan.state == nil {
			err = plan.slot.clear()
		} else {
			err = plan.slot.save(plan.state, plan.disk, plan.remaining)
		}
		if err != nil {
			return nil, err
		}
	}
	doc.Prune()
	if doc.IsEmpty() {
		return nil, nil
	}
	return doc, nil
}

func trackedPaths(root string, changes []gitcli.FileChange) (map[string]bool, error) {
	paths := make(map[string]bool)
	for _, change := range changes {
		path := attribution.NormalizePath(change.Path)
		old := attribution.NormalizePath(change.OldPath)
		exists := false
		for _, p := range []string{path, old} {
			if p == "" {
				continue
			}
			_, e := os.Stat(newSlot(root, p).dir)
			if e == nil {
				exists = true
			} else if !errors.Is(e, os.ErrNotExist) {
				return nil, e
			}
		}
		if exists {
			paths[path] = true
			if change.Status == "R" && old != "" {
				paths[old] = true
			}
		}
	}
	return paths, nil
}

func (batch *commitSettlement) settleFile(ctx context.Context, parentPath string, change gitcli.FileChange, slot fileSlot, state *FileState, snapshot []byte) (settlement, error) {
	var before []byte
	var err error
	if batch.parent != "" && change.Status != "A" {
		before, _, err = batch.tracker.repo.ShowFileAtRev(ctx, batch.parent, parentPath)
		if err != nil {
			return settlement{}, err
		}
	}
	committed, found, err := batch.tracker.repo.ShowFileAtRev(ctx, batch.commit, change.Path)
	if err != nil {
		return settlement{}, err
	}
	if !found {
		return settlement{}, fmt.Errorf("missing committed file %q", change.Path)
	}
	disk, err := batch.diskRoot.ReadFile(filepath.FromSlash(change.Path))
	if errors.Is(err, os.ErrNotExist) {
		disk = committed
	} else if err != nil {
		return settlement{}, err
	}
	diskLines := attribution.SplitLines(disk)
	base := attribution.SplitLines(snapshot)
	stacks := state.File.Expand(len(base))
	if !slices.Equal(base, diskLines) {
		stacks = attribution.ProjectUntracked(base, diskLines, stacks)
	}
	owned, remaining := attribution.SettlePartialCommit(attribution.SplitLines(before), attribution.SplitLines(committed), diskLines, stacks)
	remap := map[string]string{}
	for _, stack := range owned {
		for i, id := range stack {
			if _, ok := remap[id]; !ok {
				remap[id] = batch.doc.PutActor(state.Actors[id])
			}
			stack[i] = remap[id]
		}
	}
	if file := attribution.BuildFileAttribution(owned); !file.IsEmpty() {
		batch.doc.Files[slot.path] = file
	}
	plan := settlement{slot: slot}
	if !attribution.BuildFileAttribution(remaining).IsEmpty() {
		plan.state = state
		plan.disk = disk
		plan.remaining = remaining
	}
	return plan, nil
}
