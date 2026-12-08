package adapter

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/arcat0v0/lamel/internal/attribution"
)

type Phase string

const (
	PhasePre  Phase = "pre"
	PhasePost Phase = "post"
)

type TextEdit struct {
	OldString string `json:"old_string"`
	NewString string `json:"new_string"`
}
type FileEdit struct {
	Path  string
	Edits []TextEdit
}
type CheckpointEvent struct {
	Phase          Phase
	Adapter        string
	Files          []FileEdit
	WorkspaceDiff  bool
	CallID         string
	WorkspaceRoots []string
	CWD            string
	Actor          attribution.Actor
	Skip           bool
	StdoutPayload  []byte
}
type GenericOptions struct {
	Kind          string
	Agent         string
	Model         string
	File          string
	Files         []string
	OperatorName  string
	OperatorEmail string
	SessionID     string
	TaskID        string
	Summary       string
	Phase         Phase
}
type ParseInput struct {
	Phase        Phase
	Stdin        []byte
	Args         []string
	Env          map[string]string
	HomeDir      string
	Now          time.Time
	GenericFlags *GenericOptions
}
type Adapter interface {
	Name() string
	Parse(ParseInput) (*CheckpointEvent, error)
	DefaultStdout(Phase) []byte
}
type protocol struct {
	name  string
	parse func(ParseInput) (*CheckpointEvent, error)
}

func (p protocol) Name() string { return p.name }
func (p protocol) DefaultStdout(phase Phase) []byte {
	switch {
	case p.name == "generic":
		return nil
	case p.name == "antigravity" && phase == PhasePre:
		return []byte("{\"decision\":\"allow\"}\n")
	default:
		return []byte("{}\n")
	}
}
func (p protocol) Parse(in ParseInput) (*CheckpointEvent, error) {
	event, err := p.parse(in)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p.name, err)
	}
	if event.Phase != PhasePre && event.Phase != PhasePost {
		return nil, fmt.Errorf("invalid phase %q", event.Phase)
	}
	event.Adapter = p.name
	event.StdoutPayload = p.DefaultStdout(event.Phase)
	event.Actor.Timestamp = in.Now
	if p.name != "generic" {
		event.Actor.Kind = attribution.KindAI
		event.Actor.Agent = p.name
		if event.Phase == PhasePost && (event.Actor.Model == "" || (len(event.Files) == 0 && !event.WorkspaceDiff)) {
			event.Skip = true
		}
	}
	return event, nil
}

type Registry struct{ adapters map[string]Adapter }

func NewRegistry() *Registry {
	r := &Registry{make(map[string]Adapter)}
	for _, p := range []protocol{{"claude-code", parseClaude}, {"codex-cli", parseCodex}, {"cursor", parseCursor}, {"gemini-cli", parseGemini}, {"antigravity", parseAntigravity}, {"generic", parseGeneric}, extensionProtocol("omp"), extensionProtocol("pi"), extensionProtocol("opencode")} {
		r.adapters[p.name] = p
	}
	return r
}
func (r *Registry) Get(name string) (Adapter, bool) { a, ok := r.adapters[name]; return a, ok }
func (r *Registry) Names() []string                 { return slices.Sorted(maps.Keys(r.adapters)) }
func (in ParseInput) env(key string) string {
	if in.Env != nil {
		return in.Env[key]
	}
	return os.Getenv(key)
}
func first(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
func eventPhase(phase Phase, event string) Phase {
	if phase != "" {
		return phase
	}
	if event == "PreToolUse" || event == "BeforeTool" {
		return PhasePre
	}
	return PhasePost
}

var readOnlyTools = map[string]bool{
	"read": true, "read_file": true, "view": true, "view_file": true,
	"view_file_outline": true, "view_code_item": true, "view_file_content": true,
	"grep": true, "grep_search": true, "ripgrep": true, "search": true, "search_files": true,
	"glob": true, "find": true, "find_by_name": true, "find_files": true,
	"ls": true, "list_dir": true, "list_directory": true, "list_files": true,
	"webfetch": true, "web_fetch": true, "websearch": true, "web_search": true,
	"search_web": true, "read_url_content": true, "fetch_url": true,
	"todoread": true, "todowrite": true, "todo_read": true, "todo_write": true,
	"askuserquestion": true, "ask_question": true, "question": true,
	"task": true, "agent": true, "subagent": true,
	"invoke_subagent": true, "define_subagent": true, "manage_subagents": true,
	"send_message": true, "update_steps": true, "manage_task": true,
	"schedule": true, "swarm": true, "read_terminal": true, "command_status": true,
	"notebookread": true, "list_resources": true, "read_resource": true,
}

func isReadOnlyTool(name string) bool {
	return readOnlyTools[strings.ToLower(strings.TrimSpace(name))]
}
func decode(data []byte, v any) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return errors.New("expected a JSON object")
	}
	return json.Unmarshal(data, v)
}
func (e *CheckpointEvent) addFile(path string, edits []TextEdit) {
	if strings.TrimSpace(path) == "" {
		return
	}
	for i := range e.Files {
		if e.Files[i].Path == path {
			if len(edits) > 0 {
				e.Files[i].Edits = edits
			}
			return
		}
	}
	e.Files = append(e.Files, FileEdit{path, edits})
}
