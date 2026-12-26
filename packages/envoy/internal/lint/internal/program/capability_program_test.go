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
