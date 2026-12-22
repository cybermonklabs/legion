// Package program summarises the programs of the module for the code rules that are about the
// Dispatch server's program as a whole: the order the copy lock is taken in, the writes a keyed
// route reaches, the raw query a /api/v2 handler reads, the decision-block check a route reaches,
// the projected tables a store write covers, the fixture writers the server imports, and the
// refusals a write runs that the capability route must judge. Those rules read one call graph of
// each root (IsRoot) from its source: every function,
// method and function literal of the module's packages in the root's closure, read from their
// non-test files. The closure of a main package is every package its non-test files import,
// directly or through another; the closure of a package's test variant or external test package
// holds besides every package its test files import, test helpers among them, so a rule judged
// there reads those helpers' functions too. Each call is resolved to what the type checker says
// it names, an interface method call to the method of every type of the closure that implements
// it, and a call through a variable or a field to every function the closure stores in it; and
// each function body is read in path order.
//
// A go vet pass sees one package, so the graph is carried as a package fact: the pass of each
// package of the module exports a Summary of its own non-test files and of every package the
// facts of its imports carry. A package fact reaches only the direct importers of its package, so
// each package carries its whole closure forward. A summary keeps a function only where it holds
// an effect a rule reads, calls a function a summary keeps, calls an interface method or a
// function value, serves a route, or holds a literal it keeps (one a go statement runs among
// them), so it grows with what the rules read rather than with the package; it
// keeps besides the checks a rule names (api's blockBoundError, itemblocks.Check), so a rule can
// tell one gone, and the functions whose bodies hold a literal it keeps, which name the literal.
// A file whose name ends _test.go adds nothing to a
// summary, since the rules about the program judge non-test files alone, and a package of another
// module has none.
//
// The rules are judged in each root pass (IsRoot): the pass of a main package, and each pass
// whose files hold a _test.go file, which is how go vet runs a test package's diagnostics. A
// root reads the merged program of its closure from the Result (Result.Program), with each
// interface call and each call through a variable or field resolved to what that closure holds.
//
// Analyzer holds no rule and reports nothing. It stays out of lint.Analyzers: the multichecker
// runs it because the rules about the program require it.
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

// Analyzer summarises each package of the module and carries the summaries of its closure to the
// packages that import it.
var Analyzer = &analysis.Analyzer{
	Name:       "program",
	Doc:        "summarises the server program's functions, calls and effects for the code rules about the program as a whole; it holds no rule and reports nothing",
	Requires:   []*analysis.Analyzer{sqltext.Analyzer, routes.Analyzer},
	Run:        run,
	FactTypes:  []analysis.Fact{new(Summary)},
	ResultType: reflect.TypeFor[*Result](),
}

// IsRoot reports whether the pass is a root of the program rules: the pass of a main package, or
// a pass whose files hold a _test.go file. go vet runs a package's diagnostics on its test
// variant (the package with its internal test files) and on its external test package, each of
// which holds a _test.go file, and on a package that has no test file, and it runs every other
// variant for its facts alone. A pass none of whose files sits in the module's directory is no
// root: go vet never runs the main package a test binary generates, and a rule can place no
// report in its files.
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

// Report reports, in a root pass, a diagnostic at site, a place in a file of any package of the
// closure, through report.At; where site names no place report.At can put a diagnostic at (the
// zero Site of a Pos that names no file), it reports at the package clause of the pass's first
// file (report.Absence).
func Report(pass *analysis.Pass, site report.Site, format string, args ...any) {
	if err := report.At(pass, site, format, args...); err != nil {
		report.Absence(pass, token.NoPos, format, args...)
	}
}

// ReportUnread reports, in a root pass, each declaration of the route table the route reader
// could not read at all and each field it could not read of one that is one of fields
// (routes.Table.Unread), at its site: a rule that reads those fields from the table cannot judge
// such a route, and never passes it over. cannot is what the rule cannot tell then, as plain
// text that names the route as "the route" ("whether the route is keyed or what serves it"),
// which ends both messages.
func ReportUnread(pass *analysis.Pass, table *routes.Table, cannot string, fields ...string) {
	for unread := range table.Unread(fields...) {
		if unread.Field == "" {
			Report(pass, unread.Site, "the route reader cannot read a declaration of package api (%s), so the rule cannot tell %s", unread.Why, cannot)
			continue
		}
		Report(pass, unread.Site, "the route reader cannot read the %s of a route of package api (%s), so the rule cannot tell %s", unread.Field, unread.Why, cannot)
	}
}

// Result is what the summary gives the rules of one pass.
type Result struct {
	// Root is IsRoot of the pass.
	Root bool
	// Summary is the pass's package and every package of the module its closure holds: the
	// fact the pass exports, or, for a pass that holds no non-test file of the module (an
	// external test package), the packages its imports carry. It is empty for a package of
	// another module.
	Summary *Summary
	// Routes is the route table of package api the pass sees (routes.Result.Table); nil where
	// the pass's closure holds no api.
	Routes *routes.Table

	once    sync.Once
	program *Program
}

// Program is the merged program of the pass's closure, its calls resolved, built on the first
// call. A root pass reads it; any other pass need not build it.
func (r *Result) Program() *Program {
	r.once.Do(func() { r.program = newProgram(r.Summary.Packages) })
	return r.program
}

// Summary is the package fact: the summary of the package whose pass exports it and of every
// package of the module the facts of its imports carry. It holds no map, so it encodes to the
// same bytes on every run, which the vet driver's cached fact files and the analysis checker's
// check of a fact's encoding both need.
type Summary struct {
	// Packages is each package, sorted by path.
	Packages []*Package
}

func (*Summary) AFact() {}

// String renders the merged program the summary holds (Program.String), so a fact row of a test
// names what each function calls, what each call reaches through the packages the fact carries,
// and what each function does.
func (s *Summary) String() string {
	return newProgram(s.Packages).String()
}

// Package is the summary of one package of the module, read from its non-test files.
type Package struct {
	// Path and Name are the package's import path and its name.
	Path string
	Name string
	// Files are the paths, relative to the module directory, of the files a Pos names.
	Files []string
	// Refs are the functions of other packages, and the functions of this one the summary does
	// not keep, that a Value names.
	Refs []Ref
	// Strings are the keys of the variables and fields a call or a store names, what each census
	// site names, and the signatures of the methods of Types and Interfaces, each once.
	Strings []string
	// Imports is each import of a package of the module by the package's non-test files, in the
	// order of its files.
	Imports []Import
	// Declared is the number of function bodies the package's non-test files declare: its
	// functions and methods with a body, and every function literal.
	Declared int
	// Clause is the package clause of the package's first non-test file by name, where a rule
	// reports something the package lacks whose own declaration is gone too.
	Clause Pos
	// CopyLock is the statement the copy lock is taken with, the value of docs'
	// projectCopiesLock, lower-cased with its whitespace collapsed, in the summary of package
	// docs; empty in every other. CopyLockAt is that constant's declaration.
	CopyLock   string
	CopyLockAt Pos
	// Bodies are, in the summary of package api, the request types and union arms of its route
	// table that carry a JSON member body of type string or *string, each as types.TypeString
	// writes it, sorted: what the decision-block rule reads a route's body off, since the table
	// names each type alone. Empty in every other summary.
	Bodies []string
	// Codes are, in the summary of CodePackage, the package-level variables its non-test files
	// declare with a call of a function of the package, in the order of the files and of each
	// file's source: what the capability census reads each API code's names and status off.
	// Empty in every other summary.
	Codes []Code
	// Functions is each function the summary keeps, in the order of the files and of each
	// file's source, a function literal after the function whose body holds it.
	Functions []Function
	// Types is the method set of each package-level named type that is no interface and has no
	// type parameter, and whose method set holds a function the summaries keep: the candidates
	// an interface method call is resolved to.
	Types []Type
	// Generics is the same for each such type with type parameters, by its origin, where a method
	// whose signature names a type parameter has an empty signature, which matches any: a call of
	// an interface method is resolved to such a type's method too where an instantiation can match
	// the interface's method set.
	Generics []Type
	// Interfaces are the interfaces whose methods a Value names.
	Interfaces []Interface
	// Conversions is each conversion the package's non-test files make to a named interface of the
	// module (refactor/satisfy's constraints, and each type assertion and type switch case to one):
	// the capability census follows a call of a method of such an interface only while no type
	// outside the module can be its value.
	Conversions []Conversion
	// Converted is each named type of the module that a declaration of the package's non-test
	// files converts to an interface, its own or its pointer, implicitly or not
	// (refactor/satisfy's constraints, which equal ssa's MakeInterface and ChangeInterface), or
	// gives a generic function or type as a type argument, which its body may convert. Func is the
	// declared function that holds it, a Value's Func, also for a conversion in a function literal
	// of its body; 0 for a package-level declaration and for a function no summary keeps. The
	// capability census admits such a type as the value of an interface declared outside the
	// module only where a function the route walks, or one no route walks, converts it.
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
	// Through is each declared function of the package, kept or not, whose body or a function of
	// the module it hands a parameter to can change what that parameter reaches, hands it to a
	// call outside the module, or returns it (ThroughFunc), sorted by name; any other declared
	// function does none of these with any parameter (recordThrough). ThroughValues is each
	// Holding an open of theirs names (ThroughOpen), and ThroughTypes each named type the package
	// declares whose values can hold more than themselves, sorted by name (ThroughType);
	// ThroughOutside is each named type outside the module, by "<path>.<name>", that one of these
	// stops at, or an interface one of them reads through, and that no package of the closure
	// records, sorted by it, so each is recorded once in the module.
	Through        []ThroughFunc
	ThroughValues  []ThroughValue
	ThroughTypes   []ThroughType
	ThroughOutside []ThroughType
}

// Sentinel is a package-level error variable, Strings[Var] "<path>.<name>", and where its
// declared value comes from; a result of a call is unread, named by its call.
type Sentinel struct {
	Var  int
	From []Read
}

// Pos is a place in one of the package's files, Files[File], its line and its column as
// token.Position counts them. Package.Site names it as a report.Site.
type Pos struct {
	File, Line, Column int
}

// Ref is a function of a package by its package's path and its name in that package: "F", or
// "Recv.M" for a method, Recv its receiver's type name.
type Ref struct {
	Path, Name string
}

// Import is one import of a package of the module.
type Import struct {
	Path string
	At   Pos
}

// Function is one function the summary keeps: a function or method with a body, or a function
// literal.
type Function struct {
	// Name is a declared function's name in its package, "F" or "Recv.M" (astread.FuncName);
	// empty for a literal.
	Name string
	// Receiver is a method's receiver: its base type's name (astread.Receiver), with a '*' before
	// it for a pointer receiver, "*server" or "Service"; empty for a function and a literal.
	Receiver string
	// Declaring is, for a literal, the index + 1 in Functions of the declared function whose body
	// holds it, which the summary keeps with it; 0 for a literal of a package-level declaration
	// and for a declared function.
	Declaring int
	// Ordinal is, for a literal, its place among every function literal of its declaring
	// function, at any depth and in source order, counted from 1; for a literal of a
	// package-level declaration, its place among the package-level literals of its file. The
	// summary keeps only some literals, so the capability census names a literal by this place
	// ("the function literal #2 in docs.Service.Join"), which no edit above the literal moves. 0
	// for a declared function.
	Ordinal int
	// Code is, for a literal, the hash of its code (LiteralCode), which an entry of the capability
	// census that names the literal by its place pins, so another literal an edit moves to that
	// place fails the entry; empty for a declared function.
	Code string
	// At is the declaration's func keyword, or the literal's.
	At Pos
	// Calls is each call of the function's own body (not of a literal inside it, a function of
	// its own) that can run a function the summaries keep: first the calls the path walk reads,
	// in the order it first reads them, then the calls of go and defer statements and any other
	// it does not read, in source order.
	Calls []Call
	// Statements is each statement of the body whose text an effect is read from.
	Statements []Statement
	// Pools is each call of a statement method on a pool or a connection: a method Exec, Query,
	// QueryRow, SendBatch, CopyFrom, Begin, BeginTx or BeginFunc of a named type that is no
	// interface, whose first parameter is a context.Context.
	Pools []Pool
	// Interfaces is each statement sent through an interface that may hold a bare pool
	// (mayHoldPool): a call of a method Exec, Query or QueryRow of such an interface whose second
	// parameter is a string, a pool's own statement methods being Pools'.
	Interfaces []InterfaceStatement
	// Assigned is each parameter, by its index, a declared function's body assigns or takes the
	// address of anywhere, its function literals' bodies included: a statement sent on it, or SQL
	// read from it, there may not be what the caller passed.
	Assigned []int
	// Uses is how a declared function's body uses each of its parameters of a function type, but
	// a variadic one: the parameter by its index, the calls of it and the calls it is handed on
	// to, and whether those are its every use.
	Uses []ParameterUse
	// Value is, for a literal, how the function whose own body holds it (Within) uses it as a value
	// (ValueUse); a literal of a package-level declaration follows none. Results is how the body
	// uses each func result of its calls of a function or an interface method of the module
	// (ResultUse). The capability census reads a literal's parameter at each call of it that these
	// lead to, through each function it is returned from and handed to (ParameterUse).
	Value   ValueUse
	Results []ResultUse
	// Carries is each parameter, by its index, whose value may be the SQL of a statement the
	// function sends: a pool's or an interface's statement whose SQL is the parameter, or a call
	// that hands it on as an argument whose value its callee carries, or to an interface method of
	// the module or a variable or field, whose callees only a root knows.
	Carries []int
	// RawQueries is each read of the raw query: the URL's Query method or RawQuery field, or the
	// http.Request's FormValue, Form and ParseForm.
	RawQueries []Selector
	// Builds is each composite literal of a response writer of the package (a named type whose
	// pointer has methods Header, Write and WriteHeader, net/http's ResponseWriter's), by the
	// name its type is written with.
	Builds []Selector
	// Projections is each string literal that writes a projected table: an insert into, a
	// delete from or an update of one of the tables censustest.ProjectedColumns names. A
	// function of a package-level declaration has none, since the scan of those writes read
	// function declarations alone.
	Projections []Literal
	// RuntimeWrites is each write whose table is built at run time: the part of a + chain after
	// a literal ending at a write's head, or the argument of a fmt.Sprintf format verb at one. A
	// function of a package-level declaration has none.
	RuntimeWrites []RuntimeWrite
	// StoreWrites is each call of one of graphstore's writers (graphstoretest.WriteFunctions),
	// by the writer's name.
	StoreWrites []Selector
	// DecisionChecks is each call of api's blockBoundError over a call of itemblocks.Check, the
	// shared check of a body's decision block.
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

// Value is what a call names or a value is: a function (Func), or an interface method
// (Interface and Method).
type Value struct {
	// Func > 0 is Functions[Func-1] of the package; Func < 0 is Refs[-Func-1]; 0 is none.
	Func int
	// Interface > 0 is Interfaces[Interface-1], and Method the index of the method in its
	// Methods.
	Interface int
	Method    int
}

// Call is one call of a function's body, a range statement's call of the func value it ranges
// over among them (RangeCall): at the range keyword, with one argument, the loop body as its
// yield, which Funcs reads as inert.
type Call struct {
	At Pos
	// Names is the function or the interface method the call names, or the literal it calls in
	// place; zero for a call through a variable or a field, a conversion, a builtin.
	Names Value
	// Var > 0 is the variable or field the call runs, Strings[Var-1] its key.
	Var int
	// Expr is the call's function as the source writes it, where Names names no function or
	// method (a call through a variable or a field, a literal called in place).
	Expr string
	// Passed is each function passed as an argument, which the call may run, and PassedAt the
	// index of the argument that passes each.
	Passed   []Value
	PassedAt []int
	// Handed is each variable or field of a function type passed as an argument, Strings[v-1]
	// its key for each v, and HandedAt the index of the argument that passes each: the call is
	// handed every function the closure stores in it.
	Handed   []int
	HandedAt []int
	// Field is, for a call of a method through a struct field (s.detached.Go(…)), the field,
	// Strings[Field-1] its key; 0 for any other call.
	Field int
	// Flags mark a call of a go or a defer statement, a call the path walk does not read, and a
	// call whose arguments Args reads.
	Flags Flags
	// After is each call of the function that can come before this one on some path, as the
	// path walk reads the body: runs [After[0], After[1]), [After[2], After[3]) … of indices
	// into the function's Calls.
	After []int
	// Args is each string argument whose text a statement may be read from: on a call of a
	// function that may send a statement whose SQL is one of its parameters, or that is passed
	// one, of a method of an interface of the module, or through a variable or field. Such a call
	// is marked ReadArgs.
	Args []Arg
	// Arity is the number of arguments the call passes.
	Arity int
	// Inside is each argument, named by a variable or a field, of a type that runs a statement
	// inside a transaction (runsInside); Holds each argument that is one of the calling
	// function's own parameters, of an interface that may hold a bare pool (mayHoldPool), that
	// the function never assigns.
	Inside []int
	Holds  []Held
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

// Held is an argument of a call, by its index, that is the calling function's parameter Param.
// For a row a QueryRow answers (Call.Rows' Param -1), Strings[Statement] is what a stop of the
// calling function pins its statement by (Sink.rowPin): its hash, or "built <index>" for one built
// at run time; empty where neither can.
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

// InterfaceStatement is one statement sent through an interface that may hold a bare pool.
type InterfaceStatement struct {
	At Pos
	// Method is the method as the interface names it, Strings[Method]:
	// "<interface as types.TypeString writes it>.<method>".
	Method int
	// Receiver is the function's own parameter the statement is sent on, one it never assigns;
	// -1 where the statement is sent on any other value.
	Receiver int
	// SQL is the statement's SQL, its second argument.
	SQL SQL
}

// ParameterUse is how a declared function's body uses its parameter Param.
type ParameterUse struct {
	Param int
	// Calls are the calls of the parameter, by their indices in the function's Calls; Hands each
	// call that is handed the parameter as an argument.
	Calls []int
	Hands []Hand
	// Followed is whether those are the parameter's every use in the body: one stored, returned,
	// or read in a function literal is none of them.
	Followed bool
	// Answers is whether a result of the parameter's function type can hold an error
	// (HoldsError), so the function a caller passes there can answer a refusal.
	Answers bool
}

// Hand is a call of a function's Calls, by its index, and the argument, by its index, that hands
// it the parameter.
type Hand struct {
	Call, Arg int
}

// ThroughFunc is a declared function of the package, by Function.Name, and each of its
// parameters what its body does with what it reaches (Package.Through).
type ThroughFunc struct {
	Name   string
	Params []ThroughParam
}

// ThroughParam is a parameter of a ThroughFunc, by its index, -1 for the receiver, of a type a
// copy of which shares memory with the caller's value (SharesMemory), and what the body, its
// function literals' included, and each function of the module it hands the parameter to do with
// the memory the caller's value reaches below the copy (ReadThrough, ThroughRead.Depths). Writes
// is set where one of them writes that memory, stores what reaches it where no variable of the
// body holds it (a package-level variable, a channel, a method value, a literal's result), or
// hands it to a call of a func value, of a function the module declares with no body or of a type
// parameter's method, or to a call outside the module that is handed a func value besides; At is
// the first such place in the package, and Depth the deepest below the value the caller hands it
// that such a write can reach (1 for the value's own pointee; unbounded past what the read can
// count). Opens is each call it is handed to whose code the summary does not read (ThroughOpen).
// Returns is set where a result of the function can hold what the parameter reaches.
type ThroughParam struct {
	Param   int
	Writes  bool
	At      Pos
	Depth   int
	Opens   []ThroughOpen
	Returns bool
}

// ThroughOpen is a call whose code the summary does not read that a ThroughParam's parameter is
// handed to: Callee, Strings[Callee], a function or a method outside the module by TextName, or a
// method of an interface by "<interface>.<method>", the interface's marker being
// Strings[Interface-1] (interfaceMarker), and Interface 0 for none; Param, the parameter of the
// callee's signature it is handed at, -1 for the receiver. Depth is how far below the value
// handed there the memory lies that the parameter's caller hands, 1 being the pointee of that
// caller's value, and Bound how far below the value handed there its type lets a write reach.
// Own is what the handed value holds, ThroughValues[Own], and Others what the call's other
// operands hold, ThroughValues[Others] (Holding).
type ThroughOpen struct {
	Callee, Interface   int
	Param, Depth, Bound int
	Own, Others         int
}

// ThroughValue is a Holding, each key and marker of its lists by its index in Strings.
type ThroughValue struct {
	Root, Objects, Contents, Interfaces, Returns, Instances []int
	Wide, Funcs                                             bool
}

// ThroughType is a named type the package declares, at package level or in a function, by its
// name, or, in Package.ThroughOutside, a named type outside the module, by "<path>.<name>": what a
// value of it holds past its own name (Value, Holding), and its pointer's method set: Names, each
// method's name, and Methods, each method of the module of it whose own record holds anything
// (Package.Through), by TextName, each by its index in Strings. An interface of the module is none,
// nor a type of a basic underlying type with no method, whose value holds itself alone.
type ThroughType struct {
	Name           string
	Value          ThroughValue
	Names, Methods []int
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

// Flags are the marks of a call.
type Flags uint8

const (
	// InGo marks a call of a go statement: the go'd call, and every call in its arguments.
	InGo Flags = 1 << iota
	// InDefer marks a call of a defer statement, likewise.
	InDefer
	// Unordered marks a call the path walk does not read: one of a go or a defer statement, or
	// one in a range statement's key or value.
	Unordered
	// ReadArgs marks a call whose string arguments Args holds.
	ReadArgs
	// InExit marks a call in the arguments of a call of os.Exit, which ends the process with
	// their value, so no path that runs it returns.
	InExit
)

// Arg is one argument of a call, and its text as package sqltext folds it, lower-cased with its
// whitespace collapsed; Known is false for an argument the fold cannot read, and Texts then each
// text it may hold where every value it takes is a constant (Sink.ConstantTexts), folded alike,
// which holds only while each package-level variable of TextVars holds its declared value.
// Param is the calling function's parameter the argument is, one the function never assigns, and
// -1 for any other.
type Arg struct {
	Index    int
	Text     string
	Known    bool
	Texts    []string
	TextVars []string
	Param    int
}

// StatementKind marks what a statement does.
type StatementKind uint8

const (
	// AdvisoryLock is a statement that takes an advisory lock (pg_advisory…), which the copy
	// lock is one of: a rule tells it by Package.CopyLock of docs.
	AdvisoryLock StatementKind = 1 << iota
	// PendingRow is an insert into, an update of or a delete from doc_settlements_pending.
	PendingRow
	// EventInsert is an insert into events.
	EventInsert
)

// Statement is one statement of a function, as package sqltext folds it.
type Statement struct {
	At    Pos
	Kinds StatementKind
	// Text is the statement's text for an advisory lock, lower-cased with its whitespace
	// collapsed; empty for any other.
	Text string
}

// Pool is one call of a statement method on a pool or a connection.
type Pool struct {
	At Pos
	// Receiver is the method's receiver type, "github.com/jackc/pgx/v5/pgxpool.Pool".
	Receiver string
	Method   string
	// ReadOnly marks a Begin, BeginTx or BeginFunc whose arguments name ReadOnly.
	ReadOnly bool
	// SQL is the statement of an Exec, a Query or a QueryRow that has one, its second argument;
	// nil for any other call.
	SQL *SQL
}

// SQL is the statement a call runs: one of its function's parameters that the function never
// assigns (Param, counted from 0, of a declared function), or its text as package sqltext folds
// it, lower-cased with its whitespace collapsed; Known is false where the fold cannot read it, and
// Texts then each text it may hold where every value it takes is a constant
// (Sink.ConstantTexts), folded alike, which holds only while each package-level variable of
// TextVars holds its declared value.
type SQL struct {
	Param    int
	Text     string
	Known    bool
	Texts    []string
	TextVars []string
}

// Selector is a place and a name read there.
type Selector struct {
	At   Pos
	Name string
}

// Literal is one string literal, its text unquoted; Raw marks a raw literal, whose text spans
// lines from At.
type Literal struct {
	At   Pos
	Text string
	Raw  bool
}

// RuntimeWrite is one write whose table is built at run time: its verb ("insert into", "delete
// from", "update"), the expression its table is named by, and the text after that table, each
// runtime part of it written as {expression}. At is the line of the write's head.
type RuntimeWrite struct {
	At    Pos
	Verb  string
	Table string
	Rest  string
}

// Type is one named type of the package and its pointer's method set.
type Type struct {
	Name    string
	Methods []Method
}

// Method is one method of a method set, by its Id (its name, qualified by its package's path
// where it is not exported) and its signature, Strings[Sig]. Func is the declared function that
// implements it on a Type, a Value's Func; 0 for a method of an Interface, and for one no
// summary keeps. Promoted is, for a method of a Type that an embedded interface answers, that
// interface as types.TypeString writes it: the value of the embedded field runs it.
type Method struct {
	ID       string
	Sig      int
	Func     int
	Promoted string
}

// Interface is one interface whose methods a Value names.
type Interface struct {
	// Key is the interface type as types.TypeString writes it, each package by its path.
	Key string
	// Name is a named interface's name, "<package name>.<type name>"; empty for an interface
	// literal.
	Name string
	// Within is the named interface a call's operand has where that embeds this one, as
	// types.TypeString writes it, and empty where the operand has this one: only a type that
	// implements Within runs the call, so a call of hash.Hash's Write reaches no other io.Writer.
	Within string
	// Methods is its method set, sorted by ID, or Within's where Within is set.
	Methods []Method
}

// Store is one variable or field of a func type, or of a slice, an array or a map of them,
// Strings[Var] its key, and what the package's non-test files write in it: Values each function a
// write names, a literal the summary keeps none of by its Ref (literalRef), Params each parameter
// a write stores, which its function never assigns, Results each result of a call a write stores,
// one value of a multi-value assignment among them, Copies each variable or field whose value a
// write copies there (Strings[Copies[i]], its key), as a local the write stores is read back to
// where its value comes from, Inert whether a write stores the result of a call of a function
// outside the module, which runs nothing a rule reads, as ReadInert says, and Open whether a write
// stores anything else or takes its address. Passed is each argument of an interface type or of a
// named type of the module with methods given to a call outside the module whose result a write
// stores (ReadArgument), whose methods that code can run; an argument of a func type is stored as
// the func value it is. Strings[Elem-1] is the func type of a slice's, an array's or a map's
// elements, whose writes through any other slice OpenElements holds; 0 for a func. Map marks func
// values a map holds at some depth, which a read finds by a key the summary does not read.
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

// carried is every package the facts of the pass's imports carry, by path.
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
