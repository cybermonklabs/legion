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
var readOnlyValues = [...]string{"first"}
var mutableQuery = "select 1"
func changeQuery() { mutableQuery = "select 2" }
func helperSQL() string { return mutableQuery }

func fill(arms []string) { arms[0] = "pg_try_advisory_lock(1)" }
func parts() (string, []string) { arms := []string{"first"}; fill(arms); return "label", arms }
func nestedFill(arms []string) string { fill(arms); return "first" }
func hiddenSort(arms []string) string { slices.Sort(arms); return "first" }

func direct() []string {
	arms := []string{"first"}
	fill(arms)
	return arms
}

func QuoteLiterals(arms []string) string {
	quoted := make([]string, len(arms))
	for index, arm := range arms { quoted[index] = "'" + strings.ReplaceAll(arm, "'", "''") + "'" }
	return strings.Join(quoted, ",")
}

func quoted() string {
	arms := []string{"first"}
	fill(arms)
	return QuoteLiterals(arms)
}

func quotedUnchanged() string { return QuoteLiterals([]string{"first"}) }
func ignored(arms []string) string { return "first" }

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
func ReadQuoted(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + quoted()) }
func ReadQuotedUnchanged(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + quotedUnchanged()) }
func ReadIgnoredOpaque(arms []string, ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + ignored(arms)) }
func ReadUnchanged(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + strings.Join(unchanged(readOnlyValues[:]), ",")) }
func ReadMutatedUnchanged(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + strings.Join(unchanged(values[:]), ",")) }
func ReadForwarded(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + strings.Join(forwarded(), ",")) }
func ReadHiddenSort(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + strings.Join(sortedBehindHelper(), ",")) }
func ReadSorted(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + strings.Join(sortedHere(), ",")) }
func ReadExcluded(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + strings.Join(excluded(readOnlyValues[:]), ",")) }
func ReadMutatedExcluded(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select " + strings.Join(excluded(values[:]), ",")) }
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
	for _, name := range []string{"ReadDirect", "ReadParameter", "ReadAlias", "ReadClosure", "ReadConverted", "ReadClipped", "ReadTuple", "ReadForwarded", "ReadHiddenSort", "ReadQuoted", "ReadLiteral", "ReadCaptured", "ReadNested", "ReadMutatedUnchanged", "ReadMutatedExcluded"} {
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
	for _, name := range []string{"ReadUnchanged", "ReadSorted", "ReadExcluded", "ReadQuotedUnchanged", "ReadIgnoredOpaque"} {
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
		{"quoted", "fill"},
	} {
		fn := code.funcs[path+"."+row.name]
		if fn == nil {
			t.Errorf("the program keeps no text of %s", row.name)
			continue
		}
		var origin, hard bool
		var visit func(program.Text)
		active := map[string]bool{}
		visit = func(text program.Text) {
			hard = hard || text.Unpinned
			origin = origin || text.Kind == program.TextCall && text.Name == path+"."+row.supplier
			for _, each := range text.Of {
				visit(each)
			}
			if text.Kind == program.TextCall && !active[text.Name] {
				if callee := code.funcs[text.Name]; callee != nil {
					active[text.Name] = true
					returns := callee.Returns
					if text.Result > 0 && text.Result <= len(callee.Results) {
						returns = callee.Results[text.Result-1]
					}
					for _, returned := range returns {
						visit(returned)
					}
					delete(active, text.Name)
				}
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
func parts() (string, []string) { arms := []string{"1"}; fillParts(arms); return "", arms }
func fillParts(arms []string) { arms[0] = "2" }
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
func parts() (string, []string) { arms := []string{"true"}; fillParts(arms); return "", arms }
func fillParts(arms []string) { arms[0] = "false" }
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

func TestSQLPinsBindMethodExpressionAndVariadicActuals(t *testing.T) {
	const path = "github.com/sjawhar/envoy/internal/sqlslots"
	const source = `package sqlslots

import (
	"context"
	"strings"
)

type queryer interface { Exec(context.Context, string) (int, error) }
type sender struct{}
var mutableQuery = "select 1"
var opaqueSQL func() string
func changeQuery() { mutableQuery = "select 2" }
func fillParts(arms []string) { arms[0] = "2" }
func quoteParts(arms []string) string {
	quoted := make([]string, len(arms))
	for index, arm := range arms { quoted[index] = strings.ReplaceAll(arm, "'", "''") }
	return strings.Join(quoted, ",")
}
func collectionSQL() string { arms := []string{"1"}; fillParts(arms); return quoteParts(arms) }
func helperSQL() string { return "select 1" }
func (sender) send(ctx context.Context, q queryer, statement string) string {
	_, _ = q.Exec(ctx, statement)
	return "true"
}
func sendParts(ctx context.Context, q queryer, parts ...string) string {
	_, _ = q.Exec(ctx, strings.Join(parts, ""))
	return "true"
}
func MethodExpression(ctx context.Context, q queryer) string { return sender.send(sender{}, ctx, q, helperSQL()) }
func Variadic(ctx context.Context, q queryer) string { return sendParts(ctx, q, "select ", helperSQL()) }
func Spread(ctx context.Context, q queryer) string { return sendParts(ctx, q, []string{"select ", helperSQL()}...) }
func Empty(ctx context.Context, q queryer) string { return sendParts(ctx, q) }
`
	for _, row := range []struct {
		name, body string
		unpinnable bool
	}{
		{name: "constant", body: `return "select 1"`},
		{name: "opaque", body: `return opaqueSQL()`},
		{name: "assigned-declaration", body: `return mutableQuery`, unpinnable: true},
		{name: "invalid-collection-actual", body: `return collectionSQL()`, unpinnable: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/slots.go": strings.Replace(source, `return "select 1"`, row.body, 1)})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(cleanup)
			analyzer := &analysis.Analyzer{Name: "sqlslots", Doc: "checks declaration-slot SQL dependency bindings", Requires: []*analysis.Analyzer{program.Analyzer},
				Run: func(pass *analysis.Pass) (any, error) {
					code := newBuiltCode(pass.ResultOf[program.Analyzer].(*program.Result).Program())
					for _, name := range []string{"MethodExpression", "Variadic", "Spread", "Empty"} {
						fn := code.funcs[path+"."+name]
						if fn == nil {
							t.Errorf("the fixture keeps no supplier %s", name)
							continue
						}
						lines := map[string]bool{}
						_, unpinned := code.followFrom(fn, program.Text{Kind: program.TextAll, Of: fn.Returns}, lines, true)
						want := row.unpinnable && name != "Empty"
						if (len(unpinned) > 0) != want {
							t.Errorf("%s has hard failures %q and pin %q, want unpinnable %t", name, unpinned, linesHash(lines), want)
						}
						if name != "Empty" {
							callee := path + ".sendParts"
							slot, width := 2, 3
							if name == "MethodExpression" {
								callee = path + ".sender.send"
							}
							if len(fn.Returns) != 1 || fn.Returns[0].Kind != program.TextCall || fn.Returns[0].Name != callee ||
								len(fn.Returns[0].Of) != width {
								t.Errorf("%s does not bind its TextCall to declaration slots: %#v", name, fn.Returns)
							} else {
								actual := fn.Returns[0].Of[slot]
								if name == "MethodExpression" {
									if actual.Kind != program.TextCall || actual.Name != path+".helperSQL" {
										t.Errorf("%s binds its statement slot to %#v, want helperSQL", name, actual)
									}
								} else if actual.Kind != program.TextDeps || len(actual.Of) != 2 ||
									actual.Of[1].Kind != program.TextCall || actual.Of[1].Name != path+".helperSQL" {
									t.Errorf("%s omits its variadic tail helper: %#v", name, actual)
								}
							}
						}
					}
					return nil, nil
				}}
			analysistest.Run(t, dir, analyzer, path)
		})
	}
}

func TestSQLPinsFollowCapturedActualsAcrossCallerFrames(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/sqlframes"
	const source = `package sqlframes

import (
	"context"
	"strconv"
	"strings"
)

type queryer interface { Exec(context.Context, string) (int, error) }
var mutableQuery = "select 1"
var mutableLimit = 1
func change() { mutableQuery = "select 2"; mutableLimit = 2 }
func helperSQL() string { return mutableQuery }
func parts() (string, []string) { arms := []string{"1"}; fillParts(arms); return "label", arms }
func fillParts(arms []string) { arms[0] = "2" }
func ReadOuter(statement string, ctx context.Context, q queryer) {
	func() { _, _ = q.Exec(ctx, statement) }()
}
func SupplyOuter(ctx context.Context, q queryer) { func() { ReadOuter(helperSQL(), ctx, q) }() }
func ReadCollection(ctx context.Context, q queryer, arms []string) {
	func() { _, _ = q.Exec(ctx, "select " + strings.Join(arms, ",")) }()
}
func SupplyCollection(ctx context.Context, q queryer) {
	_, arms := parts()
	ReadCollection(ctx, q, arms)
}
func ReadInteger(ctx context.Context, q queryer, limit int) {
	func() { _, _ = q.Exec(ctx, "select " + strconv.Itoa(limit)) }()
}
func SupplyInteger(ctx context.Context, q queryer) { ReadInteger(ctx, q, mutableLimit) }
func ReadConstant(ctx context.Context, q queryer, limit int) {
	func() { _, _ = q.Exec(ctx, "select " + strconv.Itoa(limit)) }()
}
func SupplyConstant(ctx context.Context, q queryer) { ReadConstant(ctx, q, 1) }
func ReadLiteralFormal(ctx context.Context, q queryer) {
	func(limit int) { _, _ = q.Exec(ctx, "select " + strconv.Itoa(limit)) }(mutableLimit)
}
`
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/frames.go": source})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	analyzer := &analysis.Analyzer{Name: "sqlframes", Doc: "checks SQL dependency pins across lexical caller frames", Requires: []*analysis.Analyzer{program.Analyzer},
		Run: func(pass *analysis.Pass) (any, error) {
			code := newBuiltCode(pass.ResultOf[program.Analyzer].(*program.Result).Program())
			for _, name := range []string{"ReadOuter", "ReadCollection", "ReadInteger"} {
				if got := code.functionCode(path + "." + name); got != "" {
					t.Errorf("%s loses its known hard-invalid captured actual and supplies pin %q", name, got)
				}
			}
			for _, name := range []string{"ReadConstant", "ReadLiteralFormal"} {
				if got := code.functionCode(path + "." + name); got == "" {
					t.Errorf("%s refuses a constant or literal-local opaque input", name)
				}
			}
			return nil, nil
		}}
	analysistest.Run(t, dir, analyzer, path)
}

func TestSelectedSQLResultsKeepTheirOwnDependencyProof(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/sqlresults"
	code := newBuiltCode(&program.Program{Packages: []*program.Package{{
		Texts: []program.TextFunc{{
			Name: path + ".parts", Code: "parts",
			Returns: []program.Text{{Kind: program.TextConst, Name: "primary"}},
			Results: [][]program.Text{
				{{Kind: program.TextConst, Name: "label"}},
				{{Kind: program.TextJoin, Of: []program.Text{{Kind: program.TextConst, Name: "select "}, {Kind: program.TextParam, Value: 0}}}},
				{{Kind: program.TextDecl, Name: path + ".mutable"}},
				nil,
			},
		}},
		Declarations: []program.TextDeclaration{{Name: path + ".mutable", Code: "mutable", Var: true, Value: program.Text{Kind: program.TextConst, Name: "3"}}},
		AssignedVars: []string{path + ".mutable"},
	}}})
	for _, row := range []struct {
		name, want string
		result     int
		unpinnable bool
	}{
		{name: "primary", want: "primary"},
		{name: "first", result: 1, want: "label"},
		{name: "selected", result: 2, want: "select 2"},
		{name: "assigned-selected", result: 3, want: builtPart, unpinnable: true},
		{name: "unsupported-selected", result: 4, want: builtPart, unpinnable: true},
		{name: "missing-selected", result: 5, want: builtPart, unpinnable: true},
		{name: "negative-selected", result: -1, want: builtPart, unpinnable: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			text := program.Text{Kind: program.TextCall, Name: path + ".parts", Result: row.result, Of: []program.Text{{Kind: program.TextConst, Name: "2"}}}
			in := &program.TextFunc{Name: path + ".Read", Code: "read"}
			lines := map[string]bool{}
			_, unpinned := code.followFrom(in, text, lines, false)
			if (len(unpinned) > 0) != row.unpinnable || (linesHash(lines) == "") != row.unpinnable {
				t.Errorf("selected result %d has hard failures %q and pin %q, want unpinnable %t", row.result, unpinned, linesHash(lines), row.unpinnable)
			}
			got := newTextRenderer(code).render(&renderFrame{fn: in}, text)
			if !slices.Equal(got, []string{row.want}) {
				t.Errorf("selected result %d renders %q, want %q", row.result, got, []string{row.want})
			}
		})
	}
	missing := program.Text{Kind: program.TextCall, Name: path + ".missing", Result: 2}
	lines := map[string]bool{}
	_, unpinned := code.followFrom(&program.TextFunc{Name: path + ".Read"}, missing, lines, false)
	if len(unpinned) == 0 || linesHash(lines) != "" {
		t.Errorf("a selected call without a summary has hard failures %q and pin %q, want hard refusal", unpinned, linesHash(lines))
	}
	if got := newTextRenderer(code).render(&renderFrame{fn: &program.TextFunc{Name: path + ".Read"}}, missing); !slices.Equal(got, []string{builtPart}) {
		t.Errorf("a selected call without a summary renders %q, want unknown", got)
	}
}

func TestKnownTupleSQLResultsPinSelectedScalarAndCollection(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/sqltuple"
	const source = `package sqltuple

import (
	"context"
	"strings"
)

type queryer interface { Exec(context.Context, string) (int, error) }
const label = "1"
const arm = "2"
func parts() (string, []string) { return label, []string{arm} }
func fill(arms []string) { arms[0] = "3" }
func Read(ctx context.Context, q queryer) {
	statement, arms := parts()
	_, _ = q.Exec(ctx, "select " + statement + "," + strings.Join(arms, ","))
}
`
	collect := func(t *testing.T, source string) string {
		t.Helper()
		dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/tuple.go": source})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		var pin string
		analyzer := &analysis.Analyzer{Name: "sqltuple", Doc: "checks selected scalar and collection dependency pins", Requires: []*analysis.Analyzer{program.Analyzer},
			Run: func(pass *analysis.Pass) (any, error) {
				code := newBuiltCode(pass.ResultOf[program.Analyzer].(*program.Result).Program())
				pin = code.functionCode(path + ".Read")
				return nil, nil
			}}
		analysistest.Run(t, dir, analyzer, path)
		return pin
	}
	baseline := collect(t, source)
	if baseline == "" {
		t.Fatal("a complete known tuple supplies no SQL dependency pin")
	}
	for _, row := range []struct{ name, from, to string }{
		{"scalar-result", `const label = "1"`, `const label = "4"`},
		{"collection-result", `const arm = "2"`, `const arm = "5"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			if pin := collect(t, strings.Replace(source, row.from, row.to, 1)); pin == "" || pin == baseline {
				t.Errorf("the selected result edit supplies pin %q, want a complete pin different from %q", pin, baseline)
			}
		})
	}
	mutated := strings.Replace(source, `func parts() (string, []string) { return label, []string{arm} }`,
		`func parts() (string, []string) { arms := []string{arm}; fill(arms); return label, arms }`, 1)
	if pin := collect(t, mutated); pin != "" {
		t.Errorf("a selected collection's failed mutation proof supplies pin %q", pin)
	}
}

func TestSQLPiecesExcludeProofOnlyTupleDataCallers(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/sqlpieces"
	const source = `package sqlpieces

import "context"

type queryer interface { Exec(context.Context, string, ...any) (int, error) }
var mutableID = "id"
func assignID() { mutableID = "changed" }
func insertSQL() string { return "insert into side_effects (id) values ($1)" }
func sideEffectID(ctx context.Context, q queryer) string {
	_, _ = q.Exec(ctx, insertSQL(), "id")
	return "id"
}
func itemQuery(table, itemID string) (string, []any) {
	return "select id from " + table + " where id = $1", []any{itemID}
}
func Read(ctx context.Context, q queryer, table, itemID string) {
	query, args := itemQuery(table, itemID)
	_, _ = q.Exec(ctx, query, args...)
}
func Write(ctx context.Context, q queryer, itemID string) {
	_, _ = q.Exec(ctx, "insert into unrelated (id) values ($1)", itemID)
	Read(ctx, q, "rows", itemID)
}
`
	collect := func(t *testing.T, source string) builtText {
		t.Helper()
		dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/pieces.go": source})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		var got builtText
		analyzer := &analysis.Analyzer{Name: "sqlpieces", Doc: "checks SQL pieces separately from tuple-data proof identities", Requires: []*analysis.Analyzer{program.Analyzer},
			Run: func(pass *analysis.Pass) (any, error) {
				prog := pass.ResultOf[program.Analyzer].(*program.Result).Program()
				code := newBuiltCode(prog)
				fn := prog.Func(path, "Read")
				text := code.funcs[path+".Read"]
				if fn == nil || text == nil || len(text.Sent) != 1 {
					t.Fatal("the fixture keeps no single SQL statement of Read")
				}
				w := &writesWalk{c: &checker{reader: &reader{pass: pass}}}
				got = w.build(code, writeStatement{fn: &node{fn: fn}, at: place{site: fn.Package.Site(text.Sent[0].At)}}, nil)
				return nil, nil
			}}
		analysistest.Run(t, dir, analyzer, path)
		if !got.read {
			t.Fatal("the SQL-piece consumer did not read the selected tuple statement")
		}
		return got
	}
	baseline := collect(t, source)
	if baseline.hash == "" || len(baseline.writes) != 0 {
		t.Fatalf("a tuple's data-only caller supplies hash %q and SQL writes %q, want a complete read pin without unrelated writes", baseline.hash, baseline.writes)
	}
	changed := collect(t, strings.Replace(source, "insert into unrelated (id)", "insert into another_unrelated (id)", 1))
	if changed.hash == "" || changed.hash == baseline.hash || len(changed.writes) != 0 {
		t.Errorf("an unrelated caller edit supplies hash %q and writes %q, want a changed proof hash without SQL-piece contamination", changed.hash, changed.writes)
	}
	for _, row := range []struct{ name, from, to string }{
		{"returned-sql", `"select id from " + table + " where id = $1"`, `insertSQL()`},
		{"nested-executable-send", `itemQuery(table, itemID)`, `itemQuery(table, sideEffectID(ctx, q))`},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := collect(t, strings.Replace(source, row.from, row.to, 1)); len(got.writes) == 0 {
				t.Errorf("a returned or executed SQL write loses its source pieces: hash %q, pieces %q", got.hash, got.pieces)
			}
		})
	}
	hard := collect(t, strings.Replace(source, `Read(ctx, q, "rows", itemID)`, `Read(ctx, q, "rows", mutableID)`, 1))
	if hard.hash != "" {
		t.Errorf("an assigned declaration in a proof-only actual supplies hash %q", hard.hash)
	}
}

func TestOpaqueSQLSourcesScanOnlyTheirSemanticActuals(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/sqlopaque"
	const source = `package sqlopaque

import (
	"bytes"
	"context"
	"strings"
)

type queryer interface { Exec(context.Context, string, ...any) (int, error) }
const clause = "for update"
const receiverClause = "delete from receiver_rows"
var mutableSQL = "delete from rows"
func assignSQL() { mutableSQL = "select 1" }
func wrap(value string) string { return strings.ToUpper(value) }
func ignore(value string) string { return "select 1" }
func Read(ctx context.Context, q queryer, statement string) {
	_, _ = q.Exec(ctx, statement)
}
func ReadWrapped(ctx context.Context, q queryer) {
	_, _ = q.Exec(ctx, "select id from rows where true " + wrap(clause))
}
func ReadMethodValue(ctx context.Context, q queryer) {
	_, _ = q.Exec(ctx, "select id from rows where true " + bytes.NewBufferString(receiverClause).String())
}
func ReadMethodExpression(ctx context.Context, q queryer) {
	_, _ = q.Exec(ctx, "select id from rows where true " + (*bytes.Buffer).String(bytes.NewBufferString(receiverClause)))
}
func Caller(ctx context.Context, q queryer) {
	_, _ = q.Exec(ctx, "insert into unrelated (id) values (1)")
	Read(ctx, q, strings.ToUpper("delete from rows"))
}
`
	collect := func(t *testing.T, source string) map[string]builtText {
		t.Helper()
		dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/opaque.go": source})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		got := map[string]builtText{}
		analyzer := &analysis.Analyzer{Name: "sqlopaque", Doc: "checks literals of opaque semantic SQL operands", Requires: []*analysis.Analyzer{program.Analyzer},
			Run: func(pass *analysis.Pass) (any, error) {
				prog := pass.ResultOf[program.Analyzer].(*program.Result).Program()
				code := newBuiltCode(prog)
				w := &writesWalk{c: &checker{reader: &reader{pass: pass}}}
				for _, name := range []string{"Read", "ReadWrapped", "ReadMethodValue", "ReadMethodExpression"} {
					fn, text := prog.Func(path, name), code.funcs[path+"."+name]
					if fn == nil || text == nil || len(text.Sent) != 1 {
						t.Fatalf("the fixture keeps no single SQL statement of %s", name)
					}
					got[name] = w.build(code, writeStatement{fn: &node{fn: fn}, at: place{site: fn.Package.Site(text.Sent[0].At)}}, nil)
				}
				return nil, nil
			}}
		analysistest.Run(t, dir, analyzer, path)
		return got
	}
	baseline := collect(t, source)
	for _, row := range []struct{ name, piece, leaf string }{
		{"Read", "delete from rows", "the call strings.ToUpper"},
		{"ReadWrapped", "for update", "the call strings.ToUpper"},
		{"ReadMethodValue", "delete from receiver_rows", ".String"},
		{"ReadMethodExpression", "delete from receiver_rows", ".String"},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := baseline[row.name]
			if !got.read || got.hash == "" || !slices.ContainsFunc(got.others, func(why string) bool { return strings.Contains(why, row.leaf) }) {
				t.Errorf("ordinary opaque SQL loses its readable pin or leaf: read %t, hash %q, leaves %q", got.read, got.hash, got.others)
			}
			if !slices.Contains(got.pieces, row.piece) || !slices.Contains(got.writes, `"`+row.piece+`"`) {
				t.Errorf("opaque semantic SQL loses literal %q from its write/lock scan: pieces %q, writes %q", row.piece, got.pieces, got.writes)
			}
			if slices.Contains(got.pieces, "insert into unrelated (id) values (1)") {
				t.Errorf("opaque semantic SQL scans the proof-only caller's unrelated statement: %q", got.pieces)
			}
		})
	}
	changed := collect(t, strings.Replace(source, "insert into unrelated (id)", "insert into another_unrelated (id)", 1))
	if got := changed["Read"]; got.hash == "" || got.hash == baseline["Read"].hash || !slices.Equal(got.writes, baseline["Read"].writes) {
		t.Errorf("an unrelated caller edit loses its independent proof identity or changes SQL writes: hash %q, writes %q; baseline hash %q, writes %q",
			got.hash, got.writes, baseline["Read"].hash, baseline["Read"].writes)
	}
	safe := strings.Replace(source, `strings.ToUpper("delete from rows")`, `strings.ToUpper("select id from rows")`, 1)
	safe = strings.Replace(safe, `const clause = "for update"`, `const clause = "select 1"`, 1)
	safe = strings.Replace(safe, `const receiverClause = "delete from receiver_rows"`, `const receiverClause = "select 1"`, 1)
	for name, got := range collect(t, safe) {
		if got.hash == "" || got.hash == baseline[name].hash || len(got.others) == 0 || len(got.writes) != 0 {
			t.Errorf("safe opaque %s loses its changed pin or invents a write: hash %q, leaves %q, writes %q", name, got.hash, got.others, got.writes)
		}
	}
	ignored := collect(t, strings.Replace(source, `strings.ToUpper("delete from rows")`, `ignore(strings.ToUpper("delete from rows"))`, 1))["Read"]
	if ignored.hash == "" || len(ignored.others) != 0 || len(ignored.writes) != 0 {
		t.Errorf("an ignored ordinary opaque actual becomes semantic SQL: hash %q, leaves %q, writes %q", ignored.hash, ignored.others, ignored.writes)
	}
	folded := collect(t, strings.Replace(source, `Read(ctx, q, strings.ToUpper("delete from rows"))`,
		`const query = "de" + "lete from rows"; Read(ctx, q, strings.ToUpper(query))`, 1))["Read"]
	if folded.hash == "" || !slices.Contains(folded.writes, `"delete from rows"`) {
		t.Errorf("a represented local constant loses its opaque SQL scan: hash %q, pieces %q, writes %q", folded.hash, folded.pieces, folded.writes)
	}
	hard := collect(t, strings.Replace(source, `strings.ToUpper("delete from rows")`, `strings.ToUpper(mutableSQL)`, 1))["Read"]
	if hard.hash != "" || !slices.ContainsFunc(hard.others, func(why string) bool { return strings.Contains(why, "which a function of the module assigns") }) {
		t.Errorf("an opaque semantic actual hides a hard dependency failure: hash %q, leaves %q", hard.hash, hard.others)
	}
	ignoredHard := collect(t, strings.Replace(source, `strings.ToUpper("delete from rows")`, `ignore(strings.ToUpper(mutableSQL))`, 1))["Read"]
	if ignoredHard.hash != "" || !slices.ContainsFunc(ignoredHard.others, func(why string) bool { return strings.Contains(why, "which a function of the module assigns") }) {
		t.Errorf("an ignored opaque actual hides a hard dependency failure: hash %q, leaves %q", ignoredHard.hash, ignoredHard.others)
	}
	receiverHard := collect(t, strings.ReplaceAll(source, "bytes.NewBufferString(receiverClause)", "bytes.NewBufferString(mutableSQL)"))
	for _, name := range []string{"ReadMethodValue", "ReadMethodExpression"} {
		got := receiverHard[name]
		if got.hash != "" || !slices.ContainsFunc(got.others, func(why string) bool {
			return strings.Contains(why, path+".mutableSQL") && strings.Contains(why, "which a function of the module assigns")
		}) {
			t.Errorf("%s hides an assigned receiver dependency: hash %q, leaves %q", name, got.hash, got.others)
		}
	}
}

func TestOpaqueSQLRootActualsKeepScalarAndCollectionOperands(t *testing.T) {
	const path = "github.com/sjawhar/envoy/internal/sqlrootactuals"
	const callback = `func(values []string) string { return "delete from rows" }`
	const source = `package sqlrootactuals
import (
	"context"
	"strings"
)
type queryer interface { Exec(context.Context, string) (int, error) }
const clause = "for update"
const callbackClause = "delete from callback_rows"
var mutableSQL = "delete from mutable_rows"
var columns = []string{"id"}
func changeSQL() { mutableSQL = "select 1" }
func render(values []string, suffix string) string { return strings.Join(values, ",") + suffix }
func callbackSQL(values []string) string { return callbackClause }
func makeCallback() func([]string) string { return callbackSQL }
var unknownSQL func() string
var declaredSQL = func() string { return callbackClause }
var namedSQL = scalarSQL
func scalarSQL() string { return callbackClause }
func Read(ctx context.Context, q queryer, statement string) { _, _ = q.Exec(ctx, statement) }
func ReadCallback(ctx context.Context, q queryer, callback func([]string) string) {
	_, _ = q.Exec(ctx, "select " + callback(columns) + " from rows")
}
func ReadUnknown(ctx context.Context, q queryer, statement string, callback func() string) {
	_, _ = q.Exec(ctx, strings.ToUpper(statement) + callback())
}
func ReadUnknownVariable(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, unknownSQL()) }
func ReadDeclaredVariable(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, declaredSQL()) }
func ReadNamedVariable(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, namedSQL()) }
func Caller(ctx context.Context, q queryer) {
	_, _ = q.Exec(ctx, "insert into unrelated (id) values (1)")
	f := render
	Read(ctx, q, f(columns, clause))
	_ = f
	ReadCallback(ctx, q, ` + callback + `)
}
`
	collect := func(t *testing.T, source string) map[string]builtText {
		t.Helper()
		dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/root.go": source})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		got := map[string]builtText{}
		analyzer := &analysis.Analyzer{Name: "sqlrootactuals", Doc: "checks opaque SQL supplied outside reader bodies", Requires: []*analysis.Analyzer{program.Analyzer},
			Run: func(pass *analysis.Pass) (any, error) {
				prog := pass.ResultOf[program.Analyzer].(*program.Result).Program()
				code := newBuiltCode(prog)
				w := &writesWalk{c: &checker{reader: &reader{pass: pass}}}
				for _, name := range []string{"Read", "ReadCallback", "ReadUnknown", "ReadUnknownVariable", "ReadDeclaredVariable", "ReadNamedVariable"} {
					fn, text := prog.Func(path, name), code.funcs[path+"."+name]
					if fn == nil || text == nil || len(text.Sent) != 1 {
						t.Fatalf("the fixture keeps no single statement of %s", name)
					}
					got[name] = w.build(code, writeStatement{fn: &node{fn: fn}, at: place{site: fn.Package.Site(text.Sent[0].At)}}, nil)
				}
				return nil, nil
			}}
		analysistest.Run(t, dir, analyzer, path)
		for name, built := range got {
			if !built.read {
				t.Errorf("the source consumer did not read %s", name)
			}
			if slices.Contains(built.pieces, "insert into unrelated (id) values (1)") {
				t.Errorf("%s scans unrelated caller SQL: %q", name, built.pieces)
			}
		}
		return got
	}
	baseline := collect(t, source)
	for _, row := range []struct {
		name, actual, piece string
	}{
		{"dynamic-scalar", "f(columns, clause)", "for update"},
		{"external-collection", `strings.Join(strings.Fields("delete from rows"), " ")`, "delete from rows"},
		{"dynamic-collection", `strings.Join(func(value string) []string { return strings.Fields(value) }("delete from rows"), " ")`, "delete from rows"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, safe := range []bool{false, true} {
				actual := row.actual
				if safe {
					actual = strings.ReplaceAll(actual, row.piece, "select id from rows")
				}
				text := strings.Replace(source, "f(columns, clause)", actual, 1)
				if safe && row.piece == "for update" {
					text = strings.Replace(text, `const clause = "for update"`, `const clause = "select id from rows"`, 1)
				}
				got := collect(t, text)["Read"]
				if got.hash == "" || len(got.others) == 0 {
					t.Errorf("the root actual loses ordinary result opacity: hash %q, leaves %q", got.hash, got.others)
				}
				if !safe && (!slices.Contains(got.pieces, row.piece) || !slices.Contains(got.writes, `"`+row.piece+`"`)) {
					t.Errorf("the root actual loses semantic operand %q: pieces %q, writes %q", row.piece, got.pieces, got.writes)
				}
				if safe && len(got.writes) != 0 {
					t.Errorf("the safe root actual invents SQL writes: %q", got.writes)
				}
			}
		})
	}
	for _, row := range []struct {
		name, actual, piece string
		hard                bool
	}{
		{"literal-write", callback, "delete from rows", false},
		{"literal-safe", `func(values []string) string { return "select id from rows" }`, "", false},
		{"declaration-write", `func(values []string) string { return callbackClause }`, "delete from callback_rows", false},
		{"captured-write", `func(values []string) string { return captured }`, "delete from callback_rows", false},
		{"named-write", "callbackSQL", "delete from callback_rows", false},
		{"mutable-return", `func(values []string) string { return mutableSQL }`, "", true},
		{"capture-cycle", `func(values []string) string { return captured }`, "", true},
		{"unsupported-supplier", "makeCallback()", "", true},
	} {
		t.Run("callback-"+row.name, func(t *testing.T) {
			text := strings.Replace(source, callback, row.actual, 1)
			if row.name == "captured-write" {
				text = strings.Replace(text, "ReadCallback(ctx, q, "+row.actual+")", "captured := callbackClause; ReadCallback(ctx, q, "+row.actual+")", 1)
			} else if row.name == "capture-cycle" {
				text = strings.Replace(text, "ReadCallback(ctx, q, "+row.actual+")",
					"var captured string; loop := "+row.actual+"; captured = loop(columns); ReadCallback(ctx, q, loop)", 1)
			}
			got := collect(t, text)["ReadCallback"]
			if (got.hash == "") != row.hard || len(got.others) == 0 {
				t.Errorf("the callback keeps hash %q and leaves %q, want hard refusal %t with result opacity", got.hash, got.others, row.hard)
			}
			if row.piece != "" && (!slices.Contains(got.pieces, row.piece) || !slices.Contains(got.writes, `"`+row.piece+`"`)) {
				t.Errorf("the callback loses returned SQL %q: pieces %q, writes %q", row.piece, got.pieces, got.writes)
			}
			if row.name == "literal-safe" && (len(got.writes) != 0 || got.hash == baseline["ReadCallback"].hash) {
				t.Errorf("a safe callback keeps its old pin or invents writes: hash %q, writes %q", got.hash, got.writes)
			}
			if row.name == "mutable-return" && !slices.ContainsFunc(got.others, func(why string) bool {
				return strings.Contains(why, path+".mutableSQL") && strings.Contains(why, "which a function of the module assigns")
			}) {
				t.Errorf("the callback loses its assigned declaration failure: %q", got.others)
			}
			if row.name == "capture-cycle" && !slices.ContainsFunc(got.others, func(why string) bool {
				return strings.Contains(why, "function value") || strings.Contains(why, "traversal bound")
			}) {
				t.Errorf("a callback/capture cycle loses its bounded refusal: %q", got.others)
			}
			if row.name == "unsupported-supplier" && !slices.ContainsFunc(got.others, func(why string) bool {
				return strings.Contains(why, "function value") && strings.Contains(why, "makeCallback()")
			}) {
				t.Errorf("the callback loses its unsupported supplier reason: %q", got.others)
			}
		})
	}
	if got := baseline["ReadUnknown"]; got.hash == "" || len(got.others) == 0 || len(got.writes) != 0 {
		t.Errorf("unknown runtime formals become hard failures or known SQL: hash %q, leaves %q, writes %q", got.hash, got.others, got.writes)
	}
	changed := collect(t, strings.Replace(source, "insert into unrelated (id)", "insert into another_unrelated (id)", 1))["ReadCallback"]
	if changed.hash == "" || changed.hash == baseline["ReadCallback"].hash || !slices.Equal(changed.writes, baseline["ReadCallback"].writes) {
		t.Errorf("an unrelated caller edit loses callback proof identity or contaminates SQL: hash %q, writes %q; baseline hash %q, writes %q",
			changed.hash, changed.writes, baseline["ReadCallback"].hash, baseline["ReadCallback"].writes)
	}
	for _, name := range []string{"ReadDeclaredVariable", "ReadNamedVariable"} {
		got := baseline[name]
		if got.hash == "" || !slices.Contains(got.pieces, "delete from callback_rows") || !slices.Contains(got.writes, `"delete from callback_rows"`) {
			t.Errorf("%s loses its initialized function variable's returned SQL: hash %q, pieces %q, writes %q", name, got.hash, got.pieces, got.writes)
		}
		safe := collect(t, strings.Replace(source, `const callbackClause = "delete from callback_rows"`, `const callbackClause = "select id from rows"`, 1))[name]
		if safe.hash == "" || safe.hash == got.hash || len(safe.writes) != 0 {
			t.Errorf("%s loses its function variable's safe dependency identity: hash %q, writes %q; baseline hash %q", name, safe.hash, safe.writes, got.hash)
		}
	}
	if got := baseline["ReadUnknownVariable"]; got.hash == "" || len(got.others) == 0 || len(got.writes) != 0 {
		t.Errorf("an ordinary unknown function variable becomes a hard failure or known SQL: hash %q, leaves %q, writes %q", got.hash, got.others, got.writes)
	}
	assigned := collect(t, strings.Replace(source, `func changeSQL() { mutableSQL = "select 1" }`,
		`func changeSQL() { mutableSQL = "select 1"; unknownSQL = scalarSQL }`, 1))["ReadUnknownVariable"]
	if assigned.hash != "" || !slices.ContainsFunc(assigned.others, func(why string) bool {
		return strings.Contains(why, path+".unknownSQL") && strings.Contains(why, "which a function of the module assigns")
	}) {
		t.Errorf("an assigned function variable loses its hard declaration failure: hash %q, leaves %q", assigned.hash, assigned.others)
	}
	unsupported := collect(t, strings.Replace(source, `var unknownSQL func() string`,
		`var unknownSQL = scalarFactory()`, 1)+"\nfunc scalarFactory() func() string { return scalarSQL }\n")["ReadUnknownVariable"]
	if unsupported.hash != "" || !slices.ContainsFunc(unsupported.others, func(why string) bool {
		return strings.Contains(why, "function value") && strings.Contains(why, "scalarFactory()")
	}) {
		t.Errorf("an unsupported function variable initializer loses its hard supplier failure: hash %q, leaves %q", unsupported.hash, unsupported.others)
	}
}

func TestNestedSpreadStoresCannotHideExecutedSQLSuppliers(t *testing.T) {
	const path = "github.com/sjawhar/envoy/internal/sqlspreadstores"
	const source = `package sqlspreadstores
import (
	"context"
	"strings"
)
type queryer interface { Exec(context.Context, string) (int, error) }
var mutableSQL = "delete from rows"
func change() { mutableSQL = "select 1" }
func helperSQL() string { return mutableSQL }
func joined(groups ...[]string) string { return strings.Join(groups[0], ",") }
func Read(ctx context.Context, q queryer, statement string) { _, _ = q.Exec(ctx, statement) }
func Caller(ctx context.Context, q queryer) {
	groups := [][]string{{"id"}}
	groups[0] = []string{helperSQL()}
	Read(ctx, q, joined(groups...))
}
`
	for _, test := range []struct {
		name, body string
		stored     bool
	}{
		{"unchanged", `groups := [][]string{{"id"}}; Read(ctx, q, joined(groups...))`, false},
		{"assignment", `groups := [][]string{{"id"}}; groups[0] = []string{helperSQL()}; Read(ctx, q, joined(groups...))`, true},
		{"range-value", `groups := [][]string{{"id"}}; for _, groups[0] = range [][]string{{helperSQL()}} {}; Read(ctx, q, joined(groups...))`, true},
		{"range-flat-value", `values := []string{"id"}; for _, values[0] = range []string{helperSQL()} {}; Read(ctx, q, joined(values))`, true},
		{"range-flat-key", `groups := [][]string{{"id"}}; for groups[0][0] = range map[string]bool{helperSQL(): true} {}; Read(ctx, q, joined(groups...))`, true},
		{"range-both", `values := []string{"id"}; groups := [][]string{{"id"}}; for values[0], groups[0] = range map[string][]string{helperSQL(): {helperSQL()}} {}; Read(ctx, q, joined(groups...))`, true},
		{"range-declaration", `groups := [][]string{{"id"}}; for _, group := range [][]string{{"other"}} { _ = group }; Read(ctx, q, joined(groups...))`, false},
		{"range-shadow", `groups := [][]string{{"id"}}; for _, groups := range [][][]string{{{"other"}}} { _ = groups }; Read(ctx, q, joined(groups...))`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			text := strings.Replace(source, `groups := [][]string{{"id"}}
	groups[0] = []string{helperSQL()}
	Read(ctx, q, joined(groups...))`, test.body, 1)
			dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/spread.go": text})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(cleanup)
			analyzer := &analysis.Analyzer{Name: "sqlspreadstores", Doc: "checks mutation invalidates nested spread preselection", Requires: []*analysis.Analyzer{program.Analyzer},
				Run: func(pass *analysis.Pass) (any, error) {
					prog := pass.ResultOf[program.Analyzer].(*program.Result).Program()
					code := newBuiltCode(prog)
					name := path + ".Read"
					got := code.ownCode(name)
					if (got == "") != test.stored {
						t.Errorf("stored %t supplies pin %q, want refusal only after the unrepresented store", test.stored, got)
					}
					if pin, missing := code.codeOf([]string{name}); (pin == "") != test.stored || (len(missing) > 0) != test.stored {
						t.Errorf("stored %t supplies explicit pin %q and missing %q", test.stored, pin, missing)
					}
					fn, summary := prog.Func(path, "Read"), code.funcs[name]
					if fn == nil || summary == nil || len(summary.Sent) != 1 {
						t.Fatal("the fixture keeps no single statement of Read")
					}
					lines := map[string]bool{}
					_, hard := code.followFrom(summary, summary.Sent[0].Text, lines, false)
					walk := &writesWalk{c: &checker{reader: &reader{pass: pass}}}
					built := walk.build(code, writeStatement{fn: &node{fn: fn}, at: place{site: fn.Package.Site(summary.Sent[0].At)}}, nil)
					if !built.read {
						t.Fatal("the nested spread statement is unread")
					}
					if test.stored && !slices.Contains(built.writes, `"delete from rows"`) && (built.hash != "" || len(hard) == 0) {
						t.Errorf("the executed helper SQL is neither scanned nor hard-refused: hash %q, writes %q, hard failures %q", built.hash, built.writes, hard)
					}
					if !test.stored && (built.hash == "" || len(built.writes) != 0 || len(hard) != 0) {
						t.Errorf("a separate range declaration changes safe SQL: hash %q, writes %q, hard failures %q", built.hash, built.writes, hard)
					}
					return nil, nil
				}}
			analysistest.Run(t, dir, analyzer, path)
		})
	}
}

func TestLiteralLocalCollectionProofUsesItsLiteralOwner(t *testing.T) {
	const path = "github.com/sjawhar/envoy/internal/sqlliteralowner"
	const source = `package sqlliteralowner
import "strings"
func observe(values []string) int { return len(values) }
func mutate(values []string) int { values[0] = "changed"; return len(values) }
func use(statement string) string { return statement }
func Read() {
	func() {
		values := []string{"id"}
		callback := observe
		_ = callback(values)
		use(strings.Join(values, ","))
	}()
}
func Caller() { Read() }
`
	for _, unsafe := range []bool{false, true} {
		text := source
		if unsafe {
			text = strings.Replace(text, "callback := observe", "callback := mutate", 1)
		}
		dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/literal.go": text})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		analyzer := &analysis.Analyzer{Name: "sqlliteralowner", Doc: "checks literal-local collection proof identity", Requires: []*analysis.Analyzer{program.Analyzer},
			Run: func(pass *analysis.Pass) (any, error) {
				code := newBuiltCode(pass.ResultOf[program.Analyzer].(*program.Result).Program())
				fn := code.funcs[path+".use"]
				if fn == nil {
					t.Fatal("the fixture keeps no text consumer")
				}
				lines := map[string]bool{}
				_, hard := code.followFrom(fn, program.Text{Kind: program.TextParam}, lines, false)
				if (linesHash(lines) == "") != unsafe || (len(hard) > 0) != unsafe {
					t.Errorf("unsafe %t supplies pin %q and hard failures %q", unsafe, linesHash(lines), hard)
				}
				supplier := false
				for line := range lines {
					supplier = supplier || strings.Contains(line, path+".mutate ")
				}
				if unsafe && !supplier {
					t.Errorf("literal proof loses the mutating callback supplier: lines %v, failures %q", lines, hard)
				}
				return nil, nil
			}}
		analysistest.Run(t, dir, analyzer, path)
	}
}

func TestSuccessfulProofOnlyHelperEditsMoveExplicitPins(t *testing.T) {
	const path = "github.com/sjawhar/envoy/internal/sqlproofidentities"
	const helper = `package helper
func Observe(values []string) int { return len(values) }
`
	const source = `package sqlproofidentities
import (
	"context"
	"strings"
	"` + path + `/helper"
)
type queryer interface { Exec(context.Context, string) (int, error) }
func predicate() string {
	values := []string{"id"}
	_ = helper.Observe(values)
	return strings.Join(values, ",")
}
func Read(ctx context.Context, q queryer, statement string) {
	_, _ = q.Exec(ctx, statement)
	_ = func() { _, _ = q.Exec(ctx, predicate()) }
}
func Caller(ctx context.Context, q queryer) { Read(ctx, q, "select 1") }
`
	type pins struct {
		own, explicit string
		built         builtText
		missing       []string
	}
	collect := func(t *testing.T, helper string) pins {
		t.Helper()
		dir, cleanup, err := analysistest.WriteFiles(map[string]string{
			path + "/proof.go":         source,
			path + "/helper/helper.go": helper,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		var got pins
		analyzer := &analysis.Analyzer{Name: "sqlproofidentities", Doc: "checks successful proof identities in explicit SQL pins", Requires: []*analysis.Analyzer{program.Analyzer},
			Run: func(pass *analysis.Pass) (any, error) {
				prog := pass.ResultOf[program.Analyzer].(*program.Result).Program()
				code := newBuiltCode(prog)
				name := path + ".Read"
				got.own = code.ownCode(name)
				got.explicit, got.missing = code.codeOf([]string{name})
				fn, text := prog.Func(path, "Read"), code.funcs[name]
				if fn == nil || text == nil || len(text.Sent) != 1 || len(text.PinSent) == 0 {
					t.Fatal("the fixture keeps no direct statement with separate literal evidence")
				}
				w := &writesWalk{c: &checker{reader: &reader{pass: pass}}}
				got.built = w.build(code, writeStatement{fn: &node{fn: fn}, at: place{site: fn.Package.Site(text.Sent[0].At)}}, nil)
				return nil, nil
			}}
		analysistest.Run(t, dir, analyzer, path)
		return got
	}
	baseline := collect(t, helper)
	changed := collect(t, strings.Replace(helper, "return len(values)", `marker := "delete from proof_only"; _ = marker; return len(values)+1`, 1))
	for _, row := range []struct{ name, before, after string }{
		{"own", baseline.own, changed.own},
		{"explicit", baseline.explicit, changed.explicit},
		{"built-read", baseline.built.hash, changed.built.hash},
	} {
		if row.before == "" || row.after == "" || row.before == row.after {
			t.Errorf("%s discards a changed successful helper proof: before %q, after %q", row.name, row.before, row.after)
		}
	}
	if !changed.built.read || len(changed.built.writes) != 0 || slices.Contains(changed.built.pieces, "delete from proof_only") {
		t.Errorf("proof-only helper identity becomes semantic SQL: read %t, pieces %q, writes %q", changed.built.read, changed.built.pieces, changed.built.writes)
	}
	if len(baseline.missing) > 0 || len(changed.missing) > 0 {
		t.Errorf("successful proof evidence loses its explicit function: baseline %q, changed %q", baseline.missing, changed.missing)
	}
	hard := collect(t, strings.Replace(helper, "return len(values)", `values[0] = "changed"; return len(values)`, 1))
	if hard.own != "" || hard.explicit != "" || hard.built.hash != "" {
		t.Errorf("a failed helper proof supplies own/explicit/built pins %q/%q/%q", hard.own, hard.explicit, hard.built.hash)
	}
}

func TestOpaqueNonTextResultsPreserveReceiverFailuresAndLeaves(t *testing.T) {
	const path = "github.com/sjawhar/envoy/internal/sqlreceiverproof"
	const source = `package sqlreceiverproof
import (
	"bytes"
	"context"
	"strings"
)
type queryer interface { Exec(context.Context, string) (int, error) }
var mutableSQL = "delete from rows"
func change() { mutableSQL = "select 1" }
func source(value string) *bytes.Buffer { return bytes.NewBufferString(value) }
func scalar(value string) string { return value }
func generic[T ~string](value T) T { return value }
func Read(ctx context.Context, q queryer, statement string) { _, _ = q.Exec(ctx, statement) }
func Caller(ctx context.Context, q queryer) {
	Read(ctx, q, string(source(generic(mutableSQL)).Bytes()))
	Read(ctx, q, string([]byte(strings.ToUpper("select 1"))))
}
`
	for _, unsafe := range []bool{false, true} {
		text := source
		if !unsafe {
			text = strings.Replace(text, "generic(mutableSQL)", `scalar("select 1")`, 1)
		}
		dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/receiver.go": text})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		analyzer := &analysis.Analyzer{Name: "sqlreceiverproof", Doc: "checks hard receiver evidence through opaque nontext results", Requires: []*analysis.Analyzer{program.Analyzer},
			Run: func(pass *analysis.Pass) (any, error) {
				code := newBuiltCode(pass.ResultOf[program.Analyzer].(*program.Result).Program())
				fn := code.funcs[path+".Read"]
				if fn == nil || len(fn.Sent) != 1 {
					t.Fatal("the receiver fixture keeps no single statement")
				}
				lines := map[string]bool{}
				others, hard := code.followFrom(fn, fn.Sent[0].Text, lines, false)
				if (linesHash(lines) == "") != unsafe || (len(hard) > 0) != unsafe {
					t.Errorf("unsafe %t keeps pin %q and hard receiver failures %q", unsafe, linesHash(lines), hard)
				}
				if !slices.ContainsFunc(others, func(why string) bool { return strings.Contains(why, "the value []byte(") }) {
					t.Errorf("an opaque conversion loses its ordinary value leaf: %q", others)
				}
				if unsafe && !slices.ContainsFunc(hard, func(why string) bool { return strings.Contains(why, path+".generic") }) {
					t.Errorf("the opaque receiver loses its unsupported generic supplier: %q", hard)
				}
				return nil, nil
			}}
		analysistest.Run(t, dir, analyzer, path)
	}
}

func TestMutationCallOperandsStayProofOnlyButKeepExecutedSQL(t *testing.T) {
	const path = "github.com/sjawhar/envoy/internal/sqlmutationproof"
	const external = "github.com/jackc/pgx/v5"
	const source = `package sqlmutationproof
import (
	"context"
	"strings"
	pgx "` + external + `"
)
type queryer interface { Exec(context.Context, string) (int, error) }
const unrelated = "delete from unrelated_argument"
var mutableSQL = "delete from hard_dependency"
func change() { mutableSQL = "select 1" }
func executedSQL() string { return "delete from executed_dependency" }
func sideEffect(ctx context.Context, q queryer) string {
	_, _ = q.Exec(ctx, executedSQL())
	return "data"
}
func makeSQL(ctx context.Context, q queryer) string {
	values := []string{"id"}
	batch := &pgx.Batch{}
	_ = batch.Queue("select 1", unrelated, values)
	return "select " + strings.Join(values, ",") + " from rows"
}
func Read(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, makeSQL(ctx, q)) }
`
	for _, row := range []struct {
		name, argument string
		hard, executed bool
	}{
		{"ordinary", "unrelated", false, false},
		{"hard", "mutableSQL", true, false},
		{"executed", "sideEffect(ctx, q)", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			text := strings.Replace(source, "unrelated, values", row.argument+", values", 1)
			dir, cleanup, err := analysistest.WriteFiles(map[string]string{
				path + "/mutation.go":  text,
				external + "/batch.go": "package pgx\ntype Batch struct{}\nfunc (*Batch) Queue(sql, label string, values []string) int { return len(values) }\n",
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(cleanup)
			analyzer := &analysis.Analyzer{Name: "sqlmutationproof", Doc: "checks mutation operand proof and semantic source separation", Requires: []*analysis.Analyzer{program.Analyzer},
				Run: func(pass *analysis.Pass) (any, error) {
					prog := pass.ResultOf[program.Analyzer].(*program.Result).Program()
					code := newBuiltCodeWithBoundaries(prog, map[string]CollectionBoundary{external + ".Batch.Queue": {
						Module: external, Version: pgxVersion, Reason: "the fixture batch observes but never retains or mutates its collection argument", GuardSlot: -1,
					}})
					fn, text := prog.Func(path, "Read"), code.funcs[path+".Read"]
					if fn == nil || text == nil || len(text.Sent) != 1 {
						t.Fatal("the mutation fixture keeps no single read")
					}
					w := &writesWalk{c: &checker{reader: &reader{pass: pass}}}
					got := w.build(code, writeStatement{fn: &node{fn: fn}, at: place{site: fn.Package.Site(text.Sent[0].At)}}, nil)
					if (got.hash == "") != row.hard {
						t.Errorf("hard %t supplies pin %q and leaves %q", row.hard, got.hash, got.others)
					}
					if slices.Contains(got.pieces, "delete from unrelated_argument") {
						t.Errorf("a mutation-only actual becomes semantic SQL: pieces %q", got.pieces)
					}
					if slices.Contains(got.writes, `"delete from executed_dependency"`) != row.executed {
						t.Errorf("executed %t retains SQL writes %q", row.executed, got.writes)
					}
					if row.hard && !slices.ContainsFunc(got.others, func(why string) bool { return strings.Contains(why, path+".mutableSQL") }) {
						t.Errorf("proof-only actual loses its hard declaration evidence: %q", got.others)
					}
					return nil, nil
				}}
			analysistest.Run(t, dir, analyzer, path)
		})
	}
}

func TestLiteralParameterBindingKeepsCollectionObligations(t *testing.T) {
	const path = "github.com/sjawhar/envoy/internal/sqlliteralparam"
	const source = `package sqlliteralparam
import "strings"
func inspect(groups [][]string) { _ = len(groups) }
func alter(groups [][]string) { groups[0][0] = "changed" }
func use(statement string) string { return statement }
func Caller(values []string) {
	func(values []string) {
		groups := [][]string{values}
		inspect(groups)
		use(strings.Join(values, ","))
	}(values)
}
`
	for _, unsafe := range []bool{false, true} {
		text := source
		if unsafe {
			text = strings.Replace(text, "inspect(groups)", "alter(groups)", 1)
		}
		dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/literal.go": text})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		analyzer := &analysis.Analyzer{Name: "sqlliteralparam", Doc: "checks storage identities survive literal parameter rebinding", Requires: []*analysis.Analyzer{program.Analyzer},
			Run: func(pass *analysis.Pass) (any, error) {
				code := newBuiltCode(pass.ResultOf[program.Analyzer].(*program.Result).Program())
				fn := code.funcs[path+".use"]
				if fn == nil {
					t.Fatal("the fixture keeps no literal text consumer")
				}
				lines := map[string]bool{}
				_, hard := code.followFrom(fn, program.Text{Kind: program.TextParam}, lines, false)
				if (linesHash(lines) == "") != unsafe || (len(hard) > 0) != unsafe {
					t.Errorf("unsafe %t keeps pin %q and hard failures %q", unsafe, linesHash(lines), hard)
				}
				supplier := false
				for line := range lines {
					supplier = supplier || strings.Contains(line, path+".alter ")
				}
				if unsafe && !supplier {
					t.Errorf("literal actual binding loses the mutating supplier: %v", lines)
				}
				return nil, nil
			}}
		analysistest.Run(t, dir, analyzer, path)
	}
}

func TestNestedSpreadParameterStoresCannotSupplyPins(t *testing.T) {
	const path = "github.com/sjawhar/envoy/internal/sqlspreadparams"
	const source = `package sqlspreadparams
import "strings"
var mutableSQL = "delete from rows"
func change() { mutableSQL = "select 1" }
func helperSQL() string { return mutableSQL }
func joined(groups ...[]string) string { return strings.Join(groups[0], ",") }
func wrapped(groups [][]string) string {
	groups[0] = []string{helperSQL()}
	return joined(groups...)
}
`
	for _, unsafe := range []bool{false, true} {
		text := source
		if !unsafe {
			text = strings.Replace(text, "groups[0] = []string{helperSQL()}", "", 1)
		}
		dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/parameter.go": text})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		analyzer := &analysis.Analyzer{Name: "sqlspreadparams", Doc: "checks unread parameter stores stay hard before spread binding", Requires: []*analysis.Analyzer{program.Analyzer},
			Run: func(pass *analysis.Pass) (any, error) {
				code := newBuiltCode(pass.ResultOf[program.Analyzer].(*program.Result).Program())
				fn := code.funcs[path+".wrapped"]
				if fn == nil {
					t.Fatal("the fixture keeps no parameter wrapper")
				}
				lines := map[string]bool{}
				_, hard := code.followFrom(fn, program.Text{Kind: program.TextAll, Of: fn.Returns}, lines, true)
				if (linesHash(lines) == "") != unsafe || (len(hard) > 0) != unsafe {
					t.Errorf("unsafe %t keeps pin %q and hard failures %q", unsafe, linesHash(lines), hard)
				}
				return nil, nil
			}}
		analysistest.Run(t, dir, analyzer, path)
	}
}

func TestUnconfiguredSinksRefuseUnresolvedSharedSpreadStorage(t *testing.T) {
	const path = "github.com/sjawhar/envoy/internal/sqlspreadunknown"
	const source = `package sqlspreadunknown
import "strings"
func fill(groups ...[]string) { groups[0][0] = "changed" }
func build() string {
	values := []string{"id"}
	groups := [][]string{values}
	groups[0] = values
	fill(groups...)
	return strings.Join(values, ",")
}
func literal(values []string) {
	func(values []string) {
		groups := [][]string{values}
		fill(groups...)
		_ = strings.Join(values, ",")
	}(values)
}
`
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/unknown.go": source})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	analyzer := &analysis.Analyzer{Name: "sqlspreadunknown", Doc: "checks missing storage owners never imply spread independence", Requires: []*analysis.Analyzer{program.Analyzer},
		Run: func(pass *analysis.Pass) (any, error) {
			code := newBuiltCode(pass.ResultOf[program.Analyzer].(*program.Result).Program())
			bodies := map[*types.Func]*ast.BlockStmt{}
			var build, literal *ast.FuncDecl
			for _, file := range pass.Files {
				for _, declaration := range file.Decls {
					if fn, ok := declaration.(*ast.FuncDecl); ok {
						bodies[pass.TypesInfo.Defs[fn.Name].(*types.Func)] = fn.Body
						if fn.Name.Name == "build" {
							build = fn
						}
						if fn.Name.Name == "literal" {
							literal = fn
						}
					}
				}
			}
			if build == nil || literal == nil {
				t.Fatal("the fixture keeps no plain and literal sink bodies")
			}
			for _, declaration := range []*ast.FuncDecl{build, literal} {
				fn := pass.TypesInfo.Defs[declaration.Name].(*types.Func)
				sink := program.NewSink(pass.TypesInfo, declaration.Body, fn.Signature())
				sink.ReadBodies(func(fn *types.Func) *ast.BlockStmt { return bodies[fn] })
				var texts []program.Text
				if declaration == build {
					texts = sink.TextReturns()
				} else {
					for _, call := range sink.TextCalls() {
						texts = append(texts, call.Of...)
					}
				}
				lines := map[string]bool{}
				_, hard := code.followFrom(&program.TextFunc{Name: path + "." + declaration.Name.Name},
					program.Text{Kind: program.TextAll, Of: texts}, lines, false)
				if len(hard) == 0 || linesHash(lines) != "" {
					t.Errorf("unconfigured %s sink claims storage independence: pin %q, failures %q", declaration.Name.Name, linesHash(lines), hard)
				}
			}
			return nil, nil
		}}
	analysistest.Run(t, dir, analyzer, path)
}
