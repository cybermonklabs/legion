package main

import (
	"flag"
	"fmt"
	"io"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

func runTaggedTests(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("bazel-shards tagged-tests", flag.ContinueOnError)
	flags.SetOutput(stderr)
	tag := flags.String("tag", "", "the Go build tag whose tests the filter runs")
	root := flags.String("root", defaultRoot(), "the root of the checkout, which targets and relative directories are read from")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *tag == "" || flags.NArg() == 0 {
		fmt.Fprintf(stderr, "bazel-shards tagged-tests: takes --tag and at least one target or directory\n%s", usage)
		return 2
	}
	filter, err := configurations.TaggedFilter(*root, *tag, flags.Args())
	if err != nil {
		fmt.Fprintf(stderr, "bazel-shards tagged-tests: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, filter)
	return 0
}
