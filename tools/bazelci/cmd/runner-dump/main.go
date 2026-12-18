// Scratch (INFRA-8856 traced run): print LEGION_RUNNER_TOOLS's value, the files it hashes, as JSON.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/sjawhar/legion/tools/bazelci/runtimeinputs"
)

func main() {
	host, err := runtimeinputs.CurrentHost()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	value, err := runtimeinputs.Runner(host)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := json.NewEncoder(os.Stdout).Encode(value); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
