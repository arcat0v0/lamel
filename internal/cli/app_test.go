package cli_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/arcat0v0/lamel/internal/cli"
)

func TestAppVersionAndHelp(t *testing.T) {
	t.Run("version text output", func(t *testing.T) {
		var out, errOut bytes.Buffer
		app := cli.NewApp("0.1.0-dev", &out, &errOut)
		code := app.Run([]string{"version"})
		if code != 0 {
			t.Fatalf("expected exit 0, got %d (stderr=%q)", code, errOut.String())
		}
		if !strings.Contains(out.String(), "lamel 0.1.0-dev") {
			t.Fatalf("unexpected stdout: %q", out.String())
		}
	})

	t.Run("version json output", func(t *testing.T) {
		var out, errOut bytes.Buffer
		app := cli.NewApp("0.1.0-dev", &out, &errOut)
		code := app.Run([]string{"version", "--json"})
		if code != 0 {
			t.Fatalf("expected exit 0, got %d (stderr=%q)", code, errOut.String())
		}
		var payload struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		}
		if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
			t.Fatalf("invalid json output %q: %v", out.String(), err)
		}
		if payload.Name != "lamel" || payload.Version != "0.1.0-dev" {
			t.Fatalf("unexpected payload: %+v", payload)
		}
	})

	t.Run("help on empty args", func(t *testing.T) {
		var out, errOut bytes.Buffer
		app := cli.NewApp("0.1.0-dev", &out, &errOut)
		code := app.Run(nil)
		if code != 0 {
			t.Fatalf("expected exit 0, got %d", code)
		}
		if !strings.Contains(out.String(), "Usage:") {
			t.Fatalf("expected usage text, got %q", out.String())
		}
	})

	t.Run("unknown command fails with non-zero code", func(t *testing.T) {
		var out, errOut bytes.Buffer
		app := cli.NewApp("0.1.0-dev", &out, &errOut)
		code := app.Run([]string{"nonexistent"})
		if code == 0 {
			t.Fatalf("expected non-zero exit code")
		}
		if !strings.Contains(errOut.String(), "unknown command") {
			t.Fatalf("unexpected stderr: %q", errOut.String())
		}
	})
}
