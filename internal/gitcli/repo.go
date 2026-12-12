package gitcli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type Runner interface {
	Run(ctx context.Context, dir string, stdin []byte, args ...string) (stdout []byte, stderr []byte, err error)
}

type ExecRunner struct {
	GitBinary string
	Env       []string
}

type CommandError struct {
	Args     []string
	ExitCode int
	Stderr   string
	Err      error
}

func (e *CommandError) Error() string {
	detail := strings.TrimSpace(e.Stderr)
	if detail == "" {
		detail = e.Err.Error()
	}
	return fmt.Sprintf("git %s: %s", strings.Join(e.Args, " "), detail)
}

func (e *CommandError) Unwrap() error { return e.Err }

func (r ExecRunner) Run(ctx context.Context, dir string, stdin []byte, args ...string) ([]byte, []byte, error) {
	binary := r.GitBinary
	if binary == "" {
		binary = "git"
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = dir
	cmd.Env = r.Env
	cmd.Stdin = bytes.NewReader(stdin)
	var out, diagnostic bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &diagnostic
	err := cmd.Run()
	var status *exec.ExitError
	if errors.As(err, &status) {
		cause := err
		if ctx.Err() != nil {
			cause = ctx.Err()
		}
		err = &CommandError{Args: args, ExitCode: status.ExitCode(), Stderr: diagnostic.String(), Err: cause}
	}
	return out.Bytes(), diagnostic.Bytes(), err
}

type Repo struct {
	dir    string
	runner Runner
}

func NewRepo(dir string, runner Runner) *Repo {
	if runner == nil {
		runner = &ExecRunner{}
	}
	return &Repo{dir, runner}
}

func (r *Repo) Dir() string { return r.dir }

func (r *Repo) Runner() Runner { return r.runner }

func (r *Repo) withEnv(extra ...string) *Repo {
	var base ExecRunner
	switch runner := r.runner.(type) {
	case *ExecRunner:
		base = *runner
	case ExecRunner:
		base = runner
	default:
		return r
	}
	env := base.Env
	if len(env) == 0 {
		env = os.Environ()
	}
	overrides := make(map[string]string, len(extra))
	for _, kv := range extra {
		if k, _, ok := strings.Cut(kv, "="); ok {
			overrides[k] = kv
		}
	}
	merged := make([]string, 0, len(env)+len(extra))
	for _, kv := range env {
		if k, _, ok := strings.Cut(kv, "="); ok {
			if _, replaced := overrides[k]; replaced {
				continue
			}
		}
		merged = append(merged, kv)
	}
	merged = append(merged, extra...)
	base.Env = merged
	return &Repo{dir: r.dir, runner: &base}
}

func (r *Repo) run(ctx context.Context, data []byte, args ...string) ([]byte, error) {
	out, _, err := r.runner.Run(ctx, r.dir, data, args...)
	return out, err
}

func (r *Repo) line(ctx context.Context, args ...string) (string, error) {
	out, err := r.run(ctx, nil, args...)
	return strings.TrimSuffix(strings.TrimSuffix(string(out), "\n"), "\r"), err
}

func (r *Repo) command(ctx context.Context, args ...string) error {
	_, err := r.run(ctx, nil, args...)
	return err
}

func exitCode(err error, code int) bool {
	var e *CommandError
	return errors.As(err, &e) && e.ExitCode == code
}

func (r *Repo) gitPath(ctx context.Context, option string) (string, error) {
	name, err := r.line(ctx, "rev-parse", option)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(name) {
		name = filepath.Join(r.dir, name)
	}
	return filepath.Abs(name)
}

func (r *Repo) TopLevel(ctx context.Context) (string, error) {
	return r.gitPath(ctx, "--show-toplevel")
}

func (r *Repo) GitDir(ctx context.Context) (string, error) { return r.gitPath(ctx, "--git-dir") }

func (r *Repo) CommonGitDir(ctx context.Context) (string, error) {
	return r.gitPath(ctx, "--git-common-dir")
}

func (r *Repo) HeadSHA(ctx context.Context) (string, error) {
	return r.line(ctx, "rev-parse", "--verify", "HEAD")
}

func (r *Repo) ResolveRef(ctx context.Context, ref string) (string, bool, error) {
	sha, err := r.line(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", ref)
	if exitCode(err, 1) {
		return "", false, nil
	}
	return sha, err == nil, err
}

func (r *Repo) RefExists(ctx context.Context, ref string) (bool, error) {
	_, ok, err := r.ResolveRef(ctx, ref)
	return ok, err
}

func (r *Repo) configValues(ctx context.Context, args ...string) ([]string, error) {
	out, err := r.run(ctx, nil, append([]string{"config", "-z"}, args...)...)
	if exitCode(err, 1) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00"), nil
}

func (r *Repo) configValue(ctx context.Context, args ...string) (string, bool, error) {
	values, err := r.configValues(ctx, args...)
	if err != nil || len(values) == 0 {
		return "", false, err
	}
	return values[0], true, nil
}

func (r *Repo) ConfigGet(ctx context.Context, key string) (string, bool, error) {
	return r.configValue(ctx, "--get", key)
}

func (r *Repo) ConfigGetGlobal(ctx context.Context, key string) (string, bool, error) {
	return r.configValue(ctx, "--global", "--get", key)
}

func (r *Repo) ConfigGetLocal(ctx context.Context, key string) (string, bool, error) {
	return r.configValue(ctx, "--local", "--get", key)
}

func (r *Repo) ConfigGetPath(ctx context.Context, key string) (string, bool, error) {
	return r.configValue(ctx, "--path", "--get", key)
}

func (r *Repo) ConfigGetAll(ctx context.Context, key string) ([]string, error) {
	return r.configValues(ctx, "--get-all", key)
}

func (r *Repo) ConfigSet(ctx context.Context, key, value string) error {
	return r.command(ctx, "config", "--local", "--replace-all", key, value)
}

func (r *Repo) ConfigSetGlobal(ctx context.Context, key, value string) error {
	return r.command(ctx, "config", "--global", "--replace-all", key, value)
}

func (r *Repo) ConfigAdd(ctx context.Context, key, value string) error {
	return r.command(ctx, "config", "--local", "--add", key, value)
}

func (r *Repo) ConfigUnset(ctx context.Context, key string) error {
	err := r.command(ctx, "config", "--local", "--unset-all", key)
	if exitCode(err, 5) {
		return nil
	}
	return err
}

func (r *Repo) RemoteExists(ctx context.Context, remote string) (bool, error) {
	names, err := r.line(ctx, "remote")
	if err != nil {
		return false, err
	}
	for _, s := range strings.FieldsFunc(names, func(c rune) bool { return c == '\n' || c == '\r' }) {
		if s == remote {
			return true, nil
		}
	}
	return false, nil
}

func (r *Repo) Fetch(ctx context.Context, remote string, refspecs ...string) error {
	return r.command(ctx, append([]string{"fetch", "--", remote}, refspecs...)...)
}

func (r *Repo) Push(ctx context.Context, remote string, refspecs ...string) error {
	return r.command(ctx, append([]string{"push", "--", remote}, refspecs...)...)
}

func (r *Repo) UpdateRef(ctx context.Context, ref, sha string) error {
	return r.command(ctx, "update-ref", ref, sha)
}

func (r *Repo) DeleteRef(ctx context.Context, ref string) error {
	return r.command(ctx, "update-ref", "-d", ref)
}
