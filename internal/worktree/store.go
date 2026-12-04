package worktree

import (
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

var ErrLockTimeout = errors.New("worktree file lock timed out")

type FileState struct {
	Version   int                          `json:"v"`
	Path      string                       `json:"path"`
	LineCount int                          `json:"line_count"`
	Actors    map[string]attribution.Actor `json:"actors"`
	File      attribution.FileAttribution  `json:"file"`
}

func (s *FileState) document() *attribution.NoteDoc {
	return &attribution.NoteDoc{Version: s.Version, Actors: s.Actors, Files: map[string]attribution.FileAttribution{s.Path: s.File}}
}

type fileSlot struct{ dir, path string }

func newSlot(root, path string) fileSlot {
	return fileSlot{filepath.Join(root, "files", fmt.Sprintf("%x", sha256.Sum256([]byte(path)))), path}
}

func (t *Tracker) lock(ctx context.Context, s fileSlot) (func(), error) {
	lock := filepath.Join(s.dir, "lock")
	deadline := time.Now().Add(t.lockTimeout)
	delay := time.Millisecond
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(s.dir, 0700); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			info, statErr := f.Stat()
			closeErr := f.Close()
			if err := errors.Join(statErr, closeErr); err != nil {
				return nil, err
			}
			return maintainLock(lock, info, t.staleAge), nil
		}
		if errors.Is(err, os.ErrExist) {
			info, e := os.Stat(lock)
			if e == nil && time.Since(info.ModTime()) > t.staleAge {
				if e = os.Remove(lock); e == nil {
					continue
				}
			}
			if e != nil && !errors.Is(e, os.ErrNotExist) {
				return nil, e
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, ErrLockTimeout
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(min(delay, remaining)):
		}
		delay = min(2*delay, 25*time.Millisecond)
	}
}

func maintainLock(path string, info os.FileInfo, staleAge time.Duration) func() {
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(staleAge / 3)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case now := <-ticker.C:
				current, err := os.Stat(path)
				if err != nil || !os.SameFile(info, current) {
					return
				}
				if os.Chtimes(path, now, now) != nil {
					return
				}
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
		current, err := os.Stat(path)
		if err == nil && os.SameFile(info, current) {
			os.Remove(path)
			os.Remove(filepath.Dir(path))
		}
	}
}

func (s fileSlot) finishPending() error {
	pending := filepath.Join(s.dir, "pending")
	if _, err := os.Stat(pending); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	for _, name := range []string{"snapshot", "state.json"} {
		src := filepath.Join(pending, name)
		if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if err := os.Rename(src, filepath.Join(s.dir, name)); err != nil {
			return err
		}
	}
	return os.Remove(pending)
}

func (s fileSlot) load() (*FileState, []byte, error) {
	if err := s.finishPending(); err != nil {
		return nil, nil, err
	}
	raw, err := os.ReadFile(filepath.Join(s.dir, "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var state FileState
	if err = json.Unmarshal(raw, &state); err != nil {
		return nil, nil, err
	}
	snapshot, err := os.ReadFile(filepath.Join(s.dir, "snapshot"))
	if err != nil {
		return nil, nil, err
	}
	if state.Path != s.path || state.LineCount != len(attribution.SplitLines(snapshot)) {
		return nil, nil, fmt.Errorf("checkpoint does not match snapshot for %q", s.path)
	}
	if err := state.document().Validate(); err != nil {
		return nil, nil, err
	}
	return &state, snapshot, nil
}

func (s fileSlot) save(state *FileState, disk []byte, stacks [][]string) error {
	state.Path = s.path
	state.LineCount = len(stacks)
	state.File = attribution.BuildFileAttribution(stacks)
	state.document().Prune()
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	stage, err := os.MkdirTemp(s.dir, "stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err = os.WriteFile(filepath.Join(stage, "snapshot"), disk, 0600); err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(stage, "state.json"), raw, 0600); err != nil {
		return err
	}
	if err = os.Rename(stage, filepath.Join(s.dir, "pending")); err != nil {
		return err
	}
	return s.finishPending()
}

func (s fileSlot) clear() error {
	if err := s.finishPending(); err != nil {
		return err
	}
	for _, name := range []string{"state.json", "snapshot"} {
		if err := os.Remove(filepath.Join(s.dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
