package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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
// backend; where one of its lock waits outlasts pgmigrate.IndexBuildLockTimeout (55P03); where a
// statement_timeout the session takes from a role or database default runs out; and where the
// build fails with an error of its own. So the boot builds them before it serves only where
// search_items is small, and otherwise a background task of the serving process builds them
// (cmd/dispatch/startup_search_indexes.go), and a search of the present refuses until all eleven
// are valid (SearchIndexesReady, api's searchIndexesReady).
// The same build builds the two binary meaning graphs of embeddings after them (meaningIndexes),
// which no search waits for, and loses one in the same cases.

// SearchIndex is one index BuildSearchIndexes builds: its name; its definition, what follows the
// name in its CREATE INDEX up to its predicate (its table, method, key and options); and its
// predicate, the rows a partial index holds, "" for one over every row. Both its statements are
// made from them (Statement, InTransaction), and a build that sizes its memory counts the rows the
// predicate holds (buildSearchIndexGroups). Each of searchIndexes is on search_items and each of
// meaningIndexes on embeddings (searchIndexGroup).
type SearchIndex struct {
	Name       string
	definition string
	predicate  string
}

// Statement is the statement that builds the index concurrently, whose IF NOT EXISTS skips an
// index already built.
func (index SearchIndex) Statement() string {
	return "create index concurrently if not exists " + index.Name + "\n    " + index.definition + index.where() + ";"
}

// InTransaction is the index's statement as a transaction can run it: CREATE INDEX with neither
// CONCURRENTLY, which Postgres refuses inside a transaction block, nor IF NOT EXISTS, for a caller
// that has dropped the index and builds it again in one (dispatch-seed's writeEmbeddings).
func (index SearchIndex) InTransaction() string {
	return "create index " + index.Name + "\n    " + index.definition + index.where()
}

// where is the index's predicate as its statements carry it, "" for an index over every row.
func (index SearchIndex) where() string {
	if index.predicate == "" {
		return ""
	}
	return "\n    where " + index.predicate
}

// searchIndexGroup is the indexes BuildSearchIndexes builds on one table, which the catalog reads
// of them name (searchIndexState, indexesReady), and buildMemory, which sizes the
// maintenance_work_mem the session sets before each of their builds from the rows the index will
// hold, those of the table its predicate holds, which the build counts on its connection
// (indexRows); nil for the runner's own (pgmigrate.IndexBuildMaintenanceWorkMem).
type searchIndexGroup struct {
	table       string
	indexes     []SearchIndex
	buildMemory func(rows int64) string
}

// The two groups, in the order BuildSearchIndexes builds them: the indexes a search of the present
// reads on search_items, and then the binary meaning graphs of embeddings, each under the memory
// its rows need (meaningGraphBuildMemoryOf). The keyword group is first, so no setting of the
// second reaches a build of the first.
var (
	keywordIndexGroup = searchIndexGroup{"search_items", searchIndexes, nil}
	meaningIndexGroup = searchIndexGroup{"embeddings", meaningIndexes, meaningGraphBuildMemoryOf(meaningGraphElementBytes)}
)

// searchIndexes are the eleven indexes, in the order BuildSearchIndexes builds them: the partial
// indexes the scans read, one a kind, first, so the indexes a search reads most directly are
// built soonest; then the two over every kind, whose statistics alone the read scores on; then
// the GIN index the count reads; and last the btree index of each kind's newest items.
//
// The five over the text of one kind (search_items_bm25_<kind>). The body list holds the best
// contracts.SearchKindDepth matches of each kind the search asks for. One index over every kind
// answers its best matches whatever their kind, and a kind it holds few of among a common word's
// matches is then filtered out row by row: on a corpus of 74,500 items where every item held the
// words, reading 100 asks through it read and dropped 72,400 other rows and took 440 ms, where the
// asks' own index answers them in its first 100. Each index is partial on its kind, so a query
// names it by name, as a partial bm25 index needs (to_bm25query's second argument), and repeats
// its predicate. Its scores are on its own kind's corpus statistics, so the read orders the five
// lists' hits together by their scores on search_items_bm25, the index over every kind
// (searchBM25ReadSQL), which no list scans.
//
// The two over the names of issues and of documents (search_items_name_bm25_<kind>), which the
// title list reads for those kinds, as the body list reads one index a kind. An issue's title and
// a document's name say what the item is about, so a match there should weigh more than one in a
// body. Within one BM25 index the name is a few words of a longer text, and length normalisation
// lets a two-word message holding the word score level with an issue titled with it. Fused by
// rank, an item whose title holds the query takes a place in this list too, so it stands above an
// item the body list alone holds at the same place. A comment, an ask and a message leave the name
// empty (searchItemSources), so each index is partial on a non-empty name. Their hits are ordered
// together by their scores on search_items_name_bm25, the index over every name, which no list
// scans.
//
// search_items_bm25, over every item's text, and search_items_name_bm25, over every non-empty
// name, are what the read scores every candidate on, so the scores of an issue, a document and a
// comment compare; no list scans either, and their statistics are what they are for. The text
// opens with the item's name where it has one: an issue's key and title, a document's name and
// slug. Each indexes the expression `text || ”` or `name || ”` and not the column: a list's scan
// orders by `s.text <@>` and names its kind's partial index, and pg_textsearch refuses a statement
// whose planner chose another bm25 index of the same column (SQLSTATE 42809, "query specifies
// index ... but planner chose index ..."), as a planner did on a small table with an index over
// the column. No scan orders by the expression, so no planner chooses these, and scoring a text
// on one reads its statistics all the same: 300 items scored on it and on an index of the column
// answered the same scores. The configuration of every bm25 index is 'english', the one every
// search column is built with; k1 and b are pg_textsearch's defaults, 1.2 and 0.75.
//
// search_items_search, the GIN index of search_items' vector, which search's count of its matches
// reads (api/search_bm25.go, searchBM25Totals). The bm25 indexes answer the best matches in score
// order and stop; they do not count them. The count reads the items whose vector holds a word or
// meets a phrase of the query through this index, up to contracts.SearchTotalCap, rather than
// through a scan of the whole table. A query of -word conditions alone gives the index nothing to
// look up, so its count scans search_items and stops at contracts.SearchTotalCap matches.
// fastupdate is off, as on search_text_versions_search (20261120021308): a search never scans a
// pending list beside the index, and no write of the worker's (DrainSearchItemsQueue) pays to empty
// one.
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
var searchIndexes = []SearchIndex{
	{"search_items_bm25_issue", `on search_items using bm25 (text)
    with (text_config = 'english')`, `kind = 'issue'`},
	{"search_items_bm25_document", `on search_items using bm25 (text)
    with (text_config = 'english')`, `kind = 'document'`},
	{"search_items_bm25_comment", `on search_items using bm25 (text)
    with (text_config = 'english')`, `kind = 'comment'`},
	{"search_items_bm25_ask", `on search_items using bm25 (text)
    with (text_config = 'english')`, `kind = 'ask'`},
	{"search_items_bm25_message", `on search_items using bm25 (text)
    with (text_config = 'english')`, `kind = 'message'`},
	{"search_items_name_bm25_issue", `on search_items using bm25 (name)
    with (text_config = 'english')`, `kind = 'issue' and name <> ''`},
	{"search_items_name_bm25_document", `on search_items using bm25 (name)
    with (text_config = 'english')`, `kind = 'document' and name <> ''`},
	{"search_items_bm25", `on search_items using bm25 ((text || ''))
    with (text_config = 'english')`, ``},
	{"search_items_name_bm25", `on search_items using bm25 ((name || ''))
    with (text_config = 'english')`, `name <> ''`},
	{"search_items_search", `on search_items using gin (search) with (fastupdate = off)`, ``},
	{"search_items_kind_written_at", `on search_items (kind, written_at desc, id)`, ``},
}

// SearchIndexes is every index BuildSearchIndexes builds on search_items, the indexes a search of
// the present reads, in the order it builds them, for a test harness that names them (storetest's
// template, which a change to one of them must move) and a test that drops them. MeaningIndexes
// is the rest of what it builds.
func SearchIndexes() []SearchIndex {
	return slices.Clone(searchIndexes)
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

// searchIndexKeyName is how an error names SearchIndexLockKey.
const searchIndexKeyName = "the search index build's advisory lock"

// searchIndexBuildOutlivedLine is the INFO line buildOutlivingContext writes where ctx ended once
// the build's statement was sent and the build runs on, with the index, its table and the build's
// backend.
const searchIndexBuildOutlivedLine = "dispatch: the search index build runs on past this process's stop; its backend finishes the index and then frees the build's advisory lock"

// searchIndexOutlivedBuildFailedLine is the ERROR line buildOutlivingContext writes where a build
// that ran on past ctx's end failed, while the process still runs, with the index, its table, the
// build's backend and the error.
const searchIndexOutlivedBuildFailedLine = "dispatch: the search index build that ran on past this process's stop failed; the next build drops the INVALID index it left and builds it again"

// BuildSearchIndexes builds each of searchIndexes, and then each of meaningIndexes, that is not
// yet valid, in order, and answers the names of those it built (buildSearchIndexGroups).
func (s *Store) BuildSearchIndexes(ctx context.Context) ([]string, error) {
	return s.BuildSearchIndexesOn(ctx, SearchItemsTable|EmbeddingsTable)
}

// SearchIndexTables is a set of the tables whose indexes BuildSearchIndexes builds:
// SearchItemsTable, for searchIndexes, and EmbeddingsTable, for the binary graphs (meaningIndexes).
type SearchIndexTables uint8

const (
	SearchItemsTable SearchIndexTables = 1 << iota
	EmbeddingsTable
)

// BuildSearchIndexesOn is BuildSearchIndexes over the indexes of tables alone, in the same order
// and under the same key, for a boot that decides for each table whether it builds its indexes
// before it serves (cmd/dispatch's buildSearchIndexesAtBoot).
func (s *Store) BuildSearchIndexesOn(ctx context.Context, tables SearchIndexTables) ([]string, error) {
	var groups []searchIndexGroup
	if tables&SearchItemsTable != 0 {
		groups = append(groups, keywordIndexGroup)
	}
	if tables&EmbeddingsTable != 0 {
		groups = append(groups, meaningIndexGroup)
	}
	return s.buildSearchIndexGroups(ctx, groups)
}

// buildSearchIndexGroups builds each index of groups that is not yet valid, in their order, and
// answers the names of those it built. It runs on one connection of the shared pool, which it
// ends as the migration runner ends the connection it holds its key on: it frees the key, then
// closes the connection and drops it from the pool rather than give it back (freeKeyThenClose),
// so no session state of the build reaches the pool's next caller. Its builds' lock watch, and a
// holder's diagnosis after a timed-out wait, read on a second connection of that pool, which they
// close and drop the same way (searchIndexWatchConn). So a build holds at most two of the shared
// pool's connections and none outside it, and adds no connection to ConnectionsPerProcess however
// long it waits (TestALongSearchIndexBuildHoldsNoConnectionOutsideItsPool). On its connection, it
// first tries SearchIndexLockKey, session-level, and returns ErrSearchIndexBuildHeld, building
// nothing, where another session holds it; it polls nothing and waits for nothing, so the caller
// decides when to try again (cmd/dispatch's boot, api.RunSearchIndexBuild). The session takes the
// runner's pinned settings (pgmigrate.PinSession), so each name resolves as it does for a
// migration, and client_connection_check_interval at 0, whatever a role or database default sets:
// with a check, Postgres ends a statement whose client has gone, and the build is to outlive its
// client (below).
//
// For each index it reads the catalog (searchIndexState): one valid and ready is skipped; any other
// is built through the migration runner's own path for a concurrent build
// (pgmigrate.Locking.ExecNonTransactionalOutlivingCancel), which gives the session the runner's
// build settings (maintenance_work_mem at pgmigrate.IndexBuildMaintenanceWorkMem or the session's
// own, whichever is larger, no parallel maintenance worker, client_min_messages at error, each lock
// wait bounded by pgmigrate.IndexBuildLockTimeout) and first drops an INVALID index of the same
// name on the index's table with DROP INDEX CONCURRENTLY: the leftover of a build that failed,
// which IF NOT EXISTS would skip over. Before each build of a group that sizes its builds
// (searchIndexGroup's buildMemory, the binary graphs' meaningGraphBuildMemoryOf) it sets the
// session's maintenance_work_mem to that size, which the runner keeps since it is the larger. It
// logs each build's start, and its end with how long it took. A build that fails returns its error
// at once, with the names built before it; the next call drops the INVALID index it left and
// builds it again. So a graph whose build fails leaves every one of searchIndexes built before it,
// and a search of the present reads them while the next call builds the graph again.
//
// It frees the key before it closes the connection, so the key is free when it returns; a try
// another session's key refused takes nothing, so its connection goes back to the pool. Where ctx
// ends once a build's CREATE INDEX CONCURRENTLY is sent, as the process's shutdown ends it, the
// build goes on (buildOutlivingContext), a keyword index's and a binary graph's alike: the
// statement runs on with no CancelRequest sent, and its connection leaves the pool to it, so the
// backend finishes the build and its index turns valid, as a killed process's backend does, and
// holds the key until it ends. Where ctx ends before the statement is sent, the call ends as any
// failed build does, and nothing runs on. The key and the lock, the leftover's drop, the count and
// the settings and the catalog's reads stay on ctx and its cancellation. A deploy in mid-build then
// costs the build nothing, but in the cases the package's first comment names: the next process
// finds the key held until the backend has finished, and then the index built.
func (s *Store) buildSearchIndexGroups(ctx context.Context, groups []searchIndexGroup) (built []string, err error) {
	pooled, err := s.Pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("take a connection for the search index build: %w", err)
	}
	conn := pooled.Conn()
	var granted bool
	if err := conn.QueryRow(ctx, "select pg_try_advisory_lock($1)", pgx.QueryExecModeExec, SearchIndexLockKey).Scan(&granted); err != nil {
		// As the migration runner's failed lock (inMigrationLockTx): the key may have been
		// granted, and no unlock can tell, so the close alone ends it.
		s.closeAndDrop(ctx, pooled)
		return nil, fmt.Errorf("try the search index build's advisory lock: %w", err)
	}
	if !granted {
		pooled.Release()
		return nil, ErrSearchIndexBuildHeld
	}
	// A build that outlives ctx keeps the connection, and with it the key, until it has ended.
	var outlived bool
	defer func() {
		if outlived {
			return
		}
		if keyErr := s.freeKeyThenClose(ctx, pooled, SearchIndexLockKey, searchIndexKeyName); keyErr != nil {
			err = errors.Join(err, keyErr)
		}
	}()
	if err := s.locking.PinSession(ctx, conn); err != nil {
		return nil, fmt.Errorf("pin the search index build's session: %w", err)
	}
	if _, err := conn.Exec(ctx, "set client_connection_check_interval = 0"); err != nil {
		return nil, fmt.Errorf("turn off the search index build's client connection check: %w", err)
	}
	locking := s.locking
	locking.WatchConn = s.searchIndexWatchConn
	for _, group := range groups {
		for _, index := range group.indexes {
			state, err := searchIndexState(ctx, conn, group.table, index.Name)
			if err != nil {
				return built, err
			}
			if state == searchIndexValid {
				continue
			}
			started := time.Now()
			building := []any{"index", index.Name, "table", group.table, "leftover", state == searchIndexLeftover}
			if group.buildMemory != nil {
				rows, err := indexRows(ctx, conn, group.table, index)
				if err != nil {
					return built, err
				}
				memory := group.buildMemory(rows)
				// Session-level, so the runner's restore after the build leaves it for the group's
				// next build, which sets its own; the builds' connection is closed once they end
				// (freeKeyThenClose).
				if _, err := conn.Exec(ctx, "select set_config('maintenance_work_mem', $1, false)", memory); err != nil {
					return built, fmt.Errorf("set the maintenance_work_mem of the search index %s: %w", index.Name, err)
				}
				building = append(building, "rows", rows, "maintenance_work_mem", memory)
			}
			slog.Info("dispatch: building a search index", building...)
			var buildErr error
			outlived, buildErr = s.buildOutlivingContext(ctx, pooled, locking, group.table, index)
			if buildErr != nil {
				return built, fmt.Errorf("build the search index %s: %w", index.Name, buildErr)
			}
			slog.Info("dispatch: built a search index", "index", index.Name, "table", group.table, "took", time.Since(started).String())
			built = append(built, index.Name)
		}
	}
	return built, nil
}

// indexRows counts the rows of table that index will hold, those its predicate holds, on conn: the
// count that sizes a build of a group that sizes its builds (searchIndexGroup's buildMemory). It
// reads the predicate the index's statements carry, so it counts what the build will index.
func indexRows(ctx context.Context, conn *pgx.Conn, table string, index SearchIndex) (int64, error) {
	count := "select count(*) from " + table
	if index.predicate != "" {
		count += " where " + index.predicate
	}
	var rows int64
	if err := conn.QueryRow(ctx, count).Scan(&rows); err != nil {
		return 0, fmt.Errorf("count the rows of the search index %s: %w", index.Name, err)
	}
	return rows, nil
}

// buildOutlivingContext builds index, on table, on pooled's connection
// (locking.ExecNonTransactionalOutlivingCancel) and answers its error. Until the build's CREATE
// INDEX CONCURRENTLY is sent, every step runs on ctx, so ctx's end ends the call, and it waits for
// that end and answers it. Where ctx ends once the statement is sent, it leaves the build to run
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
// it once the build has returned, which ends the session and frees the key; it logs the build's
// error first, at ERROR (searchIndexOutlivedBuildFailedLine). A process that exits first, as a
// shutdown does, ends that goroutine with it, and the kernel closes the socket, which sends
// Postgres no CancelRequest. Postgres learns of the close only when it reads from the client or
// writes to it: client_connection_check_interval at 0 (buildSearchIndexGroups) has it read nothing,
// and client_min_messages at error (pgmigrate's build settings) has the build send no NOTICE or
// WARNING, so its first write is the build's answer, once the index is valid and committed. The
// backend then ends, freeing the key. The build is still lost in the cases the package's first
// comment names. Until the backend ends, the process holds one connection outside the pool, past
// ConnectionsPerProcess, as Pool.Close's detachStoppedPasses lets a stopped lease pass hold one:
// only once ctx has ended, which is the process stopping.
func (s *Store) buildOutlivingContext(ctx context.Context, pooled *pgxpool.Conn, locking pgmigrate.Locking, table string, index SearchIndex) (outlived bool, err error) {
	conn := pooled.Conn()
	backend := conn.PgConn().PID()
	build := pgmigrate.Migration{Name: "search index " + index.Name, SQL: index.Statement(), NonTransactional: true}
	sent := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- locking.ExecNonTransactionalOutlivingCancel(ctx, conn, build, nil, func() { close(sent) })
	}()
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
	slog.Info(searchIndexBuildOutlivedLine, "index", index.Name, "table", table, "pid", backend)
	go func() {
		if err := <-done; err != nil {
			slog.Error(searchIndexOutlivedBuildFailedLine, "index", index.Name, "table", table, "pid", backend, "error", err)
		}
		closing, cancel := context.WithTimeout(context.Background(), cmp.Or(s.locking.Timeout, pgmigrate.LockTimeout))
		defer cancel()
		_ = conn.Close(closing)
	}()
	return true, ctx.Err()
}

// searchIndexWatchConn is where BuildSearchIndexes' lock watch, and a holder's diagnosis after a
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
// no caller of the pool waits for the build, whose SHARE UPDATE EXCLUSIVE no read or write of
// search_items waits on. The release gives the connection back once the watch or the diagnosis has
// closed it, so the pool drops it: closeAndDrop's protocol, which ends the builds' own connection
// too, with the close pgmigrate's own.
func (s *Store) searchIndexWatchConn(ctx context.Context) (*pgx.Conn, func(), error) {
	waiting, cancel := s.clk().WithTimeout(ctx, cmp.Or(s.locking.Timeout, pgmigrate.LockTimeout))
	defer cancel()
	pooled, err := s.Pool.Acquire(waiting)
	if err != nil {
		return nil, nil, fmt.Errorf("take a connection of the shared pool for the search index build's lock watch: %w", err)
	}
	return pooled.Conn(), pooled.Release, nil
}

// searchIndexCondition is what the catalog holds of one index BuildSearchIndexes builds.
type searchIndexCondition int

const (
	// searchIndexMissing: no index of the name on its table.
	searchIndexMissing searchIndexCondition = iota
	// searchIndexLeftover: an index of the name on its table that is not valid, ready and live:
	// the leftover of a build that failed, was killed or still runs.
	searchIndexLeftover
	// searchIndexValid: an index of the name on its table that a search can read.
	searchIndexValid
)

// searchIndexReadable is the catalog's test that an index can be read and is kept: pg_index's
// indisvalid, indisready and indislive, which CREATE INDEX CONCURRENTLY sets true only once it has
// finished, and DROP INDEX CONCURRENTLY sets false first.
const searchIndexReadable = `i.indisvalid and i.indisready and i.indislive`

// searchIndexState reads the catalog's condition of the index name on table.
func searchIndexState(ctx context.Context, conn *pgx.Conn, table, name string) (searchIndexCondition, error) {
	var readable bool
	err := conn.QueryRow(ctx, `select `+searchIndexReadable+`
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass($1) and c.relname = $2`, table, name).Scan(&readable)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return searchIndexMissing, nil
	case err != nil:
		return searchIndexMissing, fmt.Errorf("read the catalog's state of the search index %s: %w", name, err)
	case readable:
		return searchIndexValid, nil
	}
	return searchIndexLeftover, nil
}

// SearchIndexesReady reads, in one statement of the catalog, whether every one of searchIndexes
// exists on search_items, valid, ready and live, which is when a search of the present can read
// them (api's searchIndexesReady). It reads none of meaningIndexes, so the binary graphs, built
// after them, hold no search back.
func (s *Store) SearchIndexesReady(ctx context.Context) (bool, error) {
	return s.indexesReady(ctx, keywordIndexGroup, "the search indexes")
}

// indexesReady reads, in one statement of the catalog, whether every index of group exists on
// its table, valid, ready and live. what names the group in its error.
func (s *Store) indexesReady(ctx context.Context, group searchIndexGroup, what string) (bool, error) {
	names := make([]string, len(group.indexes))
	for i, index := range group.indexes {
		names[i] = index.Name
	}
	var ready bool
	if err := s.Pool.QueryRow(ctx, `select count(*) = $3
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass($1) and c.relname = any($2::text[]) and `+searchIndexReadable,
		group.table, names, len(names)).Scan(&ready); err != nil {
		return false, fmt.Errorf("read whether %s are built: %w", what, err)
	}
	return ready, nil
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
