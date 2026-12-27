package capabilitycensus

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	gcpDatabasePin     = "infra/gcp/dispatch.go"
	gcpDatabaseName    = "dispatchDatabaseVersions"
	gcpDatabaseDefault = "defaultDispatchDatabaseVersion"
	awsDatabasePin     = "infra/aws/aurora.go"
	awsDatabaseName    = "auroraEngineVersion"
)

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

var migrationExtensions = map[string]extensionRead{
	"btree_gin": {version: "1.3", reason: "GIN operator classes over built-in types, whose support functions, each named gin_..., " +
		"run only in a GIN index's build and scans and compute from their arguments (btree_gin--1.0.sql to btree_gin--1.2--1.3.sql, " +
		"PostgreSQL 17's and 18's contrib). It creates no cast and no operator"},
	"pg_textsearch": {version: "1.5.1", reason: "the access method bm25; the types bm25vector and bm25query with their input and output " +
		"functions; to_bm25query; = on bm25vector and on bm25query; <@>, scoring text or text[] against a bm25query or a text from its " +
		"arguments and the index it reads; and maintenance and test functions named bm25_..., which write the index and which a " +
		"statement runs only by a call that names them, which provenCall refuses (pg_textsearch--1.5.1.sql). It creates no cast; " +
		"its = takes only its own types, and no built-in operator is named <@>"},
	"vector": {version: "0.8.7", reason: "pgvector: the types vector, halfvec and sparsevec with their input and output functions; " +
		"casts between them and from integer, real, double precision and numeric arrays to them, and from vector and halfvec to " +
		"real[]; their distance, arithmetic and comparison operators; <~> and <%> on bit, names no built-in operator has; the " +
		"aggregates avg and sum over them; and the access methods hnsw and ivfflat (vector--0.8.7.sql; a database whose login may " +
		"not update the extension keeps a version from 0.7.0 on, and each of its casts, operators and functions is one of these). " +
		"Each cast and each other operator takes or gives one of its types, and each computes from its arguments"},
}

type extensionRead struct {
	version, reason string
}

const extensionPins = "../../bazel/postgres/extensions.bzl"

var nonDispatchPostgresMajors = map[string]string{
	"16": "extensions.bzl keeps postgresql16 for ompsessions and the AWS bootstrap refusal test; Dispatch requires 17+",
}

var extensionPin = map[string]*regexp.Regexp{
	"btree_gin":     regexp.MustCompile(`_POSTGRESQL\.format\(version = "([0-9]+)\.`),
	"pg_textsearch": regexp.MustCompile(`/postgresql-(?:[0-9]+|\{major\})-pg-textsearch_([0-9.]+)-`),
	"vector":        regexp.MustCompile(`/postgresql-(?:[0-9]+|\{major\})-pgvector_([0-9.]+)-`),
}

func TestEachExtensionIsReadAtItsPinnedVersion(t *testing.T) {
	t.Parallel()
	pins, err := os.ReadFile(testcheckout.In(t, filepath.Join("../../..", extensionPins)))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(slices.Sorted(maps.Keys(extensionPin)), slices.Sorted(maps.Keys(migrationExtensions))) {
		t.Fatalf("migrationExtensions names %q, and the test reads the pins of %q", slices.Sorted(maps.Keys(migrationExtensions)), slices.Sorted(maps.Keys(extensionPin)))
	}
	for name, pattern := range extensionPin {
		matches := pattern.FindAllSubmatch(pins, -1)
		checked := 0
		for _, match := range matches {
			if name == "btree_gin" && nonDispatchPostgresMajors[string(match[1])] != "" {
				continue
			}
			checked++
			switch {
			case name == "btree_gin" && !slices.Contains(postgresMajors, string(match[1])):
				t.Errorf("the test Postgres runs PostgreSQL %s, whose btree_gin was not read: read it, and add the major to postgresMajors", match[1])
			case name != "btree_gin" && string(match[1]) != migrationExtensions[name].version:
				t.Errorf("migrationExtensions read %s at %s, and the test Postgres installs %s: read its install script at that version, and set the entry to it",
					name, migrationExtensions[name].version, match[1])
			}
		}
		if checked == 0 {
			t.Errorf("%s pins no version of %s that %s reads", extensionPins, name, pattern)
		}
	}
}

func stringConstant(t *testing.T, path, name string) string {
	t.Helper()
	if text, ok := stringLiteral(declaredValue(t, path, token.CONST, name)); ok {
		return text
	}
	t.Fatalf("%s declares %s other than as a string literal", path, name)
	return ""
}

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

func declaredValue(t *testing.T, path string, tok token.Token, name string) ast.Expr {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), testcheckout.In(t, filepath.Join("../../..", path)), nil, parser.SkipObjectResolution)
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

func stringLiteral(expression ast.Expr) (string, bool) {
	literal, ok := expression.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	text, err := strconv.Unquote(literal.Value)
	return text, err == nil
}

func TestAParenthesisAfterANameThatCallsNothingIsReadAsNoCall(t *testing.T) {
	t.Parallel()
	for text, want := range map[string][]string{
		"select page.email from (select count(*) as total from people) tally left join (select email from people) page on true": nil,
		"select a from runs join (select 1 as a) s on true":                                                                     nil,
		"update heads set (repo, number) = (select $1, $2) where id = $3":                                                       nil,
		"insert into heads (repo) values ($1) on conflict (repo) do update set (repo) = row(excluded.repo)":                     nil,
		"vacuum (index_cleanup on) public.runs":                                                                                 nil,
		"analyze document_blocks (node_kind), block_refs (node_kind), comments (node_kind)":                                     nil,
		"with recursive , pull_request_heads (repo, number) as not materialized ( select repo, number from public.pull_request_heads) " +
			"select repo from pull_request_heads": nil,
		"with recursive , heads (repo) as ( select repo from pull_request_heads) select repo from heads":   nil,
		"with moved (repo) as (update heads set repo = lower(repo) returning repo) select repo from moved": nil,
		"select join(1)": {"join"},
		"select * from runs, rows_of($1) as (a int)":               {"rows_of"},
		"select * from runs r join rows_of($1) as (a int) on true": {"rows_of"},
	} {
		if got := scanSQL(text, nil).unproven; !slices.Equal(got, want) {
			t.Errorf("scanSQL(%q) reads the unproven calls %q, want %q", text, got, want)
		}
	}
}
