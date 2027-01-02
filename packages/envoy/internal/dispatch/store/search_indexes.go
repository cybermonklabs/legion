package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// SearchIndex names an index of search_items and its definition. Definition is the index as
// pg_get_indexdef writes it after "ON public.search_items ": the access method, the keys, the
// storage parameters and the predicate. The builder tells an index this build builds from one of
// another definition under the same name by it (buildSearchIndexes), so it is written as
// pg_get_indexdef writes it, or every build would find the index it built a stranger and build it
// again. A bm25 index's holds searchBM25ConfigMarker where its text_config goes: the builder writes
// there the literal of the configuration search_items_bm25_config() names when it builds the index,
// and compares an index's text_config by the configuration it names (searchIndexCatalogSQL), since
// pg_get_indexdef writes the option as it was given, english or 'pg_catalog.english'. The comparison
// passes over one storage parameter, compaction, set or not and whatever its value: it says when a
// bm25 index's segments are joined and nothing of what the index holds, so it makes no index a
// stranger. An index that is built again for another difference follows Definition, and loses a
// compaction that was set on it. Statement is the concurrent build of Definition under Name
// (searchIndexOf), with the marker unreplaced, for a harness that names what the builder builds
// (storetest's template).
type SearchIndex struct {
	Name       string
	Definition string
	Statement  string
}

func searchIndexOf(name, definition string) SearchIndex {
	return SearchIndex{Name: name, Definition: definition, Statement: searchIndexStatement(name, definition)}
}

func searchIndexStatement(name, definition string) string {
	return "create index concurrently if not exists " + name + " on search_items " + definition
}

func (index SearchIndex) bm25() bool {
	return strings.Contains(index.Definition, searchBM25ConfigMarker)
}

var searchIndexesOfThePresent = []SearchIndex{
	searchIndexOf("search_items_kind_written_at", `USING btree (kind, written_at DESC, id)`),
	searchIndexOf(SearchAuthorIndex, `USING btree (((author ->> 'id'::text)), written_at DESC)`),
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

const (
	searchIndexProjectKindAuthor    = "search_items_project_kind_author"
	searchIndexProjectKindWrittenAt = "search_items_project_kind_written_at"
	searchIndexProjectKindIssueKey  = "search_items_project_kind_issue_key"
	issuesProjectStatusIndex        = "issues_project_status"
)

// FilteredPassAuthorIDSQL is the id of a row's author in search_items as the filtered count pass's
// author index holds it and as the pass tests it, so that the pass finds an author's items there. It
// is the text of author ->> 'id' in another form, and the index serves no test of author ->> 'id'.
// Beside an index on the author and the time (search_items_author), a word count of one author and one kind
// reads that index and the words' index together. PostgreSQL ANDs no two bitmaps that share a
// condition, and the words' index tests the kind, so a count that took this index for the author would
// leave out one of the two.
const FilteredPassAuthorIDSQL = `author #>> '{id}'::text[]`

var searchFilteredPassIndexes = []SearchIndex{
	searchIndexOf(searchIndexProjectKindAuthor, `USING btree (project_key, kind, ((`+FilteredPassAuthorIDSQL+`)))`),
	searchIndexOf(searchIndexProjectKindWrittenAt, `USING btree (project_key, kind, written_at)`),
	searchIndexOf(searchIndexProjectKindIssueKey, `USING btree (project_key, kind, issue_key)`),
}

var searchIndexes = slices.Concat(searchIndexesOfThePresent, searchFilteredPassIndexes)

// FilteredPassIndexesCurrentSQL is a boolean SQL expression of the catalog alone: whether each of
// the four indexes that the filtered count pass and the lists of a filter's items read is valid,
// ready and live (searchIndexReadable). Each reads it in its own statement, so it proves no count and
// no list while one is missing or building, and no search is marked indexes_building for one.
const FilteredPassIndexesCurrentSQL = `((select count(*) from pg_index i join pg_class c on c.oid = i.indexrelid
	where ` + searchIndexReadable + `
	  and (i.indrelid = to_regclass('search_items') and c.relname in ('` + searchIndexProjectKindAuthor + `', '` + searchIndexProjectKindWrittenAt + `', '` + searchIndexProjectKindIssueKey + `')
	    or i.indrelid = to_regclass('issues') and c.relname = '` + issuesProjectStatusIndex + `')) = 4)`

func SearchIndexes() []SearchIndex {
	return slices.Clone(searchIndexes)
}

const searchBM25ConfigMarker = "__dispatch_bm25_config__"

const searchBM25ConfigOption = "WITH (text_config=" + searchBM25ConfigMarker + ")"

const searchBM25ConfigLiteralSQL = `select quote_literal(format('%I.%I', n.nspname, c.cfgname))
	from pg_ts_config c join pg_namespace n on n.oid = c.cfgnamespace
	where c.oid = search_items_bm25_config()`

type searchBM25Configured struct {
	q       Queryer
	literal string
}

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

const SearchIndexLockKey int64 = 0x5352434849445842

var ErrSearchIndexBuildHeld = errors.New("another session holds the search index build's advisory lock (store.SearchIndexLockKey), so this process builds nothing now")

const searchIndexKeyName = "the search index build's advisory lock"

const searchIndexBuildOutlivedLine = "dispatch: the index build runs on past this process's stop; its backend finishes the index and then frees the advisory keys its session holds"

const searchIndexOutlivedBuildFailedLine = "dispatch: the index build that ran on past this process's stop failed, and the index is not valid; the next build builds it again"

const searchIndexOutlivedBuildEndedLine = "dispatch: the index build that ran on past this process's stop built the index, then ended with an error"

const searchIndexOutlivedBuildUnreadLine = "dispatch: the index build that ran on past this process's stop ended with an error, and the index's state could not be read"

const searchIndexBM25RepackLine = "dispatch: built a bm25 index over rows of search_items; until search_items is repacked, a segment merge can leave a query word out of some rows' multi-word scores"

const searchBM25HOTRootDefect = "pg_textsearch: Multi-term scores leave out a term after a merge when the index was built over HOT-updated rows"

const searchBM25RepackProcedure = "packages/envoy/internal/dispatch/store/README.md#repacking-search_items-after-a-bm25-index-build"

func logBM25Repack(version, index string) {
	var major, minor int
	if _, err := fmt.Sscanf(version, "%d.%d", &major, &minor); err == nil && (major > 1 || major == 1 && minor >= 7) {
		return
	}
	slog.Error(searchIndexBM25RepackLine, "index", index, "defect", searchBM25HOTRootDefect, "procedure", searchBM25RepackProcedure)
}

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

// BuildSearchIndexes builds the search indexes outside schema migrations: over 3.84 GB of text in
// 696,000 rows, their measured builds took 18 min 22 s. It builds and drops on one connection,
// which it closes once it has held its key, and its lock watch takes a second one of the same pool.
//
// BuildSearchIndexes returns completed builds and swaps in build order, including those completed
// before an error. Unchanged indexes and leftover-only cleanup have no result.
//
// Keep every concurrent build but the meaning graphs' serial: pg_textsearch 1.5.1's parallel build
// has defects of its own with HOT chains and with partial indexes, and a parallel build asks the host
// for a shared-memory segment that a container's 64 MB /dev/shm refuses.
func (s *Store) BuildSearchIndexes(ctx context.Context) ([]SearchIndexBuildResult, error) {
	return s.buildSearchIndexes(ctx, SearchIndexes())
}

// BuildSearchIndexesInStep builds small search indexes and drops none, because a concurrent drop
// can wait behind any open transaction that read the table. It leaves an INVALID leftover and each
// change of a definition, whose swap ends in a drop, to the background pass and returns
// ErrIndexBuildDeferred. envoy-dispatch migrate calls it where search_items is small.
func (s *Store) BuildSearchIndexesInStep(ctx context.Context) ([]SearchIndexBuildResult, error) {
	return s.buildSearchIndexesWith(ctx, searchIndexes, true)
}

type connAcquirer interface {
	Acquire(context.Context) (*pgxpool.Conn, error)
}

func (s *Store) backgroundBuildConns() (connAcquirer, error) {
	if !s.Pool.roles.Has(roles.Worker) {
		return s.Pool, nil
	}
	pool, err := s.Pool.IndexBuilds()
	if err != nil {
		return nil, err
	}
	return pool, nil
}

func (s *Store) acquireIndexBuildSession(ctx context.Context, conns connAcquirer, key int64, held error) (*pgxpool.Conn, error) {
	pooled, err := conns.Acquire(ctx)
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
		ReleaseAsNew(ctx, pooled)
		return nil, held
	}
	if err := s.locking.PinSession(ctx, conn); err != nil {
		return nil, errors.Join(err, s.freeKeyThenClose(ctx, pooled, key, "the index build lock"))
	}
	if _, err := conn.Exec(ctx, indexBuildSession, pgx.QueryExecModeExec, IndexBuildApplication); err != nil {
		return nil, errors.Join(err, s.freeKeyThenClose(ctx, pooled, key, "the index build lock"))
	}
	return pooled, nil
}

func (s *Store) finishIndexBuildSession(ctx context.Context, pooled *pgxpool.Conn, key int64, keyName string, err error, taken ...indexBuildKey) error {
	errs := []error{err}
	for _, other := range taken {
		errs = append(errs, s.unlockKey(pooled.Conn(), other.key, other.name))
	}
	errs = append(errs, s.freeKeyThenClose(ctx, pooled, key, keyName))
	pgmigrate.DiagnoseLockTimeout(ctx, err)
	return errors.Join(errs...)
}

func (s *Store) buildSearchIndexes(ctx context.Context, indexes []SearchIndex) (built []SearchIndexBuildResult, err error) {
	return s.buildSearchIndexesWith(ctx, indexes, false)
}

func (s *Store) buildSearchIndexesWith(ctx context.Context, indexes []SearchIndex, deferLeftover bool) (built []SearchIndexBuildResult, err error) {
	if err := s.searchFirstTries(ctx, indexes); err != nil {
		return nil, err
	}
	conns, err := s.backgroundBuildConns()
	if err != nil {
		return nil, err
	}
	pooled, err := s.acquireIndexBuildSession(ctx, conns, SearchIndexLockKey, ErrSearchIndexBuildHeld)
	if err != nil {
		return nil, err
	}
	conn := pooled.Conn()
	var outlived bool
	var failedIndex string
	var taken []indexBuildKey
	defer func() {
		if outlived {
			return
		}
		err = s.finishIndexBuildSession(ctx, pooled, SearchIndexLockKey, searchIndexKeyName, err, taken...)
		if failedIndex != "" {
			err = fmt.Errorf("build the search index %s: %w", failedIndex, err)
		}
	}()
	ranking, err := s.SearchRanking(ctx, conn)
	if err != nil {
		return nil, err
	}
	locking := s.locking
	locking.WatchConn = s.indexBuildWatchConn(conns)
	configured := searchBM25Configured{q: conn}
	var keysTaken bool
	for _, index := range ranking.needs(indexes) {
		catalog, err := searchIndexCatalogOn(ctx, conn, index)
		if err != nil {
			return built, err
		}
		if catalog.settled() {
			continue
		}
		if deferLeftover && catalog.swaps() {
			return built, deferredIndexBuild{reasons: []error{fmt.Errorf("the background pass changes the definition of the search index %s", index.Name)}}
		}
		if catalog.replaced() && catalog.nextBuilt() && catalog.old == searchIndexMissing {
			if err := giveSearchIndexesStatistics(ctx, conn, searchIndexNext(index.Name)); err != nil {
				failedIndex = index.Name
				return built, err
			}
			if err := s.swapSearchIndex(ctx, conn, locking, index.Name); err != nil {
				failedIndex = index.Name
				return built, err
			}
			built = append(built, SearchIndexBuildResult{Name: index.Name, Outcome: SearchIndexSwapFinished})
			if catalog, err = searchIndexCatalogOn(ctx, conn, index); err != nil {
				return built, err
			}
		}
		if !keysTaken {
			if taken, err = takeIndexBuildKeys(ctx, conn, meaningVectorsIndexBuildKey, indexRetirementKey); err != nil {
				return built, err
			}
			keysTaken = true
		}
		if err := deferToIndexBuildKeys(ctx, conn, owedIndexBuildKey, meaningGraphBuildsKey); err != nil {
			return built, err
		}
		if err := deferToPartialIndexBuilds(ctx, conn); err != nil {
			return built, err
		}
		swap := catalog.replaced()
		keepNext := swap && catalog.nextBuilt()
		for _, leftover := range catalog.leftovers(index.Name, keepNext) {
			if err := s.dropSearchIndex(ctx, conn, locking, leftover); err != nil {
				failedIndex = index.Name
				return built, err
			}
		}
		if !swap {
			if err := deleteFirstTry(ctx, conn, "public", searchIndexNext(index.Name)); err != nil {
				return built, err
			}
		} else if !keepNext {
			if err := recordSearchFirstTries(ctx, conn, searchIndexNext(index.Name)); err != nil {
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
		outcome := SearchIndexSwapFinished
		if !keepNext {
			outcome = SearchIndexBuilt
			definition, err := configured.definition(ctx, index)
			if err != nil {
				return built, err
			}
			var overRows bool
			if index.bm25() {
				if err := conn.QueryRow(ctx, `select exists (select from search_items)`).Scan(&overRows); err != nil {
					return built, fmt.Errorf("read whether search_items holds rows: %w", err)
				}
			}
			statement := searchIndexStatement(target, definition)
			started := time.Now()
			slog.Info("dispatch: building a search index", "index", target, "leftover", !swap && catalog.current == searchIndexLeftover)
			migration := pgmigrate.Migration{Name: "search index " + target, SQL: statement, NonTransactional: true}
			before := func(ctx context.Context, conn *pgx.Conn) error {
				if err := deferToPartialIndexBuilds(ctx, conn); err != nil {
					return err
				}
				if !index.bm25() {
					return nil
				}
				if err := setApplicationName(ctx, conn, SearchBM25BuildApplication); err != nil {
					return err
				}
				return deferBM25ToMigration(ctx, conn)
			}
			var buildErr error
			var ran, refused bool
			outlived, buildErr = s.buildOutlivingContext(ctx, pooled, target, "search_items", nil, func(sent, answered func()) error {
				err := locking.ExecNonTransactionalWith(ctx, conn, migration, nil, pgmigrate.ExecOptions{
					Sent:          func() { ran = true; sent() },
					Answered:      func(answer error) { refused = answer != nil; answered() },
					Before:        before,
					DeferLeftover: deferLeftover,
				})
				restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
				defer cancel()
				return errors.Join(err, setApplicationName(restore, conn, IndexBuildApplication))
			})
			buildErr = s.afterSearchIndexStatement(ctx, statement, buildErr)
			if buildErr != nil {
				if overRows && (outlived || ran && !refused) {
					logBM25Repack(ranking.version, target)
				}
				if outlived {
					return built, fmt.Errorf("build the search index %s: %w", target, buildErr)
				}
				if errors.Is(buildErr, pgmigrate.ErrIndexBuildLeftover) {
					return built, fmt.Errorf("%w: %w", ErrIndexBuildDeferred, buildErr)
				}
				if errors.Is(buildErr, ErrIndexBuildDeferred) {
					return built, buildErr
				}
				failedIndex = target
				return built, backgroundGiveWay(buildErr)
			}
			slog.Info("dispatch: built a search index", "index", target, "took", time.Since(started).String())
			if overRows {
				logBM25Repack(ranking.version, target)
			}
		}
		if index.bm25() {
			if _, err := conn.Exec(ctx, writeOutSearchIndexQuery, target); err != nil {
				failedIndex = target
				return built, fmt.Errorf("write the built search index %s out: %w", target, err)
			}
		}
		if swap {
			if err := giveSearchIndexesStatistics(ctx, conn, target); err != nil {
				failedIndex = index.Name
				return built, err
			}
			if err := s.swapSearchIndex(ctx, conn, locking, index.Name); err != nil {
				failedIndex = index.Name
				return built, err
			}
		}
		built = append(built, SearchIndexBuildResult{Name: index.Name, Outcome: outcome})
		if swap {
			if err := s.dropSearchIndex(ctx, conn, locking, searchIndexOld(index.Name)); err != nil {
				failedIndex = index.Name
				return built, err
			}
		} else if err := deleteFirstTry(ctx, conn, "public", index.Name); err != nil {
			return built, err
		}
	}
	return built, giveSearchIndexesStatistics(ctx, conn, searchIndexNamesOf(ranking.needs(indexes))...)
}

const searchIndexesLackStatisticsSQL = `select exists (select from pg_index i
	join pg_class c on c.oid = i.indexrelid
	join pg_namespace n on n.oid = c.relnamespace
	join pg_am m on m.oid = c.relam and m.amname <> 'bm25'
	join pg_attribute a on a.attrelid = c.oid and a.attnum between 1 and i.indnkeyatts and i.indkey[a.attnum - 1] = 0
	where i.indrelid = to_regclass('search_items') and c.relname = any($1::text[]) and ` + searchIndexReadable + `
	  and c.reltuples > 0 and has_column_privilege(c.oid, a.attnum, 'select')
	  and not exists (select from pg_stats s where s.schemaname = n.nspname and s.tablename = c.relname and s.attname = a.attname))`

func searchIndexesLackStatistics(ctx context.Context, q Queryer, names []string) (lack bool, err error) {
	if err := q.QueryRow(ctx, searchIndexesLackStatisticsSQL, names).Scan(&lack); err != nil {
		return false, fmt.Errorf("read whether the search indexes on an expression have statistics: %w", err)
	}
	return lack, nil
}

const searchIndexesAnalyzedLine = "dispatch: analyzed search_items, since a search index on an expression had no statistics"

func giveSearchIndexesStatistics(ctx context.Context, conn *pgx.Conn, names ...string) error {
	lack, err := searchIndexesLackStatistics(ctx, conn, names)
	if err != nil || !lack {
		return err
	}
	started := time.Now()
	if err := analyzeForIndexes(ctx, conn, "search_items"); err != nil {
		return err
	}
	slog.Info(searchIndexesAnalyzedLine, "took", time.Since(started).String())
	return nil
}

func searchIndexNamesOf(indexes []SearchIndex) []string {
	names := make([]string, len(indexes))
	for i, index := range indexes {
		names[i] = index.Name
	}
	return names
}

func setApplicationName(ctx context.Context, conn *pgx.Conn, name string) error {
	_, err := conn.Exec(ctx, `select set_config('application_name', $1, false)`, pgx.QueryExecModeExec, name)
	return err
}

func searchIndexNext(name string) string { return name + "_next" }

func searchIndexOld(name string) string { return name + "_old" }

func searchIndexSwapStatements(name string) []string {
	return []string{
		"alter index " + name + " rename to " + searchIndexOld(name),
		"alter index " + searchIndexNext(name) + " rename to " + name,
	}
}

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
		_, err := tx.Exec(ctx, statement)
		if err := s.afterSearchIndexStatement(ctx, statement, err); err != nil {
			return fmt.Errorf("swap the search index %s: %s: %w", name, statement, err)
		}
	}
	if err := deleteFirstTry(ctx, tx, "public", searchIndexNext(name)); err != nil {
		return fmt.Errorf("delete the first try of the search index %s's replacement: %w", name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the swap of the search index %s: %w", name, err)
	}
	slog.Info(searchIndexSwappedLine, "index", name, "replaced", searchIndexOld(name))
	return s.afterSearchIndexStatement(ctx, "commit", nil)
}

func (s *Store) dropSearchIndex(ctx context.Context, conn *pgx.Conn, locking pgmigrate.Locking, name string) error {
	started := time.Now()
	slog.Info(searchIndexDroppingLine, "index", name)
	if err := locking.ExecIndexDrop(ctx, conn, pgmigrate.IndexDrop{Name: "search index " + name, Index: name}); err != nil {
		return backgroundGiveWay(err)
	}
	slog.Info(searchIndexDroppedLine, "index", name, "took", time.Since(started).String())
	return s.afterSearchIndexStatement(ctx, "drop index concurrently if exists "+name, nil)
}

const (
	searchIndexSwappedLine  = "dispatch: moved a search index of this build's definition onto its name; the index it replaced is dropped next"
	searchIndexDroppingLine = "dispatch: dropping a search index a swap of definitions replaced or left"
	searchIndexDroppedLine  = "dispatch: dropped a search index a swap of definitions replaced or left"
)

func (s *Store) buildOutlivingContext(ctx context.Context, pooled *pgxpool.Conn, name, table string, reportFailure func(error) (reported bool), exec func(sent, answered func()) error) (outlived bool, err error) {
	conn := pooled.Conn()
	backend := conn.PgConn().PID()
	sent, answered := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- exec(func() { close(sent) }, func() { close(answered) }) }()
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
	select {
	case err := <-done:
		return false, err
	case <-answered:
		return false, <-done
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
			if reportFailure == nil || !reportFailure(err) {
				s.logOutlivedBuildEnd(name, table, backend, err)
			}
		}
	}()
	return true, ctx.Err()
}

func (s *Store) logOutlivedBuildEnd(name, table string, backend uint32, buildErr error) {
	if gaveWay := backgroundGiveWay(buildErr); errors.Is(gaveWay, ErrIndexBuildGaveWay) {
		slog.Info("dispatch: the index build that ran on past this process's stop gave way to a migration; the next pass tries again", "index", name, "pid", backend, "error", gaveWay)
		return
	}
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

func (s *Store) indexBuildWatchConn(conns connAcquirer) func(context.Context) (*pgx.Conn, func(), error) {
	return func(ctx context.Context) (*pgx.Conn, func(), error) {
		waiting, cancel := s.clk().WithTimeout(ctx, s.lockTimeout())
		defer cancel()
		pooled, err := conns.Acquire(waiting)
		if err != nil {
			return nil, nil, fmt.Errorf("take a connection for the index build's lock watch: %w", err)
		}
		return pooled.Conn(), pooled.Release, nil
	}
}

type searchIndexCondition int

const (
	searchIndexMissing searchIndexCondition = iota
	searchIndexLeftover
	searchIndexValid
)

const searchIndexReadable = `i.indisvalid and i.indisready and i.indislive`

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

type searchIndexCatalog struct {
	current, next, old          searchIndexCondition
	currentDefined, nextDefined bool
}

func (c searchIndexCatalog) replaced() bool {
	return c.current == searchIndexValid && !c.currentDefined
}

func (c searchIndexCatalog) swaps() bool {
	return c.replaced() || c.next != searchIndexMissing || c.old != searchIndexMissing
}

func (c searchIndexCatalog) nextBuilt() bool {
	return c.next == searchIndexValid && c.nextDefined
}

func (c searchIndexCatalog) settled() bool {
	return c.current == searchIndexValid && c.currentDefined && c.next == searchIndexMissing && c.old == searchIndexMissing
}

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

const searchIndexOptionValueSQL = `(''[^'']*''|[^,) ]+)`

const searchIndexCompactionOptionSQL = `, compaction=` + searchIndexOptionValueSQL + `|compaction=` + searchIndexOptionValueSQL + `, `

const searchIndexCatalogSQL = `select c.relname::text, ` + searchIndexReadable + `,
		regexp_replace(regexp_replace(pg_get_indexdef(i.indexrelid), '` + searchIndexCompactionOptionSQL + `', ''),
			'text_config=` + searchIndexOptionValueSQL + `', 'text_config=` + searchBM25ConfigMarker + `')
			= format('CREATE INDEX %I ON public.search_items %s', c.relname, $2::text)
		and coalesce((select o.option_value::regconfig = search_items_bm25_config()
			from pg_options_to_table(c.reloptions) o where o.option_name = 'text_config'), true)
	from pg_index i join pg_class c on c.oid = i.indexrelid
	where i.indrelid = to_regclass('search_items') and c.relname = any($1::text[])`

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
// list: the indexes missingSearchIndexes reads missing or not valid, which a search of the present
// reads around, and the zero set where every one is built.
type SearchIndexSet uint32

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

// ReadMissingSearchIndexes reads, on the database that q reads, which indexes of a search of the present
// are not built, by the ranking that the database's state gives.
func ReadMissingSearchIndexes(ctx context.Context, q Queryer) (SearchIndexSet, error) {
	ranking, err := readSearchRanking(ctx, q, nil)
	if err != nil {
		return 0, err
	}
	return missingSearchIndexes(ctx, q, ranking)
}

func missingSearchIndexes(ctx context.Context, q Queryer, ranking SearchRanking) (SearchIndexSet, error) {
	var names []string
	var missing SearchIndexSet
	for _, index := range ranking.needs(searchIndexesOfThePresent) {
		names = append(names, index.Name)
		missing |= searchIndexBit(index.Name)
	}
	var valid []string
	if err := q.QueryRow(ctx, `select coalesce(array_agg(c.relname::text), '{}')
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass('search_items') and c.relname = any($1::text[]) and `+searchIndexReadable,
		names).Scan(&valid); err != nil {
		return 0, fmt.Errorf("read which search indexes are built: %w", err)
	}
	for _, name := range valid {
		missing &^= searchIndexBit(name)
	}
	return missing, nil
}

const missingIndexesOfSearchItemsSQL = `select coalesce(array_agg(w.name order by w.place), '{}')
	from unnest($1::text[]) with ordinality w (name, place)
	where not exists (select from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass('search_items') and c.relname = w.name and ` + searchIndexReadable + `)`

type missingSearchIndex struct {
	name string
	age  time.Duration
}

type searchIndexesMissingSince struct {
	mu    sync.Mutex
	first map[string]time.Time
}

func (m *searchIndexesMissingSince) ages(names []string, now time.Time) []missingSearchIndex {
	missing, first := make([]missingSearchIndex, len(names)), make(map[string]time.Time, len(names))
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, name := range names {
		seen, known := m.first[name]
		if !known {
			seen = now
		}
		first[name], missing[i] = seen, missingSearchIndex{name: name, age: now.Sub(seen)}
	}
	m.first = first
	return missing
}

func (s *Store) missingSince() *searchIndexesMissingSince {
	s.searchIndexesMissing.CompareAndSwap(nil, &searchIndexesMissingSince{})
	return s.searchIndexesMissing.Load()
}

func (s *Store) searchIndexesMissingFor(ctx context.Context, q Queryer) ([]missingSearchIndex, error) {
	ranking, err := s.SearchRanking(ctx, q)
	if err != nil {
		return nil, err
	}
	names := searchIndexNamesOf(ranking.needs(searchIndexes))
	if err := q.QueryRow(ctx, missingIndexesOfSearchItemsSQL, names).Scan(&names); err != nil {
		return nil, fmt.Errorf("read which search indexes are missing: %w", err)
	}
	return s.missingSince().ages(names, s.clk().Now()), nil
}

// SearchIndexesReady is whether BuildSearchIndexes has nothing to do: each of searchIndexes is on
// search_items valid, ready and live under its name with the definition this build builds, and no
// index stands under a swap's other names (searchIndexCatalog's settled), and each index on an
// expression but a bm25 index has statistics where it holds rows. envoy-dispatch migrate builds
// nothing where it holds, and the background build's task ends on it; a search of the present reads an
// index of another definition under the name all the same (missingSearchIndexes).
func (s *Store) SearchIndexesReady(ctx context.Context) (bool, error) {
	ranking, err := s.SearchRanking(ctx, s.Pool)
	if err != nil {
		return false, err
	}
	needed := ranking.needs(searchIndexes)
	for _, index := range needed {
		catalog, err := searchIndexCatalogOn(ctx, s.Pool, index)
		if err != nil || !catalog.settled() {
			return false, err
		}
	}
	lack, err := searchIndexesLackStatistics(ctx, s.Pool, searchIndexNamesOf(needed))
	return err == nil && !lack, err
}

func (s *Store) SearchItemsSize(ctx context.Context) (int64, error) {
	var size int64
	if err := s.Pool.QueryRow(ctx, `select pg_total_relation_size('search_items')`).Scan(&size); err != nil {
		return 0, fmt.Errorf("read the size of search_items: %w", err)
	}
	return size, nil
}
