package adapter

import (
	"bytes"
	"slices"
	"strings"

	"github.com/arcat0v0/lamel/internal/attribution"
)

type toolInput struct {
	FilePath  string `json:"file_path"`
	Path      string
	OldString string `json:"old_string"`
	NewString string `json:"new_string"`
	Edits     []TextEdit
	Input     string
	Patch     string
	Command   string
}

func (t toolInput) textEdits() []TextEdit {
	if len(t.Edits) > 0 {
		return t.Edits
	}
	if t.OldString != "" || t.NewString != "" {
		return []TextEdit{{t.OldString, t.NewString}}
	}
	return nil
}

type toolEvent struct {
	Model      string
	SessionID  string `json:"session_id"`
	ToolUseID  string `json:"tool_use_id"`
	CallID     string `json:"call_id"`
	ToolCallID string `json:"tool_call_id"`
	CWD        string
	Event      string    `json:"hook_event_name"`
	Tool       string    `json:"tool_name"`
	Transcript string    `json:"transcript_path"`
	Input      toolInput `json:"tool_input"`
}

func (p toolEvent) fileEvent(phase Phase, model string, tools ...string) *CheckpointEvent {
	e := &CheckpointEvent{
		Phase:  phase,
		CWD:    p.CWD,
		CallID: first(p.ToolUseID, p.CallID, p.ToolCallID),
		Actor:  attribution.Actor{Model: model, SessionID: p.SessionID},
	}
	e.addFile(p.Input.FilePath, p.Input.textEdits())
	tool := strings.ToLower(strings.TrimSpace(p.Tool))
	switch {
	case slices.Contains(tools, tool):
		e.Skip = len(e.Files) == 0
	case tool != "" && !isReadOnlyTool(tool):
		e.WorkspaceDiff = true
	default:
		e.Skip = true
	}
	return e
}
func parseClaude(in ParseInput) (*CheckpointEvent, error) {
	var p toolEvent
	if err := decode(in.Stdin, &p); err != nil {
		return nil, err
	}
	model := transcriptFallback(p.Model, p.Transcript, in.env("ANTHROPIC_MODEL"), in.env("CLAUDE_MODEL"))
	return p.fileEvent(eventPhase(in.Phase, p.Event), model, "edit", "write", "multiedit"), nil
}
func parseGemini(in ParseInput) (*CheckpointEvent, error) {
	var p toolEvent
	if err := decode(in.Stdin, &p); err != nil {
		return nil, err
	}
	return p.fileEvent(eventPhase(in.Phase, p.Event), transcriptFallback(p.Model, p.Transcript, in.env("GEMINI_MODEL")), "write_file", "replace"), nil
}
func parseCodex(in ParseInput) (*CheckpointEvent, error) {
	var p struct {
		toolEvent
		ThreadID string `json:"thread-id"`
		Response any    `json:"tool_response"`
		Type     string
		FilePath string `json:"file_path"`
		Path     string
		Files    []string
	}
	data := in.Stdin
	if len(bytes.TrimSpace(data)) == 0 && len(in.Args) > 0 {
		data = []byte(in.Args[len(in.Args)-1])
	}
	if err := decode(data, &p); err != nil {
		return nil, err
	}
	model := first(p.Model)
	if model == "" {
		model = first(codexConfigModel(in.HomeDir), in.env("CODEX_MODEL"), in.env("OPENAI_MODEL"))
	}
	e := &CheckpointEvent{
		Phase:  eventPhase(in.Phase, first(p.Event, p.Type)),
		CWD:    p.CWD,
		CallID: first(p.ToolUseID, p.CallID, p.ToolCallID),
		Actor:  attribution.Actor{Model: model, SessionID: first(p.SessionID, p.ThreadID)},
	}
	e.addFile(p.FilePath, nil)
	e.addFile(p.Path, nil)
	for _, path := range p.Files {
		e.addFile(path, nil)
	}
	inputPath := first(p.Input.FilePath, p.Input.Path, p.FilePath, p.Path)
	e.addFile(inputPath, p.Input.textEdits())
	for _, patch := range []string{p.Input.Input, p.Input.Patch, p.Input.Command} {
		e.addPatch(patch)
	}
	if len(e.Files) == 0 {
		tool := strings.TrimSpace(p.Tool)
		if tool != "" && !isReadOnlyTool(tool) {
			e.WorkspaceDiff = true
		}
	}
	if e.Phase == PhasePost {
		switch response := p.Response.(type) {
		case string:
			e.Skip = strings.Contains(response, "Exit code: ") && !strings.HasPrefix(response, "Exit code: 0")
		case map[string]any:
			e.Skip = response["isError"] == true
		}
	}
	return e, nil
}
func (e *CheckpointEvent) addPatch(patch string) {
	for line := range strings.Lines(patch) {
		for _, prefix := range []string{"*** Update File: ", "*** Add File: ", "*** Move to: "} {
			if path, ok := strings.CutPrefix(line, prefix); ok {
				e.addFile(strings.TrimRight(path, "\r\n"), nil)
				break
			}
		}
	}
}
func parseCursor(in ParseInput) (*CheckpointEvent, error) {
	var p struct {
		FilePath     string `json:"file_path"`
		Edits        []TextEdit
		Roots        []string `json:"workspace_roots"`
		Conversation string   `json:"conversation_id"`
		Generation   string   `json:"generation_id"`
		Model        string
		CWD          string
	}
	if err := decode(in.Stdin, &p); err != nil {
		return nil, err
	}
	e := &CheckpointEvent{Phase: PhasePost, CWD: p.CWD, WorkspaceRoots: p.Roots, Actor: attribution.Actor{Model: first(p.Model, in.env("CURSOR_MODEL")), SessionID: first(p.Conversation, p.Generation)}}
	e.addFile(p.FilePath, p.Edits)
	return e, nil
}

type replacement struct {
	Target      string
	Replacement string
}

func parseAntigravity(in ParseInput) (*CheckpointEvent, error) {
	var p struct {
		ConversationID string   `json:"conversationId"`
		WorkspacePaths []string `json:"workspacePaths"`
		ModelName      string   `json:"modelName"`
		LastUserInput  string   `json:"lastUserInput"`
		Event          string   `json:"hookEventName"`
		CWD            string
		Error          string
		ToolCallID     string `json:"toolCallId"`
		ToolCall       struct {
			ID   string
			Name string
			Args struct {
				Path       string
				TargetFile string
				replacement
				Edits []replacement
			}
		} `json:"toolCall"`
	}
	if err := decode(in.Stdin, &p); err != nil {
		return nil, err
	}
	summary := []rune(p.LastUserInput)
	e := &CheckpointEvent{
		Phase:          eventPhase(in.Phase, p.Event),
		CWD:            p.CWD,
		CallID:         first(p.ToolCall.ID, p.ToolCallID),
		WorkspaceRoots: p.WorkspacePaths,
		Actor:          attribution.Actor{SessionID: p.ConversationID, Model: first(p.ModelName, in.env("ANTIGRAVITY_MODEL")), Summary: string(summary[:min(200, len(summary))])},
	}
	args := p.ToolCall.Args
	var edits []TextEdit
	for _, edit := range args.Edits {
		edits = append(edits, TextEdit{edit.Target, edit.Replacement})
	}
	if len(edits) == 0 && (args.Target != "" || args.Replacement != "") {
		edits = []TextEdit{{args.Target, args.Replacement}}
	}
	e.addFile(first(args.Path, args.TargetFile), edits)
	tool := strings.ToLower(strings.TrimSpace(p.ToolCall.Name))
	switch {
	case slices.Contains([]string{"write_file", "edit_file", "replace_file_content", "multi_replace_file_content"}, tool):
		e.Skip = len(e.Files) == 0
	case tool != "" && !isReadOnlyTool(tool):
		e.WorkspaceDiff = true
	default:
		e.Skip = true
	}
	if e.Phase == PhasePost && p.Error != "" {
		e.Skip = true
	}
	return e, nil
}
