package hook

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

func (m *Manager) Install(ctx context.Context, bin string) ([]InstallResult, error) {
	dir, err := m.HooksDir(ctx)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	var results []InstallResult
	for _, name := range []string{HookPostCommit, HookPostRewrite, HookPrePush} {
		path := filepath.Join(dir, name)
		action, err := installHook(path, name, filepath.ToSlash(bin))
		if err != nil {
			return results, fmt.Errorf("%s: %w", path, err)
		}
		results = append(results, InstallResult{name, path, action})
	}
	return results, nil
}

func (m *Manager) Status(ctx context.Context) (bool, string, bool, error) {
	dir, custom, err := m.resolveHooksDir(ctx)
	if err != nil {
		return false, "", false, err
	}
	return allHooksInstalled(dir), dir, custom, nil
}

func (m *Manager) EnsureDefaultHooks(ctx context.Context, bin string) (AutoInstallResult, error) {
	dir, custom, err := m.resolveHooksDir(ctx)
	if err != nil {
		return AutoInstallResult{}, err
	}
	if allHooksInstalled(dir) {
		return AutoInstallResult{HooksDir: dir, Installed: true, Custom: custom}, nil
	}
	if custom {
		return AutoInstallResult{HooksDir: dir, Installed: false, Skipped: true, Custom: true}, nil
	}
	results, err := m.Install(ctx, bin)
	if err != nil {
		return AutoInstallResult{HooksDir: dir, Custom: custom, Results: results}, err
	}
	return AutoInstallResult{HooksDir: dir, Installed: true, Custom: custom, Results: results}, nil
}

func (m *Manager) resolveHooksDir(ctx context.Context) (string, bool, error) {
	path, set, err := m.repo.ConfigGetPath(ctx, "core.hooksPath")
	if err != nil {
		return "", false, err
	}
	common, err := m.repo.CommonGitDir(ctx)
	if err != nil {
		return "", false, err
	}
	if !set {
		return filepath.Join(common, "hooks"), false, nil
	}
	var dir string
	if filepath.IsAbs(path) {
		dir = filepath.Clean(path)
	} else {
		root, err := m.repo.TopLevel(ctx)
		if err != nil {
			return "", false, err
		}
		dir = filepath.Join(root, path)
	}
	return dir, !isWithinDir(common, dir), nil
}

func isWithinDir(parent, target string) bool {
	p, err := filepath.Abs(parent)
	if err != nil {
		return false
	}
	t, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	if rp, err := filepath.EvalSymlinks(p); err == nil {
		p = rp
	}
	if rt, err := filepath.EvalSymlinks(t); err == nil {
		t = rt
	}
	rel, err := filepath.Rel(p, t)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func allHooksInstalled(dir string) bool {
	for _, name := range []string{HookPostCommit, HookPostRewrite, HookPrePush} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !strings.Contains(string(data), BlockStart) {
			return false
		}
	}
	return true
}

func installHook(path, name, bin string) (string, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "created", writeHook(path, "#!/bin/sh\n"+block(name, bin, "", false), 0755)
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("expected a regular hook file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	updated, action, err := editHook(string(data), name, bin)
	if err != nil {
		return "", err
	}
	mode := info.Mode().Perm()
	if updated == string(data) && (runtime.GOOS == "windows" || mode&0111 == 0111) {
		return "unchanged", nil
	}
	return action, writeHook(path, updated, mode|0111)
}

func writeHook(path, content string, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".lamel-hook-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(content)
	if err == nil {
		err = f.Chmod(mode)
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

var exitLine = regexp.MustCompile(`^exit(?:[ \t]+([0-9]+|\$\?|\$[a-zA-Z_][a-zA-Z_0-9]*|"\$(?:\?|[a-zA-Z_][a-zA-Z_0-9]*)"))?(?:[ \t]+#.*)?$`)

var shellInterpreter = regexp.MustCompile(`^#![ \t]*(?:[^ \t]*[/])?(?:env[ \t]+(?:-S[ \t]+)?)?(?:sh|ash|bash|dash|ksh|zsh)(?:[ \t]|$)`)

func trailingExit(lines []string) (int, string) {
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		match := exitLine.FindStringSubmatch(line)
		if match != nil {
			return i, strings.Trim(match[1], "\"")
		}
		break
	}
	return len(lines), ""
}

func editHook(content, name, bin string) (string, string, error) {
	first, _, _ := strings.Cut(content, "\n")
	if strings.IndexByte(content, 0) >= 0 || (strings.HasPrefix(first, "#!") && !shellInterpreter.MatchString(strings.TrimSpace(first))) {
		return "", "", fmt.Errorf("hook requires a POSIX-compatible shell script")
	}
	lines := strings.SplitAfter(content, "\n")
	start, end := -1, -1
	for i, line := range lines {
		switch strings.TrimRight(line, "\r\n") {
		case BlockStart:
			if start >= 0 || end >= 0 {
				return "", "", fmt.Errorf("ambiguous hook markers")
			}
			start = i
		case BlockEnd:
			if start < 0 || end >= 0 {
				return "", "", fmt.Errorf("unexpected end marker")
			}
			end = i
		}
	}
	if start >= 0 {
		if end < 0 {
			return "", "", fmt.Errorf("missing end marker")
		}
		tail := lines[end+1:]
		_, operand := trailingExit(tail)
		hasTail := strings.TrimSpace(strings.Join(tail, "")) != ""
		return strings.Join(lines[:start], "") + block(name, bin, operand, hasTail) + strings.Join(tail, ""), "updated", nil
	}
	i, operand := trailingExit(lines)
	before := strings.Join(lines[:i], "")
	if before != "" && !strings.HasSuffix(before, "\n") {
		before += "\n"
	}
	return before + block(name, bin, operand, i < len(lines)) + strings.Join(lines[i:], ""), "chained", nil
}

func block(name, bin, operand string, restore bool) string {
	fallback := "'" + strings.ReplaceAll(bin, "'", "'\\''") + "'"
	run := "\"$_lamel_bin\" hook " + name + " \"$@\" || true"
	if name == HookPrePush {
		allowed := "[ \"$_lamel_exit\" -eq 0 ]"
		if operand != "" && operand != "$?" {
			allowed += " && [ \"" + operand + "\" -eq 0 ]"
		}
		run = "if " + allowed + " && [ -z \"${LAMEL_PRE_PUSH_ACTIVE:-}\" ]; then\n        LAMEL_PRE_PUSH_ACTIVE=1 " + run + "\n    fi"
	}
	finish := "exit \"$_lamel_exit\""
	if restore {
		finish = "(exit \"$_lamel_exit\")"
	}
	return BlockStart + "\n" + `_lamel_exit=$?
_lamel_bin=${LAMEL_BIN:-}
if [ -z "$_lamel_bin" ]; then
    _lamel_bin=$(command -v lamel) || _lamel_bin=
fi
if [ -z "$_lamel_bin" ]; then
    _lamel_fallback=` + fallback + `
    if [ -f "$_lamel_fallback" ]; then _lamel_bin=$_lamel_fallback; fi
fi
if [ -n "$_lamel_bin" ]; then
    ` + run + `
fi
` + finish + "\n" + BlockEnd + "\n"
}
