package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
)

type App struct {
	version string
	stdout  io.Writer
	stderr  io.Writer
}

func NewApp(version string, stdout, stderr io.Writer) *App {
	return &App{
		version: version,
		stdout:  stdout,
		stderr:  stderr,
	}
}

func (a *App) Run(args []string) int {
	if len(args) == 0 {
		a.printUsage()
		return 0
	}

	switch args[0] {
	case "help", "-h", "--help":
		a.printUsage()
		return 0
	case "version":
		return a.runVersion(args[1:])
	default:
		fmt.Fprintf(a.stderr, "lamel: unknown command %q\n", args[0])
		return 2
	}
}

func (a *App) runVersion(args []string) int {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	asJSON := fs.Bool("json", false, "output as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if *asJSON {
		payload := struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		}{
			Name:    "lamel",
			Version: a.version,
		}
		enc := json.NewEncoder(a.stdout)
		if err := enc.Encode(payload); err != nil {
			fmt.Fprintf(a.stderr, "lamel: %v\n", err)
			return 1
		}
		return 0
	}

	fmt.Fprintf(a.stdout, "lamel %s\n", a.version)
	return 0
}

func (a *App) printUsage() {
	fmt.Fprint(a.stdout, `Usage: lamel <command> [flags]

Commands:
  version    Show lamel version
  help       Show this help message
`)
}
