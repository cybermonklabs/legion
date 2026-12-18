package main

import (
	"log"
	"os"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/tools"
)

func newWarm() *cobra.Command {
	var repo string
	cmd := &cobra.Command{
		Use:   "warm",
		Short: "Run golangci-lint over every Go module of the tree as the report runs it, keeping no finding, to fill its caches",
		Long: "warm runs golangci-lint, with the binary, the calls and the GOFLAGS the report uses, over every package of every Go " +
			"module of the work tree at HEAD, with the tree's own .golangci.yml, and keeps no finding. It leaves golangci-lint's " +
			"analysis cache and the Go build cache filled, which .github/workflows/ci-caches.yaml saves on main for the quality " +
			"job to restore. It exits 1 when golangci-lint cannot read a module.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			dir, err := repoDir(ctx, repo)
			if err != nil {
				return err
			}
			temp, err := os.MkdirTemp("", "quality-warm-")
			if err != nil {
				return err
			}
			defer func() {
				if err := os.RemoveAll(temp); err != nil {
					log.Printf("quality: remove %s: %v", temp, err)
				}
			}()
			env, err := run.NewEnv(ctx, dir, "HEAD", "HEAD", temp, run.DefaultCache())
			if err != nil {
				return err
			}
			return tools.WarmGolangci(ctx, env, dir)
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "the repository's root, checked out at HEAD (default: the root of the working directory's repository)")
	return cmd
}
