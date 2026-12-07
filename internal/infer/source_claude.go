package infer

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/arcat0v0/lamel/internal/attribution"
)

type claudeSource struct{}

func (claudeSource) Name() string { return "claude-code" }

func (claudeSource) Load(ctx context.Context, opts LoadOptions) ([]EditEvent, error) {
	if strings.TrimSpace(opts.HomeDir) == "" {
		return nil, nil
	}
	root := filepath.Join(opts.HomeDir, ".claude", "projects")
	if _, err := os.Stat(root); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	repoRoots := normalizeRepoRoots(opts.RepoRoots)
	var events []EditEvent
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		fileEvents, err := parseClaudeSession(path, repoRoots, opts.Since)
		if err != nil {
			return nil
		}
		events = append(events, fileEvents...)
		return nil
	})
	return events, err
}

type claudeRecord struct {
	Type      string `json:"type"`
	CWD       string `json:"cwd"`
	SessionID string `json:"sessionId"`
	Timestamp string `json:"timestamp"`
	Message   struct {
		Model   string            `json:"model"`
		Content []json.RawMessage `json:"content"`
	} `json:"message"`
}

type claudeContentBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
}

type claudeToolInput struct {
	FilePath  string `json:"file_path"`
	Path      string `json:"path"`
	OldString string `json:"old_string"`
	NewString string `json:"new_string"`
	Content   string `json:"content"`
	Edits     []struct {
		OldString string `json:"old_string"`
		NewString string `json:"new_string"`
	} `json:"edits"`
}

type claudePendingEvent struct {
	toolUseID string
	event     EditEvent
}

func parseClaudeSession(path string, repoRoots []string, since time.Time) ([]EditEvent, error) {
	var pending []claudePendingEvent
	failed := make(map[string]bool)
	lastModel := ""
	lastCWD := ""
	sessionID := strings.TrimSuffix(filepath.Base(path), ".jsonl")

	err := forEachJSONLLine(path, func(line []byte) {
		if !bytes.Contains(line, []byte("tool_use")) && !bytes.Contains(line, []byte("tool_result")) && !bytes.Contains(line, []byte(`"model"`)) && !bytes.Contains(line, []byte(`"cwd"`)) {
			return
		}
		var rec claudeRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return
		}
		if rec.CWD != "" {
			lastCWD = rec.CWD
		}
		if rec.SessionID != "" {
			sessionID = rec.SessionID
		}
		if rec.Message.Model != "" {
			lastModel = rec.Message.Model
		}
		if len(rec.Message.Content) == 0 {
			return
		}
		ts := parseTimestamp(rec.Timestamp)
		for _, rawBlock := range rec.Message.Content {
			var block claudeContentBlock
			if err := json.Unmarshal(rawBlock, &block); err != nil {
				continue
			}
			if block.Type == "tool_result" && block.IsError && block.ToolUseID != "" {
				failed[block.ToolUseID] = true
				continue
			}
			if block.Type != "tool_use" {
				continue
			}
			toolName := strings.ToLower(block.Name)
			if toolName != "edit" && toolName != "multiedit" && toolName != "write" {
				continue
			}
			var inp claudeToolInput
			if err := json.Unmarshal(block.Input, &inp); err != nil {
				continue
			}
			rawPath := inp.FilePath
			if rawPath == "" {
				rawPath = inp.Path
			}
			relPath, ok := resolveRepoRelPath(rawPath, lastCWD, repoRoots)
			if !ok {
				continue
			}
			if !since.IsZero() && !ts.IsZero() && ts.Before(since) {
				continue
			}
			model := lastModel
			if model == "" {
				model = "unknown"
			}
			ev := EditEvent{
				Timestamp: ts,
				Path:      relPath,
				RawPath:   rawPath,
				CWD:       lastCWD,
				Actor: attribution.Actor{
					Kind:      attribution.KindAI,
					Agent:     "claude-code",
					Model:     model,
					SessionID: sessionID,
					Timestamp: ts,
					Inferred:  true,
				},
			}
			switch toolName {
			case "write":
				content := inp.Content
				ev.FullContent = &content
			case "edit":
				if inp.OldString != "" || inp.NewString != "" {
					ev.Edits = []attribution.TextEdit{{OldString: inp.OldString, NewString: inp.NewString}}
				}
			case "multiedit":
				for _, ed := range inp.Edits {
					if ed.OldString != "" || ed.NewString != "" {
						ev.Edits = append(ev.Edits, attribution.TextEdit{OldString: ed.OldString, NewString: ed.NewString})
					}
				}
			}
			if ev.FullContent == nil && len(ev.Edits) == 0 {
				continue
			}
			pending = append(pending, claudePendingEvent{toolUseID: block.ID, event: ev})
		}
	})
	if err != nil {
		return nil, err
	}

	out := make([]EditEvent, 0, len(pending))
	for _, p := range pending {
		if p.toolUseID != "" && failed[p.toolUseID] {
			continue
		}
		out = append(out, p.event)
	}
	return out, nil
}
