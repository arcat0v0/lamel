package main

import (
	"os"

	"lamel/internal/cli"
)

var version = "0.1.0-dev"

func main() {
	app := cli.NewApp(version, os.Stdout, os.Stderr)
	os.Exit(app.Run(os.Args[1:]))
}
