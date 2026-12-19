package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/textout"
	"github.com/sjawhar/legion/tools/quality/internal/tools"
)

func newWarm(stdout io.Writer) *cobra.Command {
	var repo string
	cmd := &cobra.Command{
		Use:   "warm",
		Short: "Run golangci-lint over every Go module of HEAD, as the report runs it, so its cache holds every package for later reports",
		Long: "warm runs golangci-lint, at the report's pin and with HEAD's configuration, over the whole of every Go module of " +
			"HEAD's checked-out tree, as the report runs it on a side, and prints what it read. Its findings decide nothing: " +
			"it fills golangci-lint's own cache, which a report's base and head then read for every package they share with " +
			"HEAD. ci-caches.yaml runs it on each push to main, and pr-title restores the cache it saved. It exits 1 when " +
			"golangci-lint could not read a module.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runWarm(cmd.Context(), repo, stdout)
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "the repository's root (default: the root of the working directory's repository)")
	return cmd
}

// runWarm runs tools.WarmGolangci on the checked-out tree of the repository at dir, whose HEAD is
// both of the Env's commits, and prints what it read.
func runWarm(ctx context.Context, dir string, stdout io.Writer) error {
	repo, err := repoDir(ctx, dir)
	if err != nil {
		return err
	}
	head, err := gitx.Commit(ctx, repo, "HEAD")
	if err != nil {
		return err
	}
	temp, err := os.MkdirTemp("", "quality-warm-")
	if err != nil {
		return err
	}
	defer func() {
		if err := os.RemoveAll(temp); err != nil {
			log.Printf("quality: remove warm directory %s: %v", temp, err)
		}
	}()
	if temp, err = filepath.Abs(temp); err != nil {
		return err
	}
	env, err := run.NewEnv(ctx, repo, head, head, temp, run.DefaultCache())
	if err != nil {
		return err
	}
	start := time.Now()
	res, err := tools.WarmGolangci(ctx, env)
	if err != nil {
		return fmt.Errorf("golangci-lint over every Go module of %s: %w", head, err)
	}
	printer := textout.Printer{W: stdout}
	printer.Printf("golangci-lint %s read %d package patterns of every Go module of %s in %s, with %d findings\n",
		res.Version, res.Inputs, head, time.Since(start).Round(time.Second), len(res.Findings))
	if printer.Err != nil {
		return fmt.Errorf("write what warm read: %w", printer.Err)
	}
	return nil
}
