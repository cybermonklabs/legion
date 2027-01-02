package main

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit/compat"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func program(stdout *bytes.Buffer) dispatchcli.Stdio {
	return dispatchcli.Stdio{Stdin: strings.NewReader(""), Stdout: stdout, Stderr: &bytes.Buffer{}}
}

func liveCatalogue(t *testing.T) *compat.Catalogue {
	t.Helper()
	catalogue, err := compat.FromProgram(dispatchcli.NewProgram(func(string) string { return "" }, program(&bytes.Buffer{}), tools.All(), groups...))
	if err != nil {
		t.Fatal(err)
	}
	if len(catalogue.Commands) == 0 {
		t.Fatal("UNKNOWN: the dispatch catalogue holds no command, so nothing was compared")
	}
	return catalogue
}

// TestCompatibilityDiff is spec check c-review-gate part (1) for dispatch. Before the first Go
// release of dispatch it checks the live catalogue against the migration rows that its command
// groups register. After that release, COMPAT_RELEASED_CATALOGUES names the catalogue of each
// supported release, and the head is compared with each. Under Bazel the diff is written to the
// test's undeclared outputs.
func TestCompatibilityDiff(t *testing.T) {
	t.Parallel()
	releases, err := compat.LoadReleases(os.Getenv("COMPAT_RELEASED_CATALOGUES"))
	if err != nil {
		t.Fatal(err)
	}
	head := liveCatalogue(t)
	results := compat.Verify(t, compat.Input{
		Head: head, Table: compat.TableOf(head), Releases: releases,
		RecordDir: os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"),
	})
	if len(results.Reports) == 0 {
		t.Error("UNKNOWN: the diff gave no report")
	}
	for _, report := range results.Reports {
		if len(report.Checked) == 0 {
			t.Errorf("UNKNOWN: the diff against %s checked no form of the migration table", report.Baseline)
		}
	}
}

func first(t *testing.T, c *compat.Catalogue, what string, match func(compat.Command) bool) *compat.Command {
	t.Helper()
	for i := range c.Commands {
		if match(c.Commands[i]) {
			return &c.Commands[i]
		}
	}
	t.Fatalf("UNKNOWN: no dispatch command has %s, so the plant cannot run", what)
	return nil
}

// TestCompatibilityDiffPartTwo is spec check c-review-gate part (2) on a scratch copy of the
// dispatch catalogue, with the head as the baseline. Each plant picks the first command of the
// catalogue that it can change. A new required flag, a smaller set of accepted values, a removed
// output field and a changed exit code each fail when no row names them and pass when one does; a
// new optional flag passes. The negative control plants the smaller set on a table with no row.
func TestCompatibilityDiffPartTwo(t *testing.T) {
	t.Parallel()
	head := liveCatalogue(t)
	table := compat.TableOf(head)
	withValues := func(cmd compat.Command) bool {
		return slices.ContainsFunc(cmd.Flags, func(f compat.Flag) bool { return len(f.Values) > 1 })
	}
	smaller := func(c *compat.Catalogue) string {
		cmd := first(t, c, "a flag with two or more accepted values", withValues)
		at := slices.IndexFunc(cmd.Flags, func(f compat.Flag) bool { return len(f.Values) > 1 })
		cmd.Flags[at].Values = cmd.Flags[at].Values[:1]
		return strings.Join(cmd.Path, " ")
	}
	cases := []struct {
		name  string
		plant func(*compat.Catalogue) string
		fails bool
	}{
		{"new required flag", func(c *compat.Catalogue) string {
			cmd := first(t, c, "a path", func(cmd compat.Command) bool { return len(cmd.Path) > 0 })
			cmd.Flags = append(cmd.Flags, compat.Flag{Name: "planted", Type: "string", Required: true})
			return strings.Join(cmd.Path, " ")
		}, true},
		{"smaller set of accepted values", smaller, true},
		{"removed output field", func(c *compat.Catalogue) string {
			cmd := first(t, c, "an output field", func(cmd compat.Command) bool { return len(cmd.OutputFields) > 0 })
			cmd.OutputFields = slices.Clone(cmd.OutputFields[1:])
			return strings.Join(cmd.Path, " ")
		}, true},
		{"changed exit code", func(c *compat.Catalogue) string {
			cmd := first(t, c, "an exit code", func(cmd compat.Command) bool { return len(cmd.ExitCodes) > 0 })
			last := len(cmd.ExitCodes) - 1
			cmd.ExitCodes[last].Code = 99
			return strings.Join(cmd.Path, " ")
		}, true},
		{"new optional flag", func(c *compat.Catalogue) string {
			cmd := first(t, c, "a path", func(cmd compat.Command) bool { return len(cmd.Path) > 0 })
			cmd.Flags = append(cmd.Flags, compat.Flag{Name: "planted", Type: "string"})
			return strings.Join(cmd.Path, " ")
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scratch := head.Clone()
			path := tc.plant(scratch)
			bare := compat.Diff(head, scratch, table)
			if bare.Failed() != tc.fails {
				t.Fatalf("failed %t, want %t:\n%s", bare.Failed(), tc.fails, bare.Text(table))
			}
			if !tc.fails {
				return
			}
			old := "dispatch " + path + " --planted"
			named := append(slices.Clone(table), compat.Row{Old: old, Class: compat.Retired, New: []string{old + " --json"}})
			for _, change := range bare.Breaking {
				named[len(named)-1].Names = append(named[len(named)-1].Names, change.Key)
			}
			if report := compat.Diff(head, scratch, named); report.Failed() {
				t.Fatalf("a row that names each change still fails:\n%s", report.Text(named))
			}
			t.Logf("%s fails with no row:\n%s", path, bare.Text(table))
		})
	}
	scratch := head.Clone()
	smaller(scratch)
	if negative := compat.Diff(head, scratch, nil); !negative.Failed() {
		t.Fatalf("negative control: a smaller set of accepted values on a table with no row passed:\n%s", negative.Text(nil))
	}
}

// TestTheWholeCatalogueCarriesEveryToolDeclaration runs help --json on the program that main
// builds: its member tools holds each declaration of dispatchwire/tools once, in catalogue order.
func TestTheWholeCatalogueCarriesEveryToolDeclaration(t *testing.T) {
	t.Parallel()
	var stdout bytes.Buffer
	if code := dispatchcli.Main([]string{"help", "--json"}, func(string) string { return "" }, program(&stdout), tools.All(), groups...); code != 0 {
		t.Fatalf("help --json: exit %d", code)
	}
	var catalogue struct {
		Tools []struct {
			Tool  string            `json:"tool"`
			Steps []json.RawMessage `json:"steps"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &catalogue); err != nil {
		t.Fatalf("help --json: %v", err)
	}
	want := tools.All()
	if len(want) == 0 {
		t.Fatal("UNKNOWN: dispatchwire/tools declares no tool")
	}
	if len(catalogue.Tools) != len(want) {
		t.Fatalf("help --json prints %d tools, and dispatchwire/tools declares %d", len(catalogue.Tools), len(want))
	}
	for i, decl := range want {
		if got := catalogue.Tools[i]; got.Tool != decl.Tool || len(got.Steps) != len(decl.Steps) {
			t.Errorf("tool %d: printed %s with %d steps, declared %s with %d", i, got.Tool, len(got.Steps), decl.Tool, len(decl.Steps))
		}
	}
	t.Logf("help --json prints %d tool declarations", len(catalogue.Tools))
}
