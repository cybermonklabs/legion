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
	Path               string
	Name               string
	Files              []string
	Refs               []Ref
	Strings            []string
	Imports            []Import
	Declared           int
	Clause             Pos
	RegistryStatements []RegistryStatement
	RegistryUnlocks    []RegistryStatement
	Bodies             []string
	Functions          []Function
	Types              []Type
	Interfaces         []Interface
	Stores             []Store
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
	Embeds         []InterfaceStatement
	Assigned       []int
	Uses           []ParameterUse
	Carries        []int
	RawQueries     []Selector
	Builds         []Selector
	Projections    []Literal
	RuntimeWrites  []RuntimeWrite
	StoreWrites    []Selector
	DecisionChecks []Pos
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
}

type Held struct {
	Arg, Param int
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
	Index    int
	Text     string
	Known    bool
	Registry RegistrySQL
	Param    int
}

type StatementKind uint8

const (
	CopyLock StatementKind = 1 << iota
	PendingRow
	EventInsert
)

type Statement struct {
	At    Pos
	Kinds StatementKind
}

type RegistryStatement struct {
	At    Pos
	Text  string
	Known bool
}

type Pool struct {
	At       Pos
	Receiver string
	Method   string
	ReadOnly bool
	SQL      *SQL
}

type RegistrySQL uint8

const (
	RegistryTake RegistrySQL = iota + 1
	RegistryUnlock
)

type SQL struct {
	Param    int
	Text     string
	Known    bool
	Registry RegistrySQL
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

type Store struct {
	Var    int
	Values []Value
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
