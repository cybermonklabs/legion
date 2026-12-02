package graphstore

//ci:reads packages/envoy/internal/dispatch/store/migrations/*.sql `packages/envoy/internal/dispatch/graphstore/append_only_test.go#TestNoMigrationDeletesANodeOrATuple` reads each .sql file of the store's migrations for a delete, truncate or drop table of graph_nodes or graph_tuples

import (
	"cmp"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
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
// delete from, truncate or drop table that names graph_nodes or graph_tuples (storeRowRemoval),
// naming the file and the line. A drop trigger … on graph_nodes drops a trigger and no row, so it
// is no such statement: 20261109051232_graph_supertags drops two before it makes them again. The
// Go files of the module are the code-rule analyzer appendonly's (internal/lint/appendonly),
// which holds every string a non-test Go file holds or builds to the same rule.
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
		for _, removal := range storeRemovalsIn(built{{text: statement.text, line: 1, multiline: true}}) {
			clauses = append(clauses, removal.clause)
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

// removalName is one name a statement writes: a SQL identifier (sqlIdentifier), or a
// placeholder for a name whose value the scan cannot see.
const removalName = `(?:` + sqlIdentifier + `|«[^«»]*»)`

// removalTable is a table as a statement names it, under its schema and its database where it
// names them, with a space or none round each dot.
const removalTable = removalName + `(?:\s*\.\s*` + removalName + `){0,2}`

// storeRowRemoval matches one statement that takes rows out of the store, in any case and over
// any whitespace: a delete from graph_nodes or graph_tuples, and a truncate or a drop table whose
// list of tables holds one of them. A table is named bare, quoted or under its schema; a quoted
// name is matched in its own case, as Postgres reads it. The name must end where the match does,
// so graph_nodes_x, and graph_nodes as the schema of another table, are not it. Group 1 is the
// clause, from its verb to the store's table. A drop trigger on graph_nodes, an insert into
// graph_tuples and an update of graph_nodes take no row out and are not matched.
var storeRowRemoval = regexp.MustCompile(`(?i)\b(` +
	`(?:delete\s+from\s+(?:only\s+)?` +
	`|truncate\s+(?:table\s+)?(?:(?:only\s+)?` + removalTable + `(?:\s*\*)?\s*,\s*)*(?:only\s+)?` +
	`|drop\s+table\s+(?:if\s+exists\s+)?(?:` + removalTable + `\s*,\s*)*)` +
	`(?:` + removalName + `\s*\.\s*){0,2}(?:` + storeTables + `|(?-i:"` + storeTables + `"))` +
	`)(?:\s*(?:[^a-z0-9_$.\s]|\z)|\s+[^.\s])`)

// storeTables is the store's two tables, as storeRowRemoval and storeTableName match them.
const storeTables = `graph_(?:nodes|tuples)`

// storeRemoval is one statement found that takes rows out of the store: the file, from the
// repository's root, the line its verb is on, and the clause as the scan read it.
type storeRemoval struct {
	path   string
	line   int
	clause string
}

// segment is one piece of a text the scan read, with where the file holds it.
type segment struct {
	text string
	line int
	// multiline is whether text's line breaks are the file's own, so a piece after one is on a
	// later line than line.
	multiline bool
}

// built is one text the scan read, as the pieces it is made of.
type built []segment

// text is the text itself.
func (b built) text() string {
	var text strings.Builder
	for _, piece := range b {
		text.WriteString(piece.text)
	}
	return text.String()
}

// slice is the part of piece from byte from to byte to, on the line that part starts on.
func (piece segment) slice(from, to int) segment {
	part := piece
	part.text = piece.text[from:to]
	if piece.multiline {
		part.line += strings.Count(piece.text[:from], "\n")
	}
	return part
}

// storeTableName is the run of text every statement storeRowRemoval matches holds: graph_nodes
// or graph_tuples, in any case, as storeRowRemoval reads them (storeTables).
var storeTableName = regexp.MustCompile(`(?i)` + storeTables)

// storeRemovalsIn is every statement of value that takes rows out of the store, once its SQL
// comments are gone, each on the line of the piece its verb is in.
func storeRemovalsIn(value built) []storeRemoval {
	text := value.text()
	// A removal names graph_nodes or graph_tuples (storeTableName) in the text that
	// pgmigrate.WithoutComments leaves. WithoutComments only turns the bytes of a comment into
	// spaces, and no space is part of that run, so it cannot make the run where text holds none:
	// a text that does not hold it holds no removal, and is not read further.
	if !storeTableName.MatchString(text) {
		return nil
	}
	starts := make([]int, len(value))
	length := 0
	for i, piece := range value {
		starts[i] = length
		length += len(piece.text)
	}
	// pgmigrate.WithoutComments blanks each comment byte for byte, a line break kept, so an offset
	// into statement is one into the pieces, and reads a dollar quote's body as SQL too.
	statement := pgmigrate.WithoutComments(text)
	var removals []storeRemoval
	for _, match := range storeRowRemoval.FindAllStringSubmatchIndex(statement, -1) {
		start, end := match[2], match[3]
		// The pieces lie in order, so the first that ends past start holds it.
		at := 0
		for start >= starts[at]+len(value[at].text) {
			at++
		}
		removals = append(removals, storeRemoval{
			line:   value[at].slice(start-starts[at], start-starts[at]).line,
			clause: strings.Join(strings.Fields(statement[start:end]), " "),
		})
	}
	return removals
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
		for _, removal := range storeRemovalsIn(built{{text: string(source), line: 1, multiline: true}}) {
			removal.path = relative
			found[removal] = true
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
// this package's directory, where go test runs the test.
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

// inParallel calls work once for each index below n, on runtime.GOMAXPROCS(0) goroutines, and
// returns once every call has returned. A call runs off the test's goroutine, so it calls no
// method of the test's t: it keeps what it found at its index, and the test reads the indexes in
// order after, so what the test reports does not depend on which call finished first.
func inParallel(n int, work func(index int)) {
	var next atomic.Int64
	var workers sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), n) {
		workers.Go(func() {
			for index := int(next.Add(1)) - 1; index < n; index = int(next.Add(1)) - 1 {
				work(index)
			}
		})
	}
	workers.Wait()
}
