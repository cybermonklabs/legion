package graphstore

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

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/appendonly"
)

const storeMigrations = "packages/envoy/internal/dispatch/store/migrations"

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
		{"select 1 -- c\rdelete from graph_nodes", "delete from graph_nodes"},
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

type storeRemoval struct {
	path   string
	line   int
	clause string
}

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

func repositoryPath(root, path string) (string, error) {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return "", fmt.Errorf("name %s under %s: %w", path, root, err)
	}
	return filepath.ToSlash(relative), nil
}
