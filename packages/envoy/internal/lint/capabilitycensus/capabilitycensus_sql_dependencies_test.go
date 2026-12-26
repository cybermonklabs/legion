package capabilitycensus

import (
	"go/ast"
	"go/types"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func TestCollectionProofFailuresCannotSupplyHashOnlyPins(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/sqlproof"
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/proof.go": `package sqlproof

import (
	"context"
	"slices"
	"strings"
)

type queryer interface { Exec(context.Context, string) (int, error) }
type kinds []string

var values = [...]string{"first"}
var mutableQuery = "select 1"
func changeQuery() { mutableQuery = "select 2" }
func helperSQL() string { return mutableQuery }

func fill(arms []string) { arms[0] = "pg_try_advisory_lock(1)" }
func parts() (string, []string) { return "label", []string{"first"} }
func nestedFill(arms []string) string { fill(arms); return "first" }
func hiddenSort(arms []string) string { slices.Sort(arms); return "first" }

func direct() []string {
	arms := []string{"first"}
	fill(arms)
	return arms
}

func parameter(arms []string) []string {
	fill(arms)
	return arms
}

func alias() []string {
	arms := []string{"first"}
	view := arms
	fill(view)
	return arms
}

func closure() []string {
	arms := []string{"first"}
	func() { fill(arms) }()
	return arms
}

func converted() []string {
	arms := []string{"first"}
	view := kinds(arms)
	fill(view)
	return arms
}

func clipped() []string {
	arms := []string{"first"}
	view := slices.Clip(arms)
	fill(view)
	return arms
}

func tuple() []string {
	_, arms := parts()
	return arms
}

func unchanged(arms []string) []string { return arms }

func forwarded() []string {
	arms := []string{"first"}
	_ = nestedFill(arms)
	return arms
}

func sortedBehindHelper() []string {
	arms := []string{"first"}
	_ = hiddenSort(arms)
	return arms
}

func sortedHere() []string {
	arms := []string{"second", "first"}
	slices.Sort(arms)
	return arms
}

func targetArms(excludeKinds []string) []string {
	arms := []string{"first"}
	if slices.Contains(excludeKinds, "second") { arms = append(arms, "third") }
	return arms
}

func excluded(excludeKinds []string) []string {
	arms := targetArms(excludeKinds)
	arms = append(arms, targetArms(excludeKinds)...)
	return arms
}

func ReadDirect(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + strings.Join(direct(), ",")) }
func ReadParameter(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + strings.Join(parameter(values[:]), ",")) }
func ReadAlias(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + strings.Join(alias(), ",")) }
func ReadClosure(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + strings.Join(closure(), ",")) }
func ReadConverted(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + strings.Join(converted(), ",")) }
func ReadClipped(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + strings.Join(clipped(), ",")) }
func ReadTuple(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + strings.Join(tuple(), ",")) }
func ReadUnchanged(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + strings.Join(unchanged(values[:]), ",")) }
func ReadForwarded(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + strings.Join(forwarded(), ",")) }
func ReadHiddenSort(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + strings.Join(sortedBehindHelper(), ",")) }
func ReadSorted(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + strings.Join(sortedHere(), ",")) }
func ReadExcluded(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + strings.Join(excluded(values[:]), ",")) }
func ReadLiteral(ctx context.Context, q queryer) {
	run := func() { _, _ = q.Exec(ctx, helperSQL()) }
	run()
}

func ReadCaptured(ctx context.Context, q queryer) {
	statement := helperSQL()
	func() { _, _ = q.Exec(ctx, statement) }()
}

func ReadNested(ctx context.Context, q queryer) {
	statement := helperSQL()
	func() { func() { _, _ = q.Exec(ctx, statement) }() }()
}
`})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	var prog *program.Program
	analyzer := &analysis.Analyzer{Name: "sqlproof", Doc: "reads collection proof failures", Requires: []*analysis.Analyzer{program.Analyzer},
		Run: func(pass *analysis.Pass) (any, error) {
			prog = pass.ResultOf[program.Analyzer].(*program.Result).Program()
			return nil, nil
		}}
	analysistest.Run(t, dir, analyzer, path)
	if prog == nil {
		t.Fatal("the analyzer produced no program")
	}
	code := newBuiltCode(prog)
	for _, name := range []string{"ReadDirect", "ReadParameter", "ReadAlias", "ReadClosure", "ReadConverted", "ReadClipped", "ReadTuple", "ReadForwarded", "ReadHiddenSort", "ReadLiteral", "ReadCaptured", "ReadNested"} {
		full := path + "." + name
		if got := code.functionCode(full); got != "" {
			t.Errorf("%s supplies function pin %q despite an unproved collection mutation or result", name, got)
		}
		if got := code.ownCode(full); got != "" {
			t.Errorf("%s supplies own pin %q despite an unproved collection mutation or result", name, got)
		}
		if got, found := code.pinned("sqlproof." + name); found {
			t.Errorf("%s supplies facts pin %q despite an unproved collection mutation or result", name, got)
		}
		if got, missing := code.codeOf([]string{full}); got != "" || !slices.Equal(missing, []string{full}) {
			t.Errorf("%s supplies explicit pin %q and missing %q, want no pin and its required name", name, got, missing)
		}
	}
	for _, name := range []string{"ReadUnchanged", "ReadSorted", "ReadExcluded"} {
		if got := code.functionCode(path + "." + name); got == "" {
			t.Errorf("%s cannot supply its read-only collection caller's code pin", name)
		}
	}
	for _, name := range []string{"ReadLiteral", "ReadCaptured", "ReadNested"} {
		fn := code.funcs[path+"."+name]
		if fn == nil || len(fn.PinSent) == 0 || len(fn.Sent) != 0 {
			t.Errorf("%s has no literal-only pin statements or changes direct statement indices: %#v", name, fn)
		}
	}
	for _, row := range []struct{ name, supplier string }{
		{"direct", "fill"}, {"parameter", "fill"}, {"alias", "fill"}, {"closure", "fill"}, {"converted", "fill"}, {"clipped", "fill"}, {"tuple", "parts"},
		{"forwarded", "nestedFill"}, {"sortedBehindHelper", "hiddenSort"},
	} {
		fn := code.funcs[path+"."+row.name]
		if fn == nil {
			t.Errorf("the program keeps no text of %s", row.name)
			continue
		}
		var origin, hard bool
		var visit func(program.Text)
		visit = func(text program.Text) {
			hard = hard || text.Unpinned
			origin = origin || text.Kind == program.TextCall && text.Name == path+"."+row.supplier
			for _, each := range text.Of {
				visit(each)
			}
		}
		for _, returned := range fn.Returns {
			visit(returned)
		}
		if !hard || !origin {
			t.Errorf("%s keeps hard failure %t and supplier origin %t, want both", row.name, hard, origin)
		}
	}
}

func TestInitializerCollectionConversionsAndClipKeepTheirStorage(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/sqlaliases"
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/aliases.go": `package sqlaliases

import "slices"

type kinds []string
var convertedValues = [...]string{"before"}
var convertedView = kinds(convertedValues[:])
var convertedCopy = copy(convertedView, []string{"after"})
var clippedValues = [...]string{"before"}
var clippedView = slices.Clip(clippedValues[:])
var clippedCopy = copy(clippedView, []string{"after"})
var clonedValues = [...]string{"before"}
var clonedView = slices.Clone(clonedValues[:])
var clonedCopy = copy(clonedView, []string{"after"})
`})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	var assigned []string
	analyzer := &analysis.Analyzer{Name: "sqlaliases", Doc: "reads initializer collection aliases", Requires: []*analysis.Analyzer{program.Analyzer},
		Run: func(pass *analysis.Pass) (any, error) {
			for _, pkg := range pass.ResultOf[program.Analyzer].(*program.Result).Summary.Packages {
				if pkg.Path == path {
					assigned = pkg.AssignedVars
				}
			}
			return nil, nil
		}}
	analysistest.Run(t, dir, analyzer, path)
	for _, name := range []string{"convertedValues", "clippedValues"} {
		if !slices.Contains(assigned, path+"."+name) {
			t.Errorf("copy through an initializer alias omits its storage %s: %q", name, assigned)
		}
	}
	if slices.Contains(assigned, path+".clonedValues") {
		t.Errorf("copy into a clone marks the independent source as assigned: %q", assigned)
	}
	if !slices.ContainsFunc(assigned, func(name string) bool { return strings.HasSuffix(name, ".clonedView") }) {
		t.Errorf("copy into a clone omits its actual destination: %q", assigned)
	}
}

func TestExplicitSQLSupplierPinsNestedHelperCodeAndDeclarations(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/sqlclosure"
	const source = `package sqlclosure

const predicate = "true"
var variablePredicate = "true"
func graphstoreHelper(column string) string { return column + " and " + predicate }
func VisibleKind(column string) string { return graphstoreHelper(column) }
`
	collect := func(t *testing.T, text string) (string, []string) {
		t.Helper()
		dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/closure.go": text})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		var prog *program.Program
		analyzer := &analysis.Analyzer{Name: "sqlclosure", Doc: "reads nested explicit SQL suppliers", Requires: []*analysis.Analyzer{program.Analyzer},
			Run: func(pass *analysis.Pass) (any, error) {
				prog = pass.ResultOf[program.Analyzer].(*program.Result).Program()
				return nil, nil
			}}
		analysistest.Run(t, dir, analyzer, path)
		if prog == nil {
			t.Fatal("the analyzer produced no program")
		}
		code := newBuiltCode(prog)
		fn := code.funcs[path+".VisibleKind"]
		if fn == nil {
			t.Fatal("the program keeps no explicit visibility supplier")
		}
		lines := map[string]bool{}
		_, unpinned := code.followFrom(fn, program.Text{Kind: program.TextAll, Of: fn.Returns}, lines, true)
		if len(unpinned) > 0 {
			return "", unpinned
		}
		return linesHash(lines), nil
	}
	baseline, unread := collect(t, source)
	if baseline == "" || len(unread) > 0 {
		t.Fatalf("the explicit supplier has hash %q and unread %q, want a complete pin", baseline, unread)
	}
	for _, row := range []struct{ name, from, to string }{
		{"nested-helper-body", `return column + " and " + predicate`, `return "(" + column + ") and " + predicate`},
		{"nested-helper-declaration", `const predicate = "true"`, `const predicate = "false"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, unread := collect(t, strings.Replace(source, row.from, row.to, 1))
			if got == "" || got == baseline || len(unread) > 0 {
				t.Errorf("nested supplier edit has hash %q and unread %q, want a complete pin different from %q", got, unread, baseline)
			}
		})
	}
	mutable := strings.Replace(source, `return column + " and " + predicate`, `return column + " and " + variablePredicate`, 1) +
		"\nfunc assignPredicate() { variablePredicate = \"false\" }\n"
	if got, unread := collect(t, mutable); got != "" || !slices.ContainsFunc(unread, func(why string) bool { return strings.Contains(why, "which a function of the module assigns") }) {
		t.Errorf("mutable nested declaration has hash %q and unread %q, want a hard mutation refusal", got, unread)
	}
	if got, unread := collect(t, source); got == "" || len(unread) > 0 {
		t.Errorf("explicit supplier root formal was treated as hard failure: hash %q, unread %q", got, unread)
	}
}

func TestLiteralPinsCoverSQLHelperDependencies(t *testing.T) {
	const source = `package api

import (
	"context"
	"strings"
)

type queryer interface { Exec(context.Context, string) (int, error) }
const queryTail = "1"
var mutableQuery = "select 1"
var opaqueSQL func() string
func changeQuery() { mutableQuery = "select 2" }
func parts() (string, []string) { return "", []string{"1"} }
func helperSQL() string { return "select " + queryTail }

func ReadLiteral(ctx context.Context, q queryer) {
	run := func() { _, _ = q.Exec(ctx, helperSQL()) }
	run()
}
func ReadCaptured(ctx context.Context, q queryer) {
	statement := helperSQL()
	func() { _, _ = q.Exec(ctx, statement) }()
}
func ReadNested(ctx context.Context, q queryer) {
	statement := helperSQL()
	func() { func() { _, _ = q.Exec(ctx, statement) }() }()
}
func ReadLocal(ctx context.Context, q queryer) {
	func() {
		statement := helperSQL()
		_, _ = q.Exec(ctx, statement)
	}()
}
func ReadOuterParameter(statement string, ctx context.Context, q queryer) {
	func() { _, _ = q.Exec(ctx, statement) }()
}
func SupplyOuter(ctx context.Context, q queryer) { ReadOuterParameter(helperSQL(), ctx, q) }
func ReadFormal(unrelated string, ctx context.Context, q queryer) {
	func(statement string) { _, _ = q.Exec(ctx, statement) }(unrelated)
}
func SupplyFormal(ctx context.Context, q queryer) { ReadFormal(mutableQuery, ctx, q) }
func ReadOpaque(ctx context.Context, q queryer) {
	func() { _, _ = q.Exec(ctx, opaqueSQL()) }()
}
func ReadDirectDeclaration(ctx context.Context, q queryer) {
	func() { _, _ = q.Exec(ctx, queryTail) }()
}
func ReadMixed(ctx context.Context, q queryer) {
	_, _ = q.Exec(ctx, helperSQL())
	func() { _, _ = q.Exec(ctx, helperSQL()) }()
	_, _ = q.Exec(ctx, helperSQL())
}
func ReadSiblings(ctx context.Context, q queryer) {
	func() { _, _ = q.Exec(ctx, "select 1") }()
	func() { _, _ = q.Exec(ctx, helperSQL()) }()
}
var _ = strings.Join
`
	collect := func(t *testing.T, source string, pins map[string]string, unpinnable bool) map[string]string {
		t.Helper()
		dir, cleanup, err := analysistest.WriteFiles(map[string]string{apiTree + "/literal.go": source})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		got := map[string]string{}
		analyzer := &analysis.Analyzer{Name: "literalpins", Doc: "checks literal-keyed SQL dependency pins", Requires: []*analysis.Analyzer{program.Analyzer},
			Run: func(pass *analysis.Pass) (any, error) {
				prog := pass.ResultOf[program.Analyzer].(*program.Result).Program()
				r := &reader{pass: pass, prog: prog, named: map[string][]*node{}, byLit: map[*ast.FuncLit]*node{}, byObject: map[*types.Func]*node{},
					nodes: map[*program.Func]*node{}, packages: map[string]string{}, sinks: map[*node]*program.Sink{}}
				r.declare(pass.Files)
				c := &checker{reader: r}
				code := newBuiltCode(prog)
				r.code = code
				run := &run{c: c}
				for _, n := range r.all {
					if n.lit == nil {
						continue
					}
					if n.fn == nil {
						t.Errorf("%s has no imported literal summary", n.name)
						continue
					}
					now := c.codesOf(n.name)
					hash := ""
					if len(now) == 1 {
						hash = now[0]
					} else if len(now) > 1 {
						t.Errorf("%s has multiple literal pins: %q", n.name, now)
					}
					got[n.name] = hash
					imported := &node{name: n.name, fn: n.fn}
					if held := run.entryCode(code, imported); held != hash {
						t.Errorf("%s has AST site pin %q and imported carry/Holds pin %q", n.name, hash, held)
					}
					control := n.declaring.name == "api.ReadFormal" || n.declaring.name == "api.ReadOpaque" ||
						n.declaring.name == "api.ReadDirectDeclaration" || n.name == literalName(1, "api.ReadSiblings")
					if unpinnable && !control {
						if hash != "" {
							t.Errorf("%s supplies literal-keyed pin %q despite an unpinnable SQL dependency", n.name, hash)
						}
					} else if hash == "" {
						t.Errorf("%s refuses a valid literal or opaque input", n.name)
					}
					if n.declaring.name == "api.ReadFormal" || n.declaring.name == "api.ReadOpaque" || n.name == literalName(1, "api.ReadSiblings") {
						if own := program.LiteralCode(pass.Fset, n.lit); hash != own {
							t.Errorf("%s changes a syntax-only literal pin from %q to %q without adding dependencies", n.name, own, hash)
						}
					}
					if n.declaring.name == "api.ReadDirectDeclaration" {
						own := program.LiteralCode(pass.Fset, n.lit)
						want := linesHash(map[string]bool{"literal " + own: true, "decl " + apiTree + ".queryTail " + code.decls[apiTree+".queryTail"].Code: true})
						if hash != want {
							t.Errorf("a direct declaration changes its existing literal pin from %q to %q", want, hash)
						}
					}
					pin := hash
					if pins != nil {
						pin = pins[n.name]
					}
					for _, configured := range []string{pin, ""} {
						stale := configured == "" || unpinnable && !control || pins != nil && hash != pin
						site := c.staleSiteCode(map[string]map[string]SiteStop{n.name: {"NO_ROW": {Code: configured}}})
						stops := c.literalStops(Census{
							SameRead:  map[string]map[string]SameReadStop{n.name: {"statement": {Code: configured}}},
							Callbacks: map[string]Callback{"outside.Run": {Runs: []string{n.name}, Code: map[string]string{n.name: configured}}},
						})
						_, carryStale := run.pinFault(code, checkCarry, "Translations", n.name, []*node{imported}, configured)
						wantSite, wantStops := 0, 0
						if stale {
							wantSite, wantStops = 1, 2
						}
						if len(site) != wantSite || len(stops) != wantStops || carryStale != stale {
							t.Errorf("%s pin %q has SiteStop/SameRead/Callback/carry faults %d/%d/%t, want %d/%d/%t",
								n.name, configured, len(site), len(stops), carryStale, wantSite, wantStops, stale)
						}
					}
				}
				outer := code.functionCode(apiTree + ".ReadOuterParameter")
				if (outer == "") != unpinnable {
					t.Errorf("the declaring function's captured formal supplies pin %q, want unpinnable %t", outer, unpinnable)
				}
				mixed := code.funcs[apiTree+".ReadMixed"]
				if mixed == nil || len(mixed.Sent) != 2 || len(mixed.PinSent) == 0 {
					t.Errorf("literal dependency collection changes the two direct statement indices: %#v", mixed)
				} else if mixed.Sent[0].At.Line >= mixed.Sent[1].At.Line {
					t.Errorf("direct statements before and after a literal lose their order: %#v", mixed.Sent)
				}
				return nil, nil
			}}
		analysistest.Run(t, dir, analyzer, apiTree)
		if len(got) != 12 {
			t.Fatalf("the fixture produced %d literal pins, want 12: %q", len(got), got)
		}
		return got
	}
	baseline := collect(t, source, nil, false)
	for _, row := range []struct{ name, from, to string }{
		{"helper-body", `return "select " + queryTail`, `return "select (" + queryTail + ")"`},
		{"helper-declaration", `const queryTail = "1"`, `const queryTail = "2"`},
		{"literal-replacement", `run := func() { _, _ = q.Exec(ctx, helperSQL()) }`, `run := func() { _, _ = q.Exec(ctx, helperSQL()); _ = ctx }`},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := collect(t, strings.Replace(source, row.from, row.to, 1), baseline, false)
			for name, pin := range baseline {
				moves := row.name == "literal-replacement" && name == literalName(1, "api.ReadLiteral") ||
					row.name != "literal-replacement" && name != literalName(1, "api.ReadFormal") && name != literalName(1, "api.ReadOpaque") &&
						name != literalName(1, "api.ReadSiblings") && (row.name == "helper-declaration" || name != literalName(1, "api.ReadDirectDeclaration"))
				if (changed[name] != pin) != moves {
					t.Errorf("%s pin changed from %q to %q, want movement %t", name, pin, changed[name], moves)
				}
			}
		})
	}
	for _, row := range []struct{ name, body string }{
		{"mutable-helper", `return mutableQuery`},
		{"unpinnable-helper", `_, arms := parts(); return "select " + strings.Join(arms, ",")`},
	} {
		t.Run(row.name, func(t *testing.T) {
			collect(t, strings.Replace(source, `return "select " + queryTail`, row.body, 1), baseline, true)
		})
	}
}

func TestNestedSQLSuppliersValidateDirectStatements(t *testing.T) {
	const path = "github.com/sjawhar/envoy/internal/sqlnested"
	const source = `package sqlnested

import (
	"context"
	"strings"
)
type queryer interface { Exec(context.Context, string) (int, error) }
const predicate = "true"
var opaqueSQL func() string
func parts() (string, []string) { return "", []string{"true"} }
func helperSQL() string { return predicate }
func inner(ctx context.Context, q queryer) string {
	_, _ = q.Exec(ctx, helperSQL())
	return "true"
}
func VisibleKind(ctx context.Context, q queryer) string { return inner(ctx, q) }
var _ = strings.Join
`
	for _, row := range []struct {
		name, body string
		unpinnable bool
	}{
		{name: "constant", body: `return predicate`},
		{name: "opaque", body: `return opaqueSQL()`},
		{name: "hard-failure", body: `_, arms := parts(); return strings.Join(arms, ",")`, unpinnable: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/nested.go": strings.Replace(source, `return predicate`, row.body, 1)})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(cleanup)
			analyzer := &analysis.Analyzer{Name: "nestedsql", Doc: "checks direct SQL dependencies of nested suppliers", Requires: []*analysis.Analyzer{program.Analyzer},
				Run: func(pass *analysis.Pass) (any, error) {
					code := newBuiltCode(pass.ResultOf[program.Analyzer].(*program.Result).Program())
					fn, inner := code.funcs[path+".VisibleKind"], code.funcs[path+".inner"]
					if fn == nil || inner == nil || len(inner.Sent) != 1 || len(inner.PinSent) != 0 {
						t.Errorf("the fixture has no nested supplier with a direct statement: outer %#v, inner %#v", fn, inner)
						return nil, nil
					}
					lines := map[string]bool{}
					others, unpinned := code.followFrom(fn, program.Text{Kind: program.TextAll, Of: fn.Returns}, lines, true)
					if (len(unpinned) > 0) != row.unpinnable || (linesHash(lines) == "") != row.unpinnable {
						t.Errorf("nested direct SQL keeps hard failures %q and pin %q, want unpinnable %t", unpinned, linesHash(lines), row.unpinnable)
					}
					if !row.unpinnable && len(others) != 0 {
						t.Errorf("nested direct SQL promotes ordinary opaque input to supplier leaves: %q", others)
					}
					return nil, nil
				}}
			analysistest.Run(t, dir, analyzer, path)
		})
	}
}
