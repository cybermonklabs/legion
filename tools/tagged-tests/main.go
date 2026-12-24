package main

import (
	"flag"
	"fmt"
	"io"
	"os"
)

const usage = "usage: tagged-tests --tag <tag> <package directory>"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("tagged-tests", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, usage) }
	tag := flags.String("tag", "", "the build tag whose tests to name")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *tag == "" || flags.NArg() != 1 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	pattern, err := TaggedFilter(".", *tag, []string{flags.Arg(0)})
	if err != nil {
		fmt.Fprintf(stderr, "tagged-tests: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, pattern)
	return 0
}
