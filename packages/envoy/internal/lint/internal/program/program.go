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
	Path            string
	Name            string
	Files           []string
	Refs            []Ref
	Strings         []string
	Imports         []Import
	Declared        int
	Clause          Pos
	CopyLock        string
	CopyLockAt      Pos
	Bodies          []string
	Functions       []Function
	Types           []Type
	Interfaces      []Interface
	Stores          []Store
	DatabaseMethods []DatabaseMethod
	SourceSets      [][]Value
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
	At             Pos
	Calls          []Call
	Statements     []Statement
	Pools          []Pool
	Interfaces     []InterfaceStatement
	Assigned       []int
	Uses           []ParameterUse
	Carries        []int
	Returns        []Value
	ReturnCalls    []int
	ReturnParams   []int
	Fills          []Fill
	ContextResults []Origin
	Begins         []Begin
	ContextFields  []ContextField
	RawQueries     []Selector
	Builds         []Selector
	Projections    []Literal
	RuntimeWrites  []RuntimeWrite
	StoreWrites    []Selector
	DecisionChecks []Pos
	ReturnSources  []ReturnedValue
	Transfers      []Transfer
}

// Value names a callable, a variable or parameter holding one, an indexed call result, or
// SourceSets[Set-1], the callables of a composite literal or append result.
// DatabaseMethods[Database-1] retains invocation effects even without a function body.
type Value struct {
	Func       int
	Interface  int
	Method     int
	Database   int
	Var        int
	Param      ParamRef
	Result     *CallResult
	Set        int
	Unfollowed bool
}

// Call's arguments exclude the explicit receiver of a direct method expression.
// Saved method expressions retain their actual invocation arguments, including the receiver.
type Call struct {
	At         Pos
	Names      Value
	Var        int
	Expr       string
	Passed     []Value
	PassedAt   []int
	Handed     []int
	HandedAt   []int
	Field      int
	Flags      Flags
	After      []int
	Args       []Arg
	Arity      int
	Inside     []int
	Holds      []Held
	Through    ParamRef
	Returning  []ArgCall
	Contexts   []ContextArg
	ReadOnly   bool
	Receiver   *Receiver
	Source     Value
	Operands   []SourceArgument
	Conversion bool
	Builtin    bool
	Bound      Value
}

type Held struct {
	Arg, Param int
}

// ArgCall is an argument of a call, by its index, that is the call Call of the function's Calls.
type ArgCall struct {
	Arg, Call int
}

// ParamRef is the parameter Index, counted from 0, of the package's function Functions[Func-1];
// Index -1 is its receiver, where that is a function.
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

// CallResult selects one result of a call.
type CallResult struct {
	CallRef
	Index int
}

// ReturnedValue preserves the result position of a returned callable source.
type ReturnedValue struct {
	Index int
	Value Value
}

// Transfer names a source handed to storage or code whose invocation is not followed.
type Transfer struct {
	At           Pos
	Value        Value
	IfUnfollowed bool
}

// SourceArgument preserves the callable source and position of one invocation argument.
type SourceArgument struct {
	Index int
	At    Pos
	Value Value
}

// Receiver is a direct method expression's explicit receiver, before Call's normalized arguments.
type Receiver struct {
	Param  int
	Inside bool
}

// DatabaseMethod retains the receiver classification and invocation layout of a method value.
// Captured names an unassigned parameter captured as an interface method's bound receiver.
type DatabaseMethod struct {
	Name      string
	Pool      string
	Interface string
	Begin     bool
	Unbound   bool
	Captured  ParamRef
}

// ContextArg is an argument of a call of type context.Context, by its index as Call counts it, and
// where it comes from.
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
	// FromRequest is a request's own context, http.Request.Context, a context store.WithFenceStep
	// gives the step the fence's check makes for a daemon's write (legion.TransactionStep), or nil.
	FromRequest OriginKind = iota + 1
	// FromNothing is a context made from no request, What saying how: a call of a function of
	// no body in the module that takes no context (context.Background), a package variable, a
	// variable no assignment fills, a struct literal that sets no embedded context,
	// store.WithFenceStep with a step that is no request's, or an expression the summary does not
	// follow.
	FromNothing
	// FromParam is a parameter of a function of the package, Param, named What.
	FromParam
	// FromField is a struct field, Strings[Var] its key, named What.
	FromField
	// FromCall is the context a call of a function of the module, Callee, returns, its context
	// arguments Args.
	FromCall
	// FromStep is store.WithFenceStep with the step store.FenceStepOf reads off the context Of.
	FromStep
)

// Origin is one place a context may come from; a list of them is every place one expression's
// context may come from.
// For a call of a function of no body in the module (another module's, package context's, a
// function value), the context it returns comes from its first context argument. So does the one
// a clock returns from each method of clock.Clock that returns a context, called on an interface of
// package clock: the clock's contract decides it, not whichever implementation the program holds, a
// test double among them.
type Origin struct {
	Kind   OriginKind
	At     Pos
	In     int
	What   string
	Param  ParamRef
	Var    int
	Callee Value
	Args   []ContextArg
	Of     []Origin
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
}

type Hand struct {
	Call, Arg int
}

type Flags uint8

const (
	InGo Flags = 1 << iota
	InDefer
	Unordered
	ReadArgs
)

type Arg struct {
	Index int
	Text  string
	Known bool
	Param int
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
	Param int
	Text  string
	Known bool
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
	ID   string
	Sig  int
	Func int
}

type Interface struct {
	Key     string
	Name    string
	Methods []Method
}

// Store holds direct function values, function-returning Calls, and source operands copied into
// a variable or field; a write of a field is also a source of the variable written through, so a
// value handed on carries its fields' callables. Sources propagates database callables without
// widening other call graphs.
type Store struct {
	Var     int
	Values  []Value
	Calls   []CallRef
	Sources []Value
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
