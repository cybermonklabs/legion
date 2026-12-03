// Package itemwriters holds the names half of the invariant the advisory owner lock rests on:
// every function of the module that writes a comment, a message, an ask or one of their
// block-state rows is named by the census ItemRowWriters, with the owner lock it takes.
//
// Every writer of an item row takes that item's owner lock first (store.LockOwner, through
// refs.LockItemOwner, api's lockedComment and lockCommentOwner, docs' lockArtifactOwner,
// internal/dispatch/store/ownerlock.go). main held it with a row lock: a writer of the item took
// the item's row `for no key update`, so it excluded every other writer of that row, whether or
// not that writer took the owner's lock. The advisory lock excludes only the writers that take
// it, so the one thing the row lock covered and this lock does not is a writer that changes or
// deletes the item row without taking its owner. What this rule keeps out is a writer arriving
// unnamed: a delete of a comment added tomorrow (dispatch://INFRA-1523) is reported until its
// function is on the census with the lock it takes.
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
// ("update "+table+" anchor") is read beside the statement it labels, and the entry says so. A
// statement declared outside any function, a package-level constant holding SQL, is no writer:
// the function that runs it folds that constant and is found there. A test writes these rows
// directly on purpose, so test files are outside the rule.
package itemwriters

import (
	"go/ast"
	"go/token"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each writer of an item row that ItemRowWriters does not name, and each entry
// of ItemRowWriters whose function writes none.
var Analyzer = &analysis.Analyzer{
	Name:     "itemwriters",
	Doc:      "reports a function that writes a comment, a message, an ask or one of their block-state rows, or a table the rule cannot read, and that itemwriters.ItemRowWriters does not name, and an entry whose function writes none",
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

// The writes the rule reads, their words apart by \s+ so this source folds to no write of its
// own; on a folded statement, whose whitespace is one space, \s+ reads that one space.
var (
	// itemRowWrite matches a statement that writes an item row by name, wherever in the
	// statement it sits.
	itemRowWrite = regexp.MustCompile(
		`\b(?:insert\s+into|update|delete\s+from)\s+(?:` + strings.Join(itemRowTables, "|") + `)\b`)
	// formattedTableWrite matches a write whose table is a format verb (`update %s as target`,
	// docs/anchor_refresh.go): the statement writes a table the rule cannot read, which may be an
	// item row. The verb must be a string's, and an update must reach its `set` with no second
	// verb in between, so that an error message counting a document's updates ("the room took
	// the update %s ago", docs/append_gate.go) is not read as one.
	formattedTableWrite = regexp.MustCompile(
		`\b(?:insert\s+into|delete\s+from)\s+%[sq]\b|\bupdate\s+%[sq]\b[^%]*\bset\b`)
	// writeKeywordTail matches the left half of a concatenation whose next operand is the table:
	// `update ` + tables.state + ` set ...` (refs/item_blocks.go).
	writeKeywordTail = regexp.MustCompile(`\b(?:insert\s+into|update|delete\s+from)\s+$`)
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
// Eighteen entries take no owner lock - seven exceptions, since cmd/dispatch-seed's three loaders
// share one, the boot rename pass's three statement builders share another, the migration
// runners' four writers of their version tables share a third and the broker's hold store's five
// writers share a fourth - and each says why. Everything else on the list holds the item's owner,
// which is what makes the advisory lock at refs.LockItemOwner enough: those that take it in a
// transaction they open are rows of the lock table, which proves it by holding it
// (item_row_owner_lock_test.go), and those that write inside a transaction their caller opened
// rest on the lock that caller took, which no test here or there drives; the gap map
// (itemRowLockNoRow, item_writer_census_test.go) names each with why, and
// TestTheLockTablePlacesEveryWriterTheCensusNames keeps every entry in one of the two. That any of
// them still takes or holds it is read off no entry here.
var ItemRowWriters = map[string]map[string]string{
	"cmd/dispatch-seed/write_deliveries.go": {
		"transitionAsk": "the ask's owner lock, which its one caller holds: the delivery batch " +
			"takes the owner lock of every ask it answers or declines before any other statement " +
			"(writeDeliveries, store.LockOwners, through seedRun.askOwner)",
	},
	"cmd/dispatch-seed/write_items.go": {
		"writeAsks":     seedLoaderException,
		"writeComments": seedLoaderException,
		"writeMessages": seedLoaderException,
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
		"openAsk":   "the owner's lock (requireOpenOwnerStatus)",
		"rewordAsk": "the ask's owner lock, taken before the document's (requireOpenOwner)",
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
			"(docs.WriteRestoredAsks, under api's lockIssue), and the approval carry and " +
			"settlement's restore of a retracted ask (lockArtifactOwner)",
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
		"restoreWordings": "none at boot, which is the boot restoration's exception: " +
			"RestoreDecidedWordings runs it once at boot under the copy locks alone, holding no " +
			"owner lock and no ask's row, and refuses the restoration when the rows moved under " +
			"it (errDecidedWordingsMoved). Settlement's own call holds the document's owner lock " +
			"(restoreDocumentDecidedWordings, lockArtifactOwner)",
	},
	"internal/dispatch/graphcensus/backfill_asks.go": {
		"writeAskBatch": "the owner locks of the batch's asks, taken first in the transaction it " +
			"opens (lockAskOwners, events.LockOwnerRows)",
	},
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
	"internal/dispatch/store/repo_rename_pass.go": {
		"collisionsOn": repoRenamePassException,
		"nameWrite":    repoRenamePassException,
		"urlWrite":     repoRenamePassException,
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

// seedLoaderException is why the seed's three loaders are on the census with no lock, written so
// that a reader of the allowlist can weigh the exception without leaving the file. An owner lock
// serialises writers of one owner against each other, and cmd/dispatch-seed is a command a person
// runs from a shell against an empty, migrated database, filling it before any server is started
// on it (cmd/dispatch-seed/main.go): while it writes there is no second writer for a lock to
// serialise it against. Run instead against a database a server serves, these three would write
// comment, ask and message rows beside the routes, and each would need the owner lock every
// serving writer takes; that is the line this exception sits on.
const seedLoaderException = "none, and none to take: cmd/dispatch-seed is a command run from a " +
	"shell, filling an empty database before any server is started on it, so while it writes " +
	"there is no other writer for a lock to serialise it against; pointed at a database a " +
	"server serves it would take the owner lock like every serving writer"

// repoRenamePassException is why the boot rename pass's three statement builders are on the
// census with no lock. They build the statements of store.RewriteRenamedRepositories from a table
// name, which is the shape the rule cannot read (a table a runtime value fills), and every table
// they are given holds one of the stored repository fields repoRenameLines lists, none of them an
// item row: the pass writes no comment, message or ask and no block-state row of one, so there is
// no owner lock for it to take. The only advisory lock it takes is its own, one line at a time
// (repoRenameLockNamespace), and cmd/dispatch runs it once at boot, before the process serves.
const repoRenamePassException = "none, and none to take: these build the statements of the boot " +
	"rename pass (store.RewriteRenamedRepositories), whose tables are those of the stored " +
	"repository fields repoRenameLines lists, no item row. It runs once at boot, before " +
	"the process serves (cmd/dispatch's renameRepositories boot task)"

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
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		files[site.Path] = file.Syntax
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
	within, ok := strings.CutPrefix(pass.Pkg.Path(), "github.com/sjawhar/envoy/")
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
			report.Absence(pass, declarationOf(files[file], function), "%s %s is an entry of itemwriters.ItemRowWriters that answers no writer of an item row, so it says nothing: "+
				"delete it, or name the function that writes the row now", file, function)
		}
	}
	return nil, nil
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

// declarationOf is where a stale entry is reported: the declaration of the function named
// function in file, else file's package clause, else nowhere (token.NoPos), for a file gone from
// its package.
func declarationOf(file *ast.File, function string) token.Pos {
	if file == nil {
		return token.NoPos
	}
	for _, declared := range file.Decls {
		if fn, ok := declared.(*ast.FuncDecl); ok && fn.Name.Name == function {
			return fn.Pos()
		}
	}
	return file.Package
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
			if _, ok := folded.Text(chain.X); !ok {
				return true
			}
			// The left side has text, so it is the one statement the fold finds in it, folded.
			left := folded.In(chain.X)[0].Text
			if !writeKeywordTail.MatchString(left) {
				return true
			}
			writes = append(writes, located{at: chain.Pos(), function: function, statement: left + "<a table the rule cannot read>"})
			return true
		})
	}
	return writes
}
