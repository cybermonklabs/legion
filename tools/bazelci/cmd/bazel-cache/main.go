// Command bazel-cache is the remote cache's program in CI (dispatch://INFRA-7803):
//
//   - upload writes one ci.yaml run's attempt into the bucket after the run, from the run's
//     paired invocation artifacts, as .github/workflows/cache-upload.yaml runs it from main's
//     checkout (upload.go says what it writes and in which order);
//   - ran prints, for each target an invocation requested, whether it ran or a cache served it,
//     and compares the targets that ran with a list (ran.go);
//   - bundle collects one invocation into its two artifacts with bep.Bundle (bundle.go);
//   - daily compares each test spawn of a daily audit-mode run with the entry the cache holds for
//     its inputs, as the last step of each of the run's jobs that runs Bazel (daily.go).
//
// Exit codes: 0 done, 1 a failure (for ran --compare, a difference; for daily, a difference or a
// missing comparison), 2 a usage error.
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
	err := root.ExecuteContext(ctx)
	if err == nil {
		return 0
	}
	fmt.Fprintf(stderr, "bazel-cache: %v\n", err)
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
		Short:         "Write a CI run's cache entries into the bucket, read which targets ran, collect an invocation's artifacts, and compare a daily run with the cache",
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
	root.AddCommand(newUpload(stdout), newRan(stdout), newBundle(stdout), newDaily(stdout))
	return root
}
