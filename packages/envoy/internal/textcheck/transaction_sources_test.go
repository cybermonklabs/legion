package textcheck

//ci:reads packages/envoy/**/*.go TestEveryConnectionTheDispatchServerOpensIsInTheTransactionInventory runs go list -deps ./cmd/dispatch from packages/envoy (../..) and parses each non-test Go file of every package of this module it lists, and internal/dispatch/store/transaction_watch_test.go and transaction_observer_test.go

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// connectionSource is one entry of transactionSources: a function of Dispatch's server program
// whose body opens connections to Postgres.
type connectionSource struct {
	// watched is the text the function's body holds that gives the connections it opens the
	// transaction watch (store.transactionWatch), which writes the transaction log's lines: the
	// call that installs it on the shared pool's configuration, or the read of that configuration
	// a copy starts from. Empty for a source whose transactions the log leaves out, which reason
	// says.
	watched string
	// what names the connections the function opens.
	what string
	// reason says why the transaction log leaves the source's transactions out, where watched is
	// empty.
	reason string
	// bound names the bound the function's whole transactions keep, or explicitly says none and
	// why.
	bound transactionBound
}

// transactionSources is the inventory of every function of Dispatch's server program, cmd/dispatch
// and each package of this module that it imports (go list -deps), whose body opens a connection
// to Postgres: a pool (pgxpool.New, pgxpool.NewWithConfig) or a connection of its own
// (pgx.Connect, pgx.ConnectConfig, pgconn.Connect, pgconn.ConnectConfig,
// pgconn.ConnectWithOptions). It is keyed by the function's package, as a path in this module, and
// its name, a method's with its receiver. A connection taken from a pool, or hijacked out of one
// (Pool.Listener, Pool.Dedicated, a lease pass's detach), is the pool's, so it is no source here.
//
// The transaction watch is a pgx tracer on a connection's configuration: it sees every
// statement, batch and copy sent on the connection, a transaction's begin and its end among them,
// so it sees every transaction opened on it, an implicit one included. A source the server runs,
// and the store of each subcommand that writes (store.OpenServer), either installs it or copies the
// configuration that holds it; every other source is a subcommand's that writes nothing or the
// migration runner's, which the transaction log leaves out.
var transactionSources = map[string]connectionSource{
	"internal/dispatch/store.openWith": {
		watched: "watch.install(config.ConnConfig)",
		what: "the shared pool, whose configuration every other pool of the server copies: the serving process's " +
			"and each writing operator command's (store.OpenServer: the migrating subcommands through " +
			"openMigratedWithoutBlockSchema, premortem-convert, redeliver-webhooks, lens-kind-add) carry the watch, " +
			"and store.Open's, the seed's and that of the operator commands that write nothing (stored-order, which " +
			"reads in read-only transactions, and the decisions step's --dry-run, which rolls back each transaction " +
			"it opens), carries none",
		bound: callerTransactionBound,
	},
	"internal/dispatch/store.(*Pool).openPoolLocked": {
		watched: "p.pool.Config()",
		what: "the separate pools (Rooms, RoomAppends, Leases, Outbox, the delivery relay's, Compaction, TextTrees, Horizon, " +
			"the two GitHub GraphQL lanes', the health probe's, the transaction observer's) and the listener pool that Listener and Dedicated hijack their " +
			"connections from, each a copy of the shared pool's configuration",
		bound: transactionBound{text: "none", why: callerTransactionBound.why + ". " +
			"The TextTrees pool's display tree retention (store.DropTextTreePartitionsBelow), which runs only in the display tree fill's pass under its lease, never on a request path or at the boot, " +
			"sends two statements the transaction log leaves out as maintenance, each only on a backend whose application_name is store.TextTreeRetentionApplicationName and only as that statement alone (store.textTreeRetentionMaintenance): " +
			"its DETACH PARTITION ... CONCURRENTLY or FINALIZE, a wait of the concurrent index build's kind, each lock wait of which ends at withDetachTimeouts' lock_timeout (14 s), tried again after a pause with no transaction open; " +
			"and its DROP TABLE of one partition table that pg_inherits showed detached while it held the partition key every attach takes, sent alone in its implicit transaction under lock_timeout 1 ms, tried again after a pause, whose commit unlinks the table's files (20.9 s for a 136 GB partition). " +
			"The retention logs each as maintenance, with its length and the DROP's table size. The exemption holds only while that DROP runs after the detach finished, alone in its transaction under that lock timeout, " +
			"and text_trees holds no foreign key (store.TestTextTreesHoldNoForeignKey): a foreign key, another statement in the DROP's transaction, or a DROP of an attached table makes it a long transaction under the 5 s rule again, which the log reports"},
	},
	"internal/dispatch/processes.Register": {
		watched: "pool.Config()",
		what:    "the server process registry's pool, a copy of the shared pool's configuration",
		bound:   transactionBound{text: "none", why: "each heartbeat is one statement under its caller's context; the registry installs no whole-transaction timeout"},
	},
	"internal/dispatch/hnswfreeze.(*Worker).Pass": {
		watched: "w.Pool.Config()",
		what:    "the HNSW freeze's direct connection of each pass (store.HNSWFreezeConnections), a copy of the shared pool's configuration",
		bound: transactionBound{text: "none", why: "every statement is sent with no begin: the try of its work lock, the catalog reads and the session settings around each VACUUM, each watched, " +
			"and the VACUUM (FREEZE, INDEX_CLEANUP OFF, VERBOSE) of one HNSW heap, which PostgreSQL runs outside any transaction block under lock_timeout 30 s with no statement or transaction timeout, for as long as the heap takes. " +
			"The transaction log leaves out that VACUUM alone, on a backend whose application_name is the freeze's (store.hnswFreezeVacuum), as it leaves out autovacuum, a non-goal of the 5 s rule. " +
			"That holds only while the freeze keeps its trigger and its options: it vacuums a heap only once age(relfrozenxid) passes autovacuum_freeze_max_age less Margin, 50,000,000, " +
			"read at each pass (hnswfreeze/freeze.go:28, :153, :183), and passes hourly from a tick at start (:26, :68), and its VACUUM freezes the heap and cleans no index (:255). " +
			"A change that vacuums below that age, cleans indexes or does other work in that statement or session makes it Dispatch's own long transaction under the 5 s rule"},
	},
	"internal/dispatch/store.checkVersions": {
		what:   "the connection of envoy-dispatch versions, configured by store.ConnConfig",
		reason: "a standalone operator command's, which the serving process never opens",
		bound:  operatorTransactionBound,
	},
	"internal/dispatch/store.Connect": {
		what:   "the connection of the operator passes that hold one (merge-window-tail, delivery-audit, census --store)",
		reason: "a standalone operator command's, which the serving process never opens",
		bound:  operatorTransactionBound,
	},
	"cmd/dispatch.readDecisionsCensus": {
		what:   "the decisions census's snapshot of envoy-dispatch census",
		reason: "a standalone operator command's, which the serving process never opens",
		bound:  operatorTransactionBound,
	},
	"internal/pgmigrate.(Locking).watchExec": {
		what:   "the migration runner's lock watch",
		reason: "the migration runner's, which the transaction log leaves out",
		bound:  transactionBound{text: "none", why: "the migration runner is excluded; its watch and holder diagnosis have their own call deadlines, not one whole-transaction bound"},
	},
}

// transactionWay is a way of opening a transaction, the store test function that opens one that
// way, and the bound its whole transaction keeps, or explicitly none and why.
type transactionWay struct {
	opener string
	bound  transactionBound
}

// transactionWays is every way a transaction opens on a connection of the server, each with the
// function of internal/dispatch/store/transaction_watch_test.go that opens one that way in each
// case of the transaction log's tests there, which run every way through each of them
// (transactionWatchCases). The observer's own reads are their own way, which
// TestTheObserversOwnReadsAreBoundedTracedAndNeverObserveThemselves opens on its connection: each
// such connection reads its backend's start once as it connects, before the watch follows it while
// no span threshold is set, and as a candidate of its own while one is
// (store.WithTransactionSpansAfter, TestTheBackendStartReadAtConnectIsASpanOfItsOwn), and an own
// read left open when pgx closes the connection ends only once a read on a replacement connection
// finds that backend gone (TestAFatalObserverConnectionRecoversWithoutPoisoningLaterCoverage).
// A batch's first statement can set a setting for the batch's one transaction alone, as each of the
// Inbox's count slices sets plan_cache_mode (api.inboxCountPlanMode): that is a batch sent with no
// begin, no way of its own.
var transactionWays = map[string]transactionWay{
	"Pool.Begin":   {opener: "beginOnPool", bound: callerTransactionBound},
	"Pool.BeginTx": {opener: "beginTxOnPool", bound: callerTransactionBound},
	"a read-only transaction that may run again (Pool.RunReadOnly)": {opener: "readOnlyOnPool", bound: callerTransactionBound},
	"Pool.BeginHolding":                             {opener: "beginHoldingOnPool", bound: callerTransactionBound},
	"Begin on a connection held from Pool.Acquire":  {opener: "beginOnAcquired", bound: callerTransactionBound},
	"Begin on the rooms pool (Pool.Rooms)":          {opener: "beginOnRooms", bound: callerTransactionBound},
	"Begin on a connection of Pool.Dedicated":       {opener: "beginOnDedicated", bound: callerTransactionBound},
	"a batch that queues begin (the room appends')": {opener: "queueBeginOnRoomAppends", bound: callerTransactionBound},
	"a statement sent with no begin (Pool.Exec)":    {opener: "execAlone", bound: callerTransactionBound},
	"a query sent with no begin (Pool.Query)":       {opener: "queryAlone", bound: callerTransactionBound},
	"a batch sent with no begin (Pool.SendBatch)":   {opener: "sendBatchAlone", bound: callerTransactionBound},
	"a copy sent with no begin (Pool.CopyFrom)":     {opener: "copyAlone", bound: callerTransactionBound},
	"a read at a cut (pool_cut.go, pgx's pool)":     {opener: "execAtACut", bound: callerTransactionBound},
	"a transaction the migration runner opens, left": {
		opener: "beginUnderTheMigrationRunner",
		bound: transactionBound{text: "none", why: "the migration runner is excluded; migrations may take longer than 5 s and bound their own statements; " +
			"each lock wait of a transactional migration and of the runner's own statements is bounded at store.MigrationLockTimeout (500 ms), " +
			"so a request queued behind a migration's lock request waits at most that, then for the migration's hold; the first lock waits " +
			"pgmigrate.FirstLockTimeout (2 s) and a concurrent build pgmigrate.IndexBuildLockTimeout, and neither queues a plain read or write"},
	},
	"a concurrent index build (the search index build's and rebuild's and the meaning-vector index build's), left out": {
		opener: "buildIndexConcurrently",
		bound: transactionBound{text: "none", why: "a concurrent index build is outside the transactions the log covers, as autovacuum and " +
			"the migration runner are: the search index build's and the meaning-vector index build's CREATE INDEX CONCURRENTLY, " +
			"the bm25 compaction's rebuild of a search index with REINDEX INDEX CONCURRENTLY (store.RebuildSearchIndex), " +
			"and their leftovers' DROP INDEX CONCURRENTLY run under withoutTransactionWatch (buildOutlivingContext) and take " +
			"minutes at production's volume, with lock_timeout at pgmigrate.IndexBuildLockTimeout, which bounds each lock wait, " +
			"and statement_timeout and transaction_timeout at 0 (pgmigrate's indexBuildSettings), so nothing bounds the whole build; " +
			"issue-search-widen's CREATE INDEX CONCURRENTLY of issues.search_whole and its leftover's DROP INDEX CONCURRENTLY " +
			"(store.indexSearchWhole) run under withoutTransactionWatch too, with lock_timeout at pgmigrate.IndexBuildLockTimeout " +
			"and no other setting, and the widen refuses while a process of a build that reads the issue spec table serves " +
			"(store.ErrIssueSearchWidenServing); document-search-rebuild's CREATE INDEX CONCURRENTLY of document_search_rebuild's " +
			"GIN and created_at index and their leftovers' DROP INDEX CONCURRENTLY (store.indexDocumentSearchRebuild) run under " +
			"withoutTransactionWatch too, with lock_timeout at pgmigrate.IndexBuildLockTimeout and no other setting"},
	},
	"the transaction observer's own read": {
		opener: "TestTheObserversOwnReadsAreBoundedTracedAndNeverObserveThemselves",
		bound: transactionBound{text: "none", why: "configureObserver sets a 1 s statement_timeout for each of a read's three statements, " +
			"and the backend-start read each own connection makes as it connects (watchedConn.identify) runs under the same setting and " +
			"observerReadTimeout; neither is a bound on a whole transaction or on a backend blocked writing to a stalled client, so a " +
			"closed own connection's open read stays incomplete until a read on a replacement connection finds that backend gone"},
	},
}

// inventoriedTransaction is one transaction of the server program: the way it opens
// (transactionWays) and the bound its whole transaction keeps, or none and why.
type inventoriedTransaction struct {
	way   string
	bound transactionBound
}

// transactions is the inventory of the transactions of the meaning vector work, the embedding
// queue, the task progress beside it, the block index's scope read and window write, the steps
// count, the Inbox's ask-thread reads, the read of stored display trees, the cache replay's ranges,
// the read of a project's repositories, a room load's search for the rows that hold landed guarded
// parts, the event store's boot snapshot, the ClickHouse runner's key and the Legion phase work's
// whole-log read of its session pairs, and two test hooks, keyed by the function that opens each,
// as transactionSources keys a function.
// Each function must be in the server program, its way in transactionWays, and its bound held where
// it names one.
var transactions = map[string]inventoriedTransaction{
	"internal/dispatch/texttrees.(Table).sendSlice": {way: "a batch sent with no begin (Pool.SendBatch)", bound: transactionBound{
		function: "internal/dispatch/texttrees.(Table).readSlice", text: "readKeysBoundStatement",
		why: "each statement of a read of stored display trees (Table.ReadKeys) is a transaction of its own under the 5 s rule: at the present, on a connection marked as holding them (sliceNamesKey), one batch, its whole implicit transaction, of statement_timeout readKeysBound (4 s) set local and the statement, both sent by the names the connection prepared them under (readKeysBoundStatement, readKeysStatement), so nothing of it is parsed and the bound has run before the statement binds and waits for text_trees' lock; the server ends it there and the client waits readKeysDeadline (4.5 s). On a connection not so marked the batch sends nothing, and the read runs in prepareSlice's transaction. At a cut, it is one batch of readKeysBoundSetting and ReadStatement, whose statements the pool sends one at a time, the bound first. It looks up at most readKeysSlice (1,000) keys, and its pages follow its keys, about two a key, not the table's size: on the recipe's fixture with the shared buffers emptied, a statement of 1,000 read 1,963 to 2,028 pages (1.4 s at 0.687 ms a page), where one statement over the largest issue's 2,114 read 3,940 (2.7 s) and the probe's comment list of 2,481 ran 5.5 s cold"}},
	"internal/dispatch/texttrees.(Table).prepareSlice": {way: "a read-only transaction that may run again (Pool.RunReadOnly)", bound: transactionBound{
		function: "internal/dispatch/texttrees.(Table).prepareSlice", text: "readKeysBegin",
		why: "a read of stored display trees on a connection not marked as holding its statements, or whose batch found one gone or a failover cut, is a read-only transaction whose BEGIN carries statement_timeout readKeysBound (4 s) (readKeysBegin), so the bound is in force when PostgreSQL parses the statements it prepares, ReadStatement's parse waiting for text_trees' lock; the server ends it there and the client waits readKeysDeadline (4.5 s). It reads one slice of at most readKeysSlice (1,000) keys by name, as the batch does"}},
	"internal/dispatch/embedqueue.extendClaim": {way: "Pool.Begin", bound: transactionBound{
		function: "internal/dispatch/embedqueue.runBoundTransaction", text: "transactionBoundSetting",
		why: "each renewal statement, of the claimed rows' claims (embeddings_claims, migration 20261217104500) and of the owed rows, is a transaction of its own under the claim statement's bounds (transactionWriteBound), set before the statement is parsed (runBoundTransaction): transaction_timeout transactionBound (4.5 s) set to 0 first, statement_timeout statementBound (3.5 s) and lock_timeout 1 ms, before the client's statementDeadline (5 s). It writes no row of embeddings, so it makes no HNSW insert, which no timer ends: a renewal that rewrote a row holding a vector for its next_attempt_at, a key of embeddings_pending, inserted its unchanged vector into its graphs again, 1,522 pages a row on average through a cold window (1.0 s at 0.687 ms a page), and two such renewals ran 3.8 s and 4.6 s; it takes the claims FOR UPDATE SKIP LOCKED, so it waits for no other transaction's"}},
	"internal/dispatch/embedqueue.claimBound": {way: "Pool.BeginTx", bound: transactionBound{
		function: "internal/dispatch/embedqueue.readBoundOf", text: "StatementTimeoutSetting",
		why: "one statement in a transaction of its own (readWithin) whose BEGIN carries statement_timeout statementBound (3.5 s) (claimBoundRead), in force before the statement is parsed; the server ends it there before the client's statementDeadline (5 s); it walks embeddings_pending from the pending head (embeddings_pending_head, migration 20261217104502), below which the index holds only the entries of rows no longer pending that a vacuum has not removed, and moves the head forward, never past the oldest start of an open transaction that can write embeddings that the read before it found in pg_stat_activity, taking its one row FOR UPDATE SKIP LOCKED, so it waits for no other process's read of the batch; on the recipe's fixture with the shared buffers emptied and the files dropped from the page cache it read 29 pages from storage (at most 36 ms charged at 0.687 ms a page), where from the index's head it read 10,586 (8.2 to 8.4 s) and the bound ended it; a read the bound ends claims nothing that pass"}},
	"internal/dispatch/refs.ScopeSources": {way: "a read-only transaction that may run again (Pool.RunReadOnly)", bound: transactionBound{
		function: "internal/dispatch/refs.ScopeSources", text: "scopeSourcesBegin",
		why: "one read in a read-only transaction of its own whose BEGIN carries statement_timeout scopeSourcesBound (3.5 s), in force before the read is parsed (scopeSourcesBegin); the server ends it there before the client's scopeSourcesDeadline (5 s); each of its arms reads asks and comments through an index of the column that names the document, so its work follows the document's own sources, not the tables' size"}},
	"internal/dispatch/legion.readSessionIssues": {way: "a read-only transaction that may run again (Pool.RunReadOnly)", bound: transactionBound{
		function: "internal/dispatch/legion.readSessionIssues", text: "sessionPairsBegin",
		why: "the whole-log read of the (issue, session) pairs of the Legion phase work (PhaseWorkKeys, which the Legion facts consumer's whole read of a project makes), one read in a read-only transaction of its own whose BEGIN carries statement_timeout sessionPairsBound (3.5 s), in force before the read is parsed (sessionPairsBegin); the server ends it there before the client's sessionPairsDeadline (5 s), and the facts pass it fails runs again legionfacts.PassRetry later. It reads issue_sessions whole in one sequential scan, one row per pair, and no row of events, so its pages follow the log's pairs and not its events: on the recipe's fixture with the shared buffers emptied, its 791,065 pairs on 6,597 pages in 448 to 624 reads, 325 to 444 ms, where main's statement over events read 64,572 pages, 2.8 s. Its narrow shape (PhaseWorkOf) is a query sent with no begin that reads issue_sessions through its primary key, its rows the answer's alone; no timer bounds it"}},
	"internal/dispatch/api.readProjectRepositories": {way: "Pool.BeginTx", bound: transactionBound{
		function: "internal/dispatch/api.readProjectRepositories", text: "ProjectRepositoriesBegin",
		why: "GET /api/v2/access/projects/{key}/repositories, one read-only repeatable-read transaction of two reads, the project's row by its key and then refs.ProjectRepositories, whose BEGIN (refs.ProjectRepositoriesBegin) sets transaction_timeout to 0 and then 4.5 s, which ends the whole transaction whatever holds it, and statement_timeout ProjectRepositoriesBound (3.5 s) for each statement, all in force before the first statement is parsed; the server ends a read there before the client's projectRepositoriesDeadline (4.5 s from the read's start). It reads the project's keys from issues_project_keys and, once the fill of issue_resolved reads done, each other table only at those keys, one array, by an index-only scan of a covering index (migrations 20261217081055 to 20261217081057 and 20261217091456; the links by their primary key), so its pages follow the project's own rows, not the tables' sizes: on the priorities corpus with 10,000 head rows, 8,000 merged pull requests and 12,000 links, 254 pages for the largest project (0.17 s at 0.687 ms a page), its 7,621 issues and some 12,000 pull request and link rows, under custom and generic plans, about 2,500 (1.7 s) for a project ten times that, where the statement that walks each chain and joins each table to issues touched 24,006 for the largest (16.5 s). Until the fill is done it walks each issue's chain, which the bound ends where it runs past"}},
	"internal/dispatch/store.nextMeaningVectorOwnerRepair": {way: "Pool.BeginTx", bound: transactionBound{text: "none",
		why: "statement_timeout 5 s per statement and lock_timeout 1 ms, so each lock is a try (meaningVectorOwnerRepairBounds); it reads the open transactions, again every 20 ms for up to 1 s while a backend of the login shows a transaction lock and no start (meaningVectorOwnerUnreadableStartWait), and picks the next entry FOR UPDATE SKIP LOCKED; the 10 s client deadline of RepairMeaningVectorOwners spans its pass"}},
	"internal/dispatch/store.repairOneMeaningVectorOwner": {way: "a query sent with no begin (Pool.Query)", bound: transactionBound{text: "none",
		why: "one try of the owner's key, pg_try_advisory_lock, which never waits, on the connection the repair holds for its batches"}},
	"internal/dispatch/store.meaningVectorOwnerPartition": {way: "Begin on a connection held from Pool.Acquire", bound: transactionBound{
		function: "internal/dispatch/store.meaningVectorOwnerPartition", text: "meaningVectorOwnerPartitionBounds",
		why: "one statement, a transaction of its own on the connection the repair holds, whose first round trip sets its bounds before the statement is parsed (store.BeginTry): it reads the owner's project and records the project on the queue entry where its partition is not attached, under statement_timeout 5 s and lock_timeout 1 ms, so its take of the entry is a try"}},
	"internal/dispatch/store.repairMeaningVectorOwnerBatch": {way: "Begin on a connection held from Pool.Acquire", bound: transactionBound{
		function: "internal/dispatch/store.repairMeaningVectorOwnerBatch", text: "meaningVectorOwnerRepairBatchBounds",
		why: "transaction_timeout 4.5 s, set to 0 first, ends the whole transaction on the server, statement_timeout 3.5 s each statement and lock_timeout 1 ms each lock; DISPATCH_MEANING_REPAIR_BATCH sets how many copies, each a graph insert pgvector does not interrupt, one batch writes. Its 'delete' phase for an owner whose project is known reads only the attached partitions (meaning_vectors_attached_projects, migration 20261216010614). Accepted: for an owner that is gone it reads every partition of meaning_vectors, the default one among them, since that owner's stale copies can sit in any, in this one short transaction, which can refuse one partition attach's NOWAIT, not every attach"}},
	"internal/dispatch/store.observeMeaningVectorOwnerRepairs": {way: "Pool.BeginTx", bound: transactionBound{text: "none",
		why: "the same per-statement bounds as the repair's pick (meaningVectorOwnerRepairBounds); one skip-locked update"}},
	"internal/dispatch/store.(*Store).attachMeaningVectorPartition": {way: "Pool.Begin", bound: transactionBound{
		function: "internal/dispatch/store.attachMeaningVectorPartitionInTx", text: "set local transaction_timeout = ",
		why: "transaction_timeout 4.5 s (meaningVectorsAttachTransactionBound) ends the whole transaction on the server and idle_in_transaction_session_timeout 500 ms ends it where the client stops between statements, set by its first statement; inside them statement_timeout on each statement, 100 ms on each of the six before the move, 1.9 s on the move of the project's rows out of the default partition and 1.9 s on ATTACH's scan of it; its locks are tries (NOWAIT, then lock_timeout 1 ms); no timeout ends a commit whose flush the storage holds"}},
	"internal/dispatch/store.(*Store).drainMeaningVectorsDefault": {way: "a query sent with no begin (Pool.Query)", bound: transactionBound{
		function: "internal/dispatch/store.(*Store).drainMeaningVectorsDefault", text: "set_config('statement_timeout', '3500', true)",
		why: "one read of the default partition's size (pg_relation_size), its whole implicit transaction, under statement_timeout 3.5 s and lock_timeout 1 ms set in the statement, so its share lock of the partition is a try; it reads the file's size and no row"}},
	"internal/dispatch/store.(*Store).markMeaningVectorsDefaultWalk": {way: "Pool.Begin", bound: transactionBound{
		function: "internal/dispatch/store.(*Store).markMeaningVectorsDefaultWalk", text: "meaningVectorsDefaultMarkBounds",
		why: "transaction_timeout 2.1 s, set to 0 first, ends the whole transaction on the server; it takes the default partition SHARE UPDATE EXCLUSIVE under lock_timeout 2 s, past production's 1 s deadlock_timeout so PostgreSQL cancels a routine autovacuum holding the partition, a wait no read or write queues behind since that lock conflicts with neither, then SHARE NOWAIT, so no write whose plan keeps the partition (an UPDATE or DELETE of meaning_vectors not pruned from it) queues behind a waiting SHARE request, and reads one value of meaning_vectors_default_writes (migration 20261218031417); the drain tries it at most meaningVectorsDefaultMarkTries (3) times, each outside any other transaction, a refused SHARE NOWAIT a failed try"}},
	"internal/dispatch/store.(*Store).queueMeaningVectorsDefaultOwners": {way: "Pool.Begin", bound: transactionBound{
		function: "internal/dispatch/store.(*Store).queueMeaningVectorsDefaultOwners", text: "meaningVectorsDefaultDrainBounds",
		why: "transaction_timeout 4.5 s, set to 0 first, ends the whole transaction on the server, statement_timeout 3.5 s each statement and lock_timeout 1 ms; one statement reads at most meaningVectorsDefaultDrainRows (1,000) rows of the default partition by its primary key from where the walk stands, each heap page on its own at worst (0.69 s cold at 0.687 ms a page), and queues an owner repair for each distinct owner among them, so its pages follow its rows and not the partition's size"}},
	"internal/dispatch/store.(*Store).truncateMeaningVectorsDefault": {way: "Pool.Begin", bound: transactionBound{
		function: "internal/dispatch/store.(*Store).truncateMeaningVectorsDefault", text: "meaningVectorsDefaultDrainBounds",
		why: "transaction_timeout 4.5 s, set to 0 first, ends the whole transaction on the server, statement_timeout 3.5 s each statement and lock_timeout 1 ms; it takes the default partition ACCESS EXCLUSIVE NOWAIT, reads one value of meaning_vectors_default_writes and truncates the partition, which unlinks its files and reads no row whatever their size"}},
	"internal/dispatch/embedqueue.commitEmbeddings": {way: "Pool.Begin", bound: transactionBound{
		function: "internal/dispatch/embedqueue.runBoundTransaction", text: "writeBoundSetting",
		why: "each statement is a transaction of its own (runBoundTransaction), under statement_timeout statementBound (3.5 s), which its one row's HNSW inserts can run past, and lock_timeout 1 ms, set before the statement is parsed. Accepted: its vector trigger's delete for a source whose owner is gone and whose row names no project (meaning_vectors_sync, migration 20261216010614) names no partition, so it reads every partition of meaning_vectors, the default one among them, in this one short transaction, which can refuse one partition attach's NOWAIT, not every attach; no other write of a project with no partition of its own touches the default partition"}},
	"internal/dispatch/embedqueue.claimSome": {way: "Pool.Begin", bound: transactionBound{
		function: "internal/dispatch/embedqueue.runBoundTransaction", text: "transactionBoundSetting",
		why: "the claim statement is a transaction of its own (runBoundTransaction), its bounds set before the statement is parsed: transaction_timeout transactionBound (4.5 s), set to 0 first, ends it on the server, commit included, before the client's statementDeadline (5 s), so a session default's timer does not run on past the client; inside it statement_timeout statementBound (3.5 s) and lock_timeout 1 ms. It reads embeddings_pending from the batch's first row (claimEnd.pendingFrom), not through the dead entries below it. It writes no claimed row of embeddings: each claim is a row of embeddings_claims (migration 20261217104500), so a claim makes no HNSW insert, which no timer ends. A claim that moved a pending row's next_attempt_at, a key of embeddings_pending, inserted the vector of an earlier text the row held into its graphs again: on the recipe's fixture with the shared buffers emptied and the files dropped from the page cache, 12,654 to 13,547 pages for one such row (11.1 to 12.4 s at 0.687 ms a page), and in the failover window one claim held its row 5,842 ms; the claim statement over a batch of 96 rows, 15 of them holding such a vector, right after its batch's read, reads 10 to 43 pages (25 to 74 ms). Its settle clears vectors, which the meaning vector clear trigger follows under the owner key the statement tries (store.MeaningVectorOwnerTry)"}},
	"internal/dispatch/embedqueue.writeOwed": {way: "Pool.Begin", bound: transactionBound{
		function: "internal/dispatch/embedqueue.runBoundTransaction", text: "owedWriteBoundSetting",
		why: "each owed write is a transaction of its own (runBoundTransaction) under the claim statement's bounds with the meaning copy left to the owner repair (owedWriteBound), set before the statement is parsed: transaction_timeout 4.5 s set to 0 first, statement_timeout 3.5 s and lock_timeout 1 ms, the client's deadline 5 s, and dispatch.meaning_vectors_copy 'repair' (migration 20261217104501), so the vector trigger queues the owner repair in place of the copy into the issue's project's partition graph, which the maintenance pass writes after the commit (21.0 to 60.0 s later under the real one-minute sweep). It writes one issue's row with its vector, whose two HNSW inserts (embeddings_cosine and embeddings_cosine_issue) no timer ends, so they are its floor: on the recipe's fixture with the shared buffers emptied and the files dropped from the page cache, 2,285 to 2,470 pages (3.2 to 3.5 s at 0.687 ms a page), 1,664 to 2,276 (1.6 to 3.0 s) during the cache replay that follows a restart and 1,073 to 2,554 (0.8 to 1.8 s) once it ended; with the copy's third insert the probe's owed writes ran 5.0 to 6.05 s. The sync takes the owner key the statement tries (store.MeaningVectorOwnerTry)"}},
	"internal/dispatch/embedqueue.retryPending": {way: "Pool.Begin", bound: transactionBound{
		function: "internal/dispatch/embedqueue.runBoundTransaction", text: "writeBoundSetting",
		why: "each of its two statements is a transaction of its own under the server's bound on a write (runBounded, runBoundTransaction), set before the statement is parsed: statement_timeout statementBound (3.5 s) and lock_timeout 1 ms, before the client's statementDeadline (5 s). The retry of the rows that do not die writes their claims alone (retryClaimStatement, embeddings_claims), no row of embeddings. The death (deadStatement) writes only rows still pending, and clears the vector of an earlier text each may hold, so its rows' new versions enter no HNSW index: on the recipe's fixture with the shared buffers emptied and the files dropped from the page cache, the death of one row holding such a vector read 33 to 447 pages (43 to 582 ms at 0.687 ms a page), and of 15 in one statement 191 (275 ms). Accepted, as for commitEmbeddings: the clear's sync, for a source whose owner is gone and whose row names no project, reads every partition of meaning_vectors, the default one among them, in this one short transaction, which can refuse one partition attach's NOWAIT; the clear takes the row's owner key, tried in the statement (store.MeaningVectorOwnerTry)"}},
	"internal/dispatch/embedqueue.(coverStatement).apply": {way: "Pool.Begin", bound: transactionBound{
		function: "internal/dispatch/embedqueue.runBoundTransaction", text: "transactionBoundSetting",
		why: "a change that keeps vectors (repairStaleIssues) is a transaction of its own (runBoundTransaction) under the claim statement's bounds (transactionWriteBound), set before the statement is parsed: transaction_timeout 4.5 s set to 0 first, statement_timeout 3.5 s and lock_timeout 1 ms, the client's deadline 5 s. It changes at most one row holding a vector (changeEnd, retainedVectorChange), whose HNSW inserts no timer ends, so they are its floor"}},
	"internal/dispatch/store.(*Store).FillMeaningVectorsBatch": {way: "a batch sent with no begin (Pool.SendBatch)", bound: transactionBound{
		function: "internal/dispatch/store.(*Store).FillMeaningVectorsBatch", text: "meaningVectorsFillBounds",
		why: "the batch's statement is its whole implicit transaction, under statement_timeout MeaningVectorsFillStatementBound (3.5 s) and lock_timeout 1 ms"}},
	"internal/dispatch/store.(*Store).MeaningVectorsFillDone": {way: "a query sent with no begin (Pool.Query)", bound: transactionBound{text: "none",
		why: "one read of a one-row table by its key"}},
	"internal/dispatch/store.(*Store).EnsureMeaningVectorPartitions": {way: "a query sent with no begin (Pool.Query)", bound: transactionBound{text: "none",
		why: "one catalog read"}},
	"internal/dispatch/store.(*Store).BuildMeaningVectorIndexes": {way: "a query sent with no begin (Pool.Query)", bound: transactionBound{text: "none",
		why: "the pending read reads catalogs and the default partition's planner estimate, taking no lock of it; the build session's reads have PinSession's lock_timeout; the graph build is the concurrent index build's way"}},
	"internal/dispatch/store.(*Store).fillEmbeddingProjectKeysBatch": {way: "Pool.Begin", bound: transactionBound{
		function: "internal/dispatch/store.(*Store).fillEmbeddingProjectKeysBatch", text: "embeddingProjectKeyFillBounds",
		why: "transaction_timeout 4.5 s (embeddingProjectKeyFillTransactionBound) ends the whole transaction on the server and idle_in_transaction_session_timeout 500 ms ends it where the client stops between its statements; inside them statement_timeout MeaningVectorsFillStatementBound (3.5 s) on each of its two statements, the cursor's read of one row by its key and the batch, which the next batch halves past; lock_timeout 1 ms, and each meaning vector owner key a try of the batch statement; no timeout ends a commit whose flush the storage holds"}},
	"internal/dispatch/docs.(*Service).runTaskProgressTransaction": {way: "Pool.BeginTx", bound: transactionBound{
		function: "internal/dispatch/docs.(taskProgressBounds).beginQuery", text: "set local transaction_timeout = ",
		why: "transaction_timeout 4 s ends the whole transaction's work on the server; the client deadline, 250 ms later (taskProgressClientMargin), ends a commit whose flush no timeout ends; lock_timeout 1 ms makes each lock a try"}},
	"internal/dispatch/docs.(*Service).SeedStoredVersionForTest": {way: "Pool.Begin", bound: transactionBound{text: "none",
		why: "a test hook's, mounted only under Deps.TestHooksEnabled, which no deployment sets; its waits are a test's"}},
	"internal/dispatch/api.(*server).writeBlockCut": {way: "Pool.Begin", bound: transactionBound{text: "none",
		why: "a test hook's, mounted only under Deps.TestHooksEnabled, which no deployment sets; its waits are a test's"}},
	"internal/dispatch/docs.(*Service).windowTransactionOnce": {way: "Pool.BeginHolding", bound: transactionBound{
		function: "internal/dispatch/docs.(*Service).windowTransactionOnce", text: "windowBounds",
		why: "the block index's window write: its first statement (windowBounds) sets transaction_timeout windowTransactionTimeout (4.5 s), 0 first, which ends the whole transaction on the server, commit and a client stall included, and statement_timeout windowStatementTimeout (3.5 s) on each statement, before the client's windowClientDeadline (5 s from the begin); the owner's lock is waited for before the begin, in tries of their own, within windowWorkTimeout (3.5 s). Neither timer ends the HNSW inserts of the one row holding a vector a prewrite rewrites (refs.WindowStatementRows), which pgvector does not interrupt, so they are its floor"}},
	"internal/dispatch/docs.countDecisionStepOwed": {way: "Pool.BeginTx", bound: transactionBound{
		function: "internal/dispatch/docs.countDecisionStepOwed", text: "decisionCountBegin",
		why: "the decisions step's count, one read-only transaction of two whole-table reads: transaction_timeout decisionCountTransactionTimeout (4.5 s), set to 0 first, and statement_timeout decisionCountStatementTimeout (3.5 s) on each read, armed by its begin query, 500 ms before the client's 5 s deadline; a count they end counts nothing and the next tick counts again"}},
	"internal/dispatch/api.(*server).loadAskThreads": {way: "a query sent with no begin (Pool.Query)", bound: transactionBound{text: "none",
		why: "the replies, the rewordings and the followers of an issue's asks, each a statement of its own, its whole implicit transaction, over at most askThreadSlice asks, so a statement's reads follow its slice and not the page; no timer bounds one"}},
	"internal/dispatch/api.(*server).readInboxAskThreadParts": {way: "a read-only transaction that may run again (Pool.RunReadOnly)", bound: transactionBound{text: "none",
		why: "the threads of the Inbox's asks, read once the list's transaction has committed: for each slice of at most askThreadSlice asks, one read-only transaction that reads which of them the caller may see and then the replies, the rewordings, the followers and the reach of those, so a transaction's reads follow its slice and not the Inbox; no timer bounds one"}},
	"internal/dispatch/api.scanAskReaches": {way: "a query sent with no begin (Pool.Query)", bound: transactionBound{text: "none",
		why: "the claimant and the route of the asks, one statement for each slice of askThreadSlice asks (scanAskReachSlice), its whole implicit transaction on the pool and a statement of its slice's transaction in the Inbox's thread reads (readInboxAskThreadParts); no timer bounds one"}},
	"internal/dispatch/store.(*cacheReplay).loadRange": {way: "a batch sent with no begin (Pool.SendBatch)", bound: transactionBound{
		function: "internal/dispatch/store.(*cacheReplay).loadRange", text: "cacheReplayBounds",
		why: "the cache replay's one range, its whole implicit transaction: its first statement sets statement_timeout cacheReplayStatementBound (2 s), which ends pg_prewarm's read of at most cacheReplayRangeBlocks (1,024) blocks on the server, and lock_timeout 1 ms, so a relation a migration holds is given up rather than waited for"}},
	"internal/dispatch/docs.(*PgVersioned).restatingRows": {way: "a query sent with no begin (Pool.Query)", bound: transactionBound{text: "none",
		why: "a room load's search for the rows that hold guarded parts its kept state holds already (moveHeldGuardsLater): one listing of the markers that overlap those parts, by the document's key, then each stored row past the first they name in a statement of its own, its whole implicit transaction, one row by key; the move that follows checks each row again under the room's lock; no timer bounds one"}},
	"cmd/dispatch.readProjectVisibilities": {way: "Pool.BeginTx", bound: transactionBound{
		function: "cmd/dispatch.readProjectVisibilities", text: "projectVisibilitiesBegin",
		why: "the boot snapshot of each project's visibility that the event store's runner stores (telemetry.Run), one repeatable-read, read-only transaction of one read: its begin query sets transaction_timeout projectVisibilitiesTransactionTimeout (4.5 s), 0 first, statement_timeout 3.5 s and lock_timeout 1 ms before the read is parsed, so a table a migration holds refuses it, and the client's deadline is 5 s. It reads each project's newest visibility event by an index-only scan of events_project_visibility (migration 20261220003939), a few index pages a project and none of the log's other events, and each project's issues through their indexes and heap, at most the heap of issues, 3,962 pages on the corpus of production's counts (2.72 s at 0.687 ms a page). A read they end stores no snapshot, and the runner reads again after its retry pause"}},
	"internal/dispatch/store.(*Store).WithClickHouseMigrationKey": {way: "a query sent with no begin (Pool.Query)", bound: transactionBound{text: "none",
		why: "the ClickHouse runner's session key (clickHouseMigrationLockKey) on a connection of the shared pool: each try is one pg_try_advisory_lock with no transaction open between tries (pollSessionKey), and the key is freed by duty.FreeSessionLockThenReset. While the key is held the runner sends its statements to ClickHouse over HTTP (telemetry.Client), which opens no connection to Postgres, and none on this connection, so no transaction is open on it; every other taker of the key only tries it, so no transaction waits for it"}},
}

// transactionWatchCases is each case of the transaction log's tests: each test of
// internal/dispatch/store/transaction_watch_test.go that runs every way of transactionWays, and the
// cases of the observation contract beside them, in that file and in transaction_observer_test.go.
var transactionWatchCases = []string{
	"TestATransactionOpenPast5sThenCommittedLogsItsLineAndItsEnd",
	"TestATransactionOpenPast5sThenRolledBackLogsItsLineAndItsEnd",
	"TestATransactionThatEndsWithin5sLogsNothing",
	"TestATransactionStillOpenPast6sHasItsLineInTheLogBeforeItEnds",
	"TestATransactionOpenPast16sLogsALineEach5sUnderOneID",
	"TestAnUnreadImplicitResponseDoesNotBecomeALongTransaction",
	"TestABatchThatCommitsAndGoesOnLogsEachTransactionApart",
	"TestATransactionWhoseConnectionClosesLogsItsEndClosed",
	"TestATransactionWhoseStatementsShareOneMessageLogsEachTransactionApart",
	"TestAnUnreadResponseThatEndsBeforeTheLookBefore5sLogsNothing",
	"TestAnUnreadResponseThatEndsWhileTheObserverIsHeldIsSettledByStateChange",
	"TestTheObserverLooksBeforeAndAfterTheThreshold",
	"TestALateLookUsesItsEvidenceTimesNotItsDeadline",
	"TestAnEndBetweenTheThresholdLooksRemainsUnresolved",
	"TestAnIdleBackendsStateChangeSettlesAStraddleShort",
	"TestAnIdleBackendsStateChangePast5sLeavesTheStraddleUnresolved",
	"TestAnotherBackendsStateChangeDoesNotSettleAStraddle",
	"TestAnUnsettledReadIsIncompleteOnlyWhereItsBackendMayHoldA5sTransaction",
	"TestAPipelinedBeginGetsNoLaterBoundThanItsOwnSend",
	"TestAConnectionWithNoObservedIdleAnswerGetsNoClientBound",
	"TestAMismatchedBackendGetsNoClientBound",
	"TestTheObserverBatchesDueCandidatesWithinItsReadRate",
	"TestAFailedObservationIsACoverageRecordAndNeverAPass",
	"TestTheObserversOwnReadsAreBoundedTracedAndNeverObserveThemselves",
	"TestARetiredOwnReadFinishesOnlyWhenItsBackendIdentityIsGone",
	"TestAnOwnReadErrorDoesNotProveItsBackendEnded",
	"TestAFatalObserverConnectionRecoversWithoutPoisoningLaterCoverage",
	"TestTheObserverReadsItsOwnLoginsBackendsWithoutAStatisticsGrant",
	"TestTheServerStoreWritesItsLifecycleAndShortWorkPasses",
}

// transactionTests are the store's test files that declare transactionWays' openers and
// transactionWatchCases.
var transactionTests = []string{"internal/dispatch/store/transaction_watch_test.go", "internal/dispatch/store/transaction_observer_test.go"}

// concurrentIndexSender is one entry of concurrentIndexSenders: a function of Dispatch's server
// program, outside the migration runner's package, that sends a CREATE INDEX CONCURRENTLY, a DROP
// INDEX CONCURRENTLY or a REINDEX INDEX CONCURRENTLY.
type concurrentIndexSender struct {
	// what names what it builds or drops.
	what string
	// markedBy is the function whose body holds marked, the text that puts withoutTransactionWatch's
	// mark on the context the statements are sent on: the sender itself, or the function it sends
	// through or runs under.
	markedBy, marked string
}

// concurrentIndexSenders is every function of the server program, outside internal/pgmigrate,
// whose body sends a concurrent index statement (sendsConcurrentIndex), keyed as
// transactionSources keys a function: the senders of the way "a concurrent index build", left out,
// and the migration runner's. The migration runner's own package sends for its callers, so its
// callers are listed rather than it.
var concurrentIndexSenders = map[string]concurrentIndexSender{
	"internal/dispatch/store.(*Store).buildSearchIndexes": {
		what:     "the search index build's indexes on search_items and their INVALID leftovers",
		markedBy: "internal/dispatch/store.(*Store).buildOutlivingContext", marked: "exec(unwatched,",
	},
	"internal/dispatch/store.(*Store).createMeaningVectorIndex": {
		what:     "the meaning-vector index build's owner seek index and graph on each project's partition and their INVALID leftovers",
		markedBy: "internal/dispatch/store.(*Store).buildOutlivingContext", marked: "exec(unwatched,",
	},
	"internal/dispatch/store.(*Store).indexSearchWhole": {
		what:     "issue-search-widen's GIN on issues.search_whole and its INVALID leftover",
		markedBy: "internal/dispatch/store.(*Store).indexSearchWhole", marked: "withoutTransactionWatch(ctx)",
	},
	"internal/dispatch/store.(*Store).indexDocumentSearchRebuild": {
		what:     "document-search-rebuild's GIN and created_at index on document_search_rebuild and their INVALID leftovers",
		markedBy: "internal/dispatch/store.(*Store).indexDocumentSearchRebuild", marked: "withoutTransactionWatch(ctx)",
	},
	"internal/dispatch/store.(*Store).rebuildSearchIndex": {
		what:     "the bm25 compaction's concurrent rebuild of a search index (REINDEX INDEX CONCURRENTLY) and the INVALID copies a cut-off rebuild left",
		markedBy: "internal/dispatch/store.(*Store).buildOutlivingContext", marked: "exec(unwatched,",
	},
	"internal/dispatch/store.fixtureBuildIndexConcurrently": {
		what:     "the transaction fixture's index, which POST /api/v1/transactions/_test/fixture builds under the test hooks",
		markedBy: "internal/dispatch/store.fixtureBuildIndexConcurrently", marked: "withoutTransactionWatch(ctx)",
	},
}

// transactionBound records a bound on a whole transaction, not just a statement or a lock wait.
// text is either the source text that installs the bound or the literal "none". A bound names
// the function that holds that text. Every entry explains why it bounds the whole transaction,
// including its limits, or why no whole-transaction bound is installed.
type transactionBound struct {
	function, text, why string
}

// callerTransactionBound applies to connections and opening ways with no common whole-transaction
// deadline: path-specific work budgets do not bound every transaction that can run on them.
var callerTransactionBound = transactionBound{
	text: "none",
	why: "each caller bounds its own statements or context, some above 5 s (embedqueue.CoverageStatementTimeout); " +
		"no common whole-transaction timeout is installed",
}

var operatorTransactionBound = transactionBound{
	text: "none",
	why:  "a standalone operator command's connection, never opened by the serving process; its caller chooses its deadlines",
}

// serverProgram is what the inventory reads of each non-test Go file of Dispatch's server program
// (go list -deps ./cmd/dispatch), keyed as transactionSources keys a function (fileFunctions).
type serverProgram struct {
	// functions is the source text of every function.
	functions map[string][]string
	// opening is the source text of each function that opens a connection to Postgres.
	opening map[string][]string
	// concurrent is the source text of each function, outside internal/pgmigrate, that sends a
	// concurrent index statement (sendsConcurrentIndex).
	concurrent map[string][]string
}

// readServerProgram reads the server program's non-test Go files (serverProgram).
func readServerProgram(t *testing.T) serverProgram {
	t.Helper()
	form := `{{with .Module}}{{if and .Main (eq .Path "` + envoyModule + `")}}{{$.ImportPath}}{{"\t"}}{{$.Dir}}{{range $.GoFiles}}{{"\t"}}{{.}}{{end}}{{"\n"}}{{end}}{{end}}`
	// Under Bazel envoyRoot is the runfiles copy, whose files are links, and go:embed refuses a
	// link, so go list runs in the checkout's copy (testcheckout.Path), as runGoList does.
	dir, err := testcheckout.Path(envoyRoot)
	if err != nil {
		t.Fatalf("find the checkout's copy of %s: %v", envoyRoot, err)
	}
	list := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", form, "./cmd/dispatch")
	list.Dir = dir
	out, err := list.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("go list -deps ./cmd/dispatch: %v\n%s", err, exit.Stderr)
		}
		t.Fatalf("go list -deps ./cmd/dispatch: %v", err)
	}
	program := serverProgram{functions: map[string][]string{}, opening: map[string][]string{}, concurrent: map[string][]string{}}
	for line := range strings.Lines(string(out)) {
		fields := strings.Split(strings.TrimRight(line, "\n"), "\t")
		if len(fields) < 2 {
			continue
		}
		pkg := strings.TrimPrefix(strings.TrimPrefix(fields[0], envoyModule), "/")
		for _, name := range fields[2:] {
			file, err := fileFunctions(filepath.Join(fields[1], name), pkg)
			if err != nil {
				t.Fatal(err)
			}
			for key, body := range file.functions {
				program.functions[key] = append(program.functions[key], body)
			}
			for key, body := range file.opening {
				program.opening[key] = append(program.opening[key], body)
			}
			if pkg == "internal/pgmigrate" {
				continue
			}
			for key, body := range file.concurrent {
				program.concurrent[key] = append(program.concurrent[key], body)
			}
		}
	}
	return program
}

// Every connection Dispatch's server opens is in the inventory of the transaction log, the log of
// each transaction open longer than 5 s (transactionSources): each function of the server program
// whose body opens a pool or a connection of its own is listed, and each listed one opens one. A
// listed source the log covers holds the text that gives its connections the transaction watch;
// one it leaves out says why. Each way a transaction opens is opened by a function of the store's
// transaction log tests, and each case
// of those tests is there (transactionWays, transactionWatchCases). Each source and each way also
// states its whole-transaction bound, or none with why. A missing entry or bound text no longer
// held by its function fails; none does not fail. A pool or a connection added without an entry
// fails here, naming its function, and so does an entry whose function no longer opens one or no
// longer holds the watch. So does a function that sends a CREATE INDEX CONCURRENTLY or a DROP
// INDEX CONCURRENTLY and is not in concurrentIndexSenders with the text that marks its statements
// withoutTransactionWatch (concurrentIndexFaults).
func TestEveryConnectionTheDispatchServerOpensIsInTheTransactionInventory(t *testing.T) {
	t.Parallel()
	program := readServerProgram(t)
	found := program.opening
	var faults []string
	for key, bodies := range found {
		source, listed := transactionSources[key]
		switch {
		case !listed:
			faults = append(faults, fmt.Sprintf("%s opens a connection to Postgres and is not in transactionSources: name what it opens, and the text that gives it the transaction watch or why the transaction log leaves it out", key))
		case source.watched == "" && source.reason == "":
			faults = append(faults, fmt.Sprintf("%s names neither the text that gives its connections the transaction watch nor why the transaction log leaves them out", key))
		case source.watched != "" && !slices.ContainsFunc(bodies, func(body string) bool { return strings.Contains(body, source.watched) }):
			faults = append(faults, fmt.Sprintf("%s (%s) does not hold %q, which gives its connections the transaction watch", key, source.what, source.watched))
		}
	}
	for key, source := range transactionSources {
		if _, ok := found[key]; !ok {
			faults = append(faults, fmt.Sprintf("%s is in transactionSources and opens no connection to Postgres in the server program: remove it", key))
		}
		if fault := boundFault(program, source.bound); fault != "" {
			faults = append(faults, fmt.Sprintf("source %s: %s", key, fault))
		}
	}
	declared := map[string]bool{}
	for _, file := range transactionTests {
		functions, err := declaredFunctions(filepath.Join(envoyRoot, file))
		if err != nil {
			faults = append(faults, fmt.Sprintf("no store test opens a transaction each way the transaction log covers: %v", err))
		}
		for name := range functions {
			declared[name] = true
		}
	}
	for way, entry := range transactionWays {
		if !declared[entry.opener] {
			faults = append(faults, fmt.Sprintf("the way %q names %s, which no file of %v declares", way, entry.opener, transactionTests))
		}
		if fault := boundFault(program, entry.bound); fault != "" {
			faults = append(faults, fmt.Sprintf("way %q: %s", way, fault))
		}
	}
	for function, transaction := range transactions {
		if _, ok := program.functions[function]; !ok {
			faults = append(faults, fmt.Sprintf("transaction %s: no function of the server program has that name", function))
		}
		if _, ok := transactionWays[transaction.way]; !ok {
			faults = append(faults, fmt.Sprintf("transaction %s opens by %q, which transactionWays does not list", function, transaction.way))
		}
		if fault := boundFault(program, transaction.bound); fault != "" {
			faults = append(faults, fmt.Sprintf("transaction %s: %s", function, fault))
		}
	}
	for _, test := range transactionWatchCases {
		if !declared[test] {
			faults = append(faults, fmt.Sprintf("no file of %v declares %s", transactionTests, test))
		}
	}
	faults = append(faults, concurrentIndexFaults(program, concurrentIndexSenders)...)
	if len(faults) > 0 {
		slices.Sort(faults)
		t.Fatalf("%d faults in the inventory of the transaction log:\n\t%s", len(faults), strings.Join(faults, "\n\t"))
	}
}

// boundFault checks that an inventory entry states its whole-transaction bound or explicitly
// says none, explains it, and still holds the source text it credits. It does not require a
// bound, or impose a 5 s condition.
func boundFault(program serverProgram, bound transactionBound) string {
	switch {
	case bound.text == "":
		return "has no whole-transaction bound entry: name its function and text, or none with why"
	case bound.why == "":
		return "does not explain its whole-transaction bound or why it has none"
	case bound.text == "none":
		if bound.function != "" {
			return "names a bound function but says its whole-transaction bound is none"
		}
	case bound.function == "":
		return fmt.Sprintf("names bound text %q without its function", bound.text)
	case !slices.ContainsFunc(program.functions[bound.function], func(body string) bool { return strings.Contains(body, bound.text) }):
		return fmt.Sprintf("%s does not hold %q, the whole-transaction bound it names", bound.function, bound.text)
	}
	return ""
}

func TestTransactionInventoryChecksBoundEntries(t *testing.T) {
	t.Parallel()
	program := serverProgram{functions: map[string][]string{"install": {"set whole_transaction_budget"}}}
	for _, row := range []struct {
		name  string
		bound transactionBound
		fault bool
	}{
		{name: "missing", fault: true},
		{name: "none with why", bound: transactionBound{text: "none", why: "no common whole-transaction deadline"}},
		{name: "none without why", bound: transactionBound{text: "none"}, fault: true},
		{name: "none with a function", bound: transactionBound{function: "install", text: "none", why: "contradictory"}, fault: true},
		{name: "installed bound", bound: transactionBound{function: "install", text: "set whole_transaction_budget", why: "bounds the whole transaction"}},
		{name: "missing bound function", bound: transactionBound{text: "set whole_transaction_budget", why: "bounds the whole transaction"}, fault: true},
		{name: "removed bound text", bound: transactionBound{function: "install", text: "removed budget", why: "bounds the whole transaction"}, fault: true},
		{name: "removed bound function", bound: transactionBound{function: "removed", text: "set whole_transaction_budget", why: "bounds the whole transaction"}, fault: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if fault := boundFault(program, row.bound); (fault != "") != row.fault {
				t.Errorf("boundFault(%+v) = %q, want fault %t", row.bound, fault, row.fault)
			}
		})
	}
}

// concurrentIndexFaults is each fault of senders against program: a function that sends a
// concurrent index statement and is not listed, a listed function that sends none, and a listed
// mark its function no longer holds.
func concurrentIndexFaults(program serverProgram, senders map[string]concurrentIndexSender) []string {
	var faults []string
	for key := range program.concurrent {
		if _, listed := senders[key]; !listed {
			faults = append(faults, fmt.Sprintf("%s sends a CREATE INDEX CONCURRENTLY, a DROP INDEX CONCURRENTLY or a REINDEX INDEX CONCURRENTLY and is not in concurrentIndexSenders: name what it builds and the text that marks its statements withoutTransactionWatch", key))
		}
	}
	for key, sender := range senders {
		if _, ok := program.concurrent[key]; !ok {
			faults = append(faults, fmt.Sprintf("%s is in concurrentIndexSenders and sends no concurrent index statement in the server program: remove it", key))
		}
		if !slices.ContainsFunc(program.functions[sender.markedBy], func(body string) bool { return strings.Contains(body, sender.marked) }) {
			faults = append(faults, fmt.Sprintf("%s (%s): %s does not hold %q, which marks its statements withoutTransactionWatch", key, sender.what, sender.markedBy, sender.marked))
		}
	}
	return faults
}

// The inventory names each sender of a concurrent index statement that concurrentIndexSenders
// leaves out, in a file of the test's own with one sender listed under its mark: a function that
// sends a CREATE INDEX CONCURRENTLY by its literal, one that sends a DROP INDEX CONCURRENTLY that a
// constant holds across lines, and one that builds through the migration runner are each named,
// and neither the listed sender nor a function that only returns such a statement is.
func TestTheInventoryNamesEveryUnlistedConcurrentIndexSender(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "senders.go")
	source := "package store\n\n" +
		"const dropLeftover = `DROP INDEX\n\tCONCURRENTLY IF EXISTS leftover`\n\n" +
		"func literal(ctx context.Context, p *Pool) { p.Exec(ctx, \"create index concurrently built on t (a)\") }\n" +
		"func constant(ctx context.Context, p *Pool) { p.Exec(ctx, dropLeftover) }\n" +
		"func runner(ctx context.Context, l pgmigrate.Locking) { l.ExecIndexBuildOutlivingCancel(ctx, nil, pgmigrate.IndexBuild{}, nil, nil) }\n" +
		"func listed(ctx context.Context, p *Pool) { p.Exec(withoutTransactionWatch(ctx), \"CREATE UNIQUE INDEX CONCURRENTLY listed ON t (a)\") }\n" +
		"func printed() string { return \"create index concurrently shown on t (a)\" }\n"
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := fileFunctions(path, "internal/dispatch/store")
	if err != nil {
		t.Fatal(err)
	}
	program := serverProgram{functions: map[string][]string{}, concurrent: map[string][]string{}}
	for key, body := range file.functions {
		program.functions[key] = []string{body}
	}
	for key, body := range file.concurrent {
		program.concurrent[key] = []string{body}
	}
	listed := map[string]concurrentIndexSender{"internal/dispatch/store.listed": {
		what: "a listed build", markedBy: "internal/dispatch/store.listed", marked: "withoutTransactionWatch(ctx)",
	}}
	faults := strings.Join(concurrentIndexFaults(program, listed), "\n")
	for _, sender := range []string{"literal", "constant", "runner"} {
		if !strings.Contains(faults, "internal/dispatch/store."+sender+" sends") {
			t.Errorf("concurrentIndexFaults does not name the unlisted sender %s:\n%s", sender, faults)
		}
	}
	for _, other := range []string{"listed", "printed"} {
		if strings.Contains(faults, "internal/dispatch/store."+other+" ") {
			t.Errorf("concurrentIndexFaults names %s, which is listed under its mark or sends nothing:\n%s", other, faults)
		}
	}
}

// connectionConstructors names, by the import path of their package, the functions that open a
// connection to Postgres.
var connectionConstructors = map[string][]string{
	"github.com/jackc/pgx/v5/pgxpool": {"New", "NewWithConfig"},
	"github.com/jackc/pgx/v5":         {"Connect", "ConnectConfig"},
	"github.com/jackc/pgx/v5/pgconn":  {"Connect", "ConnectConfig", "ConnectWithOptions"},
}

// parsedFile is what fileFunctions reads of one Go file, each keyed as transactionSources keys a
// function, and a declaration outside any function by the file.
type parsedFile struct {
	// functions is the source text of every function.
	functions map[string]string
	// opening is the source text of each function, or declaration outside one, that calls a
	// function of connectionConstructors.
	opening map[string]string
	// concurrent is the source text of each function that sends a concurrent index statement
	// (sendsConcurrentIndex).
	concurrent map[string]string
}

// fileFunctions reads the Go file path of package pkg (parsedFile).
func fileFunctions(path, pkg string) (parsedFile, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return parsedFile{}, err
	}
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, path, text, parser.SkipObjectResolution)
	if err != nil {
		return parsedFile{}, err
	}
	constructors := map[string][]string{}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return parsedFile{}, err
		}
		names, ok := connectionConstructors[importPath]
		if !ok {
			continue
		}
		local := filepath.Base(importPath)
		if importPath == "github.com/jackc/pgx/v5" {
			local = "pgx"
		}
		if spec.Name != nil {
			local = spec.Name.Name
		}
		constructors[local] = names
	}
	opens := func(node ast.Node) bool {
		opened := false
		ast.Inspect(node, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return !opened
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if ident, ok := selector.X.(*ast.Ident); ok && slices.Contains(constructors[ident.Name], selector.Sel.Name) {
				opened = true
			}
			return !opened
		})
		return opened
	}
	// statements is each constant or variable the file declares whose value holds a concurrent
	// index statement's text, so a send that names one is seen as a send of its literal.
	statements := map[string]bool{}
	for _, decl := range file.Decls {
		general, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range general.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range value.Names {
				if i < len(value.Values) && holdsConcurrentIndexText(value.Values[i]) {
					statements[name.Name] = true
				}
			}
		}
	}
	parsed := parsedFile{functions: map[string]string{}, opening: map[string]string{}, concurrent: map[string]string{}}
	for _, decl := range file.Decls {
		body := string(text[files.Position(decl.Pos()).Offset:files.Position(decl.End()).Offset])
		key := pkg + "." + filepath.Base(path)
		function, isFunction := decl.(*ast.FuncDecl)
		if isFunction {
			key = pkg + "." + functionName(function)
			parsed.functions[key] = body
			if sendsConcurrentIndex(function, statements) {
				parsed.concurrent[key] = body
			}
		}
		if len(constructors) > 0 && opens(decl) {
			parsed.opening[key] = body
		}
	}
	return parsed, nil
}

// concurrentIndexWords open a concurrent index statement's text, in lower case and with single
// spaces.
var concurrentIndexWords = []string{"create index concurrently", "create unique index concurrently", "drop index concurrently", "reindex index concurrently"}

// concurrentIndexRunners are the migration runner's calls that send a concurrent index statement
// (internal/pgmigrate's nontransactional.go).
var concurrentIndexRunners = []string{"ExecNonTransactional", "ExecNonTransactionalOutlivingCancel", "ExecIndexBuildOutlivingCancel", "ExecIndexRebuildOutlivingCancel"}

// statementSenders are the calls of pgx that send a statement given among their arguments.
var statementSenders = []string{"Exec", "Query", "QueryRow", "Queue"}

// holdsConcurrentIndexText is whether node holds a string literal that opens with one of
// concurrentIndexWords, in any case and spacing.
func holdsConcurrentIndexText(node ast.Node) bool {
	held := false
	ast.Inspect(node, func(n ast.Node) bool {
		literal, ok := n.(*ast.BasicLit)
		if held || !ok || literal.Kind != token.STRING {
			return !held
		}
		text, err := strconv.Unquote(literal.Value)
		if err != nil {
			return true
		}
		words := strings.Join(strings.Fields(strings.ToLower(text)), " ")
		held = slices.ContainsFunc(concurrentIndexWords, func(opening string) bool { return strings.HasPrefix(words, opening) })
		return !held
	})
	return held
}

// sendsConcurrentIndex is whether function calls one of concurrentIndexRunners, or calls one of
// statementSenders with an argument that holds a concurrent index statement's text or names one of
// statements. A function that only builds or returns such a text, to print it, sends none.
func sendsConcurrentIndex(function *ast.FuncDecl, statements map[string]bool) bool {
	sends := false
	ast.Inspect(function, func(n ast.Node) bool {
		if sends {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch {
		case slices.Contains(concurrentIndexRunners, selector.Sel.Name):
			sends = true
		case slices.Contains(statementSenders, selector.Sel.Name):
			sends = slices.ContainsFunc(call.Args, func(argument ast.Expr) bool {
				if ident, named := argument.(*ast.Ident); named && statements[ident.Name] {
					return true
				}
				return holdsConcurrentIndexText(argument)
			})
		}
		return !sends
	})
	return sends
}

// functionName is function's name, a method's as (Receiver).Name or (*Receiver).Name.
func functionName(function *ast.FuncDecl) string {
	if function.Recv == nil || len(function.Recv.List) == 0 {
		return function.Name.Name
	}
	receiver := function.Recv.List[0].Type
	if index, ok := receiver.(*ast.IndexExpr); ok {
		receiver = index.X
	}
	switch receiver := receiver.(type) {
	case *ast.StarExpr:
		if ident, ok := receiver.X.(*ast.Ident); ok {
			return "(*" + ident.Name + ")." + function.Name.Name
		}
	case *ast.Ident:
		return "(" + receiver.Name + ")." + function.Name.Name
	}
	return function.Name.Name
}

// declaredFunctions is the name of each function the Go file path declares.
func declaredFunctions(path string) (map[string]bool, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	declared := map[string]bool{}
	for _, decl := range file.Decls {
		if function, ok := decl.(*ast.FuncDecl); ok && function.Recv == nil {
			declared[function.Name.Name] = true
		}
	}
	return declared, nil
}
