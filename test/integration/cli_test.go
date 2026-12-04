package integration_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func buildLamelBinary(t *testing.T) string {
	t.Helper()
	binName := "lamel"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)
	cmd := exec.Command("go", "build", "-o", binPath, "../../cmd/lamel")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go build failed: %v\n%s", err, string(out))
	}
	return binPath
}

func initIsolatedRepo(t *testing.T) (string, []string) {
	t.Helper()
	root := t.TempDir()
	homeDir := filepath.Join(root, "home")
	repoDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(homeDir, 0o755); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}

	env := append(
		os.Environ(),
		"HOME="+homeDir,
		"USERPROFILE="+homeDir,
		"GIT_CONFIG_GLOBAL="+filepath.Join(homeDir, ".gitconfig"),
		"GIT_CONFIG_NOSYSTEM=1",
	)

	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}

	runGit("init", "-b", "main")
	runGit("config", "user.name", "Test Developer")
	runGit("config", "user.email", "dev@example.com")

	return repoDir, env
}

func TestCLIBinaryVersionInIsolatedGitRepo(t *testing.T) {
	binPath := buildLamelBinary(t)
	repoDir, env := initIsolatedRepo(t)

	cmd := exec.Command(binPath, "version", "--json")
	cmd.Dir = repoDir
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("lamel version --json failed: %v", err)
	}

	var payload struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(out, &payload); err != nil {
		t.Fatalf("invalid json output %q: %v", string(out), err)
	}
	if payload.Name != "lamel" || payload.Version == "" {
		t.Fatalf("unexpected version payload: %+v", payload)
	}
}
