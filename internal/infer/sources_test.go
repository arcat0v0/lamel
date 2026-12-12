package infer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestClaudeSourceLoad(t *testing.T) {
	home := t.TempDir()
	repo := t.TempDir()
	other := t.TempDir()

	session := filepath.Join(home, ".claude", "projects", "demo", "sess-1.jsonl")
	jsonl := "" +
		`{"type":"assistant","cwd":"` + filepath.ToSlash(repo) + `","sessionId":"s-claude","timestamp":"2026-12-01T10:00:00Z","message":{"model":"claude-opus-4-6","content":[{"type":"tool_use","id":"t1","name":"Write","input":{"file_path":"` + filepath.ToSlash(filepath.Join(repo, "app.go")) + `","content":"package main\n\nfunc main() {}\n"}}]}}` + "\n" +
		`{"type":"assistant","cwd":"` + filepath.ToSlash(repo) + `","sessionId":"s-claude","timestamp":"2026-12-01T10:01:00Z","message":{"model":"claude-opus-4-6","content":[{"type":"tool_use","id":"t2","name":"Edit","input":{"file_path":"app.go","old_string":"func main() {}","new_string":"func main() {\n\tprintln(\"hi\")\n}"}},{"type":"tool_use","id":"t3","name":"Edit","input":{"file_path":"app.go","old_string":"bad","new_string":"fail"}}]}}` + "\n" +
		`{"type":"user","cwd":"` + filepath.ToSlash(repo) + `","sessionId":"s-claude","timestamp":"2026-12-01T10:01:05Z","message":{"content":[{"type":"tool_result","tool_use_id":"t3","is_error":true}]}}` + "\n" +
		`{"type":"assistant","cwd":"` + filepath.ToSlash(other) + `","sessionId":"s-claude","timestamp":"2026-12-01T10:02:00Z","message":{"model":"claude-opus-4-6","content":[{"type":"tool_use","id":"t4","name":"Write","input":{"file_path":"` + filepath.ToSlash(filepath.Join(other, "outside.go")) + `","content":"package other\n"}}]}}` + "\n"
	writeTestFile(t, session, jsonl)

	events, err := (claudeSource{}).Load(context.Background(), LoadOptions{HomeDir: home, RepoRoots: []string{repo}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 events (ignoring failed t3 and outside repo t4), got %d: %+v", len(events), events)
	}
	if events[0].Path != "app.go" || events[0].FullContent == nil || !events[0].Actor.Inferred || events[0].Actor.Agent != "claude-code" || events[0].Actor.Model != "claude-opus-4-6" {
		t.Fatalf("unexpected first event: %+v", events[0])
	}
	if events[1].Path != "app.go" || len(events[1].Edits) != 1 {
		t.Fatalf("unexpected second event: %+v", events[1])
	}
}

func TestCodexSourceLoad(t *testing.T) {
	home := t.TempDir()
	repo := t.TempDir()

	session := filepath.Join(home, ".codex", "sessions", "2026", "12", "01", "rollout-1.jsonl")
	patchAdd := "*** Begin Patch\n*** Add File: util.go\n+package main\n+\n+func add(a, b int) int {\n+\treturn a + b\n+}\n*** End Patch"
	patchUpd := "*** Begin Patch\n*** Update File: util.go\n@@\n func add(a, b int) int {\n-\treturn a + b\n+\treturn a + b + 1\n }\n*** End Patch"
	patchFail := "*** Begin Patch\n*** Update File: util.go\n@@\n-nope\n+broken\n*** End Patch"

	jsonl := "" +
		`{"type":"session_meta","timestamp":"2026-12-01T11:00:00Z","payload":{"id":"s-codex","cwd":"` + filepath.ToSlash(repo) + `"}}` + "\n" +
		`{"type":"turn_context","timestamp":"2026-12-01T11:00:01Z","payload":{"cwd":"` + filepath.ToSlash(repo) + `","model":"gpt-5.4"}}` + "\n" +
		`{"type":"response_item","timestamp":"2026-12-01T11:00:05Z","payload":{"type":"custom_tool_call","name":"apply_patch","call_id":"c1","input":` + mustJSON(t, patchAdd) + `}}` + "\n" +
		`{"type":"response_item","timestamp":"2026-12-01T11:00:10Z","payload":{"type":"custom_tool_call","name":"exec","call_id":"c2","input":` + mustJSON(t, "apply_patch <<'EOF'\n"+patchUpd+"\nEOF") + `}}` + "\n" +
		`{"type":"response_item","timestamp":"2026-12-01T11:00:15Z","payload":{"type":"custom_tool_call","name":"apply_patch","call_id":"c3","input":` + mustJSON(t, patchFail) + `}}` + "\n" +
		`{"type":"response_item","timestamp":"2026-12-01T11:00:16Z","payload":{"type":"custom_tool_call_output","call_id":"c3","output":"Exit code: 1\nfailed"}}` + "\n"
	writeTestFile(t, session, jsonl)

	events, err := (codexSource{}).Load(context.Background(), LoadOptions{HomeDir: home, RepoRoots: []string{repo}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 events (ignoring failed c3), got %d: %+v", len(events), events)
	}
	if events[0].FullContent == nil || events[0].Actor.Model != "gpt-5.4" || !events[0].Actor.Inferred {
		t.Fatalf("unexpected first codex event: %+v", events[0])
	}
	if len(events[1].PatchHunks) != 1 {
		t.Fatalf("expected 1 patch hunk in second event, got %+v", events[1])
	}
}

func TestCodexSourceLoadFileChangeEvents(t *testing.T) {
	home := t.TempDir()
	repo := t.TempDir()

	session := filepath.Join(home, ".codex", "sessions", "2026", "12", "12", "rollout-fc.jsonl")
	addTarget := filepath.Join(repo, "cmd", "app", "device.go")
	updTarget := filepath.Join(repo, "cmd", "app", "main.go")
	delTarget := filepath.Join(repo, "cmd", "app", "old.go")
	movedFrom := filepath.Join(repo, "cmd", "app", "before.go")
	movedTo := filepath.Join(repo, "cmd", "app", "after.go")
	unifiedDiff := "@@ -1,2 +1,3 @@\n package main\n-func run() {}\n+func run() {\n+\tprintln(\"ok\")\n+}\n"

	jsonl := "" +
		`{"type":"session_meta","timestamp":"2026-12-12T04:00:00Z","payload":{"id":"s-fc","cwd":` + quoteJSON(repo) + `}}` + "\n" +
		`{"type":"turn_context","timestamp":"2026-12-12T04:00:01Z","payload":{"cwd":` + quoteJSON(repo) + `,"model":"gpt-6.3-astra"}}` + "\n" +
		`{"type":"event_msg","timestamp":"2026-12-12T04:00:05Z","payload":{"type":"item_completed","thread_id":"s-fc","item":{"type":"FileChange","status":"completed","changes":{` + quoteJSON(addTarget) + `:{"type":"add","content":"package main\n\nfunc dev(){}\n"}}}}}` + "\n" +
		`{"type":"event_msg","timestamp":"2026-12-12T04:00:10Z","payload":{"type":"item_completed","thread_id":"s-fc","item":{"type":"FileChange","status":"completed","changes":{` + quoteJSON(updTarget) + `:{"type":"update","unified_diff":` + quoteJSON(unifiedDiff) + `,"move_path":null},` + quoteJSON(delTarget) + `:{"type":"delete","content":"package main\n"}}}}}` + "\n" +
		`{"type":"event_msg","timestamp":"2026-12-12T04:00:12Z","payload":{"type":"item_completed","thread_id":"s-fc","item":{"type":"FileChange","status":"completed","changes":{` + quoteJSON(movedFrom) + `:{"type":"update","unified_diff":` + quoteJSON(unifiedDiff) + `,"move_path":` + quoteJSON(movedTo) + `}}}}}` + "\n" +
		`{"type":"event_msg","timestamp":"2026-12-12T04:00:15Z","payload":{"type":"item_completed","thread_id":"s-fc","item":{"type":"FileChange","status":"failed","changes":{` + quoteJSON(addTarget) + `:{"type":"add","content":"broken\n"}}}}}` + "\n"
	writeTestFile(t, session, jsonl)

	events, err := (codexSource{}).Load(context.Background(), LoadOptions{HomeDir: home, RepoRoots: []string{repo}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("expected 3 FileChange events (ignoring delete and failed), got %d: %+v", len(events), events)
	}
	if events[0].Path != "cmd/app/device.go" || events[0].FullContent == nil || events[0].Actor.Model != "gpt-6.3-astra" || !events[0].Actor.Inferred {
		t.Fatalf("unexpected first FileChange event: %+v", events[0])
	}
	if events[1].Path != "cmd/app/main.go" || len(events[1].PatchHunks) != 1 {
		t.Fatalf("unexpected second FileChange event: %+v", events[1])
	}
	if events[2].Path != "cmd/app/after.go" || len(events[2].PatchHunks) != 1 {
		t.Fatalf("unexpected moved FileChange event: %+v", events[2])
	}
}

func TestOpenCodeSourceLoad(t *testing.T) {
	home := t.TempDir()
	repo := t.TempDir()
	storage := filepath.Join(home, ".local", "share", "opencode", "storage")

	writeTestFile(t, filepath.Join(storage, "session", "proj1", "ses_1.json"),
		`{"id":"ses_1","directory":`+mustJSON(t, repo)+`}`)
	writeTestFile(t, filepath.Join(storage, "message", "ses_1", "msg_1.json"),
		`{"id":"msg_1","sessionID":"ses_1","modelID":"claude-sonnet-4-6","time":{"created":1764586800000}}`)
	writeTestFile(t, filepath.Join(storage, "part", "msg_1", "prt_1.json"),
		`{"type":"tool","sessionID":"ses_1","messageID":"msg_1","tool":"write","state":{"status":"completed","input":{"filePath":"service.go","content":"package main\n\nfunc run() {}\n"}}}`)
	writeTestFile(t, filepath.Join(storage, "part", "msg_1", "prt_2.json"),
		`{"type":"tool","sessionID":"ses_1","messageID":"msg_1","tool":"edit","state":{"status":"error","input":{"filePath":"service.go","oldString":"run","newString":"fail"}}}`)

	events, err := (opencodeSource{}).Load(context.Background(), LoadOptions{HomeDir: home, RepoRoots: []string{repo}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d: %+v", len(events), events)
	}
	if events[0].Path != "service.go" || events[0].Actor.Agent != "opencode" || events[0].Actor.Model != "claude-sonnet-4-6" || !events[0].Actor.Inferred {
		t.Fatalf("unexpected opencode event: %+v", events[0])
	}
}

func TestGeminiSourceLoad(t *testing.T) {
	home := t.TempDir()
	repo := t.TempDir()
	proj := filepath.Join(home, ".gemini", "tmp", "hash123")

	writeTestFile(t, filepath.Join(proj, ".project_root"), repo+"\n")
	writeTestFile(t, filepath.Join(proj, "chats", "session-1.json"), `{
		"sessionId": "gem-1",
		"messages": [
			{
				"model": "gemini-2.5-pro",
				"timestamp": "2026-12-01T12:00:00Z",
				"toolCalls": [
					{
						"name": "write_file",
						"status": "success",
						"args": {"file_path": "handler.go", "content": "package main\n\nfunc handle() {}\n"}
					},
					{
						"name": "replace",
						"status": "failed",
						"args": {"file_path": "handler.go", "old_string": "x", "new_string": "y"}
					}
				]
			}
		]
	}`)

	events, err := (geminiSource{}).Load(context.Background(), LoadOptions{HomeDir: home, RepoRoots: []string{repo}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d: %+v", len(events), events)
	}
	if events[0].Path != "handler.go" || events[0].Actor.Agent != "gemini-cli" || events[0].Actor.Model != "gemini-2.5-pro" || !events[0].Actor.Inferred {
		t.Fatalf("unexpected gemini event: %+v", events[0])
	}
}

func TestAntigravitySourceLoad(t *testing.T) {
	home := t.TempDir()
	repo := t.TempDir()
	transcript := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "conv-123", ".system_generated", "logs", "transcript_full.jsonl")
	target := filepath.ToSlash(filepath.Join(repo, "src", "main.rs"))

	jsonl := "" +
		`{"type":"PLANNER_RESPONSE","model":"gemini-4-carbon-high","created_at":"2026-12-06T10:00:00Z","status":"DONE","tool_calls":[{"name":"write_file","args":{"Path":` + quoteJSON(target) + `,"Content":"fn main() {\n    println!(\"hello\");\n}\n","Overwrite":true}}]}` + "\n" +
		`{"type":"PLANNER_RESPONSE","model":"gemini-4-neon-medium","created_at":"2026-12-06T10:01:00Z","status":"DONE","tool_calls":[{"name":"edit_file","args":{"Path":` + quoteJSON(target) + `,"Edits":[{"Target":"println!(\"hello\");","Replacement":"println!(\"world\");"}]}}]}` + "\n"
	writeTestFile(t, transcript, jsonl)

	events, err := (antigravitySource{}).Load(context.Background(), LoadOptions{HomeDir: home, RepoRoots: []string{repo}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 antigravity events, got %d: %+v", len(events), events)
	}
	if events[0].Path != "src/main.rs" || events[0].FullContent == nil || events[0].Actor.Agent != "antigravity" || events[0].Actor.Model != "gemini-4-carbon-high" || !events[0].Actor.Inferred || events[0].Actor.SessionID != "conv-123" {
		t.Fatalf("unexpected first antigravity event: %+v", events[0])
	}
	if events[1].Path != "src/main.rs" || len(events[1].Edits) != 1 || events[1].Actor.Model != "gemini-4-neon-medium" {
		t.Fatalf("unexpected second antigravity event: %+v", events[1])
	}
}

func mustJSON(t *testing.T, s string) string {
	t.Helper()
	b, err := os.ReadFile("/dev/null")
	_ = b
	_ = err
	// Simple JSON string quoting via strconv.Quote works cleanly for UTF-8 strings.
	return quoteJSON(s)
}

func quoteJSON(s string) string {
	var out []byte
	out = append(out, '"')
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			out = append(out, '\\', '"')
		case '\\':
			out = append(out, '\\', '\\')
		case '\n':
			out = append(out, '\\', 'n')
		case '\r':
			out = append(out, '\\', 'r')
		case '\t':
			out = append(out, '\\', 't')
		default:
			out = append(out, s[i])
		}
	}
	out = append(out, '"')
	return string(out)
}
