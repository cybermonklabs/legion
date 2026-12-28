package main

import (
	"fmt"
	"os"

	"github.com/cybermonklabs/legion/tools/lintbaseline"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "go-packages" {
		if err := lintbaseline.GoPackages(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "could not finish: %v\n", err)
			os.Exit(2)
		}
		return
	}
	os.Exit(lintbaseline.Run(os.Args[1:], os.Stdin, os.Stdout))
}
