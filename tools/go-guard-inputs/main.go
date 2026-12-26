package main

import (
	"fmt"
	"os"

	"github.com/sjawhar/envoy/testguardinputs"
)

func main() {
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: go-guard-inputs <go> <bundle> <checkout>")
		os.Exit(2)
	}
	goBin, bundle, checkout := os.Args[1], os.Args[2], os.Args[3]
	listing, err := testguardinputs.List(goBin, checkout, []string{"-p", "4", "-trimpath"}, testguardinputs.Patterns())
	if err == nil {
		err = testguardinputs.Write(bundle, checkout, listing)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "go-guard-inputs:", err)
		os.Exit(1)
	}
}
