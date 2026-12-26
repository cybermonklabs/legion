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
	Path                     string
	Name                     string
	Files                    []string
	Refs                     []Ref
	Strings                  []string
	Imports                  []Import
	Declared                 int
	Clause                   Pos
	CopyLock                 string
	CopyLockAt               Pos
	Bodies                   []string
	Codes                    []Code
	Functions                []Function
	Types                    []Type
	Generics                 []Type
	Interfaces               []Interface
	Conversions              []Conversion
	Converted                []Converted
	Stores                   []Store
	OpenElements             []int
	RetainedOpen             []int
	Sentinels                []Sentinel
	Contexts                 []int
	Rows                     []int
	Texts                    []TextFunc
	Declarations             []TextDeclaration
	TextInitializations      []TextInitialization
	CollectionEffects        []CollectionEffect
	CollectionHooks          []CollectionHook
	CollectionReceiverFields []CollectionReceiverField
	Hashes                   []TextHash
	Taken                    []string
	Unkept                   []UnkeptFunc
	Idle                     []string
	AssignedVars             []string
	FieldLiterals            []FieldLiteral
	FieldStores              []string
	Maps                     []TextMap
	MapWrites                []string
	CalledExported           []string

	encoding *packageRecord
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
	Census         []CensusSite
	Returns        []Returned
	FuncReturns    []Returned
	Variadic       int
	Signed         bool
	CarriesOut     []string
	RowStatements  []RowStatement
	Assigns        []int
	Shape          Shape
	Unwraps        int
	Within         int
	Goes           bool
	Outside        []OutsideCall
	Rewrites       []Rewrite
	Derives        []Selector
	Works          []Work
	Names          []string
	PinSent        []Text
}

// CensusSite is one place of a function's own body the capability census reads.
type CensusSite struct {
	At     Pos
	Kind   CensusKind
	Name   int
	Leaves Leave
	Type   int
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
	// TupleArgs keeps syntactic Arity usable for matching without treating a tuple's unrecorded
	// actual arguments as absent.
	TupleArgs        bool
	Inside           []int
	Holds            []Held
	Rows             []Held
	InertVariadic    bool
	ForwardsVariadic int
	Errors           []ArgFrom
	Funcs            []ArgFrom
	Through          []Read
	Arguments        []Read
	Kept             []Kept
	From             Pos
	Reads            bool
	Hooks            []CallHook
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
	Answers  bool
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

// Store is what the writes of a package put in one variable or field. Retained marks elements of
// a variadic slice of package-level, nongeneric named functions, which keeps the caller's backing
// array. Package.RetainedOpen holds mutations and escapes by the unaliased element type's name.
type Store struct {
	Var      int
	Values   []Value
	Params   []StoredParam
	Results  []StoredResult
	Copies   []int
	Passed   []Read
	Inert    bool
	Open     bool
	Elem     int
	Map      bool
	Retained bool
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
