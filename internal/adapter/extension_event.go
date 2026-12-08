package adapter

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

type fields map[string]any

func (f fields) text(keys ...string) string {
	for _, key := range keys {
		if s, ok := f[key].(string); ok && first(s) != "" {
			return s
		}
	}
	return ""
}

func (f fields) object(keys ...string) fields {
	for _, key := range keys {
		if m, ok := f[key].(map[string]any); ok {
			return m
		}
	}
	return nil
}

func (f fields) strings(key string) []string {
	values, _ := f[key].([]any)
	var result []string
	for _, value := range values {
		if s, ok := value.(string); ok {
			result = append(result, s)
		}
	}
	return result
}

func (f fields) failed() bool {
	for _, key := range []string{"is_error", "isError", "error"} {
		switch v := f[key].(type) {
		case bool:
			if v {
				return true
			}
		case string:
			if v != "" {
				return true
			}
		case float64:
			if v != 0 {
				return true
			}
		case map[string]any:
			if len(v) > 0 {
				return true
			}
		case []any:
			if len(v) > 0 {
				return true
			}
		}
	}
	return false
}

func (f fields) edit() (TextEdit, bool) {
	for _, keys := range [][2]string{{"old_string", "new_string"}, {"oldString", "newString"}, {"old_text", "new_text"}, {"oldText", "newText"}} {
		old, hasOld := f[keys[0]].(string)
		replacement, hasNew := f[keys[1]].(string)
		if hasOld && hasNew {
			return TextEdit{old, replacement}, true
		}
	}
	return TextEdit{}, false
}

func (f fields) edits() []TextEdit {
	var edits []TextEdit
	items, _ := f["edits"].([]any)
	for _, item := range items {
		entry, _ := item.(map[string]any)
		if edit, ok := fields(entry).edit(); ok {
			edits = append(edits, edit)
		}
	}
	if len(edits) == 0 {
		if edit, ok := f.edit(); ok {
			edits = append(edits, edit)
		}
	}
	return edits
}

func (f fields) collectFiles(e *CheckpointEvent) {
	e.addFile(f.text("file_path", "filePath", "filepath", "path", "target_file"), nil)
	for _, key := range []string{"files", "paths"} {
		values, _ := f[key].([]any)
		for _, v := range values {
			switch value := v.(type) {
			case string:
				e.addFile(value, nil)
			case map[string]any:
				e.addFile(fields(value).text("filePath", "filepath", "file_path", "path", "file", "relativePath"), nil)
			}
		}
	}
	for _, key := range []string{"patch", "input", "patchText"} {
		e.addPatch(f.text(key))
	}
}

func extensionProtocol(name string) protocol {
	return protocol{name, func(in ParseInput) (*CheckpointEvent, error) {
		var p fields
		if err := decode(in.Stdin, &p); err != nil {
			return nil, err
		}
		phase := in.Phase
		if phase == "" {
			phase = PhasePost
			switch p.text("hook_event_name", "event") {
			case "tool_call", "tool_execution_start":
				if name != "opencode" {
					phase = PhasePre
				}
			case "tool.execute.before":
				if name == "opencode" {
					phase = PhasePre
				}
			}
		}
		e := &CheckpointEvent{
			Phase:          phase,
			CWD:            p.text("cwd"),
			CallID:         p.text("tool_call_id", "toolCallId", "call_id", "callID", "id"),
			WorkspaceRoots: p.strings("workspace_roots"),
		}
		if e.WorkspaceRoots == nil {
			e.WorkspaceRoots = p.strings("workspaceRoots")
		}
		e.Actor.SessionID = p.text("session_id", "sessionId", "sessionID")
		model := p.object("model")
		e.Actor.Model = first(p.text("model"), qualifiedModel(model.text("providerID", "provider"), model.text("modelID", "id")))
		if e.Actor.Model == "" {
			e.Actor.Model = first(extensionConfigModel(name, in.HomeDir), in.env(strings.ToUpper(name)+"_MODEL"))
		}
		input := p.object("tool_input", "input", "args")
		input.collectFiles(e)
		tool := p.text("tool_name", "toolName")
		if name == "opencode" {
			tool = p.text("tool_name", "tool")
			p.object("metadata").collectFiles(e)
		}
		if path := input.text("file_path", "filePath", "filepath", "path", "target_file"); path != "" {
			e.addFile(path, input.edits())
		} else if len(e.Files) == 1 {
			e.Files[0].Edits = input.edits()
		}
		lowerTool := strings.ToLower(strings.TrimSpace(tool))
		switch lowerTool {
		case "write", "edit", "patch", "apply_patch", "multiedit":
			e.Skip = len(e.Files) == 0
		case "hashline_edit":
			e.Skip = name != "omp" || len(e.Files) == 0
		case "ast_edit":
			e.Skip = name == "opencode" || len(e.Files) == 0
		default:
			if lowerTool == "" || isReadOnlyTool(lowerTool) {
				e.Skip = true
			} else if len(e.Files) == 0 {
				e.WorkspaceDiff = true
			}
		}
		e.Skip = e.Skip || phase == PhasePost && p.failed()
		return e, nil
	}}
}

func qualifiedModel(provider, id string) string {
	if provider != "" && id != "" {
		return provider + "/" + id
	}
	return id
}

func extensionConfigModel(name, home string) string {
	if home == "" {
		return ""
	}
	var path string
	switch name {
	case "pi":
		path = ".pi/agent/settings.json"
	case "omp":
		path = ".omp/agent/config.yml"
	case "opencode":
		path = ".config/opencode/opencode.json"
	}
	data, err := os.ReadFile(filepath.Join(home, path))
	if err != nil {
		return ""
	}
	if name == "omp" {
		return ompConfigModel(string(data))
	}
	var config struct{ DefaultProvider, DefaultModel, Model string }
	if json.Unmarshal(data, &config) != nil {
		return ""
	}
	if name == "pi" {
		return first(qualifiedModel(config.DefaultProvider, config.DefaultModel), config.Model)
	}
	return config.Model
}

func ompConfigModel(data string) string {
	fallback := ""
	inRoles := false
	childIndent := 0
	for line := range strings.Lines(data) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		key, raw, _ := strings.Cut(trimmed, ":")
		value := strings.TrimSpace(raw)
		if len(value) > 0 && (value[0] == '\'' || value[0] == '"') {
			if end := strings.IndexByte(value[1:], value[0]); end >= 0 {
				value = value[1 : end+1]
			}
		} else if idx := strings.Index(value, " #"); idx >= 0 {
			value = strings.TrimSpace(value[:idx])
		} else if strings.HasPrefix(value, "#") {
			value = ""
		}
		if indent == 0 {
			inRoles = key == "modelRoles" && value == ""
			childIndent = 0
			if key == "model" {
				fallback = value
			}
		} else if inRoles {
			if childIndent == 0 {
				childIndent = indent
			}
			if indent == childIndent && key == "default" && value != "" {
				return value
			}
		}
	}
	return fallback
}
