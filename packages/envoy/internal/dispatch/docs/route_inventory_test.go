package docs

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// The route inventory: which of Dispatch's handlers open
// two or more live operations on one document inside one ledger, and which of those later
// operations can meet a guard once this issue's head installs one. A later text operation can
// meet a guard; a later margin operation (ProjectMark, which writes only the marks map outside
// the document's fragment) cannot.
//
// This file reaches nothing only the head has: it reads the two packages' own source with
// go/parser, so it runs in both trees.

// inventoryOpenerFunc is the docs call every live operation goes through: Service.ApplyOps,
// Service.ProjectMark and the rest reach it, and a docs method that does not reach it opens no
// operation (docs/mutation.go, openLiveOperation).
const inventoryOpenerFunc = "Service.openLiveOperation"

// inventoryLedgerJoin is the call a handler joins a document ledger with (docs.API.Join, through the
// handler's `s.deps.Docs`): every live operation of that handler runs in the ledger it returns.
const inventoryLedgerJoin = "Join"

// inventoryDocsField is the tail of the expression a handler calls the document service through:
// `s.deps.Docs`. Every call of the docs surface in internal/dispatch/api is written this way.
const inventoryDocsField = "Docs"

// inventoryKind is whether a later operation of the same ledger can meet a guard on a block the
// write already touched.
type inventoryKind string

const (
	// textOperation writes into the document's fragment, so a later one can meet a guard.
	textOperation inventoryKind = "text"
	// marginOperation writes only the marks map, outside the fragment, so a later one meets
	// no guard (docs/mutation.go, applyMargin).
	marginOperation inventoryKind = "margin"
)

// inventoryMarginOperations are the docs methods whose write is a margin write alone.
var inventoryMarginOperations = map[string]bool{"ProjectMark": true}

// inventoryDocumentArgument is, for each docs method that opens a live operation, which of its arguments
// names the document, counting from zero, and how the inventory spells it. An operation whose
// document is reached through a value rather than named by an argument (an ask's block document,
// an issue's documents) is spelled from that value, so two calls that name one value are two
// operations on one document.
var inventoryDocumentArgument = map[string]func(args []string) string{
	"AcceptSuggestion":               func(args []string) string { return args[1] },
	"ApplyOps":                       func(args []string) string { return args[1] },
	"KeepAskBlockInStep":             func(args []string) string { return "the ask block document of " + args[1] },
	"MarkQuote":                      func(args []string) string { return args[1] },
	"ProjectMark":                    func(args []string) string { return args[1] },
	"RebuildDocument":                func(args []string) string { return args[1] },
	"RejectDeletedCommentSuggestion": func(args []string) string { return args[1] },
	"RejectSuggestion":               func(args []string) string { return args[1] },
	"ReplaceText":                    func(args []string) string { return args[1] },
	"SeedText":                       func(args []string) string { return args[1] },
	"SetAskBlockText":                func(args []string) string { return args[1] },
	"SettleIssueDocuments":           func(args []string) string { return "the documents of issue " + args[1] },
	"SettleCopiesOf":                 func(args []string) string { return "the copies of " + args[1] },
	"WriteIssueAskStates":            func(args []string) string { return "the documents of issue " + args[1] },
	"MarkReopenOwedAskDocuments":     func(args []string) string { return "the documents of issue " + args[1] },
	"FollowClosedIssueVersions":      func(args []string) string { return "the documents of issue " + args[1] },
}

// inventoryOperation is one call of a docs method that opens a live operation, as a handler makes it.
type inventoryOperation struct {
	// method is the docs method called, document the expression naming the document it runs on.
	method, document string
	kind             inventoryKind
	// at is where the call is written, for the table the test logs.
	at string
}

// inventoryRow is one handler's live operations, in the order it makes them.
type inventoryRow struct {
	handler    string
	operations []inventoryOperation
}

// inventoryListing is one row of the table below: a handler that opens two or more live
// operations on one document, the operations in order, and whether each later one can meet a
// guard.
type inventoryListing struct {
	// handler is the api function that joins the ledger, spelled `<receiver type>.<name>` or
	// `<name>` for a plain function.
	handler string
	// operations are the docs methods in the order the handler calls them, each written
	// `<method> on <the expression naming its document>`.
	operations []string
	// guarded names, for each operation after the first, whether it can meet a guard: a text
	// operation can, a margin operation cannot.
	guarded []bool
}

// twoOperationRoutes is the inventory: every handler that opens two or more live operations on
// one document in one ledger. A handler the parse finds and this table does not list fails the
// test, and so does a row of this table the parse does not find: the table is the inventory, and
// the handoff names from it the routes that can answer 503 for a conflict (plan section 9).
//
// The operations of one handler are read as being on one document: a handler names its document
// by whatever expression it holds it in, and the same document is named `artifact.ID` where it is
// resolved and `comment.Anchor.ArtifactID` once the comment row carries it (api/anchors.go:47,
// api/comment_create.go:1055), which no parse of the source alone can tell from two documents. So
// each row names every operation with the expression it names its document by, and a row with two
// documents in it says so in those expressions.
var twoOperationRoutes = []inventoryListing{
	// A rewrite reaches the ask writer through its decision-block and ordinary-ask
	// branches (api/ask_rewrite.go, applyAskRewrite). The source census lists both.
	{
		handler: "server.applyAskRewrite",
		operations: []string{
			"SetAskBlockText on blockArtifact",
			"SetAskBlockText on blockArtifact",
		},
		guarded: []bool{true},
	},
	// POST /api/v1/comments/{id}/resolve, /accept and /reject, and PUT
	// /api/v2/comments/{id}/state: the accept or the reject writes the document's text, and the
	// comment's margin record follows it (api/comment_actions.go:442-446, :549-552, :635-645).
	{
		handler: "server.commentActionAs",
		operations: []string{
			"AcceptSuggestion on comment.Anchor.ArtifactID",
			"RejectSuggestion on comment.Anchor.ArtifactID",
			"ProjectMark on comment.Anchor.ArtifactID",
		},
		guarded: []bool{true, false},
	},
	// DELETE /api/v1/comments/{id} and /api/v2/comments/{id}: a deleted comment's suggestion is
	// rejected in the document, and the margin record of the thread it hung on follows
	// (api/comment_delete.go:141, api/comment_projection.go:72).
	{
		handler: "server.deleteCommentAs",
		operations: []string{
			"RejectDeletedCommentSuggestion on comment.Anchor.ArtifactID",
			"ProjectMark on marked.Anchor.ArtifactID",
		},
		guarded: []bool{false},
	},
	// The ask repair of an issue, which writes the ask states of its documents twice in one
	// ledger (api/issue_ask_lifecycle.go:268, :486).
	{
		handler: "server.repairIssueAsksOf",
		operations: []string{
			"WriteIssueAskStates on the documents of issue issueKey",
			"WriteIssueAskStates on the documents of issue issueKey",
		},
		guarded: []bool{true},
	},
	// POST /api/v1/comments and /api/v2/comments: the anchor's quote is marked in the document
	// (resolveAnchor, api/anchors.go:53-86), and the comment's margin record, and its root's
	// where the comment reopened a thread, follow (api/comment_create.go:1055, :1108).
	{
		handler: "server.writeComment",
		operations: []string{
			"MarkQuote on artifact.ID",
			"ProjectMark on comment.Anchor.ArtifactID",
			"ProjectMark on root.Anchor.ArtifactID",
		},
		guarded: []bool{false, false},
	},
	// The issue write, which writes the ask states of the issue's documents in three places of
	// one ledger (api/issue_ask_lifecycle.go:90, :268, :486).
	{
		handler: "server.writeIssue",
		operations: []string{
			"WriteIssueAskStates on the documents of issue issueKey",
			"WriteIssueAskStates on the documents of issue issueKey",
			"WriteIssueAskStates on the documents of issue issueKey",
		},
		guarded: []bool{true, true},
	},
}

// A handler that opens two or more live operations on one document inside one ledger is listed in
// twoOperationRoutes, with the operations in order and with each later one marked for whether it
// can meet a guard. The test parses the non-test files of internal/dispatch/api and
// internal/dispatch/docs, works out which docs methods open a live operation (every one that
// reaches openLiveOperation), and follows each ledger-joining handler's own calls to find them.
func TestEveryRouteThatOpensTwoLiveOperationsIsListed(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	docsFunctions := inventoryParsePackage(t, fset, ".")
	apiFunctions := inventoryParsePackage(t, fset, filepath.Join("..", "api"))

	openers := inventoryOpeners(t, docsFunctions)
	found := map[string]inventoryRow{}
	for _, name := range inventorySortedKeys(apiFunctions) {
		function := apiFunctions[name]
		if !inventoryJoinsALedger(function) {
			continue
		}
		operations := inventoryCollect(fset, apiFunctions, openers, name, map[string]bool{})
		if len(operations) < 2 {
			continue
		}
		found[name] = inventoryRow{handler: name, operations: operations}
	}

	var table []string
	for _, key := range inventorySortedKeys(found) {
		row := found[key]
		var written []string
		for _, operation := range row.operations {
			written = append(written, fmt.Sprintf("%s on %s (%s, %s)", operation.method, operation.document, operation.kind, operation.at))
		}
		table = append(table, fmt.Sprintf("%s: %s", row.handler, strings.Join(written, " then ")))
	}
	t.Logf("handlers with two or more live operations on one document:\n%s", strings.Join(table, "\n"))

	listed := map[string]inventoryListing{}
	for _, route := range twoOperationRoutes {
		listed[route.handler] = route
	}
	for _, key := range inventorySortedKeys(found) {
		row := found[key]
		route, named := listed[key]
		if !named {
			t.Errorf("%s opens %s on one document and the inventory does not list it; add it to twoOperationRoutes, with each later operation marked for whether it can meet a guard",
				row.handler, strings.Join(inventoryMethodNames(row.operations), " then "))
			continue
		}
		if got := inventoryMethodNames(row.operations); !slices.Equal(got, route.operations) {
			t.Errorf("%s opens\n%s\nand the inventory lists\n%s", row.handler, strings.Join(got, "\n"), strings.Join(route.operations, "\n"))
		}
		want := make([]bool, 0, len(row.operations)-1)
		for _, operation := range row.operations[1:] {
			want = append(want, operation.kind == textOperation)
		}
		if !slices.Equal(route.guarded, want) {
			t.Errorf("%s: the inventory says its later operations can meet a guard %v; by their kinds they can %v (a text operation can, a margin operation cannot)",
				row.handler, route.guarded, want)
		}
	}
	for _, key := range inventorySortedKeys(listed) {
		if _, still := found[key]; !still {
			t.Errorf("the inventory lists %s, which opens no two live operations on one document any more; take the row out", key)
		}
	}
}

// inventoryMethodNames is each operation written `<method> on <the expression naming its
// document>`, in order.
func inventoryMethodNames(operations []inventoryOperation) []string {
	names := make([]string, 0, len(operations))
	for _, operation := range operations {
		names = append(names, operation.method+" on "+operation.document)
	}
	return names
}

// inventoryFunction is one function or method of a parsed package.
type inventoryFunction struct {
	// receiver is the type the function is a method of, without its pointer, and empty for a
	// plain function; name is its own name.
	receiver, name string
	decl           *ast.FuncDecl
}

// parsePackageFunctions parses the non-test .go files of dir and returns its functions by
// `<receiver>.<name>`, or `<name>` for a plain function.
func inventoryParsePackage(tb testing.TB, fset *token.FileSet, dir string) map[string]inventoryFunction {
	tb.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		tb.Fatalf("read %s: %v", dir, err)
	}
	functions := map[string]inventoryFunction{}
	parsed := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			tb.Fatalf("parse %s: %v", filepath.Join(dir, name), err)
		}
		parsed++
		for _, declaration := range file.Decls {
			function, isFunction := declaration.(*ast.FuncDecl)
			if !isFunction || function.Body == nil {
				continue
			}
			held := inventoryFunction{name: function.Name.Name, decl: function}
			if function.Recv != nil && len(function.Recv.List) == 1 {
				held.receiver = inventoryTypeName(function.Recv.List[0].Type)
			}
			functions[held.key()] = held
		}
	}
	if parsed == 0 {
		tb.Fatalf("%s holds no non-test Go file; the inventory parses the two packages' own source", dir)
	}
	return functions
}

func (f inventoryFunction) key() string {
	if f.receiver == "" {
		return f.name
	}
	return f.receiver + "." + f.name
}

// receiverName is the name the function's body calls its own receiver by, empty for none.
func (f inventoryFunction) receiverName() string {
	if f.decl.Recv == nil || len(f.decl.Recv.List) != 1 || len(f.decl.Recv.List[0].Names) != 1 {
		return ""
	}
	return f.decl.Recv.List[0].Names[0].Name
}

// typeName is the name of a receiver's type, without its pointer.
func inventoryTypeName(expr ast.Expr) string {
	switch typed := expr.(type) {
	case *ast.StarExpr:
		return inventoryTypeName(typed.X)
	case *ast.Ident:
		return typed.Name
	case *ast.IndexExpr:
		return inventoryTypeName(typed.X)
	case *ast.IndexListExpr:
		return inventoryTypeName(typed.X)
	}
	return ""
}

// inventoryOpenerFuncs is every exported method of docs.Service that reaches openLiveOperation,
// each the name a handler calls it by. It fails the test when openLiveOperation is gone, rather
// than answering an empty set.
func inventoryOpeners(tb testing.TB, functions map[string]inventoryFunction) map[string]bool {
	tb.Helper()
	if _, held := functions[inventoryOpenerFunc]; !held {
		tb.Fatalf("%s is not in internal/dispatch/docs; the inventory finds a live operation by it", inventoryOpenerFunc)
	}
	callers := map[string][]string{}
	for key, function := range functions {
		for _, call := range inventoryFunctionCalls(function) {
			if call.callee == "" {
				continue
			}
			callers[call.callee] = append(callers[call.callee], key)
		}
	}
	reaching := map[string]bool{inventoryOpenerFunc: true}
	frontier := []string{inventoryOpenerFunc}
	for len(frontier) > 0 {
		next := frontier[len(frontier)-1]
		frontier = frontier[:len(frontier)-1]
		for _, caller := range callers[next] {
			if reaching[caller] {
				continue
			}
			reaching[caller] = true
			frontier = append(frontier, caller)
		}
	}
	openers := map[string]bool{}
	for key := range reaching {
		receiver, name, split := strings.Cut(key, ".")
		if !split || receiver != "Service" || !ast.IsExported(name) {
			continue
		}
		openers[name] = true
	}
	if len(openers) == 0 {
		tb.Fatal("no exported method of docs.Service reaches openLiveOperation")
	}
	return openers
}

// inventoryCall is one call a function's body makes.
type inventoryCall struct {
	// callee is the function it resolves to inside the call's own package,
	// `<receiver type>.<name>` or `<name>`, and empty where it resolves to none.
	callee string
	// receiverText is the expression the call is made on, empty for a plain call, and name the
	// name called.
	receiverText, name string
	args               []string
	pos                token.Pos
}

// functionCalls is every call the function's body makes, in source order, each resolved inside
// the function's own package where it can be: a call on the function's own receiver resolves to a
// method of that receiver's type, and a plain call to a function of the package.
func inventoryFunctionCalls(function inventoryFunction) []inventoryCall {
	receiver := function.receiverName()
	var calls []inventoryCall
	ast.Inspect(function.decl.Body, func(node ast.Node) bool {
		call, isCall := node.(*ast.CallExpr)
		if !isCall {
			return true
		}
		made := inventoryCall{pos: call.Pos()}
		for _, argument := range call.Args {
			made.args = append(made.args, types.ExprString(argument))
		}
		switch called := call.Fun.(type) {
		case *ast.Ident:
			made.name, made.callee = called.Name, called.Name
		case *ast.SelectorExpr:
			made.name = called.Sel.Name
			made.receiverText = types.ExprString(called.X)
			if identifier, isIdentifier := called.X.(*ast.Ident); isIdentifier && receiver != "" && identifier.Name == receiver {
				made.callee = function.receiver + "." + called.Sel.Name
			}
		default:
			return true
		}
		calls = append(calls, made)
		return true
	})
	sort.SliceStable(calls, func(i, j int) bool { return calls[i].pos < calls[j].pos })
	return calls
}

// joinsALedger reports whether the function joins a document ledger (docs.API.Join on the
// handler's document service).
func inventoryJoinsALedger(function inventoryFunction) bool {
	for _, call := range inventoryFunctionCalls(function) {
		if call.name == inventoryLedgerJoin && strings.HasSuffix(call.receiverText, inventoryDocsField) {
			return true
		}
	}
	return false
}

// inventoryCollect is the inventory's walk: the live operations the function named opens, in
// source order, the operations of each function of its own package it calls inlined where the
// call is made. A function already on the path is not entered again.
func inventoryCollect(fset *token.FileSet, functions map[string]inventoryFunction, openers map[string]bool, name string, onPath map[string]bool) []inventoryOperation {
	function, held := functions[name]
	if !held || onPath[name] {
		return nil
	}
	onPath[name] = true
	defer delete(onPath, name)
	var opened []inventoryOperation
	for _, call := range inventoryFunctionCalls(function) {
		if strings.HasSuffix(call.receiverText, inventoryDocsField) && openers[call.name] {
			opened = append(opened, inventoryOperation{
				method:   call.name,
				document: inventoryDocumentOf(call),
				kind:     inventoryKindOf(call.name),
				at:       inventoryPosition(fset, call.pos),
			})
			continue
		}
		if call.callee != "" {
			opened = append(opened, inventoryCollect(fset, functions, openers, call.callee, onPath)...)
		}
	}
	return opened
}

// inventoryDocumentOf is the expression the call names its document by.
func inventoryDocumentOf(call inventoryCall) string {
	if spell, named := inventoryDocumentArgument[call.name]; named && len(call.args) > 1 {
		return spell(call.args)
	}
	if len(call.args) > 1 {
		return call.args[1]
	}
	return "the document of " + call.name
}

// kindOf is whether a later operation after this one can meet a guard.
func inventoryKindOf(method string) inventoryKind {
	if inventoryMarginOperations[method] {
		return marginOperation
	}
	return textOperation
}

// position is where pos is written, as `<file>:<line>`.
func inventoryPosition(fset *token.FileSet, pos token.Pos) string {
	at := fset.Position(pos)
	return filepath.Base(filepath.Dir(at.Filename)) + "/" + filepath.Base(at.Filename) + ":" + fmt.Sprint(at.Line)
}

// sortedKeys is the keys of held, sorted.
func inventorySortedKeys[V any](held map[string]V) []string {
	keys := make([]string, 0, len(held))
	for key := range held {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
