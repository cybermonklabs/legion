// Command legion-carry takes an open pull request's branch across the structural moves main made,
// in the branch owner's own git checkout or jj workspace, makes a move's moved files from its
// map, and prints what the specifier pass reads and resolves in a tree. Exit codes: 0 clean, 1
// refused or failed before anything was written (a usage error included, and for specifiers a
// file the specifier pass refuses), 2 conflicts left for the author, 3 failed after writing began.
// A SIGINT or SIGTERM ends a run's context, so the run stops through its deferred calls, which
// remove what it made for itself, and exits non-zero.
//
//	legion-carry [-C <dir>] [--base <sha>] [--no-commit] [<target>]
//	legion-carry apply [-C <dir>] [--kind-only] <id> [<onto>]
//	legion-carry specifiers [-C <dir>] [<revision>] [-- <path>...]
package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/moves/internal/carry"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

func main() {
	os.Exit(execute(os.Args[1:], os.Stdout, os.Stderr))
}

// usageError is a command line the program does not take. It is refused like any refusal (exit
// 1), never with exit 2, which means conflicts left.
type usageError struct{ err error }

func (u usageError) Error() string { return u.err.Error() }

// exited carries a run's exit code, whose report the run has already printed, out of cobra.
type exited struct{ code int }

func (exited) Error() string { return "exited" }

func execute(args []string, stdout, stderr io.Writer) int {
	// Go's own action on SIGINT and SIGTERM ends the process without running a deferred call, which
	// would leave the bridge's temporary directory and a first install's staging directory behind.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	root := newRoot(stdout, stderr)
	root.SetArgs(args)
	err := root.ExecuteContext(ctx)
	var usage usageError
	var done exited
	switch {
	case err == nil:
		return 0
	case errors.As(err, &done):
		return done.code
	case errors.As(err, &usage):
		return refuse.Print(stderr, &refuse.Refusal{Kind: "usage", Subject: "legion-carry", Reason: usage.Error(), Next: "`legion-carry --help` names each command and flag"})
	}
	return refuse.Print(stderr, err)
}

// finish turns a run's exit code into cobra's return.
func finish(code int) error {
	if code == 0 {
		return nil
	}
	return exited{code}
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
	var dir, base string
	var noCommit bool
	root := &cobra.Command{
		Use:   "legion-carry [<target>]",
		Short: "Merge the target into the checked-out branch, carrying the branch across the target's structural moves",
		Long: `Merge the target (default origin/main under git, main@origin under jj) into the branch
checked out in this checkout. Every move map the target added since the branch's merge base is
applied to the merge base and to the branch head, and the target is merged with the transformed
head over the transformed base in one merge. A clean merge is committed with the branch head as
its first parent; a conflict is left for you, staged under git and as a jj conflict under jj.

Exit codes: 0 clean, 1 refused or failed before anything was written, 2 conflicts left for you,
3 failed after writing began (the Next line says how to undo it).`,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			target := ""
			if len(args) == 1 {
				target = args[0]
			}
			result, err := carry.Run(cmd.Context(), carry.Options{Dir: dir, Target: target, Base: base, NoCommit: noCommit}, stdout)
			if err != nil {
				return finish(refuse.Print(stderr, err))
			}
			return finish(result.Exit)
		},
	}
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError{err} })
	root.CompletionOptions.DisableDefaultCmd = true
	root.PersistentFlags().StringVarP(&dir, "directory", "C", "", "the checkout to run in (default: the working directory)")
	root.Flags().StringVar(&base, "base", "", "the merge base to carry over, for a stacked branch whose parent squash-merged: the parent's last head this branch holds")
	root.Flags().BoolVar(&noCommit, "no-commit", false, "leave a clean merge for you to commit (staged under git; the working-copy commit under jj)")
	root.AddCommand(newApply(&dir, stdout, stderr), newSpecifiers(&dir, stdout, stderr))
	return root
}

func newApply(dir *string, stdout, stderr io.Writer) *cobra.Command {
	var kindOnly bool
	cmd := &cobra.Command{
		Use:   "apply <id> [<onto>]",
		Short: "Apply a move's map to the checkout's head, or take main forward in a move by applying it to main's tree",
		Long: `Apply the map tools/moves/registry/<id>/manifest.json, read from the checkout's head, to a
tree, and leave the result uncommitted for you to review and commit.

With no <onto>, the map applies to the head's own tree: this is how a move pull request makes its
moved files, after committing its map. With <onto> (main), the map applies to that commit's tree,
the map's registry directory is kept, and the result is left as the merge of <onto> into the move
(parents: the move, then <onto>): this is how a move takes main forward.

For a resolved whole-file carry, --kind-only applies only the map's kind transform, without its
patches or bazel_format. The resolved file already holds the patch choices the author kept.`,
		Args: usageArgs(cobra.RangeArgs(1, 2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			onto := ""
			if len(args) == 2 {
				onto = args[1]
			}
			if err := apply(cmd.Context(), *dir, args[0], onto, kindOnly, stdout); err != nil {
				return finish(refuse.Print(stderr, err))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&kindOnly, "kind-only", false, "split a resolved whole-file carry without applying patches or bazel_format")
	return cmd
}
