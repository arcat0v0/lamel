package adapter

import (
	"bytes"
	"errors"

	"github.com/arcat0v0/lamel/internal/attribution"
)

func parseGeneric(in ParseInput) (*CheckpointEvent, error) {
	var p struct {
		Kind      string
		Agent     string
		Model     string
		File      string
		Files     []string
		Edits     []TextEdit
		Operator  attribution.Operator
		SessionID string `json:"session_id"`
		TaskID    string `json:"task_id"`
		Summary   string
		Phase     Phase
	}
	if len(bytes.TrimSpace(in.Stdin)) > 0 {
		if err := decode(in.Stdin, &p); err != nil {
			return nil, err
		}
	}
	var f GenericOptions
	if in.GenericFlags != nil {
		f = *in.GenericFlags
	}
	actor := attribution.Actor{
		Kind: attribution.Kind(first(f.Kind, p.Kind)), Agent: first(f.Agent, p.Agent), Model: first(f.Model, p.Model),
		SessionID: first(f.SessionID, p.SessionID), TaskID: first(f.TaskID, p.TaskID), Summary: first(f.Summary, p.Summary),
	}
	op := attribution.Operator{Name: first(f.OperatorName, p.Operator.Name), Email: first(f.OperatorEmail, p.Operator.Email)}
	if op != (attribution.Operator{}) {
		actor.Operator = &op
	}
	if err := actor.Validate(); err != nil {
		return nil, err
	}
	e := &CheckpointEvent{Actor: actor, Phase: Phase(first(string(in.Phase), string(f.Phase), string(p.Phase), string(PhasePost)))}
	e.addFile(first(f.File, p.File), p.Edits)
	paths := p.Files
	if f.Files != nil {
		paths = f.Files
	}
	for _, path := range paths {
		var edits []TextEdit
		if len(paths) == 1 && len(e.Files) == 0 {
			edits = p.Edits
		}
		e.addFile(path, edits)
	}
	if len(e.Files) == 0 {
		return nil, errors.New("at least one file path is required")
	}
	return e, nil
}
