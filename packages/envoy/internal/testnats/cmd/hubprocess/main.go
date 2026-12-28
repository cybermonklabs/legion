//go:build unix

package main

import (
	"fmt"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func main() {
	if err := testnats.ServeHub(); err != nil {
		fmt.Fprintln(os.Stderr, "hubprocess:", err)
		os.Exit(1)
	}
}
