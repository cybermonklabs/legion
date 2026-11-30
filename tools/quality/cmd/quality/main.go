// Command quality reads this repository's census of file classes and reports what each standard
// linter finds on a change. Exit codes: 0 done, 1 a failure or UNKNOWN, 2 a usage error.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/prepush"
	"github.com/sjawhar/legion/tools/quality/internal/textout"
)

func main() {
	// A prepush run puts this program first on its steps' PATH as `docker`, the runner of the
	// pinned images CI's steps name (prepush.DockerMain), and last on it under the name of each
	// runner-image tool this machine lacks (prepush.MissingMain).
	if filepath.Base(os.Args[0]) == "docker" {
		os.Exit(prepush.DockerMain(os.Args[1:], os.Stdout, os.Stderr))
	}
	// A shell runs a program found on PATH under the bare name it was called by, so the shim is
	// known by that name and the run's shim directory, not by its path.
	if os.Getenv(prepush.MissingEnv) != "" && prepush.IsMissingShim(filepath.Base(os.Args[0])) {
		os.Exit(prepush.MissingMain(filepath.Base(os.Args[0]), os.Args[1:], os.Stderr))
	}
	// An interrupt, a terminate or a hangup cancels the command's context, so each child process
	// group ends with it (proc.RunCommand) instead of running on in the tree; a group a SIGKILL
	// leaves is ended by the next run (gitx.OpenTree).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	code := executeContext(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// usageError is a command line that names no command or flag the program has; it exits 2.
type usageError struct{ err error }

func (u usageError) Error() string { return u.err.Error() }

// failed is a command that ran and found a failure it has already printed; it exits 1.
type failed struct{}

func (failed) Error() string { return "failed" }

func execute(args []string, stdout, stderr io.Writer) int {
	return executeContext(context.Background(), args, stdout, stderr)
}

// executeContext runs the command line args under ctx.
func executeContext(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	root := newRoot(stdout, stderr)
	root.SetArgs(args)
	err := root.ExecuteContext(ctx)
	var usage usageError
	code := 1
	switch {
	case err == nil:
		return 0
	case errors.As(err, &usage):
		code = 2
	case errors.Is(err, failed{}):
		return 1
	}
	p := textout.Printer{W: stderr}
	p.Printf("quality: %v\n", err)
	if p.Err != nil {
		return 1
	}
	return code
}

func newRoot(stdout, stderr io.Writer) *cobra.Command {
	root := &cobra.Command{
		Use:           "quality",
		Short:         "Read the census of file classes and report each linter's findings on a change",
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
	root.AddCommand(newCensus(stdout, stderr), newReport(stdout), newPlant(stdout), newRuns(stdout), newReplay(stdout), newPrepush(stdout, stderr))
	return root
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

func newCensus(stdout, stderr io.Writer) *cobra.Command {
	var repo string
	cmd := &cobra.Command{
		Use:   "census",
		Short: "Print each class's count of tracked paths, and refuse a path with no class or an unknown one",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, err := repoDir(cmd.Context(), repo)
			if err != nil {
				return err
			}
			c, err := census.Check(cmd.Context(), dir)
			if err != nil {
				return err
			}
			p := textout.Printer{W: stdout}
			for _, class := range census.Table() {
				n := c.Counts[class.Name]
				if n == 0 {
					continue
				}
				if len(class.Tools) > 0 {
					p.Printf("%s\t%d\ttools: %s\n", class.Name, n, strings.Join(class.Tools, ", "))
				} else {
					p.Printf("%s\t%d\treason: %s\n", class.Name, n, class.Reason)
				}
			}
			p.Printf("%s\n", c.Line())
			if p.Err != nil {
				return fmt.Errorf("write census: %w", p.Err)
			}
			if len(c.Unclassified) == 0 && len(c.Unknown) == 0 {
				return nil
			}
			p.W = stderr
			for _, path := range c.Unclassified {
				p.Printf("no quality-class: %s\n", path)
			}
			for _, value := range sortedKeys(c.Unknown) {
				p.Printf("quality-class=%s, which no class of the table is, on: %s\n", value, strings.Join(c.Unknown[value], ", "))
			}
			if p.Err != nil {
				return fmt.Errorf("write census refusals: %w", p.Err)
			}
			return failed{}
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "the repository's root (default: the root of the working directory's repository)")
	return cmd
}

// repoDir returns dir as an absolute path, or the root of the repository that holds the working
// directory.
func repoDir(ctx context.Context, dir string) (string, error) {
	if dir != "" {
		return filepath.Abs(dir)
	}
	out, err := gitx.Run(ctx, ".", nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return string(bytes.TrimSpace(out)), nil
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
