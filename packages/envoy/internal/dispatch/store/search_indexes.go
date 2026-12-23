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

// The indexes a search of the present reads on search_items (api/search_bm25.go), and those the
// filtered count pass reads there (searchFilteredPassIndexes), are built here, after the boot's
// migrations, and not by a migration. Built by the migration runner, they held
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
// indexBuildSettings). So a step-off boot, or envoy-dispatch migrate before a step-on rollout,
// builds them before the serving processes serve only where search_items is small, and otherwise a
// background task of the serving process builds them (cmd/dispatch/startup_search_indexes.go).
// Under load the background build can take over an hour, 3.6 to 5 times the idle-host time. A search
// of the present answers meanwhile from the indexes that are valid (MissingSearchIndexes, api's
// searchIndexesMissing), marked degraded indexes_building.

// SearchIndex names an index of search_items and its definition. Definition is the index as
// pg_get_indexdef writes it after "ON public.search_items ": the access method, the keys, the
// storage parameters and the predicate. The builder tells an index this build builds from one of
// another definition under the same name by it (buildSearchIndexes), so it is written as
// pg_get_indexdef writes it, or every build would find the index it built a stranger and build it
// again. A bm25 index's holds searchBM25ConfigMarker where its text_config goes: the builder writes
// there the literal of the configuration search_items_bm25_config() names when it builds the index,
// and compares an index's text_config by the configuration it names (searchIndexCatalogSQL), since
// pg_get_indexdef writes the option as it was given, english or 'pg_catalog.english'. Statement is
// the concurrent build of Definition under Name (searchIndexOf), with the marker unreplaced, for a
// harness that names what the builder builds (storetest's template).
type SearchIndex struct {
	Name       string
	Definition string
	Statement  string
}

// searchIndexOf is the SearchIndex of name and definition.
func searchIndexOf(name, definition string) SearchIndex {
	return SearchIndex{Name: name, Definition: definition, Statement: searchIndexStatement(name, definition)}
}

// searchIndexStatement is the concurrent build of definition, a SearchIndex's Definition, under the
// index name.
func searchIndexStatement(name, definition string) string {
	return "create index concurrently if not exists " + name + " on search_items " + definition
}

// bm25 is whether index is a bm25 index, whose definition holds searchBM25ConfigMarker.
func (index SearchIndex) bm25() bool {
	return strings.Contains(index.Definition, searchBM25ConfigMarker)
}

// searchIndexesOfThePresent are the eleven indexes a search of the present reads, in the order
// BuildSearchIndexes builds them, which is the order a search of the present gets them back in
// while they build: each step makes the search it answers fuller (api's searchBM25ReadSQL reads
// each one only once it is valid), and the cheapest
// steps come first. The btree index of each kind's newest items, seconds to build, so a query of
// conditions alone answers at once; the three over the names, seconds, so the title list finds
// issues and documents by their titles from the first minute; the five over one kind's text, the
// small kinds first and the documents' last (on the fast host the asks' and the messages' took
// seconds, the issues' 36.5 s, the comments' 105.6 s, the documents' 350.0 s), each kind's body
// list answering once its own is built; the GIN index the count reads (98.6 s), until which the
// count is that of the hits found; and last the bm25 index over every kind's text (498.6 s), until
// which the read scores each candidate on its own kind's index rather than on every kind's.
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
// k1 and b are pg_textsearch's defaults, 1.2 and 0.75.
//
// search_items_search, the GIN index of search_items' vector under each row's project and kind
// (btree_gin, migration 20261125125703), which search's count of its matches reads
// (api/search_bm25.go, searchBM25Totals), and through which the near-copy gate and the related-item
// check look up each word of an issue's text (api's duplicateScoreQuery and
// relatedKeywordCoordination). Keyed by the project and the kind first, a lookup that names one
// project's rows of a kind reads that project's entries of the word alone; keyed by the vector
// alone, it read the word's entries of every project and tested each row's project after, so a
// small project paid for the largest one's rows. A GIN index takes a condition on any of its
// columns, so a count that names no project or kind still reads it. The bm25 indexes answer the
// best matches in score order and stop; they do not count them. The count reads the items whose
// vector holds a word or meets a phrase of the query through this index, up to
// contracts.SearchTotalCap, rather than through a scan of the whole table. A query of -word
// conditions alone gives the index nothing to look up, so its count scans search_items and stops at
// contracts.SearchTotalCap matches. fastupdate is off, as on search_text_versions_search
// (20261120021308): a search never scans a pending list beside the index, and no write of the
// worker's (DrainSearchItemsQueue) pays to empty one.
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
// What a build costs. Each is CREATE INDEX CONCURRENTLY: two passes over the table's heap under
// SHARE UPDATE EXCLUSIVE, which no ordinary read or write waits on, and a wait for every older
// snapshot between them. It holds up an autovacuum, an ANALYZE or DDL of search_items while it
// runs. The pass builds in pgmigrate.IndexBuildMaintenanceWorkMem with no parallel maintenance
// worker, the settings the migration runner gives a concurrent build, since BuildSearchIndexes
// builds through the runner's own ExecNonTransactional.
var searchIndexesOfThePresent = []SearchIndex{
	searchIndexOf("search_items_kind_written_at", `USING btree (kind, written_at DESC, id)`),
	searchIndexOf("search_items_name_bm25_issue", `USING bm25 (name) `+searchBM25ConfigOption+` WHERE ((kind = 'issue'::text) AND (name <> ''::text))`),
	searchIndexOf("search_items_name_bm25_document", `USING bm25 (name) `+searchBM25ConfigOption+` WHERE ((kind = 'document'::text) AND (name <> ''::text))`),
	searchIndexOf("search_items_name_bm25", `USING bm25 (((name || ''::text))) `+searchBM25ConfigOption+` WHERE (name <> ''::text)`),
	searchIndexOf("search_items_bm25_ask", `USING bm25 (text) `+searchBM25ConfigOption+` WHERE (kind = 'ask'::text)`),
	searchIndexOf("search_items_bm25_message", `USING bm25 (text) `+searchBM25ConfigOption+` WHERE (kind = 'message'::text)`),
	searchIndexOf("search_items_bm25_issue", `USING bm25 (text) `+searchBM25ConfigOption+` WHERE (kind = 'issue'::text)`),
	searchIndexOf("search_items_bm25_comment", `USING bm25 (text) `+searchBM25ConfigOption+` WHERE (kind = 'comment'::text)`),
	searchIndexOf("search_items_bm25_document", `USING bm25 (text) `+searchBM25ConfigOption+` WHERE (kind = 'document'::text)`),
	searchIndexOf("search_items_search", `USING gin (project_key, kind, search) WITH (fastupdate=off)`),
	searchIndexOf("search_items_bm25", `USING bm25 (((text || ''::text))) `+searchBM25ConfigOption),
}

// The filtered count pass's indexes: the three on search_items, and issues_project_status on
// issues, which migration 20261223213700_issues_project_status builds, since the builder builds
// indexes of search_items alone.
const (
	searchIndexProjectKindAuthor    = "search_items_project_kind_author"
	searchIndexProjectKindWrittenAt = "search_items_project_kind_written_at"
	searchIndexProjectKindIssueKey  = "search_items_project_kind_issue_key"
	issuesProjectStatusIndex        = "issues_project_status"
)

// searchFilteredPassIndexes are the indexes on search_items through which the count pass of a
// filtered document or comment search reads the items that pass its filter: by the author's id, by
// the written time, and by the issue, whose items a status pass reads once it has read the issues
// in that status through issues_project_status. Each leads with project_key, so a pass reads the
// rows of the projects it searches alone, whatever the other projects hold. No search of the
// present reads them, so they follow the eleven, each of which keeps its place and its bit in a
// SearchIndexSet, and MissingSearchIndexes leaves them out.
var searchFilteredPassIndexes = []SearchIndex{
	searchIndexOf(searchIndexProjectKindAuthor, `USING btree (project_key, kind, ((author ->> 'id'::text)))`),
	searchIndexOf(searchIndexProjectKindWrittenAt, `USING btree (project_key, kind, written_at)`),
	searchIndexOf(searchIndexProjectKindIssueKey, `USING btree (project_key, kind, issue_key)`),
}

// searchIndexes are every index BuildSearchIndexes builds, in the order it builds them.
var searchIndexes = slices.Concat(searchIndexesOfThePresent, searchFilteredPassIndexes)

// FilteredPassIndexesCurrentSQL is a boolean SQL expression of the catalog alone: whether each of
// the filtered count pass's four indexes is valid, ready and live (searchIndexReadable). The pass
// reads it in its own statement, so it proves no count while one is missing or building, and no
// search is marked indexes_building for one.
const FilteredPassIndexesCurrentSQL = `((select count(*) from pg_index i join pg_class c on c.oid = i.indexrelid
	where ` + searchIndexReadable + `
	  and (i.indrelid = to_regclass('search_items') and c.relname in ('` + searchIndexProjectKindAuthor + `', '` + searchIndexProjectKindWrittenAt + `', '` + searchIndexProjectKindIssueKey + `')
	    or i.indrelid = to_regclass('issues') and c.relname = '` + issuesProjectStatusIndex + `')) = 4)`

// SearchIndexes is every index BuildSearchIndexes builds, in the order it builds them, for a test
// harness that names them (storetest's template, which a change to one of them must move) and a
// test that drops them.
func SearchIndexes() []SearchIndex {
	return slices.Clone(searchIndexes)
}

// PresentSearchIndexes is the eleven indexes a search of the present reads, each at the place of
// its bit in a SearchIndexSet, for a test that takes an index's bit from its place.
func PresentSearchIndexes() []SearchIndex {
	return slices.Clone(searchIndexesOfThePresent)
}

// CREATE INDEX reloptions accept literals, not expressions. The builder replaces this
// token with the schema-qualified literal read from search_items_bm25_config().
const searchBM25ConfigMarker = "__dispatch_bm25_config__"

// searchBM25ConfigOption is a bm25 index's storage parameter as pg_get_indexdef writes it, with
// searchBM25ConfigMarker in place of the literal.
const searchBM25ConfigOption = "WITH (text_config=" + searchBM25ConfigMarker + ")"

const searchBM25ConfigLiteralSQL = `select quote_literal(format('%I.%I', n.nspname, c.cfgname))
	from pg_ts_config c join pg_namespace n on n.oid = c.cfgnamespace
	where c.oid = search_items_bm25_config()`

// searchBM25Configured resolves searchBM25ConfigMarker in the definitions of one call on q, reading
// searchBM25ConfigLiteralSQL once, at the first bm25 index it meets.
type searchBM25Configured struct {
	q       Queryer
	literal string
}

// definition is index's Definition with its text_config literal in place of the marker.
func (c *searchBM25Configured) definition(ctx context.Context, index SearchIndex) (string, error) {
	if !index.bm25() {
		return index.Definition, nil
	}
	if c.literal == "" {
		if err := c.q.QueryRow(ctx, searchBM25ConfigLiteralSQL).Scan(&c.literal); err != nil {
			return "", fmt.Errorf("resolve search index text configuration: %w", err)
		}
	}
	return strings.ReplaceAll(index.Definition, searchBM25ConfigMarker, c.literal), nil
}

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

// ErrMeaningGraphBuildsRunning is what BuildSearchIndexes answers, with its completed results,
// where it finds MeaningGraphBuildsKey held before an index it is to build, drop or swap: meaning
// graph builds run, and a concurrent build of its own would wait for a running partial graph build
// up to pgmigrate.IndexBuildLockTimeout and then fail. It changes no index while they run, and its
// caller tries again later.
var ErrMeaningGraphBuildsRunning = errors.New("meaning graph builds are running (store.MeaningGraphBuildsKey is held), so the search index build stops before its next index")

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

type SearchIndexBuildOutcome string

const (
	SearchIndexBuilt        SearchIndexBuildOutcome = "built"
	SearchIndexSwapFinished SearchIndexBuildOutcome = "swap_finished"
)

// SearchIndexBuildResult distinguishes a build in this call from a swap that reused a temporary
// index already valid when the call reached it. A build includes a fresh index, an invalid index
// built again, and a replacement definition built before its swap.
type SearchIndexBuildResult struct {
	Name    string
	Outcome SearchIndexBuildOutcome
}

// BuildSearchIndexes returns completed builds and swaps in build order, including those completed
// before an error. Unchanged indexes and leftover-only cleanup have no result.
func (s *Store) BuildSearchIndexes(ctx context.Context) ([]SearchIndexBuildResult, error) {
	return s.buildSearchIndexes(ctx, searchIndexes)
}

// acquireIndexBuildSession takes a shared-pool connection and tries the session advisory key.
// If the key is held it returns held; otherwise it pins the session, disables client connection
// checks so a sent build can outlive its caller, and names the session
// MaintenanceIndexBuildApplication, so a repair gate leaves the build out (MaintenanceBackend). The
// caller releases the key and closes the connection with finishIndexBuildSession, unless a build
// outlives it: the connection never goes back to the pool, so the name reaches no other caller.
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
	if _, err := conn.Exec(ctx, `select set_config('client_connection_check_interval', '0', false), set_config('application_name', $1, false)`, MaintenanceIndexBuildApplication); err != nil {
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

// buildSearchIndexes builds each of indexes, each an index on search_items, that is not yet valid
// with its definition, in order, and returns its completed build and swap outcomes. It runs on
// one connection of the shared pool, which it ends as the migration runner ends the connection it
// holds its key on: it frees the key, then closes the connection and drops it from the pool rather
// than give it back (freeKeyThenClose), so no session state of the build reaches the pool's next
// caller. Its builds' lock watch, and a holder's diagnosis after a timed-out wait, read on a second
// connection of that pool, which they close and drop the same way (searchIndexWatchConn). So a
// build holds at most two of the shared pool's connections and none outside it, and adds no
// connection to ConnectionsPerProcess however long it waits
// (TestALongSearchIndexBuildHoldsNoConnectionOutsideItsPool).
// On its connection, it first tries SearchIndexLockKey, session-level, and returns
// ErrSearchIndexBuildHeld, building nothing, where another session holds it; it polls nothing and
// waits for nothing, so the caller decides when to try again (cmd/dispatch's boot,
// api.RunSearchIndexBuild). The session takes the runner's pinned settings (pgmigrate.PinSession),
// so each name resolves as it does for a migration, and client_connection_check_interval at 0,
// whatever a role or database default sets: with a check, Postgres ends a statement whose client
// has gone, and the build is to outlive its client (below).
//
// For each index it reads the catalog (searchIndexCatalogOn): the index of its name, whether it is
// valid, ready and live and whether pg_get_indexdef writes it as the index's Definition, and the
// indexes of a swap's two other names (searchIndexNext, searchIndexOld). One valid with its
// definition is skipped. One missing or not valid is built through the migration runner's own path
// for a concurrent build (pgmigrate.Locking.ExecNonTransactionalOutlivingCancel), which gives the
// session the runner's build settings, each stated with its reason beside pgmigrate's
// indexBuildSettings, bounds each lock wait by pgmigrate.IndexBuildLockTimeout, and first drops an
// INVALID index of the same name on search_items with DROP INDEX CONCURRENTLY:
// the leftover of a build that failed, which IF NOT EXISTS would skip over. It logs each build's
// start, and its end with how long it took, and after a bm25 build over a search_items that held a
// row when its first bm25 build began (or as it leaves such a build to run on past ctx's end),
// searchIndexBM25RepackLine at ERROR. A build that fails releases the key and connection,
// diagnoses any timed-out wait, then returns its error with the results completed before it; the next
// call drops the INVALID index it left and builds it again. Before it changes an index, it reads
// whether a session holds MeaningGraphBuildsKey, and while one does it changes nothing more and
// answers ErrMeaningGraphBuildsRunning: it holds its own key before that read and a graph build
// takes MeaningGraphBuildsKey before it reads whether this key is held, so of the two, started
// together, one sees the other.
//
// One valid with another definition, as on a database an earlier build booted where this build
// changes the index, is replaced under its own name, since a search of either build reads it by
// that name and reads around it where the name is missing (api's searchBM25CountIndex): the call
// builds the definition under searchIndexNext by the same path while the old index serves, moves
// the old index off the name and the new one onto it in one transaction (swapSearchIndex), and
// drops the old one concurrently (dropSearchIndex). A builder that tells an index by its name
// alone, as the earlier build's does, then finds the name valid and builds nothing. A later call
// that finds the new index valid under searchIndexNext moves it onto the name without building it
// again, and one that finds an index there not valid, or of another definition, drops it and
// builds it again; an index under searchIndexOld, or under searchIndexNext beside one of the right
// definition under the name, it drops. Two bm25 indexes of one column stand valid side by side
// only between the new one's build and the swap's commit, where pg_textsearch refuses a read whose
// planner chose the other (SQLSTATE 42809). After each statement that changes the catalog it runs
// the test hook searchIndexHooks.afterStatement.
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
func (s *Store) buildSearchIndexes(ctx context.Context, indexes []SearchIndex) (built []SearchIndexBuildResult, err error) {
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
	locking := s.IndexBuildLocking()
	configured := searchBM25Configured{q: conn}
	// heldRows is whether search_items held a row when the first bm25 build of this call began,
	// read once, before that build (searchIndexBM25RepackLine).
	var heldRows, readRows bool
	for _, index := range indexes {
		catalog, err := searchIndexCatalogOn(ctx, conn, index)
		if err != nil {
			return built, err
		}
		if !catalog.settled() {
			running, err := advisoryKeyHeld(ctx, conn, MeaningGraphBuildsKey)
			if err != nil {
				return built, fmt.Errorf("read whether meaning graph builds run: %w", err)
			}
			if running {
				return built, ErrMeaningGraphBuildsRunning
			}
		}
		swap := catalog.current == searchIndexValid && !catalog.currentDefined
		keepNext := swap && catalog.nextBuilt()
		for _, leftover := range catalog.leftovers(index.Name, keepNext) {
			if err := s.dropSearchIndex(ctx, conn, locking, leftover); err != nil {
				failedIndex = index.Name
				return built, err
			}
		}
		if catalog.current == searchIndexValid && catalog.currentDefined {
			continue
		}
		target := index.Name
		if swap {
			target = searchIndexNext(index.Name)
		}
		bm25 := index.bm25()
		if bm25 && !readRows {
			if err := conn.QueryRow(ctx, `select exists (select from search_items)`).Scan(&heldRows); err != nil {
				return built, fmt.Errorf("read whether search_items holds rows: %w", err)
			}
			readRows = true
		}
		if !keepNext {
			definition, err := configured.definition(ctx, index)
			if err != nil {
				return built, err
			}
			statement := searchIndexStatement(target, definition)
			started := time.Now()
			slog.Info("dispatch: building a search index", "index", target, "leftover", !swap && catalog.current == searchIndexLeftover)
			migration := pgmigrate.Migration{Name: "search index " + target, SQL: statement, NonTransactional: true}
			// A build that meets a maintenance rebuild in a deadlock is tried again, so its watch gives
			// way (pgmigrate.DeadlockWithMaintenanceError); a build left to outlive ctx ends the retries.
			buildErr := locking.RetryMaintenanceDeadlocks(ctx, migration.Name, func(ctx context.Context) error {
				var err error
				outlived, err = s.buildOutlivingContext(ctx, pooled, target, "search_items", func(sent func()) error {
					return locking.ExecNonTransactionalOutlivingCancel(ctx, conn, migration, nil, sent)
				})
				return err
			})
			if buildErr != nil {
				if outlived {
					if bm25 && heldRows {
						slog.Error(searchIndexBM25RepackLine, "index", target, "defect", searchBM25HOTRootDefect, "procedure", searchBM25RepackProcedure)
					}
					return built, fmt.Errorf("build the search index %s: %w", target, buildErr)
				}
				failedIndex = target
				return built, buildErr
			}
			slog.Info("dispatch: built a search index", "index", target, "took", time.Since(started).String())
			if bm25 && heldRows {
				slog.Error(searchIndexBM25RepackLine, "index", target, "defect", searchBM25HOTRootDefect, "procedure", searchBM25RepackProcedure)
			}
			if err := s.afterSearchIndexStatement(ctx, statement); err != nil {
				failedIndex = target
				return built, err
			}
		}
		if swap {
			if err := s.swapSearchIndex(ctx, conn, locking, index.Name); err != nil {
				failedIndex = index.Name
				return built, err
			}
		}
		outcome := SearchIndexBuilt
		if keepNext {
			outcome = SearchIndexSwapFinished
		}
		built = append(built, SearchIndexBuildResult{Name: index.Name, Outcome: outcome})
	}
	return built, nil
}

// searchIndexNext is the name buildSearchIndexes builds a new definition of the index name under
// while the index of that name serves, and searchIndexOld the name it moves that index to before it
// drops it (swapSearchIndex).
func searchIndexNext(name string) string { return name + "_next" }

func searchIndexOld(name string) string { return name + "_old" }

// searchIndexSwapStatements are the two statements of swapSearchIndex's transaction, in order: the
// index of name moves to searchIndexOld, and the one under searchIndexNext takes the name.
func searchIndexSwapStatements(name string) []string {
	return []string{
		"alter index " + name + " rename to " + searchIndexOld(name),
		"alter index " + searchIndexNext(name) + " rename to " + name,
	}
}

// swapSearchIndex moves the index of name off its name, to searchIndexOld, and the index valid
// under searchIndexNext onto it, in one transaction on conn, then drops the old one
// (dropSearchIndex). A reader of search_items finds an index of the name at every moment: until the
// commit the catalog it reads holds the old index there, and from the commit the new one. Each
// rename takes SHARE UPDATE EXCLUSIVE on its index alone, which no read or write of the table waits
// on, and the transaction runs under the runner's settings (pgmigrate.Locking.Pin), its lock waits
// bounded by the store's Timeout. A swap cut short before its commit leaves the new index under
// searchIndexNext and the old one under the name, and one cut short after it leaves the old one
// under searchIndexOld, each for the next call (buildSearchIndexes).
func (s *Store) swapSearchIndex(ctx context.Context, conn *pgx.Conn, locking pgmigrate.Locking, name string) (err error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the swap of the search index %s: %w", name, err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback(ctx)
		}
	}()
	if err := locking.Pin(ctx, tx); err != nil {
		return fmt.Errorf("pin the swap of the search index %s: %w", name, err)
	}
	for _, statement := range searchIndexSwapStatements(name) {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("swap the search index %s: %s: %w", name, statement, err)
		}
		if err := s.afterSearchIndexStatement(ctx, statement); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the swap of the search index %s: %w", name, err)
	}
	slog.Info(searchIndexSwappedLine, "index", name, "replaced", searchIndexOld(name))
	if err := s.afterSearchIndexStatement(ctx, "commit"); err != nil {
		return err
	}
	return s.dropSearchIndex(ctx, conn, locking, searchIndexOld(name))
}

// dropSearchIndex drops the index name of search_items on conn through the runner's concurrent drop
// (pgmigrate.Locking.ExecIndexDrop), which holds off no read or write of the table and bounds each
// of its lock waits by pgmigrate.IndexBuildLockTimeout; a drop cut short leaves the index standing,
// not valid, for the next call to drop. The caller holds SearchIndexLockKey, so no other search
// index build of the table runs for the drop to queue behind (RetireIndexes says what that costs
// the build).
func (s *Store) dropSearchIndex(ctx context.Context, conn *pgx.Conn, locking pgmigrate.Locking, name string) error {
	started := time.Now()
	slog.Info(searchIndexDroppingLine, "index", name)
	if err := locking.ExecIndexDrop(ctx, conn, pgmigrate.IndexDrop{Name: "search index " + name, Index: name}, nil); err != nil {
		return err
	}
	slog.Info(searchIndexDroppedLine, "index", name, "took", time.Since(started).String())
	return s.afterSearchIndexStatement(ctx, "drop index concurrently if exists "+name)
}

// The lines buildSearchIndexes writes for a swap: the new index moved onto the name, and each drop
// of an index under one of a swap's other names, its start and its end.
const (
	searchIndexSwappedLine  = "dispatch: moved a search index of this build's definition onto its name; the index it replaced is dropped next"
	searchIndexDroppingLine = "dispatch: dropping a search index a swap of definitions replaced or left"
	searchIndexDroppedLine  = "dispatch: dropped a search index a swap of definitions replaced or left"
)

// searchIndexHooks are the store's test hooks a search index build runs (Store.searchIndexHooks),
// each nil in production.
type searchIndexHooks struct {
	// afterStatement runs after each statement buildSearchIndexes sends that changes search_items'
	// indexes, given that statement: a build, a drop, each rename of a swap's transaction, and its
	// commit. The build waits for it, so a test reads the table there from a connection of its own;
	// its error ends the call as that statement's own would.
	afterStatement func(ctx context.Context, statement string) error
}

// afterSearchIndexStatement runs the afterStatement hook a test set, and nothing where none is set.
func (s *Store) afterSearchIndexStatement(ctx context.Context, statement string) error {
	if s.searchIndexHooks.afterStatement == nil {
		return nil
	}
	return s.searchIndexHooks.afterStatement(ctx, statement)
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
// comment names. Until the backend ends, the process holds its connection outside the pool, past
// ConnectionsPerProcess, as Pool.Close's detachStoppedPasses lets a stopped lease pass hold one:
// one for the search index build, and one for each meaning graph build in flight, at most twice
// DISPATCH_MEANING_GRAPH_BUILD_CPUS; only once ctx has ended, which is the process stopping.
func (s *Store) buildOutlivingContext(ctx context.Context, pooled *pgxpool.Conn, name, table string, exec func(func()) error) (outlived bool, err error) {
	conn := pooled.Conn()
	backend := conn.PgConn().PID()
	sent := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- exec(func() { close(sent) }) }()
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

// IndexBuildLocking is the lock discipline the store's own concurrent index builds and drops run
// under: the store's (locking), its give-way among it (WithGiveWay), with the lock watch and a
// holder's diagnosis reading on a second connection of the shared pool (searchIndexWatchConn), so
// a build or a drop adds no connection to ConnectionsPerProcess.
func (s *Store) IndexBuildLocking() pgmigrate.Locking {
	locking := s.locking
	locking.WatchConn = s.searchIndexWatchConn
	return locking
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

// searchIndexCatalog is what the catalog holds on search_items of one of searchIndexes: the index of
// its name (current) and the indexes of a swap's other names (next, old), each as a
// searchIndexCondition, and whether pg_get_indexdef writes current and next as the index's
// definition (currentDefined, nextDefined).
type searchIndexCatalog struct {
	current, next, old          searchIndexCondition
	currentDefined, nextDefined bool
}

// nextBuilt is whether a swap's new index stands valid under searchIndexNext with the definition.
func (c searchIndexCatalog) nextBuilt() bool {
	return c.next == searchIndexValid && c.nextDefined
}

// settled is whether the index stands valid under its name with the definition and nothing stands
// under a swap's other names: whether buildSearchIndexes has nothing to do for it.
func (c searchIndexCatalog) settled() bool {
	return c.current == searchIndexValid && c.currentDefined && c.next == searchIndexMissing && c.old == searchIndexMissing
}

// leftovers are the indexes under a swap's other names of the index name that buildSearchIndexes
// drops before it goes on: the one under searchIndexOld, and the one under searchIndexNext unless
// keepNext, where a swap takes it.
func (c searchIndexCatalog) leftovers(name string, keepNext bool) []string {
	var drops []string
	if c.old != searchIndexMissing {
		drops = append(drops, searchIndexOld(name))
	}
	if c.next != searchIndexMissing && !keepNext {
		drops = append(drops, searchIndexNext(name))
	}
	return drops
}

// searchIndexCatalogSQL reads each index on search_items whose name $1 holds: its name, whether it
// is valid, ready and live, and whether it is the definition $2 under its own name. That is
// whether pg_get_indexdef writes it so, with the value of its text_config in place of
// searchBM25ConfigMarker, and whether that text_config, where it has one, names the configuration
// search_items_bm25_config() names, compared as a regconfig: an index built with text_config=english,
// as production's are, and one built with 'pg_catalog.english', as the builder writes it, are the
// same index.
const searchIndexCatalogSQL = `select c.relname::text, ` + searchIndexReadable + `,
		regexp_replace(pg_get_indexdef(i.indexrelid), 'text_config=(''[^'']*''|[^,) ]+)', 'text_config=` + searchBM25ConfigMarker + `')
			= format('CREATE INDEX %I ON public.search_items %s', c.relname, $2::text)
		and coalesce((select o.option_value::regconfig = search_items_bm25_config()
			from pg_options_to_table(c.reloptions) o where o.option_name = 'text_config'), true)
	from pg_index i join pg_class c on c.oid = i.indexrelid
	where i.indrelid = to_regclass('search_items') and c.relname = any($1::text[])`

// searchIndexCatalogOn reads, on q, the searchIndexCatalog of index.
func searchIndexCatalogOn(ctx context.Context, q Queryer, index SearchIndex) (searchIndexCatalog, error) {
	name := index.Name
	next, old := searchIndexNext(name), searchIndexOld(name)
	rows, err := q.Query(ctx, searchIndexCatalogSQL, []string{name, next, old}, index.Definition)
	if err != nil {
		return searchIndexCatalog{}, fmt.Errorf("read the catalog's state of index %s: %w", name, err)
	}
	var catalog searchIndexCatalog
	var relname string
	var readable, defined bool
	if _, err := pgx.ForEachRow(rows, []any{&relname, &readable, &defined}, func() error {
		condition := searchIndexLeftover
		if readable {
			condition = searchIndexValid
		}
		switch relname {
		case name:
			catalog.current, catalog.currentDefined = condition, defined
		case next:
			catalog.next, catalog.nextDefined = condition, defined
		case old:
			catalog.old = condition
		}
		return nil
	}); err != nil {
		return searchIndexCatalog{}, fmt.Errorf("read the catalog's state of index %s: %w", name, err)
	}
	return catalog, nil
}

// SearchIndexSet is a set of searchIndexesOfThePresent, one bit for each, at its place in that
// list: the indexes MissingSearchIndexes reads missing or not valid, which a search of the present
// reads around, and the zero set where every one is built.
type SearchIndexSet uint32

// searchIndexBit is the bit of the index name in a SearchIndexSet, and 0 for a name that is none of
// searchIndexesOfThePresent.
func searchIndexBit(name string) SearchIndexSet {
	at := slices.IndexFunc(searchIndexesOfThePresent, func(index SearchIndex) bool { return index.Name == name })
	if at < 0 {
		return 0
	}
	return 1 << at
}

// Has is whether the set holds the index name, one of searchIndexesOfThePresent; no set holds
// another name.
func (set SearchIndexSet) Has(name string) bool {
	return set&searchIndexBit(name) != 0
}

// MissingSearchIndexes reads, in one statement of the catalog, which of searchIndexesOfThePresent
// are not on search_items valid, ready and live, which is when a search of the present can read
// them: none where every one is built (the zero set), and every one where search_items is not
// there. A search of the present reads around the ones it answers (api's searchIndexesMissing). It
// leaves out the filtered count pass's indexes, which no search of the present reads, so a missing
// one marks no search indexes_building (FilteredPassIndexesCurrentSQL).
func (s *Store) MissingSearchIndexes(ctx context.Context) (SearchIndexSet, error) {
	names := make([]string, len(searchIndexesOfThePresent))
	for i, index := range searchIndexesOfThePresent {
		names[i] = index.Name
	}
	var valid []string
	if err := s.Pool.QueryRow(ctx, `select coalesce(array_agg(c.relname::text), '{}')
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass('search_items') and c.relname = any($1::text[]) and `+searchIndexReadable,
		names).Scan(&valid); err != nil {
		return 0, fmt.Errorf("read which search indexes are built: %w", err)
	}
	missing := SearchIndexSet(1)<<len(searchIndexesOfThePresent) - 1
	for _, name := range valid {
		missing &^= searchIndexBit(name)
	}
	return missing, nil
}

// SearchIndexesReady is whether BuildSearchIndexes has nothing to do: each of searchIndexes is on
// search_items valid, ready and live under its name with the definition this build builds, and no
// index stands under a swap's other names (searchIndexCatalog's settled). The boot builds nothing
// where it holds, and the background build's task ends on it; a search of the present reads an
// index of another definition under the name all the same (MissingSearchIndexes).
func (s *Store) SearchIndexesReady(ctx context.Context) (bool, error) {
	for _, index := range searchIndexes {
		catalog, err := searchIndexCatalogOn(ctx, s.Pool, index)
		if err != nil || !catalog.settled() {
			return false, err
		}
	}
	return true, nil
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
