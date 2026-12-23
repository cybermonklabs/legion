// Package threadwrites holds the inventory of the writes into a thread: each write in a non-test
// file under internal/dispatch or cmd/dispatch-seed that inserts a comment, a message or an ask,
// writes an ask's answer, or calls one of the writers named below is at a site Sites lists, one
// write to a site, and each site Sites lists still makes its write.
//
// A person's own answer, review or decline takes the thread out of their Inbox, and their own
// reply keeps it there. TestTheWritersOwnAnswerOrDeclineDismissesTheThreadAndTheirReplyKeepsIt
// (internal/dispatch/api/own_dismiss_test.go) gives each site of Sites a row that names the route
// reaching it and whether it dismisses, and drives it, or says why no person's write reaches it.
// A new write into a thread is refused until it is listed here and given its row, so a system
// writer behind the same SQL as a person's write is never passed over.
//
// A site is "<file>#<function> <write>": the file from internal/dispatch, or from the module for
// a file of cmd/dispatch-seed; the top-level function that holds the write by its own name (a
// method's without its receiver), the package-level variable or constant that holds it by its
// first name, or "(package level)" in any other declaration; and the write. A write is read as it
// is written: a string literal whose statement inserts into comments, messages or asks ("insert
// comments") or sets an ask's answer ("set asks.answer"); a bare call of queueCommentRow by that
// name; a call of the method closeAskTx or createStoredMessage, through a selector
// ("s.closeAskTx"), so a bare call of a function of that name is not read; and a call of Answered,
// Restored, Recorded, Resolved, Reopened or AnswerFacts qualified by the name asks
// ("asks.Answered").
package threadwrites

import (
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each write into a thread at a site Sites does not list, a second write at one
// site, and each listed site that makes no write.
var Analyzer = newAnalyzer(Sites)

// newAnalyzer is the rule over sites, the census of the sites that write into a thread: the
// module's own (Sites), or a test's.
func newAnalyzer(sites []string) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name: "threadwrites",
		Doc:  "reports a write into a thread in a non-test file under internal/dispatch or cmd/dispatch-seed (a comment, message or ask inserted, an ask's answer set, or a bare call of queueCommentRow, a call of the method closeAskTx or createStoredMessage, or of asks.Answered, Restored, Recorded, Resolved, Reopened or AnswerFacts) at a site threadwrites.Sites does not list, a second write at one site, and a listed site that makes none",
		Run:  func(pass *analysis.Pass) (any, error) { return nil, run(pass, sites) },
	}
}

// Sites is every site under internal/dispatch and cmd/dispatch-seed that writes into a thread,
// sorted. Each has a row of ownDismissInventory (internal/dispatch/api/own_dismiss_test.go), which
// holds this list to its rows.
var Sites = []string{
	"api/ask_rewrite.go#sendRewriteSideQuestion createStoredMessage",
	"api/ask_transitions.go#answerTransition asks.Answered",
	"api/ask_transitions.go#closeAsk closeAskTx",
	"api/asks.go#openAsk insert asks",
	"api/broadcasts.go#writeBroadcast insert messages",
	"api/comment_create.go#queueCommentRow insert comments",
	"api/comment_create.go#queueIssueComment queueCommentRow",
	"api/comment_create.go#writeComment queueCommentRow",
	"api/comment_delivery.go#answerCommentDelivery insert comments",
	"api/message_delivery.go#insertSessionReply insert messages",
	"api/messages.go#createStoredMessage insert messages",
	"api/messages.go#postIssueMessage createStoredMessage",
	"api/messages.go#sendAgentMessage createStoredMessage",
	"api/reviews.go#openApprovalAsk insert asks",
	"api/reviews.go#recordReview closeAskTx",
	"api/system_message.go#postSystemMessage createStoredMessage",
	"asks/settle.go#Queue set asks.answer",
	"cmd/dispatch-seed/inbox_reader.go#writeReaderConversations insert messages",
	"cmd/dispatch-seed/write_deliveries.go#transitionAsk asks.Answered",
	"cmd/dispatch-seed/write_deliveries.go#transitionAsk asks.Resolved",
	"cmd/dispatch-seed/write_items.go#askStoreWrite asks.AnswerFacts",
	"cmd/dispatch-seed/write_items.go#writeAsks insert asks",
	"cmd/dispatch-seed/write_items.go#writeComments insert comments",
	"cmd/dispatch-seed/write_items.go#writeMessages insert messages",
	"docs/approval_carry.go#answerApprovalAsk asks.Answered",
	"docs/ask_blocks.go#createAskBlock insert asks",
	"docs/ask_blocks.go#restoreRetractedAsk asks.Restored",
	"docs/ask_row.go#PlanAskResolution asks.Resolved",
	"docs/ask_row.go#WriteRestoredAsks asks.Reopened",
	"docs/decision_step_catch_up.go#applyCaughtUpEvent asks.Recorded",
	"graphcensus/backfill_asks.go#writeAskBatch asks.AnswerFacts",
	"store/storetest/listseed/listseed.go#answersAgainStatement insert messages",
	"store/storetest/listseed/listseed.go#answersStatement insert messages",
	"store/storetest/listseed/listseed.go#asksStatement insert asks",
	"store/storetest/listseed/listseed.go#documentCommentsStatement insert comments",
	"store/storetest/listseed/listseed.go#issueCommentsStatement insert comments",
	"store/storetest/listseed/listseed.go#ownRepliesStatement insert messages",
	"store/storetest/listseed/listseed.go#rootsStatement insert messages",
	"store/storetest/listseed/listseed.go#threadAsksStatement insert asks",
	"store/storetest/send_request_key_column.go#SendRequestKeyColumnInsert insert messages",
}

const (
	// dispatchDirectory is the directory, within the module, a site's file is named from, and
	// seedDirectory the one whose files a site names from the module.
	dispatchDirectory = "internal/dispatch/"
	seedDirectory     = "cmd/dispatch-seed/"
	// packageLevel is the function of a site outside any function.
	packageLevel = "(package level)"
)

var (
	threadInsert = regexp.MustCompile(`(?i)\binsert\s+into\s+(comments|messages|asks)\b`)
	askAnswer    = regexp.MustCompile(`(?is)\bupdate\s+asks\s+set\b[^;]*?\banswer\s*=`)
)

// askCalls are the functions of package asks that write an ask's answer state, by their names.
var askCalls = []string{"Answered", "Restored", "Recorded", "Resolved", "Reopened", "AnswerFacts"}

func run(pass *analysis.Pass, sites []string) error {
	// first is where each site of the pass writes first, so a second write at it is reported.
	first := map[string]token.Pos{}
	files := map[string]*ast.File{}
	directory := ""
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		site, ok := report.SiteOf(pass, file.Package)
		if !ok {
			continue
		}
		name, ok := siteFile(site.Path)
		if !ok {
			continue
		}
		files[name] = file
		directory = path.Dir(name)
		for _, declaration := range file.Decls {
			for _, part := range declarationParts(declaration) {
				ast.Inspect(part.node, func(node ast.Node) bool {
					for _, write := range writesAt(node) {
						key := name + "#" + part.function + " " + write
						if at, seen := first[key]; seen {
							report.Reportf(pass, node.Pos(), "%s writes into a thread a second time (its first write is at line %d): one site names one write, so give each write a function of its own and each its entry in threadwrites.Sites",
								key, pass.Fset.Position(at).Line)
							continue
						}
						first[key] = node.Pos()
						if !slices.Contains(sites, key) {
							report.Reportf(pass, node.Pos(), "%s writes into a thread, and threadwrites.Sites does not list it: list it there, and give it a row of ownDismissInventory (internal/dispatch/api/own_dismiss_test.go) that names the route reaching it and whether it dismisses the writer's thread",
								key)
						}
					}
					return true
				})
			}
		}
	}
	if directory == "" {
		return nil
	}
	for _, entry := range sites {
		file, write, _ := strings.Cut(entry, "#")
		function, _, _ := strings.Cut(write, " ")
		if strings.HasPrefix(write, packageLevel+" ") {
			function = packageLevel
		}
		if path.Dir(file) != directory {
			continue
		}
		if _, seen := first[entry]; seen {
			continue
		}
		report.Absence(pass, astread.DeclarationOf(files[file], function), "%s is an entry of threadwrites.Sites and makes that write no more: take it off the list, and its rows off ownDismissInventory (internal/dispatch/api/own_dismiss_test.go)",
			entry)
	}
	return nil
}

// declarationPart is a part of a top-level declaration that a site names by one function: a
// function, one value of a var or const declaration, or any other declaration.
type declarationPart struct {
	function string
	node     ast.Node
}

// declarationParts is each part of declaration that a site names: a function by its own name, each
// value of a var or const declaration by its first name, and any other declaration as packageLevel.
func declarationParts(declaration ast.Decl) []declarationPart {
	switch declaration := declaration.(type) {
	case *ast.FuncDecl:
		return []declarationPart{{declaration.Name.Name, declaration}}
	case *ast.GenDecl:
		var parts []declarationPart
		for _, spec := range declaration.Specs {
			if value, ok := spec.(*ast.ValueSpec); ok && len(value.Names) > 0 {
				parts = append(parts, declarationPart{value.Names[0].Name, value})
				continue
			}
			parts = append(parts, declarationPart{packageLevel, spec})
		}
		return parts
	}
	return []declarationPart{{packageLevel, declaration}}
}

// siteFile is a file of the module, by its path from the module, as a site names it, and false for
// a file outside internal/dispatch and cmd/dispatch-seed.
func siteFile(module string) (string, bool) {
	if name, ok := strings.CutPrefix(module, dispatchDirectory); ok {
		return name, true
	}
	if strings.HasPrefix(module, seedDirectory) {
		return module, true
	}
	return "", false
}

// writesAt is each write into a thread that node makes by itself, as a site names it.
func writesAt(node ast.Node) []string {
	switch node := node.(type) {
	case *ast.BasicLit:
		if node.Kind != token.STRING {
			return nil
		}
		statement, err := strconv.Unquote(node.Value)
		if err != nil {
			return nil
		}
		var writes []string
		for _, match := range threadInsert.FindAllStringSubmatch(statement, -1) {
			writes = append(writes, "insert "+strings.ToLower(match[1]))
		}
		if askAnswer.MatchString(statement) {
			writes = append(writes, "set asks.answer")
		}
		return writes
	case *ast.CallExpr:
		switch called := node.Fun.(type) {
		case *ast.Ident:
			if called.Name == "queueCommentRow" {
				return []string{called.Name}
			}
		case *ast.SelectorExpr:
			switch name := called.Sel.Name; {
			case name == "closeAskTx" || name == "createStoredMessage":
				return []string{name}
			case slices.Contains(askCalls, name):
				if qualifier, ok := called.X.(*ast.Ident); ok && qualifier.Name == "asks" {
					return []string{"asks." + name}
				}
			}
		}
	}
	return nil
}
