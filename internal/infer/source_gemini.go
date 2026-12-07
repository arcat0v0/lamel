package infer

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/arcat0v0/lamel/internal/attribution"
)

type geminiSource struct{}

func (geminiSource) Name() string { return "gemini-cli" }

func (geminiSource) Load(ctx context.Context, opts LoadOptions) ([]EditEvent, error) {
	if strings.TrimSpace(opts.HomeDir) == "" {
		return nil, nil
	}
	root := filepath.Join(opts.HomeDir, ".gemini", "tmp")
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
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}
		if filepath.Base(filepath.Dir(path)) != "chats" {
			return nil
		}
		projectDir := filepath.Dir(filepath.Dir(path))
		cwd := readProjectRootHint(projectDir)
		fileEvents, err := parseGeminiSession(path, cwd, repoRoots, opts.Since)
		if err != nil {
			return nil
		}
		events = append(events, fileEvents...)
		return nil
	})
	return events, err
}

func readProjectRootHint(projectDir string) string {
	for _, name := range []string{".project_root", "project_root"} {
		if data, err := os.ReadFile(filepath.Join(projectDir, name)); err == nil {
			if s := strings.TrimSpace(string(data)); s != "" {
				return s
			}
		}
	}
	return ""
}

func parseGeminiSession(path, cwd string, repoRoots []string, since time.Time) ([]EditEvent, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var session struct {
		SessionID string `json:"sessionId"`
		CWD       string `json:"cwd"`
		Messages  []struct {
			Model     string `json:"model"`
			Timestamp string `json:"timestamp"`
			ToolCalls []struct {
				Name      string          `json:"name"`
				Status    string          `json:"status"`
				Timestamp string          `json:"timestamp"`
				Args      json.RawMessage `json:"args"`
			} `json:"toolCalls"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(data, &session); err != nil {
		return nil, err
	}
	if session.CWD != "" {
		cwd = session.CWD
	}
	sessionID := session.SessionID
	if sessionID == "" {
		sessionID = strings.TrimSuffix(filepath.Base(path), ".json")
	}

	var events []EditEvent
	lastModel := ""
	for _, msg := range session.Messages {
		if msg.Model != "" {
			lastModel = msg.Model
		}
		msgTS := parseTimestamp(msg.Timestamp)
		for _, tc := range msg.ToolCalls {
			status := strings.ToLower(strings.TrimSpace(tc.Status))
			if status == "error" || status == "cancelled" || status == "failed" {
				continue
			}
			tool := strings.ToLower(strings.TrimSpace(tc.Name))
			if tool != "write_file" && tool != "replace" && tool != "edit" && tool != "edit_file" {
				continue
			}
			var args struct {
				FilePath  string `json:"file_path"`
				Path      string `json:"path"`
				Content   string `json:"content"`
				OldString string `json:"old_string"`
				NewString string `json:"new_string"`
			}
			if json.Unmarshal(tc.Args, &args) != nil {
				continue
			}
			rawPath := firstNonEmpty(args.FilePath, args.Path)
			rel, ok := resolveRepoRelPath(rawPath, cwd, repoRoots)
			if !ok {
				continue
			}
			ts := parseTimestamp(tc.Timestamp)
			if ts.IsZero() {
				ts = msgTS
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
				Path:      rel,
				RawPath:   rawPath,
				CWD:       cwd,
				Actor: attribution.Actor{
					Kind:      attribution.KindAI,
					Agent:     "gemini-cli",
					Model:     model,
					SessionID: sessionID,
					Timestamp: ts,
					Inferred:  true,
				},
			}
			if tool == "write_file" {
				c := args.Content
				ev.FullContent = &c
			} else if args.OldString != "" || args.NewString != "" {
				ev.Edits = []attribution.TextEdit{{OldString: args.OldString, NewString: args.NewString}}
			} else {
				continue
			}
			events = append(events, ev)
		}
	}
	return events, nil
}
