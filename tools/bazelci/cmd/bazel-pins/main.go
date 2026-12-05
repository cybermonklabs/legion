// Command bazel-pins prints the worker image's build arguments from the one place each pin lives
// (R17 of dispatch://INFRA-7803/spec), one `--build-arg NAME=value` line each:
//
//	bazel-pins build-args [-root <the repository's root>]
//
// It reads .github/ci-tools.yaml, go.work, MODULE.bazel.lock and .bun-version under the root (the
// working directory by default); tools/bazelci/pins says which value each argument takes.
// .github/workflows/worker-image.yaml hands the lines to its build and push step, and
// //packages/daemon:worker_image hands them to `docker buildx build`. It exits 1 with the reason
// when a pin cannot be read, and 2 on a usage error.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/legion/tools/bazelci/pins"
)

const usage = "usage: bazel-pins build-args [-root <the repository's root>]"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "build-args" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	flags := flag.NewFlagSet("bazel-pins build-args", flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", ".", "the repository's root, which holds the files the pins are read from")
	if err := flags.Parse(args[1:]); err != nil {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	in, err := pins.ReadInputs(*root)
	if err != nil {
		fmt.Fprintf(stderr, "bazel-pins: %v\n", err)
		return 1
	}
	buildArgs, err := pins.BuildArgs(in)
	if err != nil {
		fmt.Fprintf(stderr, "bazel-pins: %v\n", err)
		return 1
	}
	for _, arg := range buildArgs {
		fmt.Fprintln(stdout, arg)
	}
	return 0
}
