// Command failed-targets writes the merge bot's failed-target file for one test leg of ci.yaml:
// each target the leg's ordinary run failed, and every repository file it reads, in the format of
// the bot's cause reader (packages/envoy/internal/dispatch/mergebot, FailedTargetsFile).
//
//	failed-targets --leg <dir> --part <file> --out <file> [--workspace <dir>] [--bazel <cmd>]
//	               [--startup-flag <flag>]... [--query-flag <flag>]... [--also <label>]...
//	               [--load-budget <duration>]
//
// It reads <dir>/ordinary/bep.json and <dir>/ordinary/status, which .github/scripts/ci-leg.sh
// writes, and runs `bazel query 'deps(<the failed targets>)'` and, for each failed target,
// `bazel query 'buildfiles(deps(<target>))'` in the workspace, so each target's inputs hold the
// Starlark files its own packages load and no other's. A leg whose run failed no target writes
// nothing. It exits 2 on a usage error and 1 when the file cannot be written; a file it writes
// says by its complete field whether it names every failed target and every file each reads.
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
	flags.StringVar(&o.out, "out", "", "the failed-target file to write")
	flags.StringVar(&o.workspace, "workspace", defaultWorkspace(), "the checkout, where the query runs and whose packages and files are read (default: the one bazel run names, else .)")
	flags.StringVar(&o.bazel, "bazel", "bazel", "the bazel command")
	flags.Var((*repeated)(&o.startup), "startup-flag", "a Bazel startup option (repeatable)")
	flags.Var((*repeated)(&o.query), "query-flag", "an option of the query (repeatable)")
	flags.DurationVar(&o.loadBudget, "load-budget", 5*time.Minute, "how long to ask for each failed target's loads alone; past it the rest are asked together")
	flags.Var((*repeated)(&o.also), "also", "a target whose files every failed target reads (repeatable)")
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
