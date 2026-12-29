package graphstore

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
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

//nolint:paralleltest // Root discovery uses the process working directory.
func TestGoWorkRootLayouts(t *testing.T) {
	for _, layout := range []struct {
		name     string
		metadata map[string]string
	}{
		{
			name: "workspace",
			metadata: map[string]string{
				"go.work":               "go 1.27.3\n\nuse ./packages/envoy\n",
				"packages/envoy/go.mod": "module github.com/sjawhar/envoy\n\ngo 1.27.3\n",
			},
		},
		{
			name: "root module",
			metadata: map[string]string{
				"go.mod": "module github.com/cybermonklabs/legion\n\ngo 1.27.3\n",
			},
		},
	} {
		t.Run(layout.name, func(t *testing.T) {
			root := t.TempDir()
			for path, body := range layout.metadata {
				writeRootDiscoveryFixture(t, root, path, body)
			}
			const migration = storeMigrations + "/001_control.sql"
			writeRootDiscoveryFixture(t, root, migration, "DELETE FROM graph_nodes;\n")
			working := filepath.Join(root, "packages", "envoy", "internal", "dispatch", "graphstore")
			if err := os.MkdirAll(working, 0o755); err != nil {
				t.Fatal(err)
			}
			t.Chdir(working)

			got := goWorkRoot(t)
			if got != root {
				t.Fatalf("repository source root = %s, want %s", got, root)
			}
			removals, read := migrationRemovals(t, got)
			want := []storeRemoval{{path: migration, line: 1, clause: "DELETE FROM graph_nodes"}}
			if read != 1 || !slices.Equal(removals, want) {
				t.Errorf("migration scan read %d files and found %v, want one file and %v", read, removals, want)
			}
			if cwd, err := os.Getwd(); err != nil || cwd != working {
				t.Errorf("working directory = %s, %v; want %s", cwd, err, working)
			}
		})
	}
}

//nolint:paralleltest // The refusal child changes the process working directory.
func TestGoWorkRootRejectsUnrelatedModule(t *testing.T) {
	const childEnv = "LEGION_TEST_GRAPHSTORE_ROOT_REFUSAL"
	if root := os.Getenv(childEnv); root != "" {
		t.Chdir(filepath.Join(root, "nested"))
		goWorkRoot(t)
		return
	}
	root := t.TempDir()
	writeRootDiscoveryFixture(t, root, "go.mod", "module example.com/unrelated\n\ngo 1.27.3\n")
	if err := os.MkdirAll(filepath.Join(root, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), self, "-test.run=^TestGoWorkRootRejectsUnrelatedModule$", "-test.count=1")
	child.Env = append(os.Environ(), childEnv+"="+root, "DISPATCH_TEST_DATABASE_URL=")
	out, err := child.CombinedOutput()
	if err == nil {
		t.Fatalf("unrelated module was accepted:\n%s", out)
	}
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 1 {
		t.Fatalf("root refusal process failed without a test refusal: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "--- FAIL: TestGoWorkRootRejectsUnrelatedModule") {
		t.Fatalf("root refusal did not reach the selected test:\n%s", out)
	}
}

func writeRootDiscoveryFixture(t *testing.T, root, relative, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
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
		for _, removal := range storeRemovals(statement.text) {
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

type storeRemoval struct {
	path   string
	line   int
	clause string
}

const sqlTable = sqlIdentifier + `(?:\s*\.\s*` + sqlIdentifier + `){0,2}`

const storeTables = `graph_(?:nodes|tuples)`

var storeRowRemoval = regexp.MustCompile(`(?i)\b(` +
	`(?:delete\s+from\s+(?:only\s+)?` +
	`|truncate\s+(?:table\s+)?(?:(?:only\s+)?` + sqlTable + `(?:\s*\*)?\s*,\s*)*(?:only\s+)?` +
	`|drop\s+table\s+(?:if\s+exists\s+)?(?:` + sqlTable + `\s*,\s*)*)` +
	`(?:` + sqlIdentifier + `\s*\.\s*){0,2}(?:` + storeTables + `|(?-i:"` + storeTables + `"))` +
	`)(?:\s*(?:[^a-z0-9_$.\s]|\z)|\s+[^.\s])`)

func storeRemovals(source string) []storeRemoval {
	statements := pgmigrate.WithoutComments(source)
	var removals []storeRemoval
	for _, match := range storeRowRemoval.FindAllStringSubmatchIndex(statements, -1) {
		start, end := match[2], match[3]
		removals = append(removals, storeRemoval{
			line:   1 + strings.Count(source[:start], "\n"),
			clause: strings.Join(strings.Fields(statements[start:end]), " "),
		})
	}
	return removals
}

func migrationRemovals(t *testing.T, root string) ([]storeRemoval, int) {
	t.Helper()
	read := 0
	var found []storeRemoval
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
		for _, removal := range storeRemovals(string(source)) {
			removal.path = relative
			found = append(found, removal)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read the migrations under %s: %v", directory, err)
	}
	return found, read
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
		if _, err := os.Stat(filepath.Join(directory, "go.mod")); err == nil {
			if info, err := os.Stat(filepath.Join(directory, filepath.FromSlash(storeMigrations))); err == nil && info.IsDir() {
				return directory
			}
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			t.Fatalf("no directory above %s holds go.work or a root go.mod beside %s", here, storeMigrations)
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
