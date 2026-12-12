package infer

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/arcat0v0/lamel/internal/attribution"
	"github.com/arcat0v0/lamel/internal/config"
	"github.com/arcat0v0/lamel/internal/gitcli"
	"github.com/arcat0v0/lamel/internal/rewrite"
	"github.com/arcat0v0/lamel/internal/worktree"
)

func runGit(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return string(out)
}

func initTempRepo(t *testing.T) (string, *gitcli.Repo) {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, nil, "init", "-b", "main")
	runGit(t, dir, nil, "config", "user.name", "Test User")
	runGit(t, dir, nil, "config", "user.email", "test@example.com")
	return dir, gitcli.NewRepo(dir, nil)
}

func commitAt(t *testing.T, dir, msg string, at time.Time) string {
	t.Helper()
	ts := at.UTC().Format(time.RFC3339)
	env := []string{"GIT_AUTHOR_DATE=" + ts, "GIT_COMMITTER_DATE=" + ts}
	runGit(t, dir, env, "add", "-A")
	runGit(t, dir, env, "commit", "-m", msg)
	sha, err := gitcli.NewRepo(dir, nil).HeadSHA(context.Background())
	if err != nil {
		t.Fatalf("HeadSHA: %v", err)
	}
	return sha
}

func TestEngineInferCommitsAndWorktree(t *testing.T) {
	ctx := context.Background()
	repoDir, repo := initTempRepo(t)
	home := t.TempDir()

	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	// Commit 1: Claude writes app.go, Codex patches line 4, then human adds line 6 before committing.
	claudeContent := "package main\n\nfunc greet() string {\n\treturn \"hello\"\n}\n"
	codexPatch := "*** Begin Patch\n*** Update File: app.go\n@@\n func greet() string {\n-\treturn \"hello\"\n+\treturn \"hello world\"\n }\n*** End Patch"
	finalC1 := "package main\n\nfunc greet() string {\n\treturn \"hello world\"\n}\n// human comment\n"
	writeTestFile(t, filepath.Join(repoDir, "app.go"), finalC1)
	c1 := commitAt(t, repoDir, "initial greet", t0.Add(2*time.Minute))

	// Write Claude + Codex session logs for commit 1.
	writeTestFile(t, filepath.Join(home, ".claude", "projects", "p", "s1.jsonl"),
		`{"type":"assistant","cwd":`+quoteJSON(repoDir)+`,"sessionId":"c-1","timestamp":"2026-12-01T10:00:30Z","message":{"model":"claude-opus-4-6","content":[{"type":"tool_use","id":"t1","name":"Write","input":{"file_path":"app.go","content":`+quoteJSON(claudeContent)+`}}]}}`+"\n")
	writeTestFile(t, filepath.Join(home, ".codex", "sessions", "2026", "12", "01", "s1.jsonl"),
		`{"type":"session_meta","timestamp":"2026-12-01T10:01:00Z","payload":{"id":"x-1","cwd":`+quoteJSON(repoDir)+`}}`+"\n"+
			`{"type":"turn_context","timestamp":"2026-12-01T10:01:01Z","payload":{"cwd":`+quoteJSON(repoDir)+`,"model":"gpt-5.4"}}`+"\n"+
			`{"type":"response_item","timestamp":"2026-12-01T10:01:10Z","payload":{"type":"custom_tool_call","name":"apply_patch","call_id":"call1","input":`+quoteJSON(codexPatch)+`}}`+"\n")

	// Commit 2: Gemini adds a new function, but commit timestamp is far in the future (simulating rebase).
	geminiAddition := "func bye() string {\n\treturn \"goodbye\"\n}\n"
	finalC2 := finalC1 + "\n" + geminiAddition
	writeTestFile(t, filepath.Join(repoDir, "app.go"), finalC2)
	c2 := commitAt(t, repoDir, "add bye (rebased)", t0.Add(48*time.Hour))

	writeTestFile(t, filepath.Join(home, ".gemini", "tmp", "proj", ".project_root"), repoDir)
	writeTestFile(t, filepath.Join(home, ".gemini", "tmp", "proj", "chats", "s1.json"), `{
		"sessionId": "g-1",
		"messages": [{
			"model": "gemini-2.5-pro",
			"timestamp": "2026-12-01T10:10:00Z",
			"toolCalls": [{
				"name": "replace",
				"status": "success",
				"args": {"file_path": "app.go", "old_string": "// human comment", "new_string": "// human comment\n\nfunc bye() string {\n\treturn \"goodbye\"\n}"}
			}]
		}]
	}`)

	// Uncommitted working tree: OpenCode creates a new untracked file draft.go.
	draftContent := "package main\n\nfunc draft() int {\n\treturn 42\n}\n"
	writeTestFile(t, filepath.Join(repoDir, "draft.go"), draftContent)
	storage := filepath.Join(home, ".local", "share", "opencode", "storage")
	writeTestFile(t, filepath.Join(storage, "session", "p", "oc1.json"), `{"id":"oc1","directory":`+quoteJSON(repoDir)+`}`)
	writeTestFile(t, filepath.Join(storage, "message", "oc1", "m1.json"), `{"id":"m1","sessionID":"oc1","modelID":"claude-sonnet-4-6","time":{"created":1796119200000}}`)
	writeTestFile(t, filepath.Join(storage, "part", "m1", "p1.json"),
		`{"type":"tool","sessionID":"oc1","messageID":"m1","tool":"write","state":{"status":"completed","input":{"filePath":"draft.go","content":`+quoteJSON(draftContent)+`}}}`)

	cfgStore := config.NewStore(repo)
	noteStore := rewrite.NewNoteStore(repo, cfgStore, home)
	tracker := worktree.NewTracker(repo)
	engine := NewEngine(repo, noteStore, tracker)

	// 1. Dry-run first: should match 2 commits + 1 untracked worktree file, and write nothing.
	dryRes, err := engine.Run(ctx, Options{HomeDir: home, IncludeWorktree: true})
	if err != nil {
		t.Fatalf("dry-run Run: %v", err)
	}
	if !dryRes.DryRun || dryRes.CommitsMatched != 2 || dryRes.CommitsApplied != 0 || dryRes.WorktreeMatched != 1 || dryRes.WorktreeApplied != 0 {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}
	if _, ok, _ := noteStore.LoadNote(ctx, c1); ok {
		t.Fatalf("dry-run must not write note for c1")
	}

	// 2. Apply: should write notes for c1 and c2, and seed draft.go into worktree state.
	applyRes, err := engine.Run(ctx, Options{HomeDir: home, IncludeWorktree: true, Apply: true})
	if err != nil {
		t.Fatalf("apply Run: %v", err)
	}
	if applyRes.CommitsApplied != 2 || applyRes.WorktreeApplied != 1 {
		t.Fatalf("unexpected apply result: %+v", applyRes)
	}

	// Verify c1 note: line 1 claude, line 4 stacked [claude, codex], line 6 unknown.
	doc1, ok, err := noteStore.LoadNote(ctx, c1)
	if err != nil || !ok {
		t.Fatalf("LoadNote(c1): ok=%v err=%v", ok, err)
	}
	f1 := doc1.Files["app.go"]
	if id := f1.LineActor(1); id == "" || doc1.Actors[id].Agent != "claude-code" || !doc1.Actors[id].Inferred {
		t.Fatalf("line 1 expected inferred claude-code, got %+v", doc1.Actors[id])
	}
	st4 := f1.LineStack(4)
	if len(st4) != 2 || doc1.Actors[st4[0]].Agent != "claude-code" || doc1.Actors[st4[1]].Agent != "codex-cli" {
		t.Fatalf("line 4 expected stacked [claude-code, codex-cli], got %v", st4)
	}
	if id := f1.LineActor(6); id != "" {
		t.Fatalf("line 6 (human edit) expected unknown, got %+v", doc1.Actors[id])
	}

	// Verify c2 note (matched via content-block fallback despite 48h timestamp shift): lines 8-10 gemini-cli.
	doc2, ok, err := noteStore.LoadNote(ctx, c2)
	if err != nil || !ok {
		t.Fatalf("LoadNote(c2): ok=%v err=%v", ok, err)
	}
	if id := doc2.Files["app.go"].LineActor(8); id == "" || doc2.Actors[id].Agent != "gemini-cli" || !doc2.Actors[id].Inferred {
		t.Fatalf("c2 line 8 expected inferred gemini-cli, got %+v", doc2.Actors[id])
	}

	// Verify seeded worktree file settles cleanly on next commit!
	c3 := commitAt(t, repoDir, "commit draft", t0.Add(49*time.Hour))
	settled, err := tracker.SettleCommit(ctx, c3)
	if err != nil || settled == nil {
		t.Fatalf("SettleCommit(c3): settled=%v err=%v", settled, err)
	}
	if id := settled.Files["draft.go"].LineActor(3); id == "" || settled.Actors[id].Agent != "opencode" || !settled.Actors[id].Inferred {
		t.Fatalf("c3 draft.go line 3 expected inferred opencode, got %+v", settled.Actors[id])
	}
}

func TestEnginePreservesExistingNotesAndFillUnknown(t *testing.T) {
	ctx := context.Background()
	repoDir, repo := initTempRepo(t)
	home := t.TempDir()

	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	content := "line1\nline2\nline3\nline4\n"
	writeTestFile(t, filepath.Join(repoDir, "doc.txt"), content)
	c1 := commitAt(t, repoDir, "add doc", t0.Add(time.Minute))

	writeTestFile(t, filepath.Join(home, ".claude", "projects", "p", "s1.jsonl"),
		`{"type":"assistant","cwd":`+quoteJSON(repoDir)+`,"sessionId":"c-1","timestamp":"2026-12-01T10:00:30Z","message":{"model":"claude-opus-4-6","content":[{"type":"tool_use","id":"t1","name":"Write","input":{"file_path":"doc.txt","content":`+quoteJSON(content)+`}}]}}`+"\n")

	cfgStore := config.NewStore(repo)
	noteStore := rewrite.NewNoteStore(repo, cfgStore, home)

	// Pre-populate an exact (non-inferred) note covering only lines 1-2.
	existing := attribution.NewNoteDoc()
	realID := existing.PutActor(attribution.Actor{Kind: attribution.KindAI, Agent: "codex-cli", Model: "gpt-5.4", Inferred: false})
	existing.Files["doc.txt"] = attribution.FileAttribution{Spans: []attribution.Span{{Start: 1, End: 2, ActorID: realID}}}
	if err := noteStore.SaveNote(ctx, c1, existing); err != nil {
		t.Fatalf("SaveNote: %v", err)
	}

	engine := NewEngine(repo, noteStore, worktree.NewTracker(repo))

	// Without --fill-unknown: existing note is skipped.
	res1, err := engine.Run(ctx, Options{HomeDir: home, Apply: true})
	if err != nil {
		t.Fatalf("Run without fill-unknown: %v", err)
	}
	if res1.CommitsApplied != 0 || len(res1.Commits) != 1 || res1.Commits[0].Status != "skipped_existing" {
		t.Fatalf("expected skipped_existing, got %+v", res1)
	}

	// With --fill-unknown: lines 1-2 stay non-inferred codex-cli, lines 3-4 become inferred claude-code.
	res2, err := engine.Run(ctx, Options{HomeDir: home, Apply: true, FillUnknown: true})
	if err != nil {
		t.Fatalf("Run with fill-unknown: %v", err)
	}
	if res2.CommitsApplied != 1 || res2.Commits[0].Status != "merged" {
		t.Fatalf("expected merged, got %+v", res2)
	}

	merged, ok, err := noteStore.LoadNote(ctx, c1)
	if err != nil || !ok {
		t.Fatalf("LoadNote: ok=%v err=%v", ok, err)
	}
	a1 := merged.Actors[merged.Files["doc.txt"].LineActor(1)]
	a3 := merged.Actors[merged.Files["doc.txt"].LineActor(3)]
	if a1.Agent != "codex-cli" || a1.Inferred {
		t.Fatalf("line 1 must remain exact codex-cli, got %+v", a1)
	}
	if a3.Agent != "claude-code" || !a3.Inferred {
		t.Fatalf("line 3 must be filled with inferred claude-code, got %+v", a3)
	}
}

func TestEngineInferCodexFileChangeAndGofmtFormatting(t *testing.T) {
	ctx := context.Background()
	repoDir, repo := initTempRepo(t)
	home := t.TempDir()

	t0 := time.Date(2026, 12, 12, 4, 0, 0, 0, time.UTC)
	compact := "package main\n\nfunc check(args []string)error{\nif len(args)==0{return nil}\nif args[0]==\"lock\"||args[0]==\"unlock\"{\nreturn nil\n}\nreturn nil\n}\n"
	formatted := "package main\n\nfunc check(args []string) error {\n\tif len(args) == 0 {\n\t\treturn nil\n\t}\n\tif args[0] == \"lock\" || args[0] == \"unlock\" {\n\t\treturn nil\n\t}\n\treturn nil\n}\n"
	target := filepath.Join(repoDir, "device.go")
	writeTestFile(t, target, formatted)
	c1 := commitAt(t, repoDir, "add formatted device", t0.Add(time.Minute))

	writeTestFile(t, filepath.Join(home, ".codex", "sessions", "2026", "12", "12", "s-fmt.jsonl"),
		`{"type":"session_meta","timestamp":"2026-12-12T04:00:00Z","payload":{"id":"x-fmt","cwd":`+quoteJSON(repoDir)+`}}`+"\n"+
			`{"type":"turn_context","timestamp":"2026-12-12T04:00:01Z","payload":{"cwd":`+quoteJSON(repoDir)+`,"model":"gpt-6.3-astra"}}`+"\n"+
			`{"type":"event_msg","timestamp":"2026-12-12T04:00:10Z","payload":{"type":"item_completed","thread_id":"x-fmt","item":{"type":"FileChange","status":"completed","changes":{`+quoteJSON(target)+`:{"type":"add","content":`+quoteJSON(compact)+`}}}}}`+"\n")

	cfgStore := config.NewStore(repo)
	noteStore := rewrite.NewNoteStore(repo, cfgStore, home)
	engine := NewEngine(repo, noteStore, worktree.NewTracker(repo))

	res, err := engine.Run(ctx, Options{HomeDir: home, Apply: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.CommitsApplied != 1 {
		t.Fatalf("expected 1 commit applied, got %+v", res)
	}
	doc, ok, err := noteStore.LoadNote(ctx, c1)
	if err != nil || !ok {
		t.Fatalf("LoadNote: ok=%v err=%v", ok, err)
	}
	fa := doc.Files["device.go"]
	for _, line := range []int{1, 3, 4, 5, 6, 7, 8, 9, 10, 11} {
		id := fa.LineActor(line)
		if id == "" || doc.Actors[id].Agent != "codex-cli" || doc.Actors[id].Model != "gpt-6.3-astra" {
			t.Fatalf("line %d expected codex-cli/gpt-6.3-astra, got id=%q actor=%+v", line, id, doc.Actors[id])
		}
	}
}
