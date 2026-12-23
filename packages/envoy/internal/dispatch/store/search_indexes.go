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

// SearchIndex names an index and its concurrent-build statement template. A bm25 index's
// template holds searchBM25ConfigMarker where its text_config goes, and only the builder
// (buildSearchIndexes) replaces it with the configuration search_items_bm25_config() names.
type SearchIndex struct {
	Name      string
	Statement string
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

// SearchIndexes is every index BuildSearchIndexes builds, in the order it builds them, for a test
// harness that names them (storetest's template, which a change to one of them must move) and a
// test that drops them.
func SearchIndexes() []SearchIndex {
	return slices.Clone(searchIndexes)
}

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

const searchIndexKeyName = "the search index build's advisory lock"

const searchIndexBuildOutlivedLine = "dispatch: the index build runs on past this process's stop; its backend finishes the index and then frees the build's advisory lock"

const searchIndexOutlivedBuildFailedLine = "dispatch: the index build that ran on past this process's stop failed, and the index is not valid; the next build builds it again"

const searchIndexOutlivedBuildEndedLine = "dispatch: the index build that ran on past this process's stop built the index, then ended with an error"

const searchIndexOutlivedBuildUnreadLine = "dispatch: the index build that ran on past this process's stop ended with an error, and the index's state could not be read"

const searchIndexBM25RepackLine = "dispatch: built a bm25 index over rows of search_items; until search_items is repacked, a segment merge can leave a query word out of some rows' multi-word scores"

const searchBM25HOTRootDefect = "pg_textsearch: Multi-term scores leave out a term after a merge when the index was built over HOT-updated rows"

const searchBM25RepackProcedure = "packages/envoy/internal/dispatch/store/README.md#repacking-search_items-after-a-bm25-index-build"

// BuildSearchIndexes builds each of searchIndexes that is not yet valid, in order, and answers the
// names of those it built (buildSearchIndexes).
func (s *Store) BuildSearchIndexes(ctx context.Context) ([]string, error) {
	return s.buildSearchIndexes(ctx, searchIndexes)
}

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

func (s *Store) finishIndexBuildSession(ctx context.Context, pooled *pgxpool.Conn, key int64, keyName string, err error) error {
	keyErr := s.freeKeyThenClose(ctx, pooled, key, keyName)
	pgmigrate.DiagnoseLockTimeout(ctx, err)
	return errors.Join(err, keyErr)
}

func (s *Store) buildSearchIndexes(ctx context.Context, indexes []SearchIndex) (built []string, err error) {
	pooled, err := s.acquireIndexBuildSession(ctx, SearchIndexLockKey, ErrSearchIndexBuildHeld)
	if err != nil {
		return nil, err
	}
	conn := pooled.Conn()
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
	var heldRows, readRows bool
	for _, index := range indexes {
		state, err := searchIndexStateOn(ctx, conn, "search_items", index.Name)
		if err != nil {
			return built, err
		}
		if state == searchIndexValid {
			continue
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
		outlived, buildErr = s.buildOutlivingContext(ctx, pooled, index.Name, "search_items", func(sent func()) error {
			migration := pgmigrate.Migration{Name: "search index " + index.Name, SQL: index.Statement, NonTransactional: true}
			return locking.ExecNonTransactionalOutlivingCancel(ctx, conn, migration, nil, sent)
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

func (s *Store) searchIndexWatchConn(ctx context.Context) (*pgx.Conn, func(), error) {
	waiting, cancel := s.clk().WithTimeout(ctx, s.lockTimeout())
	defer cancel()
	pooled, err := s.Pool.Acquire(waiting)
	if err != nil {
		return nil, nil, fmt.Errorf("take a connection of the shared pool for the index build's lock watch: %w", err)
	}
	return pooled.Conn(), pooled.Release, nil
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

// SearchIndexSet is a set of searchIndexes, one bit for each, at its place in searchIndexes: the
// indexes MissingSearchIndexes reads missing or not valid, which a search of the present reads
// around, and the zero set where every one is built.
type SearchIndexSet uint32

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

// MissingSearchIndexes reads, in one statement of the catalog, which of searchIndexes are not on
// search_items valid, ready and live, which is when a search of the present can read them: none
// where every one is built (the zero set), and every one where search_items is not there. A
// search of the present reads around the ones it answers (api's searchIndexesMissing).
func (s *Store) MissingSearchIndexes(ctx context.Context) (SearchIndexSet, error) {
	names := make([]string, len(searchIndexes))
	for i, index := range searchIndexes {
		names[i] = index.Name
	}
	var valid []string
	if err := s.Pool.QueryRow(ctx, `select coalesce(array_agg(c.relname::text), '{}')
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass('search_items') and c.relname = any($1::text[]) and `+searchIndexReadable,
		names).Scan(&valid); err != nil {
		return 0, fmt.Errorf("read which search indexes are built: %w", err)
	}
	missing := SearchIndexSet(1)<<len(searchIndexes) - 1
	for _, name := range valid {
		missing &^= searchIndexBit(name)
	}
	return missing, nil
}

// SearchIndexesReady is whether every one of searchIndexes is on search_items valid, ready and
// live (MissingSearchIndexes answers none), which ends the background build's task.
func (s *Store) SearchIndexesReady(ctx context.Context) (bool, error) {
	missing, err := s.MissingSearchIndexes(ctx)
	return missing == 0 && err == nil, err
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
