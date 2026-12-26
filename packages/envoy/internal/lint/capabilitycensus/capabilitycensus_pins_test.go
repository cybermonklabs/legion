package capabilitycensus

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func newBuiltCode(prog *program.Program) *builtCode {
	return newBuiltCodeWithBoundaries(prog, Stops.CollectionBoundaries)
}

func editedTree(t *testing.T, tree, file, from, to string) string {
	t.Helper()
	dir := copiedTree(t, filepath.Join(analysistest.TestData(), tree))
	path := filepath.Join(dir, "src", "github.com", "sjawhar", "envoy", filepath.FromSlash(file))
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(text), from) {
		t.Fatalf("%s holds no %q to edit", file, from)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(text), from, to, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAnEditOfAPackageLevelQueryADepsReadSendsMovesItsPin(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "forwards"), newAnalyzer(forwarded), linttest.Unmatched, serverTree),
		servedReports...)
	dir := editedTree(t, "forwards", "internal/dispatch/indexer/indexer.go", `const titleQuery = "select title from rows where key = $1"`,
		`const titleQuery = "select title from rows where key = $1 and title <> ''"`)
	got := linttest.Reported(t, dir, newAnalyzer(forwarded), linttest.Unmatched, serverTree)
	pinned := servedVariant + "cmd/dispatch/main.go:3: capabilitycensus: unread: " + endpointToken + ": Census.DepsReads pins the code beneath main's " +
		"implementation of it that reads rows as " + pinsText(dialReads) + ", and it now hashes to "
	moved := slices.IndexFunc(got, func(line string) bool {
		now, ok := strings.CutPrefix(line, pinned)
		return ok && strings.Contains(now, "indexer.ReadTitle ") && !strings.Contains(now, "indexer.ReadTitle "+dialReads["indexer.ReadTitle"])
	})
	if moved < 0 {
		t.Fatalf("an edit of titleQuery, which indexer.ReadTitle sends, moves no pin of Census.DepsReads: the census reports %q", got)
	}
	linttest.Expect(t, slices.Delete(slices.Clone(got), moved, moved+1), servedReports...)
}

func TestAnEditOfAPackageLevelQueryBeneathAWriterReadsEntryMovesItsBeneathPin(t *testing.T) {
	t.Parallel()
	dir := editedTree(t, "corpus/nostop", "internal/dispatch/api/rows_writer.go", `const keptNamesQuery = "select login from people where project = $1"`,
		`const keptNamesQuery = "select login from people where project = $1 and login <> ''"`)
	table := corpusTables["nostop"]
	pin := table.writerReads["api.server.keptParticipants"].beneath["api.server.keptNames"]
	pinned := "the entry of Census.WriterReads of it pins the code of api.server.keptNames in Beneath as " + pin + ", a function beneath it that reads rows, " +
		"and that code now hashes to "
	moved := func(dir string) bool {
		pins, err := os.ReadFile(filepath.Join(dir, "stops_held.txt"))
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(linttest.Reported(t, dir, newAnalyzer(table.census(string(pins))), linttest.Unmatched, apiTree), func(line string) bool {
			return strings.Contains(line, pinned) && strings.Contains(line, "api.server.keptParticipants")
		})
	}
	if moved(filepath.Join(analysistest.TestData(), "corpus", "nostop")) {
		t.Fatalf("the Beneath pin of api.server.keptNames under api.server.keptParticipants, %s, is not the hash of its code with keptNamesQuery", pin)
	}
	if !moved(dir) {
		t.Fatalf("an edit of keptNamesQuery, which api.server.keptNames sends beneath the entry of api.server.keptParticipants, moves no Beneath pin")
	}
}

func TestBuiltReadFunctionsPinReturnedDeclarationsBehindACallback(t *testing.T) {
	t.Parallel()
	const rows = "internal/dispatch/api/rows_callback.go"
	const source = `package api

import (
	"context"
	"slices"
	"strings"
)

const callbackMarker = "true"
const callbackTail = "true"

var callbackPredicate = callbackPredicateSQL()

func callbackPredicateSQL() string { return callbackTail }

const callbackKind = "first"
var callbackValues = [...]string{callbackKind}
var callbackRelations = []string{"second"}
var callbackKindsList = strings.Join(callbackKinds(), ",") + strings.Join(callbackArms(), ",")

func callbackKinds() []string {
	kinds := append(slices.Clone(callbackValues[:]), callbackRelations...)
	slices.Sort(kinds)
	return kinds
}

func callbackArms() []string {
	arms := []string{callbackKind}
	arms = append(arms, callbackRelations...)
	return arms
}

const callbackColumn = "true"

func callbackColumnSQL(column string) string { return column + " and true" }

func callbackConstructor() string { return callbackColumnSQL(callbackColumn) }

const callbackIntOutput = "true"
const callbackCollectionOutput = "true"
var callbackIntArms = []string{callbackIntOutputSQL()}
var callbackCollectionArms = []string{callbackCollectionOutputSQL()}
func callbackIntOutputSQL() string { return callbackIntOutput }
func callbackCollectionOutputSQL() string { return callbackCollectionOutput }
func callbackIntCollection() (int, []string) { return 1, callbackIntArms }
func callbackCollectionInt() ([]string, int) { return callbackCollectionArms, 1 }

var callbackUnrelated func() string

func callbackElsewhere() string { return callbackColumnSQL(callbackUnrelated()) }

func callbackSQL() string {
	return callbackMarker + " and " + callbackPredicate + " and '" + callbackKindsList + "' <> ''"
}

func callbackStatement(visible, supplied func() string) string {
	return "select 1 where " + visible() + " and " + supplied()
}

func callbackRead(ctx context.Context, q queryer, visible, supplied func() string) error {
	_, err := q.Exec(ctx, callbackStatement(visible, supplied))
	return err
}
`
	tree := editedTree(t, "writetexts", textsRows,
		"func (s *server) judgeCommentWrite(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {\n\treturn nil, nil",
		"func (s *server) judgeCommentWrite(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {\n\treturn nil, callbackRead(ctx, q, callbackSQL, callbackConstructor)")
	writeSource := func(t *testing.T, dir, text string) {
		t.Helper()
		path := filepath.Join(dir, "src", "github.com", "sjawhar", "envoy", filepath.FromSlash(rows))
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeSource(t, tree, source)
	key := SiteKey{Function: "api.callbackRead", Form: "Exec", Ordinal: 1}
	entry := BuiltRead{Code: "0000000000000000", Reason: "the callback returns boolean predicates from the pinned declarations; " +
		"callbackConstructor supplies the pinned callbackColumn declaration to callbackColumnSQL",
		Functions: []string{apiTree + ".callbackSQL", apiTree + ".callbackColumnSQL", apiTree + ".callbackConstructor",
			apiTree + ".callbackIntCollection", apiTree + ".callbackCollectionInt"},
		Leaves: []string{"the call visible in " + apiTree + ".callbackStatement",
			"the call supplied in " + apiTree + ".callbackStatement",
			"strings.Join of a slice that is no literal in " + apiTree + ".callbackKindsList",
			"parameter 0 of " + apiTree + ".callbackColumnSQL, a builder Census.BuiltReads pins, whose arguments the statement's own text does not give"}}
	table := held(t, Census{StatusAnswerers: answerers, ResultOnly: Stops.ResultOnly, Mappings: []Mapping{noRowsMapping},
		BuiltReads: map[SiteKey]BuiltRead{key: entry}}, "writetexts")
	reports := func(t *testing.T, dir string, table Census, coverFailures bool) []string {
		t.Helper()
		analyzer := newAnalyzer(table)
		if coverFailures {
			analyzer.Run = func(pass *analysis.Pass) (any, error) {
				current := table
				if pass.Pkg.Path() == apiTree && program.IsRoot(pass) {
					prog := pass.ResultOf[program.Analyzer].(*program.Result).Program()
					code := newBuiltCode(prog)
					fn, text := prog.Func(apiTree, "callbackRead"), code.funcs[apiTree+".callbackRead"]
					if fn == nil || text == nil || len(text.Sent) != 1 {
						t.Fatal("the callback read keeps no single SQL statement")
					}
					w := &writesWalk{c: &checker{reader: &reader{pass: pass}}}
					entry := table.BuiltReads[key]
					built := w.build(code, writeStatement{fn: &node{fn: fn}, at: place{site: fn.Package.Site(text.Sent[0].At)}}, entry.Functions)
					if !built.read || built.hash != "" || len(built.others) == 0 {
						t.Errorf("the unsafe callback supplies read %t, pin %q and failures %q, want readable text with hard-invalid dependencies", built.read, built.hash, built.others)
					}
					entry.Leaves = slices.Concat(entry.Leaves, built.others)
					current.BuiltReads = map[SiteKey]BuiltRead{key: entry}
				}
				return nil, judgePass(pass, current)
			}
		}
		var found []string
		for _, line := range linttest.Reported(t, dir, analyzer, linttest.Unmatched, apiTree) {
			if strings.HasPrefix(line, pass) && strings.Contains(line, "capabilitycensus: writes: api.callbackRead:") {
				found = append(found, line)
			}
		}
		return found
	}
	got := reports(t, tree, table, false)
	const prefix = "Census.BuiltReads pins the code that builds its statement as 0000000000000000, and that code now hashes to "
	if len(got) != 1 {
		t.Fatalf("the unpinned callback read reports %q, want one stale-pin diagnostic", got)
	}
	_, now, found := strings.Cut(got[0], prefix)
	if !found {
		t.Fatalf("the unpinned callback read reports %q, want a stale-pin diagnostic", got)
	}
	entry.Code, _, _ = strings.Cut(now, ": ")
	if len(entry.Code) != 16 || strings.ContainsAny(entry.Code, " \n") {
		t.Fatalf("the callback read's diagnostic gives an invalid code pin %q", entry.Code)
	}
	table.BuiltReads[key] = entry
	linttest.Expect(t, reports(t, tree, table, false))
	for _, row := range []struct {
		name, from, to, extra, want, also, supplier string
		leaves                                      []string
		functions                                   []string
		unpinnable, coverFailures                   bool
	}{
		{name: "returned-constant-lock", from: `const callbackMarker = "true"`,
			to: `const callbackMarker = "pg_try_advisory_lock(1) and true"`, want: "pg_try_advisory_lock"},
		{name: "transitive-returned-constant", from: `const callbackTail = "true"`,
			to: `const callbackTail = "false"`, want: "and that code now hashes to "},
		{name: "transitive-returned-constant-lock", from: `const callbackTail = "true"`,
			to: `const callbackTail = "pg_try_advisory_lock(1) and true"`, want: "pg_try_advisory_lock"},
		{name: "transitive-returned-function", from: `func callbackPredicateSQL() string { return callbackTail }`,
			to: `func callbackPredicateSQL() string { return "false" }`, want: "and that code now hashes to "},
		{name: "explicit-supplier-actual-argument-declaration", from: `const callbackColumn = "true"`,
			to: `const callbackColumn = "false"`, want: "and that code now hashes to "},
		{name: "explicit-supplier-actual-argument-lock", from: `const callbackColumn = "true"`,
			to: `const callbackColumn = "pg_try_advisory_lock(1) and true"`, want: "pg_try_advisory_lock"},
		{name: "collection-supplier", from: "slices.Sort(kinds)", to: "slices.Sort(kinds)\n\tkinds = append(kinds, \"third\")",
			want: "and that code now hashes to "},
		{name: "collection-array", from: `var callbackValues = [...]string{callbackKind}`, to: `var callbackValues = [...]string{callbackKind, "third"}`,
			want: "and that code now hashes to "},
		{name: "collection-slice", from: `var callbackRelations = []string{"second"}`, to: `var callbackRelations = []string{"third"}`,
			want: "and that code now hashes to "},
		{name: "collection-constant", from: `const callbackKind = "first"`, to: `const callbackKind = "third"`,
			want: "and that code now hashes to "},
		{name: "collection-local-supplier", from: `arms := []string{callbackKind}`, to: `arms := []string{callbackKind, "third"}`,
			want: "and that code now hashes to "},
		{name: "integer-first-output-dependency", from: `const callbackIntOutput = "true"`,
			to: `const callbackIntOutput = "false"`, want: "and that code now hashes to "},
		{name: "collection-first-output-dependency", from: `const callbackCollectionOutput = "true"`,
			to: `const callbackCollectionOutput = "false"`, want: "and that code now hashes to "},
		{name: "integer-first-output-helper", from: "func callbackIntOutputSQL() string { return callbackIntOutput }",
			to: `func callbackIntOutputSQL() string { return "false" }`, want: "and that code now hashes to "},
		{name: "collection-first-output-helper", from: "func callbackCollectionOutputSQL() string { return callbackCollectionOutput }",
			to: `func callbackCollectionOutputSQL() string { return "false" }`, want: "and that code now hashes to "},
		{name: "integer-first-assigned-output", extra: "\nfunc assignIntOutput() { callbackIntArms = []string{\"false\"} }\n",
			leaves: []string{"the package-level variable " + apiTree + ".callbackIntArms, which a function of the module assigns"},
			want:   "its entry of Census.BuiltReads cannot pin code whose dependencies the census cannot pin", unpinnable: true},
		{name: "collection-first-assigned-output", extra: "\nfunc assignCollectionOutput() { callbackCollectionArms = []string{\"false\"} }\n",
			leaves: []string{"the package-level variable " + apiTree + ".callbackCollectionArms, which a function of the module assigns"},
			want:   "its entry of Census.BuiltReads cannot pin code whose dependencies the census cannot pin", unpinnable: true},
		{name: "integer-first-mutated-output", from: "return 1, callbackIntArms",
			to:       "arms := []string{callbackIntOutputSQL()}; fillOutput(arms); return 1, arms",
			extra:    "\nfunc fillOutput(arms []string) { arms[0] = \"false\" }\n",
			supplier: "fillOutput", coverFailures: true,
			want: "its entry of Census.BuiltReads cannot pin code whose dependencies the census cannot pin", unpinnable: true},
		{name: "collection-first-mutated-output", from: "return callbackCollectionArms, 1",
			to:       "arms := []string{callbackCollectionOutputSQL()}; fillOutput(arms); return arms, 1",
			extra:    "\nfunc fillOutput(arms []string) { arms[0] = \"false\" }\n",
			supplier: "fillOutput", coverFailures: true,
			want: "its entry of Census.BuiltReads cannot pin code whose dependencies the census cannot pin", unpinnable: true},
		{name: "collection-local-supplier-lock", from: `arms := []string{callbackKind}`,
			to: `arms := []string{callbackKind, "pg_try_advisory_lock(1)"}`, want: "pg_try_advisory_lock"},
		{name: "collection-local-unsupported", from: `arms := []string{callbackKind}`, to: `arms := callbackUnknownArms()`,
			extra: "\nvar callbackUnknownArms func() []string\n", want: "the call callbackUnknownArms in " + apiTree + ".callbackArms"},
		{name: "collection-in-place-helper", from: "arms = append(arms, callbackRelations...)\n\treturn arms",
			to:       "arms = append(arms, callbackRelations...)\n\tcallbackFillArms(arms)\n\treturn arms",
			extra:    "\nfunc callbackFillArms(arms []string) { arms[0] = \"true\" }\n",
			supplier: "callbackFillArms",
			want:     "its entry of Census.BuiltReads cannot pin code whose dependencies the census cannot pin", unpinnable: true},
		{name: "collection-in-place-helper-lock", from: "arms = append(arms, callbackRelations...)\n\treturn arms",
			to:       "arms = append(arms, callbackRelations...)\n\tcallbackFillArms(arms)\n\treturn arms",
			extra:    "\nfunc callbackFillArms(arms []string) { arms[0] = \"' or pg_try_advisory_lock(1) or '\" }\n",
			supplier: "callbackFillArms",
			want:     "its entry of Census.BuiltReads cannot pin code whose dependencies the census cannot pin", unpinnable: true},
		{name: "collection-in-place-helper-with-a-leaf", from: "arms = append(arms, callbackRelations...)\n\treturn arms",
			to:       "arms = append(arms, callbackRelations...)\n\tcallbackFillArms(arms)\n\treturn arms",
			extra:    "\nfunc callbackFillArms(arms []string) { arms[0] = \"true\" }\n",
			supplier: "callbackFillArms", coverFailures: true,
			want: "its entry of Census.BuiltReads cannot pin code whose dependencies the census cannot pin", unpinnable: true},
		{name: "collection-address-taken", extra: "\nvar callbackValuesAlias = &callbackValues\nfunc init() { callbackValuesAlias[0] = \"third\" }\n",
			want: "the package-level variable " + apiTree + ".callbackValues, which a function of the module assigns"},
		{name: "collection-initializer-copy", from: "var callbackKindsList =",
			to:   "var callbackCopied = copy(callbackValues[:], []string{\"' or pg_try_advisory_lock(1) or '\"})\nvar callbackKindsList =",
			want: "the package-level variable " + apiTree + ".callbackValues, which a function of the module assigns"},
		{name: "collection-initializer-alias-copy", from: "var callbackKindsList =",
			to:   "var callbackValuesView = callbackValues[:]\nvar callbackCopied = copy(callbackValuesView, []string{\"' or pg_try_advisory_lock(1) or '\"})\nvar callbackKindsList =",
			want: "the package-level variable " + apiTree + ".callbackValues, which a function of the module assigns"},
		{name: "collection-tuple-result", from: "arms := []string{callbackKind}",
			to: "_, arms := callbackParts()", extra: "\nconst callbackTuplePredicate = \"true\"\nfunc callbackParts() (string, []string) { arms := []string{callbackTuplePredicate}; fillTuple(arms); return \"label\", arms }\nfunc fillTuple(arms []string) { arms[0] = callbackTuplePredicate }\n",
			want: "its entry of Census.BuiltReads cannot pin code whose dependencies the census cannot pin", unpinnable: true},
		{name: "collection-tuple-result-lock", from: "arms := []string{callbackKind}",
			to: "_, arms := callbackParts()", extra: "\nconst callbackTuplePredicate = \"' or pg_try_advisory_lock(1) or '\"\nfunc callbackParts() (string, []string) { arms := []string{callbackTuplePredicate}; fillTuple(arms); return \"label\", arms }\nfunc fillTuple(arms []string) { arms[0] = callbackTuplePredicate }\n",
			want: "its entry of Census.BuiltReads cannot pin code whose dependencies the census cannot pin", unpinnable: true},
		{name: "collection-tuple-result-with-a-leaf", from: "arms := []string{callbackKind}",
			to: "_, arms := callbackParts()", extra: "\nconst callbackTuplePredicate = \"true\"\nfunc callbackParts() (string, []string) { arms := []string{callbackTuplePredicate}; fillTuple(arms); return \"label\", arms }\nfunc fillTuple(arms []string) { arms[0] = callbackTuplePredicate }\n",
			supplier: "fillTuple", coverFailures: true,
			want: "its entry of Census.BuiltReads cannot pin code whose dependencies the census cannot pin", unpinnable: true},
		{name: "nested-invalid-supplier-with-a-leaf", extra: "\nvar callbackInnerQuery = \"select 1\"\nvar callbackInnerAlias = &callbackInnerQuery\n" +
			"func callbackNestedOuter() string { return callbackNestedInner() }\n" +
			"func callbackNestedInner() string {\n\t_ = func() {\n\t\tvar q interface { Exec(context.Context, string) (int, error) }\n" +
			"\t\t_, _ = q.Exec(context.Background(), callbackInnerQuery)\n\t}\n\treturn \"true\"\n}\n",
			functions: []string{apiTree + ".callbackNestedOuter"},
			leaves:    []string{"the package-level variable " + apiTree + ".callbackInnerQuery, which a function of the module assigns"},
			want:      "its entry of Census.BuiltReads cannot pin code whose dependencies the census cannot pin", unpinnable: true},
		{name: "nested-direct-invalid-supplier", extra: "\nvar callbackInnerQuery = \"select 1\"\nvar callbackInnerAlias = &callbackInnerQuery\n" +
			"func callbackInnerSQL() string { return callbackInnerQuery }\n" +
			"func callbackNestedOuter() string { return callbackNestedInner() }\n" +
			"func callbackNestedInner() string {\n\tvar q interface { Exec(context.Context, string) (int, error) }\n" +
			"\t_, _ = q.Exec(context.Background(), callbackInnerSQL())\n\treturn \"true\"\n}\n",
			functions: []string{apiTree + ".callbackNestedOuter"},
			want:      "its entry of Census.BuiltReads cannot pin code whose dependencies the census cannot pin", unpinnable: true},
		{name: "nested-direct-unpinnable-supplier", extra: "\nfunc callbackParts() (string, []string) { arms := []string{\"true\"}; fillTuple(arms); return \"\", arms }\nfunc fillTuple(arms []string) { arms[0] = \"false\" }\n" +
			"func callbackInnerSQL() string { _, arms := callbackParts(); return strings.Join(arms, \",\") }\n" +
			"func callbackNestedOuter() string { return callbackNestedInner() }\n" +
			"func callbackNestedInner() string {\n\tvar q interface { Exec(context.Context, string) (int, error) }\n" +
			"\t_, _ = q.Exec(context.Background(), callbackInnerSQL())\n\treturn \"true\"\n}\n",
			functions: []string{apiTree + ".callbackNestedOuter"},
			want:      "its entry of Census.BuiltReads cannot pin code whose dependencies the census cannot pin", unpinnable: true},
		{name: "invalid-hash-only-supplier", extra: "\nvar callbackOuterAlias = &callbackPredicate\nfunc callbackOuter() func() string { return func() string {\n" +
			"\tvar q interface { Exec(context.Context, string) (int, error) }\n\t_, _ = q.Exec(context.Background(), callbackPredicate)\n\treturn \"true\"\n} }\n",
			functions: []string{apiTree + ".callbackOuter"}, want: "whose dependencies the census cannot pin"},
		{name: "invalid-sender", from: "_, err := q.Exec(ctx, callbackStatement(visible, supplied))",
			to:    "_ = func() { _, _ = q.Exec(ctx, callbackPredicate) }\n\t_, err := q.Exec(ctx, callbackStatement(visible, supplied))",
			extra: "\nvar callbackSenderAlias = &callbackPredicate\n",
			want:  "its entry of Census.BuiltReads cannot pin code whose dependencies the census cannot pin",
			also:  "it sends a statement whose SQL the census cannot read, so it cannot tell it from a write: name the statement with a constant"},
		{name: "collection-unsupported-call", from: "slices.Sort(kinds)", to: "slices.Sort(kinds)\n\tkinds = callbackUnknown()",
			extra: "\nvar callbackUnknown func() []string\n", want: "the call callbackUnknown in " + apiTree + ".callbackKinds"},
		{name: "assigned-declaration", extra: "\nfunc assignCallbackPredicate() { callbackPredicate = \"false\" }\n",
			want: "the package-level variable " + apiTree + ".callbackPredicate, which a function of the module assigns"},
		{name: "address-taken-declaration", extra: "\nvar callbackAlias = &callbackPredicate\nfunc init() { *callbackAlias = \"pg_try_advisory_lock(1) and true\" }\n",
			want: "the package-level variable " + apiTree + ".callbackPredicate, which a function of the module assigns"},
		{name: "dynamic-declaration", from: "var callbackPredicate = callbackPredicateSQL()",
			to: `var callbackPredicate = (func() string { return "true" })()`, want: "which no hash of code holds"},
		{name: "missing-return-summary", from: "var callbackPredicate = callbackPredicateSQL()",
			to: "var callbackPredicate = callbackMissing()", extra: "\nfunc callbackMissing() string\n",
			want: "a call of " + apiTree + ".callbackMissing, whose result the census holds no text of"},
		{name: "recursive-return", from: `func callbackPredicateSQL() string { return callbackTail }`,
			to:   `func callbackPredicateSQL() string { return callbackPredicateSQL() + callbackPredicateSQL() }`,
			want: "nested deeper than the census follows"},
		{name: "opaque-return-without-a-leaf", from: `func callbackPredicateSQL() string { return callbackTail }`,
			to:    `func callbackPredicateSQL() string { return callbackOpaque() }`,
			extra: "\nvar callbackOpaque func() string\n", want: "the call callbackOpaque in " + apiTree + ".callbackPredicateSQL"},
		{name: "opaque-return-with-a-leaf", from: `func callbackPredicateSQL() string { return callbackTail }`,
			to: `func callbackPredicateSQL() string { return callbackOpaque() }`, extra: "\nvar callbackOpaque func() string\n",
			leaves: []string{"the call callbackOpaque in " + apiTree + ".callbackPredicateSQL"}, want: "and that code now hashes to "},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := copiedTree(t, tree)
			changed := source
			if row.from != "" {
				if strings.Count(changed, row.from) != 1 {
					t.Fatalf("the callback source holds no unique %q", row.from)
				}
				changed = strings.Replace(changed, row.from, row.to, 1)
			}
			writeSource(t, dir, changed+row.extra)
			table := table
			table.BuiltReads = map[SiteKey]BuiltRead{key: entry}
			if len(row.functions) > 0 {
				changed := table.BuiltReads[key]
				changed.Functions = append(slices.Clone(changed.Functions), row.functions...)
				table.BuiltReads[key] = changed
			}
			if len(row.leaves) > 0 {
				changed := table.BuiltReads[key]
				changed.Leaves = append(slices.Clone(changed.Leaves), row.leaves...)
				table.BuiltReads[key] = changed
			}
			got := reports(t, dir, table, row.coverFailures)
			wanted := []string{row.want}
			if row.also != "" {
				wanted = append(wanted, row.also)
			}
			if len(got) != len(wanted) {
				t.Fatalf("the callback read reports %q, want one diagnostic for each of %q", got, wanted)
			}
			for _, want := range wanted {
				matches := 0
				for _, line := range got {
					if strings.Contains(line, want) {
						matches++
					}
				}
				if matches != 1 {
					t.Fatalf("the callback read reports %q, want exactly one diagnostic containing %q", got, want)
				}
			}
			if row.unpinnable {
				if row.supplier != "" && !strings.Contains(got[0], apiTree+"."+row.supplier) {
					t.Fatalf("the hard dependency diagnostic loses supplier %s: %q", row.supplier, got)
				}
				for _, leaf := range row.leaves {
					if !strings.Contains(got[0], leaf) {
						t.Fatalf("the hard dependency diagnostic loses supplier failure %q: %q", leaf, got)
					}
				}
				changed := table.BuiltReads[key]
				changed.Code = ""
				table.BuiltReads[key] = changed
				if got := reports(t, dir, table, row.coverFailures); !slices.ContainsFunc(got, func(line string) bool { return strings.Contains(line, row.want) }) {
					t.Fatalf("an empty pin covers hard-invalid dependencies of %s: %q", row.name, got)
				}
				return
			}
			if len(row.leaves) > 0 {
				_, now, found := strings.Cut(got[0], "and that code now hashes to ")
				if !found {
					t.Fatal("the explicitly named opaque return did not reach its code pin")
				}
				changed := table.BuiltReads[key]
				changed.Code, _, _ = strings.Cut(now, ": ")
				table.BuiltReads[key] = changed
				linttest.Expect(t, reports(t, dir, table, false))
			}
		})
	}
}

func TestAReadBeneathADepsFieldMainFillsWithACallsResultIsPinned(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, store, extra string
		unfollowed         bool
	}{
		{name: "calls-result", store: "options.Made = madeBy()"},
		{name: "unread-main-store", store: `options.Made = madeBy()
	func(value any) { options.Made, _ = value.(func() string) }(nil)`, unfollowed: true},
		{name: "unread-copied-served-store", store: `options.Made = madeBy()
	options.Made = served.AnyWiring(nil).Later`, extra: `package served

func AnyWiring(value any) Wiring {
	var wiring Wiring
	wiring.Later, _ = value.(func() string)
	return wiring
}
`, unfollowed: true},
		{name: "unread-served-store", store: `options.Made = madeBy()
	_ = served.AnyOptions(nil)`, extra: `package served

func AnyOptions(value any) Options {
	var options Options
	options.Made, _ = value.(func() string)
	return options
}
`, unfollowed: true},
		{name: "unread-served-parameter", store: `options.Made = madeBy()
	_ = served.WithMade(madeBy())`, extra: `package served

func WithMade(made func() string) Options {
	return Options{Made: made}
}
`, unfollowed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := filepath.Join(analysistest.TestData(), "forwards")
			if row.unfollowed {
				dir = editedTree(t, "forwards", "cmd/dispatch/main.go", "options.Made = madeBy()", row.store)
			}
			if row.extra != "" {
				path := filepath.Join(dir, "src", "github.com", "sjawhar", "envoy", "internal", "dispatch", "served", "z_pins.go")
				if err := os.WriteFile(path, []byte(row.extra), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			wired := forwarded
			wired.DepsFields = map[string]string{endpointToken: forwarded.DepsFields[endpointToken], "served.Options.Made": "main sets what madeBy answers"}
			wired.MainHashes = map[string]string{endpointToken: dialHash, "served.Options.Made": ""}
			got := linttest.Reported(t, dir, newAnalyzer(wired), linttest.Unmatched, serverTree)
			want := "capabilitycensus: unread: served.Options.Made: Census.DepsReads pins the code beneath main's implementation of it that reads rows as " +
				"none, and it now hashes to indexer.ReadTitle "
			if !slices.ContainsFunc(got, func(line string) bool { return strings.Contains(line, want) }) {
				t.Fatalf("main stores in served.Options.Made what madeBy answers, a literal that reads a title, and Census.DepsReads pins none of it: "+
					"the census reports %q", got)
			}
			const unread = "main stores in it a parameter or a value Census.DepsReads cannot follow"
			var gotUnread, wantUnread []string
			for _, line := range got {
				if strings.Contains(line, unread) {
					gotUnread = append(gotUnread, line)
				}
			}
			if row.unfollowed {
				wantUnread = []string{servedVariant + "cmd/dispatch/main.go:3: capabilitycensus: unread: served.Options.Made: " + unread}
			}
			linttest.Expect(t, gotUnread, wantUnread...)
		})
	}
}

func TestExhaustedDepsReadCannotMatchAnEmptyPin(t *testing.T) {
	t.Parallel()
	query := "var titleQuery = queryBound0()\n"
	for depth := range 35 {
		next := "queryBound" + strconv.Itoa(depth+1) + "()"
		query += "func queryBound" + strconv.Itoa(depth) + "() string { return " + next + " }\n"
	}
	query += `func queryBound35() string { return "select title from rows where key = $1" }`
	dir := editedTree(t, "forwards", "internal/dispatch/indexer/indexer.go", `const titleQuery = "select title from rows where key = $1"`, query)
	table := forwarded
	table.DepsReads = map[string]map[string]string{endpointToken: {}}
	for name, pin := range forwarded.DepsReads[endpointToken] {
		table.DepsReads[endpointToken][name] = pin
	}
	table.DepsReads[endpointToken]["indexer.ReadTitle"] = ""
	got := linttest.Reported(t, dir, newAnalyzer(table), linttest.Unmatched, serverTree)
	if !slices.ContainsFunc(got, func(line string) bool {
		return strings.Contains(line, "Census.DepsReads cannot pin indexer.ReadTitle, whose dependencies the census cannot pin")
	}) {
		t.Fatalf("the exhausted read matches an empty dependency pin: the census reports %q", got)
	}
}

func TestUnpinnableDeclaredSQLCannotSupplyAPin(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		assigned bool
		value    program.Text
	}{
		{name: "mutable", assigned: true, value: program.Text{Kind: program.TextConst, Name: "select 1"}},
		{name: "missing", value: program.Text{Kind: program.TextDecl, Name: "m.missing"}},
		{name: "exhausted", value: program.Text{Kind: program.TextAll, Of: make([]program.Text, 1<<16+1)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			pkg := &program.Package{
				Declarations: []program.TextDeclaration{{Name: "m.query", Code: "query", Var: true, Value: row.value}},
				Texts: []program.TextFunc{
					{Name: "m.named", Code: "named", Names: []string{"m.query"}},
					{Name: "m.built", Code: "built", Built: []program.Text{{Kind: program.TextDecl, Name: "m.query"}}},
				},
				Hashes: []program.TextHash{{Name: "m.hashed", Code: "hashed", Names: []string{"m.query"}}},
			}
			if row.assigned {
				pkg.AssignedVars = []string{"m.query"}
			}
			code := newBuiltCode(&program.Program{Packages: []*program.Package{pkg}})
			r := &run{c: &checker{reader: &reader{pass: &analysis.Pass{TypesInfo: &types.Info{}}}}}
			if got := code.withNames("literal", "literal", []string{"m.query"}); got != "" {
				t.Errorf("an unpinnable literal dependency supplies hash %q", got)
			}
			for _, name := range []string{"m.named", "m.hashed"} {
				if got := code.ownCode(name); got != "" {
					t.Errorf("%s supplies own pin %q despite its unpinnable declaration", name, got)
				}
			}
			for _, name := range []string{"m.named", "m.built", "m.hashed"} {
				object := types.NewFunc(token.NoPos, types.NewPackage("m", "m"), strings.TrimPrefix(name, "m."), types.NewSignatureType(nil, nil, nil, nil, nil, false))
				if got := r.entryCode(code, &node{name: name, object: object}); got != "" {
					t.Errorf("%s supplies carry pin %q despite its unpinnable declaration", name, got)
				}
				if got := code.functionCode(name); got != "" {
					t.Errorf("%s supplies pin %q despite its unpinnable declaration", name, got)
				}
				if got, found := code.pinned(name); found {
					t.Errorf("%s supplies facts pin %q despite its unpinnable declaration", name, got)
				}
			}
			if got, found := code.pinned("m.query"); found {
				t.Errorf("an unpinnable declaration supplies facts pin %q", got)
			}
			for _, name := range []string{"m.query", "m.named", "m.hashed"} {
				if got, missing := code.codeOf([]string{name}); got != "" || !slices.Equal(missing, []string{name}) {
					t.Errorf("%s supplies ParamSent pin %q and missing %q", name, got, missing)
				}
			}
		})
	}
}

func TestCarryPinsFindNamedCodeWithoutARecordedFunction(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/m"
	pkg := types.NewPackage(path, "m")
	for _, name := range []string{"text", "hashed", "emptyText", "emptyHash", "missing"} {
		pkg.Scope().Insert(types.NewFunc(token.NoPos, pkg, name, types.NewSignatureType(nil, nil, nil, nil, nil, false)))
	}
	var imports []*types.Package
	for _, path := range []string{"github.com/sjawhar/envoy/first/ambiguous", "github.com/sjawhar/envoy/second/ambiguous"} {
		imported := types.NewPackage(path, "ambiguous")
		imported.Scope().Insert(types.NewFunc(token.NoPos, imported, "run", types.NewSignatureType(nil, nil, nil, nil, nil, false)))
		imports = append(imports, imported)
	}
	pkg.SetImports(imports)
	code := newBuiltCode(&program.Program{Packages: []*program.Package{{
		Texts: []program.TextFunc{
			{Name: path + ".text", Code: "text"},
			{Name: path + ".emptyText"},
		},
		Hashes: []program.TextHash{
			{Name: path + ".hashed", Code: "hashed"},
			{Name: path + ".emptyHash"},
			{Name: imports[0].Path() + ".run", Code: "first"},
			{Name: imports[1].Path() + ".run", Code: "second"},
		},
	}}})
	r := &run{c: &checker{reader: &reader{pass: &analysis.Pass{Pkg: pkg}}}}
	for _, row := range []struct {
		name, want string
	}{
		{name: "m.text", want: "text"},
		{name: "m.hashed", want: "hashed"},
		{name: "m.emptyText"},
		{name: "m.emptyHash"},
		{name: "m.missing"},
		{name: "m.text.Check"},
		{name: "ambiguous.run"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := r.entryCode(code, &node{name: row.name}); got != row.want {
				t.Fatalf("the unrecorded function %s supplies carry pin %q, want %q", row.name, got, row.want)
			}
		})
	}
}

func TestCarryPinsBodylessInterfaceDeclarations(t *testing.T) {
	t.Parallel()
	const source = `package m

type Reader interface { Query(value string) error }

func invoke(reader Reader, value string) error { return reader.Query(value) }

func concrete(value string) error { return nil }
`
	parse := func(source string) (*run, *types.Func, *types.Func) {
		t.Helper()
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "carry.go", source, 0)
		if err != nil {
			t.Fatal(err)
		}
		info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
		pkg, err := (&types.Config{}).Check("github.com/sjawhar/envoy/m", fset, []*ast.File{file}, info)
		if err != nil {
			t.Fatal(err)
		}
		var method, concrete *types.Func
		for _, object := range info.Defs {
			fn, ok := object.(*types.Func)
			if !ok {
				continue
			}
			switch fn.Name() {
			case "Query":
				method = fn
			case "concrete":
				concrete = fn
			}
		}
		if method == nil || concrete == nil {
			t.Fatal("the source holds no interface method or concrete function")
		}
		return &run{c: &checker{reader: &reader{pass: &analysis.Pass{Fset: fset, Pkg: pkg, TypesInfo: info}}}}, method, concrete
	}
	code := newBuiltCode(&program.Program{})
	r, method, concrete := parse(source)
	placeholder := &node{name: "m.Reader.Query"}
	pin := r.entryCode(code, placeholder)
	if len(pin) != 16 {
		t.Fatalf("the bodyless interface declaration supplies carry pin %q, want a nonempty code hash", pin)
	}
	if got := r.entryCode(code, &node{name: placeholder.name, object: method}); got != pin {
		t.Fatalf("the same interface declaration supplies object pin %q and placeholder pin %q", got, pin)
	}
	if _, stale := r.pinFault(code, checkCarry, "Translations", placeholder.name, []*node{placeholder}, pin); stale {
		t.Fatal("the interface declaration's own pin is refused")
	}
	if _, stale := r.pinFault(code, checkCarry, "Translations", placeholder.name, []*node{placeholder}, ""); !stale {
		t.Fatal("an empty pin covers a required interface declaration")
	}
	importer := types.NewPackage("github.com/sjawhar/envoy/carrycaller", "carrycaller")
	importer.SetImports([]*types.Package{r.c.pass.Pkg})
	imported := &run{c: &checker{reader: &reader{pass: &analysis.Pass{Pkg: importer}}}}
	if got := imported.entryCode(code, placeholder); got != pin {
		t.Fatalf("the imported interface declaration supplies carry pin %q, want %q", got, pin)
	}
	changed, _, _ := parse(strings.ReplaceAll(source, "string", "int"))
	if got := changed.entryCode(code, placeholder); got == "" || got == pin {
		t.Fatalf("an interface signature edit supplies carry pin %q, want a nonempty hash different from %q", got, pin)
	}
	for _, n := range []*node{{name: "m.missing"}, {name: "m.concrete", object: concrete}} {
		if got := r.entryCode(code, n); got != "" {
			t.Errorf("%s supplies declaration-only carry pin %q without a bodyless interface method", n.name, got)
		}
	}
	for _, pkg := range []*program.Package{
		{Hashes: []program.TextHash{{Name: "github.com/sjawhar/envoy/m.Reader.Query"}}},
		{Texts: []program.TextFunc{{Name: "github.com/sjawhar/envoy/m.Reader.Query", Code: "raw", Names: []string{"github.com/sjawhar/envoy/m.missing"}}}},
	} {
		invalid := newBuiltCode(&program.Program{Packages: []*program.Package{pkg}})
		if got := r.entryCode(invalid, placeholder); got != "" {
			t.Errorf("the interface declaration overrides an invalid known summary with carry pin %q", got)
		}
	}
}

func TestAnUnpinnableRequiredHoldCannotBeRemoved(t *testing.T) {
	t.Parallel()
	const file = "internal/dispatch/api/rows_held.go"
	dir := editedTree(t, "corpus/judgecarry", file, `import (
	"errors"`, `import (
	"errors"
	"context"`)
	path := filepath.Join(dir, "src", "github.com", "sjawhar", "envoy", filepath.FromSlash(file))
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(source), "func pinnedRefusal(move *pinnedMove) error {",
		"var heldQuery = \"select 1\"\nvar heldQueryAlias = &heldQuery\n\nfunc pinnedRefusal(move *pinnedMove) error {\n"+
			"\tvar q interface { Exec(context.Context, string) (int, error) }\n\t_, _ = q.Exec(context.Background(), heldQuery)", 1)
	if err := os.WriteFile(path, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	pins, err := os.ReadFile(filepath.Join(dir, "stops_held.txt"))
	if err != nil {
		t.Fatal(err)
	}
	table := judgeCarryTable.census(string(pins))
	got := linttest.Reported(t, dir, newAnalyzer(table), linttest.Unmatched, apiTree)
	const wanted = "cannot pin the required code of api.pinnedRefusal in Holds, whose dependencies the census cannot pin"
	if !slices.ContainsFunc(got, func(line string) bool { return strings.Contains(line, wanted) }) {
		t.Fatalf("the required unpinnable hold is not diagnosed: %q", got)
	}
	if slices.ContainsFunc(got, func(line string) bool {
		return strings.Contains(line, "pins the code of api.pinnedRefusal in Holds, which neither")
	}) {
		t.Fatalf("the census recommends removing a required unpinnable hold: %q", got)
	}
	for _, keep := range []bool{false, true} {
		changed := table
		changed.Translations = maps.Clone(table.Translations)
		for key, entry := range changed.Translations {
			if _, found := entry.Holds["api.pinnedRefusal"]; !found {
				continue
			}
			entry.Holds = maps.Clone(entry.Holds)
			delete(entry.Holds, "api.pinnedRefusal")
			if keep {
				entry.Holds["api.pinnedRefusal"] = ""
			}
			changed.Translations[key] = entry
		}
		got := linttest.Reported(t, dir, newAnalyzer(changed), linttest.Unmatched, apiTree)
		if !slices.ContainsFunc(got, func(line string) bool { return strings.Contains(line, wanted) }) {
			t.Fatalf("removing or emptying the required unpinnable hold hides its invalidity (empty %v): %q", keep, got)
		}
	}
}

func TestDepsReadPinsTheSQLHelperItActuallySends(t *testing.T) {
	t.Parallel()
	const file = "internal/dispatch/indexer/indexer.go"
	const declaration = `const titleQuery = "select title from rows where key = $1"`
	for _, row := range []struct {
		name, source, want string
		literal, indirect  bool
	}{
		{name: "safe", source: declaration + "\nfunc titleSQL() string { return \"select title from rows where key = $1 and title <> ''\" }\n",
			want: "Census.DepsReads pins the code beneath main's implementation of it that reads rows as "},
		{name: "mutable", source: "var titleQuery = \"select title from rows where key = $1\"\nvar titleAlias = &titleQuery\nfunc titleSQL() string { return titleQuery }\n",
			want: "Census.DepsReads cannot pin indexer.ReadTitle, whose dependencies the census cannot pin"},
		{name: "indirect-safe", indirect: true, source: declaration + "\nfunc titleSQL() string { return \"select title from rows where key = $1 and title <> ''\" }\n",
			want: "Census.DepsReads pins the code beneath main's implementation of it that reads rows as "},
		{name: "indirect-mutable", indirect: true, source: "var titleQuery = \"select title from rows where key = $1\"\nvar titleAlias = &titleQuery\nfunc titleSQL() string { return titleQuery }\n",
			want: "Census.DepsReads cannot pin indexer.readTitle, whose dependencies the census cannot pin"},
		{name: "literal-safe", literal: true, source: declaration + "\nfunc titleSQL() string { return \"select title from rows where key = $1 and title <> ''\" }\n",
			want: "Census.DepsReads pins the code beneath main's implementation of it that reads rows as "},
		{name: "literal-mutable", literal: true, source: "var titleQuery = \"select title from rows where key = $1\"\nvar titleAlias = &titleQuery\nfunc titleSQL() string { return titleQuery }\n",
			want: "Census.DepsReads cannot pin indexer.ReadTitle, whose dependencies the census cannot pin"},
		{name: "mutator", source: declaration + "\nfunc titleSQL() string {\n\tarms := []string{\"title\"}\n\tfillTitle(arms)\n\treturn \"select \" + strings.Join(arms, \",\") + \" from rows where key = $1\"\n}\n" +
			"func fillTitle(arms []string) { arms[0] = \"login\" }\n",
			want: "Census.DepsReads cannot pin indexer.ReadTitle, whose dependencies the census cannot pin"},
		{name: "tuple", source: declaration + "\nfunc titleSQL() string {\n\t_, arms := titleParts()\n\treturn \"select \" + strings.Join(arms, \",\") + \" from rows where key = $1\"\n}\n" +
			"func titleParts() (string, []string) { arms := []string{\"title\"}; fillTitleParts(arms); return \"label\", arms }\nfunc fillTitleParts(arms []string) { arms[0] = \"login\" }\n",
			want: "Census.DepsReads cannot pin indexer.ReadTitle, whose dependencies the census cannot pin"},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := editedTree(t, "forwards", file, declaration, declaration+"\nfunc titleSQL() string { return titleQuery }\n")
			path := filepath.Join(dir, "src", "github.com", "sjawhar", "envoy", filepath.FromSlash(file))
			source, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			initial := strings.Replace(string(source), "pool.QueryRow(ctx, titleQuery, key)", "pool.QueryRow(ctx, titleSQL(), key)", 1)
			if row.literal {
				initial = strings.Replace(initial, "return pool.QueryRow(ctx, titleSQL(), key).Scan(&title)",
					"return func() error { return pool.QueryRow(ctx, titleSQL(), key).Scan(&title) }()", 1)
			}
			if row.indirect {
				initial = strings.Replace(initial, "var title string\n\treturn pool.QueryRow(ctx, titleSQL(), key).Scan(&title)",
					"return readTitle(ctx, pool, key, titleSQL())", 1)
				initial += "\nfunc readTitle(ctx context.Context, pool *pgxpool.Pool, key, sql string) error {\n\tvar title string\n\treturn pool.QueryRow(ctx, sql, key).Scan(&title)\n}\n"
			}
			if err := os.WriteFile(path, []byte(initial), 0o644); err != nil {
				t.Fatal(err)
			}
			table := forwarded
			table.DepsReads = map[string]map[string]string{endpointToken: {}}
			for name, pin := range forwarded.DepsReads[endpointToken] {
				table.DepsReads[endpointToken][name] = pin
			}
			names := []string{"indexer.ReadTitle"}
			if row.indirect {
				names = append(names, "indexer.readTitle")
			}
			for _, name := range names {
				table.DepsReads[endpointToken][name] = "0000000000000000"
			}
			got := linttest.Reported(t, dir, newAnalyzer(table), linttest.Unmatched, serverTree)
			for _, name := range names {
				var pin string
				for _, line := range got {
					if !strings.Contains(line, "Census.DepsReads pins the code beneath main's implementation of it") {
						continue
					}
					_, current, found := strings.Cut(line, "and it now hashes to ")
					if !found {
						continue
					}
					_, current, found = strings.Cut(current, name+" ")
					if found {
						pin, _, _ = strings.Cut(current, ", ")
						pin, _, _ = strings.Cut(pin, ": ")
					}
				}
				if len(pin) != 16 {
					t.Fatalf("the initial helper read supplied no complete pin for %s: %q", name, got)
				}
				table.DepsReads[endpointToken][name] = pin
			}
			changed := strings.Replace(initial, declaration+"\nfunc titleSQL() string { return titleQuery }\n", row.source, 1)
			if row.name == "mutator" || row.name == "tuple" {
				changed = strings.Replace(changed, `"log/slog"`, "\"log/slog\"\n\t\"strings\"", 1)
			}
			if err := os.WriteFile(path, []byte(changed), 0o644); err != nil {
				t.Fatal(err)
			}
			got = linttest.Reported(t, dir, newAnalyzer(table), linttest.Unmatched, serverTree)
			if !slices.ContainsFunc(got, func(line string) bool {
				return strings.Contains(line, row.want) && strings.Contains(line, names[len(names)-1])
			}) {
				t.Fatalf("the helper edit preserves an invalid dependency pin: %q", got)
			}
		})
	}
}

func TestMainStoresPinTheSQLHelperTheyActuallySend(t *testing.T) {
	t.Parallel()
	const file = "cmd/dispatch/main.go"
	const declared = "const mainQuery = \"select 1\"\nfunc mainSQL() string { return mainQuery }\n"
	for _, row := range []struct {
		name, changed string
		literal       bool
		unpinnable    bool
	}{
		{name: "direct-safe", changed: "const mainQuery = \"select 2\"\nfunc mainSQL() string { return mainQuery }\n"},
		{name: "direct-mutable", changed: "var mainQuery = \"select 1\"\nvar mainQueryAlias = &mainQuery\nfunc mainSQL() string { return mainQuery }\n", unpinnable: true},
		{name: "literal-safe", changed: "const mainQuery = \"select 2\"\nfunc mainSQL() string { return mainQuery }\n", literal: true},
		{name: "literal-mutable", changed: "var mainQuery = \"select 1\"\nvar mainQueryAlias = &mainQuery\nfunc mainSQL() string { return mainQuery }\n", literal: true, unpinnable: true},
		{name: "hard-actual", changed: "func mainSQL() string { arms := []string{\"1\"}; fillMain(arms); return quoteMain(arms) }\n" +
			"func fillMain(arms []string) { arms[0] = \"2\" }\nfunc quoteMain(arms []string) string { return \"select 1\" }\n", unpinnable: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			send := "_, _ = q.Exec(context.Background(), mainSQL())"
			if row.literal {
				send = "func() { " + send + " }()"
			}
			dir := editedTree(t, "forwards", file, "func dial() indexer.Endpoint {",
				declared+"\nfunc dial() indexer.Endpoint {\n\tvar q interface { Exec(context.Context, string) (int, error) }\n\t"+send)
			table := forwarded
			table.MainHashes = map[string]string{endpointToken: "0000000000000000"}
			reports := func() []string {
				var found []string
				for _, line := range linttest.Reported(t, dir, newAnalyzer(table), linttest.Unmatched, serverTree) {
					if strings.Contains(line, endpointToken+": Census.MainHashes") {
						found = append(found, line)
					}
				}
				return found
			}
			got := reports()
			if len(got) != 1 {
				t.Fatalf("the main store's helper SQL reports %q, want one stale MainHashes pin", got)
			}
			_, now, ok := strings.Cut(got[0], "and they hash to ")
			if !ok {
				t.Fatalf("the main store supplies no helper SQL hash: %q", got)
			}
			quoted, _, _ := strings.Cut(now, " (")
			pin, err := strconv.Unquote(quoted)
			if err != nil || len(pin) != 16 {
				t.Fatalf("the main store supplies invalid helper SQL hash %q: %v", quoted, err)
			}
			table.MainHashes[endpointToken] = pin
			linttest.Expect(t, reports())
			path := filepath.Join(dir, "src", "github.com", "sjawhar", "envoy", filepath.FromSlash(file))
			source, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(strings.Replace(string(source), declared, row.changed, 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			got = reports()
			want := "Census.MainHashes pins main's functions that store it at "
			if row.unpinnable {
				want = "Census.MainHashes cannot pin main's functions that store it"
			}
			if len(got) != 1 || !strings.Contains(got[0], want) {
				t.Fatalf("the main store's helper SQL edit reports %q, want one diagnostic containing %q", got, want)
			}
			if row.unpinnable {
				table.MainHashes[endpointToken] = ""
				if got := reports(); len(got) != 1 || !strings.Contains(got[0], want) {
					t.Fatalf("an empty MainHashes pin accepts mutable helper SQL: %q", got)
				}
			}
		})
	}
}

func TestDepsReadPinsPackageLevelLiteralSQLDependencies(t *testing.T) {
	t.Parallel()
	const file = "cmd/dispatch/main.go"
	const declared = `const mainQuery = "select 1"
func mainSQL() string { return mainQuery }
`
	const literal = "the function literal #1 in main.go of package main"
	for _, row := range []struct {
		name, changed string
		unpinnable    bool
	}{
		{name: "unchanged", changed: declared},
		{name: "helper-edit", changed: "const mainQuery = \"select 2\"\nfunc mainSQL() string { return mainQuery }\n"},
		{name: "mutable", changed: "var mainQuery = \"select 1\"\nfunc changeMainQuery() { mainQuery = \"select 2\" }\nfunc mainSQL() string { return mainQuery }\n", unpinnable: true},
		{name: "tuple", changed: "func mainParts() (string, []string) { arms := []string{\"1\"}; fillMainParts(arms); return \"label\", arms }\nfunc fillMainParts(arms []string) { arms[0] = \"2\" }\nfunc mainSQL() string { _, arms := mainParts(); return strings.Join(arms, \",\") }\n", unpinnable: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := editedTree(t, "forwards", file, `"context"`, "\"context\"\n\t\"strings\"\n\t\"github.com/jackc/pgx/v5/pgxpool\"")
			path := filepath.Join(dir, "src", "github.com", "sjawhar", "envoy", filepath.FromSlash(file))
			source, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			initial := string(source) + "\n" + declared + `
var packagePool *pgxpool.Pool
var packageEndpoint = indexer.Endpoint{Token: func() { packagePool.QueryRow(context.Background(), mainSQL()) }}
var _ = strings.Join
`
			if err := os.WriteFile(path, []byte(initial), 0o644); err != nil {
				t.Fatal(err)
			}
			table := forwarded
			table.DepsReads = map[string]map[string]string{endpointToken: maps.Clone(dialReads)}
			reports := func() []string {
				var found []string
				for _, line := range linttest.Reported(t, dir, newAnalyzer(table), linttest.Unmatched, serverTree) {
					if strings.Contains(line, endpointToken+": Census.DepsReads") {
						found = append(found, line)
					}
				}
				return found
			}
			got := reports()
			if len(got) != 1 {
				t.Fatalf("the package-level reader supplies reports %q, want one missing literal pin", got)
			}
			_, current, ok := strings.Cut(got[0], "and it now hashes to ")
			if !ok {
				t.Fatalf("the package-level reader supplies no pinnable identity: %q", got)
			}
			_, current, ok = strings.Cut(current, literal+" ")
			pin, _, _ := strings.Cut(current, ", ")
			pin, _, _ = strings.Cut(pin, ": ")
			if !ok || len(pin) != 16 {
				t.Fatalf("the package-level reader supplies no stable literal pin: %q", got)
			}
			table.DepsReads[endpointToken][literal] = pin
			linttest.Expect(t, reports())
			if err := os.WriteFile(path, []byte(strings.Replace(initial, declared, row.changed, 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			got = reports()
			if row.name == "unchanged" {
				linttest.Expect(t, got)
				return
			}
			want := "Census.DepsReads pins the code beneath main's implementation of it"
			if row.unpinnable {
				want = "Census.DepsReads cannot pin " + literal
			}
			if len(got) != 1 || !strings.Contains(got[0], want) {
				t.Fatalf("the package-level helper edit supplies reports %q, want %q", got, want)
			}
			if row.unpinnable {
				for _, remove := range []bool{false, true} {
					table.DepsReads[endpointToken][literal] = ""
					if remove {
						delete(table.DepsReads[endpointToken], literal)
					}
					if got := reports(); len(got) != 1 || !strings.Contains(got[0], want) {
						t.Fatalf("empty or missing package-level pin hides a hard failure (removed %t): %q", remove, got)
					}
				}
			}
		})
	}
}

func TestCarryPinsRejectPromotedDeclarationSubstitution(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/m"
	const source = `package m

type Other struct{}
func (Other) Check() {}
type Guard struct{ Other }
func invoke() {
	type Guard interface { Check(*int) }
	var guard Guard
	var value int
	guard.Check(&value)
}
`
	for _, row := range []struct{ name, method string }{
		{name: "promoted"},
		{name: "direct-different-signature", method: "\nfunc (Guard) Check() {}\n"},
		{name: "direct-matching-signature", method: "\nfunc (Guard) Check(*int) {}\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "carry.go", source+row.method, 0)
			if err != nil {
				t.Fatal(err)
			}
			info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
			pkg, err := (&types.Config{}).Check(path, fset, []*ast.File{file}, info)
			if err != nil {
				t.Fatal(err)
			}
			code := newBuiltCode(&program.Program{Packages: []*program.Package{{Hashes: []program.TextHash{
				{Name: path + ".Other.Check", Code: "other"},
				{Name: path + ".Guard.Check", Code: "package-guard"},
			}}}})
			packageGuard := &node{name: "m.Guard.Check"}
			reader := &reader{pass: &analysis.Pass{Fset: fset, Pkg: pkg, TypesInfo: info}, prog: &program.Program{},
				byObject: map[*types.Func]*node{}, named: map[string][]*node{"m.Guard.Check": {packageGuard}}}
			r := &run{c: &checker{reader: reader}}
			if row.name == "promoted" {
				if got := r.entryCode(code, &node{name: "m.Guard.Check"}); got != "" {
					t.Errorf("a promoted method substitutes carry pin %q for an undeclared receiver method", got)
				}
			}
			var selected *types.Func
			for _, selection := range info.Selections {
				selected, _ = selection.Obj().(*types.Func)
			}
			if selected == nil {
				t.Fatal("the fixture selects no local-interface method")
			}
			required := reader.nodeOf(selected)
			if required == packageGuard || required.object != selected || reader.nodeOf(selected) != required {
				t.Fatal("the required local-interface method aliases a package method or loses its declaration")
			}
			pin := r.entryCode(code, required)
			if len(pin) != 16 || pin == "package-guard" || pin == "other" {
				t.Fatalf("the local-interface method supplies pin %q, want its own declaration", pin)
			}
			for _, wrong := range []string{"other", "package-guard", ""} {
				if _, stale := r.pinFault(code, checkCarry, "Translations", required.name, []*node{required}, wrong); !stale {
					t.Errorf("pin %q covers a different required local-interface declaration", wrong)
				}
			}
			if _, stale := r.pinFault(code, checkCarry, "Translations", required.name, []*node{required}, pin); stale {
				t.Fatal("the selected local-interface declaration refuses its own pin")
			}
			if got := r.entryCode(code, &node{name: "m.Other.Check"}); got != "other" {
				t.Fatalf("the declaring receiver loses its own pin: %q", got)
			}
		})
	}
}

func TestCarryPinsKeepPackageInterfaceAfterLocalMethod(t *testing.T) {
	t.Parallel()
	const source = `package m

type Guard interface { Check(string) }

func invoke() {
	type Guard interface { Check(int) }
	var guard Guard
	guard.Check(0)
}
`
	collect := func(source string) (*run, *node, *node) {
		t.Helper()
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "carry.go", source, 0)
		if err != nil {
			t.Fatal(err)
		}
		info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
		pkg, err := (&types.Config{}).Check("github.com/sjawhar/envoy/m", fset, []*ast.File{file}, info)
		if err != nil {
			t.Fatal(err)
		}
		reader := &reader{pass: &analysis.Pass{Fset: fset, Pkg: pkg, TypesInfo: info}, prog: &program.Program{},
			byObject: map[*types.Func]*node{}, named: map[string][]*node{}}
		r := &run{c: &checker{reader: reader}}
		var selected *types.Func
		for _, selection := range info.Selections {
			selected, _ = selection.Obj().(*types.Func)
		}
		declared := r.c.declaredFunc("m.Guard.Check")
		if selected == nil || declared == nil || selected == declared {
			t.Fatal("the fixture holds no distinct local and package interface methods")
		}
		local := reader.nodeOf(selected)
		required := reader.nodeOf(declared)
		if local == required || local.object != selected || required.object != declared {
			t.Fatal("the package interface method reuses the local method or loses its own declaration")
		}
		if reader.nodeOf(selected) != local || reader.nodeOf(declared) != required {
			t.Fatal("repeated interface method lookup changes object identity")
		}
		return r, local, required
	}
	code := newBuiltCode(&program.Program{})
	r, local, required := collect(source)
	localPin, pin := r.entryCode(code, local), r.entryCode(code, required)
	if len(localPin) != 16 || len(pin) != 16 || localPin == pin {
		t.Fatalf("local and package interface methods supply pins %q and %q, want distinct declaration pins", localPin, pin)
	}
	if got := r.entryCode(code, &node{name: required.name}); got != pin {
		t.Fatalf("the package declaration supplies placeholder pin %q, want its selected-object pin %q", got, pin)
	}
	for _, wrong := range []string{"", localPin} {
		if _, stale := r.pinFault(code, checkCarry, "Translations", required.name, []*node{required}, wrong); !stale {
			t.Errorf("pin %q covers the required package declaration", wrong)
		}
	}
	if _, stale := r.pinFault(code, checkCarry, "Translations", required.name, []*node{required}, pin); stale {
		t.Fatal("the required package declaration refuses its own pin")
	}
	changed, changedLocal, changedRequired := collect(strings.Replace(source, "Check(string)", "Check(bool)", 1))
	if got := changed.entryCode(code, changedLocal); got != localPin {
		t.Errorf("a package-only signature edit changes the local declaration's pin from %q to %q", localPin, got)
	}
	if got := changed.entryCode(code, changedRequired); len(got) != 16 || got == pin {
		t.Errorf("the required package signature edit supplies pin %q, want a complete pin different from %q", got, pin)
	}
	if _, stale := changed.pinFault(code, checkCarry, "Translations", changedRequired.name, []*node{changedRequired}, pin); !stale {
		t.Fatal("the prior pin covers a changed required package declaration")
	}
}
