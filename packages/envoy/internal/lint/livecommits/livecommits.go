// Package livecommits holds the rule that every call of internal/dispatch/docs that can commit into
// a document is accounted for: each such call in a non-test file of the package sits in a function
// that a row of TestEveryCommitIntoALiveRoomIsClassifiedOnce exercises (the exercises of the rows
// liveCommitRows returns, internal/dispatch/docs/commit_classification_test.go), in a function that
// commits into a document that is no room's (NonRoomCommitSites), or is a Server.Apply or a
// transaction that CommitNothingApplies or CommitNothingTransactions lists and whose callback
// commits nothing.
//
// Every commit into a live room is classified once, by room instance and commit position, and that
// test holds the class each path into a live room gets against a replay of the room's own commits.
// A path into a room that no row drives is held by no check, so a new writer into a room takes a
// row, or says why it needs none.
//
// A call that can commit into a document is known by its name: an Apply selected on a field srv
// (Server.Apply), a call of applyCaptured, applySuppressed, applyRemoteBatch, publishLiveUpdate,
// rewriteLive or rewriteLiveWith by its bare name or as a method, ygo's ApplyGuardedUpdateV1, a
// call selected on crdt whose name starts ApplyUpdate, and a ygo transaction (Transact, TransactE,
// TransactContext, TransactContextE). A call is keyed by its top-level declaration: a function by
// its name, a method as Recv.Name, a call outside every function as "package scope". A row's
// exercises are read from a list of string constants, a package-level variable that holds one, an
// append of such lists and constants, and a row written by position; rows are the literals in the
// body of liveCommitRows. A listed Server.Apply commits nothing where its callback, its third
// argument, is a function literal that names its second parameter, the transaction, _ or nothing,
// and calls no call that can commit and no writer, the last name of a function a row exercises. A
// listed transaction commits nothing where its callback, its first argument, is an empty function
// literal whose parameter is _ or unnamed.
//
// The rule reads each non-test file of docs whose package clause names docs, those the build leaves
// out (pass.IgnoredFiles) among them. The rows are a test file's, so the rule is judged in the pass
// of docs whose files hold its test files; the package's plain pass reports nothing. It reports
// each call that can commit and that nothing above holds, and each listed call whose callback can
// commit, at the call; a row whose exercises it cannot read, at them; and a test pass whose files
// declare no liveCommitRows, a package whose non-test files hold no call that can commit, and a
// non-test file the build leaves out that it cannot parse, at the package clause of the package's
// first file.
//
// A vet result's cache key holds only the files the build compiles, so a warm GOCACHE hides a
// change to a file the build leaves out: go vet reuses the package's result, and the rule does not
// read the changed file. A local run therefore uses an empty GOCACHE, as the Bazel test
// //packages/envoy:code_rules_vet does, with a GOCACHE of its own under its TEST_TMPDIR:
//
//	dir=$(mktemp -d) && go build -o "$dir/code-rules" ./cmd/code-rules && GOCACHE=$dir/cache go vet -vettool="$dir/code-rules" ./...; rc=$?; rm -rf -- "$dir"; [ "$rc" -eq 0 ]
package livecommits

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each call of a non-test file of package docs that can commit into a document and
// that no row of the classification test, no document that is no room's and no listed call that
// commits nothing holds, and each listed call whose callback can commit.
var Analyzer = &analysis.Analyzer{
	Name: "livecommits",
	Doc:  "reports a call of a non-test file of internal/dispatch/docs that can commit into a document and sits in no function a row of TestEveryCommitIntoALiveRoomIsClassifiedOnce exercises, no function of NonRoomCommitSites, and no listed Server.Apply or transaction whose callback commits nothing",
	Run:  run,
}

const (
	// docsPackage is the package whose files and rows the rule reads.
	docsPackage = report.ModulePath + "/internal/dispatch/docs"
	// docsName is the package clause of the files the rule reads.
	docsName = "docs"
	// rowsFunction is the test file's function that returns the rows, rowType the type of a row, and
	// exercisesField the field of a row that names the functions it exercises.
	rowsFunction   = "liveCommitRows"
	rowType        = "liveCommitRow"
	exercisesField = "exercises"
	// classificationTest is the test that runs the rows.
	classificationTest = "TestEveryCommitIntoALiveRoomIsClassifiedOnce"
	// packageScope is the key of a call outside every function.
	packageScope = "package scope"
	// serverApply is the name a call of Server.Apply goes by.
	serverApply = "srv.Apply"
)

// commitCallNames are the calls that commit into a document by name: the service's writers into a
// room, the rewrites under its repairs, and ygo's restore of guarded structs, whose landing commits
// what it restored once its group is complete (crdt.Doc.ApplyGuardedUpdateV1).
var commitCallNames = []string{"applyCaptured", "applySuppressed", "applyRemoteBatch", "publishLiveUpdate", "rewriteLive", "rewriteLiveWith", "ApplyGuardedUpdateV1"}

// transactionCallNames are ygo's transactions (crdt/doc.go, Transact, TransactE and the
// TransactContext forms).
var transactionCallNames = []string{"Transact", "TransactE", "TransactContext", "TransactContextE"}

// NonRoomCommitSites are the functions of package docs whose commit calls commit into a document
// that is no room's, with the document and where it comes from.
var NonRoomCommitSites = map[string]string{
	"Service.writeStoredState":      "a live write's stored state, rebuilt for a later operation",
	"applyWriteUpdates":             "the write's stored state or its shadow's rebuilt state",
	"Service.writeStateDocument":    "the loss check's private copy of a live write's state",
	"Service.lossJudgementDocument": "the loss check's private state with a cold room merged into it",
	"roomShadow.rebuilt":            "the write's state rebuilt from its stored prefix",
	"applyToShadow":                 "the shadow's rebuilt state",
	"storedHistoryHolds":            "a document of the stored history it folds",
	"stateTree":                     "a fresh copy of a read point's encoded state",
	"refuseUndecodable":             "a fresh copy of the write's fork's encoded state",
	"refuseUnwritableRetry":         "a placement trial's private clone of the write's fork",
	"Service.rebuildFork":           "the write's fork it rebuilds",
	"lostWithSharedUpdates":         "a scratch document of the write's base and the answers",
	"Service.mergedSinceRead":       "a scratch document merging the write's fork with the stored state",
	"Service.applyLiveOperation":    "the write's fork",
	"Service.applyMargin":           "the margin write's fork",
	// The decisions step's three writes rewrite the fork applyDecisionsStep's applyLiveOperation
	// hands their callback; the room takes the write's publish (publishLiveWrite).
	"issueRestore.writeDecisionsDocument":         "the decisions step's write's fork (applyDecisionsStep)",
	"issueRestore.writeSpec":                      "the decisions step's write's fork (applyDecisionsStep)",
	"issueRestore.writePresentDocuments":          "the decisions step's write's fork (applyDecisionsStep)",
	"Service.ReplaceText":                         "a scratch document of the replacement",
	"Service.storedWithUpdates":                   "a stored document's decode with the room's unstored updates",
	"refuseUpdateItemCap":                         "a fresh copy of the update it checks",
	"roomShadow.applyLocked":                      "a write's shadow, a fork of the room",
	"Service.lostAtStoredHead":                    "a stored document's decode",
	"AppendRenderOnlySchemaViolationForTest":      "a fresh document whose update it appends to the store",
	"AppendStoredChangeForTest":                   "a stored document's decode, written back to the store",
	"appendSchemaInvalidUpdate":                   "a fresh document whose update it appends to the store",
	"appendTextEmbed":                             "a stored document's decode, written back to the store",
	"encodeDocumentTreeHolding":                   "a fresh document it encodes a tree from",
	"servicePersistenceAdapter.StoreUpdateStored": "a fresh copy of the update it checks",
	"restoreGuardedScratch":                       "a scratch copy of a stored history that a read materializes with its guarded part",
}

// CommitNothingApplies are the functions of package docs whose Server.Apply commits nothing to the
// room: each callback leaves its transaction parameter unnamed and makes no transaction, no apply
// and no call of a writer, which the rule reads.
var CommitNothingApplies = []string{
	"Service.warmLiveDocument", "settlement.take", "Service.docTree", "Service.VerifyMark",
	"Service.captureLiveTextAndAuthors", "Service.closeRoomInstance", "Service.retireSettlementRoom",
}

// CommitNothingTransactions are the functions of package docs whose transaction commits nothing to
// the room: each callback is an empty function literal leaving its transaction parameter unnamed.
var CommitNothingTransactions = []string{
	"roomRendering.dropLogBase",
}

// site is one call that can commit into a document: its name, the declaration that holds it and
// the call.
type site struct {
	call     string
	function string
	expr     *ast.CallExpr
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != docsPackage {
		return nil, nil
	}
	var source, tests []*ast.File
	for _, file := range pass.Files {
		if isTest(pass.Fset.File(file.Pos()).Name()) {
			tests = append(tests, file)
			continue
		}
		source = append(source, file)
	}
	if len(tests) == 0 {
		return nil, nil
	}
	exercised, ok := exercisedFunctions(pass, tests)
	if !ok {
		return nil, nil
	}
	read := func(name string) bool { return !isTest(name) }
	for file := range astread.IgnoredFiles(pass, parser.SkipObjectResolution, "a file", read) {
		if file.Name.Name == docsName {
			source = append(source, file)
		}
	}
	sites := commitSites(source)
	if len(sites) == 0 {
		report.Absence(pass, token.NoPos, "the non-test files of package docs hold no call that can commit into a document, so the rule holds no commit to a row: where the commit calls were renamed, name the new ones among the rule's commit calls")
		return nil, nil
	}

	writers := slices.Concat(commitCallNames, transactionCallNames)
	for function := range exercised {
		writers = append(writers, function[strings.LastIndex(function, ".")+1:])
	}
	for _, s := range sites {
		var reason, list string
		switch {
		case exercised[s.function], NonRoomCommitSites[s.function] != "":
			continue
		case s.call == serverApply && slices.Contains(CommitNothingApplies, s.function):
			reason, list = applyCallbackWrites(s.expr, writers), "CommitNothingApplies"
		case slices.Contains(transactionCallNames, s.call) && slices.Contains(CommitNothingTransactions, s.function):
			reason, list = emptyTransactionWrites(s.expr), "CommitNothingTransactions"
		default:
			report.Reportf(pass, s.expr.Pos(), "the call of %s in %s maps to no row of %s, no listed document that is no room's and no listed call that commits nothing: add a row that drives %s into a live room and name it in the row's %s, or, where it commits into a document that is no room's, name it in livecommits.NonRoomCommitSites with that document",
				s.call, s.function, classificationTest, s.function, exercisesField)
			continue
		}
		if reason != "" {
			report.Reportf(pass, s.expr.Pos(), "the call of %s in %s is listed as one that commits nothing (livecommits.%s), but %s: drop it from that list, and add a row of %s that drives %s and name it in the row's %s",
				s.call, s.function, list, reason, classificationTest, s.function, exercisesField)
		}
	}
	return nil, nil
}

// isTest is whether the file named name is a test file.
func isTest(name string) bool {
	return strings.HasSuffix(name, "_test.go")
}

// exercisedFunctions is each function a row of liveCommitRows exercises, read from the rows
// written in its body. A test pass with no liveCommitRows is reported at the package clause of the
// package's first file, and ok is false; a row whose exercises the rule cannot read is reported at
// them, and holds no function.
func exercisedFunctions(pass *analysis.Pass, tests []*ast.File) (exercised map[string]bool, ok bool) {
	var rows *ast.FuncDecl
	for _, file := range tests {
		for _, declaration := range file.Decls {
			if function, isFunction := declaration.(*ast.FuncDecl); isFunction && function.Recv == nil && function.Name.Name == rowsFunction && function.Body != nil {
				rows = function
			}
		}
	}
	if rows == nil {
		report.Absence(pass, token.NoPos, "no test file of package docs declares %s, so no call that can commit into a document is held to a row of %s", rowsFunction, classificationTest)
		return nil, false
	}
	exercised = map[string]bool{}
	ast.Inspect(rows.Body, func(node ast.Node) bool {
		literal, isLiteral := node.(*ast.CompositeLit)
		if !isLiteral {
			return true
		}
		value := rowExercises(pass, literal)
		if value == nil {
			return true
		}
		names, readable := stringList(pass, value)
		if !readable {
			report.Reportf(pass, value.Pos(), "a row of %s whose %s the rule cannot read as string constants, a package-level list of them or an append of those, so no function it exercises is held to it", rowsFunction, exercisesField)
			return true
		}
		for _, name := range names {
			exercised[name] = true
		}
		return true
	})
	return exercised, true
}

// rowExercises is the value of the exercises field of literal, keyed or by position, where literal
// is a row; nil where it is no row or names no exercises.
func rowExercises(pass *analysis.Pass, literal *ast.CompositeLit) ast.Expr {
	named, ok := types.Unalias(pass.TypesInfo.TypeOf(literal)).(*types.Named)
	if !ok || named.Obj().Pkg() != pass.Pkg || named.Obj().Name() != rowType {
		return nil
	}
	shape, ok := named.Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	for index, element := range literal.Elts {
		if pair, isPair := element.(*ast.KeyValueExpr); isPair {
			if key, isIdent := pair.Key.(*ast.Ident); isIdent && key.Name == exercisesField {
				return pair.Value
			}
			continue
		}
		if index < shape.NumFields() && shape.Field(index).Name() == exercisesField {
			return element
		}
	}
	return nil
}

// stringList is the strings expression holds: a list of string constants, a package-level variable
// whose value is one, or an append of such lists and constants. ok is false for any other form.
func stringList(pass *analysis.Pass, expression ast.Expr) (names []string, ok bool) {
	switch expression := ast.Unparen(expression).(type) {
	case *ast.CompositeLit:
		for _, element := range expression.Elts {
			name, isString := astread.StringValue(pass, element)
			if !isString {
				return nil, false
			}
			names = append(names, name)
		}
		return names, true
	case *ast.Ident:
		variable, isVar := pass.TypesInfo.Uses[expression].(*types.Var)
		if !isVar || variable.Parent() != pass.Pkg.Scope() {
			return nil, false
		}
		value := astread.Value(pass.Files, expression.Name)
		if value == nil {
			return nil, false
		}
		return stringList(pass, value)
	case *ast.CallExpr:
		function, isIdent := ast.Unparen(expression.Fun).(*ast.Ident)
		if !isIdent || len(expression.Args) == 0 {
			return nil, false
		}
		if builtin, isBuiltin := pass.TypesInfo.Uses[function].(*types.Builtin); !isBuiltin || builtin.Name() != "append" {
			return nil, false
		}
		names, ok = stringList(pass, expression.Args[0])
		if !ok {
			return nil, false
		}
		rest := expression.Args[1:]
		for index, argument := range rest {
			if expression.Ellipsis.IsValid() && index == len(rest)-1 {
				spread, isList := stringList(pass, argument)
				if !isList {
					return nil, false
				}
				names = append(names, spread...)
				continue
			}
			name, isString := astread.StringValue(pass, argument)
			if !isString {
				return nil, false
			}
			names = append(names, name)
		}
		return names, true
	}
	return nil, false
}

// commitSites is each call of files that can commit into a document, keyed by the top-level
// declaration that holds it.
func commitSites(files []*ast.File) []site {
	var sites []site
	for _, file := range files {
		for _, declaration := range file.Decls {
			function := packageScope
			if declared, isFunction := declaration.(*ast.FuncDecl); isFunction {
				function = astread.FuncName(declared)
			}
			ast.Inspect(declaration, func(node ast.Node) bool {
				if call, isCall := node.(*ast.CallExpr); isCall {
					if name := commitCallOf(call); name != "" {
						sites = append(sites, site{call: name, function: function, expr: call})
					}
				}
				return true
			})
		}
	}
	return sites
}

// commitCallOf names call where it is one that can commit into a document, and is "" otherwise.
func commitCallOf(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		if slices.Contains(commitCallNames, fun.Name) {
			return fun.Name
		}
	case *ast.SelectorExpr:
		name := fun.Sel.Name
		if inner, ok := fun.X.(*ast.SelectorExpr); ok && name == "Apply" && inner.Sel.Name == "srv" {
			return serverApply
		}
		if pkg, ok := fun.X.(*ast.Ident); ok && pkg.Name == "crdt" && strings.HasPrefix(name, "ApplyUpdate") {
			return "crdt." + name
		}
		if slices.Contains(commitCallNames, name) || slices.Contains(transactionCallNames, name) {
			return name
		}
	}
	return ""
}

// applyCallbackWrites says why call's Server.Apply callback may commit into the room, or "" when
// it commits nothing: its transaction parameter _ or unnamed, and no call that can commit and no
// writer called in its body.
func applyCallbackWrites(call *ast.CallExpr, writers []string) string {
	if len(call.Args) < 3 {
		return "its callback is no argument the rule can read"
	}
	callback, ok := call.Args[2].(*ast.FuncLit)
	if !ok {
		return "its callback is no function literal the rule can read"
	}
	var names []string
	for _, field := range callback.Type.Params.List {
		if len(field.Names) == 0 {
			names = append(names, "")
		}
		for _, name := range field.Names {
			names = append(names, name.Name)
		}
	}
	if len(names) > 1 && names[1] != "" && names[1] != "_" {
		return `its callback names its transaction parameter "` + names[1] + `"`
	}
	reason := ""
	ast.Inspect(callback.Body, func(node ast.Node) bool {
		inner, isCall := node.(*ast.CallExpr)
		if !isCall || reason != "" {
			return reason == ""
		}
		if name := commitCallOf(inner); name != "" {
			reason = "its callback calls " + name
		} else if name := astread.CalledName(inner.Fun); slices.Contains(writers, name) {
			reason = "its callback calls the writer " + name
		}
		return reason == ""
	})
	return reason
}

// emptyTransactionWrites says why call's transaction callback may commit into the room, or ""
// when it is an empty function literal whose transaction parameter is _ or unnamed.
func emptyTransactionWrites(call *ast.CallExpr) string {
	if len(call.Args) < 1 {
		return "its callback is no argument the rule can read"
	}
	callback, ok := call.Args[0].(*ast.FuncLit)
	if !ok {
		return "its callback is no function literal the rule can read"
	}
	for _, field := range callback.Type.Params.List {
		for _, name := range field.Names {
			if name.Name != "_" {
				return `its callback names its transaction parameter "` + name.Name + `"`
			}
		}
	}
	if len(callback.Body.List) > 0 {
		return "its callback body is not empty"
	}
	return ""
}
