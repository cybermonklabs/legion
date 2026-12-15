package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// SearchBM25Indexes is the name of each bm25 index of searchIndexes, in the order
// BuildSearchIndexes builds them: the indexes api.RunBM25Compaction compacts, each of which
// compacts manually (20261216004846, searchIndexes).
func SearchBM25Indexes() []string {
	var names []string
	for _, index := range searchIndexes {
		if strings.Contains(index.Statement, "using bm25") {
			names = append(names, index.Name)
		}
	}
	return names
}

// BM25Levels is the number of segments at each level of a bm25 index, level 0 first, as
// bm25_level_counts answers them from the index's metapage. They live in the index, so a process
// that starts reads the levels the last one left.
type BM25Levels []int32

// Segments is how many segments the levels hold: a search that reads the index reads each.
func (l BM25Levels) Segments() int {
	sum := 0
	for _, count := range l {
		sum += int(count)
	}
	return sum
}

// Trimmed is the levels without the empty levels above the last that holds a segment, and level 0
// always: how a log line writes them.
func (l BM25Levels) Trimmed() []int32 {
	last := 1
	for level, count := range l {
		if count != 0 {
			last = level + 1
		}
	}
	return l[:min(last, len(l))]
}

// BM25Index is what a compaction pass reads of a bm25 index: its levels,
// pg_textsearch.segments_per_level, the count at which pg_textsearch calls a level full, and the
// index's size in bytes.
type BM25Index struct {
	Levels   BM25Levels
	PerLevel int
	Size     int64
}

// SearchIndexBuildMemory is pgmigrate.IndexBuildMaintenanceWorkMem in bytes, 1 GB: the memory a
// build or a rebuild of a search index (RebuildSearchIndex) gathers a segment in. A bm25 build
// under manual compaction writes a level-0 segment each time its work fills that memory, and merges
// none (pg_textsearch 1.5.1's tp_build_context_should_flush, src/access/build.c).
const SearchIndexBuildMemory int64 = 1 << 30

// LevelZeroFull is whether level 0 holds PerLevel segments or more. A bm25_compact_step plans one
// pass in this order (pg_textsearch 1.5.1's tp_select_compaction_plan, src/segment/compaction.c):
// segments whose documents are all deleted, then the lowest full level (tp_compaction_candidate
// looks from level 0 up), then a segment half deleted, then a run of segments of similar size. So
// a step over an index whose level 0 is full merges level 0, and over any other index it may merge
// any level: the levels read before the step tell a level-0 merge from a larger one. A level-0
// segment is one spill of a 64-page memtable, so a level-0 merge reads and writes a few hundred
// pages, where a larger one grows with the levels it merges; but a build leaves its own segments,
// each up to buildMemory's worth, at level 0 too.
func (i BM25Index) LevelZeroFull() bool {
	return len(i.Levels) > 0 && int(i.Levels[0]) >= i.PerLevel
}

// BuildSegments is how many segments a fresh build of the index would leave, a segment for each
// buildMemory of its size or part of it, rounded up: a bm25 build's segments come out about the
// index's size.
func (i BM25Index) BuildSegments(buildMemory int64) int {
	return int((i.Size + buildMemory - 1) / buildMemory)
}

// Debt is how many segments the index holds past what it keeps while its merges finish: at level
// 0, past the more of BuildSegments and PerLevel - 1, since a rebuild leaves its segments there and
// a level-0 merge runs once PerLevel lie there; at each level above, past PerLevel - 1. A level
// whose merge never finishes grows past its share by a segment each time the level below it
// merges, or, at level 0, each spill, and a merged index holds none. An index whose merges all
// finish holds debt only while writes outrun its merges, as a burst between two steps does, and
// the next steps clear it.
func (i BM25Index) Debt(buildMemory int64) int {
	if len(i.Levels) == 0 {
		return 0
	}
	debt := max(0, int(i.Levels[0])-max(i.BuildSegments(buildMemory), i.PerLevel-1))
	for level := 1; level < len(i.Levels); level++ {
		debt += max(0, int(i.Levels[level])-(i.PerLevel-1))
	}
	return debt
}

// BM25Bounds bound each transaction of a compaction pass: its statement_timeout, and its
// lock_timeout, which refuses each wait for another session's lock past it, the index's
// maintenance lock (an object lock pg_textsearch takes for a step, VACUUM and a merge) among them.
type BM25Bounds struct {
	Statement, Lock time.Duration
}

// BM25StepBounds bound each bm25_compact_step of the compaction loop (api.RunBM25Compaction):
// 4.5 s, so the step's transaction, its settings, the step and its commit, stays under the 5 s
// every transaction of the server keeps, and 100 ms of lock wait. No step runs on a session younger
// than the quiet period (api.bm25CompactionQuiet), so a failover's new sessions, whose cold cache
// holds every transaction to 2.5 s, merge nothing.
var BM25StepBounds = BM25Bounds{Statement: 4500 * time.Millisecond, Lock: 100 * time.Millisecond}

// setting is the `set local` statements that bound the rest of a transaction to b, each in whole
// milliseconds and never under one (StatementTimeout).
func (b BM25Bounds) setting() string {
	return StatementTimeoutSetting(b.Statement) + "; set local lock_timeout = " + strconv.FormatInt(StatementTimeout(b.Lock).Milliseconds(), 10)
}

// ReadBM25Index reads index's levels, pg_textsearch.segments_per_level and the index's size in a
// transaction of its own under bounds (inBM25Pass): one read of the index's metapage, under its
// ACCESS SHARE lock.
func (s *Store) ReadBM25Index(ctx context.Context, index string, bounds BM25Bounds) (BM25Index, error) {
	var read BM25Index
	err := s.inBM25Pass(ctx, bounds, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select bm25_level_counts($1::regclass), current_setting('pg_textsearch.segments_per_level')::int,
				pg_relation_size($1::regclass)`, index).Scan(&read.Levels, &read.PerLevel, &read.Size)
	})
	if err != nil {
		return BM25Index{}, fmt.Errorf("read the levels of bm25 index %s: %w", index, err)
	}
	return read, nil
}

// ErrBM25Quiet is what CompactBM25Step and RebuildSearchIndex answer, merging and rebuilding
// nothing, where the session that would do the work started less than the quiet period ago.
var ErrBM25Quiet = errors.New("the session that would compact a bm25 index started within the quiet period")

// bm25Quiet answers ErrBM25Quiet where the backend tx runs on started less than quiet ago, read
// on that backend itself. A failover reaches Dispatch on new sessions, whether the new primary is
// a postmaster that has just started or a standby promoted while it ran, so the age of the session
// that does the work is the one that tells a primary's cold caches; a session is never older than
// its server, so a server younger than quiet makes every session young too. A pool connection
// replaced for any other reason waits the period out as well.
func bm25Quiet(ctx context.Context, tx pgx.Tx, quiet time.Duration) error {
	var young bool
	if err := tx.QueryRow(ctx, `select now() - backend_start < make_interval(secs => $1::double precision)
		from pg_stat_activity where pid = pg_backend_pid()`, quiet.Seconds()).Scan(&young); err != nil {
		return fmt.Errorf("read how long this session has run: %w", err)
	}
	if young {
		return ErrBM25Quiet
	}
	return nil
}

// CompactBM25Step runs one bm25_compact_step of index in a transaction of its own under bounds
// (inBM25Pass), and answers whether it ran a pass: false where pg_textsearch found nothing to
// merge. The transaction first reads its own session's age, and answers ErrBM25Quiet, stepping
// nothing, where the session started less than quiet ago (bm25Quiet). The step takes ROW EXCLUSIVE
// on the index and then its maintenance lock, and lock_timeout refuses either wait (55P03). A merge
// checks for interrupts as it reads its sources (src/segment/merge.c), so statement_timeout ends a
// pass that runs past it (57014), and a pass ended before it publishes leaves the index as it was:
// pg_textsearch discards the unpublished output.
func (s *Store) CompactBM25Step(ctx context.Context, index string, bounds BM25Bounds, quiet time.Duration) (bool, error) {
	var ran bool
	err := s.inBM25Pass(ctx, bounds, func(tx pgx.Tx) error {
		if err := bm25Quiet(ctx, tx, quiet); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select bm25_compact_step($1::regclass)`, index).Scan(&ran)
	})
	return ran, err
}

// inBM25Pass runs fn in a transaction of its own on the shared pool, bounded first by bounds'
// statement_timeout and lock_timeout, and commits it.
func (s *Store) inBM25Pass(ctx context.Context, bounds BM25Bounds, fn func(pgx.Tx) error) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, bounds.setting()); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SearchIndexRebuildLeftovers names each bm25 index of searchIndexes that a cut-off rebuild left an
// INVALID copy of on search_items (pgmigrate.IndexRebuildLeftovers), once each, in name order of
// the copies: one catalog read on the shared pool.
func (s *Store) SearchIndexRebuildLeftovers(ctx context.Context) ([]string, error) {
	leftovers, err := pgmigrate.IndexRebuildLeftovers(ctx, s.Pool, "search_items", SearchBM25Indexes()...)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, leftover := range leftovers {
		if len(names) == 0 || names[len(names)-1] != leftover.Index {
			names = append(names, leftover.Index)
		}
	}
	return names, nil
}

// SearchIndexesRebuiltWithin names each index whose last concurrent rebuild (RebuildSearchIndex)
// finished less than interval ago on the database's clock, as search_index_rebuilds records it, in
// a transaction of its own under bounds (inBM25Pass). The record is the database's, so a process
// that starts, or another process, reads the same rebuilds.
func (s *Store) SearchIndexesRebuiltWithin(ctx context.Context, interval time.Duration, bounds BM25Bounds) ([]string, error) {
	var names []string
	err := s.inBM25Pass(ctx, bounds, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select index_name from search_index_rebuilds
			where rebuilt_at > now() - make_interval(secs => $1::double precision) order by index_name`, interval.Seconds())
		if err != nil {
			return err
		}
		names, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the search indexes rebuilt within %s: %w", interval, err)
	}
	return names, nil
}

// RebuildSearchIndex rebuilds the valid index name on search_items concurrently, with REINDEX INDEX
// CONCURRENTLY (rebuildSearchIndex), and then records the rebuild's end in search_index_rebuilds,
// in a transaction of its own under bounds (inBM25Pass), once the rebuild's session has ended. A
// rebuild that failed, one left to finish past ctx's end, or one whose session started less than
// quiet ago (ErrBM25Quiet) records nothing.
func (s *Store) RebuildSearchIndex(ctx context.Context, name string, bounds BM25Bounds, quiet time.Duration) error {
	if err := s.rebuildSearchIndex(ctx, name, bounds, quiet); err != nil {
		return err
	}
	err := s.inBM25Pass(ctx, bounds, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into search_index_rebuilds (index_name, rebuilt_at) values ($1, now())
			on conflict (index_name) do update set rebuilt_at = excluded.rebuilt_at`, name)
		return err
	})
	if err != nil {
		return fmt.Errorf("record the rebuild of the search index %s: %w", name, err)
	}
	return nil
}

// rebuildSearchIndex rebuilds the valid index name on search_items concurrently, with REINDEX INDEX
// CONCURRENTLY, through the build machinery of buildSearchIndexes: on one connection of the shared
// pool that tries SearchIndexLockKey first (acquireIndexBuildSession), so a rebuild never runs
// beside a build or another rebuild, of this process or another, and answers
// ErrSearchIndexBuildHeld, rebuilding nothing, where another session holds the key; through the
// migration runner's path for a concurrent statement (pgmigrate.Locking.ExecIndexRebuildOutlivingCancel),
// with the build's settings and lock bound, which first drops each INVALID copy an earlier rebuild of
// the index left (_ccnew before its swap, _ccold after it); and outliving ctx's end once its
// statement is sent (buildOutlivingContext), as a build does. The rebuilt index is a build's:
// under manual compaction its segments lie at level 0, a segment for each SearchIndexBuildMemory
// of its work, and it keeps its name, definition and storage parameters, compaction = 'manual'
// among them. A search that names it finds it valid throughout, so a server that read every search
// index built reads the catalog no more (api's searchIndexesMissing). An index missing or not valid
// is BuildSearchIndexes' to build, and this refuses it. Before the REINDEX, a transaction of its
// own on the rebuild's session, under bounds, reads that session's age, and a session younger than
// quiet rebuilds nothing (ErrBM25Quiet), as a step on one merges nothing.
func (s *Store) rebuildSearchIndex(ctx context.Context, name string, bounds BM25Bounds, quiet time.Duration) (err error) {
	pooled, err := s.acquireIndexBuildSession(ctx, SearchIndexLockKey, ErrSearchIndexBuildHeld)
	if err != nil {
		return err
	}
	conn := pooled.Conn()
	var outlived bool
	defer func() {
		if !outlived {
			err = s.finishIndexBuildSession(ctx, pooled, SearchIndexLockKey, searchIndexKeyName, err)
		}
	}()
	if err := bm25QuietOn(ctx, conn, bounds, quiet); err != nil {
		return err
	}
	state, err := searchIndexStateOn(ctx, conn, "search_items", name)
	if err != nil {
		return err
	}
	if state != searchIndexValid {
		return fmt.Errorf("rebuild the search index %s: it is not valid, so the search index build builds it", name)
	}
	locking := s.locking
	locking.WatchConn = s.searchIndexWatchConn
	rebuild := pgmigrate.IndexRebuild{Name: "search index rebuild " + name, Table: "search_items", Index: name}
	outlived, err = s.buildOutlivingContext(ctx, pooled, name, "search_items", func(building context.Context, sent func()) error {
		return locking.ExecIndexRebuildOutlivingCancel(building, conn, rebuild, nil, sent)
	})
	if err != nil {
		return fmt.Errorf("rebuild the search index %s: %w", name, err)
	}
	return nil
}

// bm25QuietOn reads conn's session's age in a transaction of its own on conn under bounds, and
// answers ErrBM25Quiet where the session started less than quiet ago (bm25Quiet).
func bm25QuietOn(ctx context.Context, conn *pgx.Conn, bounds BM25Bounds, quiet time.Duration) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, bounds.setting()); err != nil {
		return err
	}
	return bm25Quiet(ctx, tx, quiet)
}
