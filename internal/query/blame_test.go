package query

import (
	"context"
	"strings"
	"testing"

	"github.com/arcat0v0/lamel/internal/attribution"
	"github.com/arcat0v0/lamel/internal/crypto"
	"github.com/arcat0v0/lamel/internal/gitcli"
)

type countingRunner struct {
	gitcli.Runner
	logs      int
	noteReads map[string]int
}

func (r *countingRunner) Run(ctx context.Context, dir string, in []byte, args ...string) ([]byte, []byte, error) {
	if len(args) > 1 && args[0] == "--literal-pathspecs" && args[1] == "log" {
		r.logs++
	}
	if len(args) == 4 && args[0] == "notes" && args[2] == "list" {
		r.noteReads[args[3]]++
	}
	return r.Runner.Run(ctx, dir, in, args...)
}

func TestBlameWalksOnceAndCachesNotesPerCall(t *testing.T) {
	f := newFixture(t)
	const lines = 80
	content := strings.Repeat("keep\n", lines)
	root := f.commit("f", content, "base")
	f.note(root, "f", attribution.FileAttribution{All: "c"}, crypto.PlaintextCodec{})
	head := f.commit("f", "  keep\nchanged\n"+strings.Repeat("keep\n", lines-2), "mixed")
	f.note(head, "f", attribution.FileAttribution{All: "g"}, crypto.PlaintextCodec{})
	runner := &countingRunner{Runner: f.repo.Runner(), noteReads: map[string]int{}}
	svc := NewService(gitcli.NewRepo(f.repo.Dir(), runner), nil, "").WithIdentityLookup(crypto.IdentityLookupOptions{})
	for call := 1; call <= 2; call++ {
		result, err := svc.Blame(t.Context(), "f", head, true)
		check(t, err)
		if len(result.Lines) != lines || result.Lines[0].Actor.Agent != "claude" || result.Lines[0].Layers != 1 || result.Lines[1].Actor.Agent != "codex" {
			t.Fatal(result)
		}
		if runner.logs != call || len(runner.noteReads) != 2 || runner.noteReads[root] != call || runner.noteReads[head] != call {
			t.Fatalf("after %d queries: logs %d, notes %v", call, runner.logs, runner.noteReads)
		}
	}
}
