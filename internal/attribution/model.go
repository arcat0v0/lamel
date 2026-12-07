package attribution

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const SchemaVersion = 1

type Kind string

const (
	KindAI      Kind = "ai"
	KindHuman   Kind = "human"
	KindUnknown Kind = "unknown"
)

type Operator struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
}

type Actor struct {
	Kind      Kind      `json:"kind"`
	Agent     string    `json:"agent,omitempty"`
	Model     string    `json:"model,omitempty"`
	Operator  *Operator `json:"operator,omitempty"`
	SessionID string    `json:"session_id,omitempty"`
	TaskID    string    `json:"task_id,omitempty"`
	Summary   string    `json:"summary,omitempty"`
	Timestamp time.Time `json:"ts,omitzero"`
	Inferred  bool      `json:"inferred,omitempty"`
}

func (a Actor) Validate() error {
	switch a.Kind {
	case KindAI:
		if strings.TrimSpace(a.Agent) == "" {
			return errors.New("ai actor requires non-empty agent")
		}
		if strings.TrimSpace(a.Model) == "" {
			return errors.New("ai actor requires non-empty model")
		}
		return nil
	case KindHuman, KindUnknown:
		return nil
	default:
		return fmt.Errorf("invalid actor kind %q", a.Kind)
	}
}

func (a Actor) CanonicalKey() string {
	var opName, opEmail string
	if a.Operator != nil {
		opName = a.Operator.Name
		opEmail = a.Operator.Email
	}
	var ts string
	if !a.Timestamp.IsZero() {
		ts = a.Timestamp.UTC().Format(time.RFC3339Nano)
	}
	var inferred string
	if a.Inferred {
		inferred = "1"
	}
	return strings.Join([]string{
		string(a.Kind),
		a.Agent,
		a.Model,
		opName,
		opEmail,
		a.SessionID,
		a.TaskID,
		a.Summary,
		ts,
		inferred,
	}, "\x00")
}

type Span struct {
	Start   int      `json:"s"`
	End     int      `json:"e"`
	ActorID string   `json:"a,omitempty"`
	Stack   []string `json:"stack,omitempty"`
}

func (s Span) EffectiveStack() []string {
	if len(s.Stack) > 0 {
		return s.Stack
	}
	if s.ActorID != "" {
		return []string{s.ActorID}
	}
	return nil
}

func (s Span) EffectiveActorID() string {
	if len(s.Stack) > 0 {
		return s.Stack[len(s.Stack)-1]
	}
	return s.ActorID
}

func (s Span) Validate(actors map[string]Actor) error {
	if s.Start < 1 || s.End < s.Start {
		return fmt.Errorf("invalid span range [%d, %d]", s.Start, s.End)
	}
	if s.ActorID != "" && len(s.Stack) > 0 {
		return fmt.Errorf("span [%d, %d] cannot set both actor and stack", s.Start, s.End)
	}
	stack := s.EffectiveStack()
	if len(stack) == 0 {
		return fmt.Errorf("span [%d, %d] has no actor", s.Start, s.End)
	}
	for _, id := range stack {
		if _, ok := actors[id]; !ok {
			return fmt.Errorf("span [%d, %d] references unknown actor %q", s.Start, s.End, id)
		}
	}
	return nil
}

type FileAttribution struct {
	All      string   `json:"all,omitempty"`
	AllStack []string `json:"all_stack,omitempty"`
	Spans    []Span   `json:"spans,omitempty"`
}

func (f FileAttribution) IsEmpty() bool {
	return f.All == "" && len(f.AllStack) == 0 && len(f.Spans) == 0
}

func (f FileAttribution) Validate(actors map[string]Actor) error {
	modes := 0
	if f.All != "" {
		modes++
		if _, ok := actors[f.All]; !ok {
			return fmt.Errorf("file attribution references unknown actor %q", f.All)
		}
	}
	if len(f.AllStack) > 0 {
		modes++
		for _, id := range f.AllStack {
			if _, ok := actors[id]; !ok {
				return fmt.Errorf("file attribution stack references unknown actor %q", id)
			}
		}
	}
	if len(f.Spans) > 0 {
		modes++
		prevEnd := 0
		for _, sp := range f.Spans {
			if err := sp.Validate(actors); err != nil {
				return err
			}
			if sp.Start <= prevEnd {
				return fmt.Errorf("overlapping or unsorted span [%d, %d] after line %d", sp.Start, sp.End, prevEnd)
			}
			prevEnd = sp.End
		}
	}
	if modes > 1 {
		return errors.New("file attribution must use only one of all, all_stack, or spans")
	}
	return nil
}

func normalizeStack(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, id := range raw {
		if id == "" {
			continue
		}
		if len(out) > 0 && out[len(out)-1] == id {
			continue
		}
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func BuildFileAttribution(lineStacks [][]string) FileAttribution {
	if len(lineStacks) == 0 {
		return FileAttribution{}
	}

	normalized := make([][]string, len(lineStacks))
	allUniform := true
	var first []string
	for i, raw := range lineStacks {
		stack := normalizeStack(raw)
		normalized[i] = stack
		if i == 0 {
			first = stack
			if len(first) == 0 {
				allUniform = false
			}
			continue
		}
		if allUniform && !slices.Equal(first, stack) {
			allUniform = false
		}
	}

	if allUniform && len(first) > 0 {
		if len(first) == 1 {
			return FileAttribution{All: first[0]}
		}
		return FileAttribution{AllStack: first}
	}

	var spans []Span
	var currentStack []string
	currentStart := 0

	flush := func(end int) {
		if len(currentStack) == 0 {
			return
		}
		sp := Span{Start: currentStart, End: end}
		if len(currentStack) == 1 {
			sp.ActorID = currentStack[0]
		} else {
			sp.Stack = slices.Clone(currentStack)
		}
		spans = append(spans, sp)
		currentStack = nil
		currentStart = 0
	}

	for i, stack := range normalized {
		lineNum := i + 1
		if len(stack) == 0 {
			flush(lineNum - 1)
			continue
		}
		if len(currentStack) == 0 {
			currentStart = lineNum
			currentStack = stack
			continue
		}
		if slices.Equal(currentStack, stack) {
			continue
		}
		flush(lineNum - 1)
		currentStart = lineNum
		currentStack = stack
	}
	flush(len(normalized))

	if len(spans) == 0 {
		return FileAttribution{}
	}
	return FileAttribution{Spans: spans}
}

type NoteDoc struct {
	Version int                        `json:"v"`
	Actors  map[string]Actor           `json:"actors"`
	Files   map[string]FileAttribution `json:"files"`
}

func NewNoteDoc() *NoteDoc {
	return &NoteDoc{
		Version: SchemaVersion,
		Actors:  make(map[string]Actor),
		Files:   make(map[string]FileAttribution),
	}
}

func (d *NoteDoc) PutActor(actor Actor) string {
	if d.Actors == nil {
		d.Actors = make(map[string]Actor)
	}
	targetKey := actor.CanonicalKey()
	ids := make([]string, 0, len(d.Actors))
	for id := range d.Actors {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	maxNum := 0
	for _, id := range ids {
		if d.Actors[id].CanonicalKey() == targetKey {
			return id
		}
		if strings.HasPrefix(id, "a") {
			if n, err := strconv.Atoi(id[1:]); err == nil && n > maxNum {
				maxNum = n
			}
		}
	}
	newID := "a" + strconv.Itoa(maxNum+1)
	d.Actors[newID] = actor
	return newID
}

func (d *NoteDoc) Validate() error {
	if d == nil {
		return errors.New("note document is nil")
	}
	if d.Version != SchemaVersion {
		return fmt.Errorf("unsupported schema version %d", d.Version)
	}
	for id, actor := range d.Actors {
		if strings.TrimSpace(id) == "" {
			return errors.New("actor id cannot be empty")
		}
		if err := actor.Validate(); err != nil {
			return fmt.Errorf("actor %q: %w", id, err)
		}
	}
	for path, fa := range d.Files {
		if strings.TrimSpace(path) == "" {
			return errors.New("file path cannot be empty")
		}
		if err := fa.Validate(d.Actors); err != nil {
			return fmt.Errorf("file %q: %w", path, err)
		}
	}
	return nil
}

func (d *NoteDoc) EncodeJSON() ([]byte, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(d)
}

func DecodeJSON(raw []byte) (*NoteDoc, error) {
	var doc NoteDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if doc.Actors == nil {
		doc.Actors = make(map[string]Actor)
	}
	if doc.Files == nil {
		doc.Files = make(map[string]FileAttribution)
	}
	if err := doc.Validate(); err != nil {
		return nil, err
	}
	return &doc, nil
}
