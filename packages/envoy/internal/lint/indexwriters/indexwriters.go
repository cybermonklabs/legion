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
// package's first file where the file is gone. This package's TestEveryEntryNamesAFileOfTheModule
// reports a key whose file is gone too, so a key of a package that is gone is reported.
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
	// module is the prefix of every import path of this module.
	module = report.ModulePath + "/"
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
// calls beside it), keyed by the file and the function or package-level variable the statement or
// the use lives in, with what that pass reads to decide what it writes. A pass that reads the thing
// itself is a writer; one that reads a projected table or the store to decide what to write into
// the other is a repair, and no such pass exists.
var IndexPasses = map[string]string{
	"api/comment_actions.go#commentActionAs": "the request naming the action and the comment it acts on",
	"api/comment_actions.go#reopenCommentAs": "the reopen request",
	"api/comment_create.go#writeComment":     "the create request's own body",
	// An edit of a comment's words writes its row from the request's body, and, made for a run,
	// restates the comment's node from that row it locked and caused by its own event, so the
	// run's change of the comment is named (changed_by_run), as an edit of an ask's words names
	// the ask's. Neither reads a row of either side to decide what the other says.
	"api/comment_actions.go#editCommentAs":          "the edit request's own body, the comment's row it locked and the comment's own event",
	"api/asks.go#writeAskEdit":                      "the edit's wording (the edit request's own body, or a Rewrite's result), the ask's row its caller locked and the ask's own event",
	"api/comment_delivery.go#answerCommentDelivery": "the reply a delivery recorded",
	// The comment's row and its node, and what it states under its comment.created, which the
	// comment route and the comment an issue write leaves both queue: each reads the comment its
	// caller writes, and its own artifacts' addresses (commentStored).
	"api/comment_create.go#queueCommentRow":     "the comment its caller writes: the create request's own body, or the issue write's own words",
	"api/comment_create.go#queueCommentCreated": "the facts the comment's row write stated and the comment.created event it appended",
	// An edit of an issue message's words and a delete of a message or a comment, each made for a
	// run, restate the post's node from the row they locked, caused by their own event, so the
	// run's change of the post is named (changed_by_run). None reads a row of either side to
	// decide what the other says: the clear of the post's row is clearDeletedPostBody's, below.
	"api/message_corrections.go#editMessageAs":   "the edit request's own body, the message's row it locked and the message's own event",
	"api/message_corrections.go#deleteMessageAs": "the delete request, the message's row it locked and the message's own event",
	"api/comment_delete.go#deleteCommentAs":      "the delete request, the comment's row it locked and the comment's own event",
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
	"asks/settle.go#Queue":                              "the transition its caller names",
	"api/ask_transitions.go#closeAskTx":                 "the transition the answer, resolve or decline request makes and the event it appended",
	"api/issue_ask_lifecycle.go#queueRestoredAskEvents": "the asks an issue's reopen restores and the events it appended",
	"api/issue_ask_lifecycle.go#recordWithdrawnAsksTx":  "the asks an issue's close withdraws and the events it appended",
	"docs/approval_carry.go#answerApprovalAsk":          "the approval the carry answers and the event it appended",
	// A settlement states each copy among a document's ask blocks as a claim on its source, once
	// its version is indexed: the copies its own reconciliation read off the document, and the
	// rows of the version it indexed, which name each copy's block node. It retracts the
	// copied_from of each block that holds one and is no longer an ask block, and reads the
	// copied_from each block node of the document holds only to find those blocks, a relation no
	// table projects, never a side of a projection to mend the other.
	"docs/ask_blocks.go#claimCopies": "the copies the settlement's reconciliation read, the blocks its version indexed, and the copied_from each block node of the document holds",
	// Beside those claims, in the same name and under the same event, a settlement states on each
	// ask node the readability of its block that the reconciliation read, through the writer of
	// that value (asks.PlanInvalidReasons): the reason a block fails the strict read for, as the
	// node's `invalid` value, and that value's retraction once the block reads again. It reads the
	// value each node holds only to state what moved, never a side of a projection to mend the
	// other.
	"asks/invalid.go#PlanInvalidReasons": "the readability the settlement's reconciliation read of the document's ask blocks, and the invalid value each of their asks' nodes holds",
	// Beside it, the retraction of each removed_by the node of an ask whose block reads again
	// holds, which it reads only to state what moved.
	"docs/ask_blocks.go#planRemovalRetractions": "the asks whose blocks the settlement's reconciliation read again, and the removed_by each of their nodes holds",
	// The catch-up of a follow a process of the release before recorded: the follower rows that
	// build wrote, stated on the ask's node where the node does not state them yet.
	"asks/followers.go#CatchUpFollower": "the follower rows another build recorded and what the ask's node already states of them",
	// The boot step's backfill of the asks and their followers written before this release.
	"graphcensus/backfill_asks.go#writeAskBatch":         "each pre-store asks row's own content",
	"graphcensus/backfill_asks.go#writeAskFollowerBatch": "each pre-store ask_followers row's own content",
	// A settlement states right after each event it appends what waited for it: its version's
	// block index after the artifact.version, and each ask it opened, its node and its follow,
	// after that ask's ask.opened, with those asks' ties and the answer states it wrote
	// (graphstore.QueueCaused, causedByEvent).
	"docs/settlement.go#appendEvents": "the facts the settlement's index pass, its asks' nodes, ties and follows and its answer states stated and the events it appended after them",
	// The node of every ask and message a request or a settlement creates, before its row, in the
	// project or between the parties it belongs to, and caused by the event the create appends.
	"api/reviews.go#openApprovalAsk":             "the approval request the request opens and the ask.opened it appended",
	"docs/ask_blocks.go#createAskBlock":          "the ask block the settlement opens and the document that holds it",
	"docs/new_document.go#QueueNewArtifact":      "the document the write creates, the node the store holds at its address, and the event its caller appends",
	"api/messages.go#createStoredMessage":        "the message the request stores and the event it appended",
	"api/message_delivery.go#insertSessionReply": "the session's reply the request stores and the event it appended",
	"api/broadcasts.go#writeBroadcast":           "each copy the broadcast stores and the event it appended for it",
	// The nodes of the reasoning kinds - a lens, its findings, a risk and a
	// constraint - written with their tuples and their author in one store write (graphstore.Write)
	// from the request alone: they have no projection row, so there is no side of one to read. It
	// reads each parent's row again under the issue's row only to refuse a parent gone since the
	// route found it (refuseGoneParents), which decides no fact it writes.
	"api/reasoning_write.go#writeReasoningNodes": "the request's nodes and tuples, its credential, the project of the issue it names and the state of each node it writes under",
	// One pointer tuple out of a node of an issue, appended, retracted or retargeted through the
	// store's writer from the request alone: the tuple has no projection row either. It reads the
	// node's row again under the issue's row only to refuse a node gone since the route found it.
	"api/reasoning_write.go#writeReasoningPointer": "the request's tuple, the node it goes out of and the far ends it names",
	// One node's state, written or settled through the store's writer from the request and the
	// node's own row: the state is a base attribute of the node, which no projection row holds. A
	// node taken gone takes its whole part_of subtree gone in the same write, each node from its own
	// row, which the write reads through the current part_of tuples (graphstore.WriteState).
	"api/reasoning_write.go#writeNodeState": "the request's state, the node's own row, the rows of every node under a node it takes gone, and the issue it stands under",
	// An issue's own field write made for a run: the issue's node, restated from the write's own
	// fields and the issue's row it locked, and caused by the issue's own event, so the run's change
	// of the issue is named (changed_by_run). It reads no row of either side to decide what the
	// other says.
	"api/issue_patch.go#writeIssueAttempt": "the write's own fields (the PATCH's body, or a status change step's), the issue's row it locked and the issue's own event",
	// A run of the command bar: its interaction node, its author's node and their tuples, written
	// from the POST alone before the going_requests row that projects them, and each frame's value,
	// written from the frame its writer hands it before the going_events row that projects it.
	// Neither reads a row of either side to decide what the other should say.
	"api/going.go#recordGoingRequest": "the POST's question, its project and the credential it proved",
	"api/going.go#appendGoingEvent":   "the frame its writer hands it and the run's last sequence",
	// The one writer of a run's node from its row (graphstore.WriteRun), for a run a pod of the
	// release before recorded with no node: the first frame this build writes of such a run writes
	// it first (lockGoingRun), and the backfill writes it for each such run it finds
	// (writeOwedRun). Its input is that going_requests row's own content and the run's going_events
	// rows, as the other backfill passes read each pre-store row's own, and a run whose node is
	// already written it leaves alone rather than mending.
	"api/going.go#lockGoingRun":            "one going_requests row an earlier build recorded with no node, and that run's going_events rows",
	"graphcensus/backfill.go#writeOwedRun": "one going_requests row an earlier build recorded with no node, and that run's going_events rows",
	// The sweep of a run an hour after it was asked (goRunGone): it moves the state of the run's
	// interaction node alone, from the node as the store holds it, to gone, and then deletes the
	// run's rows. Its input is the run's age, which its row or its node gives, and the node itself;
	// it reads no row of either side to decide what the other should say, and mends neither.
	"api/going.go#goRunGone": "the interaction node of a run more than an hour old, as the store holds it, and the run's going_requests row",
	// A command-bar run projects its identity and conversation, not its words or frames.
	// The sweep marks stored nodes gone before deleting their expired conversation's rows.
	"goingrun/interaction.go#writeGoingRunInteraction": "the run's id, owner, project, conversation and creation time, supplied by creation or by the row of a run with no node",
	"goingrun/interaction.go#sweepGoingConversation":   "the newest run's age and the interaction nodes of the expired conversation",
	// The backfill's passes over what a process of the release before writes of a run during a
	// roll: the frames it appended with no value, whose input is each going_events row's own
	// content, found by an anti-join with the run's frame values and stated from the row, never
	// read back; and a run whose row it deleted, whose input is that the row is gone and the node
	// as the store holds it, of which it moves the state alone, never mending a row from the store.
	// Beside them, the retraction of each prevented_by a process of the release before left
	// asserted at a check it dropped or at a check of a document it retired: the store's own
	// relations, read as the store reads them now (refs.PreventionRetractions), with no projection
	// read to mend another.
	"graphcensus/backfill.go#writeRunFrames":        "each going_events row an earlier build appended with no frame value, and the run's node row it takes first",
	"graphcensus/backfill.go#writeGoneRun":          "the interaction node whose going_requests row an earlier build deleted, and that the row is gone",
	"graphcensus/backfill.go#writeEndedPreventions": "the prevented_by tuples the store asserts now at a check whose block node is gone or whose document is retired",
	// A document's retirement states its artifact node gone, keeping every other fact of the
	// node, retracts each prevented_by the store asserts at a block of the document - the store's
	// own relations, which no projection holds, retracted because nobody runs a retired document's
	// checks (retiredPreventions) - and appends those facts under the document.retired event it
	// appends (graphstore.Caused).
	"docs/retire.go#retireDocument":   "the document the caller retires, the prevented_by tuples the store asserts at its blocks, and the document.retired event it appended",
	"docs/retire.go#writeRetiredNode": "the retired document's row, the node the store holds of it and the facts its caller states beside it",
	// A person's Keep of an agent's decision states its kept_by and kept_text_sum on the decision's
	// node and writes their projection row, decision_keeps, from the request and the decision the
	// person read. It reads the kept_by the node holds only to retract one naming another person,
	// so the node holds the one Keep the row projects: what moved, never a side mended.
	"api/decisions.go#keepDecisionNode": "the Keep request, the decision the person read, and the kept_by its node holds",
	// The decisions step's restore and conversion of an issue:
	// each version it writes appends its index pass's facts under the version's event, and the
	// moves, the ask nodes' relations and the Keeps it carries onto a decision's node are drawn
	// from what it read of the issue's documents and asks under their locks, mending nothing.
	"docs/decision_restore.go#writeVersion": "the facts the version's index pass stated and the event that recorded the version",
	"docs/decision_restore.go#writeFacts":   "the restore's and the conversion's plan, read off the documents and the asks rows it locked",
	// A person's own write that takes an answered ask's block out of its document states the
	// person's node and the removed_by of each such ask, from the asks rows the write lost the
	// blocks of and the person the write was made for, under the version's event: planned into the
	// version's index pass (removalsOf), and queued on their own for a version no pass plans.
	"docs/removed_by.go#queueRemovals": "the answered asks a person's own write took the blocks of out and the person it was made for",
	// The block-cut test hook's write, mounted only under the router's test hooks
	// (Deps.TestHooksEnabled), which no deployment turns on: it sets the excerpt one block's
	// document_blocks row holds, and with a text that block's text_sha256 and latest recorded text,
	// to the body's, or with text_gone deletes every text recorded of the block, so a read can be
	// held to a cut no writer of the index stores. It reads the body and the row it updates, whose
	// text_sha256 it keeps where the body gives no text, and no side of a projection to mend the
	// other.
	"api/block_cut_hook.go#writeBlockCut": "the hook request's own body (the block's excerpt, and the text the cut was made from or the loss of it) and the block's document_blocks row of the document's latest indexed version, which it updates",
	// The removal of an untouched document states its node gone before its row goes, caused by
	// the artifact.removed event it appends, with each changed_by_run the node states now
	// retracted - the store's own relations, retracted because the document they name has gone. The
	// lenses on the document that the delete leaves stale go gone with all beneath them, read as the
	// stale lenses on its node (refs.StaleLensesOn) and what stands beneath each
	// (graphstore.WriteState), where it read one standing there.
	"api/artifact_removal.go#removeArtifact": "the document the request removes, the changed_by_run its node states, the lenses that stand on its node, and the event it appended",
	// The test hook's physical removal of an artifact (removeTestArtifact) states its node gone
	// before its row goes, caused by the artifact.removed event it appends, with each
	// changed_by_run the node states now retracted - the store's own relations, retracted because
	// the artifact they name has gone. The lenses on the artifact that the delete leaves stale go
	// gone with all beneath them, read as the stale lenses on its node (refs.StaleLensesOn) and what
	// stands beneath each (graphstore.WriteState), where it read one standing there. For a document
	// it also states gone each block node the store holds in the document, keeping the supertag it
	// holds, and retracts each link and each copied_from out of one, read from the store's own
	// statement of the document (refs.RemovedDocumentBlocks), which is the side it writes, so it
	// mends no projection.
	"api/artifact_removal_hook.go#removeTestArtifact": "the artifact the request removes, the changed_by_run its node states, the lenses that stand on its node, the event it appended, and for a document the store's statement of its blocks, which it states gone",
	// The test hook that restates one node's visibility (POST /api/v1/_test/node-visibility): it
	// reads that node's own row in the store and writes the node again through graphstore.Write
	// with only its visibility moved, so it reads the side it writes and mends no projection.
	"api/route_api_v1_~test_node-visibility+post.go#setNodeVisibility": "the node's own row in the store, which it writes again with only its visibility moved",
	// The block index's cause: what a version's index pass stated, appended under the event
	// that recorded the version once it is appended (graphstore.QueueCaused), which reads no
	// projection and mends nothing.
	"api/artifacts.go#storeArtifact":                "the facts the upload's index pass stated, the uploaded document and the event the upload appended",
	"api/artifacts.go#commitArtifactVersionEvent":   "the facts the version's index pass stated and the event that recorded the version",
	"api/issue_create.go#createIssueFrom":           "the facts the spec's index pass stated, the issue the request creates and the issue's own event",
	"cmd/dispatch-seed/write_docs.go#writeDocument": "the facts the seeded version's index pass stated and the seed's own plan",
	"docs/block_index.go#indexStoredVersion":        "the facts the version's index pass stated, for the tick's pass over an owed document and the decisions step's restore, the version's cause and the publication event its transaction appends",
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
	// under, and the sentinel where there is none, as a release whose removal states the node gone
	// states it. It states nothing beneath the node gone: the stale lenses on the document are
	// StateStaleLensesGone's. It reads no projected table, and the store only to state the store's
	// own next fact, so it is no repair.
	"graphcensus/orphans.go#StateOrphanedGone": "each document node not gone at an issue's address that no artifacts row stands behind, the store's row of that node, and the artifact.removed event naming the address as its cause",
	// The block-index tick's sweep that states every stale lens gone, after its orphan sweep: what
	// decides is the lens's own recorded row (graphstore.AttributeArtifactID) against the artifacts
	// row at its document's address (refs.StaleSQL), the lens's own fact and the address's own row,
	// neither of which is the other side of a projection, and what stands under each stale lens goes
	// gone with it from its own row (graphstore.WriteState). It mends nothing, so it is no repair.
	"graphcensus/orphans.go#StateStaleLensesGone": "each lens's recorded row and the artifacts row at its document's address, the rows of every node beneath each stale one, and the database's clock",
	// The store's own record, beside its write of a lens's part_of, of the row of the document the
	// lens is placed on (graphstore.AttributeArtifactID): the lens's part_of the write states, the
	// artifacts row at the address of the document it names - a document's id, or the address before
	// the `#` of a block's id - the identity of the document, which no node of the store carries, and
	// the value the lens's row held. It states the lens's own next fact from its own placement, and
	// mends neither side of a projection, so it is no repair.
	"graphstore/lens_row.go#queueLensArtifactIDs": "the part_of tuples the write places lenses by, the artifacts row at the address of the document each names, and the artifact_id each lens holds",
	"graphstore/arms.go#nodeArm":                  "the nodes its caller states",
	"graphstore/arms.go#claimArms":                "the claims its caller states",
	"graphstore/arms.go#tupleInsert":              "the tuples its caller states",
	// The two seeds other packages' tests share (graphseedtest), which no deployment builds. Each
	// writes rows the store's writers refuse - a node reserved for its author of a kind no read
	// registry flags, the type of a kind only a test writes - from the nodes or the names its test
	// hands it. SeedAuthorOnly reads the store's own row of each node only to know whether to
	// insert it or move its visibility, never a projection, so neither mends one side from the
	// other.
	"graphstore/graphseedtest/graphseedtest.go#SeedAuthorOnly": "the nodes its test hands it, and whether the store holds each",
	"graphstore/graphseedtest/graphseedtest.go#SeedSupertags":  "the type names its test hands it",
	// A node write (queueNodes): the insert of the nodes the store lacks, which locks the ones it
	// holds, and the move of the ones it holds, whose statement is built once outside the function
	// (nodeMove, keptCauseNodeMove). The move reads each row it moves, in the snapshot taken once
	// the insert holds them all, to say which base attributes the write moved; the move of a write
	// that keeps a node's cause also reads each such row as it stood before the move, to state
	// each base attribute it moved at the node's own time, writer and cause. Each reads the store's
	// own row to state what it writes into that row, never a projection to mend the store or the
	// store to mend a projection.
	"graphstore/write.go#queueNodes":                  "the nodes its caller states and the rows of them it moves",
	"graphstore/write.go#nodeMove, keptCauseNodeMove": "the nodes queueNodes hands it, the rows of them it moves, and the row before the move of each node whose cause it keeps",
	// queueAppendStatement, one statement of queueAppend's append, is the second half of one write
	// rather than a second look at it: it appends the tuples its caller states, and states the base
	// attributes of the node rows its node write marked and moves them onto the write's cause,
	// which it reads off those rows' marks (graphstore's nodeMarks). It reads the store's own rows
	// its write just wrote, no projection, and mends nothing.
	"graphstore/append.go#queueAppendStatement": "the tuples its caller states and the node rows its own node write marked",
	// queueChangedByRun, the last statement of an append made for a run, appends the changed_by_run
	// each node the write changed owes the run, reading only whether the node already holds an
	// asserted one to that run's interaction, which the store's own tuples say: no projection.
	"graphstore/append.go#queueChangedByRun": "the changed_by_run tuples the write owes its run, and the newest changed_by_run each node holds to that run",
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
	// A version's index pass reads its render (PlanBlocks), and of each decision the author its
	// node's decided_by tuple holds, which markdown never carries (refs.DecisionFacts): that tuple
	// is the one record of who decided, read to restate the same tie, never to mend a row; and
	// BlockIndexing.Queue writes what the plan decided. Where another release indexed the document
	// after the store last stated its blocks, the rows it compares the render with no longer hold
	// the blocks and links that release dropped, so the plan also reads what the store still
	// asserts of the document (heldDocumentBlocks); what it states of those - gone, retracted - is
	// decided by the render that does not hold them, as the parents' plan reads the parents the
	// store asserts to state the render's. Of each block the render no longer holds, the plan reads
	// the copied_from its node states (heldCopiedFrom), only to retract it with the block: the
	// render decides which blocks go, and the relation no row projects goes with them. It also
	// retracts the pointer tuples at each block the render drops (retractGonePointers), which it
	// reads off the store: the store's own relations, which no projection holds, retracted because
	// the render no longer holds their block, so it mends neither side from the other.
	"refs/blocks.go#Queue":                  "the version's render, each decision's stored decided_by, the copied_from each block the render drops states, where another release indexed the document since the store stated it, what the store still asserts against that render, the pointer tuples the store holds at each block the render drops, and a late pass's publication positions",
	"refs/block_nodes.go#queueBlockParents": "the version's render",
	"refs/block_nodes.go#queueBlockRefs":    "the version's render, each decision's stored decided_by, the document's published positions for target moves, and each found named row's authoritative tuple publication",
	"refs/block_nodes.go#queueCopied":       "the authoritative tuple publication each found named row copied",
	// The move of each surviving block_refs row whose pair the version's render hangs on another
	// node now - a block retyped between an ask and a decision keeps its id and its tie, which
	// hangs on the ask's node or on the block's own - to that node, beside its tuple's move
	// (BlockIndexing.rehome). The node the render hangs the pair on decides where the row goes; the
	// node the row names now is read only to tell a row that moved from one that did not, as the
	// reconcile reads the rows it drops, never a side mended.
	"refs/block_nodes.go#queueRehomed": "the version's render, and the node each of the document's surviving block_refs rows names",
	// The typed-node pass: the decision and reading nodes of the version, their values and their
	// authors, from the version's render and the credential the version's write proved, and above
	// the deferral bound their part_of and the rows of their own ties, and the shaped ties of the
	// asks a settlement opened (refs.DecisionIndexing.Queue, refs.OpenedAskTies.Queue). It reads a
	// node's stored values and authors only to state what moved.
	"refs/decision_nodes.go#Queue": "the version's render and the credential its write proved",
	"refs/refs.go#queueStamp":      "the event that recorded the write",
}

// write is one write the rule finds in a pass: where it is, and what it writes, as a message shows
// it.
type write struct {
	at   token.Pos
	text string
}

// unit is one pass the register may name: a declared function or method, read whole, or a
// package-level variable or constant, read in its whole value for writers of the store and for the
// statements no function folds (valueUnit).
type unit struct {
	name string
	at   token.Pos
	// statements are the statements sqltext reads in the pass: a function's own, or those of a
	// value no function folds.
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

// valueUnit is the pass a package-level value is, read whole for writers of the store. Where
// foldedWhereNamed - a constant, or a variable declared one name to one value whose value is text -
// sqltext folds the value into each function that names it, so its statements are found there and
// the value holds none of its own. Any other value (a function literal, a slice or a map literal, a
// call, one value of several names) is folded into no function, so every statement in it is its
// own.
func valueUnit(folded *sqltext.Result, name string, at token.Pos, value ast.Expr, foldedWhereNamed bool) unit {
	if foldedWhereNamed {
		return unit{name: name, at: at, uses: value}
	}
	return unit{name: name, at: at, statements: folded.In(value), uses: value}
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
