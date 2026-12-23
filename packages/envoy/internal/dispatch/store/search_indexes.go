package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The indexes a search of the present reads on search_items (api/search_bm25.go) are built here,
// after the boot's migrations, and not by a migration. Built by the migration runner, they held
// the boot: at production's volume (3.84 GB of text in 696,000 rows), through store.Migrate with
// its 1 GB maintenance_work_mem and no parallel maintenance worker, the ten builds of the bm25 and
// GIN indexes took 18 min 22 s on a fast host (the bm25 index over every kind 498.6 s, the
// documents' 350.0 s, the comments' 105.6 s, the GIN index 98.6 s, the issues' 36.5 s, the rest
// seconds), past the 10 minutes pulumi-kubernetes waits for the app Deployment's rollout. And
// pg_textsearch 1.5.1 builds a bm25 index serially under one LWLock it holds for the whole scan of
// the table (src/access/build.c), so Postgres holds every interrupt until the scan ends:
// pg_cancel_backend and pg_terminate_backend stop it only once its scan is over, when the backend
// aborts and leaves the index INVALID. A process that stops or is killed in mid-build sends
// neither, and its backend finishes the build (buildOutlivingContext). A build is still lost, its
// index left INVALID for the next build to drop and build again from the start, where the server
// stops, restarts or fails over before the build ends; where an operator cancels or terminates its
// backend; where one of its lock waits outlasts pgmigrate.IndexBuildLockTimeout (55P03); and where
// the build fails with an error of its own. A statement_timeout or transaction_timeout a role or
// database default sets does not end it: the build's settings set both to 0 (pgmigrate's
// indexBuildSettings). So the boot builds them before it serves only where search_items is small,
// and otherwise a background task of the serving process builds them
// (cmd/dispatch/startup_search_indexes.go). Under load the background build can take over an hour,
// 3.6 to 5 times the idle-host time. A search of the present answers meanwhile from the indexes
// that are valid (MissingSearchIndexes, api's searchIndexesMissing), marked degraded
// indexes_building.

// SearchIndex names an index, the table it is on and its concurrent-build statement template. A
// bm25 index's template holds searchBM25ConfigMarker where its text_config goes, and only the
// builder (buildSearchIndexes) replaces it with the configuration search_items_bm25_config() names.
type SearchIndex struct {
	Name      string
	Table     string
	Statement string
}

// searchIndexes are the eighteen indexes, in the order BuildSearchIndexes builds them, which is the
// order a search of the present gets them back in while they build: each step makes the search it
// answers fuller (api's searchBM25ReadSQL reads each one only once it is valid), and the cheapest
// steps come first. The btree index of each kind's newest items, seconds to build, so a query of
// conditions alone answers at once; the three over the names, seconds, so the title list finds
// issues and documents by their titles from the first minute; the five over one kind's text, the
// small kinds first and the documents' last (on the fast host the asks' and the messages' took
// seconds, the issues' 36.5 s, the comments' 105.6 s, the documents' 350.0 s), each kind's body
// list answering once its own is built; the GIN index the count reads (98.6 s), until which the
// count is that of the hits found; and last of the ones search reads the bm25 index over every
// kind's text (498.6 s), until which the read scores each candidate on its own kind's index rather
// than on every kind's. The partial GIN index of the small items' vectors comes after them.
// No two of them build at once: CREATE INDEX CONCURRENTLY takes SHARE UPDATE EXCLUSIVE, which
// conflicts with itself, so a second build on search_items waits for the first.
//
// The five over the text of one kind (search_items_bm25_<kind>). The body list holds the best
// contracts.SearchKindDepth matches of each kind the search asks for. One index over every kind
// answers its best matches whatever their kind, and a kind it holds few of among a common word's
// matches is then filtered out row by row: on a corpus of 74,500 items where every item held the
// words, reading 100 asks through it read and dropped 72,400 other rows and took 440 ms, where the
// asks' own index answers them in its first 100. Each index is partial on its kind, so a query
// names it by name, as a partial bm25 index needs (to_bm25query's second argument), and repeats
// its predicate. Its scores are on its own kind's corpus statistics, so a read of these indexes
// (api's narrow path, searchBM25Narrow) orders the five lists' hits together by the scores of
// their texts on search_items_bm25, the index over every kind (searchBM25ReadSQL). A search whose
// narrowing passes most of what a scan hands back reads each kind through search_items_bm25
// instead (api's wide path, searchBM25Wide, chosen by searchBM25PathFor).
//
// The two over the names of issues and of documents (search_items_name_bm25_<kind>), which the
// title list reads for those kinds, as the body list reads one index a kind. An issue's title and
// a document's name say what the item is about, so a match there should weigh more than one in a
// body. Within one BM25 index the name is a few words of a longer text, and length normalisation
// lets a two-word message holding the word score level with an issue titled with it. Fused by
// rank, an item whose title holds the query takes a place in this list too, so it stands above an
// item the body list alone holds at the same place. A comment, an ask and a message leave the name
// empty (searchItemSources), so each index is partial on a non-empty name. Their hits are ordered
// together by their scores on search_items_name_bm25, the index over every name.
//
// search_items_bm25, over every item's text, and search_items_name_bm25, over every non-empty
// name, are what the read scores every candidate on, so the scores of an issue, a document and a
// comment compare. Each indexes its column concatenated with the empty string, not the column: a
// kind's ordered scan of its own index orders by `s.text <@>` and names its kind's partial index,
// and pg_textsearch refuses a statement whose planner chose another bm25 index of the same column
// (SQLSTATE 42809, "query specifies index ... but planner chose index ..."). So no ordered scan of
// `s.text` can choose these, and scoring a text on one reads its statistics all the same: 300 items
// scored on it and on an index of the column answered the same scores. The wide read's ordered scan
// of each kind orders by the text concatenated with the empty string, and so reads search_items_bm25
// and takes each candidate's score from it, scoring the scan's first candidates again from their
// text on it (api's searchBM25RescoreDepth); no scan orders by the name's, and the title list reads
// search_items_name_bm25 only by a Boolean scan (`@@`) of that concatenated name, which finds the
// names that hold every word of a query where they are few (api's searchBM25EveryWordNames).
// The configuration of every bm25 index is 'english', the one every search column is built with;
// k1 and b are pg_textsearch's defaults, 1.2 and 0.75. Every bm25 index compacts manually, as
// 20261216004846 sets the ones built before it: pg_textsearch's default, inline, runs a compaction
// pass inside the write that spills the index's memtable, which is the search items worker's batch,
// and no setting bounds a pass. api.RunBM25Compaction runs the passes instead, each a transaction of
// its own under a 2 s statement_timeout, and rebuilds an index whose larger merges never fit in it
// (RebuildSearchIndex). A build under manual compaction leaves a segment for each
// pgmigrate.IndexBuildMaintenanceWorkMem of its work at level 0, merging none.
//
// search_items_search, the GIN index of search_items' vector, which search's count of its matches
// reads (api/search_bm25.go, searchBM25Totals) until the small items' partial GIN serves
// (SearchItemsSmallForm). The bm25 indexes answer the best matches in score order and stop; they
// do not count them. The count reads the items whose vector holds a word or meets a phrase of the
// query through this index, up to contracts.SearchTotalCap, rather than through a scan of the whole
// table. A query of -word conditions alone gives the index nothing to look up, so its count scans
// search_items and stops at contracts.SearchTotalCap matches. fastupdate is off, as on
// search_text_versions_search (20261120021308): a search never scans a pending list beside the
// index, and no write of the worker's (DrainSearchItemsQueue) pays to empty one.
//
// search_items_kind_written_at, a btree of each item's kind, written time, newest first, and id,
// which the body list of a query of conditions alone reads (api/search_bm25.go,
// searchBM25NewestSQL): each asked kind's newest contracts.SearchKindDepth items that meet the
// query's conditions, newest first and then by id. A query whose words give BM25 no lexeme to rank
// by (`the -spec`, !'spec') has no bm25 index to read, and the GIN index answers a query of
// negations alone only by reading every entry of it; this index reads a kind's items in the
// answer's own order, so the read tests the conditions and the reader's visibility on the items it
// reads until the kind's depth is met and stops there.
//
// search_items_small_search, a GIN index of each issue's, comment's, ask's and message's project and
// vector (btree_gin for the project key), partial on a vector of at most SearchItemsRowLexemeBound
// lexemes, written into the predicate as a literal, since an index predicate takes no parameter: a
// document and an item over the bound are written with an empty search and matched from their
// search chunks, so a write of such a row enters no GIN of search_items. Once it is valid and the
// item fill is done (SearchItemsSmallForm), search's count, its condition words and the
// related-item check read the small items through it, inside the check's project for the check;
// until then the count and the words read search_items_search, and the check its live tables. So
// MissingSearchIndexes leaves it out of what a search reads around. fastupdate is off, as on
// search_items_search.
//
// The three after those are the btrees the capped read of a search at a past time walks from the cut back,
// newest first (api's searchAsOfCappedQuery): search_text_versions_kind_started, each kind's
// versions of the keyword table by the time each started, for a search of every project;
// search_text_versions_project_kind_started, the same within each project, for a search of one
// project; and document_search_created_at, each document by the time its newest version was made.
// No search of the present reads them, so MissingSearchIndexes leaves them out of what such a
// search reads around, and they come after every index of search_items. Each is seconds to build.
// While one of them is not valid, the capped read reads each arm's first matches in the order of
// the GIN indexes the exact statement reads instead (api's searchAsOfCapped).
//
// Then workflow_tuples_at, the btree of each workflow tuple's time, through which the day read of
// GET /api/v2/workflow-changes reads its day (api's workflowChangesStatement): the tuples are
// written in time order, so a day's are a run of the heap's pages, where without the index the read
// scans every tuple. Measured cold at production's size, 1,644,324 tuples and 124,212 on the busiest
// day, that read took 0.99 to 1.09 s with no index and 0.42 to 0.45 s through it, and the index
// built concurrently in 455 ms. No search reads it, and until it is valid the day read scans.
//
// The last two are the seek indexes of an owner repair's batches (meaning_vectors_repair_owner_batch,
// migration 20261220161500), which read an owner's next copies or windows after the batch's cursor
// in id order: meaning_vectors_default_owner_seek, the default partition's, which the delete phase
// of an owner that is gone reads (each project's partition gets its own from the attach or the
// meaning vector index pass, BuildMeaningVectorIndexes), and embeddings_window_owner_seek, which the
// insert phase reads. No search reads them. Until one is valid, a batch that would read it refuses
// with 55P03 and the repair leaves its owner queued. The default partition's is seconds to build;
// the embeddings one reads the whole embeddings heap, so it comes last.
//
// What a build costs. Each is CREATE INDEX CONCURRENTLY: two passes over the table's heap under
// SHARE UPDATE EXCLUSIVE, which no ordinary read or write waits on, and a wait for every older
// snapshot between them. It holds up an autovacuum, an ANALYZE or DDL of search_items while it
// runs. The pass builds in pgmigrate.IndexBuildMaintenanceWorkMem with no parallel maintenance
// worker, the settings the migration runner gives a concurrent build, since BuildSearchIndexes
// builds through the runner's own ExecNonTransactional.
var searchIndexes = []SearchIndex{
	{"search_items_kind_written_at", "search_items", `create index concurrently if not exists search_items_kind_written_at
    on search_items (kind, written_at desc, id);`},
	{"search_items_name_bm25_issue", "search_items", `create index concurrently if not exists search_items_name_bm25_issue
    on search_items using bm25 (name)
    with (text_config = __dispatch_bm25_config__, compaction = 'manual')
    where kind = 'issue' and name <> '';`},
	{"search_items_name_bm25_document", "search_items", `create index concurrently if not exists search_items_name_bm25_document
    on search_items using bm25 (name)
    with (text_config = __dispatch_bm25_config__, compaction = 'manual')
    where kind = 'document' and name <> '';`},
	{"search_items_name_bm25", "search_items", `create index concurrently if not exists search_items_name_bm25
    on search_items using bm25 ((name || ''))
    with (text_config = __dispatch_bm25_config__, compaction = 'manual')
    where name <> '';`},
	{"search_items_bm25_ask", "search_items", `create index concurrently if not exists search_items_bm25_ask
    on search_items using bm25 (text)
    with (text_config = __dispatch_bm25_config__, compaction = 'manual')
    where kind = 'ask';`},
	{"search_items_bm25_message", "search_items", `create index concurrently if not exists search_items_bm25_message
    on search_items using bm25 (text)
    with (text_config = __dispatch_bm25_config__, compaction = 'manual')
    where kind = 'message';`},
	{"search_items_bm25_issue", "search_items", `create index concurrently if not exists search_items_bm25_issue
    on search_items using bm25 (text)
    with (text_config = __dispatch_bm25_config__, compaction = 'manual')
    where kind = 'issue';`},
	{"search_items_bm25_comment", "search_items", `create index concurrently if not exists search_items_bm25_comment
    on search_items using bm25 (text)
    with (text_config = __dispatch_bm25_config__, compaction = 'manual')
    where kind = 'comment';`},
	{"search_items_bm25_document", "search_items", `create index concurrently if not exists search_items_bm25_document
    on search_items using bm25 (text)
    with (text_config = __dispatch_bm25_config__, compaction = 'manual')
    where kind = 'document';`},
	{searchItemsSearchIndex, "search_items", `create index concurrently if not exists search_items_search
    on search_items using gin (search) with (fastupdate = off);`},
	{"search_items_bm25", "search_items", `create index concurrently if not exists search_items_bm25
    on search_items using bm25 ((text || ''))
    with (text_config = __dispatch_bm25_config__, compaction = 'manual');`},
	{SearchItemsSmallSearchIndex, "search_items", fmt.Sprintf(`create index concurrently if not exists search_items_small_search
    on search_items using gin (project_key, search) with (fastupdate = off)
    where kind <> 'document' and length(search) <= %d;`, SearchItemsRowLexemeBound)},
	{SearchTextVersionsNewestIndex, "search_text_versions", `create index concurrently if not exists search_text_versions_kind_started
    on search_text_versions (kind, started_at);`},
	{SearchTextVersionsProjectNewestIndex, "search_text_versions", `create index concurrently if not exists search_text_versions_project_kind_started
    on search_text_versions (project_key, kind, started_at);`},
	{SearchDocumentsNewestIndex, "document_search", `create index concurrently if not exists document_search_created_at
    on document_search (created_at);`},
	{WorkflowTuplesAtIndex, "workflow_tuples", `create index concurrently if not exists workflow_tuples_at
    on workflow_tuples (at);`},
	{MeaningVectorsDefaultOwnerSeekIndex, "meaning_vectors_default", `create index concurrently if not exists meaning_vectors_default_owner_seek
    on meaning_vectors_default (kind, owner_id, id);`},
	{EmbeddingsWindowOwnerSeekIndex, "embeddings", `create index concurrently if not exists embeddings_window_owner_seek
    on embeddings (kind, split_part(id, '#', 1), id)
    where kind in ('document_block', 'comment_block', 'message_block', 'ask_part');`},
}

// The three indexes the capped read of a search at a past time reads, newest first (api's
// searchAsOfCappedQuery): each kind's versions of every project by the time each started, each
// kind's versions of one project so, and every document by the time its newest version was made;
// the index of each workflow tuple's time the workflow day read reads; then the two seek indexes of
// an owner repair's batches; and the partial GIN index of the small items' vectors.
const (
	SearchTextVersionsNewestIndex        = "search_text_versions_kind_started"
	SearchTextVersionsProjectNewestIndex = "search_text_versions_project_kind_started"
	SearchDocumentsNewestIndex           = "document_search_created_at"
	WorkflowTuplesAtIndex                = "workflow_tuples_at"
	MeaningVectorsDefaultOwnerSeekIndex  = "meaning_vectors_default_owner_seek"
	EmbeddingsWindowOwnerSeekIndex       = "embeddings_window_owner_seek"
	SearchItemsSmallSearchIndex          = "search_items_small_search"
)

// searchItemsSearchIndex is the GIN index of every search_items row's vector, which the readers read
// until SearchItemsSmallForm holds.
const searchItemsSearchIndex = "search_items_search"

// SearchItemsSmallForm is the test, read inside each statement that answers by it, of whether the
// readers of search_items read a small item through SearchItemsSmallSearchIndex: that index valid,
// ready and live, and the item fill done (StepItemSearchChunks), so every item over
// SearchItemsRowLexemeBound has a state or an owed row and is read from its chunks, which the
// partial index leaves out. Until it holds they read search_items_search for a row whose search is
// not empty, as the release before does. The fill is never undone and nothing drops the index at
// run time, so a statement that reads it true reads its own rows by one form.
const SearchItemsSmallForm = `(select coalesce((select ` + searchIndexReadable + `
     from pg_index i join pg_class c on c.oid = i.indexrelid
    where i.indrelid = to_regclass('search_items') and c.relname = '` + SearchItemsSmallSearchIndex + `'), false)
  and coalesce((select c.filled_at is not null from search_chunk_cutover c where c.family = 'item'), false))`

// SearchItemsSmallFormHolds reads SearchItemsSmallForm.
func (s *Store) SearchItemsSmallFormHolds(ctx context.Context) (bool, error) {
	var holds bool
	if err := s.Pool.QueryRow(ctx, `select `+SearchItemsSmallForm).Scan(&holds); err != nil {
		return false, fmt.Errorf("read whether the small items' partial GIN serves: %w", err)
	}
	return holds, nil
}

// SearchIndexes is every index BuildSearchIndexes builds, in the order it builds them, for a test
// harness that names them (storetest's template, which a change to one of them must move) and a
// test that drops them.
func SearchIndexes() []SearchIndex {
	return slices.Clone(searchIndexes)
}

// CREATE INDEX reloptions accept literals, not expressions. The builder replaces this
// token with the schema-qualified literal read from search_items_bm25_config().
const searchBM25ConfigMarker = "__dispatch_bm25_config__"

const searchBM25ConfigLiteralSQL = `select quote_literal(format('%I.%I', n.nspname, c.cfgname))
	from pg_ts_config c join pg_namespace n on n.oid = c.cfgnamespace
	where c.oid = search_items_bm25_config()`

// SearchIndexLockKey is the session-level advisory key BuildSearchIndexes holds, on the one
// connection its builds run on, for as long as it builds: "SRCHIDXB" as a 64-bit key, which no
// hashtext key reaches, for the reason processes.registryLock gives. A second process, or a second
// call, that finds it held builds nothing (ErrSearchIndexBuildHeld), so two builds of one index
// never race, and one never drops the INVALID index another is still building. Held on the
// builds' own connection, it outlives a process that stopped or was killed in mid-build: that
// process's backend goes on building, and the key is free only once that backend has ended.
// Exported for a test that holds it to keep a boot's build waiting.
const SearchIndexLockKey int64 = 0x5352434849445842

// ErrSearchIndexBuildHeld is what BuildSearchIndexes answers, having built nothing, where another
// session holds SearchIndexLockKey: another process building the indexes, or the backend of one
// that stopped or was killed in mid-build, which builds on to the build's end.
var ErrSearchIndexBuildHeld = errors.New("another session holds the search index build's advisory lock (store.SearchIndexLockKey), so this process builds nothing now")

// searchIndexKeyName is how an error names SearchIndexLockKey.
const searchIndexKeyName = "the search index build's advisory lock"

// searchIndexBuildOutlivedLine is the INFO line buildOutlivingContext writes where ctx ended once
// the build's statement was sent and the build runs on, with the index and the build's backend.
const searchIndexBuildOutlivedLine = "dispatch: the index build runs on past this process's stop; its backend finishes the index and then frees the build's advisory lock"

// searchIndexOutlivedBuildFailedLine is the ERROR line logOutlivedBuildEnd writes where a build
// that ran on past ctx's end failed, while the process still runs, and the catalog reads its index
// not valid, with the index, the build's backend and the error.
const searchIndexOutlivedBuildFailedLine = "dispatch: the index build that ran on past this process's stop failed, and the index is not valid; the next build builds it again"

// searchIndexOutlivedBuildEndedLine is the WARN line logOutlivedBuildEnd writes where a build that
// ran on past ctx's end answered an error, while the process still runs, and the catalog reads its
// index valid: the error came after the build, as a failed restore of the session's settings does.
const searchIndexOutlivedBuildEndedLine = "dispatch: the index build that ran on past this process's stop built the index, then ended with an error"

// searchIndexOutlivedBuildUnreadLine is the ERROR line logOutlivedBuildEnd writes where a build
// that ran on past ctx's end answered an error, while the process still runs, and the catalog's
// state of its index could not be read, with that read's error beside the build's.
const searchIndexOutlivedBuildUnreadLine = "dispatch: the index build that ran on past this process's stop ended with an error, and the index's state could not be read"

// searchIndexBM25RepackLine is the ERROR line buildSearchIndexes writes after it builds a bm25
// index over a search_items that held a row when the call's first bm25 build began, or as it
// leaves such a build to run on past ctx's end (no later call logs it, since the next finds the
// index valid), with the index, the defect (searchBM25HOTRootDefect) and the repack's README
// section (searchBM25RepackProcedure). Such a build records each HOT-updated row under its chain's
// root, so where a root's line pointer comes after the row's live version on its page, the
// index's documents are out of CTID order; pg_textsearch 1.5.1 merges segments as if they were in
// that order, and its multi-word scoring then leaves a query word out of some rows' scores. A
// repack rebuilds every index over a heap with no HOT chains; a REINDEX reads the same heap and
// does not.
const searchIndexBM25RepackLine = "dispatch: built a bm25 index over rows of search_items; until search_items is repacked, a segment merge can leave a query word out of some rows' multi-word scores"

// searchBM25HOTRootDefect is the pg_textsearch defect searchIndexBM25RepackLine names: the
// project's name, then the title of its report for the project.
const searchBM25HOTRootDefect = "pg_textsearch: Multi-term scores leave out a term after a merge when the index was built over HOT-updated rows"

// searchBM25RepackProcedure is the README section that gives the repack's command and its rules.
const searchBM25RepackProcedure = "packages/envoy/internal/dispatch/store/README.md#repacking-search_items-after-a-bm25-index-build"

// BuildSearchIndexes builds each of searchIndexes that is not yet valid, in order, and answers the
// names of those it built (buildSearchIndexes).
func (s *Store) BuildSearchIndexes(ctx context.Context) ([]string, error) {
	return s.buildSearchIndexes(ctx, searchIndexes)
}

// acquireIndexBuildSession takes a shared-pool connection and tries the session advisory key.
// If the key is held it returns held; otherwise it pins the session and disables client connection
// checks so a sent build can outlive its caller. The caller releases the key and closes the
// connection with finishIndexBuildSession, unless a build outlives it.
func (s *Store) acquireIndexBuildSession(ctx context.Context, key int64, held error) (*pgxpool.Conn, error) {
	pooled, err := s.Pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	conn := pooled.Conn()
	var granted bool
	if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1)`, pgx.QueryExecModeExec, key).Scan(&granted); err != nil {
		closeAndDrop(ctx, pooled, s.lockTimeout())
		return nil, fmt.Errorf("take index build lock: %w", err)
	}
	if !granted {
		pooled.Release()
		return nil, held
	}
	if err := s.locking.PinSession(ctx, conn); err != nil {
		return nil, errors.Join(err, s.freeKeyThenClose(ctx, pooled, key, "the index build lock"))
	}
	if _, err := conn.Exec(ctx, `set client_connection_check_interval = 0`); err != nil {
		return nil, errors.Join(err, s.freeKeyThenClose(ctx, pooled, key, "the index build lock"))
	}
	return pooled, nil
}

// finishIndexBuildSession releases the key, closes the connection, and diagnoses a lock timeout.
// It joins any key-release error with the build error.
func (s *Store) finishIndexBuildSession(ctx context.Context, pooled *pgxpool.Conn, key int64, keyName string, err error) error {
	keyErr := s.freeKeyThenClose(ctx, pooled, key, keyName)
	pgmigrate.DiagnoseLockTimeout(ctx, err)
	return errors.Join(err, keyErr)
}

// buildSearchIndexes builds each of indexes, each on its own table, that is not yet valid,
// in order, and answers the names of those it built. It runs on one connection of the shared pool,
// which it ends as the migration runner ends the connection it holds its key on: it frees the key,
// then closes the connection and drops it from the pool rather than give it back
// (freeKeyThenClose), so no session state of the build reaches the pool's next caller. Its builds'
// lock watch, and a holder's diagnosis after a timed-out wait, read on a second connection of that
// pool, which they close and drop the same way (searchIndexWatchConn). So a build holds at most
// two of the shared pool's connections and none outside it, and adds no connection to
// ConnectionsPerProcess however long it waits (TestALongSearchIndexBuildHoldsNoConnectionOutsideItsPool).
// On its connection, it first tries SearchIndexLockKey, session-level, and returns
// ErrSearchIndexBuildHeld, building nothing, where another session holds it; it polls nothing and
// waits for nothing, so the caller decides when to try again (cmd/dispatch's boot,
// api.RunSearchIndexBuild). The session takes the runner's pinned settings (pgmigrate.PinSession),
// so each name resolves as it does for a migration, and client_connection_check_interval at 0,
// whatever a role or database default sets: with a check, Postgres ends a statement whose client
// has gone, and the build is to outlive its client (below).
//
// For each index it reads the catalog (searchIndexStateOn): one valid and ready is skipped; any other
// is built through the migration runner's own path for a concurrent build
// (pgmigrate.Locking.ExecNonTransactionalOutlivingCancel), which gives the session the runner's
// build settings, each stated with its reason beside pgmigrate's indexBuildSettings, bounds each
// lock wait by pgmigrate.IndexBuildLockTimeout, and first drops an INVALID index of the same name
// on its table with DROP INDEX CONCURRENTLY:
// the leftover of a build that failed, which IF NOT EXISTS would skip over. It logs each build's
// start, and its end with how long it took, and after a bm25 build over a search_items that held a
// row when its first bm25 build began (or as it leaves such a build to run on past ctx's end),
// searchIndexBM25RepackLine at ERROR. A build that fails releases the key and connection,
// diagnoses any timed-out wait, then returns its error with the names built before it; the next
// call drops the INVALID index it left and builds it again.
//
// It frees the key before it closes the connection, so the key is free when it returns; a try
// another session's key refused takes nothing, so its connection goes back to the pool. Where ctx
// ends once a build's CREATE INDEX CONCURRENTLY is sent, as the process's shutdown ends it, the
// build goes on (buildOutlivingContext): the statement runs on with no CancelRequest sent, and its
// connection leaves the pool to it, so the backend finishes the build and its index turns valid,
// as a killed process's backend does, and holds the key until it ends. Where ctx ends before the
// statement is sent, the call ends as any failed build does, and nothing runs on. The key and the
// lock, the leftover's drop, the settings and the catalog's reads stay on ctx and its
// cancellation. A deploy in mid-build then costs the build nothing, but in the cases the package's
// first comment names: the next process finds the key held until the backend has finished, and
// then the index built.
func (s *Store) buildSearchIndexes(ctx context.Context, indexes []SearchIndex) (built []string, err error) {
	pooled, err := s.acquireIndexBuildSession(ctx, SearchIndexLockKey, ErrSearchIndexBuildHeld)
	if err != nil {
		return nil, err
	}
	conn := pooled.Conn()
	// A build that outlives ctx keeps the connection, and with it the key, until it has ended.
	var outlived bool
	var failedIndex string
	defer func() {
		if outlived {
			return
		}
		err = s.finishIndexBuildSession(ctx, pooled, SearchIndexLockKey, searchIndexKeyName, err)
		if failedIndex != "" {
			err = fmt.Errorf("build the search index %s: %w", failedIndex, err)
		}
	}()
	locking := s.locking
	locking.WatchConn = s.searchIndexWatchConn
	var configLiteral string
	// heldRows is whether search_items held a row when the first bm25 build of this call began,
	// read once, before that build (searchIndexBM25RepackLine).
	var heldRows, readRows bool
	for _, index := range indexes {
		state, err := searchIndexStateOn(ctx, conn, index.Table, index.Name)
		if err != nil {
			return built, err
		}
		if state == searchIndexValid {
			continue
		}
		if index.Name == searchItemsSearchIndex {
			var restoring bool
			if err := conn.QueryRow(ctx, `select `+searchItemsRestoring).Scan(&restoring); err != nil {
				return built, fmt.Errorf("read whether a restore of search_items walks: %w", err)
			}
			if restoring {
				continue
			}
		}
		bm25 := strings.Contains(index.Statement, searchBM25ConfigMarker)
		if bm25 {
			if configLiteral == "" {
				if err := conn.QueryRow(ctx, searchBM25ConfigLiteralSQL).Scan(&configLiteral); err != nil {
					return built, fmt.Errorf("resolve search index text configuration: %w", err)
				}
			}
			index.Statement = strings.ReplaceAll(index.Statement, searchBM25ConfigMarker, configLiteral)
			if !readRows {
				if err := conn.QueryRow(ctx, `select exists (select from search_items)`).Scan(&heldRows); err != nil {
					return built, fmt.Errorf("read whether search_items holds rows: %w", err)
				}
				readRows = true
			}
		}
		started := time.Now()
		slog.Info("dispatch: building a search index", "index", index.Name, "leftover", state == searchIndexLeftover)
		var buildErr error
		outlived, buildErr = s.buildOutlivingContext(ctx, pooled, index.Name, index.Table, func(building context.Context, sent func()) error {
			migration := pgmigrate.Migration{Name: "search index " + index.Name, SQL: index.Statement, NonTransactional: true}
			return locking.ExecNonTransactionalOutlivingCancel(building, conn, migration, nil, sent)
		})
		if buildErr != nil {
			if outlived {
				if bm25 && heldRows {
					slog.Error(searchIndexBM25RepackLine, "index", index.Name, "defect", searchBM25HOTRootDefect, "procedure", searchBM25RepackProcedure)
				}
				return built, fmt.Errorf("build the search index %s: %w", index.Name, buildErr)
			}
			failedIndex = index.Name
			return built, buildErr
		}
		slog.Info("dispatch: built a search index", "index", index.Name, "took", time.Since(started).String())
		built = append(built, index.Name)
		if bm25 && heldRows {
			slog.Error(searchIndexBM25RepackLine, "index", index.Name, "defect", searchBM25HOTRootDefect, "procedure", searchBM25RepackProcedure)
		}
	}
	return built, nil
}

// buildOutlivingContext executes a concurrent index operation on pooled's connection.
// Until its statement is sent, every step runs on ctx, so ctx's end ends the call.
// Where ctx ends once the statement is sent, it leaves the build to run
// on: it takes the connection out of the pool, logs searchIndexBuildOutlivedLine, and answers at
// once, outlived true, with ctx's error.
//
// pgx sends Postgres a CancelRequest for the backend whenever a statement's read breaks, whatever
// broke it: a context's end, which its default context watcher answers by setting the socket's
// deadline, or a close of the connection (pgconn's asyncClose, run on every failed read). A
// CancelRequest stops a concurrent build, and a build stopped in mid-way leaves an INVALID index
// for the next try to drop and build from the start. So the build's statement reads on past ctx's
// end, and nothing of this process closes or breaks its connection while the statement runs: the
// connection leaves the pool (pgxpool's Hijack), so neither the shutdown's wait for the pool's
// connections nor the pool's close waits for a build of minutes, and a goroutine of its own closes
// it once the build has returned, which ends the session and frees the key; only then does it
// diagnose and log the build's error (logOutlivedBuildEnd). A process that exits first, as a
// shutdown does, ends that goroutine with it, and the kernel closes the socket, which sends
// Postgres no CancelRequest.
// Postgres learns of the close only when it reads from the client or writes to it:
// client_connection_check_interval at 0 (acquireIndexBuildSession) has it read nothing, and
// client_min_messages at error (pgmigrate's indexBuildSettings) has the build send no NOTICE or
// WARNING, so its first write is the build's answer, once the index is valid and committed. The
// backend then ends, freeing the key. The build is still lost in the cases the package's first
// comment names. Until the backend ends, the process holds one connection outside the pool, past
// ConnectionsPerProcess, as Pool.Close's detachStoppedPasses lets a stopped lease pass hold one:
// only once ctx has ended, which is the process stopping.
func (s *Store) buildOutlivingContext(ctx context.Context, pooled *pgxpool.Conn, name, table string, exec func(context.Context, func()) error) (outlived bool, err error) {
	conn := pooled.Conn()
	backend := conn.PgConn().PID()
	sent := make(chan struct{})
	done := make(chan error, 1)
	// exec alone runs under withoutTransactionWatch, on the context it is handed, so the
	// transaction log leaves out what it sends: the build's CREATE INDEX CONCURRENTLY, the DROP
	// INDEX CONCURRENTLY of an INVALID leftover, and the reads and settings of the session it sends
	// around them for that build, a search index's (buildSearchIndexes) or a meaning-vector
	// partition's (createMeaningVectorIndex). A concurrent index build is outside the transactions
	// the log covers: it runs as long as its table takes, minutes at production's volume (the
	// package's first comment), and bounds only its lock waits, each by
	// pgmigrate.IndexBuildLockTimeout. Its lock watch reads under the same mark: the watch's
	// context, and the one it takes its connection of the shared pool on (searchIndexWatchConn),
	// derive from exec's. Everything else of either build stays in the log, on contexts without the
	// mark: the boot's size read (SearchItemsSize), the meaning-vector pass's fill and partition
	// reads (BuildMeaningVectorIndexes), the key's try, the session's pin and its
	// client_connection_check_interval (acquireIndexBuildSession), the key's release
	// (finishIndexBuildSession), each index's catalog read and the meaning-vector build's read of
	// the fill before it (buildSearchIndexes, createMeaningVectorIndex), the diagnosis of a
	// timed-out wait's holders, which pgmigrate.DiagnoseLockTimeout runs on the context it is given,
	// and logOutlivedBuildEnd's read.
	unwatched := withoutTransactionWatch(ctx)
	go func() { done <- exec(unwatched, func() { close(sent) }) }()
	select {
	case err := <-done:
		return false, err
	case <-sent:
	}
	select {
	case err := <-done:
		return false, err
	case <-ctx.Done():
	}
	// A build that ended as ctx did is no build to leave running.
	select {
	case err := <-done:
		return false, err
	default:
	}
	pooled.Hijack()
	slog.Info(searchIndexBuildOutlivedLine, "index", name, "pid", backend)
	go func() {
		err := <-done
		closing, cancel := context.WithTimeout(context.Background(), s.lockTimeout())
		_ = conn.Close(closing)
		cancel()
		if err != nil {
			pgmigrate.DiagnoseLockTimeout(context.Background(), err)
			s.logOutlivedBuildEnd(name, table, backend, err)
		}
	}()
	return true, ctx.Err()
}

// logOutlivedBuildEnd logs how a build of the index name that ran on past ctx's end ended with
// buildErr, while the process still runs. buildErr is the statement's own failure, or one that came
// after it, such as a failed restore of the session's settings (pgmigrate's ExecNonTransactional),
// so it reads the catalog's state of the index before it names it, on a connection of the shared
// pool, since the build's own may be what failed, within the store's lockTimeout.
func (s *Store) logOutlivedBuildEnd(name, table string, backend uint32, buildErr error) {
	reading, cancel := context.WithTimeout(context.Background(), s.lockTimeout())
	defer cancel()
	var state searchIndexCondition
	err := s.Pool.AcquireFunc(reading, func(pooled *pgxpool.Conn) (err error) {
		state, err = searchIndexStateOn(reading, pooled.Conn(), table, name)
		return err
	})
	switch {
	case err != nil:
		slog.Error(searchIndexOutlivedBuildUnreadLine, "index", name, "pid", backend, "error", buildErr, "read_error", err)
	case state == searchIndexValid:
		slog.Warn(searchIndexOutlivedBuildEndedLine, "index", name, "pid", backend, "error", buildErr)
	default:
		slog.Error(searchIndexOutlivedBuildFailedLine, "index", name, "pid", backend, "error", buildErr)
	}
}

// searchIndexWatchConn is where an index build's lock watch, and a holder's diagnosis after a
// timed-out wait, take the connection they read on (pgmigrate.Locking.WatchConn): a second
// connection of the shared pool, beside the one the builds run on. The connection the watch dials
// otherwise is outside every pool ConnectionsPerProcess counts, opened at the watch's first
// reading, 12 s into a wait (a 25th of pgmigrate.IndexBuildLockTimeout), and held to the end of
// the build, so a build that waited that long while every counted connection was held would have
// the process hold one past ConnectionsPerProcess.
// It waits for one at most the store's Timeout (locking), pgmigrate.LockTimeout in every
// deployment, on the store's clock. A pool that gives none by then is a reading the watch records
// as failed (pgmigrate.LockTimeoutError's WatchErr) and tries again at its next, and the build goes
// on, since it never waits for its watch: so the second connection cannot close the cycle
// ErrNestedAcquire refuses. The build waits only for the diagnosis, which that same bound ends, and
// no caller of the pool waits for the build's SHARE UPDATE EXCLUSIVE lock to read or write its
// table. The release gives the connection back once the watch or the diagnosis has
// closed it, so the pool drops it: closeAndDrop's protocol, which ends the builds' own connection
// too, with the close pgmigrate's own.
// Whether the transaction log watches what is read on the connection follows ctx, from which each
// reader derives the contexts it reads on. The lock watch hands it a context derived from the build
// call's, which carries withoutTransactionWatch (buildOutlivingContext), so the watch's readings are
// left out as the build is. A holder's diagnosis hands it a context derived from the one
// pgmigrate.DiagnoseLockTimeout is given, which carries no mark (finishIndexBuildSession's, the ctx
// of buildSearchIndexes or BuildMeaningVectorIndexes, or context.Background() for a build that
// outlived ctx), so the log watches the diagnosis.
func (s *Store) searchIndexWatchConn(ctx context.Context) (*pgx.Conn, func(), error) {
	waiting, cancel := s.clk().WithTimeout(ctx, s.lockTimeout())
	defer cancel()
	pooled, err := s.Pool.Acquire(waiting)
	if err != nil {
		return nil, nil, fmt.Errorf("take a connection of the shared pool for the index build's lock watch: %w", err)
	}
	return pooled.Conn(), pooled.Release, nil
}

// searchIndexCondition is the catalog condition of an index on a given table.
type searchIndexCondition int

const (
	// searchIndexMissing: no index of the name on the table.
	searchIndexMissing searchIndexCondition = iota
	// searchIndexLeftover: an index of the name on the table that is not valid, ready and live:
	// the leftover of a build that failed, was killed or still runs.
	searchIndexLeftover
	// searchIndexValid: an index of the name on the table that is valid, ready and live.
	searchIndexValid
)

// searchIndexReadable is the catalog's test that an index can be read and is kept: pg_index's
// indisvalid, indisready and indislive, which CREATE INDEX CONCURRENTLY sets true only once it has
// finished, and DROP INDEX CONCURRENTLY sets false first.
const searchIndexReadable = `i.indisvalid and i.indisready and i.indislive`

// searchIndexStateOn reads an index's catalog condition on the given table.
func searchIndexStateOn(ctx context.Context, conn *pgx.Conn, table, name string) (searchIndexCondition, error) {
	var readable bool
	err := conn.QueryRow(ctx, `select `+searchIndexReadable+`
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = $1::regclass and c.relname = $2`, table, name).Scan(&readable)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return searchIndexMissing, nil
	case err != nil:
		return searchIndexMissing, fmt.Errorf("read the catalog's state of index %s: %w", name, err)
	case readable:
		return searchIndexValid, nil
	}
	return searchIndexLeftover, nil
}

// SearchIndexSet is a set of the searchIndexes a search of the present reads, one bit for each, at
// its place in searchIndexes: the indexes MissingSearchIndexes reads missing or not valid, which a
// search of the present reads around, and the zero set where every one is built. No set holds an
// index of another table or SearchItemsSmallSearchIndex: no search of the present reads around one.
type SearchIndexSet uint32

// searchIndexBit is the bit of the index name in a SearchIndexSet, and 0 for a name that is none of
// searchIndexes.
func searchIndexBit(name string) SearchIndexSet {
	at := slices.IndexFunc(searchIndexes, func(index SearchIndex) bool { return index.Name == name })
	if at < 0 {
		return 0
	}
	return 1 << at
}

// Has is whether the set holds the index name, one of searchIndexes; no set holds another name.
func (set SearchIndexSet) Has(name string) bool {
	return set&searchIndexBit(name) != 0
}

// MissingSearchIndexes reads, in one statement of the catalog, which of the searchIndexes on
// search_items that a search of the present reads are not valid, ready and live there, which is
// when such a search can read them: none where every one is built (the zero set), and every one
// where search_items is not there. search_items_search is missing only where the small items'
// partial GIN does not serve either (SearchItemsSmallForm), since the count and the condition
// words read that one in its place. A search of the present reads around the ones it answers (api's
// searchIndexesMissing).
func (s *Store) MissingSearchIndexes(ctx context.Context) (SearchIndexSet, error) {
	var names []string
	var missing SearchIndexSet
	for at, index := range searchIndexes {
		if index.Table == "search_items" && index.Name != SearchItemsSmallSearchIndex {
			names = append(names, index.Name)
			missing |= 1 << at
		}
	}
	var valid []string
	var small bool
	if err := s.Pool.QueryRow(ctx, `select coalesce((select array_agg(c.relname::text)
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass('search_items') and c.relname = any($1::text[]) and `+searchIndexReadable+`), '{}'),
		`+SearchItemsSmallForm, names).Scan(&valid, &small); err != nil {
		return 0, fmt.Errorf("read which search indexes are built: %w", err)
	}
	if small {
		valid = append(valid, searchItemsSearchIndex)
	}
	for _, name := range valid {
		missing &^= searchIndexBit(name)
	}
	return missing, nil
}

// SearchIndexesBuilt is whether each index names names, each one of searchIndexes, is valid, ready
// and live on its table, read in one statement of the catalog.
func (s *Store) SearchIndexesBuilt(ctx context.Context, names ...string) (bool, error) {
	tables := make([]string, len(names))
	for i, name := range names {
		at := slices.IndexFunc(searchIndexes, func(index SearchIndex) bool { return index.Name == name })
		if at < 0 {
			return false, fmt.Errorf("%s is none of the search indexes", name)
		}
		tables[i] = searchIndexes[at].Table
	}
	var built int
	if err := s.Pool.QueryRow(ctx, `select count(*)
		from unnest($1::text[], $2::text[]) as wanted(name, on_table)
		join pg_class c on c.relname = wanted.name
		join pg_index i on i.indexrelid = c.oid
		where i.indrelid = to_regclass(wanted.on_table) and `+searchIndexReadable, names, tables).Scan(&built); err != nil {
		return false, fmt.Errorf("read whether the search indexes %s are built: %w", strings.Join(names, ", "), err)
	}
	return built == len(names), nil
}

// SearchIndexesReady is whether every one of searchIndexes is valid, ready and live on its table
// (SearchIndexesBuilt), which ends the background build's task: but search_items_search while a
// restore of search_items walks (searchItemsRestoring), which no build of this release builds then.
func (s *Store) SearchIndexesReady(ctx context.Context) (bool, error) {
	var restoring bool
	if err := s.Pool.QueryRow(ctx, `select `+searchItemsRestoring).Scan(&restoring); err != nil {
		return false, fmt.Errorf("read whether a restore of search_items walks: %w", err)
	}
	var names []string
	for _, index := range searchIndexes {
		if !restoring || index.Name != searchItemsSearchIndex {
			names = append(names, index.Name)
		}
	}
	return s.SearchIndexesBuilt(ctx, names...)
}

// SearchItemsSize is pg_total_relation_size of search_items: its heap, its TOAST and every index
// it has, in bytes, which the boot reads to decide whether it builds the search indexes before it
// serves (cmd/dispatch's searchIndexSyncLimit).
func (s *Store) SearchItemsSize(ctx context.Context) (int64, error) {
	var size int64
	if err := s.Pool.QueryRow(ctx, `select pg_total_relation_size('search_items')`).Scan(&size); err != nil {
		return 0, fmt.Errorf("read the size of search_items: %w", err)
	}
	return size, nil
}
