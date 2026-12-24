package main

import (
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: buildtemplate <PostgreSQL socket directory>")
		os.Exit(2)
	}
	name, err := storetest.BuildBazelTemplate(os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "buildtemplate: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("buildtemplate: built %s for the Bazel snapshot\n", name)
}
