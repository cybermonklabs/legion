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
	var tupleUnread bool
	var visit func(program.Text)
	visit = func(text program.Text) {
		if text.Kind == program.TextOther && strings.Contains(text.Name, "whose result index the census cannot follow") {
			tupleUnread = true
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
	slices.Sort(declarations)
	if got := slices.Compact(declarations); !slices.Equal(got, []string{"filled", "firstKind", "relations", "values"}) {
		t.Errorf("the string collection keeps declarations %q, want its arrays, their constant and the array the alias view slices", got)
	}
	if !slices.Equal(calls, []string{"Kinds", "Kinds", "Parts"}) {
		t.Errorf("the joined string collections keep calls %q, want the direct and local Kinds suppliers and the refused tuple's Parts supplier", calls)
	}
	if !slices.Contains(pkg.AssignedVars, path+".filled") {
		t.Errorf("initializer copy leaves its package collection out of AssignedVars: %q", pkg.AssignedVars)
	}
	if !tupleUnread {
		t.Fatal("a joined collection from a tuple was replaced by the function's scalar string result")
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
		{"tuple", "parts", true},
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
		{"tupleValues", "parts", true},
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
	for _, name := range []string{"appendedValues", "appendedView", "clippedValues", "convertedValues", "localValues", "clonedView"} {
		t.Run(name+" assigned", func(t *testing.T) {
			if !slices.Contains(pkg.AssignedVars, path+"."+name) {
				t.Errorf("initializer mutation or address escape omits %s: %q", name, pkg.AssignedVars)
			}
		})
	}
	for _, name := range []string{"clonedValues", "clonedAddressValues"} {
		t.Run(name+" independent", func(t *testing.T) {
			if slices.Contains(pkg.AssignedVars, path+"."+name) {
				t.Errorf("mutation of an independent clone marks %s assigned: %q", name, pkg.AssignedVars)
			}
		})
	}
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
