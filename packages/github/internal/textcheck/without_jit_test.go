package textcheck

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Every database a Go file of this module creates runs with JIT off, as production's Cloud SQL
// database does (docs/testing/a-database-a-go-test-creates.md): a function whose body holds a string
// literal that opens a database's creation also calls WithoutJIT on it.
func TestEveryCreatedDatabaseRunsWithoutJIT(t *testing.T) {
	t.Parallel()
	if problems := jitProblems(t, "../.."); len(problems) > 0 {
		t.Fatalf("%d problems:\n\t%s\n"+
			"run pgtest.WithoutJIT on each database a function creates (docs/testing/a-database-a-go-test-creates.md)",
			len(problems), strings.Join(problems, "\n\t"))
	}
}

func TestTheJITCheckNamesEachCreationWithoutWithoutJIT(t *testing.T) {
	t.Parallel()
	opening := "create" + " database"
	root := writeTree(t, map[string]string{
		"leaves/jit.go": "package leaves\n\nfunc make(exec func(string)) {\n\texec(\"" + opening + " x\")\n}\n",
		"keeps/off.go":  "package keeps\n\nfunc make(exec func(string)) {\n\texec(\"" + opening + " x\")\n\texec(WithoutJIT(\"x\"))\n}\n\nfunc WithoutJIT(name string) string { return name }\n",
		// The database a caller makes from this statement needs JIT off all the same.
		"builds/one.go": "package builds\n\nfunc statement() string {\n\treturn \"" + opening + " x\"\n}\n",
	})
	want := []string{"builds/one.go:4 statement", "leaves/jit.go:4 make"}
	if got := jitProblems(t, root); !slices.Equal(got, want) {
		t.Fatalf("the check named %q, want %q", got, want)
	}
}

// A walk that reads no creation, such as a test whose runfiles lack the module's files, has checked
// nothing, and says so rather than passing.
func TestTheJITCheckFailsWhenItReadsNoCreation(t *testing.T) {
	t.Parallel()
	root := writeTree(t, map[string]string{"quiet/quiet.go": "package quiet\n\nfunc nothing() {}\n"})
	if got := jitProblems(t, root); len(got) != 1 || !strings.Contains(got[0], "no database creation") {
		t.Fatalf("over a tree with no creation the check said %q, want that it read none", got)
	}
}

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}
