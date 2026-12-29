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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type SearchIndex struct {
	Name      string
	Statement string
}

func (index SearchIndex) bm25() bool {
	return strings.Contains(index.Statement, searchBM25ConfigMarker)
}

var searchIndexes = []SearchIndex{
	{"search_items_kind_written_at", `create index concurrently if not exists search_items_kind_written_at
    on search_items (kind, written_at desc, id);`},
	{"search_items_name_bm25_issue", `create index concurrently if not exists search_items_name_bm25_issue
    on search_items using bm25 (name)
    with (text_config = __dispatch_bm25_config__)
    where kind = 'issue' and name <> '';`},
	{"search_items_name_bm25_document", `create index concurrently if not exists search_items_name_bm25_document
    on search_items using bm25 (name)
    with (text_config = __dispatch_bm25_config__)
    where kind = 'document' and name <> '';`},
	{"search_items_name_bm25", `create index concurrently if not exists search_items_name_bm25
    on search_items using bm25 ((name || ''))
    with (text_config = __dispatch_bm25_config__)
    where name <> '';`},
	{"search_items_bm25_ask", `create index concurrently if not exists search_items_bm25_ask
    on search_items using bm25 (text)
    with (text_config = __dispatch_bm25_config__)
    where kind = 'ask';`},
	{"search_items_bm25_message", `create index concurrently if not exists search_items_bm25_message
    on search_items using bm25 (text)
    with (text_config = __dispatch_bm25_config__)
    where kind = 'message';`},
	{"search_items_bm25_issue", `create index concurrently if not exists search_items_bm25_issue
    on search_items using bm25 (text)
    with (text_config = __dispatch_bm25_config__)
    where kind = 'issue';`},
	{"search_items_bm25_comment", `create index concurrently if not exists search_items_bm25_comment
    on search_items using bm25 (text)
    with (text_config = __dispatch_bm25_config__)
    where kind = 'comment';`},
	{"search_items_bm25_document", `create index concurrently if not exists search_items_bm25_document
    on search_items using bm25 (text)
    with (text_config = __dispatch_bm25_config__)
    where kind = 'document';`},
	{"search_items_search", `create index concurrently if not exists search_items_search
    on search_items using gin (search) with (fastupdate = off);`},
	{"search_items_bm25", `create index concurrently if not exists search_items_bm25
    on search_items using bm25 ((text || ''))
    with (text_config = __dispatch_bm25_config__);`},
}

func SearchIndexes() []SearchIndex {
	return slices.Clone(searchIndexes)
}

const searchBM25ConfigMarker = "__dispatch_bm25_config__"

const searchBM25ConfigLiteralSQL = `select quote_literal(format('%I.%I', n.nspname, c.cfgname))
	from pg_ts_config c join pg_namespace n on n.oid = c.cfgnamespace
	where c.oid = search_items_bm25_config()`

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

func (s *Store) BuildSearchIndexes(ctx context.Context) ([]string, error) {
	return s.buildSearchIndexes(ctx, searchIndexes)
}

// BuildSearchIndexesInStep builds small search indexes without dropping an INVALID leftover,
// whose concurrent drop can wait behind a transaction after a migration cancelled its build.
// It leaves that cleanup to the background pass and returns ErrIndexBuildDeferred.
func (s *Store) BuildSearchIndexesInStep(ctx context.Context) ([]string, error) {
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
		pooled.Release()
		return nil, held
	}
	if err := s.locking.PinSession(ctx, conn); err != nil {
		return nil, errors.Join(err, s.freeKeyThenClose(ctx, pooled, key, "the index build lock"))
	}
	if _, err := conn.Exec(ctx, `select set_config('client_connection_check_interval', '0', false), set_config('application_name', $1, false)`, pgx.QueryExecModeExec, IndexBuildApplication); err != nil {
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

func (s *Store) BuildSearchIndexesOn(ctx context.Context, c clock.Clock, lockTimeout, statementTimeout time.Duration) ([]string, error) {
	return s.onBounds(c, lockTimeout, statementTimeout).BuildSearchIndexes(ctx)
}

func (s *Store) buildSearchIndexes(ctx context.Context, indexes []SearchIndex) (built []string, err error) {
	return s.buildSearchIndexesWith(ctx, indexes, false)
}

func (s *Store) buildSearchIndexesWith(ctx context.Context, indexes []SearchIndex, deferLeftover bool) (built []string, err error) {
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
	var configLiteral string
	var heldRows, readRows, keysTaken bool
	for _, index := range ranking.needs(indexes) {
		state, err := searchIndexStateOn(ctx, conn, "search_items", index.Name)
		if err != nil {
			return built, err
		}
		if state == searchIndexValid {
			continue
		}
		if !keysTaken {
			if taken, err = takeIndexBuildKeys(ctx, conn, meaningVectorsIndexBuildKey, indexRetirementKey); err != nil {
				return built, err
			}
			keysTaken = true
		}
		if err := deferToIndexBuildKeys(ctx, conn, owedIndexBuildKey, deferredIndexBuildKey); err != nil {
			return built, err
		}
		if err := deferToPartialIndexBuilds(ctx, conn); err != nil {
			return built, err
		}
		bm25 := index.bm25()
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
		outlived, buildErr = s.buildOutlivingContext(ctx, pooled, index.Name, "search_items", nil, func(sent, _ func()) error {
			migration := pgmigrate.Migration{Name: "search index " + index.Name, SQL: index.Statement, NonTransactional: true}
			before := func(ctx context.Context, conn *pgx.Conn) error {
				if err := deferToPartialIndexBuilds(ctx, conn); err != nil {
					return err
				}
				if bm25 {
					if _, err := conn.Exec(ctx, `select set_config('application_name', $1, false)`, pgx.QueryExecModeExec, SearchBM25BuildApplication); err != nil {
						return err
					}
					return deferBM25ToMigration(ctx, conn)
				}
				return nil
			}
			err := locking.ExecNonTransactionalWith(ctx, conn, migration, nil, pgmigrate.ExecOptions{Sent: sent, Before: before, DeferLeftover: deferLeftover})
			restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_, restoreErr := conn.Exec(restore, `select set_config('application_name', $1, false)`, pgx.QueryExecModeExec, IndexBuildApplication)
			return errors.Join(err, restoreErr)
		})
		if buildErr != nil {
			if outlived {
				if bm25 && heldRows {
					logBM25Repack(ranking.version, index.Name)
				}
				return built, fmt.Errorf("build the search index %s: %w", index.Name, buildErr)
			}
			if errors.Is(buildErr, pgmigrate.ErrIndexBuildLeftover) {
				return built, fmt.Errorf("%w: %w", ErrIndexBuildDeferred, buildErr)
			}
			if errors.Is(buildErr, ErrIndexBuildDeferred) {
				return built, buildErr
			}
			failedIndex = index.Name
			return built, backgroundGiveWay(buildErr)
		}
		slog.Info("dispatch: built a search index", "index", index.Name, "took", time.Since(started).String())
		built = append(built, index.Name)
		if bm25 && heldRows {
			logBM25Repack(ranking.version, index.Name)
		}
		if err := deleteFirstTry(ctx, conn, "public", index.Name); err != nil {
			return built, err
		}
	}
	return built, nil
}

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

type SearchIndexSet uint32

func searchIndexBit(name string) SearchIndexSet {
	at := slices.IndexFunc(searchIndexes, func(index SearchIndex) bool { return index.Name == name })
	if at < 0 {
		return 0
	}
	return 1 << at
}

func (set SearchIndexSet) Has(name string) bool {
	return set&searchIndexBit(name) != 0
}

func (s *Store) MissingSearchIndexes(ctx context.Context) (SearchIndexSet, error) {
	ranking, err := s.SearchRanking(ctx, s.Pool)
	if err != nil {
		return 0, err
	}
	return missingSearchIndexes(ctx, s.Pool, ranking)
}

func missingSearchIndexes(ctx context.Context, q Queryer, ranking SearchRanking) (SearchIndexSet, error) {
	var names []string
	var missing SearchIndexSet
	for _, index := range ranking.needs(searchIndexes) {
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

func (s *Store) SearchIndexesReady(ctx context.Context) (bool, error) {
	missing, err := s.MissingSearchIndexes(ctx)
	return missing == 0 && err == nil, err
}

func (s *Store) SearchItemsSize(ctx context.Context) (int64, error) {
	var size int64
	if err := s.Pool.QueryRow(ctx, `select pg_total_relation_size('search_items')`).Scan(&size); err != nil {
		return 0, fmt.Errorf("read the size of search_items: %w", err)
	}
	return size, nil
}
