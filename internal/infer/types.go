package infer

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/arcat0v0/lamel/internal/attribution"
)

// PatchLine represents a single line inside a Codex apply_patch hunk.
type PatchLine struct {
	Op   byte // ' ', '-', '+'
	Text string
}

// PatchHunk represents a single @@ hunk from an apply_patch update.
type PatchHunk struct {
	Lines []PatchLine
}

// EditEvent is a normalized file-edit event extracted from a local AI coding agent's history.
type EditEvent struct {
	Timestamp   time.Time
	Actor       attribution.Actor
	Path        string // Normalized repo-relative path
	RawPath     string
	CWD         string
	FullContent *string
	Edits       []attribution.TextEdit
	PatchHunks  []PatchHunk
}

// AddedLines returns all lines introduced by this edit event, used for fallback content matching.
func (e EditEvent) AddedLines() []string {
	var out []string
	if e.FullContent != nil {
		out = append(out, attribution.SplitLines([]byte(*e.FullContent))...)
	}
	for _, ed := range e.Edits {
		oldLines := attribution.SplitLines([]byte(ed.OldString))
		newLines := attribution.SplitLines([]byte(ed.NewString))
		for _, h := range attribution.DiffLines(oldLines, newLines) {
			if h.NewCount > 0 {
				out = append(out, newLines[h.NewStart:h.NewStart+h.NewCount]...)
			}
		}
	}
	for _, h := range e.PatchHunks {
		for _, l := range h.Lines {
			if l.Op == '+' {
				out = append(out, l.Text)
			}
		}
	}
	return out
}

// LoadOptions configures how local agent histories are discovered and filtered.
type LoadOptions struct {
	HomeDir   string
	RepoRoots []string
	Agents    []string
	Since     time.Time
}

// Source reads historical edit events from a specific local AI coding agent.
type Source interface {
	Name() string
	Load(ctx context.Context, opts LoadOptions) ([]EditEvent, error)
}

// SourceSummary reports scan statistics per agent source.
type SourceSummary struct {
	Agent        string `json:"agent"`
	FilesScanned int    `json:"files_scanned"`
	EventsFound  int    `json:"events_found"`
	Error        string `json:"error,omitempty"`
}

// Registry holds all built-in local agent history sources.
type Registry struct {
	sources map[string]Source
	order   []string
}

func NewRegistry() *Registry {
	r := &Registry{sources: make(map[string]Source)}
	for _, s := range []Source{
		claudeSource{},
		codexSource{},
		opencodeSource{},
		geminiSource{},
		antigravitySource{},
	} {
		r.sources[s.Name()] = s
		r.order = append(r.order, s.Name())
	}
	return r
}

func (r *Registry) Names() []string {
	return slices.Clone(r.order)
}

func (r *Registry) Select(names []string) ([]Source, error) {
	if len(names) == 0 {
		out := make([]Source, 0, len(r.order))
		for _, name := range r.order {
			out = append(out, r.sources[name])
		}
		return out, nil
	}
	seen := make(map[string]bool)
	var out []Source
	for _, raw := range names {
		name := normalizeAgentName(raw)
		if name == "" || seen[name] {
			continue
		}
		s, ok := r.sources[name]
		if !ok {
			return nil, fmt.Errorf("unsupported infer agent %q (supported: %s)", raw, strings.Join(r.order, ", "))
		}
		seen[name] = true
		out = append(out, s)
	}
	return out, nil
}

func normalizeAgentName(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "claude", "claude-code":
		return "claude-code"
	case "codex", "codex-cli":
		return "codex-cli"
	case "opencode", "open-code":
		return "opencode"
	case "gemini", "gemini-cli":
		return "gemini-cli"
	case "antigravity", "agy":
		return "antigravity"
	default:
		return strings.ToLower(strings.TrimSpace(name))
	}
}

func normalizeRepoRoots(roots []string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, root := range roots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		abs, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(abs); err == nil {
			abs = resolved
		}
		abs = filepath.Clean(abs)
		if !seen[abs] {
			seen[abs] = true
			out = append(out, abs)
		}
	}
	return out
}

func resolveRepoRelPath(rawPath, cwd string, repoRoots []string) (string, bool) {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return "", false
	}
	candidate := rawPath
	if !filepath.IsAbs(candidate) {
		if strings.TrimSpace(cwd) == "" {
			return "", false
		}
		candidate = filepath.Join(cwd, candidate)
	}
	abs, err := filepath.Abs(candidate)
	if err != nil {
		return "", false
	}
	if resolved, err := evalExistingPath(abs); err == nil {
		abs = resolved
	}
	abs = filepath.Clean(abs)
	for _, root := range repoRoots {
		if !strings.EqualFold(filepath.VolumeName(abs), filepath.VolumeName(root)) {
			continue
		}
		rel, err := filepath.Rel(root, abs)
		if err != nil || rel == "." || !filepath.IsLocal(rel) {
			continue
		}
		norm := attribution.NormalizePath(filepath.ToSlash(rel))
		if norm == "" || isGitInternalPath(norm) {
			return "", false
		}
		return norm, true
	}
	return "", false
}

func evalExistingPath(p string) (string, error) {
	resolved, err := filepath.EvalSymlinks(p)
	if !errors.Is(err, os.ErrNotExist) {
		return resolved, err
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p, nil
	}
	parentResolved, err := evalExistingPath(parent)
	if err != nil {
		return p, err
	}
	return filepath.Join(parentResolved, filepath.Base(p)), nil
}

func isGitInternalPath(norm string) bool {
	for _, part := range strings.Split(norm, "/") {
		if strings.EqualFold(part, ".git") {
			return true
		}
	}
	return false
}

func parseTimestamp(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func forEachJSONLLine(path string, fn func(line []byte)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64*1024)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			fn(line)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}
