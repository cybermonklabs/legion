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
	"strconv"
	"strings"
	"testing"
)

// The census parses internal/dispatch/docs and internal/dispatch/api with go/parser instead of
// importing api so it avoids an import cycle and runs unchanged in the comparison checkout at R.

const inventoryOpenerFunc = "Service.openLiveOperation"

type inventoryBranch struct {
	key, arm, condition string
}

type inventoryOperation struct {
	method, document, at, scope string
	branches                    []inventoryBranch
}

type inventoryListing struct {
	handler string
	calls   []string
}

type inventoryFeasibleKey struct {
	handler, first, later string
}

var inventoryCandidates = []inventoryListing{
	{"server.writeRunRewrite", []string{"SetAskBlockText on blockArtifact", "SetAskBlockText on blockArtifact"}},
	{"server.commentActionAs", []string{"AcceptSuggestion on comment.Anchor.ArtifactID", "RejectSuggestion on comment.Anchor.ArtifactID", "ProjectMark on comment.Anchor.ArtifactID"}},
	{"server.deleteCommentAs", []string{"RejectDeletedCommentSuggestion on comment.Anchor.ArtifactID", "ProjectMark on marked.Anchor.ArtifactID"}},
	{"server.repairIssueAsksOf", []string{"WriteIssueAskStates on issueKey", "WriteIssueAskStates on issueKey"}},
	{"server.writeComment", []string{"MarkQuote on artifact.ID", "ProjectMark on comment.Anchor.ArtifactID", "ProjectMark on root.Anchor.ArtifactID"}},
	{"server.writeIssueAttempt", []string{"WriteIssueAskStates on issueKey", "WriteIssueAskStates on issueKey", "WriteIssueAskStates on issueKey", "WriteIssueAskStates on issueKey"}},
}

var inventoryCallSites = map[string][]string{
	"server.applyEdits":            {"ApplyOps on artifact.ID"},
	"server.commentActionAs":       {"AcceptSuggestion on comment.Anchor.ArtifactID", "RejectSuggestion on comment.Anchor.ArtifactID", "ProjectMark on comment.Anchor.ArtifactID"},
	"server.createIssueFrom":       {"docs.WriteDocumentText on artifactID"},
	"server.deleteCommentAs":       {"RejectDeletedCommentSuggestion on comment.Anchor.ArtifactID"},
	"server.prepareRestoration":    {"WriteIssueAskStates on issueKey"},
	"server.prepareWithdrawal":     {"WriteIssueAskStates on issueKey"},
	"server.projectThreadMark":     {"ProjectMark on marked.Anchor.ArtifactID"},
	"server.recordAnswer":          {"KeepAskBlockInStep on ask"},
	"server.resolveAnchor":         {"MarkQuote on artifact.ID"},
	"server.storeArtifact":         {"docs.WriteDocumentText on artifact.ID"},
	"server.sweepIssueAskBlocksTx": {"WriteIssueAskStates on issueKey"},
	"server.writeAskEdit":          {"SetAskBlockText on blockArtifact"},
	"server.writeClosedBlockState": {"KeepAskBlockInStep on ask"},
	"server.writeComment":          {"ProjectMark on comment.Anchor.ArtifactID", "ProjectMark on root.Anchor.ArtifactID"},
}

var inventoryExpectedFeasible = map[inventoryFeasibleKey]bool{
	{"server.commentActionAs", "AcceptSuggestion", "ProjectMark"}:               true,
	{"server.commentActionAs", "RejectSuggestion", "ProjectMark"}:               true,
	{"server.deleteCommentAs", "RejectDeletedCommentSuggestion", "ProjectMark"}: true,
	{"server.writeComment", "MarkQuote", "ProjectMark"}:                         true,
}

type inventoryPairFacts struct {
	document, inputExclusion, evidence string
}

type inventoryPairResult struct {
	state, evidence string
}

func inventoryClassifyPair(first, later inventoryOperation, facts inventoryPairFacts) inventoryPairResult {
	for _, left := range first.branches {
		for _, right := range later.branches {
			if left.key == right.key && left.arm != right.arm {
				return inventoryPairResult{"excluded: exclusive branches", left.condition + " [" + left.arm + " versus " + right.arm + "]"}
			}
		}
	}
	if first.scope != later.scope {
		return inventoryPairResult{"excluded: different ledgers", first.scope + " versus " + later.scope}
	}
	if facts.inputExclusion != "" {
		return inventoryPairResult{"excluded: incompatible inputs", facts.inputExclusion + "; " + facts.evidence}
	}
	if facts.document == "distinct" {
		return inventoryPairResult{"excluded: distinct documents", facts.evidence}
	}
	if facts.document == "same" {
		return inventoryPairResult{"feasible", facts.evidence}
	}
	return inventoryPairResult{"unresolved", "document identity requires review; " + facts.evidence}
}

func TestEveryRouteThatOpensTwoLiveOperationsIsListed(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	documentFunctions := inventoryParsePackage(t, fset, ".")
	apiFunctions := inventoryParsePackage(t, fset, filepath.Join("..", "api"))
	openers := inventoryOpeners(t, documentFunctions)
	inventoryCheckCallSites(t, apiFunctions, openers)
	inventoryCheckRouteEntries(t, fset, apiFunctions)
	inventoryCheckIdentityEvidence(t, apiFunctions)
	inventoryCheckIssueDocuments(t, apiFunctions)
	inventoryCheckSourceConstants(t)
	inventoryCheckFixtures(t)
	inventoryCheckMarginGuard(t, documentFunctions)

	listed := map[string]inventoryListing{}
	for _, row := range inventoryCandidates {
		listed[row.handler] = row
	}
	found := map[string][]inventoryOperation{}
	observedFeasible := map[inventoryFeasibleKey]bool{}
	guardedTwoText := 0
	for _, name := range inventorySortedKeys(apiFunctions) {
		if !inventoryJoinsALedger(apiFunctions[name]) {
			continue
		}
		operations := inventoryCollect(fset, apiFunctions, openers, name, name, nil, map[string]bool{})
		if len(operations) < 2 {
			continue
		}
		found[name] = operations
		row, accounted := listed[name]
		if !accounted {
			t.Errorf("unresolved candidate %s: %v; review branches, inputs, documents and ledgers", name, inventoryMethodNames(operations))
			continue
		}
		if got := inventoryMethodNames(operations); !slices.Equal(got, row.calls) {
			t.Errorf("unaccounted production call in %s: got %v; reviewed %v", name, got, row.calls)
			continue
		}
		t.Logf("candidate (source order only, not an executable sequence) %s: %v", name, row.calls)
		for earlier := range operations {
			for later := earlier + 1; later < len(operations); later++ {
				first, next := operations[earlier], operations[later]
				facts := inventoryFacts(name, earlier, later)
				result := inventoryClassifyPair(first, next, facts)
				if result.state == "unresolved" {
					t.Errorf("%s calls %d/%d unresolved: %s", name, earlier, later, result.evidence)
					continue
				}
				if result.state != "feasible" {
					t.Logf("%s %s calls %d/%d (%s; %s): %s", result.state, name, earlier, later, first.at, next.at, result.evidence)
					continue
				}
				key := inventoryFeasibleKey{handler: name, first: first.method, later: next.method}
				observedFeasible[key] = true
				if !inventoryExpectedFeasible[key] {
					t.Errorf("unreviewed feasible pair %s: %s then %s (%s; %s)", name, first.method, next.method, first.at, next.at)
					continue
				}
				reachesGuard := inventoryMethodReachesGuard(documentFunctions, next.method)
				if reachesGuard {
					guardedTwoText++
					t.Errorf("%s has a feasible later operation %s at %s that reaches the stored-state guard; update the inventory disposition", name, next.method, next.at)
					continue
				}
				t.Logf("feasible %s: %s then %s, same document and ledger (%s; %s); later stored-state block/fragment guard: no (Service.ProjectMark -> Service.applyMargin); %s", name, first.method, next.method, first.at, next.at, facts.evidence)
			}
		}
	}
	for _, name := range inventorySortedKeys(listed) {
		if _, present := found[name]; !present {
			t.Errorf("reviewed candidate %s disappeared; reassess its disposition", name)
		}
	}
	for key := range inventoryExpectedFeasible {
		if !observedFeasible[key] {
			t.Errorf("expected feasible pair %s: %s then %s was not observed; reassess its disposition", key.handler, key.first, key.later)
		}
	}
	t.Logf("guarded two-text API paths established by this census: %d; other 503 causes are not excluded; this source census is not the controlled conflict-to-HTTP proof", guardedTwoText)
}

func inventoryFacts(handler string, first, later int) inventoryPairFacts {
	switch handler {
	case "server.commentActionAs":
		return inventoryPairFacts{document: "same", evidence: "comment_actions.go: accept OR reject on comment.Anchor.ArtifactID, then its own anchored projection before CommitReading"}
	case "server.deleteCommentAs":
		return inventoryPairFacts{document: "same", evidence: "comment_delete.go/projectThreadMark: the rejected suggestion has an anchor, so marked = comment and no reply-root substitution runs"}
	case "server.writeComment":
		if later == 2 {
			return inventoryPairFacts{inputExclusion: "normalizeCommentThreadTarget refuses anchors on replies", evidence: "comment_create.go: thread normalization precedes resolveAnchor; a top-level anchor has no ReplyRoot, and a reply has no comment.Anchor"}
		}
		return inventoryPairFacts{document: "same", evidence: "anchors.go: anchor.ArtifactID = artifact.ID; comment_create.go: comment.Anchor = anchor; quote input is top-level"}
	case "server.writeIssueAttempt":
		if first == 0 && later == 2 {
			return inventoryPairFacts{inputExclusion: "closing (closes && before.ClosedAt == nil) and reopening (input.Status != nil && !closes && before.ClosedAt != nil) are mutually exclusive", evidence: "issue_patch.go: prepareWithdrawal requires closing while planReopenAbove requires reopening"}
		}
		if first == 1 && later == 2 {
			return inventoryPairFacts{document: "distinct", evidence: "issue_patch.go/parent_status_rule.go: planReopenAbove iterates ancestor keys from chain, not the written key; docs/ask_lifecycle.go issueDocumentIDs selects artifacts by that one issue key"}
		}
	}
	return inventoryPairFacts{}
}

func inventoryMethodReachesGuard(functions map[string]inventoryFunction, method string) bool {
	target := "Service.applyLiveOperation"
	if _, hasGuard := functions["Service.refuseStoredStateConflict"]; hasGuard {
		target = "Service.refuseStoredStateConflict"
	}
	name := "Service." + method
	if strings.HasPrefix(method, "docs.") {
		name = strings.TrimPrefix(method, "docs.")
	}
	return inventoryReaches(functions, name, target, map[string]bool{})
}

func inventoryCheckCallSites(t *testing.T, functions map[string]inventoryFunction, openers map[string]bool) {
	t.Helper()
	found := map[string][]string{}
	for _, name := range inventorySortedKeys(functions) {
		function := functions[name]
		called := map[token.Pos]bool{}
		for _, call := range inventoryFunctionCalls(function) {
			if !inventoryIsOperation(call, openers) {
				continue
			}
			called[call.pos] = true
			found[name] = append(found[name], call.operationName()+" on "+inventoryDocumentOf(call))
		}
		ast.Inspect(function.decl.Body, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			receiver := types.ExprString(selector.X)
			docsMethod := inventoryDocsReceiver(receiver) && openers[selector.Sel.Name]
			docsFunc := receiver == "docs" && openers["docs."+selector.Sel.Name]
			if !docsMethod && !docsFunc {
				return true
			}
			if !called[selector.Pos()] {
				t.Errorf("unresolved docs operation method value %s in %s; it must not disappear from the call census", types.ExprString(selector), name)
			}
			return true
		})
	}
	for _, name := range inventorySortedKeys(found) {
		if !slices.Equal(found[name], inventoryCallSites[name]) {
			t.Errorf("unaccounted production operation site in %s: got %v; reviewed %v", name, found[name], inventoryCallSites[name])
		}
	}
	for _, name := range inventorySortedKeys(inventoryCallSites) {
		if _, present := found[name]; !present {
			t.Errorf("reviewed operation sites disappeared from %s", name)
		}
	}
}

func inventoryCheckIdentityEvidence(t *testing.T, functions map[string]inventoryFunction) {
	t.Helper()
	for _, proof := range []struct{ function, expression string }{
		{"server.normalizeCommentThreadTarget", "input.Anchor != nil && (input.ReplyTo != nil || input.AskID != nil)"},
		{"server.writeComment", "comment.Anchor != nil"},
		{"server.writeComment", "replyRoot != nil"},
		{"server.resolveAnchor", "input == nil"},
		{"server.resolveAnchor", "input.Quote != nil"},
		{"server.projectThreadMark", "marked.Anchor == nil"},
		{"server.deleteCommentAs", "comment.Suggestion != nil && comment.Anchor != nil && (comment.Suggestion.Accepted == nil || !*comment.Suggestion.Accepted)"},
	} {
		inventoryRequireIf(t, functions[proof.function], proof.expression)
	}
	normalize := functions["server.normalizeCommentThreadTarget"]
	guard := inventoryRequireIf(t, normalize, "input.Anchor != nil && (input.ReplyTo != nil || input.AskID != nil)")
	if len(guard.Body.List) != 1 {
		t.Fatal("anchor/reply exclusion no longer immediately returns")
	}
	if _, returns := guard.Body.List[0].(*ast.ReturnStmt); !returns {
		t.Fatal("anchor/reply exclusion no longer returns")
	}
	inventoryRequireCompositeField(t, functions["server.resolveAnchor"], "model.Anchor", "ArtifactID", "artifact.ID")
	inventoryRequireAssignment(t, functions["server.writeComment"], "replyRoot", "threadTarget.ReplyRoot")
	inventoryRequireAssignment(t, functions["server.projectThreadMark"], "marked", "comment")
	inventoryRequireAssignment(t, functions["server.projectThreadMark"], "marked", "root")
	inventoryRequireAssignment(t, functions["server.planReopenAbove"], "key", "row.key")
	inventoryRequireCompositeField(t, functions["server.writeComment"], "model.Comment", "Anchor", "anchor")
	inventoryRequireCall(t, functions["server.writeComment"], "s", "normalizeCommentThreadTarget", "r.Context()", "tx", "ledger", "actor", "owner", "input")
	inventoryRequireCall(t, functions["server.writeComment"], "s", "resolveAnchor", "documentCtx", "tx", "owner", "input.Anchor", "markKind", "rowID", "actor")
	write := functions["server.writeComment"]
	var normalizeAt, anchorAt token.Pos
	for _, call := range inventoryFunctionCalls(write) {
		if call.callee == "server.normalizeCommentThreadTarget" {
			normalizeAt = call.pos
		}
		if call.callee == "server.resolveAnchor" {
			anchorAt = call.pos
		}
	}
	if normalizeAt == token.NoPos || anchorAt <= normalizeAt {
		t.Fatal("thread input refusal must precede anchor mutation")
	}
}

func inventoryCheckIssueDocuments(t *testing.T, functions map[string]inventoryFunction) {
	t.Helper()
	inventoryRequireAssignment(t, functions["server.writeIssueAttempt"], "closing", "closes && before.ClosedAt == nil")
	inventoryRequireAssignment(t, functions["server.writeIssueAttempt"], "reopening", "input.Status != nil && !closes && before.ClosedAt != nil")
	inventoryRequireCall(t, functions["server.planReopenAbove"], "s", "prepareRestoration", "documentCtx", "tx", "key", "parentStatusRuleActor")
	inventoryRequireCall(t, functions["server.prepareRestoration"], "s.deps.Docs", "WriteIssueAskStates", "ctx", "issueKey", "others", "actor", "false")
	inventoryRequireCall(t, functions["server.prepareWithdrawal"], "s.deps.Docs", "WriteIssueAskStates", "ctx", "issueKey", "shown", "actor", "false")
	inventoryRequireCall(t, functions["server.sweepClosedIssueAsksTx"], "s.deps.Docs", "Join", "ctx", "tx")
	inventoryRequireCall(t, functions["server.sweepClosedIssueAsksTx"], "s", "begin", "ctx")
	inventoryRequireCall(t, functions["server.writeIssueAttempt"], "s", "prepareWithdrawal", "documentCtx", "tx", "key", "actor")
	inventoryRequireCall(t, functions["server.writeIssueAttempt"], "s", "prepareRestoration", "documentCtx", "tx", "key", "actor")
	var commitAt, sweepAt token.Pos
	for _, call := range inventoryFunctionCalls(functions["server.writeIssueAttempt"]) {
		if call.receiverText == "ledger" && (call.name == "Commit" || call.name == "CommitReading") {
			commitAt = call.pos
		}
		if call.callee == "server.sweepClosedIssueAsks" {
			sweepAt = call.pos
		}
	}
	if commitAt == token.NoPos || sweepAt <= commitAt {
		t.Fatal("issue sweep is no longer after the issue ledger's commit")
	}
	ancestorCall := false
	for _, call := range inventoryFunctionCalls(functions["server.planReopenAbove"]) {
		if call.receiverText == "rule" && call.name == "ancestorsToReopen" && slices.Equal(call.args, []string{"chain", "rows"}) {
			ancestorCall = true
		}
	}
	if !ancestorCall {
		t.Fatal("ancestor restoration no longer iterates the reviewed ancestor set")
	}
	for _, source := range []string{"lockChainRead", "authorityLockChainRead"} {
		if !inventoryFunctionHasIdentifier(functions["lockPatchOwnersAndParent"], source) {
			t.Fatalf("ancestor-lock selection no longer reads %s", source)
		}
	}
}

func inventoryCheckSourceConstants(t *testing.T) {
	t.Helper()
	for _, proof := range []struct{ file, name, required string }{
		{"../api/issue_parent.go", "lockChainRead", `refs.IssueAncestorsTerm("i.parent_key")`},
		{"../api/issue_parent.go", "authorityLockChainRead", `refs.IssueAncestorsTerm("i.parent_key")`},
		{"ask_lifecycle.go", "issueDocumentIDs", "where a.issue_key = $1"},
	} {
		file, err := parser.ParseFile(token.NewFileSet(), proof.file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		ast.Inspect(file, func(node ast.Node) bool {
			value, ok := node.(*ast.ValueSpec)
			if !ok || len(value.Names) != 1 || value.Names[0].Name != proof.name || len(value.Values) != 1 {
				return true
			}
			ast.Inspect(value.Values[0], func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok && types.ExprString(call) == proof.required {
					found = true
				}
				if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
					text, err := strconv.Unquote(literal.Value)
					if err == nil && strings.Contains(text, proof.required) {
						found = true
					}
				}
				return true
			})
			return true
		})
		if !found {
			t.Fatalf("%s:%s no longer supplies document-partition evidence %s", proof.file, proof.name, proof.required)
		}
	}
}

func inventoryCheckFixtures(t *testing.T) {
	t.Helper()
	for _, row := range []struct {
		name, body, want string
		facts            inventoryPairFacts
	}{
		{"reachable pair", `s.deps.Docs.ApplyOps(ctx, doc); s.deps.Docs.ProjectMark(ctx, doc)`, "feasible", inventoryPairFacts{document: "same"}},
		{"exclusive if", `if accept { s.deps.Docs.AcceptSuggestion(ctx, doc) } else { s.deps.Docs.RejectSuggestion(ctx, doc) }`, "excluded: exclusive branches", inventoryPairFacts{document: "same"}},
		{"exclusive switch", `switch { case closed: s.deps.Docs.ApplyOps(ctx, doc); case open: s.deps.Docs.ApplyOps(ctx, doc) }`, "excluded: exclusive branches", inventoryPairFacts{document: "same"}},
		{"distinct documents", `s.deps.Docs.ApplyOps(ctx, child); s.deps.Docs.ApplyOps(ctx, parent)`, "excluded: distinct documents", inventoryPairFacts{document: "distinct", evidence: "fixture: two distinct document IDs"}},
		{"new ledger after commit", `s.deps.Docs.ApplyOps(ctx, doc); ledger.Commit(ctx); s.sweep(ctx, doc)`, "excluded: different ledgers", inventoryPairFacts{document: "same"}},
		{"ambiguous identity", `s.deps.Docs.ApplyOps(ctx, first); s.deps.Docs.ApplyOps(ctx, second)`, "unresolved", inventoryPairFacts{}},
		{"same spelling is not identity", `s.deps.Docs.ApplyOps(ctx, key); s.deps.Docs.ApplyOps(ctx, key)`, "unresolved", inventoryPairFacts{}},
		{"incompatible inputs", `s.deps.Docs.MarkQuote(ctx, doc); s.deps.Docs.ProjectMark(ctx, root)`, "excluded: incompatible inputs", inventoryPairFacts{inputExclusion: "fixture refuses an anchor with a reply"}},
	} {
		t.Run("census/"+row.name, func(t *testing.T) {
			fset, functions := inventoryFixture(t, `func (s *server) route(ctx any, doc any) {
				ctx, ledger := s.deps.Docs.Join(ctx, tx)
				`+row.body+`
			}
			func (s *server) sweep(ctx any, doc any) {
				tx := s.begin(ctx)
				ctx, ledger := s.deps.Docs.Join(ctx, tx)
				s.deps.Docs.ApplyOps(ctx, doc)
				ledger.Commit(ctx)
			}`)
			operations := inventoryCollect(fset, functions, inventoryFixtureOpeners(), "server.route", "route ledger", nil, map[string]bool{})
			if len(operations) != 2 {
				t.Fatalf("got %d operation candidates, want 2", len(operations))
			}
			if got := inventoryClassifyPair(operations[0], operations[1], row.facts); got.state != row.want {
				t.Fatalf("got %s (%s), want %s", got.state, got.evidence, row.want)
			}
		})
	}
	for _, row := range []struct{ name, body string }{
		{"new production route", `func (s *server) newRoute() { ctx, ledger := s.deps.Docs.Join(ctx, tx); s.deps.Docs.ApplyOps(ctx, doc); s.deps.Docs.ApplyOps(ctx, doc) }`},
		{"operation in closure", `func (s *server) newRoute() { ctx, ledger := s.deps.Docs.Join(ctx, tx); callback := func() { s.deps.Docs.ApplyOps(ctx, doc) }; s.deps.Docs.ProjectMark(ctx, doc) }`},
	} {
		t.Run("census/"+row.name, func(t *testing.T) {
			fset, functions := inventoryFixture(t, row.body)
			operations := inventoryCollect(fset, functions, inventoryFixtureOpeners(), "server.newRoute", "ledger", nil, map[string]bool{})
			if len(operations) != 2 || !inventoryJoinsALedger(functions["server.newRoute"]) {
				t.Fatalf("new candidate escaped discovery: %v", inventoryMethodNames(operations))
			}
			if _, listed := inventoryCallSites["server.newRoute"]; listed {
				t.Fatal("fixture unexpectedly has a production disposition")
			}
		})
	}
}

func inventoryFixtureOpeners() map[string]bool {
	return map[string]bool{"ApplyOps": true, "ProjectMark": true, "AcceptSuggestion": true, "RejectSuggestion": true, "MarkQuote": true}
}

func inventoryFixture(t *testing.T, source string) (*token.FileSet, map[string]inventoryFunction) {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "fixture.go", "package fixture\n"+source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	functions := map[string]inventoryFunction{}
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok {
			continue
		}
		held := inventoryFunction{name: function.Name.Name, decl: function}
		if function.Recv != nil {
			held.receiver = inventoryTypeName(function.Recv.List[0].Type)
		}
		functions[held.key()] = held
	}
	return fset, functions
}

func inventoryRequireCall(t *testing.T, function inventoryFunction, receiver, method string, args ...string) {
	t.Helper()
	for _, call := range inventoryFunctionCalls(function) {
		if call.receiverText == receiver && call.name == method && slices.Equal(call.args, args) {
			return
		}
	}
	t.Fatalf("%s no longer supplies reviewed call %s.%s(%v)", function.key(), receiver, method, args)
}

func inventoryFunctionHasIdentifier(function inventoryFunction, name string) bool {
	found := false
	if function.decl != nil {
		ast.Inspect(function.decl.Body, func(node ast.Node) bool {
			if identifier, ok := node.(*ast.Ident); ok && types.ExprString(identifier) == name {
				found = true
			}
			return true
		})
	}
	return found
}

func inventoryRequireIf(t *testing.T, function inventoryFunction, condition string) *ast.IfStmt {
	t.Helper()
	var found *ast.IfStmt
	if function.decl != nil {
		ast.Inspect(function.decl.Body, func(node ast.Node) bool {
			if branch, ok := node.(*ast.IfStmt); ok && types.ExprString(branch.Cond) == condition {
				found = branch
			}
			return true
		})
	}
	if found == nil {
		t.Fatalf("%s no longer supplies reviewed condition %s", function.key(), condition)
	}
	return found
}

func inventoryRequireAssignment(t *testing.T, function inventoryFunction, left, right string) {
	t.Helper()
	found := false
	if function.decl != nil {
		ast.Inspect(function.decl.Body, func(node ast.Node) bool {
			assignment, ok := node.(*ast.AssignStmt)
			if ok && len(assignment.Lhs) == 1 && len(assignment.Rhs) == 1 && types.ExprString(assignment.Lhs[0]) == left && types.ExprString(assignment.Rhs[0]) == right {
				found = true
			}
			return true
		})
	}
	if !found {
		t.Fatalf("%s no longer supplies reviewed identity %s = %s", function.key(), left, right)
	}
}

func inventoryRequireCompositeField(t *testing.T, function inventoryFunction, typ, field, value string) {
	t.Helper()
	found := false
	if function.decl != nil {
		ast.Inspect(function.decl.Body, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok || types.ExprString(literal.Type) != typ {
				return true
			}
			for _, element := range literal.Elts {
				if pair, ok := element.(*ast.KeyValueExpr); ok && types.ExprString(pair.Key) == field && types.ExprString(pair.Value) == value {
					found = true
				}
			}
			return true
		})
	}
	if !found {
		t.Fatalf("%s no longer supplies %s.%s = %s", function.key(), typ, field, value)
	}
}

func inventoryCheckMarginGuard(t *testing.T, functions map[string]inventoryFunction) {
	t.Helper()
	if !inventoryReaches(functions, "Service.ProjectMark", "Service.applyMargin", map[string]bool{}) {
		t.Fatal("ProjectMark no longer reaches applyMargin; review later-operation guards")
	}
	if inventoryReaches(functions, "Service.ProjectMark", "Service.applyLiveOperation", map[string]bool{}) {
		t.Fatal("ProjectMark now reaches applyLiveOperation; the feasible routes require a new disposition")
	}
	if inventoryReaches(functions, "Service.ProjectMark", "Service.refuseStoredStateConflict", map[string]bool{}) {
		t.Fatal("ProjectMark now reaches the stored-state guard; the feasible routes require a new disposition")
	}
	margin, split := functions["Service.runMargin"]
	if !split {
		margin = functions["Service.applyMargin"]
	}
	mapWrite := false
	for _, call := range inventoryFunctionCalls(margin) {
		if call.name == "Set" && call.receiverText == "marks" {
			mapWrite = true
		}
	}
	if !mapWrite {
		t.Fatalf("%s no longer writes the marks map; reassess its operation", margin.key())
	}
	if _, hasGuard := functions["Service.refuseStoredStateConflict"]; hasGuard {
		if !inventoryReaches(functions, "Service.applyLiveOperation", "Service.refuseStoredStateConflict", map[string]bool{}) {
			t.Fatal("the text-operation conflict guard is disconnected")
		}
		t.Log("source guard reach: text operation -> refuseStoredStateConflict; ProjectMark -> applyMargin, no block/fragment guard")
	} else {
		if !inventoryReaches(functions, "Service.applyLiveOperation", "Service.readForkTree", map[string]bool{}) {
			t.Fatal("source has neither the stored-state guard nor the comparison fork path; reassess guard reach")
		}
		t.Log("source guard reach: this comparison source has no refuseStoredStateConflict and uses readForkTree; ProjectMark still reaches margin only")
	}
}

func inventoryCheckRouteEntries(t *testing.T, fset *token.FileSet, functions map[string]inventoryFunction) {
	t.Helper()
	for _, entry := range []struct{ route, root string }{
		{"acceptComment", "commentActionAs"}, {"rejectComment", "commentActionAs"}, {"putCommentStateV2", "commentActionAs"},
		{"deleteComment", "deleteCommentAs"}, {"deleteCommentV2", "deleteCommentAs"},
		{"createComment", "writeComment"}, {"createArtifactComment", "writeComment"},
		{"createIssueCommentV2", "writeComment"}, {"createArtifactCommentV2", "writeComment"},
		{"rewriteAsk", "writeRunRewrite"}, {"rewriteAskWithInstructions", "writeRunRewrite"},
		{"patchIssue", "writeIssueAttempt"}, {"patchIssueV2", "writeIssueAttempt"},
		{"changeIssueStatus", "changeIssueStatusFrom"}, {"createIssueStatusWrite", "writeIssueAttempt"},
		{"repairIssueAsksHook", "repairIssueAsksOf"}, {"repairIssueAsks", "repairIssueAsksOf"},
	} {
		if !inventoryReaches(functions, "server."+entry.route, "server."+entry.root, map[string]bool{}) {
			t.Errorf("route entry server.%s no longer reaches reviewed root server.%s", entry.route, entry.root)
		}
		path := functions["server."+entry.route]
		if path.decl != nil {
			t.Logf("route entry server.%s -> server.%s (%s)", entry.route, entry.root, inventoryPosition(fset, path.decl.Pos()))
		}
	}
	inventoryRequireCall(t, functions["server.changeIssueStatusFrom"], "run", "steps", "ctx", "plan.steps")
	inventoryRequireCall(t, functions["statusChangeRun.steps"], "s", "writeIssue", "ctx", "run.call(step, fence, claim)")
	inventoryRequireAssignment(t, functions["statusChangeRun.steps"], "s", "run.server")
}

func inventoryReaches(functions map[string]inventoryFunction, from, target string, seen map[string]bool) bool {
	if from == target {
		return true
	}
	function, present := functions[from]
	if !present || seen[from] {
		return false
	}
	seen[from] = true
	for _, call := range inventoryFunctionCalls(function) {
		if call.callee != "" && inventoryReaches(functions, call.callee, target, seen) {
			return true
		}
	}
	return false
}

type inventoryFunction struct {
	receiver, name string
	decl           *ast.FuncDecl
}

func (f inventoryFunction) key() string {
	if f.receiver == "" {
		return f.name
	}
	return f.receiver + "." + f.name
}

func (f inventoryFunction) receiverName() string {
	if f.decl == nil || f.decl.Recv == nil || len(f.decl.Recv.List) != 1 || len(f.decl.Recv.List[0].Names) != 1 {
		return ""
	}
	return f.decl.Recv.List[0].Names[0].Name
}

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
			tb.Fatalf("parse %s: %v", name, err)
		}
		parsed++
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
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
		tb.Fatalf("%s holds no non-test Go source", dir)
	}
	return functions
}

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

type inventoryCall struct {
	callee, receiverText, name string
	args                       []string
	pos                        token.Pos
	branches                   []inventoryBranch
}

func (c inventoryCall) operationName() string {
	if c.receiverText == "docs" {
		return "docs." + c.name
	}
	return c.name
}

func inventoryFunctionCalls(function inventoryFunction) []inventoryCall {
	if function.decl == nil {
		return nil
	}
	receiver := function.receiverName()
	serviceArgs := map[string]bool{}
	for _, parameter := range function.decl.Type.Params.List {
		if inventoryTypeName(parameter.Type) == "API" || inventoryTypeName(parameter.Type) == "Service" {
			for _, name := range parameter.Names {
				serviceArgs[name.Name] = true
			}
		}
	}
	var stack []ast.Node
	var calls []inventoryCall
	ast.Inspect(function.decl.Body, func(node ast.Node) bool {
		if node == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, node)
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		made := inventoryCall{pos: call.Pos()}
		for _, argument := range call.Args {
			made.args = append(made.args, types.ExprString(argument))
		}
		switch called := call.Fun.(type) {
		case *ast.Ident:
			made.name, made.callee = called.Name, called.Name
			for _, binding := range function.decl.Body.List {
				assignment, ok := binding.(*ast.AssignStmt)
				if !ok || len(assignment.Lhs) != 1 || len(assignment.Rhs) != 1 || types.ExprString(assignment.Lhs[0]) != called.Name {
					continue
				}
				if _, ok := assignment.Rhs[0].(*ast.FuncLit); ok {
					made.callee = ""
				}
			}
		case *ast.SelectorExpr:
			made.name, made.receiverText = called.Sel.Name, types.ExprString(called.X)
			if identifier, ok := called.X.(*ast.Ident); ok {
				if receiver != "" && identifier.Name == receiver {
					made.callee = function.receiver + "." + made.name
				} else if serviceArgs[identifier.Name] {
					made.callee = "Service." + made.name
				}
			}
		default:
			return true
		}
		for _, ancestor := range stack {
			switch branch := ancestor.(type) {
			case *ast.IfStmt:
				arm := ""
				if call.Pos() >= branch.Body.Pos() && call.End() <= branch.Body.End() {
					arm = "then"
				} else if branch.Else != nil && call.Pos() >= branch.Else.Pos() && call.End() <= branch.Else.End() {
					arm = "else"
				}
				if arm != "" {
					made.branches = append(made.branches, inventoryBranch{key: fmt.Sprint(branch.Pos()), arm: arm, condition: types.ExprString(branch.Cond)})
				}
			case *ast.SwitchStmt:
				for index, statement := range branch.Body.List {
					clause := statement.(*ast.CaseClause)
					if call.Pos() >= clause.Pos() && call.End() <= clause.End() {
						made.branches = append(made.branches, inventoryBranch{key: fmt.Sprint(branch.Pos()), arm: strconv.Itoa(index), condition: "switch " + inventorySwitchTag(branch)})
					}
				}
			}
		}
		calls = append(calls, made)
		return true
	})
	sort.SliceStable(calls, func(i, j int) bool { return calls[i].pos < calls[j].pos })
	return calls
}

func inventorySwitchTag(branch *ast.SwitchStmt) string {
	if branch.Tag == nil {
		return "conditions"
	}
	return types.ExprString(branch.Tag)
}

func inventoryOpeners(tb testing.TB, functions map[string]inventoryFunction) map[string]bool {
	tb.Helper()
	if _, present := functions[inventoryOpenerFunc]; !present {
		tb.Fatalf("missing %s", inventoryOpenerFunc)
	}
	callers := map[string][]string{}
	for key, function := range functions {
		for _, call := range inventoryFunctionCalls(function) {
			if call.callee != "" {
				callers[call.callee] = append(callers[call.callee], key)
			}
		}
	}
	reaching := map[string]bool{inventoryOpenerFunc: true}
	for frontier := []string{inventoryOpenerFunc}; len(frontier) > 0; {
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
	for name := range reaching {
		function := functions[name]
		if !ast.IsExported(function.name) || function.receiver != "Service" && function.receiver != "" {
			continue
		}
		if function.receiver == "Service" {
			openers[function.name] = true
		} else {
			openers["docs."+function.name] = true
		}
	}
	if len(openers) == 0 {
		tb.Fatal("no docs operation reaches openLiveOperation")
	}
	return openers
}

func inventoryDocsReceiver(receiver string) bool {
	return receiver == "Docs" || strings.HasSuffix(receiver, ".Docs")
}

func inventoryIsOperation(call inventoryCall, openers map[string]bool) bool {
	return inventoryDocsReceiver(call.receiverText) && openers[call.name] || call.receiverText == "docs" && openers["docs."+call.name]
}

func inventoryJoinsALedger(function inventoryFunction) bool {
	for _, call := range inventoryFunctionCalls(function) {
		if call.name == "Join" && inventoryDocsReceiver(call.receiverText) {
			return true
		}
	}
	return false
}

func inventoryCollect(fset *token.FileSet, functions map[string]inventoryFunction, openers map[string]bool, name, scope string, inherited []inventoryBranch, onPath map[string]bool) []inventoryOperation {
	function, present := functions[name]
	if !present || onPath[name] {
		return nil
	}
	onPath[name] = true
	defer delete(onPath, name)
	var opened []inventoryOperation
	for _, call := range inventoryFunctionCalls(function) {
		branches := slices.Clone(inherited)
		for _, branch := range call.branches {
			branch.key = name + ":" + branch.key
			branches = append(branches, branch)
		}
		if inventoryIsOperation(call, openers) {
			opened = append(opened, inventoryOperation{method: call.operationName(), document: inventoryDocumentOf(call), at: inventoryPosition(fset, call.pos), scope: scope, branches: branches})
			continue
		}
		if call.callee == "" {
			continue
		}
		nextScope := scope
		if child, present := functions[call.callee]; present && inventoryJoinsALedger(child) {
			nextScope = inventoryPosition(fset, call.pos) + " -> " + call.callee
		}
		opened = append(opened, inventoryCollect(fset, functions, openers, call.callee, nextScope, branches, onPath)...)
	}
	return opened
}

func inventoryDocumentOf(call inventoryCall) string {
	argument := 1
	if call.receiverText == "docs" {
		argument = 2
	}
	if len(call.args) <= argument {
		return "unresolved document"
	}
	return call.args[argument]
}

func inventoryMethodNames(operations []inventoryOperation) []string {
	var names []string
	for _, operation := range operations {
		names = append(names, operation.method+" on "+operation.document)
	}
	return names
}

func inventoryPosition(fset *token.FileSet, pos token.Pos) string {
	at := fset.Position(pos)
	return filepath.Base(filepath.Dir(at.Filename)) + "/" + filepath.Base(at.Filename) + ":" + strconv.Itoa(at.Line)
}

func inventorySortedKeys[V any](held map[string]V) []string {
	keys := make([]string, 0, len(held))
	for key := range held {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
