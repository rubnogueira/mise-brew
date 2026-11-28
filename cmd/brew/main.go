// Command brew is a drop-in Homebrew CLI whose installs are performed by
// `mise bootstrap packages`.
package main

import (
	"os"

	"github.com/rubnogueira/mise-brew/internal/cli"
	"github.com/rubnogueira/mise-brew/internal/sandbox"
	"github.com/rubnogueira/mise-brew/internal/superenv"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == sandbox.HelperArg {
		sandbox.RunHelper() // the build sandbox's launcher (Linux); does not return
	}
	if len(os.Args) > 2 && os.Args[1] == superenv.Arg {
		superenv.Main(os.Args[2], os.Args[3:]) // superenv's cc shim; does not return
	}
	cli.Main()
}
