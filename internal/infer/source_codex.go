package infer

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/arcat0v0/lamel/internal/attribution"
)

type codexSource struct{}

func (codexSource) Name() string { return "codex-cli" }

func (codexSource) Load(ctx context.Context, opts LoadOptions) ([]EditEvent, error) {
	if strings.TrimSpace(opts.HomeDir) == "" {
		return nil, nil
	}
	root := filepath.Join(opts.HomeDir, ".codex", "sessions")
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
		fileEvents, err := parseCodexSession(path, repoRoots, opts.Since)
		if err != nil {
			return nil
		}
		events = append(events, fileEvents...)
		return nil
	})
	return events, err
}

type codexRecord struct {
	Type      string          `json:"type"`
	Timestamp string          `json:"timestamp"`
	Payload   json.RawMessage `json:"payload"`
}

type codexMetaPayload struct {
	ID        string `json:"id"`
	SessionID string `json:"session_id"`
	CWD       string `json:"cwd"`
	Model     string `json:"model"`
}

type codexResponsePayload struct {
	Type      string `json:"type"`
	Name      string `json:"name"`
	CallID    string `json:"call_id"`
	Input     string `json:"input"`
	Arguments string `json:"arguments"`
	Output    string `json:"output"`
	Status    string `json:"status"`
}

type codexEventMsgPayload struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"`
	Item     struct {
		Type    string                     `json:"type"`
		Status  string                     `json:"status"`
		Changes map[string]codexFileChange `json:"changes"`
	} `json:"item"`
}

type codexFileChange struct {
	Type        string `json:"type"`
	Content     string `json:"content"`
	UnifiedDiff string `json:"unified_diff"`
	MovePath    string `json:"move_path"`
}

type codexPending struct {
	callID string
	event  EditEvent
}

func parseCodexSession(path string, repoRoots []string, since time.Time) ([]EditEvent, error) {
	var pending []codexPending
	failed := make(map[string]bool)
	sessionID := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	cwd := ""
	model := ""

	err := forEachJSONLLine(path, func(line []byte) {
		var rec codexRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return
		}
		switch rec.Type {
		case "session_meta":
			var p codexMetaPayload
			if json.Unmarshal(rec.Payload, &p) == nil {
				if p.SessionID != "" {
					sessionID = p.SessionID
				} else if p.ID != "" {
					sessionID = p.ID
				}
				if p.CWD != "" {
					cwd = p.CWD
				}
				if p.Model != "" {
					model = p.Model
				}
			}
		case "turn_context":
			var p codexMetaPayload
			if json.Unmarshal(rec.Payload, &p) == nil {
				if p.CWD != "" {
					cwd = p.CWD
				}
				if p.Model != "" {
					model = p.Model
				}
			}
		case "response_item":
			if !bytes.Contains(rec.Payload, []byte("tool_call")) && !bytes.Contains(rec.Payload, []byte("function_call")) {
				return
			}
			var p codexResponsePayload
			if json.Unmarshal(rec.Payload, &p) != nil {
				return
			}
			switch p.Type {
			case "function_call_output", "custom_tool_call_output":
				if p.CallID != "" && codexOutputFailed(p.Output) {
					failed[p.CallID] = true
				}
			case "function_call", "custom_tool_call":
				ts := parseTimestamp(rec.Timestamp)
				if !since.IsZero() && !ts.IsZero() && ts.Before(since) {
					return
				}
				evs := extractCodexToolEvents(p, cwd, model, sessionID, ts, repoRoots)
				for _, ev := range evs {
					pending = append(pending, codexPending{callID: p.CallID, event: ev})
				}
			}
		case "event_msg":
			if !bytes.Contains(rec.Payload, []byte("FileChange")) {
				return
			}
			var p codexEventMsgPayload
			if json.Unmarshal(rec.Payload, &p) != nil {
				return
			}
			if p.Type != "item_completed" || p.Item.Type != "FileChange" || len(p.Item.Changes) == 0 {
				return
			}
			status := strings.ToLower(strings.TrimSpace(p.Item.Status))
			if status != "" && status != "completed" {
				return
			}
			ts := parseTimestamp(rec.Timestamp)
			if !since.IsZero() && !ts.IsZero() && ts.Before(since) {
				return
			}
			evs := extractCodexFileChangeEvents(p, cwd, model, sessionID, ts, repoRoots)
			for _, ev := range evs {
				pending = append(pending, codexPending{event: ev})
			}
		}
	})
	if err != nil {
		return nil, err
	}

	out := make([]EditEvent, 0, len(pending))
	for _, p := range pending {
		if p.callID != "" && failed[p.callID] {
			continue
		}
		out = append(out, p.event)
	}
	return out, nil
}

func codexOutputFailed(output string) bool {
	if strings.Contains(output, "Exit code: ") && !strings.Contains(output, "Exit code: 0") {
		return true
	}
	if strings.Contains(output, `"exit_code":`) && !strings.Contains(output, `"exit_code":0`) && !strings.Contains(output, `"exit_code": 0`) {
		return true
	}
	if strings.Contains(output, `"success":false`) || strings.Contains(output, `"success": false`) {
		return true
	}
	return false
}

func extractCodexToolEvents(p codexResponsePayload, cwd, model, sessionID string, ts time.Time, repoRoots []string) []EditEvent {
	tool := strings.ToLower(strings.TrimSpace(p.Name))
	if model == "" {
		model = "unknown"
	}
	actor := attribution.Actor{
		Kind:      attribution.KindAI,
		Agent:     "codex-cli",
		Model:     model,
		SessionID: sessionID,
		Timestamp: ts,
		Inferred:  true,
	}

	// Check for apply_patch directly or embedded inside a shell/exec command.
	patchText := ""
	switch tool {
	case "apply_patch":
		patchText = extractPatchString(p.Input, p.Arguments)
	case "exec", "exec_command", "shell_command", "shell":
		raw := extractCommandString(p.Input, p.Arguments)
		if idx := strings.Index(raw, "*** Begin Patch"); idx >= 0 {
			patchText = raw[idx:]
			if end := strings.Index(patchText, "*** End Patch"); end >= 0 {
				patchText = patchText[:end+len("*** End Patch")]
			}
		}
	case "write_file", "edit_file", "edit":
		raw := p.Arguments
		if raw == "" {
			raw = p.Input
		}
		var inp struct {
			FilePath  string `json:"file_path"`
			Path      string `json:"path"`
			Content   string `json:"content"`
			OldString string `json:"old_string"`
			NewString string `json:"new_string"`
		}
		if json.Unmarshal([]byte(raw), &inp) == nil {
			fp := inp.FilePath
			if fp == "" {
				fp = inp.Path
			}
			rel, ok := resolveRepoRelPath(fp, cwd, repoRoots)
			if !ok {
				return nil
			}
			ev := EditEvent{Timestamp: ts, Actor: actor, Path: rel, RawPath: fp, CWD: cwd}
			if tool == "write_file" {
				c := inp.Content
				ev.FullContent = &c
			} else if inp.OldString != "" || inp.NewString != "" {
				ev.Edits = []attribution.TextEdit{{OldString: inp.OldString, NewString: inp.NewString}}
			} else {
				return nil
			}
			return []EditEvent{ev}
		}
	}

	if patchText == "" {
		return nil
	}
	parsed := parseCodexPatch(patchText)
	var out []EditEvent
	for _, fp := range parsed {
		rel, ok := resolveRepoRelPath(fp.Path, cwd, repoRoots)
		if !ok {
			continue
		}
		ev := EditEvent{
			Timestamp:   ts,
			Actor:       actor,
			Path:        rel,
			RawPath:     fp.Path,
			CWD:         cwd,
			FullContent: fp.FullContent,
			PatchHunks:  fp.Hunks,
		}
		if ev.FullContent == nil && len(ev.PatchHunks) == 0 {
			continue
		}
		out = append(out, ev)
	}
	return out
}

func extractPatchString(input, arguments string) string {
	for _, raw := range []string{input, arguments} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if strings.Contains(raw, "*** Begin Patch") {
			if strings.HasPrefix(raw, "{") {
				var obj struct {
					Input string `json:"input"`
					Patch string `json:"patch"`
				}
				if json.Unmarshal([]byte(raw), &obj) == nil {
					if obj.Input != "" {
						return obj.Input
					}
					if obj.Patch != "" {
						return obj.Patch
					}
				}
			}
			return raw
		}
	}
	return ""
}

func extractCommandString(input, arguments string) string {
	for _, raw := range []string{input, arguments} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if strings.HasPrefix(raw, "{") {
			var obj struct {
				Cmd     string   `json:"cmd"`
				Command string   `json:"command"`
				Input   string   `json:"input"`
				Args    []string `json:"args"`
			}
			if json.Unmarshal([]byte(raw), &obj) == nil {
				for _, s := range []string{obj.Cmd, obj.Command, obj.Input, strings.Join(obj.Args, " ")} {
					if strings.Contains(s, "*** Begin Patch") {
						return s
					}
				}
			}
		}
		if strings.Contains(raw, "*** Begin Patch") {
			return raw
		}
	}
	return ""
}

type parsedFilePatch struct {
	Path        string
	FullContent *string
	Hunks       []PatchHunk
}

func parseCodexPatch(patch string) []parsedFilePatch {
	patch = strings.ReplaceAll(patch, "\r\n", "\n")
	lines := strings.Split(patch, "\n")
	var result []parsedFilePatch
	var cur *parsedFilePatch
	var curHunk *PatchHunk
	var addLines []string
	inAdd := false

	flush := func() {
		if cur == nil {
			return
		}
		if inAdd {
			content := strings.Join(addLines, "\n")
			if len(addLines) > 0 {
				content += "\n"
			}
			cur.FullContent = &content
			addLines = nil
			inAdd = false
		}
		if curHunk != nil && len(curHunk.Lines) > 0 {
			cur.Hunks = append(cur.Hunks, *curHunk)
			curHunk = nil
		}
		if cur.Path != "" && (cur.FullContent != nil || len(cur.Hunks) > 0) {
			result = append(result, *cur)
		}
		cur = nil
	}

	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "*** Begin Patch"):
			continue
		case strings.HasPrefix(line, "*** End Patch"):
			flush()
			return result
		case strings.HasPrefix(line, "*** Add File: "):
			flush()
			cur = &parsedFilePatch{Path: strings.TrimSpace(strings.TrimPrefix(line, "*** Add File: "))}
			inAdd = true
		case strings.HasPrefix(line, "*** Update File: "):
			flush()
			cur = &parsedFilePatch{Path: strings.TrimSpace(strings.TrimPrefix(line, "*** Update File: "))}
		case strings.HasPrefix(line, "*** Delete File: "):
			flush()
		case strings.HasPrefix(line, "*** Move to: "):
			if cur != nil {
				cur.Path = strings.TrimSpace(strings.TrimPrefix(line, "*** Move to: "))
			}
		case strings.HasPrefix(line, "@@"):
			if cur != nil && !inAdd {
				if curHunk != nil && len(curHunk.Lines) > 0 {
					cur.Hunks = append(cur.Hunks, *curHunk)
				}
				curHunk = &PatchHunk{}
			}
		case strings.HasPrefix(line, "*** End of File"):
			continue
		default:
			if cur == nil {
				continue
			}
			if inAdd {
				if strings.HasPrefix(line, "+") {
					addLines = append(addLines, line[1:])
				}
				continue
			}
			if len(line) > 0 && (line[0] == ' ' || line[0] == '-' || line[0] == '+') {
				if curHunk == nil {
					curHunk = &PatchHunk{}
				}
				curHunk.Lines = append(curHunk.Lines, PatchLine{Op: line[0], Text: line[1:]})
			}
		}
	}
	flush()
	return result
}

func extractCodexFileChangeEvents(p codexEventMsgPayload, cwd, model, sessionID string, ts time.Time, repoRoots []string) []EditEvent {
	if model == "" {
		model = "unknown"
	}
	if sessionID == "" {
		sessionID = p.ThreadID
	}
	actor := attribution.Actor{
		Kind:      attribution.KindAI,
		Agent:     "codex-cli",
		Model:     model,
		SessionID: sessionID,
		Timestamp: ts,
		Inferred:  true,
	}

	paths := make([]string, 0, len(p.Item.Changes))
	for fp := range p.Item.Changes {
		paths = append(paths, fp)
	}
	slices.Sort(paths)

	var out []EditEvent
	for _, rawPath := range paths {
		ch := p.Item.Changes[rawPath]
		targetPath := rawPath
		if strings.TrimSpace(ch.MovePath) != "" {
			targetPath = ch.MovePath
		}
		rel, ok := resolveRepoRelPath(targetPath, cwd, repoRoots)
		if !ok {
			continue
		}
		ev := EditEvent{
			Timestamp: ts,
			Actor:     actor,
			Path:      rel,
			RawPath:   targetPath,
			CWD:       cwd,
		}
		switch strings.ToLower(strings.TrimSpace(ch.Type)) {
		case "add":
			content := ch.Content
			ev.FullContent = &content
			out = append(out, ev)
		case "update":
			hunks := parseUnifiedDiffHunks(ch.UnifiedDiff)
			if len(hunks) == 0 {
				continue
			}
			ev.PatchHunks = hunks
			out = append(out, ev)
		}
	}
	return out
}

func parseUnifiedDiffHunks(diff string) []PatchHunk {
	diff = strings.ReplaceAll(diff, "\r\n", "\n")
	lines := strings.Split(diff, "\n")
	var hunks []PatchHunk
	var cur *PatchHunk

	flush := func() {
		if cur != nil && len(cur.Lines) > 0 {
			hunks = append(hunks, *cur)
		}
		cur = nil
	}

	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "@@"):
			flush()
			cur = &PatchHunk{}
		case strings.HasPrefix(line, "--- "), strings.HasPrefix(line, "+++ "), strings.HasPrefix(line, `\ No newline`):
			continue
		default:
			if len(line) > 0 && (line[0] == ' ' || line[0] == '-' || line[0] == '+') {
				if cur == nil {
					cur = &PatchHunk{}
				}
				cur.Lines = append(cur.Lines, PatchLine{Op: line[0], Text: line[1:]})
			}
		}
	}
	flush()
	return hunks
}
