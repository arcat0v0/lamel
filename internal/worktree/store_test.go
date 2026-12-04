package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/arcat0v0/lamel/internal/attribution"
)

func TestActiveLockStaysFresh(t *testing.T) {
	tr := NewTracker(nil).WithLockTimeout(10 * time.Millisecond)
	tr.staleAge = 120 * time.Millisecond
	slot := newSlot(t.TempDir(), "file")
	unlock, err := tr.lock(t.Context(), slot)
	must(t, err)
	defer unlock()
	time.Sleep(2 * tr.staleAge)
	if release, err := tr.lock(t.Context(), slot); !errors.Is(err, ErrLockTimeout) {
		if release != nil {
			release()
		}
		t.Fatalf("expected active lock, got %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = tr.lock(ctx, slot)
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestRetryAfterIncompleteCheckpoint(t *testing.T) {
	f := setup(t)
	f.put("x", "content\n")
	f.post("x", ai)
	dir := f.stateDir("x")
	pending := filepath.Join(dir, "pending")
	must(t, os.Mkdir(pending, 0700))
	must(t, os.Rename(filepath.Join(dir, "state.json"), filepath.Join(pending, "state.json")))
	must(t, f.RecordPre(f.ctx, "x"))
	absent(t, pending)
	if f.state("x").File.All == "" {
		t.Fatal("lost recovered owner")
	}
}

func TestSettlementRetryAndActorRemapping(t *testing.T) {
	f := setup(t)
	f.put("a", "one\n")
	f.post("a", ai)
	f.put("b", "two\n")
	f.post("b", human)
	f.git("add", "a", "b")
	f.git("commit", "-qm", "both")
	lock := filepath.Join(f.stateDir("b"), "lock")
	must(t, os.WriteFile(lock, nil, 0600))
	_, err := f.WithLockTimeout(10*time.Millisecond).SettleCommit(f.ctx, "HEAD")
	if !errors.Is(err, ErrLockTimeout) {
		t.Fatal(err)
	}
	must(t, os.Remove(lock))
	must(t, os.Remove(filepath.Join(f.dir, "b")))
	d, err := f.SettleCommit(f.ctx, "HEAD")
	must(t, err)
	checkLine(t, d, "a", 1, attribution.KindAI)
	checkLine(t, d, "b", 1, attribution.KindHuman)
}
