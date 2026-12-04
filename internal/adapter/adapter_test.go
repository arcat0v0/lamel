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
	names := []string{"antigravity", "claude-code", "codex-cli", "cursor", "gemini-cli", "generic"}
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
		{"gemini-cli", `{"tool_name":"replace","tool_input":{"file_path":"f"}}`, "GEMINI_MODEL", false},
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
