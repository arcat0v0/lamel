package integration_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arcat0v0/lamel/internal/crypto"
	"github.com/arcat0v0/lamel/internal/query"
)

type chaRepo struct {
	t              *testing.T
	bin, dir, home string
	env            []string
}

func chaNew(t *testing.T) chaRepo {
	t.Helper()
	r := chaRepo{t: t, bin: buildLamelBinary(t), dir: t.TempDir()}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(strings.ToUpper(entry), "=")
		if strings.HasPrefix(key, "GIT_") || strings.HasPrefix(key, "LAMEL_") || strings.HasPrefix(key, "XDG_") {
			continue
		}
		r.env = append(r.env, entry)
	}
	r = r.withHome(t.TempDir())
	r.env = append(r.env, "LAMEL_BIN="+filepath.ToSlash(r.bin), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
	r.git("init", "-b", "main")
	r.git("config", "user.name", "Alice")
	r.git("config", "user.email", "alice@example.test")
	return r
}

func (r chaRepo) withHome(home string) chaRepo {
	r.home = home
	r.env = append(slices.Clone(r.env), "HOME="+home, "USERPROFILE="+home, "GIT_CONFIG_GLOBAL="+filepath.Join(home, ".gitconfig"))
	return r
}

type chaResult struct {
	stdout, stderr string
	code           int
}

func (r chaRepo) run(input, program string, args ...string) chaResult {
	r.t.Helper()
	cmd := exec.Command(program, args...)
	cmd.Dir, cmd.Env, cmd.Stdin = r.dir, r.env, strings.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		r.t.Fatal(err)
	}
	return chaResult{stdout.String(), stderr.String(), cmd.ProcessState.ExitCode()}
}

func (r chaRepo) ok(input, program string, args ...string) chaResult {
	r.t.Helper()
	result := r.run(input, program, args...)
	if result.code != 0 {
		r.t.Fatalf("%s %v exited %d: %s", filepath.Base(program), args, result.code, result.stderr)
	}
	return result
}

func (r chaRepo) git(args ...string) string {
	r.t.Helper()
	return r.ok("", "git", args...).stdout
}

func (r chaRepo) cli(args ...string) string {
	r.t.Helper()
	return r.ok("", r.bin, args...).stdout
}

func (r chaRepo) record(adapter, payload string) string {
	r.t.Helper()
	return r.ok(payload, r.bin, "record", "--adapter", adapter).stdout
}

func chaWrite(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func chaRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (r chaRepo) write(name, content string) {
	r.t.Helper()
	chaWrite(r.t, filepath.Join(r.dir, name), content, 0600)
}

func (r chaRepo) commit(message string) string {
	r.t.Helper()
	r.git("add", "-A")
	r.git("commit", "-m", message)
	return strings.TrimSpace(r.git("rev-parse", "HEAD"))
}

func (r chaRepo) bare() string {
	r.t.Helper()
	bare := r.t.TempDir()
	r.git("init", "--bare", "-b", "main", bare)
	r.git("remote", "add", "origin", bare)
	return bare
}

type chaOwner struct{ kind, agent, model string }

func (r chaRepo) blame(path string, want ...chaOwner) {
	r.t.Helper()
	var doc query.BlameResult
	if err := json.Unmarshal([]byte(r.cli("blame", path, "--json")), &doc); err != nil {
		r.t.Fatal(err)
	}
	if doc.File != path || len(doc.Lines) != len(want) {
		r.t.Fatalf("%s: unexpected blame result %+v", path, doc)
	}
	for i, line := range doc.Lines {
		got := chaOwner{kind: string(line.Kind)}
		if line.Actor != nil {
			got.agent, got.model = line.Actor.Agent, line.Actor.Model
		}
		if line.Line != i+1 || got != want[i] {
			r.t.Errorf("%s line %d: got %+v, want %+v", path, line.Line, got, want[i])
		}
	}
}

func (r chaRepo) denied() {
	r.t.Helper()
	result := r.run("", r.bin, "blame", "secret.go", "--json")
	if result.code == 0 || !(strings.Contains(result.stderr, "decrypt") || strings.Contains(result.stderr, "age identity")) {
		r.t.Errorf("expected decryption failure, got exit %d: %s", result.code, result.stderr)
	}
}

func TestE2EAgeEncryptionRotationAndMigration(t *testing.T) {
	alice := chaNew(t)
	bare := alice.bare()
	alice.cli("init")
	alice.write("plain.go", "package plain\n")
	alice.record("claude-code", `{"hook_event_name":"PostToolUse","model":"m1","tool_name":"Write","tool_input":{"file_path":"plain.go"}}`)
	plain := alice.commit("Plaintext attribution")
	blob := strings.TrimSpace(alice.git("notes", "--ref=lamel", "list", plain))
	plaintext := alice.git("cat-file", "blob", blob)
	if !json.Valid([]byte(plaintext)) || !strings.Contains(plaintext, `"claude-code"`) {
		t.Fatal("expected a plaintext Claude attribution note")
	}
	alice.cli("init", "--encrypt", "--generate-key")
	if status := alice.git("status", "--porcelain", "--untracked-files=all"); status != "" {
		t.Fatalf("encryption changed working tree: %s", status)
	}
	alice.git("rev-parse", "--verify", "refs/notes/lamel-config")
	alice.write("secret.go", "package secret\n")
	alice.record("codex-cli", `{"hook_event_name":"PostToolUse","model":"m2","file_path":"secret.go"}`)
	secret := alice.commit("Encrypted attribution")
	alice.git("push", "-u", "origin", "main")
	remote := "--git-dir=" + bare
	if got := strings.TrimSpace(alice.git(remote, "notes", "--ref=lamel", "list", plain)); got != blob {
		t.Fatal("original plaintext note changed during migration")
	}
	blob = strings.TrimSpace(alice.git(remote, "notes", "--ref=lamel", "list", secret))
	raw := alice.git(remote, "cat-file", "blob", blob)
	if !strings.HasPrefix(raw, "age-encryption.org/v1\n") || strings.Contains(raw, `"codex-cli"`) || strings.Contains(raw, `"actors"`) || json.Valid([]byte(raw)) {
		t.Fatal("remote note lacks expected age encoding or contains plaintext")
	}
	owner := chaOwner{"ai", "codex-cli", "m2"}
	alice.blame("plain.go", chaOwner{"ai", "claude-code", "m1"})
	alice.blame("secret.go", owner)
	clone := alice.withHome(t.TempDir())
	clone.dir = t.TempDir()
	clone.git("clone", bare, ".")
	fetch := func() {
		t.Helper()
		clone.git("fetch", "origin", "+refs/notes/lamel:refs/notes/lamel", "+refs/notes/lamel-config:refs/notes/lamel-config")
	}
	fetch()
	clone.denied()
	wrongKey, err := crypto.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	wrong := clone
	wrong.env = append(slices.Clone(clone.env), "LAMEL_AGE_KEY="+wrongKey.PrivateKey)
	wrong.denied()
	bobKey := filepath.Join(t.TempDir(), "bob.key")
	generator := clone
	generator.dir = filepath.Dir(bobKey)
	var bobInfo, aliceInfo struct {
		Key string `json:"public_key"`
	}
	if err := json.Unmarshal([]byte(generator.cli("keys", "init", "--file", bobKey, "--json")), &bobInfo); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(alice.cli("keys", "list", "--json")), &aliceInfo); err != nil {
		t.Fatal(err)
	}
	bob := clone
	bob.env = append(slices.Clone(clone.env), "LAMEL_AGE_KEY_FILE="+bobKey)
	bob.git("config", "user.name", "Bob")
	bob.git("config", "user.email", "bob@example.test")
	bob.denied()
	alice.cli("keys", "add", bobInfo.Key, "--label", "bob")
	alice.cli("sync")
	fetch()
	bob.blame("secret.go", owner)
	bob.cli("keys", "remove", aliceInfo.Key)
	bob.cli("sync")
	alice.git("fetch", "origin")
	fetch()
	alice.denied()
	bob.blame("secret.go", owner)
}
func TestE2EFailOpenHooksAndNonDestructiveChaining(t *testing.T) {
	r := chaNew(t)
	bare := r.bare()
	hookPath := func(name string) string { return filepath.Join(r.dir, ".git", "hooks", name) }
	installCustom := func(name, code string) {
		t.Helper()
		chaWrite(t, hookPath(name), "#!/bin/sh\necho custom-"+name+" >> .git/"+name+".log\nexit "+code+"\n", 0755)
	}
	installCustom("post-commit", "0")
	installCustom("pre-push", "0")
	r.cli("init")
	post, push := chaRead(t, hookPath("post-commit")), chaRead(t, hookPath("pre-push"))
	r.cli("init")
	if chaRead(t, hookPath("post-commit")) != post || chaRead(t, hookPath("pre-push")) != push {
		t.Fatal("repeated init changed installed hooks")
	}
	record := func(name string) {
		t.Helper()
		r.write(name, "content "+name+"\n")
		r.cli("record", "--kind", "ai", "--agent", "custom", "--model", "m1", "--file", name)
	}
	record("tracked.txt")
	first := r.commit("Run chained hook")
	marker := func(name string) string { return chaRead(t, filepath.Join(r.dir, ".git", name+".log")) }
	if got := marker("post-commit"); got != "custom-post-commit\n" {
		t.Fatalf("post-commit marker %q", got)
	}
	r.git("push", "-u", "origin", "main")
	if got := marker("pre-push"); !strings.HasPrefix(got, "custom-pre-push\n") {
		t.Fatalf("pre-push marker %q", got)
	}
	r.git("--git-dir="+bare, "notes", "--ref=lamel", "list", first)
	r.blame("tracked.txt", chaOwner{"ai", "custom", "m1"})
	installCustom("pre-push", "7")
	r.cli("init")
	r.write("second.txt", "rejected change\n")
	r.commit("Rejected push")
	before := marker("pre-push")
	reject := r.run("", "git", "push", "origin", "main")
	if reject.code == 0 || marker("pre-push") != before+"custom-pre-push\n" || strings.TrimSpace(r.git("--git-dir="+bare, "rev-parse", "main")) != first {
		t.Fatal("custom hook did not reject branch update")
	}
	installCustom("pre-push", "0")
	r.cli("init")
	r.git("remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))
	r.git("update-ref", "refs/notes/lamel-config", "HEAD")
	record("broken.txt")
	r.git("add", "broken.txt")
	result := r.ok("", "git", "commit", "-m", "Commit with broken config")
	if !strings.Contains(result.stderr, "lamel: warning: post-commit") {
		t.Fatalf("missing post-commit warning: %s", result.stderr)
	}
	r.cli("sync", "--best-effort")
	r.git("remote", "set-url", "origin", bare)
	r.git("push", "origin", "main")
	if r.git("--git-dir="+bare, "rev-parse", "main") != r.git("rev-parse", "HEAD") {
		t.Fatal("branch was not published with corrupt config")
	}
}

func chaSetup(t *testing.T, r chaRepo) {
	t.Helper()
	configs := map[string]struct {
		path   string
		events []string
	}{
		"claude-code": {".claude/settings.json", []string{"PreToolUse", "PostToolUse"}},
		"codex-cli":   {".codex/hooks.json", []string{"PreToolUse", "PostToolUse", "Stop"}},
		"cursor":      {".cursor/hooks.json", []string{"afterFileEdit"}},
		"gemini-cli":  {".gemini/settings.json", []string{"AfterTool"}},
		"antigravity": {".gemini/config/hooks.json", []string{"PreToolUse", "PostToolUse"}},
		"omp":         {extOmpPath, nil},
		"pi":          {extPiPath, nil},
		"opencode":    {extOpenCodePath, nil},
	}
	claudePath := filepath.Join(r.home, configs["claude-code"].path)
	custom := `{"theme":"dark","hooks":{"PreToolUse":[{"matcher":"Read","hooks":[{"type":"command","command":"my-custom-hook"}]}]}}`
	chaWrite(t, claudePath, custom, 0600)
	checkInstall := func(raw string) {
		t.Helper()
		var changes []struct {
			Agent, Action string
			Path          string `json:"config_path"`
		}
		if err := json.Unmarshal([]byte(raw), &changes); err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, change := range changes {
			config, ok := configs[change.Agent]
			want := "create"
			if change.Agent == "claude-code" {
				want = "update"
			}
			if !ok || seen[change.Agent] || change.Action != want || change.Path != filepath.Join(r.home, config.path) {
				t.Fatalf("unexpected setup change %+v", change)
			}
			seen[change.Agent] = true
		}
		if len(seen) != len(configs) {
			t.Fatalf("incomplete setup: %v", seen)
		}
	}
	checkInstall(r.cli("setup", "--dry-run", "--json"))
	for agent, config := range configs {
		if agent == "claude-code" {
			continue
		}
		if _, err := os.Stat(filepath.Join(r.home, config.path)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("dry-run %s: %v", agent, err)
		}
	}
	if chaRead(t, claudePath) != custom {
		t.Fatal("dry-run modified Claude settings")
	}
	checkInstall(r.cli("setup", "--json"))
	snapshot := map[string]string{}
	for agent, config := range configs {
		body := chaRead(t, filepath.Join(r.home, config.path))
		snapshot[agent] = body
		if config.events == nil {
			if !strings.Contains(body, "lamel-managed-v1") {
				t.Errorf("%s script lacks managed marker", agent)
			}
			continue
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &doc); err != nil {
			t.Fatal(err)
		}
		section := "hooks"
		if agent == "antigravity" {
			section = "lamel"
		}
		var events map[string][]json.RawMessage
		if err := json.Unmarshal(doc[section], &events); err != nil {
			t.Fatal(err)
		}
		for _, event := range config.events {
			count := 0
			for _, entry := range events[event] {
				count += strings.Count(string(entry), "record --adapter "+agent+" ")
			}
			if count != 1 {
				t.Errorf("%s %s has %d lamel commands", agent, event, count)
			}
		}
		if agent == "claude-code" {
			var compact bytes.Buffer
			if err := json.Compact(&compact, doc["hooks"]); err != nil {
				t.Fatal(err)
			}
			if string(doc["theme"]) != `"dark"` || !strings.Contains(compact.String(), `"command":"my-custom-hook"`) {
				t.Fatal("lost existing Claude configuration")
			}
		}
	}
	var changes []struct{ Agent, Action string }
	if err := json.Unmarshal([]byte(r.cli("setup", "--json")), &changes); err != nil {
		t.Fatal(err)
	}
	for _, change := range changes {
		original, ok := snapshot[change.Agent]
		if !ok || change.Action != "unchanged" || chaRead(t, filepath.Join(r.home, configs[change.Agent].path)) != original {
			t.Fatalf("unexpected second setup result %+v", change)
		}
		delete(snapshot, change.Agent)
	}
	if len(snapshot) != 0 {
		t.Fatal("second setup omitted agents")
	}
}

func TestE2EAllSixAdaptersAndSetupIdempotency(t *testing.T) {
	r := chaNew(t)
	chaSetup(t, r)
	r.cli("init")
	r.write("cursor.txt", "original human line\noriginal cursor line\n")
	r.commit("Cursor baseline")
	claude := `{"hook_event_name":"PreToolUse","tool_name":"Write","model":"claude-model","tool_input":{"file_path":"claude.txt"}}`
	r.record("claude-code", claude)
	r.write("claude.txt", "Claude wrote this\n")
	r.record("claude-code", strings.Replace(claude, "PreToolUse", "PostToolUse", 1))
	r.write("codex.txt", "Codex stdin\n")
	r.record("codex-cli", `{"hook_event_name":"PostToolUse","file_path":"codex.txt","model":"stdin-model"}`)
	chaWrite(t, filepath.Join(r.home, ".codex", "config.toml"), "model = 'legacy-model'\n", 0600)
	r.write("legacy.txt", "Codex legacy\n")
	r.cli("record", "--adapter", "codex-cli", `{"type":"Stop","file_path":"legacy.txt"}`)
	r.write("cursor.txt", "untracked human change\noriginal cursor line\n")
	r.write("cursor.txt", "untracked human change\ncursor change\n")
	r.record("cursor", `{"hook_event_name":"afterFileEdit","file_path":"cursor.txt","model":"cursor-model","edits":[{"old_string":"original cursor line","new_string":"cursor change"}]}`)
	strict := func(adapter, payload, want string) {
		t.Helper()
		if got := r.record(adapter, payload); got != want {
			t.Errorf("%s stdout %q, want %q", adapter, got, want)
		}
	}
	r.write("gemini.txt", "Gemini wrote this\n")
	gemini := `{"hook_event_name":"AfterTool","tool_name":"write_file","model":"gemini-model","tool_input":{"file_path":"gemini.txt"}}`
	strict("gemini-cli", gemini, "{}\n")
	r.write("skipped.txt", "unrecorded\n")
	strict("gemini-cli", `{"hook_event_name":"AfterTool","tool_name":"read_file","model":"gemini-model","tool_input":{"file_path":"skipped.txt"}}`, "{}\n")
	gravity := `{"hookEventName":"PreToolUse","conversationId":"s","modelName":"gravity-model","toolCall":{"name":"write_file","args":{"Path":"gravity.txt"}}}`
	strict("antigravity", gravity, "{\"decision\":\"allow\"}\n")
	r.write("gravity.txt", "Antigravity wrote this\n")
	strict("antigravity", strings.Replace(gravity, "PreToolUse", "PostToolUse", 1), "{}\n")
	r.write("custom.txt", "generic AI\n")
	r.cli("record", "--kind", "ai", "--agent", "custom", "--model", "m1", "--file", "custom.txt")
	r.write("human.txt", "explicit human\n")
	r.cli("record", "--kind", "human", "--file", "human.txt")
	r.write("invalid.txt", "invalid event\n")
	invalid := r.run("", r.bin, "record", "--kind", "ai", "--agent", "custom", "--file", "invalid.txt")
	if invalid.code == 0 || !strings.Contains(invalid.stderr, "model") {
		t.Fatalf("missing model: exit %d, %s", invalid.code, invalid.stderr)
	}
	r.commit("Record adapter edits")
	unknown := chaOwner{kind: "unknown"}
	r.blame("claude.txt", chaOwner{"ai", "claude-code", "claude-model"})
	r.blame("codex.txt", chaOwner{"ai", "codex-cli", "stdin-model"})
	r.blame("legacy.txt", chaOwner{"ai", "codex-cli", "legacy-model"})
	r.blame("cursor.txt", unknown, chaOwner{"ai", "cursor", "cursor-model"})
	r.blame("gemini.txt", chaOwner{"ai", "gemini-cli", "gemini-model"})
	r.blame("skipped.txt", unknown)
	r.blame("gravity.txt", chaOwner{"ai", "antigravity", "gravity-model"})
	r.blame("custom.txt", chaOwner{"ai", "custom", "m1"})
	r.blame("human.txt", chaOwner{kind: "human"})
	r.blame("invalid.txt", unknown)
}
