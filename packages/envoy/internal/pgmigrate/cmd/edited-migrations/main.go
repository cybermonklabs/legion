// Command edited-migrations is the check before merge that a change edits no migration a database
// may already have run in a way such a database refuses: for each store, Dispatch's, the broker's
// and Legion's event store in ClickHouse, it compares every forward migration file the base commit
// holds with this tree's file
// of the same version (pgmigrate.CheckEdits). A head file that differs from the base's must begin
// its replaces lines with the base's, in the base's order, then one naming the base file itself,
// each line the same file name and checksum: its first line is then the base's first identity
// (the base file itself, where the base declares none), and it accepts every identity and text
// the base's file is or names. A base file whose version the head has no file for is refused.
//
// Each store is compared under its own rule (pgmigrate.EditRule). Dispatch's takes the statement
// rule, which also refuses, before it reads those replaces lines, a head file that changes a
// statement of the base's file, token for token as Postgres reads it, or one of its -- pgmigrate:
// directive lines, compared whole and byte for byte, or the line it stands on, whatever replaces
// lines it holds: a database that applied the base's text keeps what that text made, while a
// fresh database applies this tree's, so such a change is written as a new migration. An edit of
// a comment or of the space between tokens that leaves every directive line as it is, on the same
// line, passes with its replaces lines. The broker's and the event store's take the replaces rule,
// which refuses what the replaces lines above refuse and nothing more: the statement rule reads
// Postgres's tokens, and the event store's files are ClickHouse's SQL.
//
//	go build -o edited-migrations ./internal/pgmigrate/cmd/edited-migrations && ./edited-migrations --base <commit>
//	CI_COMPARISON_KIND=none ./edited-migrations
//
// The base is the commit edited-migrations-base.sh picks: the first parent of a pull request's
// test merge, the merge base with main for a merge group or a branch dispatch, or the bypass
// run's migration-base. The command reads the base's files with git, so CI fetches that commit.
// It exits 0 when every store compared at least one file and refused none, 1 when a file was refused
// or a store compared nothing, and 2 when the check could not be taken. A store marked new may
// be missing from a base that comes from before it existed: the command says so and compares
// nothing for it. Built and run, as above,
// it keeps those codes; `go run` reports every failure as exit 1.
//
// With the no-base fact CI_COMPARISON_KIND=none no migration can be compared
// and none is invented: it loads this tree's set of each store, as a comparison does, prints that
// the store has no base to compare with and exits 0, or 2 where a set does not load. Each refusal
// of the fact exits 2, and so does a blank --base without the fact, as ever.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/gitfs"
)

var stores = []struct {
	name, dir, former string
	rule              pgmigrate.EditRule
	isNew             bool
}{
	{"dispatch", "packages/envoy/internal/dispatch/store/migrations", "", pgmigrate.StatementRule, false},
	{"broker", "packages/envoy/internal/cipher/store/migrations", "packages/envoy/internal/broker/store/migrations", pgmigrate.ReplacesRule, false},
	{"events", "packages/envoy/internal/dispatch/telemetry/schema", "", pgmigrate.ReplacesRule, true},
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("edited-migrations", flag.ContinueOnError)
	flags.SetOutput(stderr)
	base := flags.String("base", "", "the commit the change is merged onto")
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
		fmt.Fprintln(stderr, "usage: edited-migrations --base <commit>, or CI_COMPARISON_KIND=none edited-migrations")
		return 2
	}
	noBase := comparisonSet
	root, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		fmt.Fprintf(stderr, "edited-migrations: find the repository: %v\n", err)
		return 2
	}
	repository := strings.TrimSpace(string(root))
	if noBase {
		for _, store := range stores {
			head, err := loadHead(repository, store.dir)
			if err != nil {
				fmt.Fprintf(stderr, "edited-migrations: %s: %v\n", store.name, err)
				return 2
			}
			fmt.Fprintf(stdout, "edited-migrations: %s: NO BASE: this run has no base (CI_COMPARISON_KIND=none), so none of this tree's %d migrations is compared\n", store.name, len(head))
		}
		fmt.Fprintln(stdout, "edited-migrations: no base: nothing compared")
		return 0
	}
	failed := false
	for _, store := range stores {
		if store.isNew {
			fresh, err := newIn(repository, *base, store.dir, store.former, othersDirs(store.name))
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "edited-migrations: %s: %v\n", store.name, err)
				return 2
			}
			if fresh >= 0 {
				_, _ = fmt.Fprintf(stdout, "edited-migrations: %s: NEW: the base has no %s, so none of this tree's %d migrations is compared\n", store.name, store.dir, fresh)
				continue
			}
		}
		check, err := checkStore(repository, *base, store.name, store.dir, store.former, store.rule)
		if err != nil {
			fmt.Fprintf(stderr, "edited-migrations: %s: %v\n", store.name, err)
			return 2
		}
		check.Write(stdout)
		if check.Compared == 0 || len(check.Refusals) > 0 {
			failed = true
		}
	}
	if failed {
		fmt.Fprintln(stdout, "edited-migrations: NOT OK")
		return 1
	}
	fmt.Fprintln(stdout, "edited-migrations: ok")
	return 0
}

func checkStore(repository, base, store, dir, former string, rule pgmigrate.EditRule) (*pgmigrate.EditCheck, error) {
	baseDir := dir
	if former != "" {
		if _, err := git("-C", repository, "rev-parse", "--verify", "--quiet", base+":"+dir); err != nil {
			baseDir = former
		}
	}
	files, err := gitfs.Read(repository, base, baseDir)
	if err != nil {
		return nil, err
	}
	for name := range files {
		if strings.HasSuffix(name, ".census.sql") {
			delete(files, name)
		}
	}
	baseSet, err := pgmigrate.Load(files, baseDir)
	if err != nil {
		return nil, fmt.Errorf("load the base's %s: %w", baseDir, err)
	}
	head, err := loadHead(repository, dir)
	if err != nil {
		return nil, err
	}
	return pgmigrate.CheckEdits(store, rule, baseSet, head), nil
}

func newIn(repository, base, dir, former string, others []string) (int, error) {
	for _, held := range []string{dir, former} {
		if held == "" {
			continue
		}
		if _, err := git("-C", repository, "rev-parse", "--verify", "--quiet", base+":"+held); err == nil {
			return -1, nil
		}
	}
	head, err := loadHead(repository, dir)
	if err != nil {
		return 0, err
	}
	names := make(map[string]bool, len(head))
	for _, migration := range head {
		names[path.Base(migration.Name)] = true
	}
	listing, err := git("-C", repository, "ls-tree", "-r", "-z", "--name-only", base)
	if err != nil {
		return 0, fmt.Errorf("list the base %s: %w", base, err)
	}
	for _, held := range strings.Split(strings.TrimRight(string(listing), "\x00"), "\x00") {
		if names[path.Base(held)] && !slices.Contains(others, path.Dir(held)) {
			return 0, fmt.Errorf("the base holds %s, a migration of this tree's %s at another path; name the directory it moved from as the store's former, so the set is compared from there", held, dir)
		}
	}
	return len(head), nil
}

func othersDirs(name string) []string {
	var dirs []string
	for _, store := range stores {
		if store.name == name {
			continue
		}
		dirs = append(dirs, store.dir)
		if store.former != "" {
			dirs = append(dirs, store.former)
		}
	}
	return dirs
}

func loadHead(repository, dir string) ([]pgmigrate.Migration, error) {
	head, err := pgmigrate.Load(os.DirFS(repository), dir)
	if err != nil {
		return nil, fmt.Errorf("load this tree's %s: %w", dir, err)
	}
	return head, nil
}

func git(args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.Command("git", args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
