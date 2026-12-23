package store

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"slices"
	"strconv"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/functionlist"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
)

func TestTheMigrationsFunctionListIsTheMigrations(t *testing.T) {
	t.Parallel()
	classes, err := functionlist.Read(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	want, err := functionlist.Source(classes)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile("sqlfunctions_generated.go")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Error("sqlfunctions_generated.go does not match the shipped migrations; run go generate ./internal/dispatch/store from packages/envoy")
	}
	const analyzerFile = "../../lint/keyedwrite/writing_functions_generated.go"
	wantAnalyzer, err := functionlist.AnalyzerSource(classes)
	if err != nil {
		t.Fatal(err)
	}
	gotAnalyzer, err := os.ReadFile(analyzerFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotAnalyzer, wantAnalyzer) {
		wantNames := stringLiterals(t, "AnalyzerSource", wantAnalyzer)
		gotNames := stringLiterals(t, analyzerFile, gotAnalyzer)
		t.Errorf("%s does not match the shipped migrations: it lacks %v and has %v extra; run go generate ./internal/dispatch/store from packages/envoy",
			analyzerFile, namesNotIn(wantNames, gotNames), namesNotIn(gotNames, wantNames))
	}
}

// stringLiterals is the set of the values of the string literals of a Go source.
func stringLiterals(t *testing.T, name string, source []byte) map[string]bool {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	values := make(map[string]bool)
	ast.Inspect(file, func(node ast.Node) bool {
		if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
			value, err := strconv.Unquote(literal.Value)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			values[value] = true
		}
		return true
	})
	return values
}

// namesNotIn is the names of names that in lacks, sorted.
func namesNotIn(names, in map[string]bool) []string {
	var missing []string
	for name := range names {
		if !in[name] {
			missing = append(missing, name)
		}
	}
	slices.Sort(missing)
	return missing
}

func TestTheFunctionListReadsEveryDefinitionForm(t *testing.T) {
	t.Parallel()
	got, err := functionlist.Read(os.DirFS("testdata"), "sqlfunctions")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Class{
		"tagged_writer":          Write,
		"atomic_writer":          Write,
		"removed":                Read,
		"replaced":               Read,
		"overloaded":             Write,
		"perform_writer":         Write,
		"calling_writer":         Write,
		"direct_locker":          Lock,
		"perform_locker":         Lock,
		"transitive_locker":      Lock,
		"write_over_lock":        Write,
		"execute_writer":         Write,
		"cursor_execute_writer":  Write,
		"cursor_insert_writer":   Write,
		"cursor_update_writer":   Write,
		"bound_cursor_writer":    Write,
		"bound_cursor_is_writer": Write,
		"explain_loop_writer":    Write,
		"explain_query_writer":   Write,
		"cursor_row_locker":      Lock,
		"row_setter":             Read,
	}
	if !maps.Equal(got, want) {
		t.Errorf("fixture functions: got %v, want %v (including the $body$ writer tagged_writer, the writes through EXECUTE, EXPLAIN ANALYZE and a cursor's query, OPEN or bound, FOR or IS, and the trigger that only sets its own row)", got, want)
	}
	for _, sql := range []string{"select overloaded(1)", "select public.overloaded('one'::text)"} {
		if class := sqlclass.Inspect(sql, func(name string) Class { return got[name] }, nil).Class; class != Write {
			t.Errorf("%q: got %v, want Write because another overload writes", sql, class)
		}
	}
	for name, body := range map[string]string{
		"escape string":  `E'update tasks set done = true'`,
		"Unicode string": `U&'update tasks set done = true'`,
	} {
		t.Run(name, func(t *testing.T) {
			fixture := fstest.MapFS{"sql/0001_string_body.up.sql": {
				Data: []byte("create function string_body() returns void language sql as " + body + ";"),
			}}
			_, err := functionlist.Read(fixture, "sql")
			if !errors.Is(err, functionlist.ErrUnsupportedBody) {
				t.Fatalf("reading function with body %s returned %v, want a refusal of that body form", body, err)
			}
		})
	}
}
