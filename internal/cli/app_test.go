package cli_test

import (
	"bytes"
	"encoding/json"
	"runtime/debug"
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

	t.Run("version with full build metadata", func(t *testing.T) {
		var out, errOut bytes.Buffer
		info := cli.BuildInfo{
			Version: "v0.1.0",
			Commit:  "8fec3cdb26d4fa2ea18af54fa3371b2eb91bd19447844b59d70838fbfc501ac5",
			Date:    "2026-12-04T12:00:00Z",
		}
		app := cli.NewApp(info.Version, &out, &errOut).WithBuildInfo(info)
		if code := app.Run([]string{"version"}); code != 0 {
			t.Fatalf("expected exit 0, got %d (stderr=%q)", code, errOut.String())
		}
		want := "lamel v0.1.0 (commit 8fec3cdb26d4, built 2026-12-04T12:00:00Z)\n"
		if out.String() != want {
			t.Fatalf("got %q, want %q", out.String(), want)
		}

		out.Reset()
		if code := app.Run([]string{"version", "--json"}); code != 0 {
			t.Fatalf("expected exit 0, got %d (stderr=%q)", code, errOut.String())
		}
		var payload struct {
			Name    string `json:"name"`
			Version string `json:"version"`
			Commit  string `json:"commit"`
			Date    string `json:"date"`
		}
		if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		if payload.Name != "lamel" || payload.Version != "v0.1.0" || payload.Commit != info.Commit || payload.Date != info.Date {
			t.Fatalf("unexpected json payload: %+v", payload)
		}
	})
}

func TestResolveBuildInfo(t *testing.T) {
	t.Run("ldflags take precedence over debug build info", func(t *testing.T) {
		bi := &debug.BuildInfo{
			Main: debug.Module{Version: "v0.0.1"},
			Settings: []debug.BuildSetting{
				{Key: "vcs.revision", Value: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
				{Key: "vcs.time", Value: "2026-01-01T00:00:00Z"},
				{Key: "vcs.modified", Value: "true"},
			},
		}
		got := cli.ResolveBuildInfo("v0.2.0", "1234567890abcdef", "2026-12-04T12:00:00Z", bi)
		if got.Version != "v0.2.0" || got.Commit != "1234567890abcdef" || got.Date != "2026-12-04T12:00:00Z" {
			t.Fatalf("unexpected build info: %+v", got)
		}
	})

	t.Run("falls back to module version and dirty vcs info", func(t *testing.T) {
		bi := &debug.BuildInfo{
			Main: debug.Module{Version: "(devel)"},
			Settings: []debug.BuildSetting{
				{Key: "vcs.revision", Value: "8fec3cdb26d4fa2ea18af54fa3371b2eb91bd19447844b59d70838fbfc501ac5"},
				{Key: "vcs.time", Value: "2026-12-04T12:00:00Z"},
				{Key: "vcs.modified", Value: "true"},
			},
		}
		got := cli.ResolveBuildInfo("dev", "", "", bi)
		if got.Version != "dev" || got.Commit != "8fec3cdb26d4fa2ea18af54fa3371b2eb91bd19447844b59d70838fbfc501ac5-dirty" || got.Date != "2026-12-04T12:00:00Z" {
			t.Fatalf("unexpected build info: %+v", got)
		}
		want := "lamel dev (commit 8fec3cdb26d4-dirty, built 2026-12-04T12:00:00Z)"
		if got.Text() != want {
			t.Fatalf("got %q, want %q", got.Text(), want)
		}
	})

	t.Run("uses go install module version when dev", func(t *testing.T) {
		bi := &debug.BuildInfo{Main: debug.Module{Version: "v0.1.0"}}
		got := cli.ResolveBuildInfo("", "", "", bi)
		if got.Version != "v0.1.0" || got.Commit != "" || got.Date != "" {
			t.Fatalf("unexpected build info: %+v", got)
		}
		if got.Text() != "lamel v0.1.0" {
			t.Fatalf("got %q", got.Text())
		}
	})
}
