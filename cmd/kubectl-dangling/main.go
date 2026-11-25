// Command kubectl-dangling finds Kubernetes references that point to nothing.
package main

import (
	"os"

	"github.com/mrthankyou/kubectl-dangling/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
