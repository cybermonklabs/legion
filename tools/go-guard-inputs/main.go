package main

import (
	"fmt"
	"os"

	"github.com/sjawhar/envoy/testguardinputs"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: go-guard-inputs <bundle> <checkout>")
		os.Exit(2)
	}
	if err := testguardinputs.Write(os.Args[1], os.Args[2], os.Stdin); err != nil {
		fmt.Fprintln(os.Stderr, "go-guard-inputs:", err)
		os.Exit(1)
	}
}
