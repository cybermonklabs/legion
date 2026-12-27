package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
	"github.com/sjawhar/envoy/internal/dispatch/tables/contractstore"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

type stringsFlag []string

func (f *stringsFlag) String() string { return strings.Join(*f, ",") }
func (f *stringsFlag) Set(value string) error {
	*f = append(*f, value)
	return nil
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("contractcheck", flag.ContinueOnError)
	flags.SetOutput(stderr)
	summarize := flags.Bool("summarize", false, "generate typed execution and independent coverage artifacts")
	comparisonRole := flags.String("comparison-role", "", "historical comparison role: base or previous-release")
	bindingOut := flags.String("binding-out", "", "comparison revision, source and artifact binding JSON output")
	root := flags.String("source-root", "", "original historical repository root or standalone module")
	revision := flags.String("revision", "", "full historical commit id")
	summaryOut := flags.String("summary-out", "", "execution summary JSON output")
	coverageOut := flags.String("coverage-out", "", "independent execution account JSON output")
	goos := flags.String("goos", "linux", "historical build GOOS")
	goarch := flags.String("goarch", "amd64", "historical build GOARCH")
	var tags, patterns stringsFlag
	flags.Var(&tags, "tag", "historical Go build tag; repeatable")
	flags.Var(&patterns, "pattern", "historical package pattern; repeatable, default every program that opens Dispatch's database")
	var sides comparison
	flags.StringVar(&sides.editedMigrations, "edited-migrations", "", "path to the edited-migrations executable")
	flags.StringVar(&sides.postgres, "postgres", "", "path to the PostgreSQL 18 postgres executable")
	flags.StringVar(&sides.migrationsBase, "migrations-base", "", "state file of @envoy_migrations_base")
	flags.StringVar(&sides.contractBase, "contract-base", "", "state file of @dispatch_contract_base")
	flags.StringVar(&sides.pinnedSource, "pinned-source", "", "original pinned release source tar archive")
	flags.StringVar(&sides.base.summary, "base-summary", "", "historical change-base execution summary")
	flags.StringVar(&sides.base.coverage, "base-coverage", "", "historical change-base independent coverage")
	flags.StringVar(&sides.base.binding, "base-binding", "", "change-base comparison input binding")
	flags.StringVar(&sides.pinned.summary, "pinned-summary", "", "pinned release execution summary")
	flags.StringVar(&sides.pinned.coverage, "pinned-coverage", "", "pinned release independent coverage")
	flags.StringVar(&sides.pinnedRevision, "pinned-revision", "", "full commit id supplied by the pinned source provider")
	flags.StringVar(&sides.pinned.binding, "pinned-binding", "", "previous-release comparison input binding")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	fail := func(label string, err error) int {
		fmt.Fprintf(stderr, "contractcheck: %s: %v\n", label, err)
		return 2
	}
	if flags.NArg() != 0 {
		return fail("arguments", fmt.Errorf("unexpected positional arguments"))
	}
	if *summarize {
		if *root == "" || *revision == "" || *summaryOut == "" || *coverageOut == "" || *bindingOut == "" || !validComparisonRole(*comparisonRole) {
			return fail("arguments", fmt.Errorf("--summarize needs --source-root --revision --summary-out --coverage-out --binding-out and --comparison-role base or previous-release"))
		}
		if len(patterns) == 0 {
			programs, err := contractstore.Programs(os.DirFS(filepath.Join(*root, contractstore.ModuleRoot)))
			if err != nil {
				return fail("historical programs", err)
			}
			patterns = programs
		}
		program, err := contractsource.Load(context.Background(), *root, *revision, contractsource.BuildSelection{GOOS: *goos, GOARCH: *goarch, Tags: tags, Patterns: patterns})
		if err != nil {
			return fail("historical source load", err)
		}
		summary, err := contractsource.Analyze(program)
		if err != nil {
			return fail("typed execution summary", err)
		}
		coverage, err := contractsource.ExpectedCoverage(program)
		if err != nil {
			return fail("independent execution account", err)
		}
		if err := contractsource.SealSummary(&summary, &coverage); err != nil {
			return fail("summary coverage", err)
		}
		for _, output := range []struct {
			path string
			data any
		}{{*summaryOut, summary}, {*coverageOut, coverage}} {
			data, err := json.Marshal(output.data)
			if err != nil {
				return fail("encode artifact", err)
			}
			if err := os.WriteFile(output.path, append(data, '\n'), 0o644); err != nil {
				return fail("write artifact", err)
			}
		}
		if err := writeComparisonBinding(*bindingOut, *summaryOut, *coverageOut, *comparisonRole, program.Inputs); err != nil {
			return fail("comparison input binding", err)
		}
		fmt.Fprintf(stdout, "contractcheck: summarized %s: %d accounting entries, %d SQL execution sites\n", *revision, len(summary.Accounting), len(summary.Sites))
		return 0
	}
	return sides.run(stdout, stderr)
}
