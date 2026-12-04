package adapter

import (
	"path/filepath"
	"testing"
)

func TestCodexModelSources(t *testing.T) {
	for _, c := range []struct{ name, config, payload, want string }{
		{"payload", "model='configured'", `{"model":"payload","path":"f"}`, "payload"},
		{"single quotes", "model = 'configured' # default", `{"path":"f"}`, "configured"},
		{"double quotes", "model = \"configured\" # default", `{"path":"f"}`, "configured"},
		{"nested", "[profiles.dev]\nmodel = 'nested'", `{"path":"f"}`, "codex"},
		{"literal text", "notes = '''\nmodel = 'sample'\n'''\nmodel = 'configured'", `{"path":"f"}`, "configured"},
		{"basic text", "notes = \"\"\"\n[example]\n\"\"\"\nmodel = 'configured'", `{"path":"f"}`, "configured"},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			fixture(t, filepath.Join(home, ".codex", "config.toml"), c.config)
			a, _ := NewRegistry().Get("codex-cli")
			e, err := a.Parse(ParseInput{HomeDir: home, Stdin: []byte(c.payload), Args: []string{"invalid"}, Env: map[string]string{"CODEX_MODEL": "codex", "OPENAI_MODEL": "openai"}})
			if err != nil || e.Skip || e.Actor.Model != c.want {
				t.Fatalf("%+v %v", e, err)
			}
		})
	}
}
