package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/arcat0v0/lamel/internal/config"
	"github.com/arcat0v0/lamel/internal/gitcli"
	"github.com/arcat0v0/lamel/internal/hook"
	"github.com/arcat0v0/lamel/internal/rewrite"
	"github.com/arcat0v0/lamel/internal/worktree"
)

type App struct {
	version, workDir, homeDir, executable string
	stdout, stderr                        io.Writer
	stdin                                 io.Reader
}

type publicOutput struct{ dest io.Writer }

var privateKey = regexp.MustCompile("(?i)AGE-SECRET-KEY-[A-Z0-9]+")

func (w publicOutput) Write(p []byte) (int, error) {
	clean := privateKey.ReplaceAllLiteral(p, []byte("[redacted]"))
	_, err := w.dest.Write(clean)
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

func NewApp(version string, stdout, stderr io.Writer) *App {
	home, _ := os.UserHomeDir()
	bin, _ := os.Executable()
	return &App{version: version, workDir: ".", homeDir: home, executable: bin, stdout: publicOutput{stdout}, stderr: publicOutput{stderr}}
}

func (a *App) WithStdin(r io.Reader) *App { a.stdin = r; return a }

func (a *App) WithWorkDir(dir string) *App { a.workDir = dir; return a }

func (a *App) WithHomeDir(dir string) *App { a.homeDir = dir; return a }

func (a *App) WithExecutable(bin string) *App { a.executable = bin; return a }

type usageError struct{ error }

func usage(format string, args ...any) error { return usageError{fmt.Errorf(format, args...)} }

func (a *App) Run(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(a.stdout, `Usage: lamel <command> [flags]

  setup      Install agent hooks
  init       Enable attribution in a Git repository
  record     Record file edits
  blame      Show attribution by line
  history    Show attribution over time
  sync       Synchronize notes with a remote
  keys       Manage identity and recipients (init, add, remove, list)
  ci merge   Compose attribution after a merge
  hook       Run a Git lifecycle hook
  version    Show lamel version
  help       Show this help message
`)
		return 0
	}
	handlers := map[string]func(context.Context, []string) error{"setup": a.setup, "init": a.initRepo, "record": a.record, "blame": a.blame, "history": a.history, "sync": a.sync, "keys": a.keys, "ci": a.ci, "hook": a.hook, "version": a.showVersion}
	h, ok := handlers[args[0]]
	if !ok {
		fmt.Fprintf(a.stderr, "lamel: unknown command %q\n", args[0])
		return 2
	}
	err := h(context.Background(), args[1:])
	if err == nil {
		return 0
	}
	fmt.Fprintf(a.stderr, "lamel: %v\n", err)
	var invalid usageError
	if errors.As(err, &invalid) {
		return 2
	}
	return 1
}

type flags struct {
	*flag.FlagSet
	json *bool
}

func options(name string) flags {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return flags{fs, fs.Bool("json", false, "output as JSON")}
}

func (f flags) parse(args []string, count int) error {
	var opts, pos []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			pos = append(pos, arg)
			continue
		}
		name, _, inline := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
		opt := f.Lookup(name)
		if opt == nil {
			return usage("unknown %s flag %q", f.Name(), arg)
		}
		opts = append(opts, arg)
		if b, ok := opt.Value.(interface{ IsBoolFlag() bool }); !inline && !(ok && b.IsBoolFlag()) {
			if i+1 == len(args) {
				return usage("missing value for %s", arg)
			}
			i++
			opts = append(opts, args[i])
		}
	}
	if err := f.Parse(append(append(opts, "--"), pos...)); err != nil {
		return usageError{err}
	}
	if count >= 0 && f.NArg() != count {
		return usage("%s expects %d positional arguments, got %d", f.Name(), count, f.NArg())
	}
	return nil
}

func (a *App) output(v any) error { return json.NewEncoder(a.stdout).Encode(v) }

func (a *App) showVersion(_ context.Context, args []string) error {
	f := options("version")
	if err := f.parse(args, 0); err != nil {
		return err
	}
	if *f.json {
		return a.output(map[string]string{"name": "lamel", "version": a.version})
	}
	_, err := fmt.Fprintln(a.stdout, "lamel", a.version)
	return err
}

func (a *App) repo() *gitcli.Repo {
	runner := gitcli.ExecRunner{Env: append(os.Environ(), "LAMEL_PRE_PUSH_ACTIVE=1")}
	return gitcli.NewRepo(a.workDir, runner)
}

func (a *App) path(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(a.workDir, p)
}

type services struct {
	cfg    *config.Store
	notes  *rewrite.NoteStore
	engine *rewrite.Engine
	hooks  *hook.Manager
}

func (a *App) services(r *gitcli.Repo) services {
	cfg := config.NewStore(r)
	notes := rewrite.NewNoteStore(r, cfg, a.homeDir)
	engine := rewrite.NewEngine(r, cfg, notes)
	return services{cfg, notes, engine, hook.NewManager(r, cfg, worktree.NewTracker(r), engine, notes)}
}
