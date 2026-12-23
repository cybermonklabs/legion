package capabilitycensus

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

// The infra module's Postgres for the Dispatch server's database: the Cloud SQL versions GCP's
// component accepts and the one it makes where none is set, and the Aurora engine AWS's makes.
// Each is read from this package's directory, as go.mod is (linttest.FromTest), from a file of the
// infra module, which this module cannot import.
const (
	gcpDatabasePin     = "infra/gcp/dispatch.go"
	gcpDatabaseName    = "dispatchDatabaseVersions"
	gcpDatabaseDefault = "defaultDispatchDatabaseVersion"
	awsDatabasePin     = "infra/aws/aurora.go"
	awsDatabaseName    = "auroraEngineVersion"
)

// Each built-in a statement of the capability route may call (readOnlyBuiltins) was read against
// the documentation of every major version of Postgres the Dispatch server's database can run, so
// a new major is read again before its entries pass: postgresMajors is each major GCP's component
// accepts, the one it makes where none is set among them, and the one AWS's makes.
func TestEachBuiltinIsReadForThePostgresDispatchRuns(t *testing.T) {
	t.Parallel()
	accepted := stringList(t, gcpDatabasePin, gcpDatabaseName)
	if fallback := stringConstant(t, gcpDatabasePin, gcpDatabaseDefault); !slices.Contains(accepted, fallback) {
		t.Errorf("%s makes %s where databaseVersion is unset (%s), which %s does not list: default to a version it lists", gcpDatabasePin, fallback,
			gcpDatabaseDefault, gcpDatabaseName)
	}
	var runs []string
	for _, version := range accepted {
		major, ok := strings.CutPrefix(version, "POSTGRES_")
		if !ok {
			t.Fatalf("%s lists %q in %s, which names no Cloud SQL version of Postgres", gcpDatabasePin, version, gcpDatabaseName)
		}
		runs = append(runs, major)
	}
	runs = append(runs, strings.Split(stringConstant(t, awsDatabasePin, awsDatabaseName), ".")[0])
	runs = slices.Compact(slices.Sorted(slices.Values(runs)))
	if !slices.Equal(runs, postgresMajors) {
		t.Errorf("readOnlyBuiltins was read against Postgres %s, and the Dispatch server's database can run %s: read each entry against the documentation of each "+
			"major it can run, and set postgresMajors to them", strings.Join(postgresMajors, " and "), strings.Join(runs, " and "))
	}
}

// A built statement's code gives each text it can build whole, its string literals in the order
// it joins them, so a clause split between two literals is read as one, a part built at run time
// standing as $0 between spaces; a local gives each value it takes, a declaration its value, a
// pure string function the text it builds, a field and a map element each value they can hold;
// a return or a local's value whose guard the call's constant argument refutes, or that no read
// sees, gives none, where an argument built at run time refutes nothing, nor do guards that
// refute every return; a line comment is cut where no part built at run time is in it; and the
// fold's collapse keeps a quoted name's case.
func TestEachTextABuiltStatementsCodeGivesIsReadWhole(t *testing.T) {
	t.Parallel()
	text := func(kind program.TextKind, name string, of ...program.Text) program.Text {
		return program.Text{Kind: kind, Name: name, Of: of}
	}
	constant := func(value string) program.Text { return text(program.TextConst, value) }
	code := newBuiltCode(&program.Program{})
	code.decls["m.table"] = &program.TextDeclaration{Name: "m.table", Value: text(program.TextJoin, "", constant("st"), constant("eps"))}
	code.maps["m.kinds"] = &program.TextMap{Name: "m.kinds", Constant: true, Values: []string{"jobs", "steps"}}
	code.fields["m.t.name"] = []program.FieldLiteral{{Field: "m.t.name", Text: "Runs", Constant: true}}
	in := &program.TextFunc{Name: "m.send"}
	guarded := func(value string, when ...program.TextGuard) program.Text {
		guarded := constant(value)
		guarded.When = when
		return guarded
	}
	held, notHeld := program.TextGuard{Param: 0, Value: "true", Equal: true}, program.TextGuard{Param: 0, Value: "true"}
	code.funcs["m.pick"] = &program.TextFunc{Name: "m.pick", Returns: []program.Text{guarded(" for update", held), guarded("", notHeld)}}
	code.funcs["m.both"] = &program.TextFunc{Name: "m.both", Returns: []program.Text{guarded("a", held), guarded("b", held)}}
	code.funcs["m.local"] = &program.TextFunc{Name: "m.local", Returns: []program.Text{text(program.TextAll, "",
		guarded("x", program.TextGuard{Param: 0, Value: ""}), guarded("y", program.TextGuard{Param: 0, Value: "", Equal: true}), guarded("z", program.TextGuard{Param: -1}))}}
	pick := func(argument program.Text) program.Text {
		return text(program.TextJoin, "", constant("select key from steps"), program.Text{Kind: program.TextCall, Name: "m.pick", Of: []program.Text{argument}})
	}
	for _, row := range []struct {
		name string
		text program.Text
		want []string
	}{
		{"a clause split between two literals", text(program.TextJoin, "", constant("select key from "), text(program.TextDecl, "m.table"), constant(" for"), constant(" update")),
			[]string{"select key from steps for update"}},
		{"a local's values", text(program.TextAll, "", constant("select 1"), constant("SELECT  2")), []string{"select 1", "select 2"}},
		{"a format's verbs", text(program.TextPure, "fmt.Sprintf", constant("select %s from %q where n = %d %%"), constant("a"), text(program.TextField, "m.t.name"),
			text(program.TextOther, "the value n")), []string{`select a from "Runs" where n = $0 %`}},
		{"a join", text(program.TextPure, "strings.Join", constant("a"), constant("b"), constant(", ")), []string{"a, b"}},
		{"a repeat of a constant count", text(program.TextPure, "strings.Repeat", constant("x,"), constant("2")), []string{"x,x,"}},
		{"a repeat of a count built at run time", text(program.TextPure, "strings.Repeat", constant("x"), text(program.TextOther, "the value n")),
			[]string{"", "x", "xx", "xxx"}},
		{"a map's element", text(program.TextJoin, "", constant("select 1 from "), text(program.TextElem, "m.kinds")),
			[]string{"select 1 from", "select 1 from jobs", "select 1 from steps"}},
		{"a local its own value builds", text(program.TextJoin, "", text(program.TextCycle, "q"), constant(" for update")), []string{"$0 for update"}},
		{"a quoted name", constant(`select "NOW"()`), []string{`select "NOW"()`}},
		{"a return its constant argument refutes", pick(constant("false")), []string{"select key from steps"}},
		{"a return its argument cannot refute", pick(text(program.TextOther, "the value locked")), []string{"select key from steps", "select key from steps for update"}},
		{"returns their argument all refutes", program.Text{Kind: program.TextCall, Name: "m.both", Of: []program.Text{constant("false")}}, []string{"a", "b"}},
		{"a local's values its argument refutes or no read sees", program.Text{Kind: program.TextCall, Name: "m.local", Of: []program.Text{constant("")}}, []string{"y"}},
		{"a line comment", constant("select 1 -- note\n from t"), []string{"select 1 from t"}},
		{"a line comment that holds a part built at run time", text(program.TextJoin, "", constant("select 1 -- "), text(program.TextOther, "the value v"),
			constant("\n from t")), []string{"select 1 -- $0 from t"}},
	} {
		texts, more := code.builtTexts(in, &row.text)
		if more || !slices.Equal(texts, row.want) {
			t.Errorf("%s: the code gives %q (more %v), want %q", row.name, texts, more, row.want)
		}
	}
}

// migrationExtensions are the extensions the migrations create, each read in its install script at
// version, the one the test Postgres installs (TestEachExtensionIsReadAtItsPinnedVersion), with why
// nothing of it that a statement of the capability route can reach changes anything outside the
// statement: no function or aggregate of it has a name of readOnlyBuiltins, nor of
// readOnlyFunctions (testdata/postgres_functions.txt lists its functions), so no call the census
// proves resolves to it, and a statement reaches one of its casts or operators only where its text
// names a type of the extension's or an operator name no built-in operator has
// (TestViewCallsAreTheMigrations refuses an extension this does not name).
var migrationExtensions = map[string]extensionRead{
	"btree_gin": {version: "1.3", reason: "GIN operator classes over built-in types, whose support functions, each named gin_..., " +
		"run only in a GIN index's build and scans and compute from their arguments (btree_gin--1.0.sql to btree_gin--1.2--1.3.sql, " +
		"PostgreSQL 16's, 17's and 18's contrib). It creates no cast and no operator"},
	"pg_textsearch": {version: "1.5.1", reason: "the access method bm25; the types bm25vector and bm25query with their input and output " +
		"functions; to_bm25query; = on bm25vector and on bm25query; <@>, scoring text or text[] against a bm25query or a text from its " +
		"arguments and the index it reads; and maintenance and test functions named bm25_..., which write the index and which a " +
		"statement runs only by a call that names them, which provenCall refuses (pg_textsearch--1.5.1.sql). It creates no cast; " +
		"its = takes only its own types, and no built-in operator is named <@>"},
	"vector": {version: "0.8.7", reason: "pgvector: the types vector, halfvec and sparsevec with their input and output functions; " +
		"casts between them and from integer, real, double precision and numeric arrays to them, and from vector and halfvec to " +
		"real[]; their distance, arithmetic and comparison operators; <~> and <%> on bit, names no built-in operator has; the " +
		"aggregates avg and sum over them; and the access methods hnsw and ivfflat (vector--0.8.7.sql, to which " +
		"20261220063613_vector_0_8_7 moves an older install). Each cast and each other operator takes or gives one of its types, " +
		"and each computes from its arguments"},
}

// extensionRead is an extension the census read: the version of its install script it read, and
// why nothing of it a statement of the capability route can reach changes anything outside the
// statement.
type extensionRead struct {
	version, reason string
}

// extensionPins is where the test Postgres (bazel/postgres) pins the version of each extension
// the migrations create, from the module's root, and the pattern its version is read by; btree_gin
// is PostgreSQL's own, so its pin is the server's major, which postgresMajors holds.
const extensionPins = "../../bazel/postgres/extensions.bzl"

var extensionPin = map[string]*regexp.Regexp{
	"btree_gin":     regexp.MustCompile(`_POSTGRESQL\.format\(version = "([0-9]+)\.`),
	"pg_textsearch": regexp.MustCompile(`/postgresql-[0-9]+-pg-textsearch_([0-9.]+)-`),
	"vector":        regexp.MustCompile(`/postgresql-[0-9]+-pgvector_([0-9.]+)-`),
}

// Each extension migrationExtensions names was read at each version the test Postgres installs, so
// a pin moved to another version fails here until it is read again; btree_gin, which PostgreSQL
// ships, was read in the contrib of each major of postgresMajors, and each server the test
// Postgres pins is read.
func TestEachExtensionIsReadAtItsPinnedVersion(t *testing.T) {
	t.Parallel()
	pins, err := os.ReadFile(linttest.FromTest(extensionPins))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(slices.Sorted(maps.Keys(extensionPin)), slices.Sorted(maps.Keys(migrationExtensions))) {
		t.Fatalf("migrationExtensions names %q, and the test reads the pins of %q", slices.Sorted(maps.Keys(migrationExtensions)), slices.Sorted(maps.Keys(extensionPin)))
	}
	for name, pattern := range extensionPin {
		matches := pattern.FindAllSubmatch(pins, -1)
		if len(matches) == 0 {
			t.Errorf("%s pins no version of %s that %s reads", extensionPins, name, pattern)
		}
		for _, match := range matches {
			switch {
			case name == "btree_gin" && !slices.Contains(postgresMajors, string(match[1])):
				t.Errorf("the test Postgres runs PostgreSQL %s, whose btree_gin was not read: read it, and add the major to postgresMajors", match[1])
			case name != "btree_gin" && string(match[1]) != migrationExtensions[name].version:
				t.Errorf("migrationExtensions read %s at %s, and the test Postgres installs %s: read its install script at that version, and set the entry to it",
					name, migrationExtensions[name].version, match[1])
			}
		}
	}
}

// stringConstant is the value of the string constant name the Go file at path, from the module's
// root, declares.
func stringConstant(t *testing.T, path, name string) string {
	t.Helper()
	if text, ok := stringLiteral(declaredValue(t, path, token.CONST, name)); ok {
		return text
	}
	t.Fatalf("%s declares %s other than as a string literal", path, name)
	return ""
}

// stringList is each element of the slice of strings the package-level variable name, of the Go
// file at path from the module's root, holds: a composite literal of string literals.
func stringList(t *testing.T, path, name string) []string {
	t.Helper()
	literal, ok := declaredValue(t, path, token.VAR, name).(*ast.CompositeLit)
	if !ok {
		t.Fatalf("%s declares %s other than as a composite literal", path, name)
	}
	var list []string
	for _, element := range literal.Elts {
		text, ok := stringLiteral(element)
		if !ok {
			t.Fatalf("%s lists %s in %s, which is no string literal", path, types.ExprString(element), name)
		}
		list = append(list, text)
	}
	return list
}

// declaredValue is the value the Go file at path, from the module's root, gives name in a
// declaration of kind tok.
func declaredValue(t *testing.T, path string, tok token.Token, name string) ast.Expr {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), linttest.FromTest(path), nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != tok {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			for index, ident := range value.Names {
				if ident.Name == name && index < len(value.Values) {
					return value.Values[index]
				}
			}
		}
	}
	t.Fatalf("%s declares no %s %s", path, tok, name)
	return nil
}

// stringLiteral is the text of expression where it is a string literal.
func stringLiteral(expression ast.Expr) (string, bool) {
	literal, ok := expression.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	text, err := strconv.Unquote(literal.Value)
	return text, err == nil
}
