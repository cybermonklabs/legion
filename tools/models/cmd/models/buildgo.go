package main

import (
	"fmt"
	"io"
	"slices"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/runner"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

// build-go writes the Go test binaries run executes for the models' Go tests (Runner.BuildGo) into
// --out, which run then executes in place of go test where MODELS_GO_BINARIES names that directory.
// The airlock model's Bazel action (//packages/envoy/internal/cipher/proxyrules:airlock_go_binaries)
// runs it.
func newBuildGo(dir string, stdout, stderr io.Writer) *cobra.Command {
	var out string
	cmd := &cobra.Command{Use: "build-go --out DIR [model...]", Short: "Build the Go test binaries the models' checks run, fuzz builds and Go faults' included, into DIR", RunE: func(cmd *cobra.Command, args []string) error {
		if out == "" {
			return usageError{fmt.Errorf("build-go: --out names no directory")}
		}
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
		return r.BuildGo(ctx, models, out)
	}}
	cmd.Flags().StringVar(&out, "out", "", "the directory to write the test binaries into")
	return cmd
}
