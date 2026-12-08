package adapter

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRegistryAndContracts(t *testing.T) {
	r := NewRegistry()
	names := []string{"antigravity", "claude-code", "codex-cli", "cursor", "gemini-cli", "generic", "omp", "opencode", "pi"}
	if !slices.Equal(r.Names(), names) {
		t.Fatal(r.Names())
	}
	if _, ok := r.Get("missing"); ok {
		t.Fatal("unexpected adapter")
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			a, ok := r.Get(name)
			if !ok || a.Name() != name {
				t.Fatal(name)
			}
			for _, phase := range []Phase{PhasePre, PhasePost} {
				expected := []byte("{}\n")
				if name == "generic" {
					expected = nil
				}
				if name == "antigravity" && phase == PhasePre {
					expected = []byte("{\"decision\":\"allow\"}\n")
				}
				if !reflect.DeepEqual(expected, a.DefaultStdout(phase)) {
					t.Fatalf("stdout %q", a.DefaultStdout(phase))
				}
			}
			for _, bad := range []string{"{", "null", "[]", "{} {}"} {
				if _, err := a.Parse(ParseInput{Stdin: []byte(bad)}); err == nil {
					t.Errorf("accepted %q", bad)
				}
			}
		})
	}
}

func TestHookEvents(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name, payload string
		phase         Phase
		files         []FileEdit
		roots         []string
		session       string
	}{
		{"opencode", `{"event":"tool.execute.before","tool":"edit","model":"m","sessionID":"s","cwd":"root","metadata":{"filepath":"f"},"args":{"oldString":"a","newString":"b"}}`, PhasePre, []FileEdit{{"f", []TextEdit{{"a", "b"}}}}, nil, "s"},
		{"pi", `{"event":"tool_call","toolName":"AST_EDIT","model":{"id":"m"},"sessionId":"s","cwd":"root","workspaceRoots":["root"],"args":{"target_file":"f","edits":[{"oldText":"a","newText":""},{"old_text":"","new_text":"b"}]}}`, PhasePre, []FileEdit{{"f", []TextEdit{{"a", ""}, {"", "b"}}}}, []string{"root"}, "s"},
		{"omp", `{"hook_event_name":"tool_execution_end","tool_name":"HASHLINE_EDIT","model":"m","session_id":"s","cwd":"root","workspace_roots":["root"],"input":{"path":"f","old_string":"a","new_string":"b","paths":["g","f"]}}`, PhasePost, []FileEdit{{"f", []TextEdit{{"a", "b"}}}, {"g", nil}}, []string{"root"}, "s"},
		{"opencode", `{"event":"tool.execute.after","tool":"multiedit","model":{"modelID":"m"},"sessionID":"s","cwd":"root","args":{"filePath":"f","oldString":"a","newString":"b","patchText":"*** Update File: g\n*** Add File: h\n*** Move to: i"},"metadata":{"filepath":"j","files":["k","f"]}}`, PhasePost, []FileEdit{{"f", []TextEdit{{"a", "b"}}}, {"g", nil}, {"h", nil}, {"i", nil}, {"j", nil}, {"k", nil}}, nil, "s"},
		{"claude-code", `{"hook_event_name":"PreToolUse","session_id":"s","cwd":"root","model":"m","tool_name":"MULTIedit","tool_input":{"file_path":"f","edits":[{"old_string":"","new_string":"a"},{"old_string":"b","new_string":""}]}}`, PhasePre, []FileEdit{{"f", []TextEdit{{"", "a"}, {"b", ""}}}}, nil, "s"},
		{"codex-cli", `{"type":"Stop","thread-id":"s","cwd":"root","model":"m","file_path":"a","path":"b","files":["b","c"],"tool_input":{"path":"d","old_string":"x","new_string":"y","input":"*** Update File: e\n*** Move to: new e\n+*** Add File: ignore","patch":"*** Add File: f\r\n"}}`, PhasePost, []FileEdit{{"a", nil}, {"b", nil}, {"c", nil}, {"d", []TextEdit{{"x", "y"}}}, {"e", nil}, {"new e", nil}, {"f", nil}}, nil, "s"},
		{"cursor", `{"file_path":"f","cwd":"root","model":"m","conversation_id":"s","generation_id":"other","workspace_roots":["root","second"],"edits":[{"old_string":"x","new_string":"y"},{"old_string":"z","new_string":""}]}`, PhasePost, []FileEdit{{"f", []TextEdit{{"x", "y"}, {"z", ""}}}}, []string{"root", "second"}, "s"},
		{"gemini-cli", `{"tool_name":"REPLACE","model":"m","cwd":"root","session_id":"s","tool_input":{"file_path":"f","old_string":"x","new_string":"y"}}`, PhasePost, []FileEdit{{"f", []TextEdit{{"x", "y"}}}}, nil, "s"},
		{"antigravity", `{"hookEventName":"PreToolUse","modelName":"m","cwd":"root","conversationId":"s","workspacePaths":["root"],"toolCall":{"name":"MULTI_REPLACE_FILE_CONTENT","args":{"TargetFile":"f","Edits":[{"Target":"x","Replacement":"y"},{"Target":"z","Replacement":""}]}}}`, PhasePre, []FileEdit{{"f", []TextEdit{{"x", "y"}, {"z", ""}}}}, []string{"root"}, "s"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, _ := NewRegistry().Get(c.name)
			e, err := a.Parse(ParseInput{Stdin: []byte(c.payload), Now: now, Env: map[string]string{}})
			if err != nil {
				t.Fatal(err)
			}
			if e.Skip || e.Adapter != c.name || e.Phase != c.phase || e.CWD != "root" || e.Actor.Agent != c.name || e.Actor.Kind != "ai" || e.Actor.Model != "m" || e.Actor.SessionID != c.session || e.Actor.Timestamp != now || !reflect.DeepEqual(e.Files, c.files) || !slices.Equal(e.WorkspaceRoots, c.roots) || !reflect.DeepEqual(e.StdoutPayload, a.DefaultStdout(c.phase)) {
				t.Fatalf("%+v", e)
			}
		})
	}
}

func TestCodexApplyPatchCommand(t *testing.T) {
	const session = "01a24048-1db2-7502-8ee7-7192fe844dbb"
	const cwd = `C:\Users\arcat\Develop\lamel`
	const patch = "*** Begin Patch\n*** Update File: dogfood_live_probe.txt\n@@\n-old\n+new\n*** End Patch"
	const success = "Exit code: 0\nWall time: 0 seconds\nOutput:\nSuccess. Updated the following files:\nM dogfood_live_probe.txt\n"
	a, _ := NewRegistry().Get("codex-cli")
	for _, tc := range []struct {
		event    string
		response any
		phase    Phase
		skip     bool
	}{
		{"PreToolUse", nil, PhasePre, false},
		{"PostToolUse", success, PhasePost, false},
		{"PostToolUse", "Exit code: 1\nOutput:\nfailed", PhasePost, true},
		{"PostToolUse", map[string]bool{"isError": true}, PhasePost, true},
		{"PostToolUse", map[string]bool{"isError": false}, PhasePost, false},
		{"PreToolUse", map[string]bool{"isError": true}, PhasePre, false},
	} {
		payload := map[string]any{"session_id": session, "cwd": cwd, "hook_event_name": tc.event, "model": "gpt-6.2-sol", "tool_name": "apply_patch", "tool_input": map[string]string{"command": patch}}
		if tc.response != nil {
			payload["tool_response"] = tc.response
		}
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		event, err := a.Parse(ParseInput{Stdin: data})
		if err != nil || event.Phase != tc.phase || event.Skip != tc.skip || event.Actor.Model != "gpt-6.2-sol" || event.Actor.SessionID != session || event.CWD != cwd || !reflect.DeepEqual(event.Files, []FileEdit{{"dogfood_live_probe.txt", nil}}) {
			t.Errorf("%s: %+v, %v", data, event, err)
		}
	}
}

func TestFallbacksAndSkip(t *testing.T) {
	home := t.TempDir()
	transcript := filepath.Join(home, "transcript")
	fixture(t, transcript, "{\"model\":\"first\"}\n{\"nested\":[{\"model\":\"last\"},{\"model\":\" \"}]}")
	quoted, _ := json.Marshal(transcript)
	fixture(t, filepath.Join(home, ".codex", "config.toml"), "model = 'configured' # default\n[profile]\nmodel = \"wrong\"")
	env := map[string]string{"ANTHROPIC_MODEL": "anthropic", "CLAUDE_MODEL": "claude", "GEMINI_MODEL": "gemini", "CURSOR_MODEL": "cursor", "OPENAI_MODEL": "openai", "CODEX_MODEL": "codex", "ANTIGRAVITY_MODEL": "gravity"}
	for _, c := range []struct {
		name, payload, model string
		skip                 bool
	}{
		{"claude-code", `{"transcript_path":` + string(quoted) + `,"tool_name":"Write","tool_input":{"file_path":"f"}}`, "last", false},
		{"claude-code", `{"transcript_path":"missing","tool_name":"Read","tool_input":{"file_path":"f"}}`, "anthropic", true},
		{"claude-code", `{"tool_name":"Edit"}`, "anthropic", true},
		{"gemini-cli", `{"transcript_path":` + string(quoted) + `,"tool_name":"write_file","tool_input":{"file_path":"f"}}`, "last", false},
		{"gemini-cli", `{"tool_name":"read_file","tool_input":{"file_path":"f"}}`, "gemini", true},
		{"gemini-cli", `{"tool_name":"replace"}`, "gemini", true},
		{"codex-cli", `{}`, "configured", true},
		{"cursor", `{}`, "cursor", true},
		{"antigravity", `{"error":"failed","toolCall":{"name":"edit_file","args":{"Path":"f"}}}`, "gravity", true},
		{"antigravity", `{"toolCall":{"name":"read_file","args":{"Path":"f"}}}`, "gravity", true},
		{"antigravity", `{"toolCall":{"name":"write_file"}}`, "gravity", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, _ := NewRegistry().Get(c.name)
			e, err := a.Parse(ParseInput{Stdin: []byte(c.payload), Env: env, HomeDir: home})
			if err != nil || e.Actor.Model != c.model || e.Skip != c.skip || string(e.StdoutPayload) != "{}\n" {
				t.Fatalf("%+v %v", e, err)
			}
		})
	}
	for _, c := range []struct {
		name, payload, key string
		pre                bool
	}{
		{"claude-code", `{"tool_name":"Edit","tool_input":{"file_path":"f"}}`, "CLAUDE_MODEL", true},
		{"codex-cli", `{"path":"f"}`, "OPENAI_MODEL", true},
		{"antigravity", `{"toolCall":{"name":"replace_file_content","args":{"Path":"f","Target":"x","Replacement":"y"}}}`, "ANTIGRAVITY_MODEL", true},
		{"cursor", `{"file_path":"f","generation_id":"g"}`, "CURSOR_MODEL", false},
		{"gemini-cli", `{"tool_name":"replace","tool_input":{"file_path":"f"}}`, "GEMINI_MODEL", true},
	} {
		t.Run(c.name+" model", func(t *testing.T) {
			a, _ := NewRegistry().Get(c.name)
			in := ParseInput{Stdin: []byte(c.payload), Env: map[string]string{}, HomeDir: t.TempDir()}
			if c.name == "codex-cli" {
				in.Stdin = []byte(" \n")
				in.Args = []string{"unused", c.payload}
			}
			t.Setenv(c.key, "process")
			e, err := a.Parse(in)
			if err != nil || !e.Skip {
				t.Fatalf("%+v %v", e, err)
			}
			in.Phase = PhasePre
			e, err = a.Parse(in)
			if err != nil || e.Skip == c.pre || string(e.StdoutPayload) != string(a.DefaultStdout(e.Phase)) {
				t.Fatalf("%+v %v", e, err)
			}
			in.Phase = PhasePost
			in.Env = nil
			if c.name == "claude-code" {
				t.Setenv("ANTHROPIC_MODEL", "")
			}
			if c.name == "codex-cli" {
				t.Setenv("CODEX_MODEL", "")
			}
			e, err = a.Parse(in)
			if err != nil || e.Skip || e.Actor.Model != "process" {
				t.Fatalf("%+v %v", e, err)
			}
			if c.name == "cursor" && e.Actor.SessionID != "g" {
				t.Fatal(e.Actor)
			}
			if c.name == "antigravity" && !reflect.DeepEqual(e.Files[0].Edits, []TextEdit{{"x", "y"}}) {
				t.Fatal(e.Files)
			}
		})
	}
}

func TestAntigravitySummary(t *testing.T) {
	a, _ := NewRegistry().Get("antigravity")
	e, err := a.Parse(ParseInput{Stdin: []byte(`{"lastUserInput":"` + strings.Repeat("界", 201) + `"}`)})
	if err != nil || e.Actor.Summary != strings.Repeat("界", 200) {
		t.Fatalf("%+v %v", e, err)
	}
}

func TestGeneric(t *testing.T) {
	a, _ := NewRegistry().Get("generic")
	for _, c := range []struct {
		payload string
		flags   *GenericOptions
		valid   bool
	}{
		{`{"kind":"ai","agent":"a","file":"f"}`, nil, false}, {`{"kind":"ai","model":"m","file":"f"}`, nil, false}, {`{"kind":"other","file":"f"}`, nil, false}, {`{"kind":"human","files":[" "],"phase":"pre"}`, nil, false}, {`{"kind":"unknown"}`, nil, false}, {`{"kind":"human","file":"f","phase":"bad"}`, nil, false},
		{"", &GenericOptions{Kind: "human", File: "f"}, true}, {`{"kind":"unknown","files":["f"]}`, nil, true},
	} {
		e, err := a.Parse(ParseInput{Stdin: []byte(c.payload), GenericFlags: c.flags})
		if (err == nil) != c.valid {
			t.Errorf("%q: %+v %v", c.payload, e, err)
		}
	}
	now := time.Now()
	e, err := a.Parse(ParseInput{Now: now, Stdin: []byte(`{"kind":"ai","agent":"old","model":"m","file":"old","files":["old2"],"edits":[{"old_string":"x","new_string":"y"}],"operator":{"name":"old","email":"email"},"task_id":"t","session_id":"s","phase":"post","summary":"old"}`), GenericFlags: &GenericOptions{Agent: "new", OperatorName: "new", File: "new", Files: []string{"second"}, Phase: PhasePre, Summary: "summary"}})
	if err != nil || e.Phase != PhasePre || e.StdoutPayload != nil || e.Skip || e.Actor.Agent != "new" || e.Actor.Model != "m" || e.Actor.Operator.Name != "new" || e.Actor.Operator.Email != "email" || e.Actor.TaskID != "t" || e.Actor.SessionID != "s" || e.Actor.Summary != "summary" || e.Actor.Timestamp != now || !reflect.DeepEqual(e.Files, []FileEdit{{"new", []TextEdit{{"x", "y"}}}, {"second", nil}}) {
		t.Fatalf("%+v %v", e, err)
	}
}

func TestExtensionModelResolution(t *testing.T) {
	for _, c := range []struct{ name, path, config, want string }{
		{"pi", ".pi/agent/settings.json", `{"defaultProvider":"p","defaultModel":"m","model":"other"}`, "p/m"},
		{"pi", ".pi/agent/settings.json", `{"defaultModel":"m"}`, "m"},
		{"pi", ".pi/agent/settings.json", `{"model":"m"}`, "m"},
		{"omp", ".omp/agent/config.yml", "model: fallback\nmodelRoles:\n  alternate:\n    default: wrong\n  default: 'p/m' # user's choice", "p/m"},
		{"omp", ".omp/agent/config.yml", "other:\n  model: wrong\nmodel: \"p/m\" # chosen", "p/m"},
		{"opencode", ".config/opencode/opencode.json", `{"model":"p/m"}`, "p/m"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, ok := NewRegistry().Get(c.name)
			if !ok {
				t.Fatal(c.name)
			}
			in := ParseInput{HomeDir: t.TempDir(), Stdin: []byte("{}"), Env: map[string]string{strings.ToUpper(c.name) + "_MODEL": "env"}}
			check := func(want string) {
				t.Helper()
				e, err := a.Parse(in)
				if err != nil || e.Actor.Model != want {
					t.Fatalf("%+v %v want %s", e, err, want)
				}
			}
			check("env")
			fixture(t, filepath.Join(in.HomeDir, c.path), c.config)
			check(c.want)
			in.Stdin = []byte(`{"model":{"provider":"payload","id":"id"}}`)
			check("payload/id")
			if c.name == "opencode" {
				in.Stdin = []byte(`{"model":{"providerID":"payload","modelID":"id"}}`)
				check("payload/id")
			}
		})
	}
}
func TestExtensionSkipAndPhase(t *testing.T) {
	for _, name := range []string{"pi", "omp", "opencode"} {
		a, ok := NewRegistry().Get(name)
		if !ok {
			t.Fatal(name)
		}
		for _, c := range []struct {
			tool, event, field string
			override, want     Phase
			skip               bool
		}{
			{"WRITE", "tool_execution_start", `"is_error":true`, PhasePre, PhasePre, false},
			{"apply_patch", "tool.execute.before", `"error":""`, PhasePre, PhasePre, false},
			{"patch", "tool_result", `"isError":"failed"`, "", PhasePost, true},
			{"edit", "tool.execute.after", `"error":{"message":"failed"}`, "", PhasePost, true},
			{"edit", "tool_call", `"is_error":false`, PhasePost, PhasePost, false},
			{"read", "tool_call", `"error":null`, PhasePre, PhasePre, true},
			{"hashline_edit", "tool_result", `"isError":false`, PhasePost, PhasePost, name != "omp"},
			{"ast_edit", "tool_result", `"isError":false`, PhasePost, PhasePost, name == "opencode"},
		} {
			data := `{"model":"m","tool_name":"` + c.tool + `","event":"` + c.event + `","tool_input":{"files":["f"]},` + c.field + `}`
			e, err := a.Parse(ParseInput{Stdin: []byte(data), Phase: c.override})
			if err != nil || e.Phase != c.want || e.Skip != c.skip {
				t.Errorf("%s %s %+v %v", name, data, e, err)
			}
		}
	}
}

func TestWorkspaceDiffForExecAndMCPTools(t *testing.T) {
	cases := []struct {
		adapter       string
		payload       string
		wantPhase     Phase
		wantWorkspace bool
		wantSkip      bool
		wantCallID    string
	}{
		{"codex-cli", `{"hook_event_name":"PreToolUse","session_id":"s1","tool_use_id":"c1","cwd":"root","model":"gpt-6.2-sol","tool_name":"exec","tool_input":{"command":"cat > a.rs <<EOF\nhi\nEOF"}}`, PhasePre, true, false, "c1"},
		{"codex-cli", `{"hook_event_name":"PostToolUse","session_id":"s1","tool_use_id":"c1","cwd":"root","model":"gpt-6.2-sol","tool_name":"exec","tool_input":{"command":"cat > a.rs"},"tool_response":"Exit code: 0\nOutput:\n"}`, PhasePost, true, false, "c1"},
		{"codex-cli", `{"hook_event_name":"PostToolUse","session_id":"s1","tool_use_id":"c1","cwd":"root","model":"gpt-6.2-sol","tool_name":"exec","tool_input":{"command":"false"},"tool_response":"Exit code: 1\nOutput:\n"}`, PhasePost, true, true, "c1"},
		{"codex-cli", `{"hook_event_name":"PostToolUse","session_id":"s1","tool_use_id":"c2","cwd":"root","model":"gpt-6.2-sol","tool_name":"mcp__fs__write_file","tool_input":{"uri":"file:///a.rs"}}`, PhasePost, true, false, "c2"},
		{"claude-code", `{"hook_event_name":"PreToolUse","session_id":"s2","tool_use_id":"u1","cwd":"root","model":"claude-sonnet-4","tool_name":"Bash","tool_input":{"command":"python3 gen.py"}}`, PhasePre, true, false, "u1"},
		{"claude-code", `{"hook_event_name":"PostToolUse","session_id":"s2","tool_use_id":"u2","cwd":"root","model":"claude-sonnet-4","tool_name":"mcp__editor__apply","tool_input":{"content":"x"}}`, PhasePost, true, false, "u2"},
		{"claude-code", `{"hook_event_name":"PostToolUse","session_id":"s2","tool_use_id":"u3","cwd":"root","model":"claude-sonnet-4","tool_name":"Grep","tool_input":{"pattern":"foo"}}`, PhasePost, false, true, "u3"},
		{"antigravity", `{"hookEventName":"PreToolUse","conversationId":"s3","modelName":"gemini-4","cwd":"root","toolCall":{"id":"tc1","name":"run_command","args":{}}}`, PhasePre, true, false, "tc1"},
		{"antigravity", `{"hookEventName":"PostToolUse","conversationId":"s3","modelName":"gemini-4","cwd":"root","toolCall":{"id":"tc2","name":"mcp_pencil_batch_design","args":{}}}`, PhasePost, true, false, "tc2"},
		{"antigravity", `{"hookEventName":"PostToolUse","conversationId":"s3","modelName":"gemini-4","cwd":"root","toolCall":{"id":"tc3","name":"grep_search","args":{}}}`, PhasePost, false, true, "tc3"},
		{"gemini-cli", `{"hook_event_name":"BeforeTool","session_id":"s4","call_id":"g1","cwd":"root","model":"gemini-2.5-pro","tool_name":"run_shell_command","tool_input":{"command":"echo hi > a.txt"}}`, PhasePre, true, false, "g1"},
		{"gemini-cli", `{"hook_event_name":"AfterTool","session_id":"s4","call_id":"g1","cwd":"root","model":"gemini-2.5-pro","tool_name":"run_shell_command","tool_input":{"command":"echo hi > a.txt"}}`, PhasePost, true, false, "g1"},
		{"pi", `{"event":"tool_call","toolName":"bash","toolCallId":"p1","model":"m","sessionId":"s5","cwd":"root","input":{"command":"echo hi > a.txt"}}`, PhasePre, true, false, "p1"},
		{"opencode", `{"event":"tool.execute.after","tool":"mcp__filesystem__write","call_id":"o1","model":"m","sessionID":"s6","cwd":"root","args":{"content":"hi"}}`, PhasePost, true, false, "o1"},
	}
	for _, tc := range cases {
		t.Run(tc.adapter+"/"+tc.wantCallID, func(t *testing.T) {
			a, ok := NewRegistry().Get(tc.adapter)
			if !ok {
				t.Fatalf("missing adapter %s", tc.adapter)
			}
			e, err := a.Parse(ParseInput{Stdin: []byte(tc.payload), Env: map[string]string{}})
			if err != nil {
				t.Fatal(err)
			}
			if e.Phase != tc.wantPhase || e.WorkspaceDiff != tc.wantWorkspace || e.Skip != tc.wantSkip || e.CallID != tc.wantCallID {
				t.Fatalf("got phase=%v workspaceDiff=%v skip=%v callID=%q, want phase=%v workspaceDiff=%v skip=%v callID=%q",
					e.Phase, e.WorkspaceDiff, e.Skip, e.CallID,
					tc.wantPhase, tc.wantWorkspace, tc.wantSkip, tc.wantCallID)
			}
		})
	}
}
