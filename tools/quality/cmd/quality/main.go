// Command quality reads this repository's census of file classes and reports what each standard
// linter finds on a change. Exit codes: 0 done, 1 a failure or UNKNOWN, 2 a usage error.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/quality/internal/census"
)

func main() {
	os.Exit(execute(os.Args[1:], os.Stdout, os.Stderr))
}

// usageError is a command line that names no command or flag the program has; it exits 2.
type usageError struct{ err error }

func (u usageError) Error() string { return u.err.Error() }

// failed is a command that ran and found a failure it has already printed; it exits 1.
type failed struct{}

func (failed) Error() string { return "failed" }

func execute(args []string, stdout, stderr io.Writer) int {
	root := newRoot(stdout, stderr)
	root.SetArgs(args)
	err := root.Execute()
	var usage usageError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &usage):
		fmt.Fprintf(stderr, "quality: %v\n", err)
		return 2
	case errors.Is(err, failed{}):
		return 1
	default:
		fmt.Fprintf(stderr, "quality: %v\n", err)
		return 1
	}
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
	root.AddCommand(newCensus(stdout, stderr), newReport(stdout), newPlant(stdout), newRuns(stdout), newReplay(stdout))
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
		RunE: func(_ *cobra.Command, _ []string) error {
			dir, err := repoDir(repo)
			if err != nil {
				return err
			}
			c, err := census.Check(dir)
			if err != nil {
				return err
			}
			for _, class := range census.Table() {
				n := c.Counts[class.Name]
				if n == 0 {
					continue
				}
				if len(class.Tools) > 0 {
					fmt.Fprintf(stdout, "%s\t%d\ttools: %s\n", class.Name, n, strings.Join(class.Tools, ", "))
				} else {
					fmt.Fprintf(stdout, "%s\t%d\treason: %s\n", class.Name, n, class.Reason)
				}
			}
			fmt.Fprintln(stdout, c.Line())
			if len(c.Unclassified) == 0 && len(c.Unknown) == 0 {
				return nil
			}
			for _, p := range c.Unclassified {
				fmt.Fprintf(stderr, "no quality-class: %s\n", p)
			}
			for _, value := range sortedKeys(c.Unknown) {
				fmt.Fprintf(stderr, "quality-class=%s, which no class of the table is, on: %s\n", value, strings.Join(c.Unknown[value], ", "))
			}
			return failed{}
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "the repository's root (default: the root of the working directory's repository)")
	return cmd
}

// repoDir returns dir, or the root of the repository that holds the working directory.
func repoDir(dir string) (string, error) {
	if dir != "" {
		return dir, nil
	}
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", fmt.Errorf("git rev-parse --show-toplevel: %v", err)
	}
	return string(bytes.TrimSpace(out)), nil
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
