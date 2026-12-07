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

type opencodeSource struct{}

func (opencodeSource) Name() string { return "opencode" }

func (opencodeSource) Load(ctx context.Context, opts LoadOptions) ([]EditEvent, error) {
	if strings.TrimSpace(opts.HomeDir) == "" {
		return nil, nil
	}
	storageRoot := filepath.Join(opts.HomeDir, ".local", "share", "opencode", "storage")
	if _, err := os.Stat(storageRoot); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	repoRoots := normalizeRepoRoots(opts.RepoRoots)

	// 1. Load sessions to map sessionID -> directory.
	sessionDirs := make(map[string]string)
	sessionRoot := filepath.Join(storageRoot, "session")
	_ = filepath.WalkDir(sessionRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		var s struct {
			ID        string `json:"id"`
			Directory string `json:"directory"`
		}
		if json.Unmarshal(data, &s) == nil && s.ID != "" {
			sessionDirs[s.ID] = s.Directory
		}
		return nil
	})

	// 2. Load messages to map messageID -> (sessionID, model, created).
	type msgMeta struct {
		sessionID string
		model     string
		created   time.Time
	}
	messages := make(map[string]msgMeta)
	msgRoot := filepath.Join(storageRoot, "message")
	_ = filepath.WalkDir(msgRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil || ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		var m struct {
			ID        string `json:"id"`
			SessionID string `json:"sessionID"`
			ModelID   string `json:"modelID"`
			Model     struct {
				ModelID string `json:"modelID"`
			} `json:"model"`
			Time struct {
				Created int64 `json:"created"`
			} `json:"time"`
		}
		if json.Unmarshal(data, &m) != nil || m.ID == "" {
			return nil
		}
		model := m.ModelID
		if model == "" {
			model = m.Model.ModelID
		}
		var ts time.Time
		if m.Time.Created > 0 {
			ts = time.UnixMilli(m.Time.Created).UTC()
		}
		messages[m.ID] = msgMeta{sessionID: m.SessionID, model: model, created: ts}
		return nil
	})

	// 3. Scan tool parts under storage/part/<messageID>/*.json.
	partRoot := filepath.Join(storageRoot, "part")
	if _, err := os.Stat(partRoot); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var events []EditEvent
	err := filepath.WalkDir(partRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil || ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		var part struct {
			Type      string `json:"type"`
			SessionID string `json:"sessionID"`
			MessageID string `json:"messageID"`
			Tool      string `json:"tool"`
			State     struct {
				Status string          `json:"status"`
				Input  json.RawMessage `json:"input"`
				Time   struct {
					Start int64 `json:"start"`
					End   int64 `json:"end"`
				} `json:"time"`
			} `json:"state"`
		}
		if json.Unmarshal(data, &part) != nil || part.Type != "tool" {
			return nil
		}
		if strings.EqualFold(part.State.Status, "error") {
			return nil
		}
		tool := strings.ToLower(strings.TrimSpace(part.Tool))
		if tool != "edit" && tool != "write" && tool != "multiedit" && tool != "patch" && tool != "apply_patch" {
			return nil
		}
		meta := messages[part.MessageID]
		sessionID := part.SessionID
		if sessionID == "" {
			sessionID = meta.sessionID
		}
		cwd := sessionDirs[sessionID]
		ts := meta.created
		if part.State.Time.End > 0 {
			ts = time.UnixMilli(part.State.Time.End).UTC()
		} else if part.State.Time.Start > 0 {
			ts = time.UnixMilli(part.State.Time.Start).UTC()
		}
		if !opts.Since.IsZero() && !ts.IsZero() && ts.Before(opts.Since) {
			return nil
		}
		model := meta.model
		if model == "" {
			model = "unknown"
		}
		actor := attribution.Actor{
			Kind:      attribution.KindAI,
			Agent:     "opencode",
			Model:     model,
			SessionID: sessionID,
			Timestamp: ts,
			Inferred:  true,
		}

		var inp struct {
			FilePath  string `json:"filePath"`
			FilePath2 string `json:"file_path"`
			Path      string `json:"path"`
			OldString string `json:"oldString"`
			OldStr2   string `json:"old_string"`
			NewString string `json:"newString"`
			NewStr2   string `json:"new_string"`
			Content   string `json:"content"`
			PatchText string `json:"patchText"`
			Patch     string `json:"patch"`
			Edits     []struct {
				OldString string `json:"oldString"`
				OldStr2   string `json:"old_string"`
				NewString string `json:"newString"`
				NewStr2   string `json:"new_string"`
			} `json:"edits"`
		}
		if json.Unmarshal(part.State.Input, &inp) != nil {
			return nil
		}
		if tool == "patch" || tool == "apply_patch" {
			pt := inp.PatchText
			if pt == "" {
				pt = inp.Patch
			}
			for _, fp := range parseCodexPatch(pt) {
				rel, ok := resolveRepoRelPath(fp.Path, cwd, repoRoots)
				if !ok {
					continue
				}
				events = append(events, EditEvent{
					Timestamp:   ts,
					Actor:       actor,
					Path:        rel,
					RawPath:     fp.Path,
					CWD:         cwd,
					FullContent: fp.FullContent,
					PatchHunks:  fp.Hunks,
				})
			}
			return nil
		}

		rawPath := firstNonEmpty(inp.FilePath, inp.FilePath2, inp.Path)
		rel, ok := resolveRepoRelPath(rawPath, cwd, repoRoots)
		if !ok {
			return nil
		}
		ev := EditEvent{Timestamp: ts, Actor: actor, Path: rel, RawPath: rawPath, CWD: cwd}
		switch tool {
		case "write":
			c := inp.Content
			ev.FullContent = &c
		case "edit":
			oldS := firstNonEmpty(inp.OldString, inp.OldStr2)
			newS := firstNonEmpty(inp.NewString, inp.NewStr2)
			if oldS != "" || newS != "" {
				ev.Edits = []attribution.TextEdit{{OldString: oldS, NewString: newS}}
			}
		case "multiedit":
			for _, ed := range inp.Edits {
				oldS := firstNonEmpty(ed.OldString, ed.OldStr2)
				newS := firstNonEmpty(ed.NewString, ed.NewStr2)
				if oldS != "" || newS != "" {
					ev.Edits = append(ev.Edits, attribution.TextEdit{OldString: oldS, NewString: newS})
				}
			}
		}
		if ev.FullContent != nil || len(ev.Edits) > 0 {
			events = append(events, ev)
		}
		return nil
	})
	return events, err
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
