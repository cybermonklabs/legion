// Package itemwriters holds the names half of the invariant the advisory owner lock rests on:
// every function of the module that writes a comment, a message, an ask or one of their
// block-state rows is named by the census ItemRowWriters, with the owner lock it takes.
//
// Every writer of an item row takes that item's owner lock first (store.LockOwner, through
// refs.LockItemOwner, api's lockedComment and lockCommentOwner, docs' lockArtifactOwner,
// internal/dispatch/store/ownerlock.go). A row lock, the item's row taken `for no key update`,
// would exclude every other writer of that row, whether or not that writer took the owner's lock;
// the advisory lock excludes only the writers that take it, so the one thing a row lock covers and
// this lock does not is a writer that changes or deletes the item row without taking its owner.
// What this rule keeps out is a writer arriving unnamed: a delete of a comment added later is
// reported until its function is on the census with the lock it takes.
//
// What it catches is a missing name, in either direction: a writer the rule finds that no entry
// names, and an entry whose function no longer writes an item row. What it does not catch is the
// lock. The reason beside an entry is prose, and nothing here reads it. The lock is proved by
// holding it: TestEveryWriterOnTheLockTableWaitsForTheOwnerLockOfTheRowItWrites
// (internal/dispatch/api/item_row_owner_lock_test.go) requires each serving writer to wait for its
// item's owner lock, and TestTheLockTablePlacesEveryWriterTheCensusNames
// (internal/dispatch/api/item_writer_census_test.go) places every entry of ItemRowWriters in that
// lock table or in its gap map.
//
// The rule reads each statement of every non-test file of the module as package sqltext folds
// it, for a write of an item row by name, wherever in the statement it sits: a data-modifying
// common table expression writes one as readily as a top-level statement. Two shapes write a
// table the rule cannot read, and both are read as writers, since either may be an item row: a
// table a format verb fills (`update %s as target`, docs/anchor_refresh.go), read off the
// statement's text, and a table a runtime value fills (`update ` + tables.state + ` set ...`,
// refs/item_blocks.go), which leaves no table word in the folded statement and is read off the
// expression instead. The second is deliberately loose: a batch label built the same way
// ("update "+table+" anchor") is read beside the statement it labels, and the entry says so. Every
// shape, a table named by a literal among them, is read under the ONLY and the schema that may
// qualify its table (tableQualifier): `update public.comments` is a write of comments, and `update
// public.` + name a write of a table the rule cannot read, as the same writes are unqualified. A
// statement declared outside any function, a package-level constant holding SQL, is no writer:
// the function that runs it folds that constant and is found there. A test writes these rows
// directly on purpose, so test files are outside the rule.
//
// One entry admits a writer whose table a runtime value fills for a list of tables alone: store's
// CursorFill.batch, for the fills CursorFillTables declares. In the pass of
// internal/dispatch/store, the one package CursorFill is declared in, the rule reads each
// composite literal of a non-test file whose type is CursorFill or *CursorFill, written so or left
// out as an element, a key or a value of an array, slice or map literal of that element type, at
// any depth, and reports one whose table field is no string literal or names a table
// CursorFillTables does not, and a table of the list that no such literal names. It reads no
// later assignment to the field and no literal of a named type defined over CursorFill.
package itemwriters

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

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each writer of an item row that ItemRowWriters does not name, each entry of
// ItemRowWriters whose function writes none, and each boot fill whose progress table
// CursorFillTables does not name.
var Analyzer = &analysis.Analyzer{
	Name:     "itemwriters",
	Doc:      "reports a function of a non-test file that writes a comment, a message, an ask or one of their block-state rows, or a table the rule cannot read, and that itemwriters.ItemRowWriters does not name, an entry whose function writes none, and a store CursorFill of a non-test file whose table itemwriters.CursorFillTables does not name, or a table of that list no CursorFill names",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

// itemRowTables are the rows an item's owner lock serialises: a comment, a message and an ask,
// and the block-state row each of them owns, whose owed_at and windows_owed_at say what the
// index still owes that item. They are the rows main's `select ... for no key update of t` held
// and the advisory lock at refs.LockItemOwner does not.
var itemRowTables = []string{
	"comments", "messages", "asks",
	"comment_block_state", "message_block_state", "ask_block_state",
}

// tableQualifier is what may stand between a write's verb and its table in a statement the rule
// reads: ONLY, then the schema the table is qualified by and its dot - a name (`public.`), a quoted
// name (`"upkeep_proof".`) or a format verb (`%s.`). A write of public.comments, or of `public.` +
// a runtime name, is a write of the table it names unqualified.
const tableQualifier = `(?:only\s+)?(?:(?:\w+|"[^"]+"|%[sq])\.)?`

// The writes the rule reads, their words apart by \s+ so this source folds to no write of its
// own; on a folded statement, whose whitespace is one space, \s+ reads that one space.
var (
	// itemRowWrite matches a statement that writes an item row by name, wherever in the
	// statement it sits.
	itemRowWrite = regexp.MustCompile(
		`\b(?:insert\s+into|update|delete\s+from)\s+` + tableQualifier + `(?:` + strings.Join(itemRowTables, "|") + `)\b`)
	// formattedTableWrite matches a write whose table is a format verb (`update %s as target`,
	// docs/anchor_refresh.go): the statement writes a table the rule cannot read, which may be an
	// item row. The verb must be a string's, and an update must reach its `set` with no second
	// verb in between, so that an error message counting a document's updates ("the room took
	// the update %s ago", docs/append_gate.go) is not read as one.
	formattedTableWrite = regexp.MustCompile(
		`\b(?:insert\s+into|delete\s+from)\s+` + tableQualifier + `%[sq]\b|\bupdate\s+` + tableQualifier + `%[sq]\b[^%]*\bset\b`)
	// writeKeywordTail matches the left half of a concatenation whose next operand is the table:
	// `update ` + tables.state + ` set ...` (refs/item_blocks.go), or `update public.` + name.
	writeKeywordTail = regexp.MustCompile(`\b(?:insert\s+into|update|delete\s+from)\s+` + tableQualifier + `$`)
)

// itemOwnerLockRule is what an unlisted writer is told: the rule it broke, and where the rule is
// proved, since this census proves only that the writer was named.
const itemOwnerLockRule = "Every writer of a comment, a message, an ask or one of their block-state rows takes that item's " +
	"owner lock first - its issue's, or the document a comment or an ask on a document hangs on " +
	"(store.LockOwner, through refs.LockItemOwner, api's lockedComment and lockCommentOwner, docs' " +
	"lockArtifactOwner) - and reads what it writes in a statement after that lock, never in the same " +
	"one. The lock is advisory, so it excludes exactly the writers that take it: main's row lock on " +
	"the item row also excluded a writer that took no owner lock, and this one does not. " +
	"Take the owner's lock, then add the function to itemwriters.ItemRowWriters with the lock it takes - and, where the " +
	"writer is one a server runs, add a row to the table that holds it behind a lock somebody else " +
	"holds (TestEveryWriterOnTheLockTableWaitsForTheOwnerLockOfTheRowItWrites, " +
	"item_row_owner_lock_test.go). This census reads names; that test reads locks"

// ItemRowWriters is the census: every function of this module that writes an item row, or that
// writes a table the rule cannot read, keyed by its file's path within packages/envoy and its
// name (a method by its own name), with the owner lock it takes before the write. A writer the
// rule finds and this map does not name is reported; an entry no writer answers is reported too,
// since a census that keeps a function it no longer covers stops saying anything.
//
// The reason beside each entry is for the reader, not for the rule: nothing compares it with the
// lock the function takes, or with any lock at all. It is how one writer of this module tells the
// next why their write is safe, and whoever adds an entry writes the reason the entry above
// theirs is written in - the lock named, and the caller or helper that takes it.
//
// Thirty-six entries take no owner lock - twelve exceptions, since cmd/dispatch-seed's five
// loaders share one, going/eval's three writers share another, the migration runners' five
// writers of their version tables share a third, the broker's hold store's five writers share a
// fourth, the baseline cut's two writers share a fifth, the index upkeep's proof harness's eight
// writers share a sixth and cmd/event-jobs's three share a seventh - and each says why.
// Everything else on the list holds the item's owner, which is what makes the advisory lock at
// refs.LockItemOwner enough: those that take it in a transaction they open are rows of the lock
// table, which proves it by holding it (item_row_owner_lock_test.go), and those that write inside
// a transaction their caller opened rest on the lock that caller took, which no test here or
// there drives; the gap map (itemRowLockNoRow, item_writer_census_test.go) names each with why, and
// TestTheLockTablePlacesEveryWriterTheCensusNames keeps every entry in one of the two. That any of
// them still takes or holds it is read off no entry here.
//
// One entry admits a writer on more than its name: store's CursorFill.batch writes the progress
// row of whichever fill it runs for, so the census admits it for the fills CursorFillTables
// declares alone, and the rule reports a CursorFill on any other table.
var ItemRowWriters = map[string]map[string]string{
	"cmd/dispatch-seed/inbox_reader.go": {
		"writeInboxReader":         seedLoaderException,
		"writeReaderConversations": seedLoaderException,
	},
	"cmd/dispatch-seed/write_items.go": {
		"writeAsks":     seedLoaderException,
		"writeComments": seedLoaderException,
		"writeMessages": seedLoaderException,
	},
	"cmd/event-jobs/codesurvival.go":       {"Error": eventStoreException},
	"cmd/event-jobs/codesurvival_store.go": {"insert": eventStoreException},
	"cmd/event-jobs/gitfacts_store.go":     {"insert": eventStoreException},
	"going/eval/write.go": {
		"writeEvalAsks": "the offline evaluation seed inserts the owner in the same transaction, so no other writer can see it yet",
		"writeComment":  "the offline evaluation seed inserts the owner in the same transaction, so no other writer can see it yet",
		"writeMessages": "the offline evaluation seed inserts the owner in the same transaction, so no other writer can see it yet",
	},
	"internal/cipher/natshold/store.go": {
		"DeleteCohort": holdTableException,
		"Move":         holdTableException,
		"PutCutover":   holdTableException,
		"PutRecord":    holdTableException,
		"Restore":      holdTableException,
	},
	"internal/dispatch/api/ask_asked_of.go": {
		"handAskOn": "the ask's owner lock, taken with the read of the owner it guards " +
			"(requireOpenOwner, store.LockOwnerAndRead)",
	},
	"internal/dispatch/api/asks.go": {
		"openAsk": "the owner's lock (requireOpenOwnerStatus)",
		"writeAskEdit": "the ask's owner lock, which every caller takes before it reads the ask it " +
			"hands over: the edit route, before the document's (rewordAsk, requireOpenOwner), and a " +
			"person's Rewrite as it applies or refines (writeRunRewrite, rewriteDecisionBlock)",
	},
	"internal/dispatch/api/broadcasts.go": {
		"writeBroadcast": "none, and none to take: each copy is a direct message, whose " +
			"conversation is no owner (store.OwnerOf), and nothing rewrites a direct message's " +
			"body: only an issue message is edited or deleted",
	},
	"internal/dispatch/api/comment_actions.go": {
		"commentActionAs": "the comment's owner lock (lockedComment, lockOwnerOfComment)",
		"editCommentAs":   "the comment's owner lock (lockedCommentForCorrection, lockOwnerOfComment)",
		"recordOrphanedCommentAnchor": "the comment's owner lock, which both its callers hold " +
			"(commentActionAs's lockedComment, deleteCommentAs's lockedCommentForCorrection)",
		"reopenCommentAs": "the comment's owner lock (lockedComment, lockOwnerOfComment)",
	},
	"internal/dispatch/api/comment_create.go": {
		"writeComment": "the owner's lock, taken inside the comment's transaction " +
			"(lockCommentOwner)",
		"queueCommentRow": "the owner's lock, which every caller holds: the comment route's, " +
			"taken inside its transaction (createCommentFor, lockCommentOwner), and the issue " +
			"write's that leaves a comment (writeIssue, lockIssueOwners)",
	},
	"internal/dispatch/api/comment_delivery.go": {
		"answerCommentDelivery": "the comment's owner lock (lockedCommentAllowingClosed, lockOwnerOfComment)",
	},
	"internal/dispatch/api/message_corrections.go": {
		"editMessageAs": "the issue's owner lock (lockedMessageForCorrection's lockIssue); a " +
			"direct message is refused before anything is written",
	},
	"internal/dispatch/api/message_delivery.go": {
		"insertSessionReply": "the issue's owner lock where the conversation names an issue " +
			"(replyMessage's lockIssue); a direct message has no owner and needs none",
	},
	"internal/dispatch/api/messages.go": {
		"createStoredMessage": "the issue's owner lock where the message names an issue " +
			"(lockIssue); a direct message has no owner and needs none",
	},
	"internal/dispatch/api/post_history.go": {
		"clearDeletedPostBody": "the post's owner lock, which both deletes hold before they plan " +
			"it (deleteComment's lockedCommentForCorrection, deleteMessage's " +
			"lockedMessageForCorrection)",
		"queueDeletedPostSettlement": "the post's owner lock, which both deletes hold; its tables " +
			"are comment_deliveries and message_deliveries, no item row",
	},
	"internal/dispatch/api/reviews.go": {
		"handBackApprovalAsk": "the document's owner lock (requireOpenOwner)",
		"openApprovalAsk":     "the document's owner lock (requireOpenOwner)",
	},
	"internal/dispatch/asks/settle.go": {
		"Queue": "the ask's owner lock, which every caller holds before it plans the change " +
			"(asks.PlanSettle, docs.Ledger.PlanSettle): the answer route (transitionAskTx, " +
			"requireOpenOwner), an ask's resolution (docs.WriteAskResolution), the reopen's restore " +
			"(docs.WriteRestoredAsks, under api's lockIssue), the approval carry and " +
			"settlement's restore of a retracted ask (lockArtifactOwner), and the seed's delivery " +
			"batch (cmd/dispatch-seed's writeDeliveries, store.LockOwners)",
	},
	"internal/dispatch/docs/anchor_blocks.go": {
		"backfillAnchorBlock": "the row's owner lock, taken in the row's own transaction before " +
			"the row is read (refs.LockItemOwner)",
	},
	"internal/dispatch/docs/anchor_refresh.go": {
		"refreshAnchors": "the document's owner lock, which the version write that calls it " +
			"holds (lockArtifactOwner, writeVersionTx)",
	},
	"internal/dispatch/docs/approval_ask.go": {
		"rewriteApprovalAsk": "the document's owner lock, held by the version write that moves " +
			"the request, by the reopen that follows a closed issue's versions or by the route " +
			"that hands it back (lockArtifactOwner, api's lockIssue, requireOpenOwner)",
	},
	"internal/dispatch/docs/ask_blocks.go": {
		"createAskBlock":     "the document's owner lock, which settlement holds (lockArtifactOwner)",
		"reconcileAskBlocks": "the document's owner lock, which settlement holds (lockArtifactOwner)",
	},
	"internal/dispatch/docs/decided_wording.go": {
		"restoreWordings": "the ask's owner lock, taken by the leased pass (restoreDecidedWording) " +
			"or held by the document settlement (restoreDocumentDecidedWordings, lockArtifactOwner)",
	},
	"internal/dispatch/docs/decision_restore.go": {
		"moveRows": "the issue's owner lock, which the decisions step's restore takes first in the " +
			"transaction it opens (restoreIssueDecisions, lockArtifactOwner)",
	},
	"internal/dispatch/graphcensus/backfill_asks.go": {
		"writeAskBatch": "the owner locks of the batch's asks, taken first in the transaction it " +
			"opens (lockAskOwners, events.LockOwnerRows)",
	},
	"internal/dispatch/hnswfreeze/freezetest/scenarios.go": {
		"makeTable": "none, and none to take: the table is a scratch table of the HNSW freeze's " +
			"proof harness, in its own schema, freeze_proof, which it names at run time, never an " +
			"item row",
	},
	"internal/dispatch/indexupkeep/upkeeptest/cases.go": {
		"caseB":     upkeepProofException,
		"caseC":     upkeepProofException,
		"grow":      upkeepProofException,
		"makeTable": upkeepProofException,
	},
	"internal/dispatch/indexupkeep/upkeeptest/cases_guards.go":  {"caseE": upkeepProofException},
	"internal/dispatch/indexupkeep/upkeeptest/cases_release.go": {"caseG": upkeepProofException, "deadlockRun": upkeepProofException},
	"internal/dispatch/indexupkeep/upkeeptest/cases_tools.go":   {"consumeXIDs": upkeepProofException},
	"internal/dispatch/refs/comment_nodes.go": {
		"Queue": "the owner lock of every comment it names, which each of its callers takes before it " +
			"reads the rows (LockCommentOwners): the backfill's comment batch (graphcensus's " +
			"writeCommentBatch) and the block-index tick's read of the events after its cursor " +
			"(docs' readEventsAfterCursor)",
	},
	"internal/dispatch/refs/item_blocks.go": {
		"clearItemWindowsOwed": "the item's owner lock, which the window arm takes (LockItemOwner) " +
			"and the post delete that queues TombstoneItem holds (api's clearDeletedPostBody)",
		"markItemBlocksOwed": "the item's owner lock, which the window arm takes (LockItemOwner)",
		"queueBlockRefs": "the item's owner lock, which the caller holds (LockItemOwner, " +
			"readSourceUnderOwner, or the writing route's own); its tables are the item's block " +
			"and block-ref tables, no item row",
		"queueBlocks": "the item's owner lock, which the caller holds (LockItemOwner, " +
			"readSourceUnderOwner, or the writing route's own); its tables are the item's block " +
			"and block-text tables, no item row",
		"queueRecordIndexed": "the item's owner lock, which the caller holds (LockItemOwner, " +
			"readSourceUnderOwner, or the writing route's own)",
		"queueStateLock": "the item's owner lock, which the caller holds (LockItemOwner, " +
			"readSourceUnderOwner, or the writing route's own)",
		"TombstoneItem": "the post's owner lock, which the delete that queues it holds " +
			"(api's clearDeletedPostBody); its tables are the item's block and block-text " +
			"tables, no item row, and the state row it stamps is clearItemWindowsOwed's",
	},
	"internal/dispatch/refs/rebuild.go": {
		"RebuildAll": "none, which is rebuild-refs' exception: it raises the owed markers " +
			"of every comment, message and ask so the index re-derives them, and writes no item " +
			"row and no other column of a state row. It is an operator's command over the whole " +
			"table, which no owner lock covers",
		"settleOwedStatement": "the source's owner lock, which the drain holds when it settles " +
			"a row (stillOwed); its table is an owed queue, no item row",
	},
	"internal/dispatch/refs/refs.go": {
		"queueStamp": "the source's owner lock, which every caller holds before its write phase; " +
			"its tables are refs and the item block-ref tables, no item row",
	},
	"internal/dispatch/store/cmd/baseline/cut.go": {
		"freezeVarying":    baselineCutException,
		"recomputeVarying": baselineCutException,
	},
	"internal/dispatch/store/cursor_fill.go": {
		"batch": cursorFillException,
	},
	"internal/dispatch/store/meaning_vectors_partitions.go": {
		"attachMeaningVectorPartitionInTx": "none, and none to take: it moves vector rows from the " +
			"default partition and queues repairs, not item rows",
	},
	"internal/pgmigrate/baseline.go": {
		"RecordBaseline": versionTableException,
	},
	"internal/pgmigrate/identity.go": {
		"Record":     versionTableException,
		"writeFixes": versionTableException,
	},
	"internal/pgmigrate/pgmigratetest/identity.go": {
		"CheckVersionsOfAnEarlierRunner": versionTableException,
		"RunIdentityChecks":              versionTableException,
	},
}

// seedLoaderException is why the seed's five loaders are on the census with no lock, written so
// that a reader of the allowlist can weigh the exception without leaving the file. An owner lock
// serialises writers of one owner against each other, and cmd/dispatch-seed is a command a person
// runs from a shell against an empty, migrated database, filling it before any server is started
// on it (cmd/dispatch-seed/main.go): while it writes there is no second writer for a lock to
// serialise it against. Run instead against a database a server serves, these five would write
// comment, ask and message rows beside the routes, and each would need the owner lock every
// serving writer takes; that is the line this exception sits on.
const seedLoaderException = "none, and none to take: cmd/dispatch-seed is a command run from a " +
	"shell, filling an empty database before any server is started on it, so while it writes " +
	"there is no other writer for a lock to serialise it against; pointed at a database a " +
	"server serves it would take the owner lock like every serving writer"

// cursorFillException is why a boot fill's batch (store's CursorFill.batch) is on the census with
// no lock. It advances the fill's cursor and done flag in the fill's progress row, whose table
// the fill names at run time (CursorFill.table), which is the shape the rule cannot read (a table
// a runtime value fills), and that table is one CursorFillTables declares, priority_members_fill,
// priority_members_fields_fill, priority_members_order_fill or issue_resolved_fill, no item row
// (the rule holds every fill to the list). The batch's other writes are the fill's own statements
// over its issues: the recompute (priority_members_recompute, issue_resolved_recompute), the
// fields fill's update of priority_members' rows and, in its last batch, its delete of the rows
// whose issue is gone, or the order fill's update of priority_members' rows, which write
// priority_members or issue_resolved, no item row either, so there is no owner lock for the batch
// to take. The locks it takes are priority_members_lock held exclusive, the advisory lock the
// projections' triggers take shared or exclusive, and its progress row's, for the length of the
// batch.
const cursorFillException = "none, and none to take: its table is a boot fill's progress row " +
	"(priority_members_fill, priority_members_fields_fill, priority_members_order_fill or " +
	"issue_resolved_fill), no item row, and the batch's other writes are the fill's own statements " +
	"(priority_members_recompute, issue_resolved_recompute, the fields fill's update of " +
	"priority_members' rows and its last batch's delete of the rows whose issue is gone, or the " +
	"order fill's update of priority_members' rows), which write priority_members or " +
	"issue_resolved, no item row either"

// CursorFillTables are the progress tables of the boot fills this release declares on store's
// CursorFill: priority_members_fill (store.PriorityMembersFill), priority_members_fields_fill
// (store.PriorityMembersFieldsFill), priority_members_order_fill (store.PriorityMembersOrderFill)
// and issue_resolved_fill (store.IssueResolvedFill). The census admits CursorFill.batch's update
// of a progress row whose table it names at run time for these fills alone
// (cursorFillException), and so does the code-rule analyzer projectionwrites
// (projectionwrites.RuntimeTableSites): the rule reports a CursorFill on any other table until
// that table is named here, with its progress row and the tables its recompute and last
// statements write shown to be no item row and no projected table.
var CursorFillTables = []string{"priority_members_fill", "priority_members_fields_fill", "priority_members_order_fill", "issue_resolved_fill"}

// cursorFillPackage is the one package CursorFill is declared in, so the one a fill on it can be
// declared in.
const cursorFillPackage = report.ModulePath + "/internal/dispatch/store"

// versionTableException is why the migration runners' writers of their version tables are on the
// census with no lock. The table is the one each store's runner names at run time, Dispatch's
// schema_migrations or the broker's broker_schema_migrations, which the rule cannot read (a table
// a runtime value fills), and it is never an item row. internal/pgmigrate writes it under the
// store's migration lock, and internal/pgmigrate/pgmigratetest writes it in a test's own
// database, as an earlier runner would have, before the runner under test boots there.
const versionTableException = "none, and none to take: the table is a migration runner's " +
	"version table, which the store's runner names at run time (schema_migrations, " +
	"broker_schema_migrations), never an item row; the runner writes it under the store's " +
	"migration lock, and the test helpers in a test's own database"

// holdTableException is why the broker's hold store's writers are on the census with no lock. Its
// tables are the NATS writer hold's (nats_hold, nats_hold_log, nats_hold_records,
// nats_hold_record_deletes and nats_cutover, migration 0044 of the broker's store), which
// natshold.Store names at run time with its schema (Store.table), so the rule cannot read them (a
// table a runtime value fills). None is an item row, and they live in the broker's database, which
// no item's owner lock reaches.
const holdTableException = "none, and none to take: the tables are the broker's NATS writer " +
	"hold tables (nats_hold, nats_hold_log, nats_hold_records, nats_hold_record_deletes, " +
	"nats_cutover), which natshold.Store names at run time with its schema, never an item row, " +
	"in the broker's database, which no item's owner lock reaches"

// baselineCutException is why the baseline cut's writers are on the census with no lock. Each
// writes a replay-varying cell of a table a migration seeds, which it names at run time from the
// catalog, so the rule cannot read it: freezeVarying in a scratch database the cut made and drops,
// and recomputeVarying in the text of the baseline's statement that computes the cell again, which
// a runner runs on an empty database. Neither is an item row, and no server runs either.
const baselineCutException = "none, and none to take: it writes a replay-varying cell of a " +
	"scratch database the baseline cut made, or the baseline's statement that computes it again, " +
	"never an item row, and no server runs it"

// upkeepProofException is why the index upkeep's proof harness's writers are on the census with no
// lock. Each writes a scratch table that a case of the proof makes for itself and names at run
// time, so the rule cannot read it (a table a runtime value or a format verb fills): a table of
// the harness's own schema, upkeep_proof (upkeeptest's qualified), or a partition of
// public.meaning_vectors under a project key no project holds (upkeeptest's partition, which caseC
// writes). None is an item row: cmd/dispatch-upkeep-test runs each case in a migrated database it
// makes for that case, and the item rows there are the servers' own, which the harness never
// writes.
const upkeepProofException = "none, and none to take: the table is a scratch table that a case " +
	"of the index upkeep's proof makes and names at run time, in the harness's own schema, " +
	"upkeep_proof, or a partition of meaning_vectors under a project key no project holds, never " +
	"an item row"

// eventStoreException is why cmd/event-jobs's writers are on the census with no lock. Each spells
// an insert into a table of the event store's ClickHouse database, events, whose name is a runtime
// value (the job's table), so the rule cannot read it: the store's insert, its error, and the error
// of an insert the store did not confirm. None is an item row, and ClickHouse holds none, so no
// item's owner lock reaches them.
const eventStoreException = "none, and none to take: the table is one of the event store's " +
	"ClickHouse database, events, which the job names at run time, never an item row, in a " +
	"database no item's owner lock reaches"

// located is one write the rule finds in a function: where it is, the function by its own name,
// and the statement as the rule reads it.
type located struct {
	at        token.Pos
	function  string
	statement string
}

func run(pass *analysis.Pass) (any, error) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	answered := map[string]map[string]bool{}
	files := map[string]*ast.File{}
	var sources []*ast.File
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		files[site.Path] = file.Syntax
		sources = append(sources, file.Syntax)
		var writes []located
		for _, statement := range file.Statements() {
			if writesAnItemRow(statement.Text) {
				writes = append(writes, located{at: statement.Expr.Pos(), function: ownName(statement.Function), statement: statement.Text})
			}
		}
		writes = append(writes, unspelledTableWrites(folded, file.Syntax)...)
		for _, write := range writes {
			// A statement outside any function is a declaration, not a writer.
			if write.function == "" {
				continue
			}
			entry, ok := censusEntry(site.Path, write.function)
			if !ok {
				report.Reportf(pass, write.at, "%s %s writes an item row, or a table the rule cannot read, and is on no census entry (itemwriters.ItemRowWriters): %q. %s",
					site.Path, write.function, write.statement, itemOwnerLockRule)
				continue
			}
			if answered[entry] == nil {
				answered[entry] = map[string]bool{}
			}
			answered[entry][write.function] = true
		}
	}
	if pass.Pkg.Path() == cursorFillPackage {
		reportCursorFills(pass, sources)
	}
	within, ok := strings.CutPrefix(pass.Pkg.Path(), report.ModulePath+"/")
	if !ok {
		return nil, nil
	}
	for _, file := range slices.Sorted(maps.Keys(ItemRowWriters)) {
		if path.Dir(file) != within {
			continue
		}
		for _, function := range slices.Sorted(maps.Keys(ItemRowWriters[file])) {
			if answered[file][function] {
				continue
			}
			report.Absence(pass, astread.DeclarationOf(files[file], function), "%s %s is an entry of itemwriters.ItemRowWriters that answers no writer of an item row, so it says nothing: "+
				"delete it, or name the function that writes the row now", file, function)
		}
	}
	return nil, nil
}

// cursorFillRule is what a CursorFill the rule does not admit is told.
const cursorFillRule = "CursorFill.batch updates its fill's progress row by a table it names at run time, which no rule reads, " +
	"so itemwriters and projectionwrites admit it for the fills itemwriters.CursorFillTables declares alone. Name the table " +
	"there once its progress row and the tables its recompute and last statements write are shown to be no item row " +
	"(cursorFillException) and no projected table (projectionwrites.RuntimeTableSites)"

// reportCursorFills reports each CursorFill literal of files, the package's non-test files,
// whose table is no string literal or a table CursorFillTables does not name, and each table of
// the list that no such literal names.
func reportCursorFills(pass *analysis.Pass, files []*ast.File) {
	declared := map[string]bool{}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok || literal.Type == nil {
				return true
			}
			for _, fill := range cursorFillLiterals(literal, literal.Type) {
				table, spelled := cursorFillTable(fill)
				switch {
				case !spelled:
					report.Reportf(pass, fill.Pos(), "a CursorFill whose table is no string literal. %s", cursorFillRule)
				case !slices.Contains(CursorFillTables, table):
					report.Reportf(pass, fill.Pos(), "a CursorFill on table %q, which itemwriters.CursorFillTables does not declare. %s", table, cursorFillRule)
				default:
					declared[table] = true
				}
			}
			return true
		})
	}
	for _, table := range CursorFillTables {
		if !declared[table] {
			report.Absence(pass, token.NoPos, "itemwriters.CursorFillTables names %s, and no CursorFill of internal/dispatch/store declares it: take it out of the list", table)
		}
	}
}

// cursorFillLiterals are the CursorFill literals of literal, whose type is typ: literal itself
// where typ is CursorFill or *CursorFill, and each literal with its type left out among its
// elements, keys and values, read the same way at the array, slice or map type that gives it its
// type. A literal that spells its own type is no element read here: the walk reaches it itself.
func cursorFillLiterals(literal *ast.CompositeLit, typ ast.Expr) []*ast.CompositeLit {
	if namesCursorFill(typ) {
		return []*ast.CompositeLit{literal}
	}
	var fills []*ast.CompositeLit
	elided := func(element, elementType ast.Expr) {
		if inner, ok := element.(*ast.CompositeLit); ok && inner.Type == nil {
			fills = append(fills, cursorFillLiterals(inner, elementType)...)
		}
	}
	for _, element := range literal.Elts {
		pair, keyed := element.(*ast.KeyValueExpr)
		switch typ := typ.(type) {
		case *ast.ArrayType:
			if keyed {
				element = pair.Value
			}
			elided(element, typ.Elt)
		case *ast.MapType:
			if keyed {
				elided(pair.Key, typ.Key)
				elided(pair.Value, typ.Value)
			}
		}
	}
	return fills
}

// namesCursorFill reports whether typ is CursorFill or *CursorFill.
func namesCursorFill(typ ast.Expr) bool {
	if pointer, ok := typ.(*ast.StarExpr); ok {
		typ = pointer.X
	}
	name, ok := typ.(*ast.Ident)
	return ok && name.Name == "CursorFill"
}

// cursorFillTable is the table a CursorFill literal names in its table field, and false where the
// field is missing or no string literal.
func cursorFillTable(literal *ast.CompositeLit) (string, bool) {
	for _, element := range literal.Elts {
		field, ok := element.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if key, ok := field.Key.(*ast.Ident); !ok || key.Name != "table" {
			continue
		}
		value, ok := field.Value.(*ast.BasicLit)
		if !ok || value.Kind != token.STRING {
			return "", false
		}
		table, err := strconv.Unquote(value.Value)
		return table, err == nil
	}
	return "", false
}

// ownName is a function's own name, as the census keys it, from the name sqltext gives it: a
// method's "Recv.Name" is its Name.
func ownName(function string) string {
	return function[strings.LastIndex(function, ".")+1:]
}

// writesAnItemRow reports whether one folded statement writes an item row by name, or writes a
// table the rule cannot read, which may be one.
func writesAnItemRow(statement string) bool {
	return itemRowWrite.MatchString(statement) || formattedTableWrite.MatchString(statement)
}

// censusEntry is the file key of ItemRowWriters whose entry names function, declared in the file
// at path within the module. The census is keyed by the path within the module, so a file is
// matched by its suffix, as ownerlocks matches an entry of ownerlocks.OwnerRowLockSites.
func censusEntry(path, function string) (string, bool) {
	for file, functions := range ItemRowWriters {
		if !strings.HasSuffix("/"+path, "/"+file) {
			continue
		}
		if _, listed := functions[function]; listed {
			return file, true
		}
	}
	return "", false
}

// unspelledTableWrites is every write in a function of file whose table a runtime value fills: a
// + chain whose left side ends in an insert, an update or a delete's keywords and whose next
// operand is one the fold cannot read. The folded statement holds no table word for such a write -
// the operand's literals fill its gap - so the shape is read off the expression, and the text
// reported is the left side that names the keyword. Unlike the statements of the fold this walks
// into a statement it has found: a write of this shape is a + chain inside the statement's own
// chain. A write outside any function is a declaration, which run drops, so only functions are
// walked.
func unspelledTableWrites(folded *sqltext.Result, file *ast.File) []located {
	var writes []located
	for _, declared := range file.Decls {
		fn, ok := declared.(*ast.FuncDecl)
		if !ok {
			continue
		}
		function := fn.Name.Name
		ast.Inspect(fn, func(node ast.Node) bool {
			chain, ok := node.(*ast.BinaryExpr)
			if !ok || chain.Op != token.ADD {
				return true
			}
			// The three tests must all hold; the right side's comes first, so a chain it rules out
			// costs no fold of the left side.
			if _, ok := folded.Text(chain.Y); ok {
				return true
			}
			text, ok := folded.Text(chain.X)
			if !ok {
				return true
			}
			// The left side, folded as a statement's text is.
			left := sqltext.Collapse(text)
			if !writeKeywordTail.MatchString(left) {
				return true
			}
			writes = append(writes, located{at: chain.Pos(), function: function, statement: left + "<a table the rule cannot read>"})
			return true
		})
	}
	return writes
}
