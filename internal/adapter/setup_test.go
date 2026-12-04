package adapter

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestInstallHooks(t *testing.T) {
	agents := []string{"claude-code", "codex-cli", "cursor", "gemini-cli", "antigravity"}
	if !slices.Equal(HookableAgents(), agents) {
		t.Fatal(HookableAgents())
	}
	for _, c := range []struct {
		name, path, key, matcher string
		events                   []string
	}{
		{"claude-code", ".claude/settings.json", "hooks", "Edit|Write|MultiEdit", []string{"PreToolUse", "PostToolUse"}},
		{"codex-cli", ".codex/hooks.json", "hooks", "", []string{"PreToolUse", "PostToolUse", "Stop"}},
		{"cursor", ".cursor/hooks.json", "hooks", "", []string{"afterFileEdit"}},
		{"gemini-cli", ".gemini/settings.json", "hooks", "write_file|replace", []string{"AfterTool"}},
		{"antigravity", ".gemini/config/hooks.json", "lamel", "write_file|edit_file", []string{"PreToolUse", "PostToolUse"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			opts := SetupOptions{HomeDir: home, Agents: []string{c.name, c.name}, LamelBin: "custom", DryRun: true}
			path := filepath.Join(home, filepath.FromSlash(c.path))
			check := func(action string) SetupChange {
				t.Helper()
				changes, err := InstallHooks(opts)
				if err != nil || len(changes) != 1 || changes[0].Action != action || changes[0].ConfigPath != path || changes[0].Agent != c.name {
					t.Fatalf("%+v %v", changes, err)
				}
				return changes[0]
			}
			change := check("create")
			if !json.Valid([]byte(change.Preview)) || !strings.Contains(change.Preview, "\n") {
				t.Fatal(change)
			}
			entries, err := os.ReadDir(home)
			if err != nil || len(entries) != 0 {
				t.Fatal(entries, err)
			}
			original := `{"counter":9007199254740993,"` + c.key + `":{"custom":[{}],"` + c.events[0] + `":[{"command":"user"}]}}`
			fixture(t, path, original)
			check("update")
			data, err := os.ReadFile(path)
			if err != nil || string(data) != original {
				t.Fatal(string(data), err)
			}
			opts.DryRun = false
			check("update")
			data, err = os.ReadFile(path)
			if err != nil || !strings.Contains(string(data), "9007199254740993") {
				t.Fatal(string(data), err)
			}
			var doc map[string]any
			if err := json.Unmarshal(data, &doc); err != nil {
				t.Fatal(err)
			}
			hooks := doc[c.key].(map[string]any)
			if hooks["custom"] == nil || c.name == "cursor" && doc["version"] != float64(1) {
				t.Fatal(doc)
			}
			for i, event := range c.events {
				list := hooks[event].([]any)
				index := 0
				if i == 0 {
					index++
					if list[0].(map[string]any)["command"] != "user" {
						t.Fatal(list)
					}
				}
				if len(list) != index+1 {
					t.Fatal(list)
				}
				hook := list[index].(map[string]any)
				if c.matcher != "" && hook["matcher"] != c.matcher {
					t.Fatal(hook)
				}
				if c.name != "cursor" {
					hook = hook["hooks"].([]any)[0].(map[string]any)
					if hook["type"] != "command" {
						t.Fatal(hook)
					}
				}
				phase := "post"
				if event == "PreToolUse" {
					phase = "pre"
				}
				if hook["command"] != "custom record --adapter "+c.name+" --phase "+phase {
					t.Fatal(hook)
				}
			}
			check("unchanged")
			again, err := os.ReadFile(path)
			if err != nil || string(again) != string(data) {
				t.Fatal(string(again), err)
			}
			opts.DryRun = true
			if !json.Valid([]byte(check("unchanged").Preview)) {
				t.Fatal("invalid preview")
			}
		})
	}
	home := t.TempDir()
	changes, err := InstallHooks(SetupOptions{HomeDir: home})
	if err != nil || len(changes) != 5 {
		t.Fatal(changes, err)
	}
	for _, c := range changes {
		data, err := os.ReadFile(c.ConfigPath)
		if err != nil || c.Action != "create" || !strings.Contains(string(data), "lamel record --adapter "+c.Agent) {
			t.Fatal(c, err)
		}
	}
}

func TestInstallFailuresPreserveConfiguration(t *testing.T) {
	for _, original := range []string{"null", "{", "[]", `{"hooks":null}`, `{"hooks":{"AfterTool":"wrong"}}`} {
		home := t.TempDir()
		path := filepath.Join(home, ".gemini", "settings.json")
		fixture(t, path, original)
		if _, err := InstallHooks(SetupOptions{HomeDir: home, Agents: []string{"gemini-cli"}}); err == nil {
			t.Errorf("accepted %s", original)
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != original {
			t.Fatal(string(data), err)
		}
	}
	home := t.TempDir()
	if _, err := InstallHooks(SetupOptions{HomeDir: home, Agents: []string{"cursor", "generic"}}); err == nil {
		t.Fatal("accepted generic")
	}
	if _, err := os.Stat(filepath.Join(home, ".cursor")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
