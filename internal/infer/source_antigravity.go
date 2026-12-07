package infer

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/arcat0v0/lamel/internal/attribution"
)

type antigravitySource struct{}

func (antigravitySource) Name() string { return "antigravity" }

func (antigravitySource) Load(ctx context.Context, opts LoadOptions) ([]EditEvent, error) {
	if strings.TrimSpace(opts.HomeDir) == "" {
		return nil, nil
	}
	roots := []string{
		filepath.Join(opts.HomeDir, ".gemini", "antigravity-cli", "brain"),
		filepath.Join(opts.HomeDir, ".gemini", "antigravity", "brain"),
	}
	repoRoots := normalizeRepoRoots(opts.RepoRoots)
	var events []EditEvent

	for _, brainRoot := range roots {
		entries, err := os.ReadDir(brainRoot)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				return events, ctx.Err()
			}
			if !entry.IsDir() {
				continue
			}
			sessionID := entry.Name()
			logsDir := filepath.Join(brainRoot, sessionID, ".system_generated", "logs")
			transcriptPath := filepath.Join(logsDir, "transcript_full.jsonl")
			if _, err := os.Stat(transcriptPath); err != nil {
				transcriptPath = filepath.Join(logsDir, "transcript.jsonl")
				if _, err := os.Stat(transcriptPath); err != nil {
					continue
				}
			}
			fileEvents, err := parseAntigravityTranscript(transcriptPath, sessionID, repoRoots, opts.Since)
			if err != nil {
				continue
			}
			events = append(events, fileEvents...)
		}
	}
	return events, nil
}

type agyRecord struct {
	Type      string `json:"type"`
	Model     string `json:"model"`
	CreatedAt string `json:"created_at"`
	Status    string `json:"status"`
	ToolCalls []struct {
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	} `json:"tool_calls"`
}

func lineHasAgyEditTool(line []byte) bool {
	if !bytes.Contains(line, []byte("tool_calls")) {
		return false
	}
	for _, needle := range [][]byte{
		[]byte("write_file"),
		[]byte("edit_file"),
		[]byte("replace_file_content"),
		[]byte("multi_replace_file_content"),
		[]byte("write_to_file"),
	} {
		if bytes.Contains(line, needle) {
			return true
		}
	}
	return false
}

func parseAntigravityTranscript(path, sessionID string, repoRoots []string, since time.Time) ([]EditEvent, error) {
	var events []EditEvent
	lastModel := ""

	err := forEachJSONLLine(path, func(line []byte) {
		if !lineHasAgyEditTool(line) {
			return
		}
		var rec agyRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return
		}
		if rec.Model != "" {
			lastModel = rec.Model
		}
		if len(rec.ToolCalls) == 0 {
			return
		}
		ts := parseTimestamp(rec.CreatedAt)
		if !since.IsZero() && !ts.IsZero() && ts.Before(since) {
			return
		}
		model := lastModel
		if model == "" {
			model = "unknown"
		}
		actor := attribution.Actor{
			Kind:      attribution.KindAI,
			Agent:     "antigravity",
			Model:     model,
			SessionID: sessionID,
			Timestamp: ts,
			Inferred:  true,
		}

		for _, tc := range rec.ToolCalls {
			tool := strings.ToLower(strings.TrimSpace(tc.Name))
			switch tool {
			case "write_file", "write_to_file":
				var args struct {
					Path        string `json:"Path"`
					PathLower   string `json:"path"`
					TargetFile  string `json:"TargetFile"`
					Content     string `json:"Content"`
					ContentLow  string `json:"content"`
					CodeContent string `json:"CodeContent"`
					Append      bool   `json:"Append"`
				}
				if json.Unmarshal(tc.Args, &args) != nil {
					continue
				}
				rawPath := firstNonEmpty(args.Path, args.TargetFile, args.PathLower)
				rel, ok := resolveRepoRelPath(rawPath, "", repoRoots)
				if !ok {
					continue
				}
				content := firstNonEmpty(args.Content, args.CodeContent, args.ContentLow)
				ev := EditEvent{Timestamp: ts, Actor: actor, Path: rel, RawPath: rawPath}
				if args.Append {
					ev.Edits = []attribution.TextEdit{{OldString: "", NewString: content}}
				} else {
					c := content
					ev.FullContent = &c
				}
				events = append(events, ev)

			case "edit_file":
				var args struct {
					Path        string `json:"Path"`
					PathLower   string `json:"path"`
					Target      string `json:"Target"`
					Replacement string `json:"Replacement"`
					Edits       []struct {
						Target      string `json:"Target"`
						Replacement string `json:"Replacement"`
					} `json:"Edits"`
				}
				if json.Unmarshal(tc.Args, &args) != nil {
					continue
				}
				rawPath := firstNonEmpty(args.Path, args.PathLower)
				rel, ok := resolveRepoRelPath(rawPath, "", repoRoots)
				if !ok {
					continue
				}
				var edits []attribution.TextEdit
				for _, ed := range args.Edits {
					if ed.Target != "" || ed.Replacement != "" {
						edits = append(edits, attribution.TextEdit{OldString: ed.Target, NewString: ed.Replacement})
					}
				}
				if len(edits) == 0 && (args.Target != "" || args.Replacement != "") {
					edits = append(edits, attribution.TextEdit{OldString: args.Target, NewString: args.Replacement})
				}
				if len(edits) > 0 {
					events = append(events, EditEvent{Timestamp: ts, Actor: actor, Path: rel, RawPath: rawPath, Edits: edits})
				}

			case "replace_file_content":
				var args struct {
					TargetFile         string `json:"TargetFile"`
					Path               string `json:"Path"`
					TargetContent      string `json:"TargetContent"`
					ReplacementContent string `json:"ReplacementContent"`
				}
				if json.Unmarshal(tc.Args, &args) != nil {
					continue
				}
				rawPath := firstNonEmpty(args.TargetFile, args.Path)
				rel, ok := resolveRepoRelPath(rawPath, "", repoRoots)
				if !ok {
					continue
				}
				if args.TargetContent != "" || args.ReplacementContent != "" {
					events = append(events, EditEvent{
						Timestamp: ts,
						Actor:     actor,
						Path:      rel,
						RawPath:   rawPath,
						Edits:     []attribution.TextEdit{{OldString: args.TargetContent, NewString: args.ReplacementContent}},
					})
				}

			case "multi_replace_file_content":
				var args struct {
					TargetFile        string `json:"TargetFile"`
					Path              string `json:"Path"`
					ReplacementChunks []struct {
						TargetContent      string `json:"TargetContent"`
						ReplacementContent string `json:"ReplacementContent"`
					} `json:"ReplacementChunks"`
				}
				if json.Unmarshal(tc.Args, &args) != nil {
					continue
				}
				rawPath := firstNonEmpty(args.TargetFile, args.Path)
				rel, ok := resolveRepoRelPath(rawPath, "", repoRoots)
				if !ok {
					continue
				}
				var edits []attribution.TextEdit
				for _, ch := range args.ReplacementChunks {
					if ch.TargetContent != "" || ch.ReplacementContent != "" {
						edits = append(edits, attribution.TextEdit{OldString: ch.TargetContent, NewString: ch.ReplacementContent})
					}
				}
				if len(edits) > 0 {
					events = append(events, EditEvent{Timestamp: ts, Actor: actor, Path: rel, RawPath: rawPath, Edits: edits})
				}
			}
		}
	})
	return events, err
}
