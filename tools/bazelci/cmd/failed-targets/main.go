// Command failed-targets writes the merge bot's failed-target file for one test leg of ci.yaml:
// each target the leg's ordinary run failed, and every repository file it reads, as
// cievidence.FailedTargetsFile. It leaves out failed_input_keys, which only the bot's
// identical-input retry reads, against a record of main that nothing publishes yet.
//
//	failed-targets --leg <dir> --part <file> --out <file> [--workspace <dir>] [--bazel <cmd>]
//	               [--startup-flag <flag>]... [--query-flag <flag>]... [--also <label>]...
//	               [--load-budget <duration>] [--limit <bytes>]
//	failed-targets --go-events <file>... --go-module <dir> --out <file> [--go <cmd>]
//	               [--go-flag <flag>]... [--workspace <dir>] [--limit <bytes>]
//
// With --leg it reads <dir>/ordinary/bep.json and <dir>/ordinary/status, which
// .github/scripts/ci-leg.sh writes, and runs `bazel query 'deps(<the failed targets>)'` and, for
// each failed target while --load-budget lasts, `bazel query 'buildfiles(deps(<target>))'` in the
// workspace, so each target's inputs hold the Starlark files its own packages load; the targets
// left past the budget are asked together and each holds the union. A leg whose run failed no
// target writes nothing.
//
// With --go-events it reads a native envoy-go leg (.github/scripts/native-attribute.sh): the go
// test -json events of its failed test step, and `go list -deps -test -json` of each failed
// package in the module's directory <dir>, under the leg's build flags (--go-flag). Each failed
// package is a target, whose inputs are the files go builds of it and of each package of the
// repository it imports, and every file under its own directory. That file is never complete
// (native.go says why), and it runs no Bazel.
//
// A failed target whose inputs do not read whole is left out. A file past --limit
// (cievidence.FailedTargetsLimit, the bound the bot reads) keeps the failed targets whose entries
// are smallest that fit. A file that leaves a target out says it is not complete. It exits 2 on a
// usage error and 1 when the file cannot be written, or when not one failed target fits within
// the limit.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := execute(ctx, os.Args, os.Stdout, os.Stderr)
	stop()
	os.Exit(status)
}

// usageError is a command line the program cannot run; it exits 2.
type usageError struct{ err error }

func (u usageError) Error() string { return u.err.Error() }

// repeated is a flag given any number of times, each value kept in order.
type repeated []string

func (r *repeated) String() string { return strings.Join(*r, " ") }

func (r *repeated) Set(v string) error {
	*r = append(*r, v)
	return nil
}

func execute(ctx context.Context, argv []string, stdout, stderr io.Writer) int {
	o := &failedOptions{}
	flags := flag.NewFlagSet("failed-targets", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&o.leg, "leg", "", "the leg's evidence directory")
	flags.StringVar(&o.part, "part", "", "the leg's target labels")
	flags.Var((*repeated)(&o.goEvents), "go-events", "a native leg's go test -json events (repeatable)")
	flags.StringVar(&o.goModule, "go-module", "", "the native leg's Go module, its directory under the workspace")
	flags.StringVar(&o.gocmd, "go", "go", "the go command")
	flags.Var((*repeated)(&o.goFlags), "go-flag", "a build flag of the native leg's go test, such as -race (repeatable)")
	flags.StringVar(&o.out, "out", "", "the failed-target file to write")
	flags.StringVar(&o.workspace, "workspace", defaultWorkspace(), "the checkout, where the query runs and whose packages and files are read (default: the one bazel run names, else .)")
	flags.StringVar(&o.bazel, "bazel", "bazel", "the bazel command")
	flags.Var((*repeated)(&o.startup), "startup-flag", "a Bazel startup option (repeatable)")
	flags.Var((*repeated)(&o.query), "query-flag", "an option of the query (repeatable)")
	flags.DurationVar(&o.loadBudget, "load-budget", 5*time.Minute, "how long to ask for each failed target's loads alone; past it the rest are asked together")
	flags.Var((*repeated)(&o.also), "also", "a target whose files every failed target reads (repeatable)")
	flags.IntVar(&o.limit, "limit", cievidence.FailedTargetsLimit, "the most bytes the file may hold: the bound the merge bot reads")
	if err := flags.Parse(argv[1:]); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "failed-targets: no arguments are taken, and %q was given\n", flags.Args())
		return 2
	}
	err := o.run(ctx, stdout, stderr)
	if err == nil {
		return 0
	}
	fmt.Fprintf(stderr, "failed-targets: %v\n", err)
	var usage usageError
	if errors.As(err, &usage) {
		return 2
	}
	return 1
}
