package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
)

// playwrightVersion is the @playwright/test that packages/dispatch/package.json and bun.lock pin.
const playwrightVersion = "1.64.1"

func newPlaywright(opts *options, _, stderr io.Writer) *cobra.Command {
	var bun, bunx string
	cmd := &cobra.Command{
		Use:   "playwright",
		Short: "Capture Playwright's JSON report of one row that fails on its first try and passes on its retry",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.resolve(); err != nil {
				return err
			}
			return opts.capturePlaywright(cmd.Context(), stderr, bun, bunx)
		},
	}
	cmd.Flags().StringVar(&bun, "bun", "bun", "the bun binary, which installs @playwright/test")
	cmd.Flags().StringVar(&bunx, "bunx", "bunx", "the bunx binary, which runs playwright")
	return cmd
}

// capturePlaywright installs @playwright/test into a scratch directory (never into the
// repository), copies capture-playwright's config and spec there, and runs them with the JSON
// reporter writing to PLAYWRIGHT_JSON_OUTPUT_FILE.
func (o *options) capturePlaywright(ctx context.Context, stderr io.Writer, bun, bunx string) error {
	out := filepath.Join(o.testdata, "playwright")
	if err := freshDir(out); err != nil {
		return err
	}
	work := filepath.Join(o.scratch, "playwright")
	if err := freshDir(work); err != nil {
		return err
	}
	r := &recorder{stderr: stderr}
	manifest := map[string]any{"name": "bazel-capture-playwright", "private": true}
	data, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(work, "package.json"), data, 0o644); err != nil {
		return err
	}
	r.note("write %s/package.json: %s", work, data)
	if err := r.expect(ctx, command{dir: work, args: []string{bun, "add", "--exact", "@playwright/test@" + playwrightVersion}}, 0); err != nil {
		return err
	}
	for _, name := range []string{"playwright.config.ts", "marker.spec.ts"} {
		if err := copyFile(filepath.Join(o.testdata, "capture-playwright", name), filepath.Join(work, name)); err != nil {
			return err
		}
	}
	r.note("copy capture-playwright/playwright.config.ts and capture-playwright/marker.spec.ts into %s", work)
	markers := filepath.Join(work, "markers")
	if err := freshDir(markers); err != nil {
		return err
	}
	report := filepath.Join(out, "report.json")
	run := command{
		dir:  work,
		env:  []string{"PLAYWRIGHT_JSON_OUTPUT_FILE=" + report, "CAPTURE_MARKER_DIR=" + markers},
		args: []string{bunx, "playwright", "test", "--reporter=json"},
	}
	if err := r.expect(ctx, run, 0); err != nil {
		return err
	}
	if err := requireRetriedPass(report); err != nil {
		return err
	}
	return r.write(out, "Playwright "+playwrightVersion+"'s --reporter=json report of capture-playwright/marker.spec.ts with retries: 1: the one row fails on its first try and passes on its retry.")
}

// requireRetriedPass fails unless the report's one test has two results: failed, then passed.
func requireRetriedPass(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var report struct {
		Suites []struct {
			Specs []struct {
				Tests []struct {
					Status  string `json:"status"`
					Results []struct {
						Retry  int    `json:"retry"`
						Status string `json:"status"`
					} `json:"results"`
				} `json:"tests"`
			} `json:"specs"`
		} `json:"suites"`
	}
	if err := json.Unmarshal(data, &report); err != nil {
		return err
	}
	for _, suite := range report.Suites {
		for _, spec := range suite.Specs {
			for _, t := range spec.Tests {
				if len(t.Results) == 2 && t.Results[0].Status == "failed" && t.Results[1].Status == "passed" && t.Status == "flaky" {
					return nil
				}
				return fmt.Errorf("%s: the test's status is %q with %d results, and the capture needs a flaky row: failed, then passed", path, t.Status, len(t.Results))
			}
		}
	}
	return fmt.Errorf("%s has no test", path)
}
