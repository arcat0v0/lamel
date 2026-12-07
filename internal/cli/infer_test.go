package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInferCommandAndBlameDisplay(t *testing.T) {
	repoDir := t.TempDir()
	homeDir := t.TempDir()

	run := func(env []string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		cmd.Env = append(os.Environ(), env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run(nil, "init", "-b", "main")
	run(nil, "config", "user.name", "Test")
	run(nil, "config", "user.email", "test@example.com")

	content := "package demo\n\nfunc Hello() string {\n\treturn \"hi\"\n}\n"
	if err := os.WriteFile(filepath.Join(repoDir, "demo.go"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	ts := time.Date(2026, 12, 1, 10, 1, 0, 0, time.UTC).Format(time.RFC3339)
	run([]string{"GIT_AUTHOR_DATE=" + ts, "GIT_COMMITTER_DATE=" + ts}, "add", "demo.go")
	run([]string{"GIT_AUTHOR_DATE=" + ts, "GIT_COMMITTER_DATE=" + ts}, "commit", "-m", "add demo")

	claudePath := filepath.Join(homeDir, ".claude", "projects", "demo", "s1.jsonl")
	if err := os.MkdirAll(filepath.Dir(claudePath), 0755); err != nil {
		t.Fatal(err)
	}
	rec, _ := json.Marshal(map[string]any{
		"type":      "assistant",
		"cwd":       repoDir,
		"sessionId": "s1",
		"timestamp": "2026-12-01T10:00:30Z",
		"message": map[string]any{
			"model": "claude-opus-4-6",
			"content": []map[string]any{{
				"type": "tool_use",
				"id":   "t1",
				"name": "Write",
				"input": map[string]any{
					"file_path": filepath.Join(repoDir, "demo.go"),
					"content":   content,
				},
			}},
		},
	})
	if err := os.WriteFile(claudePath, append(rec, '\n'), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. Dry-run preview
	var out, errBuf bytes.Buffer
	app := NewApp("test", &out, &errBuf).WithWorkDir(repoDir).WithHomeDir(homeDir)
	if code := app.Run([]string{"infer"}); code != 0 {
		t.Fatalf("infer dry-run failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Summary (dry-run): 1 commits matched (0 applied)") {
		t.Fatalf("unexpected dry-run output:\n%s", out.String())
	}

	// 2. Apply
	out.Reset()
	errBuf.Reset()
	if code := app.Run([]string{"infer", "--apply"}); code != 0 {
		t.Fatalf("infer --apply failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Summary (applied): 1 commits matched (1 applied)") {
		t.Fatalf("unexpected apply output:\n%s", out.String())
	}

	// 3. Blame should show "(inferred)"
	out.Reset()
	errBuf.Reset()
	if code := app.Run([]string{"blame", "demo.go"}); code != 0 {
		t.Fatalf("blame failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "ai:claude-code/claude-opus-4-6 (inferred)") {
		t.Fatalf("expected inferred label in blame output:\n%s", out.String())
	}

	// 4. History should also show "(inferred)"
	out.Reset()
	errBuf.Reset()
	if code := app.Run([]string{"history", "demo.go", "1-5"}); code != 0 {
		t.Fatalf("history failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "ai:claude-code/claude-opus-4-6 (inferred)") {
		t.Fatalf("expected inferred label in history output:\n%s", out.String())
	}
}
