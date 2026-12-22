package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/replay"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/runs"
	"github.com/sjawhar/legion/tools/quality/internal/tools"
)

// parseDay reads a YYYY-MM-DD flag as midnight UTC; a value of another shape is a usage error.
func parseDay(flag, value string) (time.Time, error) {
	day, err := time.Parse(time.DateOnly, value)
	if err != nil {
		return time.Time{}, usageError{fmt.Errorf("--%s %q is not a date of the form YYYY-MM-DD", flag, value)}
	}
	return day, nil
}

func newRuns(stdout io.Writer) *cobra.Command {
	var since, repo string
	cmd := &cobra.Command{
		Use:   "runs",
		Short: "Read the newest quality report of each pull request since a day, and print each tool's counts",
		Long: "runs lists the quality-report artifacts of the repository since --since, fetches each one its store under the cache " +
			"lacks (and never again), keeps the newest run of each pull request, and prints, for each tool, the pull requests whose " +
			"run selected it, the PARTIAL, FAILED and skipped runs, the sums of new and fixed findings, and the median and largest time. It " +
			"fetches nothing while 5,000 or fewer calls of the hour's GitHub API budget remain.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if since == "" {
				return usageError{fmt.Errorf("--since is required")}
			}
			day, err := parseDay("since", since)
			if err != nil {
				return err
			}
			return runs.Run(cmd.Context(), runs.Options{
				Repo: repo, Since: day, Store: filepath.Join(run.DefaultCache(), "runs"), GH: "gh", Out: stdout,
			})
		},
	}
	cmd.Flags().StringVar(&since, "since", "", "the window's first day, YYYY-MM-DD")
	cmd.Flags().StringVar(&repo, "repo", "cybermonklabs/legion", "the repository, owner/name")
	return cmd
}

func newReplay(stdout io.Writer) *cobra.Command {
	var since, until, repo, stops string
	cmd := &cobra.Command{
		Use:   "replay",
		Short: "Run the two stops, the census and the ShellCheck error gate, over the pull requests that merged into main in a window",
		Long: "replay reads the first-parent commits of origin/main whose commit time is in [--since, --until), and runs the census " +
			"stop (a path the commit adds with no class, under the census as it stood at the window's start) and the ShellCheck stop " +
			"(an error-severity finding new in a shell file the commit adds or changes) over each, and prints each pull request a " +
			"stop refuses.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if since == "" || until == "" {
				return usageError{fmt.Errorf("--since and --until are required")}
			}
			from, err := parseDay("since", since)
			if err != nil {
				return err
			}
			to, err := parseDay("until", until)
			if err != nil {
				return err
			}
			var chosen []string
			for _, s := range strings.Split(stops, ",") {
				s = strings.TrimSpace(s)
				if s != "census" && s != "shellcheck" {
					return usageError{fmt.Errorf("--stops names %q; the stops are census and shellcheck", s)}
				}
				chosen = append(chosen, s)
			}
			dir, err := repoDir(cmd.Context(), repo)
			if err != nil {
				return err
			}
			censusFile, err := os.ReadFile(filepath.Join(dir, ".gitattributes"))
			if err != nil {
				return err
			}
			temp, err := os.MkdirTemp("", "quality-replay-")
			if err != nil {
				return err
			}
			defer func() {
				if err := os.RemoveAll(temp); err != nil {
					log.Printf("quality: remove replay directory %s: %v", temp, err)
				}
			}()
			_, err = replay.Run(cmd.Context(), replay.Options{
				Repo: dir, Ref: "origin/main", Since: from, Until: to, Stops: chosen, Census: censusFile,
				ShellCheck: func(ctx context.Context, dir string, files []string) ([]diag.Finding, error) {
					return tools.ShellCheck(ctx, dir, files, "error")
				},
				Temp: temp, Out: stdout,
			})
			return err
		},
	}
	cmd.Flags().StringVar(&since, "since", "", "the window's first day, YYYY-MM-DD (from its midnight UTC)")
	cmd.Flags().StringVar(&until, "until", "", "the day after the window's last day, YYYY-MM-DD (to its midnight UTC)")
	cmd.Flags().StringVar(&repo, "repo", "", "the repository's root (default: the root of the working directory's repository)")
	cmd.Flags().StringVar(&stops, "stops", "census,shellcheck", "the stops to replay, comma-separated")
	return cmd
}
