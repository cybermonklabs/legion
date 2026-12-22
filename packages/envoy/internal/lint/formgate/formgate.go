// Package formgate holds the route census of the form gate (internal/dispatch/api/spec_form.go):
// every way to a person's approval passes one of the gate's call sites.
//
// An approval request opens or is handed back in requestApproval, the work both versions' route
// hands it (requestArtifactApproval at /api/v1, requestArtifactApprovalV2 at /api/v2); an approval
// in a person's name is judged in approvalDocuments, which gives the documents that approval
// covers, or in its twin lockedApprovalDocuments, which takes the lock of each root's list before
// it reads the list (lockedRefuseSpecForm); and a reopen or the repair pass opens a withdrawn
// request again in openRestoredRequests, which judges it first, through docs.WriteRestoredAsks,
// which nothing else calls but the reopen itself (prepareRestoration), for the asks that are no
// approval request. Each writer of an approval in a person's name asks lockedApprovalDocuments: a
// person's review in queueApprovalReviews, and the carry of an approval in carryBreaksForm, the
// gate that writeCarriedReview asks. A new writer of an open ask, a new change that can leave an
// ask open, a second caller of those calls, or a second setter of the gate could open or answer a
// person's approval past the form the gate judges.
//
// The rule reads every non-test file of the module, the statements as package sqltext folds them,
// and holds it to four censuses, each reported where it and the code part:
//
//   - AskOpeningWriterCensus: the declarations that write a statement that opens an ask (an
//     insert, a merge or a copy into asks, a pgx.Identifier naming asks, or an update of asks
//     whose set list writes state open or from a parameter);
//   - AskOpeningChangeCensus: the functions outside package asks that build a change of an ask's
//     answer state that can leave it open (asks.Reopened, asks.Restored, asks.Recorded, or a
//     literal asks.Change);
//   - ApprovalCallers: the callers, in packages api and docs, of each call the gate's census rests
//     on;
//   - FormGateSetter: the uses of a method named SetFormGate.
//
// A test writes asks and sets gates on purpose, so test files are outside it.
package formgate

import (
	"go/ast"
	"go/token"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each place where the code and the form gate's censuses part.
var Analyzer = &analysis.Analyzer{
	Name:     "formgate",
	Doc:      "reports, in a non-test file, a writer that opens an ask, a builder of a change that can leave an ask open, a caller of the form gate's calls and a setter of the form gate that the censuses of internal/lint/formgate do not name, and an entry the code no longer answers",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

// AskOpeningWriterCensus is every writer that opens an ask, as the census in spec_form.go names
// them, by its name and its file within packages/envoy. Every change of an ask's answer state goes
// through one writer (asks.Settle), whose one statement writes the state from a parameter
// (asks.Settled.Queue, named Queue here), so the restore of a withdrawn ask and of a retracted one
// are writers through it; AskOpeningChangeCensus names the functions that hand it a change that
// can leave an ask open.
var AskOpeningWriterCensus = map[string]string{
	"openApprovalAsk": "internal/dispatch/api/reviews.go",
	"Queue":           "internal/dispatch/asks/settle.go",
	"openAsk":         "internal/dispatch/api/asks.go",
	"createAskBlock":  "internal/dispatch/docs/ask_blocks.go",
	"writeAsks":       "cmd/dispatch-seed/write_items.go",
	// Loads historical asks into owners inserted in the same offline transaction.
	"writeEvalAsks": "going/eval/write.go",
}

// AskOpeningChangeCensus is every function that builds a change of an ask's answer state that can
// leave the ask open, for the one writer (Queue in AskOpeningWriterCensus) to write, by the
// change's constructor and the function, mapped to its file within packages/envoy: an issue's
// reopen writes a withdrawn ask open again (asks.Reopened, in docs.WriteRestoredAsks, which only
// prepareRestoration and openRestoredRequests call), settlement restores a retracted ask to the state it held before
// (asks.Restored, in restoreRetractedAsk), and the decisions step's catch-up states on an ask's
// node the state that a process of the release before recorded in the ask's event
// (asks.Recorded, in applyCaughtUpEvent).
var AskOpeningChangeCensus = map[string]string{
	"asks.Reopened: WriteRestoredAsks":   "internal/dispatch/docs/ask_row.go",
	"asks.Restored: restoreRetractedAsk": "internal/dispatch/docs/ask_blocks.go",
	"asks.Recorded: applyCaughtUpEvent":  "internal/dispatch/docs/decision_step_catch_up.go",
}

// ApprovalCallers is each call the gate's census rests on, by the functions that make it, one
// entry for each call: the api package's calls, and the docs package's writer of a person's
// review, the carry of an approval, beside its call of the form gate (the entries that start
// "docs: "). A person's review is written through docs.QueueReview or a ledger's QueueReview
// (docs.Ledger), which hands the review's warning to the logger of the ledger's service; both
// count as docs.QueueReview(person). approvalDocuments and lockedApprovalDocuments are the two
// functions that give the documents an approval in a person's name covers and judge each: a
// person's review and the carry's gate each call the locked one, since each writes, and nothing
// else judges such an approval; the capability check's judges of an answer and of an approval
// request (judgeAskAnswer, judgeApprovalRequest) call approvalDocuments and refuseSpecForm, the
// same judgment with no lock, on a read-only transaction that writes no ask. The reopen
// writes the asks it opens again twice, the asks that are no approval request and then the
// requests that its judgment passes: the issue's reopen and the repair pass (prepareRestoration)
// write the first themselves, and hand the requests to openRestoredRequests, which judges them
// (specFormOf) before it writes the second.
var ApprovalCallers = map[string][]string{
	"openApprovalAsk":           {"requestApproval"},
	"renewApprovalAsk":          {"requestApproval"},
	"docs.QueueReview(person)":  {"queueApprovalReviews"},
	"docs.WriteRestoredAsks":    {"openRestoredRequests", "prepareRestoration"},
	"approvalDocuments":         {"judgeAskAnswer"},
	"lockedApprovalDocuments":   {"carryBreaksForm", "queueApprovalReviews"},
	"refuseSpecForm":            {"approvalDocuments", "judgeApprovalRequest", "requestApproval"},
	"lockedRefuseSpecForm":      {"lockedApprovalDocuments"},
	"specFormOf":                {"getArtifactSpecForm", "openRestoredRequests"},
	"docs: QueueReview(person)": {"writeCarriedReview"},
	"docs: gate":                {"writeCarriedReview"},
}

// FormGateSetter is each place that sets the form gate of a document service
// (docs.API.SetFormGate), by its file within packages/envoy and the function that holds it:
// NewSpecForm alone, which builds the form a process judges with and sets the gate of its
// document service. The server's boot builds it once, and each backfill command builds it for the
// service it writes through, so a carry of either is judged by the roots the setting names. A
// second setter could set a gate of other roots, or leave a service with none.
var FormGateSetter = []string{"internal/dispatch/api/spec_form.go: NewSpecForm"}

// The packages whose calls ApprovalCallers names, by their directories within packages/envoy.
const (
	apiDir  = "internal/dispatch/api"
	docsDir = "internal/dispatch/docs"
)

var asksTable = sqltext.TablePattern("asks")

// The statements that open an ask, their words apart by \s+ so this source folds to none of its
// own.
var (
	askInsertStatement = regexp.MustCompile(`\b(?:insert\s+into|merge\s+into|copy)\s+` + asksTable)
	askUpdateStatement = regexp.MustCompile(`\bupdate\s+(?:only\s+)?` + asksTable + `(?:\s+(?:as\s+)?[a-z_][a-z0-9_]*)?\s+set\s+`)
	// askOpenAssignment is an assignment of the set list that writes state open, or writes it from
	// a parameter, which can be open.
	askOpenAssignment = regexp.MustCompile(`(?:^|,)\s*(?:"?[a-z_][a-z0-9_]*"?\.)?"?state"?\s*=\s*(?:'open'|\$[0-9]+)`)
	// askSetListEnd is where an update's set list ends.
	askSetListEnd = regexp.MustCompile(`\s(?:where|returning|from)\s`)
)

// found is one place the rule finds: what it names, the census key or holder, and where it is.
type found struct {
	name string
	at   token.Pos
}

func run(pass *analysis.Pass) (any, error) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	within, inModule := strings.CutPrefix(pass.Pkg.Path(), report.ModulePath+"/")
	files := map[string]*ast.File{}
	// writers and changes are the writers and the changes the pass finds, each by its name and
	// its file.
	writers, changes := map[[2]string]bool{}, map[[2]string]bool{}
	var setters []found
	callers := map[string][]found{}
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		files[site.Path] = file.Syntax
		for _, writer := range askOpeningWriters(folded, file.Syntax) {
			writers[[2]string{writer.name, site.Path}] = true
			if AskOpeningWriterCensus[writer.name] != site.Path {
				report.Reportf(pass, writer.at, "%s in %s writes a statement that opens an ask, and formgate.AskOpeningWriterCensus does not name it there: "+
					"a new writer of an open ask must judge the form (spec_form.go) and join the census", writer.name, site.Path)
			}
		}
		if file.Syntax.Name.Name != "asks" {
			for _, change := range askOpeningChanges(file.Syntax) {
				changes[[2]string{change.name, site.Path}] = true
				if AskOpeningChangeCensus[change.name] != site.Path {
					report.Reportf(pass, change.at, "%s in %s builds a change of an ask's answer state that can leave the ask open, and formgate.AskOpeningChangeCensus does not name it there: "+
						"a new change that opens an ask must judge the form (spec_form.go) and join the census", change.name, site.Path)
				}
			}
		}
		setters = append(setters, formGateSetters(site.Path, file.Syntax)...)
		if dir := path.Dir(site.Path); dir == apiDir || dir == docsDir {
			for callee, calls := range approvalCalls(dir, file.Syntax) {
				callers[callee] = append(callers[callee], calls...)
			}
		}
	}
	if !inModule {
		return nil, nil
	}
	held := func(file string) bool { return path.Dir(file) == within }
	for _, name := range slices.Sorted(maps.Keys(AskOpeningWriterCensus)) {
		if file := AskOpeningWriterCensus[name]; held(file) && !writers[[2]string{name, file}] {
			report.Absence(pass, declarationOf(files[file], name), "formgate.AskOpeningWriterCensus names %s in %s, which writes no statement that opens an ask there: drop the entry, or name the writer where it is now", name, file)
		}
	}
	for _, change := range slices.Sorted(maps.Keys(AskOpeningChangeCensus)) {
		if file := AskOpeningChangeCensus[change]; held(file) && !changes[[2]string{change, file}] {
			_, function, _ := strings.Cut(change, ": ")
			report.Absence(pass, declarationOf(files[file], function), "formgate.AskOpeningChangeCensus names %s in %s, which builds no such change there: drop the entry, or name the function that builds it now", change, file)
		}
	}
	setterCount := map[string]int{}
	for _, setter := range setters {
		setterCount[setter.name]++
	}
	wantSetters := map[string]int{}
	for _, setter := range FormGateSetter {
		if file, _, _ := strings.Cut(setter, ": "); held(file) {
			wantSetters[setter]++
		}
	}
	for _, setter := range setters {
		if setterCount[setter.name] > wantSetters[setter.name] {
			report.Reportf(pass, setter.at, "%s sets the form gate of a document service, %d times where formgate.FormGateSetter names it %d: build the form with api.NewSpecForm, which sets its gate",
				setter.name, setterCount[setter.name], wantSetters[setter.name])
		}
	}
	for _, setter := range slices.Sorted(maps.Keys(wantSetters)) {
		if setterCount[setter] < wantSetters[setter] {
			file, function, _ := strings.Cut(setter, ": ")
			report.Absence(pass, declarationOf(files[file], function), "formgate.FormGateSetter names %s, which sets the form gate %d times where the census says %d: drop the entry, or name the setter where it is now",
				setter, setterCount[setter], wantSetters[setter])
		}
	}
	if within == apiDir || within == docsDir {
		judgeCallers(pass, within, files, callers)
	}
	return nil, nil
}

// judgeCallers reports each callee of ApprovalCallers that the package at dir calls from other
// functions than its entry says: each call from a function that makes more such calls than the
// entry names, and each function the entry names that makes fewer.
func judgeCallers(pass *analysis.Pass, dir string, files map[string]*ast.File, callers map[string][]found) {
	for _, callee := range slices.Sorted(maps.Keys(ApprovalCallers)) {
		if strings.HasPrefix(callee, "docs: ") != (dir == docsDir) {
			continue
		}
		want := ApprovalCallers[callee]
		var gotNames []string
		for _, call := range callers[callee] {
			gotNames = append(gotNames, call.name)
		}
		slices.Sort(gotNames)
		if slices.Equal(gotNames, want) {
			continue
		}
		problem := callee + " is called from " + strings.Join(gotNames, ", ") + "; formgate.ApprovalCallers says " + strings.Join(want, ", ")
		wantCount := map[string]int{}
		for _, caller := range want {
			wantCount[caller]++
		}
		gotCount := map[string]int{}
		for _, caller := range gotNames {
			gotCount[caller]++
		}
		for _, call := range callers[callee] {
			if gotCount[call.name] > wantCount[call.name] {
				report.Reportf(pass, call.at, "the calls the form gate's census rests on moved: %s", problem)
			}
		}
		for _, caller := range slices.Sorted(maps.Keys(wantCount)) {
			if gotCount[caller] < wantCount[caller] {
				report.Absence(pass, functionIn(files, caller), "the calls the form gate's census rests on moved: %s", problem)
			}
		}
	}
}

// opensAsk reports whether one folded statement opens an ask: an insert, a merge or a copy into
// asks, or an update of asks whose set list writes state open or writes it from a parameter.
func opensAsk(statement string) bool {
	// Both patterns name the table, so a statement without the word opens no ask.
	if !strings.Contains(statement, "asks") {
		return false
	}
	if askInsertStatement.MatchString(statement) {
		return true
	}
	for _, match := range askUpdateStatement.FindAllStringIndex(statement, -1) {
		set := statement[match[1]:]
		if end := askSetListEnd.FindStringIndex(set); end != nil {
			set = set[:end[0]]
		}
		if askOpenAssignment.MatchString(set) {
			return true
		}
	}
	return false
}

// askOpeningWriters is every declaration of file that writes a statement that opens an ask: a
// function whose body holds the statement's text, or a package-level constant or variable whose
// value holds it, by its name, at its name.
func askOpeningWriters(folded *sqltext.Result, file *ast.File) []found {
	var writers []found
	for _, declared := range file.Decls {
		switch declaration := declared.(type) {
		case *ast.FuncDecl:
			if declaration.Body != nil && opensAskIn(folded, declaration.Body) {
				writers = append(writers, found{name: declaration.Name.Name, at: declaration.Name.Pos()})
			}
		case *ast.GenDecl:
			for _, spec := range declaration.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for index, name := range value.Names {
					if index < len(value.Values) && opensAskIn(folded, value.Values[index]) {
						writers = append(writers, found{name: name.Name, at: name.Pos()})
					}
				}
			}
		}
	}
	return writers
}

// opensAskIn reports whether node holds the text of a statement that opens an ask, or a
// pgx.Identifier literal naming asks. Only a literal or a + chain is read as a statement: a bare
// name of a constant or a variable is the statement of that declaration, which names it, so the
// code that passes the name on is not named for it. A selector is walked into, since the receiver
// of a method chain (tx.QueryRow(ctx, `insert ...`).Scan) holds the call that carries the text.
func opensAskIn(folded *sqltext.Result, node ast.Node) bool {
	opens := func(statement sqltext.Statement) bool { return opensAsk(statement.Text) }
	found := false
	ast.Inspect(node, func(visited ast.Node) bool {
		if found {
			return false
		}
		switch typed := visited.(type) {
		case *ast.CompositeLit:
			if namesAsksIdentifier(typed) {
				found = true
				return false
			}
		case *ast.BinaryExpr:
			if typed.Op != token.ADD {
				return true
			}
			found = slices.ContainsFunc(folded.In(typed), opens)
			return false
		case *ast.BasicLit:
			// A number or a character has no text, so it holds no statement.
			if typed.Kind != token.STRING {
				return false
			}
			found = slices.ContainsFunc(folded.In(typed), opens)
			return false
		}
		return true
	})
	return found
}

// namesAsksIdentifier reports whether literal is a pgx.Identifier naming asks.
func namesAsksIdentifier(literal *ast.CompositeLit) bool {
	selector, ok := literal.Type.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Identifier" {
		return false
	}
	return slices.ContainsFunc(literal.Elts, func(element ast.Expr) bool {
		value, ok := element.(*ast.BasicLit)
		if !ok || value.Kind != token.STRING {
			return false
		}
		name, err := strconv.Unquote(value.Value)
		return err == nil && name == "asks"
	})
}

// askOpeningChanges is each change of an ask's answer state that a function of file builds and
// that can leave the ask open: a call of asks.Reopened, asks.Restored or asks.Recorded, or a
// literal asks.Change, which can name any state, named "asks.<constructor>: <function>", at the
// call or the literal.
func askOpeningChanges(file *ast.File) []found {
	var changes []found
	for _, declared := range file.Decls {
		function, ok := declared.(*ast.FuncDecl)
		if !ok || function.Body == nil {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			var selector *ast.SelectorExpr
			switch typed := node.(type) {
			case *ast.CallExpr:
				if called, ok := typed.Fun.(*ast.SelectorExpr); ok && slices.Contains([]string{"Reopened", "Restored", "Recorded"}, called.Sel.Name) {
					selector = called
				}
			case *ast.CompositeLit:
				if named, ok := typed.Type.(*ast.SelectorExpr); ok && named.Sel.Name == "Change" {
					selector = named
				}
			}
			if selector == nil {
				return true
			}
			if qualifier, ok := selector.X.(*ast.Ident); ok && qualifier.Name == "asks" {
				changes = append(changes, found{name: "asks." + selector.Sel.Name + ": " + function.Name.Name, at: node.Pos()})
			}
			return true
		})
	}
	return changes
}

// formGateSetters names each use of a method named SetFormGate in file, at path within the module,
// a call or a method value, by the file and the function that holds it, "<path>: <function>". A
// use outside every function is named by its file alone.
func formGateSetters(path string, file *ast.File) []found {
	var setters []found
	for _, declared := range file.Decls {
		holder := path
		if function, ok := declared.(*ast.FuncDecl); ok {
			holder += ": " + function.Name.Name
		}
		ast.Inspect(declared, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok && selector.Sel.Name == "SetFormGate" {
				setters = append(setters, found{name: holder, at: selector.Sel.Pos()})
			}
			return true
		})
	}
	return setters
}

// approvalCalls is each call of ApprovalCallers that the functions of file, of the package at dir
// (api or docs), make, by its entry, each with the function that makes it.
func approvalCalls(dir string, file *ast.File) map[string][]found {
	callee := approvalCallee
	if dir == docsDir {
		callee = docsApprovalCallee
	}
	calls := map[string][]found{}
	for _, declared := range file.Decls {
		function, ok := declared.(*ast.FuncDecl)
		if !ok || function.Body == nil {
			continue
		}
		// docs.QueueReview and the ledger's QueueReview (Ledger.QueueReview) are the writer of a
		// review, each handing it to queueReview with the logger its warning goes to: the census
		// names who calls that writer, not the writer itself. A docs declaration named QueueReview
		// is skipped only when it is that writer, the package function or the method whose
		// receiver is *Ledger; a QueueReview on any other receiver is a caller like any other.
		if dir == docsDir && function.Name.Name == "QueueReview" && isQueueReviewWriter(function) {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				if name := callee(call); name != "" {
					calls[name] = append(calls[name], found{name: function.Name.Name, at: call.Pos()})
				}
			}
			return true
		})
	}
	return calls
}

// isQueueReviewWriter reports whether function, a docs declaration named QueueReview, is the
// writer of a review: the package function (docs.QueueReview) or the method whose receiver is
// *Ledger.
func isQueueReviewWriter(function *ast.FuncDecl) bool {
	if function.Recv == nil {
		return true
	}
	star, ok := function.Recv.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	ledger, ok := star.X.(*ast.Ident)
	return ok && ledger.Name == "Ledger"
}

// docsApprovalCallee is the entry of ApprovalCallers that call, in the docs package, makes, or "":
// a write of a review whose kind can be a person's (personsReview), through QueueReview, a
// ledger's QueueReview (Ledger.QueueReview), or the queueReview both hand on to, which a carry
// calls with its service's logger, and a call of the form gate a carry holds (gate).
func docsApprovalCallee(call *ast.CallExpr) string {
	var name string
	switch function := call.Fun.(type) {
	case *ast.Ident:
		name = function.Name
	case *ast.SelectorExpr:
		// A ledger's QueueReview: the docs package holds no other method of the name, so the
		// receiver need not be read.
		if function.Sel.Name == "QueueReview" {
			name = function.Sel.Name
		}
	}
	switch name {
	case "gate":
		return "docs: gate"
	case "QueueReview", "queueReview":
		if personsReview(call) {
			return "docs: QueueReview(person)"
		}
	}
	return ""
}

// approvalCallee is the entry of ApprovalCallers call, in the api package, makes, or "".
func approvalCallee(call *ast.CallExpr) string {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	switch selector.Sel.Name {
	case "openApprovalAsk", "renewApprovalAsk", "refuseSpecForm", "lockedRefuseSpecForm", "specFormOf", "approvalDocuments",
		"lockedApprovalDocuments":
		return selector.Sel.Name
	case "WriteRestoredAsks":
		if qualifier, ok := selector.X.(*ast.Ident); ok && qualifier.Name == "docs" {
			return "docs.WriteRestoredAsks"
		}
	case "QueueReview":
		// docs.QueueReview, or a ledger's QueueReview: the api package holds no other method of the
		// name, so the receiver need not be read.
		if personsReview(call) {
			return "docs.QueueReview(person)"
		}
	}
	return ""
}

// personsReview reports whether call, a write of a review (docs.QueueReview), can write a
// person's review: every write but one whose arguments name ReviewKindPlanReview, the plan
// review's own kind. A kind passed in a variable, as the carry passes the kind of the review it
// follows, can be a person's, so it counts.
func personsReview(call *ast.CallExpr) bool {
	planReview := false
	for _, argument := range call.Args {
		ast.Inspect(argument, func(node ast.Node) bool {
			switch named := node.(type) {
			case *ast.Ident:
				planReview = planReview || named.Name == "ReviewKindPlanReview"
			case *ast.SelectorExpr:
				planReview = planReview || named.Sel.Name == "ReviewKindPlanReview"
			}
			return !planReview
		})
	}
	return !planReview
}

// declarationOf is where a census entry that file no longer answers is reported: the function or
// the package-level value named name in file, else file's package clause, else nowhere
// (token.NoPos), for a file gone from its package.
func declarationOf(file *ast.File, name string) token.Pos {
	if file == nil {
		return token.NoPos
	}
	for _, declared := range file.Decls {
		switch declaration := declared.(type) {
		case *ast.FuncDecl:
			if declaration.Name.Name == name {
				return declaration.Name.Pos()
			}
		case *ast.GenDecl:
			for _, spec := range declaration.Specs {
				if value, ok := spec.(*ast.ValueSpec); ok {
					for _, named := range value.Names {
						if named.Name == name {
							return named.Pos()
						}
					}
				}
			}
		}
	}
	return file.Package
}

// functionIn is the declaration of the function named name in a non-test file of the pass, or
// token.NoPos where none declares it.
func functionIn(files map[string]*ast.File, name string) token.Pos {
	for _, path := range slices.Sorted(maps.Keys(files)) {
		for _, declared := range files[path].Decls {
			if function, ok := declared.(*ast.FuncDecl); ok && function.Name.Name == name {
				return function.Name.Pos()
			}
		}
	}
	return token.NoPos
}
