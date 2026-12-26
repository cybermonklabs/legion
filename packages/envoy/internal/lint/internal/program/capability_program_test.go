package program_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

func TestACallThroughAnEmbeddingInterfaceReachesItsImplementationsAlone(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), program.Analyzer, "github.com/sjawhar/envoy/internal/embedded")
}

func TestACallKeepsTheCallItsReceiverComesFrom(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), origins, "github.com/sjawhar/envoy/internal/origins")
}

var origins = &analysis.Analyzer{
	Name:     "origins",
	Doc:      "reports the call each kept call's receiver comes from",
	Requires: []*analysis.Analyzer{program.Analyzer},
	Run: func(pass *analysis.Pass) (any, error) {
		result := pass.ResultOf[program.Analyzer].(*program.Result)
		for _, pkg := range result.Summary.Packages {
			if pkg.Path != pass.Pkg.Path() {
				continue
			}
			for _, fn := range pkg.Functions {
				for _, call := range fn.Calls {
					if call.Reads {
						report.Reportf(pass, positionOf(pass, pkg, call.At), "from line %d", call.From.Line)
					}
				}
			}
		}
		return nil, nil
	},
}

func TestACallOfAnotherPackageKeepsItsErrorAsACallOfItsOwnPackageDoes(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), keptCalls, "github.com/sjawhar/envoy/internal/offsets")
}

var keptCalls = &analysis.Analyzer{
	Name:     "keptcalls",
	Doc:      "reports how each call the summary of the pass's package keeps keeps each result that can hold a refusal",
	Requires: []*analysis.Analyzer{program.Analyzer},
	Run: func(pass *analysis.Pass) (any, error) {
		result := pass.ResultOf[program.Analyzer].(*program.Result)
		for _, pkg := range result.Summary.Packages {
			if pkg.Path != pass.Pkg.Path() {
				continue
			}
			for _, fn := range pkg.Functions {
				for _, call := range fn.Calls {
					for _, kept := range pkg.KeptReads(call.Kept) {
						var needs []string
						for _, need := range kept.Needs {
							needs = append(needs, strconv.Quote(need.Form)+" #"+strconv.Itoa(need.Ordinal))
						}
						report.Reportf(pass, positionOf(pass, pkg, call.At), "kept result %d carried %t needs %s", kept.Result, kept.Carried, strings.Join(needs, ", "))
					}
				}
			}
		}
		return nil, nil
	},
}

func TestAStoredFunctionIsReached(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), program.Analyzer,
		"github.com/sjawhar/envoy/internal/hooks",
		"github.com/sjawhar/envoy/internal/rooms")
}

func TestThePathOrderMergesBranchesAndEndsAtReturn(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), program.Analyzer, "github.com/sjawhar/envoy/internal/order")
}

func TestEachEffectIsReadAtItsPlace(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), program.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/docs",
		"github.com/sjawhar/envoy/internal/dispatch/itemblocks",
		"github.com/sjawhar/envoy/internal/dispatch/api")
}

func TestWhatAPathToAnInterfaceStatementReads(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), program.Analyzer, "github.com/sjawhar/envoy/internal/queries")
}

func TestWhatTheCapabilityCensusReadsIsKeptAtItsPlace(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), program.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api/apicode",
		"github.com/sjawhar/envoy/internal/dispatch/access",
		"github.com/sjawhar/envoy/internal/refusals",
		"github.com/sjawhar/envoy/internal/gated")
}

func TestEachWayAnErrorLeavesItsFunctionIsASite(t *testing.T) {
	t.Parallel()
	for _, way := range []string{"sends", "panics"} {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			analysistest.Run(t, analysistest.TestData(), program.Analyzer, "github.com/sjawhar/envoy/internal/leaves/"+way)
		})
	}
}

func TestEachStatusWrittenAndEachErrorReturnedIsKeptWithItsOrigin(t *testing.T) {
	t.Parallel()
	for _, way := range []string{"statuses", "returns"} {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			analysistest.Run(t, analysistest.TestData(), program.Analyzer, "github.com/sjawhar/envoy/internal/"+way)
		})
	}
}

func TestEachCallOutsideTheModuleIsKeptAtItsPlace(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), outsides,
		"github.com/sjawhar/envoy/internal/outside/helpers",
		"github.com/sjawhar/envoy/internal/outside")
}

func TestEachStatementKeepsTheConstantsItsSQLMayHold(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), constantTexts, "github.com/sjawhar/envoy/internal/constants")
}

func TestAJoinedStringCollectionKeepsItsFunctionAndDeclarations(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/collections"
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/collections.go": `package collections

import (
	"slices"
	"strings"
)

const firstKind = "first"
var values = [...]string{firstKind}
var relations = []string{"second"}
var filled = []string{"before"}
var filledView = filled[:]
var copied = copy(filledView, []string{"after"})

func Kinds() []string {
	kinds := append(slices.Clone(values[:]), relations...)
	slices.Sort(kinds)
	return kinds
}

func Local() string {
	kinds := Kinds()
	kinds = append(kinds, firstKind)
	return strings.Join(kinds, ",")
}

func Parts() (string, []string) { return "label", []string{firstKind} }

func Tuple() string {
	_, kinds := Parts()
	return strings.Join(kinds, ",")
}

var joined = "'" + strings.Join(Kinds(), "', '") + "'"
`})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	var pkg *program.Package
	analyzer := &analysis.Analyzer{Name: "collections", Doc: "reads the string collection summary", Requires: []*analysis.Analyzer{program.Analyzer},
		Run: func(pass *analysis.Pass) (any, error) {
			for _, each := range pass.ResultOf[program.Analyzer].(*program.Result).Summary.Packages {
				if each.Path == path {
					pkg = each
				}
			}
			return nil, nil
		}}
	analysistest.Run(t, dir, analyzer, path)
	if pkg == nil {
		t.Fatal("the summary holds no string collection package")
	}
	var declarations, calls []string
	var selectedTuple bool
	var visit func(program.Text)
	visit = func(text program.Text) {
		if text.Kind == program.TextCall && text.Name == path+".Parts" && text.Result == 2 {
			selectedTuple = true
		}
		if text.Kind == program.TextDecl {
			declarations = append(declarations, strings.TrimPrefix(text.Name, path+"."))
		}
		if text.Kind == program.TextCall {
			calls = append(calls, strings.TrimPrefix(text.Name, path+"."))
		}
		for _, child := range text.Of {
			visit(child)
		}
	}
	for _, declared := range pkg.Declarations {
		visit(declared.Value)
	}
	for _, fn := range pkg.Texts {
		for _, returned := range fn.Returns {
			visit(returned)
		}
	}
	for _, name := range []string{"filled", "firstKind", "relations", "values"} {
		if !slices.Contains(declarations, name) {
			t.Errorf("the joined collection loses its declaration dependency %q: %q", name, declarations)
		}
	}
	if !slices.Equal(calls, []string{"Kinds", "Kinds", "Parts"}) {
		t.Errorf("the joined string collections keep calls %q, want the direct and local Kinds suppliers and the selected tuple's Parts supplier", calls)
	}
	if !slices.Contains(pkg.AssignedVars, path+".filled") {
		t.Errorf("initializer copy leaves its package collection out of AssignedVars: %q", pkg.AssignedVars)
	}
	if !selectedTuple {
		t.Fatal("a joined collection from a tuple loses its selected collection result")
	}
}

func TestCollectionProducersKeepProofFailuresAndSupplierOrigins(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/collectionproofs"
	pkg := collectionSummary(t, path, `package collectionproofs

import (
	"slices"
	"strings"
)

const title = "title"

func fill(arms []string) { arms[0] = "login" }
func parts() (string, []string) { return "label", []string{title} }
func join(arms []string) string { return strings.Join(arms, ",") }
func identity(arms []string) []string { return arms }

type T struct{}
func (T) fill(values, unused []string) { values[0] = "login" }
func (T) observe(unused, values []string) { _ = strings.Join(values, ",") }
func (T) observeTail(unused []string, values ...[]string) { _ = len(values) }
func (T) fillTail(values ...[]string) { values[0][0] = "2" }

func methodLiteralSpreadMutation() []string {
	arms := []string{title}
	T.fillTail(T{}, [][]string{arms}...)
	return arms
}

func methodLocalSpreadMutation() []string {
	arms := []string{title}
	groups := [][]string{arms}
	T.fillTail(T{}, groups...)
	return arms
}

func methodLiteralSpreadReadonly() []string {
	arms := []string{title}
	T.observeTail(T{}, nil, [][]string{arms}...)
	return arms
}

func methodLocalSpreadReadonly() []string {
	arms := []string{title}
	groups := [][]string{arms}
	T.observeTail(T{}, nil, groups...)
	return arms
}

func methodClonedSpreadMutation() []string {
	arms := []string{title}
	groups := [][]string{slices.Clone(arms)}
	T.fillTail(T{}, groups...)
	return arms
}

func methodMutated() string {
	arms := []string{title}
	T.fill(T{}, arms, nil)
	return join(arms)
}

func methodReadonly() string {
	arms := []string{title}
	T.observe(T{}, nil, arms)
	return join(arms)
}

func methodReadonlyTail() string {
	arms := []string{title}
	T.observeTail(T{}, nil, arms, arms)
	return join(arms)
}

func mutated() string {
	arms := []string{title}
	fill(arms)
	return join(arms)
}

func tuple() string {
	_, arms := parts()
	return join(arms)
}

func collectionResult() []string {
	arms := []string{title}
	fill(arms)
	return identity(arms)
}

func pointerFill(arms []string) {
	var view = (*[1]string)(arms)
	view[0] = "login"
}

func pointerHelper() []string {
	arms := []string{title}
	pointerFill(arms)
	return arms
}

func pointerLocal() []string {
	arms := []string{title}
	var view = (*[1]string)(arms)
	view[0] = "login"
	return arms
}

func appended() []string {
	arms := []string{title}
	view := append(arms[:0], title)
	fill(view)
	return arms
}

func cloned() []string {
	arms := []string{title}
	view := slices.Clone(arms)
	fill(view)
	return arms
}

func observed(arms []string) string {
	if slices.Contains(arms, title) { return title }
	return ""
}

func readonly() string {
	arms := []string{title}
	_ = observed(arms)
	return join(arms)
}

func opaque(arms []string) string { return join(arms) }

func quote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

func QuoteLiterals(values []string) string {
	quoted := make([]string, len(values))
	for index, value := range values { quoted[index] = quote(value) }
	return strings.Join(quoted, ",")
}

func quoted() string {
	arms := []string{title}
	return QuoteLiterals(arms)
}

func targetArms(excludeKinds []string) []string {
	arms := []string{title}
	if slices.Contains(excludeKinds, "login") { arms = append(arms, "other") }
	return arms
}

func excluded(excludeKinds []string) string {
	arms := targetArms(excludeKinds)
	arms = append(arms, targetArms(excludeKinds)...)
	return join(arms)
}
`)
	functions := map[string]program.TextFunc{}
	for _, fn := range pkg.Texts {
		functions[strings.TrimPrefix(fn.Name, path+".")] = fn
	}
	for _, row := range []struct {
		name, supplier string
		hard           bool
	}{
		{"mutated", "fill", true},
		{"methodMutated", "T.fill", true},
		{"methodReadonly", "join", false},
		{"methodReadonlyTail", "join", false},
		{"methodLiteralSpreadMutation", "T.fillTail", true},
		{"methodLocalSpreadMutation", "T.fillTail", true},
		{"methodLiteralSpreadReadonly", "", false},
		{"methodLocalSpreadReadonly", "", false},
		{"methodClonedSpreadMutation", "", false},
		{"tuple", "parts", false},
		{"collectionResult", "fill", true},
		{"pointerHelper", "pointerFill", true},
		{"pointerLocal", "", true},
		{"appended", "fill", true},
		{"cloned", "", false},
		{"readonly", "join", false},
		{"opaque", "join", false},
		{"quoted", "QuoteLiterals", false},
		{"excluded", "targetArms", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			fn, found := functions[row.name]
			if !found || len(fn.Returns) == 0 {
				t.Fatalf("%s has no returned text summary", row.name)
			}
			var hard, origin bool
			var visit func(program.Text)
			visit = func(text program.Text) {
				hard = hard || text.Unpinned
				origin = origin || text.Kind == program.TextCall && text.Name == path+"."+row.supplier
				for _, child := range text.Of {
					visit(child)
				}
			}
			for _, returned := range fn.Returns {
				visit(returned)
			}
			if hard != row.hard {
				t.Errorf("%s keeps hard failure %t, want %t: %#v", row.name, hard, row.hard, fn.Returns)
			}
			if row.supplier != "" && !origin {
				t.Errorf("%s drops supplier %s: %#v", row.name, row.supplier, fn.Returns)
			}
		})
	}
	t.Run("opaque parameter", func(t *testing.T) {
		returned := functions["opaque"].Returns
		if len(returned) != 1 || returned[0].Kind != program.TextCall || len(returned[0].Of) != 1 {
			t.Fatalf("opaque does not retain its joining call and actual: %#v", returned)
		}
		actual := returned[0].Of[0]
		if actual.Kind != program.TextParam || actual.Value != 0 || actual.Unpinned {
			t.Errorf("the read-only runtime collection is not ordinary parameter 0: %#v", actual)
		}
	})
}

func TestPackageCollectionInitializersKeepSuppliersAndEscapedStorage(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/collectioninitializers"
	pkg := collectionSummary(t, path, `package collectioninitializers

import "slices"

type kinds []string
const title = "title"
func parts() (string, []string) { return "label", []string{title} }
func onlyParts() (bool, []string) { return true, []string{title} }
var _, tupleValues = parts()
var _, onlyValues = onlyParts()

var appendedValues = [...]string{title}
var appendedView = append(appendedValues[:0], title)
var _ = copy(appendedView, []string{"login"})

var appendOnlyValues = [...]string{title}
var appendOnlyView = append(appendOnlyValues[:0], "login")

var clippedValues = [...]string{title}
var clippedAddress = &slices.Clip(clippedValues[:])[0]
var convertedValues = [...]string{title}
var convertedAddress = &kinds(convertedValues[:])[0]
var localValues = [...]string{title}
var localChange = func() bool {
	p := &slices.Clip(localValues[:])[0]
	change(p)
	return true
}()
var localClippedValues = [...]string{title}
var localClippedChange = func() bool {
	view := slices.Clip(localClippedValues[:])
	p := &view[0]
	change(p)
	return true
}()
var localConvertedValues = [...]string{title}
var localConvertedChange = func() bool {
	var view = kinds(localConvertedValues[:])
	p := &view[0]
	change(p)
	return true
}()
var localClonedValues = [...]string{title}
var localClonedChange = func() bool {
	view := slices.Clone(localClonedValues[:])
	p := &view[0]
	change(p)
	return true
}()

var functionClippedValues = [...]string{title}
var functionConvertedValues = [...]string{title}
var functionClonedValues = [...]string{title}
func changeViews() {
	change(&slices.Clip(functionClippedValues[:])[0])
	change(&kinds(functionConvertedValues[:])[0])
	change(&slices.Clone(functionClonedValues[:])[0])
}

var functionLocalClippedValues = [...]string{title}
var functionLocalConvertedValues = [...]string{title}
var functionLocalClonedValues = [...]string{title}
func changeLocalViews() {
	clipped := slices.Clip(functionLocalClippedValues[:])
	change(&clipped[0])
	converted := kinds(functionLocalConvertedValues[:])
	change(&converted[0])
	cloned := slices.Clone(functionLocalClonedValues[:])
	change(&cloned[0])
}

var storedClippedValues = [...]string{title}
var storedConvertedValues = [...]string{title}
var storedDereferencedValues = [...]string{title}
var storedClonedValues = [...]string{title}
var boundClippedValues = [...]string{title}
var boundConvertedValues = [...]string{title}
func init() {
	clipped := slices.Clip(storedClippedValues[:])
	clipped[0] = "2"
	var converted = kinds(storedConvertedValues[:])
	converted[0] = "2"
	dereferenced := (*[1]string)(storedDereferencedValues[:])
	*dereferenced = [1]string{"2"}
	cloned := slices.Clone(storedClonedValues[:])
	cloned[0] = "2"
	boundClipped := slices.Clip(boundClippedValues[:])
	boundConverted := kinds(boundConvertedValues[:])
	_, _ = boundClipped, boundConverted
}

var clonedValues = [...]string{title}
var clonedView = slices.Clone(clonedValues[:])
var _ = copy(clonedView, []string{"login"})
var clonedAddressValues = [...]string{title}
var clonedAddress = &slices.Clone(clonedAddressValues[:])[0]

func change(p *string) { *p = "login" }
func changeGlobals() {
	change(clippedAddress)
	change(convertedAddress)
	change(clonedAddress)
}
`)
	for _, row := range []struct {
		name, supplier string
		hard           bool
	}{
		{"tupleValues", "parts", false},
		{"onlyValues", "onlyParts", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			index := slices.IndexFunc(pkg.Declarations, func(declared program.TextDeclaration) bool { return declared.Name == path+"."+row.name })
			if index < 0 {
				t.Fatalf("the package keeps no declaration of %s", row.name)
			}
			value := pkg.Declarations[index].Value
			var hard, origin bool
			var visit func(program.Text)
			visit = func(text program.Text) {
				hard = hard || text.Unpinned
				origin = origin || text.Kind == program.TextCall && text.Name == path+"."+row.supplier
				for _, child := range text.Of {
					visit(child)
				}
			}
			visit(value)
			if hard != row.hard || !origin {
				t.Errorf("%s keeps hard failure %t and supplier %s %t, want hard %t and the supplier: %#v",
					row.name, hard, row.supplier, origin, row.hard, value)
			}
		})
	}
	for _, name := range []string{"appendedValues", "appendedView", "appendOnlyValues", "clippedValues", "convertedValues", "localValues",
		"localClippedValues", "localConvertedValues", "functionClippedValues", "functionConvertedValues",
		"functionLocalClippedValues", "functionLocalConvertedValues", "storedClippedValues", "storedConvertedValues", "storedDereferencedValues", "clonedView"} {
		t.Run(name+" assigned", func(t *testing.T) {
			if !slices.Contains(pkg.AssignedVars, path+"."+name) {
				t.Errorf("initializer mutation or address escape omits %s: %q", name, pkg.AssignedVars)
			}
		})
	}
	for _, name := range []string{"clonedValues", "clonedAddressValues", "localClonedValues", "functionClonedValues", "functionLocalClonedValues",
		"storedClonedValues", "boundClippedValues", "boundConvertedValues"} {
		t.Run(name+" independent", func(t *testing.T) {
			if slices.Contains(pkg.AssignedVars, path+"."+name) {
				t.Errorf("independent clone mutation or a bound-only view marks %s assigned: %q", name, pkg.AssignedVars)
			}
		})
	}
}

func TestTextCallsBindDeclarationSlotsAndLexicalInputs(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/textbindings"
	pkg := collectionSummary(t, path, `package textbindings

import (
	"context"
	"strconv"
	"strings"
)

type T struct{}
type query struct{}
func (query) Exec(context.Context, string) {}
var limit = 1
func assignLimit() { limit = 2 }
func helperSQL() string { return "select 1" }
func parts() (string, []string) { return "label", []string{"title"} }
func methodArgs() (T, string) { return T{}, helperSQL() }
func ReadOuter(statement string) {}
func ReadCollections(arms []string) {}
func (T) inner(statement string) string { return statement }
func scalar(parts ...string) string { return strings.Join(parts, "") }
func joined(groups ...[]string) string { return strings.Join(groups[0], ",") }
func collections(parts ...[]string) []string { return parts[0] }
func contextValue() context.Context { return context.Background() }
func runtimeValue() T { return T{} }
func mixed(context.Context, T, any, string) string { return "" }
func nontextCall() string { return mixed(contextValue(), runtimeValue(), helperSQL(), helperSQL()) }

func supplyIIFE() {
	func() {
		statement := helperSQL()
		ReadOuter(statement)
	}()
}
func namedOuterInput(statement string) {
	func() { ReadOuter(statement) }()
}
func literalFormal(statement string) {
	func(statement string) { ReadOuter(statement) }("select 1")
}
func supplyCollections() {
	_, arms := parts()
	func() { ReadCollections(arms) }()
}
func methodCall() string { return T.inner(T{}, helperSQL()) }
func forwardedMethodCall() string { return T.inner(methodArgs()) }
func literalSpreadCall() string { return joined([][]string{{helperSQL()}}...) }
func localSpreadCall() string {
	groups := [][]string{{helperSQL()}}
	return joined(groups...)
}
func scalarCall() string { return scalar("select ", helperSQL()) }
func emptyTail() string { return scalar() }
func spreadCall(arms []string) string { return scalar(arms...) }
func collectionCall() []string {
	first := []string{"title"}
	second := []string{"login"}
	return collections(first, second)
}
func spreadCollections(arms ...[]string) []string { return collections(arms...) }
func ReadLimit(n int) {
	func() { query{}.Exec(context.Background(), "select " + strconv.Itoa(n)) }()
}
func supplyLimit() { ReadLimit(limit) }
`)
	functions := map[string]program.TextFunc{}
	for _, fn := range pkg.Texts {
		functions[strings.TrimPrefix(fn.Name, path+".")] = fn
	}
	call := func(t *testing.T, owner, callee string) program.Text {
		t.Helper()
		for _, each := range functions[owner].Calls {
			if each.Name == path+"."+callee {
				return each
			}
		}
		t.Fatalf("%s keeps no call of %s: %#v", owner, callee, functions[owner].Calls)
		return program.Text{}
	}
	for _, row := range []struct {
		owner, callee, supplier string
		hard                    bool
	}{
		{"supplyIIFE", "ReadOuter", "helperSQL", false},
		{"supplyCollections", "ReadCollections", "parts", false},
		{"methodCall", "T.inner", "helperSQL", false},
		{"forwardedMethodCall", "T.inner", "methodArgs", false},
		{"literalSpreadCall", "joined", "helperSQL", false},
		{"localSpreadCall", "joined", "helperSQL", false},
		{"scalarCall", "scalar", "helperSQL", false},
	} {
		t.Run(row.owner, func(t *testing.T) {
			each := call(t, row.owner, row.callee)
			if len(each.Of) != 1 {
				t.Fatalf("the declaration's sole formal has %d actual slots: %#v", len(each.Of), each)
			}
			hard, supplier := false, false
			var visit func(program.Text)
			visit = func(text program.Text) {
				hard = hard || text.Unpinned
				supplier = supplier || text.Kind == program.TextCall && text.Name == path+"."+row.supplier
				for _, child := range text.Of {
					visit(child)
				}
			}
			visit(each.Of[0])
			if hard != row.hard || !supplier {
				t.Errorf("formal 0 keeps hard failure %t and supplier %t, want %t and true: %#v", hard, supplier, row.hard, each.Of[0])
			}
		})
	}
	t.Run("forwarded method selects only the nonreceiver result", func(t *testing.T) {
		each := call(t, "forwardedMethodCall", "T.inner")
		if len(each.Of) != 1 || each.Of[0].Kind != program.TextCall || each.Of[0].Name != path+".methodArgs" || each.Of[0].Result != 2 {
			t.Errorf("the method formal loses tuple result 2: %#v", each)
		}
	})
	for _, row := range []struct{ owner, callee string }{
		{"namedOuterInput", "ReadOuter"},
		{"spreadCall", "scalar"},
		{"spreadCollections", "collections"},
	} {
		t.Run(row.owner, func(t *testing.T) {
			each := call(t, row.owner, row.callee)
			if len(each.Of) != 1 || each.Of[0].Kind != program.TextParam || each.Of[0].Value != 0 || each.Of[0].Unpinned {
				t.Errorf("the named owner's input is not ordinary formal 0: %#v", each)
			}
		})
	}
	t.Run("literal formal stays opaque", func(t *testing.T) {
		each := call(t, "literalFormal", "ReadOuter")
		if len(each.Of) != 1 || each.Of[0].Kind != program.TextOther || each.Of[0].Unpinned {
			t.Errorf("the literal's formal binds to the named owner or fails hard: %#v", each)
		}
	})
	for _, row := range []struct {
		owner, callee string
		elements      int
	}{
		{"scalarCall", "scalar", 2},
		{"emptyTail", "scalar", 0},
		{"collectionCall", "collections", 2},
	} {
		t.Run(row.owner+" tail", func(t *testing.T) {
			each := call(t, row.owner, row.callee)
			if len(each.Of) != 1 || each.Of[0].Kind != program.TextDeps || len(each.Of[0].Of) != row.elements {
				t.Errorf("the variadic formal loses its %d elements: %#v", row.elements, each)
			}
		})
	}
	t.Run("captured integer", func(t *testing.T) {
		hasParam := false
		var visit func(program.Text)
		visit = func(text program.Text) {
			hasParam = hasParam || text.Kind == program.TextParam && text.Value == 0
			for _, each := range text.Of {
				visit(each)
			}
		}
		for _, text := range functions["ReadLimit"].PinSent {
			visit(text)
		}
		each := call(t, "supplyLimit", "ReadLimit")
		if !hasParam || len(each.Of) != 1 || each.Of[0].Kind != program.TextDecl || each.Of[0].Name != path+".limit" ||
			!slices.Contains(pkg.AssignedVars, path+".limit") {
			t.Errorf("the integer capture loses its caller or assigned declaration: capture %#v, call %#v, assigned %q",
				functions["ReadLimit"].PinSent, each, pkg.AssignedVars)
		}
	})
	t.Run("nontext operands stay opaque", func(t *testing.T) {
		each := call(t, "nontextCall", "mixed")
		if len(each.Of) != 4 {
			t.Fatalf("mixed loses declaration slots: %#v", each)
		}
		for _, index := range []int{0, 1} {
			if each.Of[index].Kind != program.TextOther || each.Of[index].Unpinned {
				t.Errorf("runtime operand %d becomes a module supplier or hard failure: %#v", index, each.Of[index])
			}
		}
		for _, index := range []int{2, 3} {
			if each.Of[index].Kind != program.TextCall || each.Of[index].Name != path+".helperSQL" {
				t.Errorf("text operand %d loses its supplier: %#v", index, each.Of[index])
			}
		}
	})
	t.Run("opaque external results retain inputs", func(t *testing.T) {
		pkg := collectionSummary(t, path, `package textbindings

import "strings"

func wrap(value string) string { return strings.ToUpper(value) }
func literal() string { return strings.ToUpper("delete from rows") }
func method(value string) string {
	return (*strings.Replacer).Replace(strings.NewReplacer("x", "y"), value)
}
func arguments() (string, string) { return "for update", "" }
func forwarded() string { return strings.TrimPrefix(arguments()) }
func genericHelper(value string) string { return value }
func pick[T ~string](value T) T { return T(genericHelper(string(value))) }
func hard() string { return strings.ToUpper(pick("select 1")) }
`)
		functions := map[string]program.TextFunc{}
		for _, fn := range pkg.Texts {
			functions[strings.TrimPrefix(fn.Name, path+".")] = fn
		}
		for _, row := range []struct {
			owner, call string
			kind        program.TextKind
			name        string
		}{
			{"wrap", "strings.ToUpper", program.TextParam, ""},
			{"literal", "strings.ToUpper", program.TextConst, "delete from rows"},
			{"method", "(*strings.Replacer).Replace", program.TextParam, ""},
		} {
			t.Run(row.owner, func(t *testing.T) {
				returns := functions[row.owner].Returns
				if len(returns) != 1 || returns[0].Kind != program.TextOther || returns[0].Name != "the call "+row.call || returns[0].Unpinned {
					t.Fatalf("opaque result loses its ordinary call identity: %#v", returns)
				}
				if len(returns[0].Of) != 1 {
					t.Fatalf("opaque result loses its sole nonreceiver input: %#v", returns[0])
				}
				input := returns[0].Of[0]
				if input.Kind != row.kind || input.Name != row.name || input.Value != 0 || input.Unpinned {
					t.Errorf("opaque result loses its represented input: %#v", input)
				}
			})
		}
		returns := functions["forwarded"].Returns
		if len(returns) != 1 || returns[0].Kind != program.TextOther || returns[0].Unpinned || len(returns[0].Of) != 2 {
			t.Fatalf("opaque result loses forwarded declaration slots: %#v", returns)
		}
		for index, input := range returns[0].Of {
			if input.Kind != program.TextCall || input.Name != path+".arguments" || input.Result != index+1 || input.Unpinned {
				t.Errorf("opaque input %d loses its selected supplier: %#v", index, input)
			}
		}
		returns = functions["hard"].Returns
		if len(returns) != 1 || returns[0].Kind != program.TextOther || returns[0].Unpinned {
			t.Fatalf("an opaque call changes its own proof status: %#v", returns)
		}
		hard, supplier := false, false
		var visit func(program.Text)
		visit = func(text program.Text) {
			hard = hard || text.Unpinned
			supplier = supplier || text.Kind == program.TextCall && text.Name == path+".pick"
			for _, input := range text.Of {
				visit(input)
			}
		}
		visit(returns[0])
		if !hard || !supplier {
			t.Errorf("opaque result drops hard input proof %t or supplier %t: %#v", hard, supplier, returns)
		}
	})
	t.Run("cmp alternatives retain dependency proof", func(t *testing.T) {
		const source = `package textbindings

import (
	"cmp"
	"strings"
)

const statement = "select 1"
func helperSQL() string { return "select 2" }
func fill(values []string) { values[0] = "select 3" }
func joined(values []string) string { return strings.Join(values, ",") }
func choice() string { return cmp.Or("", statement, helperSQL()) }
func scalarPair() (string, string) { return statement, helperSQL() }
func forwardedChoice() string { return cmp.Or(scalarPair()) }
func spreadChoice() string { return cmp.Or([]string{statement, helperSQL()}...) }
func emptyChoice() string { return cmp.Or[string]() }
func genericHelperSQL(value string) string { return value }
func pick[T ~string](value T) T { return T(genericHelperSQL(string(value))) }
func primaryCall() string { return pick("select 1") }
func primaryChoice() string { return cmp.Or(pick("select 1"), "select 1") }
func integer() int { return 1 }
func collection() []string { return []string{statement} }
func stringCall() string { return helperSQL() }
func integerCall() int { return integer() }
func collectionCall() []string { return collection() }
func hardChoice() string {
	values := []string{statement}
	fill(values)
	return cmp.Or("", joined(values))
}
`
		var originalDeclaration, originalHelper string
		for _, row := range []struct{ name, before, after string }{
			{"original", "", ""},
			{"declaration edit", `statement = "select 1"`, `statement = "select 10"`},
			{"helper edit", `return "select 2"`, `return "select 20"`},
		} {
			t.Run(row.name, func(t *testing.T) {
				changed := source
				if row.before != "" {
					changed = strings.Replace(source, row.before, row.after, 1)
				}
				pkg := collectionSummary(t, path, changed)
				functions := map[string]program.TextFunc{}
				for _, fn := range pkg.Texts {
					functions[strings.TrimPrefix(fn.Name, path+".")] = fn
				}
				declaration := ""
				for _, declared := range pkg.Declarations {
					if declared.Name == path+".statement" {
						declaration = declared.Code
					}
				}
				if declaration == "" || functions["helperSQL"].Code == "" {
					t.Fatal("cmp.Or alternatives have no dependency code")
				}
				switch row.name {
				case "original":
					originalDeclaration, originalHelper = declaration, functions["helperSQL"].Code
				case "declaration edit":
					if declaration == originalDeclaration {
						t.Error("the declaration edit leaves its dependency code unchanged")
					}
				case "helper edit":
					if functions["helperSQL"].Code == originalHelper {
						t.Error("the helper edit leaves its dependency code unchanged")
					}
				}
				for _, name := range []string{"choice", "forwardedChoice", "spreadChoice", "hardChoice"} {
					returns := functions[name].Returns
					if len(returns) != 1 || returns[0].Kind != program.TextAll {
						t.Fatalf("%s loses cmp.Or alternatives: %#v", name, returns)
					}
					if name == "choice" && (len(returns[0].Of) != 3 || returns[0].Of[0].Kind != program.TextConst || returns[0].Of[0].Name != "") {
						t.Errorf("cmp.Or loses its zero constant alternative: %#v", returns[0])
					}
					declaration, supplier, hard, mutator := false, false, false, false
					var visit func(program.Text)
					visit = func(text program.Text) {
						hard = hard || text.Unpinned
						declaration = declaration || text.Kind == program.TextDecl && text.Name == path+".statement"
						supplier = supplier || text.Kind == program.TextCall && text.Name == path+".helperSQL"
						mutator = mutator || text.Kind == program.TextCall && text.Name == path+".fill"
						if text.Kind == program.TextCall && text.Name == path+".scalarPair" {
							if text.Result != 1 && text.Result != 2 {
								t.Fatalf("cmp.Or loses the forwarded tuple selector: %#v", text)
							}
							for _, returned := range functions["scalarPair"].Results[text.Result-1] {
								visit(returned)
							}
						}
						for _, each := range text.Of {
							visit(each)
						}
					}
					visit(returns[0])
					if name == "hardChoice" {
						if !hard || !mutator {
							t.Errorf("cmp.Or drops hard mutated-actual proof %t or mutator %t", hard, mutator)
						}
					} else if !declaration || !supplier || hard {
						t.Errorf("%s loses declaration %t, helper %t, or adds hard failure %t", name, declaration, supplier, hard)
					}
				}
				for _, name := range []string{"primaryCall", "primaryChoice"} {
					returns := functions[name].Returns
					if len(returns) != 1 {
						t.Fatalf("%s has no primary result: %#v", name, returns)
					}
					hard, supplier := false, false
					var visit func(program.Text)
					visit = func(text program.Text) {
						hard = hard || text.Unpinned
						supplier = supplier || text.Kind == program.TextCall && text.Name == path+".pick" && text.Result == 0
						for _, input := range text.Of {
							visit(input)
						}
					}
					visit(returns[0])
					if !hard || !supplier {
						t.Errorf("%s drops missing-primary proof %t or supplier %t: %#v", name, hard, supplier, returns)
					}
				}
				pick := functions["pick"]
				if len(pick.Returns) != 0 || !slices.ContainsFunc(pick.Calls, func(text program.Text) bool {
					return text.Kind == program.TextCall && text.Name == path+".genericHelperSQL"
				}) {
					t.Errorf("generic declaration loses its unsupported primary or known helper: %#v", pick)
				}
				for _, row := range []struct{ owner, supplier string }{
					{"stringCall", "helperSQL"}, {"integerCall", "integer"}, {"collectionCall", "collection"},
				} {
					returns := functions[row.owner].Returns
					if len(returns) != 1 || returns[0].Kind != program.TextCall || returns[0].Name != path+"."+row.supplier ||
						returns[0].Result != 0 || returns[0].Unpinned {
						t.Errorf("%s loses its supported primary supplier: %#v", row.owner, returns)
					}
				}
				returns := functions["emptyChoice"].Returns
				if len(returns) != 1 || returns[0].Kind != program.TextConst || returns[0].Name != "" || returns[0].Unpinned {
					t.Errorf("empty cmp.Or loses its zero result: %#v", returns)
				}
			})
		}
	})
}

func TestCollectionProducerBoundsRecursiveMutatorArguments(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/collectionexpansion"
	pkg := collectionSummary(t, path, `package collectionexpansion

import "strings"

func fill(values ...[]string) { values[0][0] = "login" }
func expanded() string {
	a, b, c, d := []string{"a"}, []string{"b"}, []string{"c"}, []string{"d"}
	e, f, g, h := []string{"e"}, []string{"f"}, []string{"g"}, []string{"h"}
	i, j, k, l := []string{"i"}, []string{"j"}, []string{"k"}, []string{"l"}
	fill(a, b, c, d, e, f, g, h, i, j, k, l)
	return strings.Join(a, ",")
}
`)
	index := slices.IndexFunc(pkg.Texts, func(fn program.TextFunc) bool { return fn.Name == path+".expanded" })
	if index < 0 {
		t.Fatal("expanded has no text summary")
	}
	visited, hard, supplier := 0, false, false
	var visit func(program.Text)
	visit = func(text program.Text) {
		visited++
		if visited > 4096 {
			t.Fatal("the producer expands a mutator's argument permutations")
		}
		hard = hard || text.Unpinned
		supplier = supplier || text.Kind == program.TextCall && text.Name == path+".fill"
		for _, each := range text.Of {
			visit(each)
		}
	}
	for _, text := range pkg.Texts[index].Returns {
		visit(text)
	}
	if !hard || !supplier {
		t.Errorf("bounded producer loses hard failure %t or supplier %t: %#v", hard, supplier, pkg.Texts[index].Returns)
	}
}

func TestTextProducerBoundKeepsHardFailureAndSupplier(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/textbound"
	source := "package textbound\nfunc helperSQL() string { return \"select 1\" }\nfunc bounded() string {\nv0 := helperSQL()\n"
	for index := 1; index <= 16; index++ {
		before := "v" + strconv.Itoa(index-1)
		source += "v" + strconv.Itoa(index) + " := " + before + " + " + before + "\n"
	}
	source += "return v16\n}\n"
	source += "func seed() (string, string) { return \"select 1\", \"select 2\" }\n"
	source += "func pair(a, b string) (string, string) { return a, b }\n"
	nested := "seed()"
	for range 16 {
		nested = "pair(" + nested + ")"
	}
	source += "func tupleBounded() string { first, _ := " + nested + "; return first }\n"
	pkg := collectionSummary(t, path, source)
	for _, row := range []struct{ name, supplier string }{{"bounded", "helperSQL"}, {"tupleBounded", "seed"}} {
		t.Run(row.name, func(t *testing.T) {
			index := slices.IndexFunc(pkg.Texts, func(fn program.TextFunc) bool { return fn.Name == path+"."+row.name })
			if index < 0 {
				t.Fatal("bounded function has no summary")
			}
			hard, supplier, visited := false, false, 0
			var visit func(program.Text)
			visit = func(text program.Text) {
				visited++
				if visited > 1<<16 {
					t.Fatal("the producer expands beyond its summary traversal bound")
				}
				hard = hard || text.Unpinned
				supplier = supplier || text.Kind == program.TextCall && text.Name == path+"."+row.supplier
				for _, each := range text.Of {
					visit(each)
				}
			}
			for _, text := range pkg.Texts[index].Returns {
				visit(text)
			}
			if !hard || !supplier {
				t.Errorf("exhausted producer loses hard failure %t or known supplier %t", hard, supplier)
			}
		})
	}
}

func TestSelectedTextResultsKeepTheirOwnDependencies(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/textresults"
	pkg := collectionSummary(t, path, `package textresults

import "sync/atomic"

const first = "title"
const second = "guard"
const third = "facts"
var version atomic.Int64
func Version() int { return int(version.Load()) }
func fill(values []string) { values[0] = "login" }
func parts(branch bool) (rules []string, guard, facts string) {
	guard = second
	facts = third
	if branch { return []string{first}, guard, facts }
	rules = []string{first}
	return
}
func mutated() ([]string, string) {
	values := []string{first}
	fill(values)
	return values, second
}
func missing() ([]string, string)
func helperSQL() string { return "select 1" }
func genericPair[T ~string](value T) (string, T) { return "label", value }
var _, genericStatement = genericPair(helperSQL())
func genericLocal() string {
	_, statement := genericPair(helperSQL())
	return statement
}
var rules, guard, facts = parts(true)
var changed, unchanged = mutated()
var unknown, other = missing()
func local() (string, []string) {
	_, value := mutated()
	selected, _, _ := parts(false)
	return value, selected
}
`)
	functions := map[string]program.TextFunc{}
	declarations := map[string]program.TextDeclaration{}
	for _, fn := range pkg.Texts {
		functions[strings.TrimPrefix(fn.Name, path+".")] = fn
	}
	for _, declared := range pkg.Declarations {
		declarations[strings.TrimPrefix(declared.Name, path+".")] = declared
	}
	for _, row := range []struct {
		name, supplier string
		result         int
	}{
		{"rules", "parts", 1}, {"guard", "parts", 2}, {"facts", "parts", 3},
		{"changed", "mutated", 1}, {"unchanged", "mutated", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			text := declarations[row.name].Value
			if text.Kind != program.TextCall || text.Name != path+"."+row.supplier || text.Result != row.result || text.Unpinned {
				t.Errorf("selected result loses declaration slot %d and supplier %s: %#v", row.result, row.supplier, text)
			}
		})
	}
	for _, row := range []struct {
		slot int
		name string
	}{
		{0, "first"}, {1, "second"}, {2, "third"},
	} {
		t.Run(row.name+" dependency", func(t *testing.T) {
			fn := functions["parts"]
			if len(fn.Results) != 3 || len(fn.Results[row.slot]) != 2 {
				t.Fatalf("parts loses its result alternatives: %#v", fn.Results)
			}
			found, wrong := false, false
			var visit func(program.Text)
			visit = func(text program.Text) {
				if text.Kind == program.TextDecl {
					found = found || text.Name == path+"."+row.name
					wrong = wrong || text.Name != path+"."+row.name
				}
				for _, each := range text.Of {
					visit(each)
				}
			}
			for _, text := range fn.Results[row.slot] {
				visit(text)
			}
			if !found || wrong || len(fn.Results[row.slot][0].When) == 0 {
				t.Errorf("selected slot mixes dependencies or loses its branch: %#v", fn.Results[row.slot])
			}
		})
	}
	t.Run("mutation stays in selected collection", func(t *testing.T) {
		fn := functions["mutated"]
		hard, supplier, scalarHard := false, false, false
		var visit func(program.Text)
		visit = func(text program.Text) {
			hard = hard || text.Unpinned
			supplier = supplier || text.Kind == program.TextCall && text.Name == path+".fill"
			for _, each := range text.Of {
				visit(each)
			}
		}
		if len(fn.Results) != 2 {
			t.Fatalf("mutated loses selected results: %#v", fn.Results)
		}
		for _, text := range fn.Results[0] {
			visit(text)
		}
		for _, text := range fn.Results[1] {
			scalarHard = scalarHard || text.Unpinned
		}
		if !hard || !supplier || scalarHard {
			t.Errorf("selected mutation loses hard failure %t, supplier %t, or contaminates scalar %t: %#v", hard, supplier, scalarHard, fn.Results)
		}
	})
	t.Run("unknown tuple fails hard", func(t *testing.T) {
		text := declarations["unknown"].Value
		if !text.Unpinned || len(text.Of) != 1 || text.Of[0].Kind != program.TextCall || text.Of[0].Name != path+".missing" {
			t.Errorf("bodyless tuple becomes an opaque or empty result: %#v", text)
		}
	})
	for _, name := range []string{"genericStatement", "genericLocal"} {
		t.Run(name+" missing generic result fails hard", func(t *testing.T) {
			texts := functions[name].Returns
			if name == "genericStatement" {
				texts = []program.Text{declarations[name].Value}
			}
			hard, selected, supplier := false, false, false
			var visit func(program.Text)
			visit = func(text program.Text) {
				hard = hard || text.Unpinned
				selected = selected || text.Kind == program.TextCall && text.Name == path+".genericPair" && text.Result == 2
				supplier = supplier || text.Kind == program.TextCall && text.Name == path+".helperSQL"
				for _, each := range text.Of {
					visit(each)
				}
			}
			for _, text := range texts {
				visit(text)
			}
			if !hard || !selected || !supplier {
				t.Errorf("selected concrete generic result loses hard failure %t, slot %t, or supplier %t: %#v", hard, selected, supplier, texts)
			}
		})
	}
	t.Run("integer return retained", func(t *testing.T) {
		if fn, ok := functions["Version"]; !ok || len(fn.Returns) != 1 || fn.Returns[0].Unpinned {
			t.Errorf("supported integer return loses its runtime summary: %#v", fn)
		}
	})
	t.Run("local tuple scalar and collection", func(t *testing.T) {
		fn := functions["local"]
		if len(fn.Results) != 2 {
			t.Fatalf("local tuple has no result slots: %#v", fn)
		}
		selected := map[string]int{}
		var visit func(program.Text)
		visit = func(text program.Text) {
			if text.Kind == program.TextCall {
				selected[text.Name] = text.Result
			}
			for _, each := range text.Of {
				visit(each)
			}
		}
		for _, texts := range fn.Results {
			for _, text := range texts {
				visit(text)
			}
		}
		if selected[path+".mutated"] != 2 || selected[path+".parts"] != 1 {
			t.Errorf("local tuple binds the wrong selected result: %v", selected)
		}
	})
}

func collectionSummary(t *testing.T, path, source string) *program.Package {
	t.Helper()
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/collections.go": source})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	var pkg *program.Package
	analyzer := &analysis.Analyzer{Name: "collectionsummary", Doc: "reads collection producer dependencies", Requires: []*analysis.Analyzer{program.Analyzer},
		Run: func(pass *analysis.Pass) (any, error) {
			for _, each := range pass.ResultOf[program.Analyzer].(*program.Result).Summary.Packages {
				if each.Path == path {
					pkg = each
				}
			}
			return nil, nil
		}}
	analysistest.Run(t, dir, analyzer, path)
	if pkg == nil {
		t.Fatal("the analyzer produced no collection package summary")
	}
	return pkg
}

func TestEachFieldAndMapATextTakesIsKept(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), fieldTexts, "github.com/sjawhar/envoy/internal/fields")
}

func TestPromotedStringFieldsKeepDeclaringIdentityAndStores(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/promotedfields"
	pkg := collectionSummary(t, path, `package promotedfields
type state struct { zero, text, stored, addressed, explicitStored string }
type middle struct { *state }
type server struct { middle }
var first = server{middle{&state{text: "select 1"}}}
var second = server{}
func zero(s *server) string { return s.zero }
func text(s *server) string { return s.text }
func stored(s *server) string { return s.stored }
func explicitZero(s *server) string { return s.middle.state.zero }
func explicitText(s *server) string { return s.state.text }
func change(s *server) { s.stored = "select 2" }
func address(s *server) *string { return &s.addressed }
func explicitChange(s *server) { s.state.explicitStored = "select 3" }
`)
	for _, row := range []struct{ function, field string }{
		{"zero", "zero"}, {"text", "text"}, {"stored", "stored"}, {"explicitZero", "zero"}, {"explicitText", "text"},
	} {
		index := slices.IndexFunc(pkg.Texts, func(fn program.TextFunc) bool { return fn.Name == path+"."+row.function })
		if index < 0 || len(pkg.Texts[index].Returns) != 1 {
			t.Errorf("field reader %s has no result summary", row.function)
			continue
		}
		returned := pkg.Texts[index].Returns[0]
		if returned.Kind != program.TextField || returned.Name != path+".state."+row.field {
			t.Errorf("promoted or explicit field does not keep its declaring identity: %#v", returned)
		}
	}
	if !slices.Contains(pkg.FieldStores, path+".state.stored") || slices.Contains(pkg.FieldStores, path+".server.stored") {
		t.Errorf("promoted store does not use the declaration's field identity: %q", pkg.FieldStores)
	}
	for _, field := range []string{"addressed", "explicitStored"} {
		if !slices.Contains(pkg.FieldStores, path+".state."+field) {
			t.Errorf("address or explicit store loses declaring field %s: %q", field, pkg.FieldStores)
		}
	}
	for _, row := range []struct{ field, value string }{{"zero", ""}, {"text", "select 1"}} {
		if !slices.ContainsFunc(pkg.FieldLiterals, func(literal program.FieldLiteral) bool {
			return literal.Field == path+".state."+row.field && literal.Constant && literal.Text == row.value
		}) {
			t.Errorf("embedded literal loses %s value %q: %#v", row.field, row.value, pkg.FieldLiterals)
		}
	}
}

var fieldTexts = &analysis.Analyzer{
	Name:     "fieldtexts",
	Doc:      "reports the fields and maps the summary of the pass's package keeps",
	Requires: []*analysis.Analyzer{program.Analyzer},
	Run: func(pass *analysis.Pass) (any, error) {
		result := pass.ResultOf[program.Analyzer].(*program.Result)
		short := func(name string) string { return name[strings.LastIndex(name, "/")+1:] }
		for _, pkg := range result.Summary.Packages {
			if pkg.Path != pass.Pkg.Path() {
				continue
			}
			for _, fn := range pkg.Texts {
				for _, sent := range fn.Sent {
					report.Reportf(pass, positionOf(pass, pkg, sent.At), "sent %s", textKinds(sent.Text))
				}
			}
			literals := map[string][]string{}
			for _, literal := range pkg.FieldLiterals {
				value := "unread"
				if literal.Constant {
					value = strconv.Quote(literal.Text)
				}
				literals[literal.Field] = append(literals[literal.Field], value)
			}
			for _, field := range slices.Sorted(maps.Keys(literals)) {
				report.Absence(pass, token.NoPos, "field literals %s: %s", short(field), strings.Join(literals[field], " "))
			}
			for _, field := range pkg.FieldStores {
				report.Absence(pass, token.NoPos, "field stores %s", short(field))
			}
			for _, held := range pkg.Maps {
				kind := "unread"
				if held.Constant {
					kind = "constant"
				}
				report.Absence(pass, token.NoPos, "map %s %s", short(held.Name), kind)
			}
			for _, name := range pkg.MapWrites {
				report.Absence(pass, token.NoPos, "map writes %s", short(name))
			}
			for _, name := range pkg.CalledExported {
				report.Absence(pass, token.NoPos, "called %s", short(name))
			}
		}
		return nil, nil
	},
}

var constantTexts = &analysis.Analyzer{
	Name:     "constanttexts",
	Doc:      "reports the constant texts and the sent texts the summary of the pass's package keeps",
	Requires: []*analysis.Analyzer{program.Analyzer},
	Run: func(pass *analysis.Pass) (any, error) {
		result := pass.ResultOf[program.Analyzer].(*program.Result)
		quoted := func(texts []string) string {
			for index, text := range texts {
				texts[index] = strconv.Quote(text)
			}
			return strings.Join(texts, " ")
		}
		short := func(names []string) string {
			var held []string
			for _, name := range names {
				held = append(held, name[strings.LastIndex(name, "/")+1:])
			}
			return strings.Join(held, " ")
		}
		for _, pkg := range result.Summary.Packages {
			if pkg.Path != pass.Pkg.Path() {
				continue
			}
			for _, fn := range pkg.Functions {
				for _, call := range fn.Outside {
					switch sql := call.SQL; {
					case sql == nil:
					case sql.Param >= 0:
						report.Reportf(pass, positionOf(pass, pkg, call.At), "sql param %d", sql.Param)
					case len(sql.Texts) > 0 && len(sql.TextVars) > 0:
						report.Reportf(pass, positionOf(pass, pkg, call.At), "sql texts %s vars %s", quoted(slices.Clone(sql.Texts)), short(sql.TextVars))
					case len(sql.Texts) > 0:
						report.Reportf(pass, positionOf(pass, pkg, call.At), "sql texts %s", quoted(slices.Clone(sql.Texts)))
					case !sql.Known:
						report.Reportf(pass, positionOf(pass, pkg, call.At), "sql unread")
					}
				}
				for _, call := range fn.Calls {
					for _, arg := range call.Args {
						if len(arg.Texts) > 0 {
							report.Reportf(pass, positionOf(pass, pkg, call.At), "arg %d texts %s", arg.Index, quoted(slices.Clone(arg.Texts)))
						}
					}
				}
			}
			for _, fn := range pkg.Texts {
				for _, sent := range fn.Sent {
					report.Reportf(pass, positionOf(pass, pkg, sent.At), "sent %s", textKinds(sent.Text))
				}
				if len(fn.Returns) > 0 {
					report.Absence(pass, token.NoPos, "pieces %s: %s", fn.Name[strings.LastIndex(fn.Name, "/")+1:], quoted(slices.Clone(fn.Pieces)))
				}
			}
			for _, declared := range pkg.Declarations {
				report.Absence(pass, token.NoPos, "pieces %s: %s", declared.Name[strings.LastIndex(declared.Name, "/")+1:], quoted(slices.Clone(declared.Pieces)))
			}
			if len(pkg.AssignedVars) > 0 {
				report.Absence(pass, token.NoPos, "assigned %s", short(pkg.AssignedVars))
			}
		}
		return nil, nil
	},
}

func textKinds(text program.Text) string {
	name := map[program.TextKind]string{
		program.TextConst: "const", program.TextDecl: "decl", program.TextCall: "call", program.TextParam: "param", program.TextPure: "pure",
		program.TextAll: "all", program.TextJoin: "join", program.TextCycle: "cycle", program.TextOther: "other", program.TextField: "field", program.TextElem: "elem",
	}[text.Kind]
	switch text.Kind {
	case program.TextField, program.TextElem:
		return name + ":" + text.Name[strings.LastIndex(text.Name, "/")+1:]
	case program.TextCall, program.TextPure, program.TextAll, program.TextJoin:
	default:
		return name
	}
	var parts []string
	for _, each := range text.Of {
		parts = append(parts, textKinds(each))
	}
	return name + "(" + strings.Join(parts, " ") + ")"
}

var outsides = &analysis.Analyzer{
	Name:     "outsides",
	Doc:      "reports each call outside the module the summary of the pass's package keeps",
	Requires: []*analysis.Analyzer{program.Analyzer},
	Run: func(pass *analysis.Pass) (any, error) {
		result := pass.ResultOf[program.Analyzer].(*program.Result)
		for _, pkg := range result.Summary.Packages {
			if pkg.Path != pass.Pkg.Path() {
				continue
			}
			for _, fn := range pkg.Functions {
				for _, call := range fn.Outside {
					report.Reportf(pass, positionOf(pass, pkg, call.At), "outside %s", outsideText(pkg, call))
				}
			}
			for _, fn := range pkg.Unkept {
				var calls []string
				for _, call := range fn.Calls {
					calls = append(calls, outsideText(pkg, call))
				}
				report.Absence(pass, token.NoPos, "unkept %s: %s", fn.Name, strings.Join(calls, ", "))
			}
			for _, name := range pkg.Idle {
				report.Absence(pass, token.NoPos, "idle %s", name)
			}
		}
		return nil, nil
	},
}

var outsideKinds = map[program.OutsideKind]string{
	program.OutsideFunc: "func", program.OutsideMethod: "method", program.OutsidePointerMethod: "pointer method",
	program.OutsideInterface: "interface", program.OutsideValue: "value",
}

func outsideText(pkg *program.Package, call program.OutsideCall) string {
	callee := pkg.Refs[call.Callee]
	text := callee.Path + "." + callee.Name + " " + outsideKinds[call.Kind]
	if call.Via > 0 {
		via := pkg.Refs[call.Via-1]
		text += " via " + via.Path[strings.LastIndex(via.Path, "/")+1:] + "." + via.Name
	}
	if call.SQL != nil {
		if call.Receiver >= 0 {
			text += " recv " + strconv.Itoa(call.Receiver)
		}
		text += " sql " + strconv.Quote(call.SQL.Text)
	}
	if call.Within > 0 {
		within := pkg.Refs[call.Within-1]
		text += " within " + within.Path + "." + within.Name
	}
	if call.Arg > 0 {
		text += " arg " + pkg.Strings[call.Arg-1]
	}
	return text
}

func positionOf(pass *analysis.Pass, pkg *program.Package, at program.Pos) token.Pos {
	for _, file := range pass.Files {
		if site, ok := report.SiteOf(pass, file.Package); ok && site.Path == pkg.Files[at.File] {
			return pass.Fset.File(file.Pos()).LineStart(at.Line) + token.Pos(at.Column-1)
		}
	}
	return token.NoPos
}

func TestALiteralIsNumberedByItsPlaceInItsFunctionOrItsFile(t *testing.T) {
	t.Parallel()
	sources := []string{`package p

var first = func() { _ = "1" }

func outer() {
	f := func() {
		_ = "1"
		g := func() { _ = "2" }
		_ = g
	}
	go func() { _ = "3" }()
	_ = f
	h := func() { _ = "4" }
	_ = h
}

var second, third = func() { _ = "2" }, func() {
	_ = "3"
	_ = func() { _ = "4" }
}

func other() {
	_ = func() { _ = "1" }
}
`, `package p

var again = func() { _ = "1" }
`}
	fset := token.NewFileSet()
	var files []*ast.File
	for index, source := range sources {
		file, err := parser.ParseFile(fset, strconv.Itoa(index)+".go", source, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	ordinals := program.LiteralOrdinals(files)
	literals := 0
	for _, file := range files {
		ast.Inspect(file, func(visited ast.Node) bool {
			lit, ok := visited.(*ast.FuncLit)
			if !ok {
				return true
			}
			literals++
			marker := lit.Body.List[0].(*ast.AssignStmt).Rhs[0].(*ast.BasicLit)
			want, err := strconv.Atoi(marker.Value[1 : len(marker.Value)-1])
			if err != nil {
				t.Fatal(err)
			}
			if got := ordinals[lit]; got != want {
				t.Errorf("the literal at %s is number %d, want %d", fset.Position(lit.Pos()), got, want)
			}
			return true
		})
	}
	if len(ordinals) != literals {
		t.Errorf("%d literals are numbered, want each of the %d", len(ordinals), literals)
	}
}
