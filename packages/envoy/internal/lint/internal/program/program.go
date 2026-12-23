// Package program summarises the programs of the module for the code rules that are about the
// Dispatch server's program as a whole: the order the copy lock is taken in, the writes a keyed
// route reaches, the writes and transactions a Legion daemon's write route reaches outside the
// fence's step, the raw query a /api/v2 handler reads, the decision-block check a route reaches,
// the projected tables a store write covers, and the fixture writers the server
// imports. Those rules read one call graph of each root (IsRoot) from its source: every function,
// method and function literal of the module's packages in the root's closure, read from their
// non-test files. The closure of a main package is every package its non-test files import,
// directly or through another; the closure of a package's test variant or external test package
// holds besides every package its test files import, test helpers among them, so a rule judged
// there reads those helpers' functions too. Each call is resolved to what the type checker says
// it names, an interface method call to the method of every type of the closure, an instance of a
// generic type the closure's source makes among them, that implements the interface the call is
// made through (the interface type of the value the method is selected on, or the one that
// declares the method where that value is of no interface type), and a call through a variable or
// a field to every function the closure stores in it; and each function body is read in path
// order.
//
// A go vet pass sees one package, so the graph is carried as a package fact: the pass of each
// package of the module exports a Summary of its own non-test files and of every package the
// facts of its imports carry. A package fact reaches only the direct importers of its package, so
// each package carries its whole closure forward. A summary keeps a function only where it holds
// an effect a rule reads or a flow a rule follows (the functions it returns, the parameters it
// stores in a field, and where each context it passes, returns or begins a transaction on comes
// from), calls or returns a function a summary keeps, calls an interface method or a function
// value, or serves a route, so it grows with what the rules read rather than with the
// package; it keeps besides the checks a rule names (api's blockBoundError, itemblocks.Check), so
// a rule can tell one gone, and the declared function whose body holds a literal it keeps, which
// names the literal. A file whose name ends _test.go adds nothing to a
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
	// Strings are the keys of the variables and fields a call or a store names, and the
	// signatures of the methods of Types and Interfaces, each once.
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
	// Functions is each function the summary keeps, in the order of the files and of each
	// file's source, a function literal after the function whose body holds it.
	Functions []Function
	// Types is the pointer's method set of each package-level named type that is no interface
	// and has no type parameter, and of each instance of a generic named type of the module, no
	// interface, that an expression of the package's non-test files holds, whose method set holds
	// a function the summaries keep: the candidates an interface method call is resolved to.
	Types []Type
	// Interfaces are the interfaces whose methods a Value names.
	Interfaces []Interface
	// Stores is each variable or field the package's non-test files store a function in, and the
	// functions stored there that the summaries keep.
	Stores []Store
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
	// Carries is each parameter, by its index, whose value may be the SQL of a statement the
	// function sends: a pool's or an interface's statement whose SQL is the parameter, or a call
	// that hands it on as an argument whose value its callee carries, or to an interface method of
	// the module or a variable or field, whose callees only a root knows.
	Carries []int
	// Returns is each function a return statement of the body gives as a value that can run
	// something a rule reads: a literal written in place, or a function or method named as a
	// value. ReturnCalls is each call of Calls, by its index, whose result of a function type a
	// return statement gives: what that call returns, the function returns too.
	Returns     []Value
	ReturnCalls []int
	// Fills is each struct field of a function type a declared function's body, or the body of a
	// literal it holds, writes from one of the function's own parameters: the field holds what
	// each call of the function hands that parameter.
	Fills []Fill
	// ContextResults is where each context a return statement of a declared function gives for a
	// context.Context result comes from: by the result's place among those the signature
	// declares, or a call a return hands on whole. Begins is each transaction of the shared pool
	// (SharedPool) the body begins, its Begin or BeginTx or pgx's BeginFunc or BeginTxFunc handed
	// it, with where its context comes from; ContextFields each context the body writes to a
	// struct field of type context.Context.
	ContextResults []Origin
	Begins         []Begin
	ContextFields  []ContextField
	// RawQueries is each read of the raw query: the URL's Query method or RawQuery field, or the
	// http.Request's FormValue, Form and ParseForm. A field a plain assignment sets to nil, the
	// whole of its left side (r.Form = nil), is cleared and not read.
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

// Call is one call of a function's body.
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
	// Through is, for a call through a parameter of a function of the package (write(ctx), write
	// retryRecord's parameter), that parameter; Func 0 for any other call.
	Through ParamRef
	// Returning is each argument of a function type that is a call of Calls: the call is handed
	// what that call returns.
	Returning []ArgCall
	// Contexts is each argument of type context.Context, and where it comes from.
	Contexts []ContextArg
}

// Held is an argument of a call, by its index, that is the calling function's parameter Param.
type Held struct {
	Arg, Param int
}

// ArgCall is an argument of a call, by its index, that is the call Call of the function's Calls.
type ArgCall struct {
	Arg, Call int
}

// ParamRef is the parameter Index, counted from 0, of the package's function Functions[Func-1].
type ParamRef struct {
	Func, Index int
}

// Fill is a struct field, Strings[Var] its key, that a function writes from its parameter Param.
type Fill struct {
	Param, Var int
}

// CallRef is the call Call of Functions[Func-1].Calls.
type CallRef struct {
	Func, Call int
}

// ContextArg is an argument of a call of type context.Context, by its index, and where it comes
// from.
type ContextArg struct {
	Index   int
	Origins []Origin
}

// Begin is one transaction of the shared pool a function begins, and where its context comes
// from.
type Begin struct {
	At      Pos
	Origins []Origin
}

// ContextField is a context a function writes to a struct field, Strings[Var] its key, and where
// it comes from.
type ContextField struct {
	Var     int
	Origins []Origin
}

// OriginKind is what a context comes from.
type OriginKind uint8

const (
	// FromRequest is a request's own context, http.Request.Context, a context
	// legion.WithTransactionStep gives the step the fence's check makes for a daemon's write
	// (legion.TransactionStep), or nil.
	FromRequest OriginKind = iota + 1
	// FromNothing is a context made from no request, What saying how: a call of a function of
	// no body in the module that takes no context (context.Background), a package variable, a
	// variable no assignment fills, legion.WithTransactionStep with a step that is no request's, or an
	// expression the summary does not follow.
	FromNothing
	// FromParam is a parameter of a function of the package, Param, named What.
	FromParam
	// FromField is a struct field, Strings[Var] its key, named What.
	FromField
	// FromCall is the context a call of a function of the module, Callee, returns, its context
	// arguments Args.
	FromCall
	// FromStep is legion.WithTransactionStep with the step legion.TransactionStepOf reads off the
	// context Of.
	FromStep
)

// Origin is one place a context may come from; a list of them is every place one expression's
// context may come from. A context that holds a request's values comes from no FromNothing.
// For a call of a function of no body in the module (another module's, package context's, a
// function value), the context it returns comes from its first context argument.
type Origin struct {
	Kind OriginKind
	// At is where the context is made, read or derived, in the body of the declared function
	// Functions[In-1]; In is 0 for a function literal of a package-level declaration.
	At   Pos
	In   int
	What string
	// Param is FromParam's parameter.
	Param ParamRef
	// Var is FromField's field, Strings[Var] its key.
	Var int
	// Callee and Args are FromCall's.
	Callee Value
	Args   []ContextArg
	// Of is FromStep's.
	Of []Origin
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
}

// Hand is a call of a function's Calls, by its index, and the argument, by its index, that hands
// it the parameter.
type Hand struct {
	Call, Arg int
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
)

// Arg is one argument of a call, and its text as package sqltext folds it, lower-cased with its
// whitespace collapsed; Known is false for an argument the fold cannot read. Param is the calling
// function's parameter the argument is, one the function never assigns, and -1 for any other.
type Arg struct {
	Index int
	Text  string
	Known bool
	Param int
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
// it, lower-cased with its whitespace collapsed; Known is false where the fold cannot read it.
type SQL struct {
	Param int
	Text  string
	Known bool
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

// Type is one named type and its pointer's method set: a type of the package by its name, or an
// instance of a generic type as types.TypeString writes it, each package but this one by its name.
type Type struct {
	Name    string
	Methods []Method
}

// Method is one method of a method set, by its Id (its name, qualified by its package's path
// where it is not exported) and its signature, Strings[Sig]. Func is the declared function that
// implements it on a Type, a Value's Func; 0 for a method of an Interface, and for one no
// summary keeps.
type Method struct {
	ID   string
	Sig  int
	Func int
}

// Interface is one interface whose methods a Value names: the interface type of the value a
// method is selected on, or, where that value is of no interface type, the interface that
// declares the method. A call of the method reaches the types that implement it.
type Interface struct {
	// Key is the interface type as types.TypeString writes it, each package by its path.
	Key string
	// Name is a named interface's name, "<package name>.<type name>"; empty for an interface
	// literal.
	Name string
	// Methods is its method set, sorted by ID.
	Methods []Method
}

// Store is one variable or field, Strings[Var] its key, and each function the package stores in
// it: Values, written in place or named, and what each call of Calls returns, a call the
// package's function bodies store the result of in a variable or field of a function type.
type Store struct {
	Var    int
	Values []Value
	Calls  []CallRef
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
