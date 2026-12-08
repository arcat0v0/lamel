package worktree

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/arcat0v0/lamel/internal/attribution"
)

const snapshotMaxAge = 2 * time.Hour

type workspaceSnapshot struct {
	Tree      string    `json:"tree"`
	CreatedAt time.Time `json:"created_at"`
}

func snapshotPath(root, key string) string {
	return filepath.Join(root, "snapshots", fmt.Sprintf("%x.json", sha256.Sum256([]byte(key))))
}

func (t *Tracker) RecordWorkspacePre(ctx context.Context, callKey string) error {
	if callKey == "" {
		callKey = "default"
	}
	root, err := t.stateRoot(ctx)
	if err != nil {
		return err
	}
	tree, err := t.repo.CaptureWorktreeTree(ctx)
	if err != nil {
		return err
	}
	dir := filepath.Join(root, "snapshots")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	pruneStaleSnapshots(dir, snapshotMaxAge)
	raw, err := json.Marshal(workspaceSnapshot{Tree: tree, CreatedAt: time.Now().UTC()})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".snap-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, snapshotPath(root, callKey))
}

func (t *Tracker) RecordWorkspacePost(ctx context.Context, callKey string, actor attribution.Actor) (int, error) {
	if err := actor.Validate(); err != nil {
		return 0, err
	}
	if callKey == "" {
		callKey = "default"
	}
	root, err := t.stateRoot(ctx)
	if err != nil {
		return 0, err
	}
	path := snapshotPath(root, callKey)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	_ = os.Remove(path)
	var snap workspaceSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil || snap.Tree == "" {
		return 0, err
	}
	postTree, err := t.repo.CaptureWorktreeTree(ctx)
	if err != nil {
		return 0, err
	}
	changed, err := t.repo.DiffTreePaths(ctx, snap.Tree, postTree)
	if err != nil || len(changed) == 0 {
		return 0, err
	}
	top, err := t.repo.TopLevel(ctx)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, rel := range changed {
		abs := filepath.Join(top, filepath.FromSlash(rel))
		disk, readErr := os.ReadFile(abs)
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			continue
		}
		if isBinaryContent(disk) {
			continue
		}
		preBytes, _, err := t.repo.ShowFileAtRev(ctx, snap.Tree, rel)
		if err != nil {
			continue
		}
		if isBinaryContent(preBytes) {
			continue
		}
		if err := t.RecordPostWithPreBytes(ctx, abs, preBytes, actor); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

func isBinaryContent(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	sample := data
	if len(sample) > 8000 {
		sample = sample[:8000]
	}
	return bytes.IndexByte(sample, 0) >= 0
}

func pruneStaleSnapshots(dir string, maxAge time.Duration) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}
