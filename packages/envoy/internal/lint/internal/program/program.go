package program

import (
	"go/token"
	"reflect"
	"strings"
	"sync"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

var Analyzer = &analysis.Analyzer{
	Name:       "program",
	Doc:        "summarises the server program's functions, calls and effects for the code rules about the program as a whole; it holds no rule and reports nothing",
	Requires:   []*analysis.Analyzer{sqltext.Analyzer, routes.Analyzer},
	Run:        run,
	FactTypes:  []analysis.Fact{new(Summary)},
	ResultType: reflect.TypeFor[*Result](),
}

func IsRoot(pass *analysis.Pass) bool {
	inModule, test := false, false
	for _, file := range pass.Files {
		if _, ok := report.SiteOf(pass, file.Package); ok {
			inModule = true
		}
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			test = true
		}
	}
	return inModule && (pass.Pkg.Name() == "main" || test)
}

func Report(pass *analysis.Pass, site report.Site, format string, args ...any) {
	if err := report.At(pass, site, format, args...); err != nil {
		report.Absence(pass, token.NoPos, format, args...)
	}
}

func ReportUnread(pass *analysis.Pass, table *routes.Table, cannot string, fields ...string) {
	for unread := range table.Unread(fields...) {
		if unread.Field == "" {
			Report(pass, unread.Site, "the route reader cannot read a declaration of package api (%s), so the rule cannot tell %s", unread.Why, cannot)
			continue
		}
		Report(pass, unread.Site, "the route reader cannot read the %s of a route of package api (%s), so the rule cannot tell %s", unread.Field, unread.Why, cannot)
	}
}

type Result struct {
	Root    bool
	Summary *Summary
	Routes  *routes.Table

	once    sync.Once
	program *Program
}

func (r *Result) Program() *Program {
	r.once.Do(func() { r.program = newProgram(r.Summary.Packages) })
	return r.program
}

type Summary struct {
	Packages []*Package
}

func (*Summary) AFact() {}

func (s *Summary) String() string {
	return newProgram(s.Packages).String()
}

type Package struct {
	Path       string
	Name       string
	Files      []string
	Refs       []Ref
	Strings    []string
	Imports    []Import
	Declared   int
	Clause     Pos
	CopyLock   string
	CopyLockAt Pos
	Bodies     []string
	Codes      []Code
	Functions  []Function
	Types      []Type
	Generics   []Type
	Interfaces []Interface
	// Conversions is each conversion the package's non-test files make to a named interface of the
	// module (refactor/satisfy's constraints, and each type assertion and type switch case to one):
	// the capability census follows a call of a method of such an interface only while no type
	// outside the module can be its value.
	Conversions []Conversion
	// Converted is each named type of the module that a declaration of the package's non-test
	// files converts to an interface, its own or its pointer, implicitly or not, the empty interface
	// among them (refactor/satisfy's constraints and convertedToAny, which equal ssa's MakeInterface
	// and ChangeInterface), or gives a generic function or type as a type argument, which its body
	// may convert. Func is the declared function that holds it, a Value's Func, also for a
	// conversion in a function literal of its body; 0 for a package-level declaration and for a
	// function no summary keeps. The capability census admits such a type as the value of an
	// interface declared outside the module only where a function the route walks, or one no route
	// walks, converts it.
	Converted []Converted
	// Stores is each variable or field the package's non-test files store a function in, and the
	// functions stored there that the summaries keep.
	Stores []Store
	// OpenElements is each func type, Strings[e], whose values the package's non-test files write
	// into a slice or a map that is no Store's: the capability census closes no Store of elements
	// of that type.
	OpenElements []int
	// Sentinels is each package-level variable of type error the package declares with a value,
	// and where that value comes from (Sink.Origins), by its declaration alone: the capability
	// census follows a sentinel no writer maps to it, while no body assigns the variable.
	Sentinels []Sentinel
	// Contexts is each type the package's non-test files declare that implements
	// context.Context with an Err method of its own, Strings[c] "<path>.<name>" for each c: the
	// capability census reads context.Context's Err as carrying no mapped error only while no type
	// of the served program does, since a type that embeds a context takes its Err.
	Contexts []int
	// Rows is each type of the module whose value the package's non-test files hand on as a
	// pgx.Row or a pgx.CollectableRow, Strings[r] "<path>.<name>" for each r: the capability census
	// enters the Scan of such a type through those interfaces, and no other type's.
	Rows []int
	// Texts and Declarations are what the capability census's built-statement stops hash: each
	// declared function with a string result, a call of a function of the module with a string
	// or an integer parameter, or a QueryRow whose statement is no constant; and each
	// package-level constant or variable of a string or an integer type (recordTexts).
	Texts        []TextFunc
	Declarations []TextDeclaration
	// Hashes is the code hash of each other declared function, which a stop of the capability
	// census that pins a function's code reads (recordTexts).
	Hashes []TextHash
	// Taken is each function of the module, by TextName, that the package's non-test files name
	// other than as a call's callee: a func value, whose parameters a closure cannot follow.
	Taken []string
	// Unkept is each function of the package the summary does not keep that code can run by other
	// than a call naming it that a summary keeps (an exported function or method, a method of any
	// name, a function literal it does not call in place, by "function literal at <file>:<line>:
	// <column>", and a function it takes as a value), whose body runs code outside the module
	// (Function.Outside), itself or through a function of the module no summary keeps, with each
	// such call, by what it runs alone: what a summary of an importer records at a call of it, and
	// what the capability census's walk of the writes judges where an interface's call or a func
	// value runs it.
	Unkept []UnkeptFunc
	// Idle is each function of the package Unkept would list, by Function.Name, whose body runs
	// nothing outside the module, itself or through a function of the module (recordUnkept): an
	// importer whose export data omits the function's type, an unexported one, still knows from it
	// that the function exists and runs nothing.
	Idle []string
	// AssignedVars is each package-level variable, "<path>.<name>", that a function or a function
	// literal of the package assigns, takes the address of or stores through, whether the summary
	// keeps it or not, init included, or that a package-level declaration takes the address of
	// (recordAssignedVars).
	AssignedVars []string
	// FieldLiterals is how each composite literal of the package's files sets each string field
	// of a struct type of the module, and FieldStores each such field the files assign, increment,
	// range into or take the address of (recordFieldsAndMaps).
	FieldLiterals []FieldLiteral
	FieldStores   []string
	// Maps is each package-level map of the package whose elements are strings, and MapWrites
	// each such map of the module the files use other than to read an element, to range over it
	// or to take its length (recordFieldsAndMaps).
	Maps      []TextMap
	MapWrites []string
	// CalledExported is each exported function and method of the module the package's files
	// call, by TextName (recordCalledExported).
	CalledExported []string
}

// Sentinel is a package-level error variable, Strings[Var] "<path>.<name>", and where its
// declared value comes from; a result of a call is unread, named by its call.
type Sentinel struct {
	Var  int
	From []Read
}

type Pos struct {
	File, Line, Column int
}

type Ref struct {
	Path, Name string
}

type Import struct {
	Path string
	At   Pos
}

type Function struct {
	Name           string
	Receiver       string
	Declaring      int
	Ordinal        int
	Code           string
	At             Pos
	Calls          []Call
	Statements     []Statement
	Pools          []Pool
	Interfaces     []InterfaceStatement
	Assigned       []int
	Uses           []ParameterUse
	Value          ValueUse
	Results        []ResultUse
	Carries        []int
	RawQueries     []Selector
	Builds         []Selector
	Projections    []Literal
	RuntimeWrites  []RuntimeWrite
	StoreWrites    []Selector
	DecisionChecks []Pos
	// Census is each place of the body the capability census reads a refusal, a test of one, a
	// read of the stored rows or a status written at (CensusSite), in the order of the body's
	// source.
	Census []CensusSite
	// Returns is where each result of the function that is an error or a code comes from at its
	// returns (Sink.Returns), which the capability census follows an error or a code into.
	Returns []Returned
	// FuncReturns is where each result of a func type comes from at its returns
	// (Sink.FuncReturns), which the capability census follows a func value into.
	FuncReturns []Returned
	// Variadic is the index + 1 of the function's variadic parameter, 0 where it has none: the
	// capability census follows a func value a range over that parameter gives (ReadVariadic) to
	// each argument a call gives it, a spread slice's elements among them (Call.Funcs).
	Variadic int
	// Signed is set where the summary read the function's signature, and CarriesOut is then each
	// way that signature can carry an error out to its caller (CarriesOut): a Drops stop of the
	// capability census on a function of another package holds only where Signed is set and
	// CarriesOut is empty, since its types are not in the census's pass.
	Signed     bool
	CarriesOut []string
	// RowStatements are the statements a stop of the capability census can pin in the function,
	// each once: those of the reads of one row whose not-found the summary keeps (ReadNotFound's
	// Name) and those whose QueryRow row a call hands on (Call.Rows).
	RowStatements []RowStatement
	// Assigns is each package-level variable the body assigns, takes the address of, or stores
	// through (a field, an element or a pointee reached from it), by Strings[v], "<path>.<name>":
	// the capability census reads a sentinel as itself, and a package outside the module as
	// keeping no state of the module's, only while no body changes them.
	Assigns []int
	// Shape is what the capability census reads of the function's signature.
	Shape Shape
	// Unwraps is, for an Unwrap method that Shape marks Renders, the index + 1 in Strings of its
	// receiver's named type, "<path>.<name>"; 0 for any other function.
	Unwraps int
	// Within is, for a literal, the index + 1 in Functions of the function whose own body holds
	// it, the declared function or another literal; 0 for a declared function and for a literal of
	// a package-level declaration that no other literal holds. Goes marks a literal that a go
	// statement of that body holds, which runs on a goroutine of its own.
	Within int
	Goes   bool
	// Outside is each call of the body that runs code outside the module (OutsideCall): its own,
	// and, at a call of a function of the module no summary keeps, a literal's or a function's it
	// calls or is handed, each call that function runs, itself or further down; for the capability
	// census's walk of the capability route's writes, which reads no body the summary does not keep.
	Outside []OutsideCall
	// Rewrites is each place a result of the function can change after a return statement, and
	// Derives each call that derives the context.Context it returns with a cause or a value: what
	// the capability census's carry rule reads of a function on a judge's walk (kept.go).
	Rewrites []Rewrite
	Derives  []Selector
	// Works is each place of the function's own body that does work another request can share
	// (WorkOf, through no func value): a function that does any is kept, so the capability
	// census's walk beneath each method that renders or unwraps a value meets it.
	Works []Work
}

// CensusSite is one place of a function's own body the capability census reads.
type CensusSite struct {
	At   Pos
	Kind CensusKind
	// Name is Strings[Name], what the site names, "<path>.<name>": the type, the variable, the
	// receiver or the predicate CensusKind says; for a LeavesError site, where the value goes
	// (Package.Leaving); for a WritesStatus site, the function outside the module it calls, empty
	// for a WriteHeader call (StatusSite).
	Name int
	// Leaves is how a LeavesError site's value leaves its function, and Type the value's type,
	// Strings[Type]; zero for any other site.
	Leaves Leave
	Type   int
	// Status is how a WritesStatus site reads its status: the one a WriteHeader call writes, or
	// each argument of the call of Name, by its index; nil for any other site.
	Status []Read
}

// CensusKind is what a CensusSite is.
type CensusKind uint8

const (
	// ErrorLiteral is a composite literal of a named type whose value or pointer is an error, by
	// the type.
	ErrorLiteral CensusKind = iota + 1
	// ErrorConversion is a conversion to such a type, by the type.
	ErrorConversion
	// ErrorVar is a use of a package-level variable of an error type, by the variable, but one
	// that is an operand of == or !=, a case of a switch, or an argument of errors.Is or
	// errors.As: a comparison or a test of an error is no use of it.
	ErrorVar
	// TestsType is a named type an error is tested for, by the type: the type of errors.As's
	// target, or a type argument written at a call.
	TestsType
	// TestsVar is a package-level variable an error is tested for, by the variable: errors.Is's
	// target, or a package-level variable of an error type passed to any other call.
	TestsVar
	// NamesCode is a use of a package-level variable of CodePackage, by the variable.
	NamesCode
	// ReadsRows is a call of a method Query, QueryRow or SendBatch that takes a context.Context
	// first, as a pool's, a connection's and a transaction's do, by the type of its receiver.
	ReadsRows
	// CallsAccess is a call of one of AccessPredicates, by its name there.
	CallsAccess
	// LeavesError is a send or a panic of a value whose type can hold an error (HoldsError), by
	// how (Leave) and the channel a send is on (Package.Leaving).
	LeavesError
	// WritesStatus is a call that writes the answer's status (StatusSite), and how it reads that
	// status (Status).
	WritesStatus
	// MatchesVar is a package-level error an error type's own Is method compares its target with
	// (Matches), by the variable: errors.Is matches a value of the type with that error.
	MatchesVar
	// MatchesType is a type an error type's own As method asserts its target to point to
	// (Matches), by the type: errors.As finds a value of the type as one of that type.
	MatchesType
	// MatchesUnread is an error type's own Is or As method whose form Matches cannot read, by the
	// receiver's type.
	MatchesUnread
)

// Shape marks what the capability census reads of a function's signature.
type Shape uint8

const (
	// Renders marks a method that renders or unwraps a value: an Error or a String that takes
	// nothing and returns a string, an Unwrap that takes nothing and returns one value, and an Is
	// or an As that takes one value and returns a bool.
	Renders Shape = 1 << iota
	// TakesWriter marks a function with a parameter of net/http's ResponseWriter.
	TakesWriter
	// TakesCode marks a function with a parameter of CodePackage's Code, which a refusal's code is.
	TakesCode
)

// Code is one package-level variable of CodePackage that a call of a function of the package
// declares: the variable, the function, and each argument's constant value, a string's value or
// an integer's in decimal, and "" for an argument with no constant value of either kind.
type Code struct {
	At   Pos
	Var  string
	Form string
	Args []string
}

type Value struct {
	Func      int
	Interface int
	Method    int
}

type Call struct {
	At       Pos
	Names    Value
	Var      int
	Expr     string
	Passed   []Value
	PassedAt []int
	Handed   []int
	HandedAt []int
	Field    int
	Flags    Flags
	After    []int
	Args     []Arg
	Arity    int
	Inside   []int
	Holds    []Held
	// Rows is each argument of type pgx.Row whose origin the capability census reads: Param -1 for
	// a row a QueryRow on a DatabaseReceivers type or a pgx.BatchResults answers, -2 for such a row
	// whose statement answers exactly one row (Sink.RowOrigin), and otherwise the calling
	// function's own pgx.Row parameter, which it never assigns (Sink.RowOrigin).
	Rows []Held
	// InertVariadic is whether each argument the call gives its callee's variadic parameter is of an
	// inert type, or a spread of a slice of the addresses of inert locals, or of the calling
	// function's own variadic parameter, which ForwardsVariadic names by its index+1, 0 for none
	// (Sink.InertVariadic): the capability census reads a Scan into destinations the callee takes
	// from that parameter (ReadRowParam's Variadic) as inert only where it is, and where the call
	// forwards its own variadic parameter, only where each call of the calling function is.
	InertVariadic    bool
	ForwardsVariadic int
	// Errors is where each argument given to a parameter of type error comes from (Sink.Origins),
	// by its index; a spread to a variadic parameter has none. The capability census follows a
	// parameter of the function the call runs to it.
	Errors []ArgFrom
	// Funcs is where each argument given to a parameter of a func type comes from as a func value
	// (Sink.FuncOrigins), by its index, and the receiver of a method of a func type at index -1; a
	// slice of func values spread to a variadic parameter is where its elements come from
	// (Sink.SpreadFuncs). The capability census follows a func parameter of the function the call
	// runs to it.
	Funcs []ArgFrom
	// Through is where the func value a call runs through comes from (Sink.FuncOrigins), for a
	// call of no function or method: the capability census walks into each function it can be.
	// Arguments is, for such a call, each argument whose value can run code of the module
	// (ReadArgument), which a function outside the module the value can be can run.
	Through   []Read
	Arguments []Read
	// Kept is how the calling function keeps each result of the call that can hold a refusal, for
	// the capability census's carry rule (kept.go); none where no result can.
	Kept []Kept
	// From is, where Reads is set, the place of the call of the same body whose result is the
	// receiver of this call of a method (resultOrigin): selected on that call itself
	// (q.QueryRow(…).Scan(…)), or on a local the body sets once, to that call's result, and
	// never takes the address of. The capability census reads which statement a row's Scan or a
	// batch's Close reads by it.
	From  Pos
	Reads bool
	// Hooks is, for a call of a method hookErrors names, each of its hooks in that order: the
	// field that holds it, Strings[Var-1] its key, or the interface method its implementations
	// answer (Names), and the result that is its error.
	Hooks []CallHook
}

// CallHook is one hook of a call (Call.Hooks); Unread where the receiver's type has no field the
// hook names, or its package no such interface method (hooksOf).
type CallHook struct {
	Var    int
	Names  Value
	Result int
	Unread bool
}

// ArgFrom is an argument of a call, by its index, and where it comes from.
type ArgFrom struct {
	Index int
	From  []Read
}

type Held struct {
	Arg, Param int
	Statement  int
}

// RowStatement is a statement a stop can pin: Strings[Hash] its hash (statementHash), OneRow that
// a one-row stop can pin it too (oneRowStop), and Strings[Insert] the table such an INSERT inserts
// into, empty for a SELECT.
type RowStatement struct {
	Hash, Insert int
	OneRow       bool
}

type InterfaceStatement struct {
	At       Pos
	Method   int
	Receiver int
	SQL      SQL
}

type ParameterUse struct {
	Param    int
	Calls    []int
	Hands    []Hand
	Followed bool
	// Answers is whether a result of the parameter's function type can hold an error
	// (HoldsError), so the function a caller passes there can answer a refusal.
	Answers bool
}

type Hand struct {
	Call, Arg int
}

// ValueUse is how a body uses a func value it makes, itself or through a local it gives the value
// to: the calls of it, a range statement's call of it among them (RangeCall), and the calls handed
// it as an argument, by their indices in the body's Calls, and each result of the body's function
// it is returned as. Followed is whether those are its every use: one stored in a variable or a
// field, or read in a function literal, is none of them.
type ValueUse struct {
	Calls    []int
	Hands    []Hand
	Returns  []int
	Followed bool
}

// ResultUse is how a body uses result Result of its call Calls[Call], a func value (ValueUse).
type ResultUse struct {
	Call, Result int
	Use          ValueUse
}

type Flags uint8

const (
	InGo Flags = 1 << iota
	InDefer
	Unordered
	ReadArgs
	// InExit marks a call in the arguments of a call of os.Exit, which ends the process with
	// their value, so no path that runs it returns.
	InExit
	// ThroughContext marks a call through a value of a func type package context declares
	// (ContextFunc), which runs context's own code.
	ThroughContext
)

type Arg struct {
	Index    int
	Text     string
	Known    bool
	Texts    []string
	TextVars []string
	Param    int
}

type StatementKind uint8

const (
	AdvisoryLock StatementKind = 1 << iota
	PendingRow
	EventInsert
)

type Statement struct {
	At    Pos
	Kinds StatementKind
	Text  string
}

type Pool struct {
	At       Pos
	Receiver string
	Method   string
	ReadOnly bool
	SQL      *SQL
}

type SQL struct {
	Param    int
	Text     string
	Known    bool
	Texts    []string
	TextVars []string
}

type Selector struct {
	At   Pos
	Name string
}

type Literal struct {
	At   Pos
	Text string
	Raw  bool
}

type RuntimeWrite struct {
	At    Pos
	Verb  string
	Table string
	Rest  string
}

type Type struct {
	Name    string
	Methods []Method
}

type Method struct {
	ID       string
	Sig      int
	Func     int
	Promoted string
}

type Interface struct {
	Key     string
	Name    string
	Within  string
	Methods []Method
}

type Store struct {
	Var     int
	Values  []Value
	Params  []StoredParam
	Results []StoredResult
	Copies  []int
	Passed  []Read
	Inert   bool
	Open    bool
	Elem    int
	Map     bool
}

// StoredParam is parameter Param of Functions[Func-1], which a write stores in a Store.
type StoredParam struct {
	Func, Param int
}

// StoredResult is result Result of the call Calls[Call-1] of Functions[Func-1], which a write
// stores in a Store: what the call runs returns there (Function.FuncReturns).
type StoredResult struct {
	Func, Call, Result int
}

// Conversion is one conversion to the interface Strings[Interface], a named interface of the
// module as types.TypeString writes it: of a value of the type Strings[From], a non-generic named
// type of the module that declares each method of the interface itself; of a value of the
// module's interface Strings[From] (Via); or of a value of any other type (Outside), Strings[From]
// its text. Promoted marks a type one of whose methods of the interface an interface it embeds
// answers, which runs whatever value the embedded field holds.
type Conversion struct {
	Interface, From int
	Via, Outside    bool
	Promoted        bool
}

// Converted is one named type of the module, Strings[Type] ("<package path>.<type name>"), that a
// declaration converts to an interface (Package.Converted).
type Converted struct {
	Type, Func int
}

func run(pass *analysis.Pass) (any, error) {
	result := &Result{Root: IsRoot(pass), Summary: &Summary{}}
	if read, ok := pass.ResultOf[routes.Analyzer].(*routes.Result); ok {
		result.Routes = read.Table
	}
	if !report.InModule(pass.Pkg.Path()) {
		return result, nil
	}
	closure := carried(pass)
	own := summarise(pass, closure)
	packages := make([]*Package, 0, len(closure)+1)
	for _, carried := range closure {
		packages = append(packages, carried)
	}
	if own != nil {
		packages = append(packages, own)
	}
	sortPackages(packages)
	result.Summary = &Summary{Packages: packages}
	if own != nil {
		pass.ExportPackageFact(result.Summary)
	}
	return result, nil
}

func carried(pass *analysis.Pass) map[string]*Package {
	closure := map[string]*Package{}
	for _, imported := range pass.Pkg.Imports() {
		var summary Summary
		if !pass.ImportPackageFact(imported, &summary) {
			continue
		}
		for _, pkg := range summary.Packages {
			if _, held := closure[pkg.Path]; !held {
				closure[pkg.Path] = pkg
			}
		}
	}
	return closure
}
