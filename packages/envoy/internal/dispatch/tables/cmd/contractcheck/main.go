package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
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
	bindComparison := flags.Bool("bind-comparison", false, "bind verified historical artifacts to one comparison role")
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
	editedMigrations := flags.String("edited-migrations", "", "path to the edited-migrations executable")
	postgres := flags.String("postgres", "", "path to the PostgreSQL 18 postgres executable")
	migrationsBase := flags.String("migrations-base", "", "state file of @envoy_migrations_base")
	contractBase := flags.String("contract-base", "", "state file of @dispatch_contract_base")
	pinnedSource := flags.String("pinned-source", "", "original pinned release source tar archive")
	baseSummary := flags.String("base-summary", "", "historical change-base execution summary")
	baseCoverage := flags.String("base-coverage", "", "historical change-base independent coverage")
	baseBinding := flags.String("base-binding", "", "change-base comparison input binding")
	pinnedSummary := flags.String("pinned-summary", "", "pinned release execution summary")
	pinnedCoverage := flags.String("pinned-coverage", "", "pinned release independent coverage")
	pinnedRevision := flags.String("pinned-revision", "", "full commit id supplied by the pinned source provider")
	pinnedBinding := flags.String("pinned-binding", "", "previous-release comparison input binding")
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
	if *bindComparison {
		if *summarize || *root == "" || *revision == "" || *summaryOut == "" || *coverageOut == "" || *bindingOut == "" || !validComparisonRole(*comparisonRole) {
			return fail("arguments", fmt.Errorf("--bind-comparison needs --source-root --revision --summary-out --coverage-out --binding-out and --comparison-role base or previous-release"))
		}
		artifact, err := contractsource.ReadArtifact(*summaryOut, *coverageOut, *revision, os.DirFS(*root))
		if err != nil {
			return fail("historical comparison artifacts", err)
		}
		if err := writeComparisonBinding(*bindingOut, *summaryOut, *coverageOut, *comparisonRole, artifact.Summary.Inputs); err != nil {
			return fail("comparison input binding", err)
		}
		return 0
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
		inputs, err := contractsource.ComputeInputs(*root, *revision, contractsource.BuildSelection{GOOS: *goos, GOARCH: *goarch, Tags: tags, Patterns: patterns})
		if err != nil {
			return fail("historical inputs", err)
		}
		program, err := contractsource.Load(context.Background(), *root, inputs, patterns...)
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
		if err := writeComparisonBinding(*bindingOut, *summaryOut, *coverageOut, *comparisonRole, inputs); err != nil {
			return fail("comparison input binding", err)
		}
		fmt.Fprintf(stdout, "contractcheck: summarized %s: %d accounting entries, %d SQL execution sites\n", inputs.Revision, len(summary.Accounting), len(summary.Sites))
		return 0
	}
	if *editedMigrations == "" || *postgres == "" || *migrationsBase == "" || *contractBase == "" || *pinnedSource == "" {
		return fail("arguments", fmt.Errorf("comparison needs --edited-migrations --postgres --migrations-base --contract-base --pinned-source"))
	}
	raw, err := runCommand(*editedMigrations, "--base-state", *migrationsBase, "--postgres", *postgres, "--contractions")
	if err != nil {
		return fail("read contractions", err)
	}
	var report contractstore.Report
	if err := json.Unmarshal(raw, &report); err != nil {
		return fail("decode contractions", err)
	}
	changes := report.Changes()
	if len(changes) == 0 {
		fmt.Fprintln(stdout, "contractcheck: 0 contractions")
		return 0
	}
	pinnedDir, err := os.MkdirTemp("", "contract-pinned-")
	if err != nil {
		return fail("scratch dir", err)
	}
	defer os.RemoveAll(pinnedDir)
	if err := contractstore.ExtractTarSources(*pinnedSource, pinnedDir); err != nil {
		return fail("extract pinned historical sources", err)
	}
	pinnedRaw, err := runCommand(*editedMigrations, "--schema-snapshot", pinnedDir, "--postgres", *postgres)
	if err != nil {
		return fail("read pinned schema", err)
	}
	var pinned contractstore.Snapshot
	if err := json.Unmarshal(pinnedRaw, &pinned); err != nil {
		return fail("decode pinned schema", err)
	}
	applicable := false
	for _, change := range changes {
		applicable = applicable || report.Base.Has(change.Table, change.Column) && pinned.Has(change.Table, change.Column)
	}
	var base, previous *contractstore.Source
	if applicable {
		if *pinnedSummary == "" || *pinnedCoverage == "" || *pinnedRevision == "" || *pinnedBinding == "" {
			return fail("arguments", fmt.Errorf("applicable contraction needs --pinned-summary --pinned-coverage --pinned-revision --pinned-binding"))
		}
		previous, err = readSource(*pinnedSummary, *pinnedCoverage, *pinnedRevision, os.DirFS(pinnedDir), *pinnedBinding, "previous-release")
		if err != nil {
			return fail("pinned previous release artifact", err)
		}
		stateBytes, err := os.ReadFile(*contractBase)
		if err != nil {
			return fail("read contract base state", err)
		}
		switch state := strings.TrimSpace(string(stateBytes)); state {
		case "none", "unset":
		case "base":
			if *baseSummary == "" || *baseCoverage == "" || *baseBinding == "" {
				return fail("arguments", fmt.Errorf("change base needs --base-summary --base-coverage --base-binding"))
			}
			dir, err := os.MkdirTemp("", "contract-base-")
			if err != nil {
				return fail("base scratch dir", err)
			}
			defer os.RemoveAll(dir)
			if err := contractstore.ExtractTarSources(filepath.Join(filepath.Dir(*contractBase), "files.tar"), dir); err != nil {
				return fail("read base original sources", err)
			}
			revision, err := os.ReadFile(filepath.Join(filepath.Dir(*contractBase), "revision"))
			if err != nil {
				return fail("read base revision", err)
			}
			base, err = readSource(*baseSummary, *baseCoverage, strings.TrimSpace(string(revision)), os.DirFS(dir), *baseBinding, "base")
			if err != nil {
				return fail("change base artifact", err)
			}
		default:
			return fail("contract base state", fmt.Errorf("unsupported state %q", state))
		}
	}
	refused, err := contractstore.CheckReport(report, pinned, base, previous)
	if err != nil {
		return fail("historical execution dependencies", err)
	}
	for _, line := range refused {
		fmt.Fprintf(stderr, "contractcheck: REFUSED %s\n", line)
	}
	if len(refused) > 0 {
		return 1
	}
	fmt.Fprintf(stdout, "contractcheck: %d contraction(s) verified against pinned release and base\n", len(changes))
	return 0
}

func readSource(summaryPath, coveragePath, revision string, files fs.FS, bindingPath, role string) (*contractstore.Source, error) {
	artifact, err := contractsource.ReadArtifact(summaryPath, coveragePath, revision, files)
	if err != nil {
		return nil, err
	}
	if err := verifyComparisonBinding(bindingPath, summaryPath, coveragePath, role, artifact.Summary.Inputs); err != nil {
		return nil, err
	}
	build := artifact.Summary.Inputs.Build
	if build.GOOS != "linux" || build.GOARCH != "amd64" || build.CGO {
		return nil, fmt.Errorf("historical execution artifact has a non-production build selection")
	}
	return &contractstore.Source{Artifact: artifact, Files: files}, nil
}

func runCommand(exe string, args ...string) ([]byte, error) {
	cmd := exec.Command(exe, args...)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(errBuf.String()))
	}
	return out.Bytes(), nil
}
