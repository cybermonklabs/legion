package main

import (
	"fmt"
	"io"
	"slices"

	"github.com/spf13/cobra"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/runner"
	"github.com/cybermonklabs/legion/tools/models/internal/selection"
)

// build-go fills a Go build cache with what run's Go tests compile, so a leg that restores the
// cache compiles only what changed since the fill. No workflow at this head runs it.
func newBuildGo(dir string, stdout, stderr io.Writer) *cobra.Command {
	return &cobra.Command{Use: "build-go [model...]", Short: "Build the models' Go test binaries as run builds them, running no test", RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		root, catalog, err := loadCatalog(ctx, dir)
		if err != nil {
			return err
		}
		models := catalog.Models()
		if len(args) != 0 {
			for _, id := range args {
				if !slices.ContainsFunc(models, func(m manifest.Model) bool { return m.ID == id }) {
					return usageError{fmt.Errorf("build-go: unknown model %s", id)}
				}
			}
			models = slices.DeleteFunc(models, func(m manifest.Model) bool { return !slices.Contains(args, m.ID) })
		}
		packages := &selection.Packages{Root: root, Run: checker.Capture}
		r := runner.Runner{Root: root, Stdout: stdout, Stderr: stderr, Packages: packages.List}
		return r.BuildGo(ctx, models)
	}}
}
