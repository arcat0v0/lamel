package adapter

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

type SetupOptions struct {
	HomeDir  string
	Agents   []string
	DryRun   bool
	LamelBin string
}
type SetupChange struct {
	Agent      string `json:"agent"`
	ConfigPath string `json:"config_path"`
	Action     string `json:"action"`
	Preview    string `json:"preview,omitempty"`
}
type hookConfig struct {
	path    string
	key     string
	matcher string
	events  []string
}

var configs = map[string]hookConfig{
	"pi":          {path: ".pi/agent/extensions/lamel.ts"},
	"omp":         {path: ".omp/agent/extensions/lamel.ts"},
	"opencode":    {path: ".config/opencode/plugins/lamel.js"},
	"claude-code": {".claude/settings.json", "hooks", "", []string{"PreToolUse", "PostToolUse"}},
	"codex-cli":   {".codex/hooks.json", "hooks", "", []string{"PreToolUse", "PostToolUse", "Stop"}},
	"cursor":      {".cursor/hooks.json", "hooks", "", []string{"afterFileEdit"}},
	"gemini-cli":  {".gemini/settings.json", "hooks", "", []string{"BeforeTool", "AfterTool"}},
	"antigravity": {".gemini/config/hooks.json", "lamel", "*", []string{"PreToolUse", "PostToolUse"}},
}

func HookableAgents() []string {
	return []string{"claude-code", "codex-cli", "cursor", "gemini-cli", "antigravity", "omp", "pi", "opencode"}
}

var simpleBin = regexp.MustCompile(`^[a-zA-Z0-9_./:\\-]+$`)

func commandBin(bin string) string {
	if simpleBin.MatchString(bin) {
		return bin
	}
	if runtime.GOOS == "windows" {
		return `"` + strings.ReplaceAll(bin, `"`, `""`) + `"`
	}
	return "'" + strings.ReplaceAll(bin, "'", "'\\''") + "'"
}
func InstallHooks(opts SetupOptions) ([]SetupChange, error) {
	agents := opts.Agents
	if len(agents) == 0 {
		agents = HookableAgents()
	}
	var requested []string
	for _, agent := range agents {
		if _, ok := configs[agent]; !ok {
			return nil, fmt.Errorf("unknown hook agent %q", agent)
		}
		if !slices.Contains(requested, agent) {
			requested = append(requested, agent)
		}
	}
	home := opts.HomeDir
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return nil, err
		}
	}
	bin := first(opts.LamelBin, "lamel")
	var changes []SetupChange
	for _, agent := range requested {
		config := configs[agent]
		path := filepath.Join(home, filepath.FromSlash(config.path))
		change, err := config.install(agent, path, bin, opts.DryRun)
		if err != nil {
			return changes, fmt.Errorf("%s: %w", path, err)
		}
		changes = append(changes, change)
	}
	return changes, nil
}

func (c hookConfig) install(agent, path, bin string, dry bool) (SetupChange, error) {
	change := SetupChange{Agent: agent, ConfigPath: path, Action: "unchanged"}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return change, err
		}
		if _, linkErr := os.Lstat(path); linkErr == nil {
			return change, err
		}
		target = path
	}
	if !dry {
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return change, err
		}
		lock := target + ".lamel.lock"
		f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return change, fmt.Errorf("acquiring setup lock: %w", err)
		}
		defer os.Remove(lock)
		if err := f.Close(); err != nil {
			return change, err
		}
	}
	mode := os.FileMode(0600)
	data, err := os.ReadFile(target)
	switch {
	case errors.Is(err, os.ErrNotExist):
		change.Action = "create"
	case err != nil:
		return change, err
	default:
		info, err := os.Stat(target)
		if err != nil {
			return change, err
		}
		mode = info.Mode().Perm()
	}
	formatted, changed, err := c.render(agent, bin, data, change.Action == "create")
	if err != nil {
		return change, err
	}
	if changed && change.Action != "create" {
		change.Action = "update"
	}
	if !dry && change.Action == "unchanged" {
		return change, nil
	}
	if dry {
		change.Preview = string(formatted)
		return change, nil
	}
	return change, replaceFile(target, formatted, mode)
}

func (c hookConfig) render(agent, bin string, data []byte, create bool) ([]byte, bool, error) {
	if c.key == "" {
		if !create && !bytes.Contains(data, []byte(extensionMarker)) {
			return nil, false, errors.New("existing unmanaged extension/plugin file")
		}
		script := []byte(extensionScript(agent, bin))
		return script, !bytes.Equal(data, script), nil
	}
	doc := map[string]any{}
	if !create {
		if !json.Valid(data) {
			return nil, false, errors.New("invalid JSON configuration")
		}
		d := json.NewDecoder(bytes.NewReader(data))
		d.UseNumber()
		if err := d.Decode(&doc); err != nil {
			return nil, false, err
		}
		if doc == nil {
			return nil, false, errors.New("configuration must be an object")
		}
	}
	changed, err := c.merge(doc, agent, commandBin(bin))
	if err != nil {
		return nil, false, err
	}
	formatted, err := json.MarshalIndent(doc, "", "  ")
	return append(formatted, '\n'), changed, err
}
func (c hookConfig) merge(doc map[string]any, agent, bin string) (bool, error) {
	changed := false
	if agent == "cursor" {
		if version, exists := doc["version"]; !exists {
			doc["version"] = 1
			changed = true
		} else if version != json.Number("1") {
			return false, errors.New("unsupported Cursor hook version")
		}
	}
	raw, exists := doc[c.key]
	hooks, ok := raw.(map[string]any)
	if !exists {
		hooks = map[string]any{}
		doc[c.key] = hooks
	} else if !ok {
		return false, fmt.Errorf("%s must be an object", c.key)
	}
	for _, event := range c.events {
		raw, exists := hooks[event]
		entries, ok := raw.([]any)
		if exists && !ok {
			return false, fmt.Errorf("%s must be an array", event)
		}
		phase := eventPhase("", event)
		cmd := bin + " record --adapter " + agent + " --phase " + string(phase)
		flat := agent == "cursor"
		if containsCommand(entries, cmd, c.matcher, flat) {
			continue
		}
		if !flat && upgradeCommandMatcher(entries, cmd, c.matcher) {
			changed = true
			continue
		}
		entry := map[string]any{"command": cmd}
		if !flat {
			entry["type"] = "command"
			entry = map[string]any{"hooks": []any{entry}}
			if c.matcher != "" {
				entry["matcher"] = c.matcher
			}
		}
		hooks[event] = append(entries, entry)
		changed = true
	}
	return changed, nil
}

func upgradeCommandMatcher(entries []any, cmd, matcher string) bool {
	for _, value := range entries {
		entry, _ := value.(map[string]any)
		hooks, _ := entry["hooks"].([]any)
		if len(hooks) != 1 {
			continue
		}
		hook, _ := hooks[0].(map[string]any)
		if hook["command"] != cmd || hook["type"] != "command" {
			continue
		}
		if matcher == "" {
			delete(entry, "matcher")
		} else {
			entry["matcher"] = matcher
		}
		return true
	}
	return false
}

func containsCommand(entries []any, cmd, matcher string, flat bool) bool {
	for _, value := range entries {
		entry, _ := value.(map[string]any)
		if flat {
			if entry["command"] == cmd {
				return true
			}
			continue
		}
		if entry["matcher"] != matcher && !(matcher == "" && entry["matcher"] == nil) {
			continue
		}
		hooks, _ := entry["hooks"].([]any)
		for _, raw := range hooks {
			hook, _ := raw.(map[string]any)
			if hook["command"] == cmd && hook["type"] == "command" {
				return true
			}
		}
	}
	return false
}
func replaceFile(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".lamel-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Chmod(mode)
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
