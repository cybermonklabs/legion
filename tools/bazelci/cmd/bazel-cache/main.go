// Command bazel-cache reads CI execution evidence:
//
//   - ran reads a run's invocation directories, or a job's results artifact for each invocation
//     directory in it, and prints, for each target an invocation requested, whether it failed,
//     ran or a cache served it, and compares the targets that were not served with a list
//     (ran.go); with --diff it instead compares the spawn input keys of a baseline run's
//     invocations with the current run's (ran_diff.go);
//   - verdict reads one native BEP file and an explicit requested-label file, retaining confirmed
//     check failures even when later evidence is incomplete (verdict.go);
//   - daily compares two distinct invocations' JSON-lines BEP files against an explicit target
//     list, rejects reuse in the second invocation, and keeps each target's evidence pair (daily.go);
//   - cases reads test legs' evidence artifacts and compares, case by case, the Playwright report of
//     each browser target's cached run with its run from nothing (cases.go).
//
// Exit codes: 0 done, 1 a failure (for ran --compare or ran --diff, a difference; for daily, a
// difference, replayed invocation, reused fresh result or incomplete evidence; for cases, a
// difference or a report it cannot read), 2 a usage error. verdict reports
// PASS, FAIL and INCOMPLETE in JSON and exits 0 for each. Only verdict --follow exits 3 for a
// confirmed native failure whose marker write failed; other CLI errors are never check verdicts.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := execute(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(status)
}

// usageError is a command line the program cannot run: a command, argument or flag it does not
// have, a flag it needs and was not given, or a flag's value it cannot take; it exits 2.
type usageError struct{ err error }

func (u usageError) Error() string { return u.err.Error() }

func execute(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	root := newRoot(stdout, stderr)
	root.SetArgs(args)
	return commandStatus(root.ExecuteContext(ctx), stderr)
}

func commandStatus(err error, stderr io.Writer) int {
	if err == nil {
		return 0
	}
	fmt.Fprintf(stderr, "bazel-cache: %s\n", plain(err.Error()))
	var unrecorded *unrecordedFailureError
	if errors.As(err, &unrecorded) {
		return 3
	}
	var usage usageError
	if errors.As(err, &usage) {
		return 2
	}
	return 1
}

// usageArgs makes an argument validator's refusal a usage error.
func usageArgs(check cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := check(cmd, args); err != nil {
			return usageError{err}
		}
		return nil
	}
}

func newRoot(stdout, stderr io.Writer) *cobra.Command {
	root := &cobra.Command{
		Use:           "bazel-cache",
		Short:         "Read native verdicts and target execution, and compare cached and fresh BEPs and Playwright reports",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError{err} })
	root.CompletionOptions.DisableDefaultCmd = true
	root.AddCommand(newRan(stdout), newVerdict(stdout), newDaily(stdout), newCases(stdout))
	return root
}
