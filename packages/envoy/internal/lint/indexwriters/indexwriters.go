// Package indexwriters holds the register of the passes that write a projected table or the
// node and tuple store: every function of a non-test Go file of internal/dispatch or cmd that
// writes document_blocks, block_refs, comments, graph_nodes or graph_tuples, by a statement of its
// own or through one of graphstore's writers (graphstoretest.WriteFunctions), is a key of
// IndexPasses, with what that pass reads to decide what it writes; and each key still names such a
// function.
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
// A statement is read as package sqltext folds it, in any case and over any whitespace; a statement
// declared outside any function is no pass, and the function that runs it folds it and is found
// there. A use of the store's writer is a selector, called or passed on as a value, that names one
// of graphstore's package-level functions graphstoretest.WriteFunctions lists, whatever name the
// file imports graphstore under; graphstore's own statements are read as statements. A pass is a
// function or a method, or a package-level variable or constant whose value holds a function
// literal or names one of the store's writers, its function literals read for statements and its
// whole value for writers. A key is the file, from internal/dispatch where it lives under it and
// from the module otherwise, a '#', and the pass's own name (a method's without its receiver). The
// rule is judged in each package's own pass: an unlisted pass at its statement or selector, a stale
// key at its pass's declaration, or the file's package clause where the pass is gone; a key whose
// file is gone is reported by this package's TestEveryEntryNamesAFileOfTheModule.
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

// Analyzer reports each function of internal/dispatch or cmd that writes a projected table or the
// store and that IndexPasses does not name, and each key of IndexPasses that names none.
var Analyzer = &analysis.Analyzer{
	Name:     "indexwriters",
	Doc:      "reports a function of internal/dispatch or cmd that writes document_blocks, block_refs, comments, graph_nodes or graph_tuples, by a statement or through a writer of graphstore, and that indexwriters.IndexPasses does not name, and a key that names no such function",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

const (
	// module is the prefix of every import path of this module.
	module = "github.com/sjawhar/envoy/"
	// graphstorePackage declares the store's writers.
	graphstorePackage = module + "internal/dispatch/graphstore"
	// dispatchPrefix is the prefix a key's file drops.
	dispatchPrefix = "internal/dispatch/"
)

// judged are the directories of the module, each with every package below it, whose non-test
// files the rule reads: the Dispatch tree and the commands that write to it.
var judged = []string{"internal/dispatch", "cmd"}

// The texts the rule reads, their words apart by \s+ so this source folds to none of them.
var (
	// projectedWrite matches a statement that writes a projected table or the store.
	projectedWrite = regexp.MustCompile(`(?is)\b(?:insert\s+into|update|delete\s+from)\s+(?:document_blocks|block_refs|comments|graph_nodes|graph_tuples)\b`)
	// projectionRead matches a read of either side of a projection: a projected table or the
	// store. A delete is a write and no read, so the match takes the delete with it, and the first
	// group says it is one.
	projectionRead = regexp.MustCompile(`(?is)(\bdelete\s+)?\b(?:from|join)\s+(document_blocks|block_refs|comments|graph_nodes|graph_tuples|graph_tuples_current)\b`)
)

// writeFunctions are the writers of the store a pass may write it through.
var writeFunctions = graphstoretest.WriteFunctions()

// IndexPasses is every pass that writes document_blocks, block_refs, comments, graph_nodes or
// graph_tuples, by a statement of its own or through the store's writer (graphstore.Write and the
// calls beside it), keyed by the file and the function the statement or the use lives in, with what
// that pass reads to decide what it writes. A pass that reads the thing itself is a writer; one that
// reads a projected table or the store to decide what to write into the other is a repair, and no
// such pass exists.
var IndexPasses = map[string]string{
	"api/comment_actions.go#commentActionAs":        "the request naming the action and the comment it acts on",
	"api/comment_actions.go#editCommentAs":          "the edit request's own body",
	"api/comment_actions.go#reopenCommentAs":        "the reopen request",
	"api/comment_create.go#writeComment":            "the create request's own body",
	"api/comment_delivery.go#answerCommentDelivery": "the reply a delivery recorded",
	// The comment's row and its node, and what it states under its comment.created, which the
	// comment route and the comment an issue write leaves both queue: each reads the comment its
	// caller writes, and its own artifacts' addresses (commentStored).
	"api/comment_create.go#queueCommentRow":     "the comment its caller writes: the create request's own body, or the issue write's own words",
	"api/comment_create.go#queueCommentCreated": "the facts the comment's row write stated and the comment.created event it appended",
	// The orphaning of a comment's anchor, which the accept and the reject arms of
	// commentActionAs and deleteCommentAs queue when their document write finds the anchor's mark
	// gone (docs.ErrAnchorOrphaned). It sets the orphaned key of the anchor the comment's own row
	// holds and keeps every other key, the artifact_id its anchored_to tuple names among them, so
	// it sets no column the store projects (censustest.ProjectedColumns' anchor) and reads no
	// side of a projection to write the other.
	"api/comment_actions.go#recordOrphanedCommentAnchor": "the comment its caller locked and the document write that found its anchor's mark gone",
	// The clear a delete of a comment or a message makes: one update of the post's own row, with
	// an empty body, no suggestion and the delete's mark - the transaction's now() its caller
	// read and the caller the delete is recorded under - and, where an insert suggestion's quote
	// is the comment's own words, that quote key emptied in the anchor the row holds, its other
	// keys kept. No column it sets is one the store projects (censustest.ProjectedColumns), and
	// it reads no side of a projection to write the other.
	"api/post_history.go#clearDeletedPostBody": "the delete request and the post it deletes, which its caller locked",
	// A delivery attempt's settle states the session it reached (graphstore.QueueReached).
	"api/comment_delivery.go#completeCommentDelivery": "the delivery attempt the sender settles",
	"api/message_delivery.go#completeMessageDelivery": "the delivery attempt the sender settles",
	// An answer that flips a stored attempt to sent records the session it reached and, where
	// that flip is what makes the attempt a delivery, the delivered_to tuple, under the answer's
	// own event. It reads the attempt row the answer flipped and no row of either side.
	"api/comment_delivery.go#queueAnsweredDelivery": "the attempt the answer flipped and the answer's own event",
	// A follow of an ask writes the follower row and the following session's node in one
	// statement (graphstore.WriteArms), and each caller that appends an event after the follow
	// moves the node that follow made onto it (graphstore.QueueCaused). Neither reads a row of
	// either side: the follow writes the session its caller names, and the cause the node the
	// follow answered. A follow planned in a write's read phase (asks.PlannedFollow) queues the same
	// statement on that write's batch.
	"asks/followers.go#Follow":         "the ask and the session its caller names",
	"asks/followers.go#queueFollow":    "the ask and the session its caller names",
	"asks/followers.go#Queue":          "the ask and the author its caller's plan names",
	"api/server.go#appendCausingEvent": "the event its caller appends and the facts its caller's write stated before it",
	"api/asks.go#openAsk":              "the ask the create request opens and the event it appended after the follow",
	// A renewed approval request follows its ask for the requester and moves the node that
	// follow made onto the last event the renewal appended, or leaves it at the sentinel when
	// the renewal appended none.
	"api/reviews.go#renewApprovalAsk": "the open approval request, the requester and the event the renewal appended",
	// The one writer of an ask's answer state, queued (asks.Settled.Queue): the answer on the
	// ask's node, then its row, from the transition its caller names; and each site that appends
	// what a transition held under the event it appended after it (graphstore.QueueCaused).
	"asks/settle.go#Queue":                             "the transition its caller names",
	"api/ask_transitions.go#closeAskTx":                "the transition the answer, resolve or decline request makes and the event it appended",
	"api/issue_ask_lifecycle.go#recordWithdrawnAsksTx": "the asks an issue's close withdraws and the events it appended",
	"api/issue_ask_lifecycle.go#recordRestoredAsksTx":  "the asks an issue's reopen restores and the events it appended",
	"docs/approval_carry.go#answerApprovalAsk":         "the approval the carry answers and the event it appended",
	// A settlement states on each ask node the readability of its block that the reconciliation
	// read, through the writer of that value (asks.PlanInvalidReasons): the reason a block fails
	// the strict read for, as the node's `invalid` value, and that value's retraction once the
	// block reads again. It reads the value each node holds only to state what moved, never a side
	// of a projection to mend the other.
	"asks/invalid.go#PlanInvalidReasons": "the readability the settlement's reconciliation read of the document's ask blocks, and the invalid value each of their asks' nodes holds",
	// A settlement states on each copy's block node the ask its classification read it a copy of,
	// and retracts the copied_from of each block that holds one and is no longer an ask block. It
	// reads the copied_from each block node holds only to find those blocks, a relation no table
	// projects, never a side of a projection to mend the other.
	"docs/ask_blocks.go#claimCopies": "the source asks settlement classified as copies of other documents' asks, and the copied_from each block node of the document holds",
	// The catch-up of a follow a process of the release before recorded: the follower rows that
	// build wrote, stated on the ask's node where the node does not state them yet.
	"asks/followers.go#CatchUpFollower": "the follower rows another build recorded and what the ask's node already states of them",
	// The boot step's backfill of the asks and their followers written before this release.
	"graphcensus/backfill_asks.go#writeAskBatch":         "each pre-store asks row's own content",
	"graphcensus/backfill_asks.go#writeAskFollowerBatch": "each pre-store ask_followers row's own content",
	// A settlement states right after each event it appends what waited for it: its version's
	// block index after the artifact.version, and each ask it opened, its node and its follow,
	// after that ask's ask.opened, with the answer states it wrote (graphstore.QueueCaused,
	// causedByEvent).
	"docs/settlement.go#appendEvents": "the facts the settlement's index pass, its asks' nodes and follows and its answer states stated and the events it appended after them",
	// The node of every ask and message a request or a settlement creates, before its row, in the
	// project or between the parties it belongs to, and caused by the event the create appends.
	"api/reviews.go#openApprovalAsk":             "the approval request the request opens and the ask.opened it appended",
	"docs/ask_blocks.go#createAskBlock":          "the ask block the settlement opens and the document that holds it",
	"docs/new_document.go#QueueNewArtifact":      "the document the write creates, the node the store holds at its address, and the event its caller appends",
	"api/messages.go#createStoredMessage":        "the message the request stores and the event it appended",
	"api/message_delivery.go#insertSessionReply": "the session's reply the request stores and the event it appended",
	"api/broadcasts.go#writeBroadcast":           "each copy the broadcast stores and the event it appended for it",
	// The removal of an untouched document states its node gone before its row goes, caused by
	// the artifact.removed event it appends.
	"api/artifact_removal.go#removeArtifact": "the document the request removes and the event it appended",
	// The block index's cause: what a version's index pass stated, appended under the event
	// that recorded the version once it is appended (graphstore.QueueCaused), which reads no
	// projection and mends nothing.
	"api/artifacts.go#storeArtifact":                "the facts the upload's index pass stated, the uploaded document and the event the upload appended",
	"api/artifacts.go#commitArtifactVersionEvent":   "the facts the version's index pass stated and the event that recorded the version",
	"api/issue_create.go#createIssueFrom":           "the facts the spec's index pass stated, the issue the request creates and the issue's own event",
	"cmd/dispatch-seed/write_docs.go#writeDocument": "the facts the seeded version's index pass stated and the seed's own plan",
	"docs/block_index.go#indexOwedDocument":         "the facts the tick's index pass stated and the event that recorded the version",
	// The seed's comments: their nodes, their author's person node and each comment's
	// authored_by tuple, all drawn from the plan before any row is written (commentStoreWrite).
	"cmd/dispatch-seed/write_items.go#writeComments": "the seed's own plan",
	// The seed's issues, asks and messages: each one's node, in its project, drawn from the plan
	// before the batch writes its rows.
	"cmd/dispatch-seed/write_core.go#writeIssues":    "the seed's own plan",
	"cmd/dispatch-seed/write_items.go#writeAsks":     "the seed's own plan",
	"cmd/dispatch-seed/write_items.go#writeMessages": "the seed's own plan",
	// The seed's asks: the session node of each follower the batch copies, drawn from the plan.
	"cmd/dispatch-seed/write_items.go#writeFollowerNodes": "the seed's own plan",
	"docs/block_index.go#stampVersionEvent":               "the event that recorded the version",
	// The backfill of the rows written before the store existed. Each pass reads the rows of
	// its own kind and nothing else: a row's own content - its time, its author, the
	// document it is in, its own source_seq - is what it writes into the store, and the
	// store holds nothing about those rows for it to read. That is what makes it a writer
	// and no repair: it never reads one side of a projection to decide what to put in the
	// other, and a row whose node is already written it leaves alone rather than mending. The
	// block batch also marks the document each row is in owed this release's block index
	// (store_owed_at), which is the row's own document and no reading of either side; and
	// markStaleDocuments marks each document another release indexed after the store last
	// stated it, read off the two versions the document's own row records (store_version below
	// version). That pass writes neither a projected table nor the store, so it is no entry here.
	"graphcensus/backfill_blocks.go#writeBlockBatch":        "each pre-store document_blocks row's own content and the document it is in",
	"graphcensus/backfill_block_refs.go#writeBlockRefBatch": "each pre-store block_refs row's own content",
	// The comment write both of the comment batch's writers share - the backfill's comment batch
	// and the block-index tick's write of the comments the events after its cursor name whose rows
	// name no node (refs.CommentsNamingNoNode) - each comment's node and facts, read from the
	// row's own content with the event that stored it as its cause, named on that comment's own row
	// (refs.CommentWrite.Queue). It reads no side of a projection to mend the other and
	// leaves alone a row that names its node.
	"refs/comment_nodes.go#Queue": "each comments row whose node the write states, read from the row's own content, and the event that stored it",
	// The backfill of the roles. A role, its page and the page's part_of it have no projection
	// row, so there is no projection to read one side of: the batch's input is the roles the
	// store census holds to a node, which a row addresses now or an event of the log ever
	// addressed (addressedRoles), and it writes the nodes the store lacks of them, leaving a node
	// another write made alone rather than mending it.
	"graphcensus/backfill_roles.go#writeRoleBatch": "the roles a row addresses now or an event ever addressed (addressedRoles)",
	// The backfill of the sessions, the same case as the roles': a session has no projection
	// row, and the batch's input is the sessions the store census holds to a node, which a row
	// names now or an ask.follower_added event ever named (recordedSessions). It writes the nodes
	// the store lacks of them, and a node another write made it leaves alone.
	"graphcensus/backfill_sessions.go#writeSessionBatch": "the sessions a row names now or an ask.follower_added event ever named (recordedSessions)",
	// The backfill of the project of every node: the rows of the issues, documents, asks and
	// messages that their marker does not mark, each read again under its owner lock before its node is
	// written, and the comment and block nodes that name no project, each with the row its
	// project is read from.
	"graphcensus/projects_backfill.go#writeObjectBatch": "the issue, document, ask and message rows their marker does not mark",
	"graphcensus/projects_backfill.go#writeScopeBatch":  "the comment and block nodes that name no project, and the rows their project is read from",
	// The block-index tick's sweep of a document the release before this one removed without
	// stating its node gone. What decides is the store's own row of the node: a document node not
	// gone at an issue's address that no artifacts row stands behind (graphcensus'
	// OrphanedDocumentNodes), which it locks and reads again to find it still so under that lock.
	// The artifact.removed event naming the address is only the cause it states the node gone
	// under, and the sentinel where there is none, as this build's removal does. It reads no
	// projected table, and the store only to state the store's own next fact, so it is no repair.
	"graphcensus/orphans.go#StateOrphanedGone": "each document node not gone at an issue's address that no artifacts row stands behind, the store's row of that node, and the artifact.removed event naming the address as its cause",
	"graphstore/arms.go#nodeArm":               "the nodes its caller states",
	"graphstore/arms.go#claimArms":             "the claims its caller states",
	"graphstore/arms.go#tupleInsert":           "the tuples its caller states",
	// A node write (queueNodes): the insert of the nodes the store lacks, which locks the ones it
	// holds, and the move of the ones it holds. The move reads each row it moves, in the snapshot
	// taken once the insert holds them all, to say which base attributes the write moved: it reads
	// the store's own row to state what it writes into that row, never a projection to mend the
	// store or the store to mend a projection.
	"graphstore/write.go#queueNodes": "the nodes its caller states and the rows of them it moves",
	// queueAppendStatement, one statement of queueAppend's append, is the second half of one write
	// rather than a second look at it: it appends the tuples its caller states, and states the base
	// attributes of the node rows its node write marked and moves them onto the write's cause,
	// which it reads off those rows' marks (graphstore's nodeMarks). It reads the store's own rows
	// its write just wrote, no projection, and mends nothing.
	"graphstore/write.go#queueAppendStatement": "the tuples its caller states and the node rows its own node write marked",
	// FillScopes states the project of a node an earlier build stored with none: it locks and
	// updates the rows of the nodes its caller names, reading of each only whether it carries a
	// project already and its own made_at, made_by and cause, which the fact it states takes. The
	// project itself is its caller's, read off the node's own row of its kind (graphcensus'
	// backfillScopes), so it reads no projection to mend the store.
	"graphstore/scope.go#FillScopes": "the nodes its caller names and the rows of them it fills",
	// The publisher's record of a batch splices the store's arms into its own statement
	// (graphstore.WriteArms): the roles and sessions the batch reached, and its deliveries.
	"outbox/publisher.go#recordBatch": "the batch of events the publisher sent and the destinations each reached",
	// The record of a fallback pass splices in the same arms for each copy the pass published:
	// the copy's delivered_to and the session its topic names.
	"outbox/mentions.go#recordFallbackCopies": "the fallback copies the pass published and the topic each reached",
	// A version's index pass reads its render (PlanBlocks), and BlockIndexing.Queue writes what
	// the plan decided. Where another release indexed the document after the store last stated its
	// blocks, the rows it compares the render with no longer hold the blocks and links that release
	// dropped, so the plan also reads what the store still asserts of the document
	// (heldDocumentBlocks); what it states of those - gone, retracted - is decided by the render
	// that does not hold them, as the parents' plan reads the parents the store asserts to state the
	// render's.
	"refs/blocks.go#Queue":                  "the version's render, and where another release indexed the document since the store stated it, what the store still asserts against that render",
	"refs/block_nodes.go#queueBlockParents": "the version's render",
	"refs/block_nodes.go#queueBlockRefs":    "the version's render",
	"refs/refs.go#queueStamp":               "the event that recorded the write",
}

// write is one write the rule finds in a pass: where it is, and what it writes, as a message shows
// it.
type write struct {
	at   token.Pos
	text string
}

// unit is one pass the register may name: a declared function or method, read whole, or a
// package-level variable or constant whose value holds a function literal or names a writer of the
// store, read in its function literals for statements and in its whole value for writers.
type unit struct {
	name string
	at   token.Pos
	// statements are the statements sqltext reads in the pass: a function's own, or those of a
	// value's function literals.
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
		// The declaration of the pass, else its file's package clause, else nowhere (token.NoPos),
		// for a file gone from its package.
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

// units is each pass file declares: each function and method by its own name, and each
// package-level variable or constant by its name, the names of a declaration of several
// comma-joined where its values are not one per name. The file's statements come in the order of
// its declarations, each inside the one that holds it, so a function's statements are the run of
// them that ends before its end.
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
						declared = append(declared, valueUnit(folded, name.Name, name.Pos(), values.Values[index]))
					}
					continue
				}
				names := make([]string, len(values.Names))
				for index, name := range values.Names {
					names[index] = name.Name
				}
				for _, value := range values.Values {
					declared = append(declared, valueUnit(folded, strings.Join(names, ", "), values.Names[0].Pos(), value))
				}
			}
		}
	}
	return declared
}

// valueUnit is the pass a package-level value is: its function literals are read for statements,
// and the whole value for writers of the store. A statement the value is itself is no pass of its
// own, since the function that runs it folds it and is found there.
func valueUnit(folded *sqltext.Result, name string, at token.Pos, value ast.Expr) unit {
	var statements []sqltext.Statement
	ast.Inspect(value, func(node ast.Node) bool {
		if literal, ok := node.(*ast.FuncLit); ok {
			statements = append(statements, folded.In(literal)...)
			return false
		}
		return true
	})
	return unit{name: name, at: at, statements: statements, uses: value}
}

// importsGraphstore is whether file imports graphstore under a name, which a selector naming one
// of the store's writers is written with: a file that dot-imports it names them bare, and one that
// imports it blank names none.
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

// writesOf is every write of a projected table or the store in a pass: each statement sqltext
// reads in it that writes one, and each use of one of graphstore's writers, which only a file that
// imports graphstore under a name (importsStore) can hold.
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

// projectionSides names each side of a projection the statements of a pass read: a projected
// table (document_blocks, block_refs, comments) or the store (graph_nodes, graph_tuples), once
// each.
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
