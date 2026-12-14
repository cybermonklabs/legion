// Command edited-migrations is the check before merge that a change edits no migration a database
// may already have run in a way such a database refuses: for each store, Dispatch's and the
// broker's, it compares every forward migration file the base commit holds with this tree's file
// of the same version (pgmigrate.CheckEdits). A head file that differs from the base's must begin
// its replaces lines with the base's, in the base's order, then one naming the base file itself,
// each line the same file name and checksum: its first line is then the base's first identity
// (the base file itself, where the base declares none), and it accepts every identity and text
// the base's file is or names. A base file whose version the head has no file for is refused.
// For added Dispatch migrations it also checks the owner, SQL write targets and Squawk contract
// comments. Put the contract line immediately before the comment that ignores its rule.
// --admit-pr and --admit-files name the migrations of a pull request opened before the lint, which
// need no owner line; the list holds one repository-relative path per nonempty line.
// --contract-tags writes only distinct release tags to stdout, one per line, and moves the check
// report to stderr. --postgres names a Postgres server whose role is a
// superuser: the owner check runs the added migrations there, on a copy of the base's migrations
// (checkAddedMigrations). A run whose head adds a Dispatch migration that is judged needs it; any
// other run needs no server.
//
//	go build -o edited-migrations ./internal/pgmigrate/cmd/edited-migrations && ./edited-migrations --base <commit> [--postgres <url>]
//	CI_COMPARISON_KIND=none ./edited-migrations
//
// The base is the commit the change is merged onto: its merge base with main, or, in CI, the first
// parent of the commit the run checked out, or the bypass run's migration-base. The command reads
// the base's files with git, so the base commit must be in the repository (CI fetches it). It
// exits 0 when both stores compared at least one file and refused none, 1 when a file was refused
// or a store compared nothing, and 2 when the check could not be taken. Built and run, as above,
// it keeps those codes; `go run` reports every failure as exit 1.
//
// With the no-base fact CI_COMPARISON_KIND=none no migration can be compared
// and none is invented: it loads this tree's set of each store, as a comparison does, prints that
// the store has no base to compare with and exits 0, or 2 where a set does not load. Each refusal
// of the fact exits 2, and so does a blank --base without the fact, as ever.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"strings"
	"syscall"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// stores are the migration sets the check compares, each a directory of the repository. former is
// the directory a store's set had before it moved, which a base commit from before the move holds
// it under; "" for a store that never moved.
var stores = []struct{ name, dir, former string }{
	{"dispatch", "packages/envoy/internal/dispatch/store/migrations", ""},
	{"broker", "packages/envoy/internal/cipher/store/migrations", "packages/envoy/internal/broker/store/migrations"},
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	status := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	scratch.close()
	os.Exit(status)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("edited-migrations", flag.ContinueOnError)
	flags.SetOutput(stderr)
	base := flags.String("base", "", "the commit the change is merged onto")
	contractTags := flags.Bool("contract-tags", false, "print the distinct contract release tags")
	admitPR := flags.Uint("admit-pr", 0, "number of a pull request CI found opened before the lint")
	admitFiles := flags.String("admit-files", "", "file listing the migrations added by the qualifying pull request")
	postgres := flags.String("postgres", "", "URL of a Postgres server whose role is a superuser, where added Dispatch migrations run")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	comparison, comparisonSet := os.LookupEnv("CI_COMPARISON_KIND")
	baseGiven := false
	flags.Visit(func(f *flag.Flag) { baseGiven = baseGiven || f.Name == "base" })
	switch {
	case comparisonSet && comparison != "none":
		fmt.Fprintf(stderr, "edited-migrations: CI_COMPARISON_KIND is %q: a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND\n", comparison)
		return 2
	case comparisonSet && baseGiven:
		fmt.Fprintf(stderr, "edited-migrations: --base %q names a base, and CI_COMPARISON_KIND=none says this run has none\n", *base)
		return 2
	case flags.NArg() != 0 || (!comparisonSet && strings.TrimSpace(*base) == ""):
		fmt.Fprintln(stderr, "usage: edited-migrations --base <commit> [--contract-tags] [--admit-pr <number> --admit-files <file>] [--postgres <url>], or CI_COMPARISON_KIND=none edited-migrations")
		return 2
	}
	// The switch refused every value of a set CI_COMPARISON_KIND but none.
	noBase := comparisonSet
	if *postgres != "" {
		scratch.configure(*postgres)
	}
	if (*admitPR != 0) != (*admitFiles != "") {
		fmt.Fprintln(stderr, "edited-migrations: --admit-pr and --admit-files must be used together")
		return 2
	}
	admitted, err := tables.ReadRepositoryPaths(*admitFiles)
	if err != nil {
		fmt.Fprintf(stderr, "edited-migrations: read PR #%d files: %v\n", *admitPR, err)
		return 2
	}
	root, err := git(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		fmt.Fprintf(stderr, "edited-migrations: find the repository: %v\n", err)
		return 2
	}
	repository := strings.TrimSpace(string(root))
	report := stdout
	if *contractTags {
		report = stderr
	}
	if noBase {
		for _, store := range stores {
			head, err := loadHead(repository, store.dir)
			if err != nil {
				fmt.Fprintf(stderr, "edited-migrations: %s: %v\n", store.name, err)
				return 2
			}
			fmt.Fprintf(report, "edited-migrations: %s: NO BASE: this run has no base (CI_COMPARISON_KIND=none), so none of this tree's %d migrations is compared\n", store.name, len(head))
		}
		fmt.Fprintln(report, "edited-migrations: no base: nothing compared")
		return 0
	}
	var added addedMigrations
	failed := false
	for _, store := range stores {
		baseSet, head, err := loadStore(ctx, repository, *base, store.dir, store.former)
		if err != nil {
			fmt.Fprintf(stderr, "edited-migrations: %s: %v\n", store.name, err)
			return 2
		}
		check := pgmigrate.CheckEdits(store.name, baseSet, head)
		check.Write(report)
		if check.Compared == 0 || len(check.Refusals) > 0 {
			failed = true
		}
		if store.name == "dispatch" {
			newFiles := migrationsAddedTo(baseSet, head)
			if len(newFiles) == 0 {
				continue
			}
			records, err := tables.Load(os.DirFS(repository))
			if err != nil {
				fmt.Fprintf(stderr, "edited-migrations: load Dispatch table owners: %v\n", err)
				return 2
			}
			baseRecords, err := loadBaseRecords(ctx, repository, *base)
			if err != nil {
				fmt.Fprintf(stderr, "edited-migrations: load Dispatch table owners at %s: %v\n", *base, err)
				return 2
			}
			functions, err := loadFunctionBaselines(ctx, repository, *base)
			if err != nil {
				fmt.Fprintf(stderr, "edited-migrations: load the functions baselines: %v\n", err)
				return 2
			}
			added = checkAddedMigrations(ctx, store.dir, baseSet, newFiles, baseRecords, records, functions, admitted)
			if added.err != nil {
				fmt.Fprintf(stderr, "edited-migrations: check the added Dispatch migrations: %v\n", added.err)
				return 2
			}
			added.report(report, *admitPR)
			failed = failed || len(added.refusals) != 0 || len(added.records) != 0
		}
	}
	if failed {
		fmt.Fprintln(report, "edited-migrations: NOT OK")
		return 1
	}
	if *contractTags {
		if err := added.printTags(stdout); err != nil {
			fmt.Fprintf(stderr, "edited-migrations: %v\n", err)
			return 2
		}
	}
	fmt.Fprintln(report, "edited-migrations: ok")
	return 0
}

// loadBaseRecords reads the base's YAML, not the embedded records from this tree.
func loadBaseRecords(ctx context.Context, repository, base string) (*tables.Set, error) {
	const dir = "packages/envoy/internal/dispatch/tables"
	listing, err := git(ctx, "-C", repository, "ls-tree", "-rz", "--full-tree", "--name-only", base, "--", dir+"/records", dir+"/owners")
	if err != nil {
		return nil, err
	}
	if len(listing) == 0 {
		return &tables.Set{}, nil // A revision before the records were introduced has no base owners.
	}
	files := fstest.MapFS{}
	for name := range strings.SplitSeq(strings.TrimSuffix(string(listing), "\x00"), "\x00") {
		if !strings.HasSuffix(name, ".yaml") {
			continue
		}
		text, err := git(ctx, "-C", repository, "cat-file", "blob", base+":"+name)
		if err != nil {
			return nil, err
		}
		files[strings.TrimPrefix(name, dir+"/")] = &fstest.MapFile{Data: text}
	}
	records, err := fs.Sub(files, "records")
	if err != nil {
		return nil, err
	}
	owners, err := fs.Sub(files, "owners")
	if err != nil {
		return nil, err
	}
	return tables.LoadRecords(records, owners)
}

// loadFunctionBaselines reads the functions baseline of the base, with git, and of this tree
// (functionBaselines). A revision without the file has none.
func loadFunctionBaselines(ctx context.Context, repository, base string) (functionBaselines, error) {
	name := path.Join(tables.BaselineDir, tables.FunctionBaselineFile)
	var baselines functionBaselines
	listing, err := git(ctx, "-C", repository, "ls-tree", "--full-tree", "--name-only", base, "--", name)
	if err != nil {
		return baselines, err
	}
	if len(listing) != 0 {
		text, err := git(ctx, "-C", repository, "cat-file", "blob", base+":"+name)
		if err != nil {
			return baselines, err
		}
		if baselines.base, err = tables.ParseBaselineFile(tables.FunctionBaselineFile, bytes.NewReader(text), nil); err != nil {
			return baselines, fmt.Errorf("%s at %s: %w", name, base, err)
		}
	}
	text, err := fs.ReadFile(os.DirFS(repository), name)
	if errors.Is(err, fs.ErrNotExist) {
		return baselines, nil
	}
	if err != nil {
		return baselines, err
	}
	if baselines.head, err = tables.ParseBaselineFile(tables.FunctionBaselineFile, bytes.NewReader(text), nil); err != nil {
		return baselines, fmt.Errorf("%s: %w", name, err)
	}
	return baselines, nil
}

// loadStore uses pgmigrate.Load to read the migration sets from the base commit and this tree.
// It reads the base's fallback directory when the base lacks dir and a fallback is set.
// Historical census companions are left out before Load reads the base, since they are no longer
// valid migration files.
func loadStore(ctx context.Context, repository, base, dir, former string) (baseSet, head []pgmigrate.Migration, err error) {
	baseDir := dir
	if former != "" {
		if _, err := git(ctx, "-C", repository, "rev-parse", "--verify", "--quiet", base+":"+dir); err != nil {
			baseDir = former
		}
	}
	listing, err := git(ctx, "-C", repository, "ls-tree", "-z", "--name-only", base+":"+baseDir)
	if err != nil {
		return nil, nil, fmt.Errorf("list %s at %s: %w", baseDir, base, err)
	}
	files := fstest.MapFS{}
	for _, name := range strings.Split(strings.TrimRight(string(listing), "\x00"), "\x00") {
		if strings.HasSuffix(name, ".census.sql") {
			continue
		}
		text, err := git(ctx, "-C", repository, "cat-file", "blob", base+":"+path.Join(baseDir, name))
		if err != nil {
			return nil, nil, fmt.Errorf("read %s at %s: %w", name, base, err)
		}
		files[path.Join(dir, name)] = &fstest.MapFile{Data: text}
	}
	baseSet, err = pgmigrate.Load(files, dir)
	if err != nil {
		return nil, nil, fmt.Errorf("load the base's %s: %w", dir, err)
	}
	head, err = loadHead(repository, dir)
	if err != nil {
		return nil, nil, err
	}
	return baseSet, head, nil
}

// loadHead loads this tree's set of dir, as the repository's working tree holds it, with
// pgmigrate.Load.
func loadHead(repository, dir string) ([]pgmigrate.Migration, error) {
	head, err := pgmigrate.Load(os.DirFS(repository), dir)
	if err != nil {
		return nil, fmt.Errorf("load this tree's %s: %w", dir, err)
	}
	return head, nil
}

// git runs git with args and answers its standard output, or an error carrying its standard error.
func git(ctx context.Context, args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
