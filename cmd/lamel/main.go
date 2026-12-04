package main

import (
	"os"

	"github.com/arcat0v0/lamel/internal/cli"
)

var version = "0.1.0-dev"

func main() {
	app := cli.NewApp(version, os.Stdout, os.Stderr).WithStdin(os.Stdin)
	os.Exit(app.Run(os.Args[1:]))
}
