package query

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/arcat0v0/lamel/internal/attribution"
	"github.com/arcat0v0/lamel/internal/config"
	"github.com/arcat0v0/lamel/internal/crypto"
	"github.com/arcat0v0/lamel/internal/gitcli"
)

type BlameLineResult struct {
	Line    int                `json:"line"`
	Commit  string             `json:"commit"`
	Kind    attribution.Kind   `json:"kind"`
	Actor   *attribution.Actor `json:"actor,omitempty"`
	Layers  int                `json:"layers"`
	Content string             `json:"content"`
}

type BlameResult struct {
	File  string            `json:"file"`
	Rev   string            `json:"rev"`
	Lines []BlameLineResult `json:"lines"`
}

type HistoryLayer struct {
	Commit      string            `json:"commit"`
	AuthorName  string            `json:"author_name,omitempty"`
	AuthorEmail string            `json:"author_email,omitempty"`
	AuthorTime  time.Time         `json:"author_time,omitzero"`
	Subject     string            `json:"subject,omitempty"`
	Path        string            `json:"path"`
	StartLine   int               `json:"start_line"`
	EndLine     int               `json:"end_line"`
	Actor       attribution.Actor `json:"actor"`
}

type HistoryResult struct {
	File      string         `json:"file"`
	Rev       string         `json:"rev"`
	StartLine int            `json:"start_line"`
	EndLine   int            `json:"end_line"`
	Layers    []HistoryLayer `json:"layers"`
}

func ParseLineRange(spec string) (int, int, error) {
	first, last := spec, spec
	if i := strings.IndexAny(spec, ":-"); i >= 0 {
		first, last = spec[:i], spec[i+1:]
	}
	start, e1 := strconv.ParseUint(first, 10, strconv.IntSize-1)
	end, e2 := strconv.ParseUint(last, 10, strconv.IntSize-1)
	if e1 != nil || e2 != nil || start == 0 || end < start {
		return 0, 0, fmt.Errorf("invalid line range %q", spec)
	}
	return int(start), int(end), nil
}

type Service struct {
	repo   *gitcli.Repo
	cfg    *config.Store
	home   string
	lookup *crypto.IdentityLookupOptions
}

func NewService(repo *gitcli.Repo, cfgStore *config.Store, homeDir string) *Service {
	if cfgStore == nil {
		cfgStore = config.NewStore(repo)
	}
	return &Service{repo: repo, cfg: cfgStore, home: homeDir}
}

func (s Service) WithIdentityLookup(opts crypto.IdentityLookupOptions) *Service {
	s.lookup = &opts
	return &s
}

func (s *Service) codec(ctx context.Context) (crypto.Codec, error) {
	if s.lookup != nil {
		ids, _, err := crypto.LoadIdentities(*s.lookup)
		if err != nil {
			return nil, err
		}
		if len(ids) == 0 {
			return crypto.PlaintextCodec{}, nil
		}
		return crypto.NewAgeCodec(nil, ids)
	}
	path, _, err := s.cfg.IdentityFile(ctx)
	if err != nil {
		return nil, err
	}
	ids, _, err := crypto.LoadIdentitiesFromEnv(path, s.home)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return crypto.PlaintextCodec{}, nil
	}
	return crypto.NewAgeCodec(nil, ids)
}

type fileQuery struct {
	repo      *gitcli.Repo
	codec     crypto.Codec
	notes     map[string]*attribution.NoteDoc
	path, rev string
}

func canonicalPath(p string) string {
	return resolveCanonical(filepath.Clean(p), 0)
}

func resolveCanonical(p string, depth int) string {
	if depth > 64 {
		return p
	}
	parent := filepath.Dir(p)
	if runtime.GOOS == "windows" && parent != p {
		resolvedParent := resolveCanonical(parent, depth)
		joined := filepath.Join(resolvedParent, filepath.Base(p))
		if info, err := os.Lstat(joined); err == nil && info.Mode()&(os.ModeIrregular|os.ModeSymlink) != 0 {
			if target, err := os.Readlink(joined); err == nil {
				if !filepath.IsAbs(target) {
					target = filepath.Join(resolvedParent, target)
				}
				return resolveCanonical(filepath.Clean(target), depth+1)
			}
		}
		p = joined
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	if parent == p {
		return p
	}
	return filepath.Join(resolveCanonical(parent, depth), filepath.Base(p))
}

func (s *Service) open(ctx context.Context, path, rev string) (*fileQuery, error) {
	if rev == "" {
		rev = "HEAD"
	}
	if strings.HasPrefix(rev, "-") {
		return nil, fmt.Errorf("invalid revision %q", rev)
	}
	root, err := s.repo.TopLevel(ctx)
	if err != nil {
		return nil, err
	}
	root = canonicalPath(root)
	repo := gitcli.NewRepo(root, s.repo.Runner())
	path = filepath.Clean(strings.ReplaceAll(path, "\\", "/"))
	if filepath.IsAbs(path) {
		path, err = filepath.Rel(root, canonicalPath(path))
		if err != nil {
			return nil, err
		}
	} else if path != "." {
		dir, err := filepath.Abs(s.repo.Dir())
		if err != nil {
			return nil, err
		}
		dir = canonicalPath(dir)
		candidate, err := filepath.Rel(root, filepath.Join(dir, path))
		if err != nil {
			return nil, err
		}
		if candidate != path && filepath.IsLocal(candidate) {
			kind, _, err := repo.Runner().Run(ctx, root, nil, "--literal-pathspecs", "ls-tree", "--format=%(objecttype)", rev, "--", filepath.ToSlash(candidate))
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(string(kind)) == "blob" {
				path = candidate
			}
		}
	}
	if !filepath.IsLocal(path) || path == "." {
		return nil, fmt.Errorf("expected repository file path, got %q", path)
	}
	codec, err := s.codec(ctx)
	if err != nil {
		return nil, err
	}
	return &fileQuery{repo, codec, make(map[string]*attribution.NoteDoc), attribution.NormalizePath(path), rev}, nil
}

func (q *fileQuery) note(ctx context.Context, sha string) (*attribution.NoteDoc, error) {
	if doc, ok := q.notes[sha]; ok {
		return doc, nil
	}
	raw, ok, err := q.repo.ReadNote(ctx, config.NotesRef, sha)
	if err != nil {
		return nil, err
	}
	doc := attribution.NewNoteDoc()
	if ok {
		data, err := q.codec.Decode(raw)
		if err != nil {
			return nil, fmt.Errorf("decode note on %s: %w", sha, err)
		}
		doc, err = attribution.DecodeJSON(data)
		if err != nil {
			return nil, fmt.Errorf("read note on %s: %w", sha, err)
		}
	}
	q.notes[sha] = doc
	return doc, nil
}

func (q *fileQuery) lines(ctx context.Context, sha, path string) ([]string, error) {
	data, ok, err := q.repo.ShowFileAtRev(ctx, sha, path)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("missing file %q at %s", path, sha)
	}
	return attribution.SplitLines(data), nil
}
