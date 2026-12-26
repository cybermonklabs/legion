package capabilitycensus

import (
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
