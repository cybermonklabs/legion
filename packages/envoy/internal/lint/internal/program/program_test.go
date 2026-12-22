package program_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// An interface method called in store is implemented in events, a package that imports store:
// store's own summary resolves the call to nothing, and the summary of events, and of the root
// main package that holds both, resolves it to events' method, whose event append a rule reads
// at the root. A function that calls nothing a rule reads and holds no effect is left out.
func TestAnInterfaceCallReachesAnImplementationDownstream(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), program.Analyzer,
		"github.com/sjawhar/envoy/internal/store",
		"github.com/sjawhar/envoy/internal/events",
		"github.com/sjawhar/envoy/cmd/server")
}

// A call through an interface that embeds the one declaring its method reaches only the types
// that implement the embedding interface, the operand's: a type implementing the embedded one
// alone is reached through a call of the embedded one, never through the embedding one.
func TestACallThroughAnEmbeddingInterfaceReachesItsImplementationsAlone(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), program.Analyzer, "github.com/sjawhar/envoy/internal/embedded")
}

// A call of a method selected on a call's result, chained or through a local the body sets once,
// keeps that call's place (Call.From); one on a parameter or on a local set twice keeps none.
func TestACallKeepsTheCallItsReceiverComesFrom(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), origins, "github.com/sjawhar/envoy/internal/origins")
}

// origins reports, at each call the summary of the pass's package keeps with a Call.From, the
// line of the call its receiver comes from.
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

// A function stored in another package's variable, and a literal stored in its struct field,
// are reached by the calls through them wherever a summary holds both the call and the store. A
// variable that holds what sync.OnceValue makes of a literal holds the literal, which it runs. A
// call of another package's function that stores its parameter in a field (Registry.Add) is kept,
// though neither runs anything a rule reads, since the census follows the parameter at the call.
func TestAStoredFunctionIsReached(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), program.Analyzer,
		"github.com/sjawhar/envoy/internal/hooks",
		"github.com/sjawhar/envoy/internal/rooms")
}

// The path order of each call: an if's, a for's, a range's, a switch's and a select's branches
// merged, a path ended at a return and at a panic, a loop's body read twice, a go and a defer
// statement passed over, an argument's call before the call it is passed to, and a call in
// os.Exit's arguments marked.
func TestThePathOrderMergesBranchesAndEndsAtReturn(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), program.Analyzer, "github.com/sjawhar/envoy/internal/order")
}

// A _test.go file adds no function, call, store, method or effect: the package and its test
// variant export the same summary, the one of its non-test file.
func TestATestFileAddsNothingToASummary(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), program.Analyzer, "github.com/sjawhar/envoy/internal/tested")
}

// A package of another module has an empty summary, so it exports no fact.
func TestAPackageOfAnotherModuleHasNoSummary(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), program.Analyzer, "example.com/other")
}

// Each effect a rule reads is read at its own place: in docs the copy lock's statement, an
// advisory lock, a pending row and a pool statement whose SQL is its function's parameter; in
// api a decision-block check, the raw query read twice, a write and an unreadable statement on
// the pool, a read-only and a plain begin, a batch, the SQL named to the parameter, a call of an
// interface method its implementation in docs answers, a call of a store writer, writes whose
// table is built at run time, a write of a projected table, a writer built, and a go statement's
// copy, with the writer each handler takes, the rows each pool's read reads and the go statement
// that holds the literal. A route handler that does nothing a rule reads, and the two checks, are
// kept all the same. Of api's route table the summary names the request that carries a body
// string, the comment route's, and not the idle route's, whose body is no string.
func TestEachEffectIsReadAtItsPlace(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), program.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/docs",
		"github.com/sjawhar/envoy/internal/dispatch/itemblocks",
		"github.com/sjawhar/envoy/internal/dispatch/api")
}

// What the keyed-write rule reads of a statement sent through an interface and of the paths to
// it: each statement sent on an interface with no Commit, by the parameter it is sent on and its
// SQL, and none sent on one with a Commit; the parameters a body assigns or takes the address of,
// which are no parameter it sends or reads SQL from; how a body uses each parameter of a function
// type (called, handed on, or stored and so unfollowed); and, at each call, the functions a
// variable it is handed holds, an instantiated function passed, the struct field a method is
// called through, the arguments that run inside a transaction and those that are the caller's
// parameters of an interface that may hold a pool, and the SQL arguments of a call of a function
// that sends its parameter as a statement's SQL, or hands it on to one that does.
func TestWhatAPathToAnInterfaceStatementReads(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), program.Analyzer, "github.com/sjawhar/envoy/internal/queries")
}

// What the capability census reads of a function of any package, at its place: an error built,
// converted to, used and tested, an API code named or taken, the rows read, an access predicate
// called, a writer taken, a method that renders an error and the type an Unwrap unwraps, and a
// literal's holder and go statement; the codes apicode declares; and a function kept for a
// literal it holds, whose call another package's summary keeps.
func TestWhatTheCapabilityCensusReadsIsKeptAtItsPlace(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), program.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api/apicode",
		"github.com/sjawhar/envoy/internal/dispatch/access",
		"github.com/sjawhar/envoy/internal/refusals",
		"github.com/sjawhar/envoy/internal/gated")
}

// Each way a value that can hold an error leaves its function that the capability census reads in
// a Drops stop's own body is a site (program.LeavesError), one row a way, each in a package of its
// own: a channel send, its channel named by its field or variable, or by its container and its
// constant index, and a panic. A send or a panic of a value of a type that holds no error is none.
func TestEachWayAnErrorLeavesItsFunctionIsASite(t *testing.T) {
	t.Parallel()
	for _, way := range []string{"sends", "panics"} {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			analysistest.Run(t, analysistest.TestData(), program.Analyzer, "github.com/sjawhar/envoy/internal/leaves/"+way)
		})
	}
}

// Each call that writes the answer's status is a site (program.WritesStatus), with how it reads
// the status, and each result a function returns that is an error is kept with where it comes
// from (Function.Returns), one row each, each in a package of its own.
func TestEachStatusWrittenAndEachErrorReturnedIsKeptWithItsOrigin(t *testing.T) {
	t.Parallel()
	for _, way := range []string{"statuses", "returns"} {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			analysistest.Run(t, analysistest.TestData(), program.Analyzer, "github.com/sjawhar/envoy/internal/"+way)
		})
	}
}

// Each call that runs code outside the module is kept at its place (Function.Outside), with a
// statement's SQL and the parameter it is sent on, and so is each one a function of the module no
// summary keeps runs, at the call of that function; an exported such function's are carried to
// its importers (Package.Unkept).
func TestEachCallOutsideTheModuleIsKeptAtItsPlace(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), outsides,
		"github.com/sjawhar/envoy/internal/outside/helpers",
		"github.com/sjawhar/envoy/internal/outside")
}

// A statement whose SQL the fold cannot read keeps each text it may hold where every value it
// takes is a constant: a local's stores and a function's returns, and an argument a call hands a
// function of the module that sends it keeps them too; a local a call it cannot read feeds keeps
// none. A text a package-level variable gives names the variable (SQL.TextVars), and the package
// names each variable a function, init included, assigns, or a declaration takes the address of
// (Package.AssignedVars). Each statement whose SQL is no constant keeps the text it is built from
// (TextFunc.Sent), and each function with a string result and each declaration their string
// literals (Pieces).
func TestEachStatementKeepsTheConstantsItsSQLMayHold(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), constantTexts, "github.com/sjawhar/envoy/internal/constants")
}

// A statement's text keeps a string field of a struct type of the module and an element of a
// package-level map by name, and the string result of a call with two results as the call's text.
// The package keeps how each composite literal sets each string field, and each field a function
// stores into (Package.FieldLiterals, Package.FieldStores); each package-level map of strings,
// whether its literal holds only constants, and each map a function writes (Package.Maps,
// Package.MapWrites); and each exported function of the module it calls
// (Package.CalledExported).
func TestEachFieldAndMapATextTakesIsKept(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), fieldTexts, "github.com/sjawhar/envoy/internal/fields")
}

// Each declared function keeps what its body, and each function of the module it hands a
// parameter to, does with what that parameter reaches (Package.Through): a write through a pointer,
// a slice or an alias of either, a store, a call of a func value, a call outside the module or of
// an interface's method, with what the handed value holds, and a result; a write of its own copy,
// or of a value it makes that only holds what the parameter reaches further down, a hand-off no
// deeper than its type reaches, and a read keep nothing. Each named type the package declares
// keeps what its values hold past its own name and its methods whose own record holds anything
// (Package.ThroughTypes).
func TestWhatABodyDoesThroughEachParameterIsKept(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), throughs, "github.com/sjawhar/envoy/internal/through/helpers", "github.com/sjawhar/envoy/internal/through")
}

// throughs reports, at the pass's own package clause, each record of Package.Through: "through
// <function> <param>:" with " writes", each " opens <callee>@<param>" followed by " own=<objects>"
// and " marks=<interfaces>" of what the handed value holds and " others=<objects>" of what the
// other operands hold (program.Holding), and " returns", each where it applies; and each record of
// Package.ThroughTypes that holds an object, an interface or a method: "type <name>:" with
// " objects=", " marks=" and " methods=", each where it applies.
var throughs = &analysis.Analyzer{
	Name:     "throughs",
	Doc:      "reports what the summary of the pass's package keeps of what each body does through its parameters",
	Requires: []*analysis.Analyzer{program.Analyzer},
	Run: func(pass *analysis.Pass) (any, error) {
		result := pass.ResultOf[program.Analyzer].(*program.Result)
		prog := result.Program()
		listed := func(text, label string, keys []string) string {
			if len(keys) == 0 {
				return text
			}
			return text + " " + label + "=" + strings.Join(keys, ",")
		}
		for _, pkg := range result.Summary.Packages {
			if pkg.Path != pass.Pkg.Path() {
				continue
			}
			for _, fn := range pkg.Through {
				for _, param := range fn.Params {
					text := fmt.Sprintf("through %s %d:", fn.Name, param.Param)
					if param.Writes {
						text += " writes"
					}
					for _, open := range pkg.OpenReads(param.Opens) {
						text += fmt.Sprintf(" opens %s@%d", open.Callee, open.Param)
						own := open.Own.Read()
						text = listed(listed(text, "own", own.Objects), "marks", own.Interfaces)
						text = listed(text, "others", open.Others.Read().Objects)
					}
					if param.Returns {
						text += " returns"
					}
					report.Absence(pass, token.NoPos, "%s", text)
				}
			}
			for _, declared := range pkg.ThroughTypes {
				record, _ := prog.ThroughType(pkg.Path + "." + declared.Name)
				if len(record.Value.Objects) == 0 && len(record.Value.Interfaces) == 0 && len(record.Methods) == 0 {
					continue
				}
				text := listed(listed(listed("type "+declared.Name+":", "objects", record.Value.Objects), "marks", record.Value.Interfaces), "methods", record.Methods)
				report.Absence(pass, token.NoPos, "%s", text)
			}
		}
		return nil, nil
	},
}

// fieldTexts reports, in the pass's own package, each TextFunc.Sent at its place, and at the
// package clause each field's literals, the fields stored into, each map, the maps written and the
// exported functions called.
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

// constantTexts reports, in the pass's own package, the SQL of each statement sent outside the
// module ("sql texts …", "sql unread", "sql param <index>"), each call argument that keeps texts,
// each TextFunc.Sent at its place, and the Pieces of each function with a string result and of
// each declaration at the package clause.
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

// textKinds renders text by its kinds: "const", "decl", "param", "other", "field:<field>" and
// "elem:<map>", and "all(…)", "call(…)" and "pure(…)" around what it is made of.
func textKinds(text program.Text) string {
	name := map[program.TextKind]string{
		program.TextConst: "const", program.TextDecl: "decl", program.TextCall: "call", program.TextParam: "param",
		program.TextPure: "pure", program.TextAll: "all", program.TextOther: "other", program.TextField: "field", program.TextElem: "elem",
	}[text.Kind]
	switch text.Kind {
	case program.TextField, program.TextElem:
		return name + ":" + text.Name[strings.LastIndex(text.Name, "/")+1:]
	case program.TextCall, program.TextPure, program.TextAll:
	default:
		return name
	}
	var parts []string
	for _, each := range text.Of {
		parts = append(parts, textKinds(each))
	}
	return name + "(" + strings.Join(parts, " ") + ")"
}

// outsides reports each OutsideCall a function of the pass's own package keeps, at its place, and
// each function of the package's Unkept and Idle at the package clause of its first file.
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

// outsideKinds name each program.OutsideKind.
var outsideKinds = map[program.OutsideKind]string{
	program.OutsideFunc: "func", program.OutsideMethod: "method", program.OutsidePointerMethod: "pointer method",
	program.OutsideInterface: "interface", program.OutsideValue: "value",
}

// outsideText is call as "<callee> <kind>[ via <function>][ recv <parameter> sql <statement>]".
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

// positionOf is at, a place of pkg, the pass's package, as a position of the pass's files.
func positionOf(pass *analysis.Pass, pkg *program.Package, at program.Pos) token.Pos {
	for _, file := range pass.Files {
		if site, ok := report.SiteOf(pass, file.Package); ok && site.Path == pkg.Files[at.File] {
			return pass.Fset.File(file.Pos()).LineStart(at.Line) + token.Pos(at.Column-1)
		}
	}
	return token.NoPos
}

// roots reports each root pass (program.IsRoot) and the packages its merged program holds, at
// the package clause of its first _test.go file, or of its first file where it has none.
var roots = &analysis.Analyzer{
	Name:     "roots",
	Doc:      "reports each root of the program rules and the packages its program holds",
	Requires: []*analysis.Analyzer{program.Analyzer},
	Run: func(pass *analysis.Pass) (any, error) {
		result := pass.ResultOf[program.Analyzer].(*program.Result)
		if !result.Root {
			return nil, nil
		}
		// The pass's first file, or its first _test.go file where it has one; a file outside
		// the module directory (a test binary's generated main) is none.
		at, atName := token.NoPos, ""
		for _, file := range pass.Files {
			name := pass.Fset.File(file.Pos()).Name()
			if _, ok := report.SiteOf(pass, file.Package); !ok {
				continue
			}
			if !at.IsValid() || (strings.HasSuffix(name, "_test.go") && !strings.HasSuffix(atName, "_test.go")) {
				at, atName = file.Package, name
			}
		}
		if !at.IsValid() {
			return nil, nil
		}
		var held []string
		for _, pkg := range result.Program().Packages {
			held = append(held, strings.TrimPrefix(pkg.Path, "github.com/sjawhar/envoy/"))
		}
		report.Reportf(pass, at, "root holding %s", strings.Join(held, " "))
		return nil, nil
	},
}

// A main package is a root, and so is each pass whose files hold a _test.go file: a package's
// test variant and its external test package. The package itself, with no test file, is none.
func TestARootIsAMainPackageOrATestPass(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "roots"), roots,
		"github.com/sjawhar/envoy/cmd/tool",
		"github.com/sjawhar/envoy/internal/lib")
}

// A literal is numbered once, for the summary and the capability census alike: among the
// literals of the declared function whose body holds it, at any depth, an outer literal before
// those inside it and one a go statement runs in its place; or, in a package-level declaration,
// among those of its file, across the file's declarations; each function and each file counted
// from 1. Each literal's first statement assigns the place it wants.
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
