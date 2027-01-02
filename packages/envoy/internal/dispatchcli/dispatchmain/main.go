// Command dispatchmain is the Go dispatch: the frame of internal/dispatchcli with the declarations
// of dispatchwire/tools and the command groups that groups.go lists.
package main

import (
	"os"

	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func main() {
	stdio := dispatchcli.Stdio{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}
	os.Exit(dispatchcli.Main(os.Args[1:], os.Getenv, stdio, tools.All(), groups...))
}
