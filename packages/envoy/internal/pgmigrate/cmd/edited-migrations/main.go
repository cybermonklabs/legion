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
//	LEGION_BASE_SHA=<commit> bazel test //packages/envoy:edited_migrations
//	edited-migrations --base-state <state file>
//
// The base is the commit edited-migrations-base.sh picks: the first parent of a pull request's
// test merge, the merge base with main for a merge group or a branch dispatch, or the bypass
// run's migration-base, which CI's test legs export as LEGION_BASE_SHA. The command reads the base
// from a change-base repository (bazel/change_base.bzl), MODULE.bazel's envoy_migrations_base,
// whose state file --base-state names: its files/ hold the base's bytes under each store's
// directory and former directory, its paths file names those directories, and its named file
// lists every file the base holds, anywhere, whose name matches its names, *.up.sql. It reads this
// tree's sets from the working directory, the root of the tree it checks; the Bazel target runs it
// in the tree of its declared files, each store's directory (the source_tree tool), in the
// sandbox, so its key holds both sets and no commit id.
//
// It exits 0 when every store compared at least one file and refused none, 1 when a file was
// refused or a store compared nothing, and 2 when the check could not be taken: a change-base
// repository that does not read a store's directory or former, or does not list *.up.sql among
// its names, is one. A store marked new may be missing from a base that comes from before it
// existed: the command says so and compares nothing for it. Built and run it keeps those codes;
// `go run` reports every failure as exit 1.
//
// With the no-base fact CI_COMPARISON_KIND=none, the state none, no migration can be compared and
// none is invented: it loads this tree's set of each store, as a comparison does, prints that the
// store has no base to compare with and exits 0, or 2 where a set does not load. A base that is
// unset, as in a run that names no LEGION_BASE_SHA, exits 2, naming the variable.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// stores are the migration sets the check compares, each a directory of the repository, with the
// rule its landed migrations are held to (pgmigrate.EditRule). former is the directory a store's
// set had before it moved, which a base commit from before the move holds it under; "" for a store
// that never moved. isNew marks a store a base from before it existed lacks: the event store's,
// whose migrations ClickHouse runs, and whose history no fill writes again, so an edit of a file
// it applied is refused here before a deployment refuses it.
var stores = []struct {
	name, dir, former string
	rule              pgmigrate.EditRule
	isNew             bool
}{
	{"dispatch", "packages/envoy/internal/dispatch/store/migrations", "", pgmigrate.StatementRule, false},
	{"broker", "packages/envoy/internal/cipher/store/migrations", "packages/envoy/internal/broker/store/migrations", pgmigrate.ReplacesRule, false},
	{"events", "packages/envoy/internal/dispatch/telemetry/schema", "", pgmigrate.ReplacesRule, true},
}

// forwardNames is the pattern of the change-base repository's names that lists every forward
// migration's file, the names newIn looks for: every migration pgmigrate.Load answers is named
// <version>_<name>.up.sql.
const forwardNames = "*.up.sql"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("edited-migrations", flag.ContinueOnError)
	flags.SetOutput(stderr)
	stateFile := flags.String("base-state", "", "the state file of the change-base repository that holds the base's migrations")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || strings.TrimSpace(*stateFile) == "" {
		fmt.Fprintln(stderr, "usage: edited-migrations --base-state <the change-base repository's state file>")
		return 2
	}
	base, err := readChangeBase(*stateFile)
	if err != nil {
		fmt.Fprintf(stderr, "edited-migrations: %v\n", err)
		return 2
	}
	const root = "."
	if base == nil {
		for _, store := range stores {
			head, err := loadHead(root, store.dir)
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
			fresh, err := newIn(root, base, store.dir, store.former, othersDirs(store.name))
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "edited-migrations: %s: %v\n", store.name, err)
				return 2
			}
			if fresh >= 0 {
				_, _ = fmt.Fprintf(stdout, "edited-migrations: %s: NEW: the base has no %s, so none of this tree's %d migrations is compared\n", store.name, store.dir, fresh)
				continue
			}
		}
		check, err := checkStore(root, base, store.name, store.dir, store.former, store.rule)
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

// changeBase is a change-base repository under the state base: files, the base's bytes under each
// path its paths file names, and named, the path of every file of the whole base whose name
// matches one of its names.
type changeBase struct {
	files fs.FS
	named []string
}

// readChangeBase reads the change-base repository whose state file is stateFile. It answers nil
// under the state none, the no-base fact, and an error under unset or any other state, and for a
// repository that does not read every store's directory and former directory, or does not list the
// base's forward migrations by name, since the check would then compare less than it says.
func readChangeBase(stateFile string) (*changeBase, error) {
	text, err := os.ReadFile(stateFile)
	if err != nil {
		return nil, fmt.Errorf("read the change-base repository's state file: %w", err)
	}
	switch state := strings.TrimSuffix(string(text), "\n"); state {
	case "base":
	case "none":
		return nil, nil
	case "unset":
		return nil, errors.New("no change base: LEGION_BASE_SHA is unset in Bazel's environment, which the change-base repository reads. CI's test legs export it (.github/scripts/ci-leg.sh); outside CI, run LEGION_BASE_SHA=<commit> bazel test //packages/envoy:edited_migrations")
	default:
		return nil, fmt.Errorf("the change-base repository's state file %s holds %q, not base, none or unset", stateFile, state)
	}
	dir := filepath.Dir(stateFile)
	lines := func(name string, separator string) ([]string, error) {
		text, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("read the change-base repository's %s: %w", name, err)
		}
		if len(text) == 0 {
			return nil, nil
		}
		return strings.Split(strings.TrimSuffix(string(text), separator), separator), nil
	}
	paths, err := lines("paths", "\n")
	if err != nil {
		return nil, err
	}
	var unread []string
	for _, store := range stores {
		for _, dir := range []string{store.dir, store.former} {
			if dir != "" && !slices.Contains(paths, dir+"/") {
				unread = append(unread, dir+"/")
			}
		}
	}
	if len(unread) > 0 {
		return nil, fmt.Errorf("the change-base repository reads %q at the base and not %s, a store's directory: name it in the paths of MODULE.bazel's envoy_migrations_base", paths, strings.Join(unread, ", "))
	}
	names, err := lines("names", "\n")
	if err != nil {
		return nil, fmt.Errorf("%w: name %s in the names of MODULE.bazel's envoy_migrations_base", err, forwardNames)
	}
	if !slices.Contains(names, forwardNames) {
		return nil, fmt.Errorf("the change-base repository lists the base's files named %q, not %s: name it in the names of MODULE.bazel's envoy_migrations_base", names, forwardNames)
	}
	named, err := lines("named", "\x00")
	if err != nil {
		return nil, err
	}
	return &changeBase{files: os.DirFS(filepath.Join(dir, "files")), named: named}, nil
}

// holds answers whether the base holds dir as a directory, which a change-base repository holds
// with the files below it.
func (b *changeBase) holds(dir string) bool {
	info, err := fs.Stat(b.files, dir)
	return err == nil && info.IsDir()
}

// read answers the files directly in dir as the base holds them, each keyed by its path under dir
// (path.Join(dir, name)), so pgmigrate.Load(files, dir) reads them as it reads dir in a checkout of
// the base. A directory inside dir is not a file, and its read fails. Historical census companions
// are left out, since they are no longer valid migration files.
func (b *changeBase) read(dir string) (fstest.MapFS, error) {
	entries, err := fs.ReadDir(b.files, dir)
	if err != nil {
		return nil, fmt.Errorf("list the base's %s: %w", dir, err)
	}
	files := fstest.MapFS{}
	for _, entry := range entries {
		name := path.Join(dir, entry.Name())
		// A runfiles tree links to each file, so the check follows the link.
		info, err := fs.Stat(b.files, name)
		if err != nil {
			return nil, fmt.Errorf("read the base's %s: %w", name, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("read the base's %s: it is a %s, not a file", name, info.Mode().Type())
		}
		if strings.HasSuffix(entry.Name(), ".census.sql") {
			continue
		}
		data, err := fs.ReadFile(b.files, name)
		if err != nil {
			return nil, fmt.Errorf("read the base's %s: %w", name, err)
		}
		files[name] = &fstest.MapFile{Data: data, Mode: 0o644}
	}
	return files, nil
}

// checkStore loads the base's set of dir, every file of dir as the base holds it, and this tree's
// under root, both with pgmigrate.Load, and compares them under the store's rule. A base that has
// no dir but has former, the store's directory before it moved, holds the set there.
func checkStore(root string, base *changeBase, store, dir, former string, rule pgmigrate.EditRule) (*pgmigrate.EditCheck, error) {
	baseDir := dir
	if former != "" && !base.holds(dir) {
		baseDir = former
	}
	files, err := base.read(baseDir)
	if err != nil {
		return nil, err
	}
	// Load names each migration by its file name alone, so the set read under former is the one a
	// base that holds it under dir gives.
	baseSet, err := pgmigrate.Load(files, baseDir)
	if err != nil {
		return nil, fmt.Errorf("load the base's %s: %w", baseDir, err)
	}
	head, err := loadHead(root, dir)
	if err != nil {
		return nil, err
	}
	return pgmigrate.CheckEdits(store, rule, baseSet, head), nil
}

// newIn answers how many migrations this tree's set of dir holds when the base holds no part of
// that set: no dir, no former, and none of the set's file names at any path outside others, the
// directories of the other stores, whose files are their own sets; the change-base repository's
// named listing holds every path of the base whose name is a forward migration's. It answers -1
// when the base holds dir or former, which checkStore compares, and an error naming the path where
// the base holds a file of the set under another directory: a moved set is compared from where it
// was, which its store's former names, so a move that left former out is refused rather than passed
// as new.
func newIn(root string, base *changeBase, dir, former string, others []string) (int, error) {
	for _, held := range []string{dir, former} {
		if held != "" && base.holds(held) {
			return -1, nil
		}
	}
	head, err := loadHead(root, dir)
	if err != nil {
		return 0, err
	}
	names := make(map[string]bool, len(head))
	for _, migration := range head {
		names[path.Base(migration.Name)] = true
	}
	for _, held := range base.named {
		if names[path.Base(held)] && !slices.Contains(others, path.Dir(held)) {
			return 0, fmt.Errorf("the base holds %s, a migration of this tree's %s at another path; name the directory it moved from as the store's former, so the set is compared from there", held, dir)
		}
	}
	return len(head), nil
}

// othersDirs are the directories, and the former directories, of every store but name.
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

// loadHead loads this tree's set of dir, below root, with pgmigrate.Load.
func loadHead(root, dir string) ([]pgmigrate.Migration, error) {
	head, err := pgmigrate.Load(os.DirFS(root), dir)
	if err != nil {
		return nil, fmt.Errorf("load this tree's %s: %w", dir, err)
	}
	return head, nil
}
