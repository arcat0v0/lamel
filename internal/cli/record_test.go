package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdapterWorkspaceAndFailOpen(t *testing.T) {
	f := isolated(t)
	f.repo()
	root := f.dir
	file := filepath.Join(root, "example")
	if err := os.WriteFile(file, []byte("one\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f.git("add", "example")
	f.git("commit", "-m", "base")
	f.app.WithWorkDir(f.home)
	record := func(model string) {
		t.Helper()
		data, err := json.Marshal(map[string]any{"file_path": "example", "model": model, "workspace_roots": []string{root}})
		if err != nil {
			t.Fatal(err)
		}
		f.app.WithStdin(bytes.NewReader(data))
		if got := f.run(0, "record", "--adapter", "cursor"); got != "{}\n" {
			t.Fatalf("protocol %q", got)
		}
	}
	record("m")
	if _, err := os.Stat(filepath.Join(root, ".git", "lamel")); !os.IsNotExist(err) {
		t.Fatalf("disabled repo tracking: %v", err)
	}
	f.git("config", "lamel.enabled", "broken")
	record("m")
	if !strings.Contains(f.diag.String(), "warning") {
		t.Fatal("missing config warning")
	}
	f.git("config", "lamel.enabled", "true")
	f.app.WithWorkDir(root)
	f.run(1, "record", "--kind", "human", "--file", ".git/config")
	f.app.WithWorkDir(f.home)
	t.Setenv("CURSOR_MODEL", "")
	record("")
	if _, err := os.Stat(filepath.Join(root, ".git", "lamel")); !os.IsNotExist(err) {
		t.Fatalf("skipped event tracked: %v", err)
	}
	if err := os.WriteFile(file, []byte("two\n"), 0600); err != nil {
		t.Fatal(err)
	}
	record("editor")
	if f.diag.Len() != 0 {
		t.Fatal(f.diag.String())
	}
	f.git("add", "example")
	f.git("commit", "-m", "edit")
	f.app.WithWorkDir(root)
	f.run(0, "hook", "post-commit")
	if got := f.run(0, "blame", "example"); !strings.Contains(got, "ai:cursor/editor") {
		t.Fatal(got)
	}
	f.app.WithStdin(strings.NewReader("malformed"))
	f.run(0, "hook", "post-rewrite", "amend")
	if f.diag.Len() == 0 {
		t.Fatal("missing malformed rewrite warning")
	}
	f.run(0, "hook", "pre-push", "missing")
	if f.diag.Len() == 0 {
		t.Fatal("missing pre-push warning")
	}
}

func TestPrivateKeyRedaction(t *testing.T) {
	f := isolated(t)
	fake := "AGE-SECRET-KEY-" + strings.Repeat("X", 60)
	f.run(2, fake)
	if strings.Contains(f.diag.String(), fake) {
		t.Fatal("unredacted diagnostic")
	}
	f.app.WithWorkDir(f.home)
	v := f.run(0, "keys", "init", "--file", fake, "--json")
	if strings.Contains(v, fake) || !json.Valid([]byte(v)) {
		t.Fatal("invalid public output")
	}
}

func TestWorkspaceDiffExecAndMCPAttribution(t *testing.T) {
	f := isolated(t)
	f.repo()
	root := f.dir
	f.git("config", "lamel.enabled", "true")
	existing := filepath.Join(root, "existing.rs")
	if err := os.WriteFile(existing, []byte("line1\nline2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f.git("add", "existing.rs")
	f.git("commit", "-m", "base")

	// Human edits line3 before Codex exec runs (no hook fired).
	if err := os.WriteFile(existing, []byte("line1\nline2\nhuman3\n"), 0600); err != nil {
		t.Fatal(err)
	}

	sendHook := func(adapterName, phase string, payload map[string]any) {
		t.Helper()
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		f.app.WithStdin(bytes.NewReader(data))
		f.run(0, "record", "--adapter", adapterName, "--phase", phase)
	}

	// 1. Codex CLI uses shell exec to create a new file, append to existing.rs, and write a binary file.
	sendHook("codex-cli", "pre", map[string]any{
		"hook_event_name": "PreToolUse",
		"session_id":      "codex-s1",
		"tool_use_id":     "call-1",
		"cwd":             root,
		"model":           "gpt-6.2-sol",
		"tool_name":       "exec",
		"tool_input":      map[string]any{"command": "cat > created.rs ..."},
	})
	if err := os.WriteFile(filepath.Join(root, "created.rs"), []byte("pub fn from_gpt() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(existing, []byte("line1\nline2\nhuman3\ngpt4\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "blob.bin"), []byte{0x89, 'P', 'N', 'G', 0x00, 0x01}, 0600); err != nil {
		t.Fatal(err)
	}
	sendHook("codex-cli", "post", map[string]any{
		"hook_event_name": "PostToolUse",
		"session_id":      "codex-s1",
		"tool_use_id":     "call-1",
		"cwd":             root,
		"model":           "gpt-6.2-sol",
		"tool_name":       "exec",
		"tool_input":      map[string]any{"command": "cat > created.rs ..."},
		"tool_response":   "Exit code: 0\nOutput:\n",
	})

	// 2. Claude Code uses an MCP tool to append line5 to existing.rs.
	sendHook("claude-code", "pre", map[string]any{
		"hook_event_name": "PreToolUse",
		"session_id":      "claude-s1",
		"tool_use_id":     "mcp-call-1",
		"cwd":             root,
		"model":           "claude-sonnet-4",
		"tool_name":       "mcp__filesystem__write_file",
		"tool_input":      map[string]any{"uri": "file:///existing.rs"},
	})
	if err := os.WriteFile(existing, []byte("line1\nline2\nhuman3\ngpt4\nclaude_mcp5\n"), 0600); err != nil {
		t.Fatal(err)
	}
	sendHook("claude-code", "post", map[string]any{
		"hook_event_name": "PostToolUse",
		"session_id":      "claude-s1",
		"tool_use_id":     "mcp-call-1",
		"cwd":             root,
		"model":           "claude-sonnet-4",
		"tool_name":       "mcp__filesystem__write_file",
		"tool_input":      map[string]any{"uri": "file:///existing.rs"},
	})

	// Commit and settle.
	f.git("add", "existing.rs", "created.rs")
	f.git("commit", "-m", "exec and mcp edits")
	f.app.WithWorkDir(root)
	f.run(0, "hook", "post-commit")

	createdBlame := f.run(0, "blame", "created.rs")
	if !strings.Contains(createdBlame, "ai:codex-cli/gpt-6.2-sol") {
		t.Fatalf("expected created.rs attributed to codex-cli/gpt-6.2-sol, got:\n%s", createdBlame)
	}

	existingBlame := f.run(0, "blame", "existing.rs")
	lines := strings.Split(strings.TrimSpace(existingBlame), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected 5 blame lines, got:\n%s", existingBlame)
	}
	if !strings.Contains(lines[2], "unknown") || !strings.Contains(lines[2], "human3") {
		t.Fatalf("expected human3 to stay unknown, got: %s", lines[2])
	}
	if !strings.Contains(lines[3], "ai:codex-cli/gpt-6.2-sol") || !strings.Contains(lines[3], "gpt4") {
		t.Fatalf("expected gpt4 attributed to codex-cli/gpt-6.2-sol, got: %s", lines[3])
	}
	if !strings.Contains(lines[4], "ai:claude-code/claude-sonnet-4") || !strings.Contains(lines[4], "claude_mcp5") {
		t.Fatalf("expected claude_mcp5 attributed to claude-code/claude-sonnet-4, got: %s", lines[4])
	}
}
