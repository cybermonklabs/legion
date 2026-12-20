package program_test

import (
	"go/token"
	"path/filepath"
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

// A function stored in another package's variable, and a literal stored in its struct field,
// are reached by the calls through them wherever a summary holds both the call and the store.
func TestAStoredFunctionIsReached(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), program.Analyzer,
		"github.com/sjawhar/envoy/internal/hooks",
		"github.com/sjawhar/envoy/internal/rooms")
}

// The path order of each call: an if's, a for's, a range's, a switch's and a select's branches
// merged, a path ended at a return and at a panic, a loop's body read twice, a go and a defer
// statement passed over, and an argument's call before the call it is passed to.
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
