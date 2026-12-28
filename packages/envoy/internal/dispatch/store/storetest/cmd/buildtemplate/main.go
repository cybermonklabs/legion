package main

import (
	"fmt"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: buildtemplate clock | <PostgreSQL socket directory>")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintf(os.Stderr, "buildtemplate: %v\n", err)
		os.Exit(1)
	}
}

func run(argument string) error {
	if argument == "clock" {
		at, err := storetest.BazelTemplateTime()
		if err != nil {
			return err
		}
		fmt.Println(at.Unix())
		return nil
	}
	name, err := storetest.BuildBazelTemplate(argument)
	if err != nil {
		return err
	}
	fmt.Printf("buildtemplate: built %s for the Bazel snapshot\n", name)
	return nil
}
