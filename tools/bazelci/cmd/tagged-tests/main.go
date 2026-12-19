// Command tagged-tests prints the -test.run pattern of the tests of one Go package that a build
// tag selects: the tests of its files constrained by `//go:build <tag>`, alone or in a disjunction
// of bare tags such as `<tag> || other`, or by `//go:build <tag> && testhooks`, as TaggedFilter
// (tagged.go) reads them, with its refusals: a file whose constraint names the tag in another
// shape, and a package with no test so constrained. The public test of a tagged Go
// wrapper (bazel/go/defs.bzl, go_tagged_test) runs it over the package's test files when the test
// runs, so no list of the tag's tests is written into a BUILD file.
//
// Usage:
//
//	tagged-tests --tag <tag> <package directory>
//
// The directory is absolute, or relative to the working directory (a test's is the runfiles root
// of the main repository, where a package's test files are at its path when the test holds them
// in its data). It prints one line, the pattern `^(A|B)$`, and exits 0; on a refusal it prints the
// reason on stderr and exits 1; on a wrong usage it exits 2.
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
