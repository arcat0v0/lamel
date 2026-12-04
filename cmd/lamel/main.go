package main

import (
	"os"
	"runtime/debug"

	"github.com/arcat0v0/lamel/internal/cli"
)

var (
	version = "dev"
	commit  = ""
	date    = ""
)

func main() {
	bi, _ := debug.ReadBuildInfo()
	info := cli.ResolveBuildInfo(version, commit, date, bi)
	app := cli.NewApp(info.Version, os.Stdout, os.Stderr).WithBuildInfo(info).WithStdin(os.Stdin)
	os.Exit(app.Run(os.Args[1:]))
}
