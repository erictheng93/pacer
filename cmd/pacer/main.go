// Command pacer paces parallel work by local AI agents.
package main

import (
	"os"

	"github.com/erictheng93/pacer/internal/cli"
)

// version is set by the release build with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	os.Exit(cli.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, version))
}
