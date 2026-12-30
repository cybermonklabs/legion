// Command faultbinaries checks the test binaries of Go planted faults against their baseline, as
// the models runner reads a declared Go test binary: each runs through test2json, the baseline must
// complete and pass the selected tests, and each fault binary must complete and fail one of them.
// A binary that does not start or does not complete its run is an error, not a caught fault.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

const usage = "usage: faultbinaries --test2json <test2json> --import-path <import path> --run <^(Test...)$> --baseline <binary> <fault binary>..."

var literalRun = regexp.MustCompile(`^\^(?:(` + manifest.Ident + `)|\((` + manifest.Ident + `(?:\|` + manifest.Ident + `)*)\))\$$`)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("faultbinaries", flag.ContinueOnError)
	flags.SetOutput(stderr)
	test2json := flags.String("test2json", "", "the test2json the binaries run through")
	importPath := flags.String("import-path", "", "the import path of the tested package")
	pattern := flags.String("run", "", "the anchored names of the tests to run")
	baseline := flags.String("baseline", "", "the baseline test binary")
	if err := flags.Parse(args); err != nil {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	match := literalRun.FindStringSubmatch(*pattern)
	if *test2json == "" || *importPath == "" || *baseline == "" || match == nil || flags.NArg() == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	expected := strings.Split(match[1]+match[2], "|")
	check := func(binary string) verdict.Verdict {
		env := checker.Environment()
		env["GO_TEST_WRAP"] = "0"
		for _, key := range []string{"GO_TEST_RUN_FROM_BAZEL", "TESTBRIDGE_TEST_ONLY", "TESTBRIDGE_TEST_RUNNER_FAIL_FAST", "TEST_TOTAL_SHARDS", "TEST_SHARD_INDEX"} {
			delete(env, key)
		}
		out := checker.Capture(ctx, checker.Command{
			Args:        []string{*test2json, "-t", "-p", *importPath, binary, "-test.v=test2json", "-test.count=1", "-test.paniconexit0", "-test.run=" + *pattern},
			Env:         env,
			SplitStderr: true,
			Timeout:     time.Minute,
		})
		v, _ := verdict.Go(out, expected, *importPath, false, false)
		return v
	}
	if v := check(*baseline); v.Status != verdict.Pass {
		fmt.Fprintf(stderr, "faultbinaries: the baseline %s does not pass %s: %s %s\n", *baseline, *pattern, v.Status, v.Detail)
		return 1
	}
	status := 0
	for _, binary := range flags.Args() {
		caught := verdict.Fault(check(binary))
		if caught.Status != verdict.Pass {
			fmt.Fprintf(stderr, "faultbinaries: %s is not caught by %s: %s %s\n", binary, *pattern, caught.Status, caught.Detail)
			status = 1
			continue
		}
		fmt.Fprintf(stdout, "faultbinaries: %s is %s\n", binary, caught.Detail)
	}
	return status
}
