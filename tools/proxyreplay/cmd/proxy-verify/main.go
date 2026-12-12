// Command proxy-verify checks a file tree against a response record.
// Exit codes: 0 matching tree, 1 mismatch or read failure, 2 invalid arguments.
package main

import (
	"os"

	"github.com/sjawhar/legion/tools/proxyreplay"
)

func main() {
	os.Exit(proxyreplay.ExecuteVerify(os.Args[1:], os.Stdout, os.Stderr))
}
