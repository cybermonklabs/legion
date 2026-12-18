package graphstore

//ci:reads packages/envoy/internal/dispatch/store/migrations/*.sql `packages/envoy/internal/dispatch/graphstore/append_only_test.go#TestNoMigrationDeletesANodeOrATuple` reads each .sql file of the store's migrations for a delete, truncate or drop table of graph_nodes or graph_tuples

import (
	"cmp"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/appendonly"
)

// storeMigrations is the directory of the store's migrations, from the repository's root.
const storeMigrations = "packages/envoy/internal/dispatch/store/migrations"

// TestNoMigrationDeletesANodeOrATuple holds the store's migrations to append-only (R1). Since the
// erase left, nothing in the tree takes a row out of graph_nodes or graph_tuples: a relation that
// ends is a second tuple with Asserted false, appended after the one that stated it, so every
// fact the store was told stays and a read as of any moment answers what was true then. A
// statement that deleted a row would rewrite that history.
//
// The test reads the text of every migration of the store, never a database, and fails on each
// delete from, truncate or drop table that names graph_nodes or graph_tuples, naming the file and
// the line, read as the code-rule analyzer appendonly (internal/lint/appendonly) reads one
// (appendonly.Removals). A drop trigger … on graph_nodes drops a trigger and no row, so it is no
// such statement: 20261109051232_graph_supertags drops two before it makes them again. The Go
// files of the module are the analyzer's, which holds every string a non-test Go file holds or
// builds to the same rule.
func TestNoMigrationDeletesANodeOrATuple(t *testing.T) {
	requireTheScanFindsWhatItShould(t)

	root := goWorkRoot(t)
	removals, migrations := migrationRemovals(t, root)
	for _, removal := range removals {
		t.Errorf("%s:%d: %s: the store is append-only, so no statement takes a node or a tuple out of it; a relation that ends is a tuple with Asserted false appended after the one that stated it",
			removal.path, removal.line, removal.clause)
	}
	if migrations < 100 {
		t.Errorf("the scan read %d migrations under %s, too few to be the store's: it is reading the wrong place, and a scan of nothing proves nothing",
			migrations, filepath.Join(root, filepath.FromSlash(storeMigrations)))
	}
	t.Logf("the scan read %d migrations under %s: %d delete a node or a tuple", migrations, storeMigrations, len(removals))
}

// requireTheScanFindsWhatItShould runs the scan over statements whose answers are known, so a
// scan that stopped seeing a removal fails here rather than passing the migrations.
func requireTheScanFindsWhatItShould(t *testing.T) {
	t.Helper()
	for _, statement := range []struct {
		text, removes string
	}{
		{"delete from graph_nodes where kind = $1", "delete from graph_nodes"},
		{"DELETE FROM ONLY public.graph_tuples", "DELETE FROM ONLY public.graph_tuples"},
		{`truncate table only graph_events, "graph_tuples" restart identity`, `truncate table only graph_events, "graph_tuples"`},
		{"drop table if exists retired, graph_nodes cascade", "drop table if exists retired, graph_nodes"},
		{"delete /* the store */ from -- a note\n graph_tuples t using gone g", "delete from graph_tuples"},
		{"drop trigger if exists graph_nodes_block_schema_written on graph_nodes", ""},
		{"delete from graph_nodes_x", ""},
		{"do $$ begin execute 'delete from graph_nodes where kind = ''gone'''; end $$", "delete from graph_nodes"},
		{"insert into graph_tuples (kind) values ('a')", ""},
		{"update graph_nodes set state = 'gone'", ""},
		{"-- delete from graph_nodes", ""},
		// A -- comment ends at a carriage return, as Postgres's scan.l ends it, so the delete after
		// one is a statement.
		{"select 1 -- c\rdelete from graph_nodes", "delete from graph_nodes"},
		// A dollar quote's tag takes bytes 0x80-0xff, so the -- between its two tags is inside its
		// body and comments out nothing after the closing tag.
		{"select $é$ -- $é$; delete from graph_tuples", "delete from graph_tuples"},
		{`delete from "Graph_Nodes"`, ""},
	} {
		var clauses []string
		for _, removal := range appendonly.Removals(statement.text) {
			clauses = append(clauses, removal.Clause)
		}
		var want []string
		if statement.removes != "" {
			want = []string{statement.removes}
		}
		if !slices.Equal(clauses, want) {
			t.Errorf("the scan reads %q as the removals %q, want %q", statement.text, clauses, want)
		}
	}
}

// storeRemoval is one statement found that takes rows out of the store: the file, from the
// repository's root, the line its verb is on, and the clause as the scan read it.
type storeRemoval struct {
	path   string
	line   int
	clause string
}

// migrationRemovals reads the text of every migration of the store, answering each statement
// that takes rows out of the store, in the order of their files and lines, and how many
// migrations it read.
func migrationRemovals(t *testing.T, root string) ([]storeRemoval, int) {
	t.Helper()
	read := 0
	found := map[storeRemoval]bool{}
	directory := filepath.Join(root, filepath.FromSlash(storeMigrations))
	err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".sql") {
			return err
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		read++
		relative, err := repositoryPath(root, path)
		if err != nil {
			t.Fatal(err)
		}
		for _, removal := range appendonly.Removals(string(source)) {
			found[storeRemoval{path: relative, line: removal.Line, clause: removal.Clause}] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read the migrations under %s: %v", directory, err)
	}
	return slices.SortedFunc(maps.Keys(found), func(a, b storeRemoval) int {
		return cmp.Or(strings.Compare(a.path, b.path), cmp.Compare(a.line, b.line), strings.Compare(a.clause, b.clause))
	}), read
}

// goWorkRoot is the repository's root: the directory holding go.work, found by climbing out of
// this package's directory, where go test runs the test. It reads go.work and not .git or .jj,
// because under Bazel the test runs in its runfiles tree, which holds go.work (the target
// declares //:go_work) and no version-control directory. The root's go.work is the only one
// above this package: packages/envoy has none of its own.
func goWorkRoot(t *testing.T) string {
	t.Helper()
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatalf("read the test's own directory: %v", err)
	}
	for directory := here; ; {
		if _, err := os.Stat(filepath.Join(directory, "go.work")); err == nil {
			return directory
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			t.Fatalf("no directory above %s holds go.work", here)
		}
		directory = parent
	}
}

// repositoryPath is path from root, with forward slashes, as a failure names it.
func repositoryPath(root, path string) (string, error) {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return "", fmt.Errorf("name %s under %s: %w", path, root, err)
	}
	return filepath.ToSlash(relative), nil
}
