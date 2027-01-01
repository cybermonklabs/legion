package main

import (
	"context"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/coldstart"
)

func main() {
	if len(os.Args) < 2 || len(os.Args) > 3 {
		fmt.Fprintln(os.Stderr, "usage: buildtemplate {clock | <PostgreSQL socket directory>} [dispatch-seed binary]")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2:]); err != nil {
		fmt.Fprintf(os.Stderr, "buildtemplate: %v\n", err)
		os.Exit(1)
	}
}

func run(argument string, inputs []string) error {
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
	if len(inputs) == 1 {
		return coldstart.BuildTemplates(context.Background(), argument, name, inputs[0])
	}
	return nil
}
