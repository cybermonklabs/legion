// Package indexwriters holds the register of the passes that write a projected table or the
// node and tuple store: every function or package-level variable of a non-test Go file of
// internal/dispatch or cmd that writes document_blocks, block_refs, comments, graph_nodes or
// graph_tuples, by a statement of its own or through one of graphstore's writers
// (graphstoretest.WriteFunctions), is a key of IndexPasses, with what that pass reads to decide
// what it writes; and each key still names such a pass.
//
// A pass that reads the thing itself - a document's render, a request's body, a batch of events -
// is a writer; one that reads a projected table or the store to decide what to write into the
// other is a repair, and no such pass may exist (TestTheIndexPassesAreStoreWritersAndNoRepairExists,
// internal/dispatch/docs/block_index_writers_test.go, proves the two block-index passes write all
// three in one transaction). The register keeps that question asked: a pass added to the tree and
// not named fails until someone says what it reads, and its message names the sides of a
// projection its own statements read (a projected table, the store, or neither), so a reader sees
// whether it is a writer or a repair. A key that names no writer any more is refused too, so the
// register stays the list it says it is.
//
// A statement is read as package sqltext folds it, in any case and over any whitespace. A
// constant, or a package-level variable whose value is text, is no pass: sqltext folds its
// statement into the function that names it, which is found there. Any other package-level value
// that holds a statement, such as a slice or a map literal a function runs through an index or a
// range, is folded into no function, so the value is the pass. A use of the store's writer is a
// selector, called or passed on as a value, that names one of graphstore's package-level functions
// graphstoretest.WriteFunctions lists, whatever name the file imports graphstore under;
// graphstore's own statements are read as statements. A pass is a function or a method, or a
// package-level variable whose value holds a statement no function folds or names one of the
// store's writers. A key is the file, from internal/dispatch where it lives under it and from the
// module otherwise, a '#', and the pass's own name (a method's without its receiver, and a
// declaration's of several names with one value its names joined by ", "). The rule is judged in
// each package's own pass: an unlisted pass at its statement or selector, a stale key at its pass's
// declaration, or the file's package clause where the pass is gone, or the package clause of the
// package's first file where the file is gone.
package indexwriters

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each pass of a non-test file of internal/dispatch or cmd, a function or a
// package-level variable, that writes a projected table or the store and that IndexPasses does not
// name, and each key of IndexPasses that names none.
var Analyzer = &analysis.Analyzer{
	Name:     "indexwriters",
	Doc:      "reports a function or a package-level variable of a non-test file of internal/dispatch or cmd that writes document_blocks, block_refs, comments, graph_nodes or graph_tuples, by a statement or through a writer of graphstore, and that indexwriters.IndexPasses does not name, and a key that names no such function or variable",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

const (
	module            = report.ModulePath + "/"
	graphstorePackage = module + "internal/dispatch/graphstore"
	dispatchPrefix    = "internal/dispatch/"
)

var judged = []string{"internal/dispatch", "cmd"}

var (
	projectedWrite = regexp.MustCompile(`(?is)\b(?:insert\s+into|update|delete\s+from)\s+(?:document_blocks|block_refs|comments|graph_nodes|graph_tuples)\b`)
	projectionRead = regexp.MustCompile(`(?is)(\bdelete\s+)?\b(?:from|join)\s+(document_blocks|block_refs|comments|graph_nodes|graph_tuples|graph_tuples_current)\b`)
)

var writeFunctions = graphstoretest.WriteFunctions()

// IndexPasses is every pass that writes document_blocks, block_refs, comments, graph_nodes or
// graph_tuples, by a statement of its own or through the store's writer (graphstore.Write and the
// calls beside it), keyed by the file and the function or package-level variable the statement or
// the use lives in, with what that pass reads to decide what it writes. A pass that reads the thing
// itself is a writer; one that reads a projected table or the store to decide what to write into
// the other is a repair, and no such pass exists.
var IndexPasses = map[string]string{
	"api/comment_actions.go#commentActionAs":                   "the request naming the action and the comment it acts on",
	"api/comment_actions.go#reopenCommentAs":                   "the reopen request",
	"api/comment_create.go#writeComment":                       "the create request's own body",
	"api/comment_actions.go#editCommentAs":                     "the edit request's own body, the comment's row it locked and the comment's own event",
	"api/asks.go#writeAskEdit":                                 "the edit's wording (the edit request's own body, or a Rewrite's result), the ask's row its caller locked and the ask's own event",
	"api/comment_delivery.go#answerCommentDelivery":            "the reply a delivery recorded",
	"api/comment_create.go#queueCommentRow":                    "the comment its caller writes: the create request's own body, or the issue write's own words",
	"api/comment_create.go#queueCommentCreated":                "the facts the comment's row write stated and the comment.created event it appended",
	"api/message_corrections.go#editMessageAs":                 "the edit request's own body, the message's row it locked and the message's own event",
	"api/message_corrections.go#deleteMessageAs":               "the delete request, the message's row it locked and the message's own event",
	"api/comment_delete.go#deleteCommentAs":                    "the delete request, the comment's row it locked and the comment's own event",
	"api/comment_actions.go#recordOrphanedCommentAnchor":       "the comment its caller locked and the document write that found its anchor's mark gone",
	"api/post_history.go#clearDeletedPostBody":                 "the delete request and the post it deletes, which its caller locked",
	"api/relay_intent.go#settleRelayIntent":                    "the delivery intent and attempt the relay settles",
	"api/comment_delivery.go#queueAnsweredDelivery":            "the attempt the answer flipped and the answer's own event",
	"asks/followers.go#Follow":                                 "the ask and the session its caller names",
	"asks/followers.go#queueFollow":                            "the ask and the session its caller names",
	"asks/followers.go#Queue":                                  "the ask and the author its caller's plan names",
	"api/server.go#appendCausingEvent":                         "the event its caller appends and the facts its caller's write stated before it",
	"api/asks.go#openAsk":                                      "the ask the create request opens and the event it appended after the follow",
	"api/reviews.go#renewApprovalAsk":                          "the open approval request, the requester and the event the renewal appended",
	"asks/settle.go#Queue":                                     "the transition its caller names",
	"api/ask_transitions.go#closeAskTx":                        "the transition the answer, resolve or decline request makes and the event it appended",
	"api/issue_ask_lifecycle.go#queueRestoredAskEvents":        "the asks an issue's reopen restores and the events it appended",
	"api/issue_ask_lifecycle.go#recordWithdrawnAsksTx":         "the asks an issue's close withdraws and the events it appended",
	"docs/approval_carry.go#answerApprovalAsk":                 "the approval the carry answers and the event it appended",
	"docs/ask_blocks.go#claimCopies":                           "the copies the settlement's reconciliation read, the blocks its version indexed, and the copied_from each block node of the document holds",
	"asks/invalid.go#PlanInvalidReasons":                       "the readability the settlement's reconciliation read of the document's ask blocks, and the invalid value each of their asks' nodes holds",
	"docs/ask_blocks.go#planRemovalRetractions":                "the asks whose blocks the settlement's reconciliation read again, and the removed_by each of their nodes holds",
	"asks/followers.go#CatchUpFollower":                        "the follower rows another build recorded and what the ask's node already states of them",
	"graphcensus/backfill_asks.go#writeAskBatch":               "each pre-store asks row's own content",
	"graphcensus/backfill_asks.go#writeAskFollowerBatch":       "each pre-store ask_followers row's own content",
	"docs/settlement.go#appendEvents":                          "the facts the settlement's index pass, its asks' nodes, ties and follows and its answer states stated and the events it appended after them",
	"api/reviews.go#openApprovalAsk":                           "the approval request the request opens and the ask.opened it appended",
	"docs/ask_blocks.go#createAskBlock":                        "the ask block the settlement opens and the document that holds it",
	"docs/new_document.go#QueueNewArtifact":                    "the document the write creates, the node the store holds at its address, and the event its caller appends",
	"api/messages.go#createStoredMessage":                      "the message the request stores and the event it appended",
	"api/message_delivery.go#insertSessionReply":               "the session's reply the request stores and the event it appended",
	"api/broadcasts.go#writeBroadcast":                         "each copy the broadcast stores and the event it appended for it",
	"api/reasoning_write.go#writeReasoningNodes":               "the request's nodes and tuples, its credential, the project of the issue it names and the state of each node it writes under",
	"api/reasoning_write.go#writeReasoningPointer":             "the request's tuple, the node it goes out of and the far ends it names",
	"api/reasoning_write.go#writeNodeState":                    "the request's state, the node's own row, the rows of every node under a node it takes gone, and the issue it stands under",
	"api/issue_patch.go#writeIssueAttempt":                     "the write's own fields (the PATCH's body, or a status change step's), the issue's row it locked and the issue's own event",
	"api/going.go#recordGoingRequest":                          "the POST's question, its project and the credential it proved",
	"api/going.go#appendGoingEvent":                            "the frame its writer hands it and the run's last sequence",
	"api/going.go#lockGoingRun":                                "one going_requests row an earlier build recorded with no node, and that run's going_events rows",
	"graphcensus/backfill.go#writeOwedRun":                     "one going_requests row an earlier build recorded with no node, and that run's going_events rows",
	"api/going.go#goRunGone":                                   "the interaction node of a run more than an hour old, as the store holds it, and the run's going_requests row",
	"goingrun/interaction.go#writeGoingRunInteraction":         "the run's id, owner, project, conversation and creation time, supplied by creation or by the row of a run with no node",
	"goingrun/interaction.go#sweepGoingConversation":           "the newest run's age and the interaction nodes of the expired conversation",
	"graphcensus/backfill.go#writeRunFrames":                   "each going_events row an earlier build appended with no frame value, and the run's node row it takes first",
	"graphcensus/backfill.go#writeGoneRun":                     "the interaction node whose going_requests row an earlier build deleted, and that the row is gone",
	"graphcensus/backfill.go#writeEndedPreventions":            "the prevented_by tuples the store asserts now at a check whose block node is gone or whose document is retired",
	"docs/retire.go#retireDocument":                            "the document the caller retires, the prevented_by tuples the store asserts at its blocks, and the document.retired event it appended",
	"docs/retire.go#writeRetiredNode":                          "the retired document's row, the node the store holds of it and the facts its caller states beside it",
	"api/decisions.go#keepDecisionNode":                        "the Keep request, the decision the person read, and the kept_by its node holds",
	"docs/decision_restore.go#writeVersion":                    "the facts the version's index pass stated and the event that recorded the version",
	"docs/decision_restore.go#writeFacts":                      "the restore's and the conversion's plan, read off the documents and the asks rows it locked",
	"docs/removed_by.go#queueRemovals":                         "the answered asks a person's own write took the blocks of out and the person it was made for",
	"api/block_cut_hook.go#writeBlockCut":                      "the hook request's own body (the block's excerpt, and the text the cut was made from or the loss of it) and the block's document_blocks row of the document's latest indexed version, which it updates",
	"api/artifact_removal.go#removeArtifact":                   "the document the request removes, the changed_by_run its node states, the lenses that stand on its node, and the event it appended",
	"api/artifacts.go#storeArtifact":                           "the facts the upload's index pass stated, the uploaded document and the event the upload appended",
	"api/artifacts.go#commitArtifactVersionEvent":              "the facts the version's index pass stated and the event that recorded the version",
	"api/issue_create.go#createIssueFrom":                      "the facts the spec's index pass stated, the issue the request creates and the issue's own event",
	"cmd/dispatch-seed/write_docs.go#writeDocument":            "the facts the seeded version's index pass stated and the seed's own plan",
	"docs/block_index.go#indexStoredVersion":                   "the facts the version's index pass stated, for the tick's pass over an owed document and the decisions step's restore, the version's cause and the publication event its transaction appends",
	"cmd/dispatch-seed/write_items.go#writeComments":           "the seed's own plan",
	"cmd/dispatch-seed/write_core.go#writeIssues":              "the seed's own plan",
	"cmd/dispatch-seed/write_items.go#writeAsks":               "the seed's own plan",
	"cmd/dispatch-seed/write_items.go#writeMessages":           "the seed's own plan",
	"cmd/dispatch-seed/write_items.go#writeFollowerNodes":      "the seed's own plan",
	"graphcensus/backfill_blocks.go#writeBlockBatch":           "each pre-store document_blocks row's own content and the document it is in",
	"graphcensus/backfill_block_refs.go#writeBlockRefBatch":    "each pre-store block_refs row's own content",
	"refs/comment_nodes.go#Queue":                              "each comments row whose node the write states, read from the row's own content, and the event that stored it",
	"graphcensus/backfill_roles.go#writeRoleBatch":             "the roles a row addresses now or an event ever addressed (addressedRoles)",
	"graphcensus/backfill_sessions.go#writeSessionBatch":       "the sessions a row names now or an ask.follower_added event ever named (recordedSessions)",
	"graphcensus/projects_backfill.go#writeObjectBatch":        "the issue, document, ask and message rows their marker does not mark",
	"graphcensus/projects_backfill.go#writeScopeBatch":         "the comment and block nodes that name no project, and the rows their project is read from",
	"graphcensus/orphans.go#StateOrphanedGone":                 "each document node not gone at an issue's address that no artifacts row stands behind, the store's row of that node, and the artifact.removed event naming the address as its cause",
	"graphcensus/orphans.go#StateStaleLensesGone":              "each lens's recorded row and the artifacts row at its document's address, the rows of every node beneath each stale one, and the database's clock",
	"graphstore/lens_row.go#queueLensArtifactIDs":              "the part_of tuples the write places lenses by, the artifacts row at the address of the document each names, and the artifact_id each lens holds",
	"graphstore/arms.go#nodeArm":                               "the nodes its caller states",
	"graphstore/arms.go#claimArms":                             "the claims its caller states",
	"graphstore/arms.go#tupleInsert":                           "the tuples its caller states",
	"graphstore/graphseedtest/graphseedtest.go#SeedAuthorOnly": "the nodes its test hands it, and whether the store holds each",
	"graphstore/graphseedtest/graphseedtest.go#SeedSupertags":  "the type names its test hands it",
	"graphstore/write.go#queueNodes":                           "the nodes its caller states and the rows of them it moves",
	"graphstore/write.go#nodeMove, keptCauseNodeMove":          "the nodes queueNodes hands it, the rows of them it moves, and the row before the move of each node whose cause it keeps",
	"graphstore/append.go#queueAppendStatement":                "the tuples its caller states and the node rows its own node write marked",
	"graphstore/append.go#queueChangedByRun":                   "the changed_by_run tuples the write owes its run, and the newest changed_by_run each node holds to that run",
	"graphstore/scope.go#FillScopes":                           "the nodes its caller names and the rows of them it fills",
	"outbox/publisher.go#recordBatch":                          "the batch of events the publisher sent and the destinations each reached",
	"outbox/mentions.go#recordFallbackCopies":                  "the fallback copies the pass published and the topic each reached",
	"refs/blocks.go#Queue":                                     "the version's render, each decision's stored decided_by, the copied_from each block the render drops states, where another release indexed the document since the store stated it, what the store still asserts against that render, the pointer tuples the store holds at each block the render drops, and a late pass's publication positions",
	"refs/block_nodes.go#queueBlockParents":                    "the version's render",
	"refs/block_nodes.go#queueBlockRefs":                       "the version's render, each decision's stored decided_by, the document's published positions for target moves, and each found named row's authoritative tuple publication",
	"refs/block_nodes.go#queueCopied":                          "the authoritative tuple publication each found named row copied",
	"refs/block_nodes.go#queueRehomed":                         "the version's render, and the node each of the document's surviving block_refs rows names",
	"refs/decision_nodes.go#Queue":                             "the version's render and the credential its write proved",
	"refs/refs.go#queueStamp":                                  "the event that recorded the write",

	"api/artifact_removal_hook.go#removeTestArtifact":                  "the artifact the request removes, the changed_by_run its node states, the lenses that stand on its node, the event it appended, and for a document the store's statement of its blocks, which it states gone",
	"api/route_api_v1_~test_node-visibility+post.go#setNodeVisibility": "the node's own row in the store, which it writes again with only its visibility moved",
}

type write struct {
	at   token.Pos
	text string
}

type unit struct {
	name       string
	at         token.Pos
	statements []sqltext.Statement
	uses       ast.Node
}

func run(pass *analysis.Pass) (any, error) {
	within, ok := strings.CutPrefix(pass.Pkg.Path(), module)
	if !ok || !slices.ContainsFunc(judged, func(dir string) bool { return within == dir || strings.HasPrefix(within, dir+"/") }) {
		return nil, nil
	}
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	found := map[string]bool{}
	files := map[string][]unit{}
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		relative := strings.TrimPrefix(site.Path, dispatchPrefix)
		declared := units(folded, file)
		files[relative] = declared
		importsStore := importsGraphstore(file.Syntax)
		for _, unit := range declared {
			key := relative + "#" + unit.name
			writes := writesOf(pass, unit, importsStore)
			if len(writes) == 0 {
				continue
			}
			found[key] = true
			if _, listed := IndexPasses[key]; listed {
				continue
			}
			sides := projectionSides(unit)
			for _, write := range writes {
				report.Reportf(pass, write.at, "%s writes %q and is in no register of the index passes (indexwriters.IndexPasses); it reads %s: say what it reads, so a reader can tell a writer from a repair",
					key, write.text, sides)
			}
		}
	}
	if len(files) == 0 {
		return nil, nil
	}
	clauses := map[string]token.Pos{}
	for _, file := range folded.Files {
		if site, ok := report.SiteOf(pass, file.Syntax.Package); ok && !file.Test {
			clauses[strings.TrimPrefix(site.Path, dispatchPrefix)] = file.Syntax.Package
		}
	}
	directory := strings.TrimPrefix(within, dispatchPrefix)
	for _, key := range slices.Sorted(maps.Keys(IndexPasses)) {
		file, name, _ := strings.Cut(key, "#")
		if path.Dir(file) != directory || found[key] {
			continue
		}
		at := clauses[file]
		for _, unit := range files[file] {
			if unit.name == name {
				at = unit.at
			}
		}
		report.Absence(pass, at, "indexwriters.IndexPasses names %s, which writes no projected table and no store table: remove it", key)
	}
	return nil, nil
}

func units(folded *sqltext.Result, file sqltext.File) []unit {
	var declared []unit
	statements, next := file.Statements(), 0
	for _, declaration := range file.Syntax.Decls {
		first := next
		for next < len(statements) && statements[next].Expr.Pos() < declaration.End() {
			next++
		}
		switch declaration := declaration.(type) {
		case *ast.FuncDecl:
			declared = append(declared, unit{name: declaration.Name.Name, at: declaration.Pos(), statements: statements[first:next:next], uses: declaration})
		case *ast.GenDecl:
			for _, spec := range declaration.Specs {
				values, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				if len(values.Names) == len(values.Values) {
					for index, name := range values.Names {
						value := values.Values[index]
						_, text := folded.Text(value)
						declared = append(declared, valueUnit(folded, name.Name, name.Pos(), value, declaration.Tok == token.CONST || text))
					}
					continue
				}
				names := make([]string, len(values.Names))
				for index, name := range values.Names {
					names[index] = name.Name
				}
				for _, value := range values.Values {
					declared = append(declared, valueUnit(folded, strings.Join(names, ", "), values.Names[0].Pos(), value, false))
				}
			}
		}
	}
	return declared
}

func valueUnit(folded *sqltext.Result, name string, at token.Pos, value ast.Expr, foldedWhereNamed bool) unit {
	if foldedWhereNamed {
		return unit{name: name, at: at, uses: value}
	}
	return unit{name: name, at: at, statements: folded.In(value), uses: value}
}

func importsGraphstore(file *ast.File) bool {
	for _, spec := range file.Imports {
		if imported, err := strconv.Unquote(spec.Path.Value); err != nil || imported != graphstorePackage {
			continue
		}
		if spec.Name == nil || spec.Name.Name != "_" && spec.Name.Name != "." {
			return true
		}
	}
	return false
}

func writesOf(pass *analysis.Pass, unit unit, importsStore bool) []write {
	var writes []write
	for _, statement := range unit.statements {
		for _, match := range projectedWrite.FindAllString(statement.Text, -1) {
			writes = append(writes, write{at: statement.Expr.Pos(), text: match})
		}
	}
	if !importsStore {
		return writes
	}
	ast.Inspect(unit.uses, func(node ast.Node) bool {
		selector, ok := node.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		writer, ok := pass.TypesInfo.Uses[selector.Sel].(*types.Func)
		if !ok || writer.Pkg() == nil || writer.Pkg().Path() != graphstorePackage || writer.Signature().Recv() != nil || !slices.Contains(writeFunctions, writer.Name()) {
			return true
		}
		writes = append(writes, write{at: selector.Pos(), text: "graphstore." + writer.Name()})
		return true
	})
	return writes
}

func projectionSides(unit unit) string {
	var sides []string
	for _, statement := range unit.statements {
		for _, read := range projectionRead.FindAllStringSubmatch(statement.Text, -1) {
			if read[1] != "" {
				continue
			}
			side := read[2] + " (the store)"
			switch read[2] {
			case "document_blocks", "block_refs", "comments":
				side = read[2] + " (a projected table)"
			}
			if !slices.Contains(sides, side) {
				sides = append(sides, side)
			}
		}
	}
	if len(sides) == 0 {
		return "neither side of a projection"
	}
	return strings.Join(sides, ", ")
}
