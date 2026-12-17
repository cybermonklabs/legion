package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/poolguard"
)

// CacheReplayLease is the lease of the cache replay (Store.RunCacheReplay): one process at a time
// loads the hot relations again after the database's postmaster starts.
const CacheReplayLease = "cache-replay"

// cacheReplayInterval is how often the cache replay reads when the postmaster started. After a
// failover a connection to the new primary can be made again within about a minute (Cloud SQL's
// "About high availability"), so the replay starts within half a minute of the first.
const cacheReplayInterval = 30 * time.Second

// cacheReplayRangeBlocks is how many blocks one statement of the replay loads: 8 MiB of 8 kB
// blocks. Read one at a time at production's time per block read, 0.687 ms, a range takes 0.7 s;
// pg_prewarm reads a range in block order, which the storage serves faster than that.
const cacheReplayRangeBlocks = 1024

// cacheReplayStatementBound is the statement_timeout of each statement of the replay, which the
// server ends with 57014 past it: about three ranges read at production's time per block read, and
// well inside the 5 s within which every transaction of Dispatch ends. A range it ends gives up its
// relation, and the replay goes on with the next one.
const cacheReplayStatementBound = 2 * time.Second

// cacheReplayBounds is the first statement of each range's batch, so that the range's one implicit
// transaction runs under the replay's statement bound and takes its relation's lock as a try: a
// relation a migration holds is given up, not waited for.
var cacheReplayBounds = `select set_config('statement_timeout', '` +
	strconv.FormatInt(StatementTimeout(cacheReplayStatementBound).Milliseconds(), 10) + `', true), set_config('lock_timeout', '1ms', true)`

// cacheReplayRange loads the blocks $3 to $4 of the relation $1 in the mode $2, up to the
// relation's last block as it stands, and answers how many it loaded: no row where the relation
// is gone or ends before $3, so the replay stops at it rather than fail on a relation a vacuum
// shortened or a migration dropped.
const cacheReplayRange = `select pg_prewarm(c.oid, $2, 'main', $3::bigint,
		least($4::bigint, pg_relation_size(c.oid) / current_setting('block_size')::bigint - 1))
	from pg_class c
	where c.oid = $1::oid and pg_relation_size(c.oid) / current_setting('block_size')::bigint > $3::bigint`

// cacheReplayTables are the tables whose primary keys the replay loads after the vector, keyword
// and queue indexes. They are the tables whose pages, or whose indexes' pages, were among the
// twenty relations holding the most of shared_buffers at the end of the measured window of the
// recipe's cold restart and of its cold failover (pg_buffercache, short-transactions.sh cold-case
// --case restart and --case failover), on the fixture sized from production's census
// (cmd/dispatch-seed --profile expert-press), by the most buffers first.
var cacheReplayTables = []string{
	"search_coverage_deltas", "embeddings", "graph_nodes", "artifacts", "search_items", "block_refs",
	"graph_tuples", "refs", "artifact_versions", "ask_blocks", "asks", "refs_forms_owed",
}

// cacheReplayIndexes are the indexes the replay loads by name, after the search indexes and before
// the primary keys: the embedding queue's batch read, the first statement of each of its passes,
// walks embeddings_pending (embedqueue's claimBoundStatement), and on the recipe's fixture a walk
// of it from its head, past the entries of embedded rows that a vacuum had not removed, read 10,586
// pages from storage, past the read's 3.5 s bound, so a queue started cold claimed nothing until
// its passes had read the index in. The search indexes come first because a search answers 503
// until they are warm, while a batch read its bound ends leaves the pages it read in memory, so the
// queue's next passes read the rest.
var cacheReplayIndexes = []string{"embeddings_pending"}

// cacheReplayRelations lists what the replay loads, in the order it loads it: the valid HNSW
// indexes, found by their access method, so the partitions of meaning_vectors are among them; the
// valid bm25 indexes, pg_textsearch's access method; the indexes $2 names that exist; then the
// primary keys of the tables $1 names that exist. Each list runs from its smallest relation, so the
// small indexes a request reads first are warm before the largest is read. A relation with no
// storage, a partitioned index, has no block to load.
const cacheReplayRelations = `with listed as (
		select i.indexrelid as oid, case am.amname when 'hnsw' then 1 else 2 end as list
		from pg_index i
		join pg_class c on c.oid = i.indexrelid
		join pg_am am on am.oid = c.relam
		where am.amname in ('hnsw', 'bm25') and i.indisvalid and i.indisready and c.relkind = 'i'
		union all
		select to_regclass(n)::oid, 0
		from unnest($2::text[]) n
		where to_regclass(n) is not null
		union all
		select i.indexrelid, 4
		from pg_index i
		join pg_class c on c.oid = i.indexrelid
		where i.indisprimary and c.relkind = 'i'
			and i.indrelid in (select to_regclass(t) from unnest($1::text[]) t)
	)
	select l.oid, l.oid::regclass::text, l.list, pg_relation_size(l.oid),
		pg_relation_size(l.oid) / current_setting('block_size')::bigint
	from listed l
	where pg_relation_size(l.oid) > 0
	order by l.list, pg_relation_size(l.oid), l.oid::regclass::text`

// cacheReplayLists names each list of cacheReplayRelations, as the replay's lines name it.
var cacheReplayLists = map[int]string{0: "queue", 1: "hnsw", 2: "bm25", 3: "queue", 4: "primary key"}

// The modes of pg_prewarm the replay loads a relation in: into shared_buffers, or into the
// operating system's page cache by a read of each block.
const (
	cacheReplayBuffer = "buffer"
	cacheReplayRead   = "read"
)

// cacheReplayBufferShare is the share of shared_buffers the replay loads into it: a quarter, the
// size past which PostgreSQL scans a relation through a small ring of buffers rather than let it
// take over the pool (heapam's initscan reads a table larger than NBuffers / 4 with a bulk-read
// strategy). Taking no more leaves three quarters of the pool to the pages the requests after the
// start bring in, while every buffer the replay loads is one fewer a request reads from disk.
const cacheReplayBufferShare = 4

// replayRelation is one relation the replay loads.
type replayRelation struct {
	oid           uint32
	name, list    string
	bytes, blocks int64
	mode          string
}

// replayModes sets each relation's mode by its size against sharedBuffers, the bytes of
// shared_buffers: taken from the smallest, each relation that fits with the smaller ones into
// cacheReplayBufferShare of it loads into shared_buffers ('buffer'), and every larger one into
// the page cache ('read'), so one index the size of the pool, as production's embeddings_cosine
// (67.6 GB against shared_buffers of 73.2 GB), pushes out no page a request reads. It answers the
// bytes it loads into shared_buffers.
//
// 'read' and not 'prefetch', measured on a builds-linux Job's disk with PostgreSQL 18: a table of
// 121,213 blocks (947 MiB), dropped from the page cache, loaded in ranges of 1,024 blocks in 4.4 s
// by 'read' (37 ms a range, 91 ms the longest) and in 13.6 s by 'prefetch' (115 ms a range), whose
// posix_fadvise of each block costs more than the read it asks for; after either, a read of the
// table took 0.39 s, so both left it in the page cache. A read also ends only once its blocks are
// read, so the rest after it, as long as it ran, holds the replay to half the storage's time.
func replayModes(relations []replayRelation, sharedBuffers int64) int64 {
	order := make([]int, len(relations))
	for index := range order {
		order[index] = index
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(relations[a].bytes, relations[b].bytes) })
	budget, buffered := sharedBuffers/cacheReplayBufferShare, int64(0)
	for _, index := range order {
		relation := &relations[index]
		relation.mode = cacheReplayRead
		if buffered+relation.bytes <= budget {
			relation.mode = cacheReplayBuffer
			buffered += relation.bytes
		}
	}
	return buffered
}

// cacheReplay loads the hot relations again once the database's postmaster is one other than the
// one it last loaded them for (Store.RunCacheReplay). Its fields beyond pool are its tests' seams,
// each production's in newCacheReplay.
type cacheReplay struct {
	pool   *Pool
	logger *slog.Logger
	// clock paces the rest after each range.
	clock clock.Clock
	// postmasterStart reads when the server's postmaster started, and sharedBuffers the bytes of
	// its shared_buffers.
	postmasterStart func(ctx context.Context) (time.Time, error)
	sharedBuffers   func(ctx context.Context) (int64, error)
	tables, indexes []string
	rangeBlocks     int64
}

func newCacheReplay(pool *Pool) *cacheReplay {
	replay := &cacheReplay{pool: pool, clock: clock.Real(), tables: cacheReplayTables, indexes: cacheReplayIndexes, rangeBlocks: cacheReplayRangeBlocks}
	replay.postmasterStart = func(ctx context.Context) (time.Time, error) {
		var started time.Time
		err := pool.QueryRow(ctx, `select pg_postmaster_start_time()`).Scan(&started)
		return started, err
	}
	replay.sharedBuffers = func(ctx context.Context) (int64, error) {
		var bytes int64
		err := pool.QueryRow(ctx, `select pg_size_bytes(current_setting('shared_buffers'))`).Scan(&bytes)
		return bytes, err
	}
	return replay
}

// RunCacheReplay loads the database's hot relations again after its postmaster starts, until ctx
// ends. Cloud SQL offers no flag for pg_prewarm's automatic prewarm (autoprewarm, which needs the
// library in shared_preload_libraries), but it supports the extension's pg_prewarm function
// (migration 20261216173438), so this loop does the replay half of that work itself, from a fixed
// list (cacheReplayRelations).
//
// Every cacheReplayInterval, from a tick at start, it takes the lease CacheReplayLease
// (duty.RunLeased) and reads when the postmaster started. A start other than the one cache_replay
// records, or any start where it records none, is replayed: each relation in turn, in its mode
// (replayModes), cacheReplayRangeBlocks at a time, each range one batch and so one implicit
// transaction under cacheReplayBounds, with a rest as long as the range ran after it. Once the list
// is loaded it records the start. A process that stops mid-replay, or a replay a failover cuts,
// records nothing, so the next holder of the lease replays that start from the beginning.
//
// Other, not only later: a restart gives a later start, but a failover's new primary can be a
// standby whose postmaster started before the one it replaces (the bm25 compaction's quiet period
// in cmd/dispatch/README.md, "Background loops"), and its caches are cold all the same.
//
// It writes at INFO the replay's start, each relation it loaded with its mode and length, and its
// end, and at WARN each relation it gave up and a replay that stopped.
func (s *Store) RunCacheReplay(ctx context.Context, leases duty.Leases) {
	newCacheReplay(s.Pool).run(ctx, leases)
}

// run is RunCacheReplay's loop, its lease's lines going where the replay's own do.
func (r *cacheReplay) run(ctx context.Context, leases duty.Leases) {
	duty.RunLeasedTo(poolguard.WithTransactionTracking(ctx), r.logger, leases, CacheReplayLease, cacheReplayInterval, duty.TickAtStart, r.pass)
}

func (r *cacheReplay) log() *slog.Logger {
	if r.logger == nil {
		return slog.Default()
	}
	return r.logger
}

// pass is one tick's work under the lease: the replay where the postmaster's start is not the one
// last replayed.
func (r *cacheReplay) pass(ctx context.Context) {
	if err := r.replay(ctx); err != nil && ctx.Err() == nil {
		r.log().Warn("dispatch: cache replay stopped; the next holder of its lease replays the start again", "error", err)
	}
}

func (r *cacheReplay) replay(ctx context.Context) error {
	started, err := r.postmasterStart(ctx)
	if err != nil {
		return fmt.Errorf("read when the postmaster started: %w", err)
	}
	var replayed time.Time
	switch err := r.pool.QueryRow(ctx, `select postmaster_start from cache_replay`).Scan(&replayed); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return fmt.Errorf("read the start last replayed: %w", err)
	case started.Equal(replayed):
		return nil
	}
	sharedBuffers, err := r.sharedBuffers(ctx)
	if err != nil {
		return fmt.Errorf("read shared_buffers: %w", err)
	}
	relations, err := r.relations(ctx)
	if err != nil {
		return err
	}
	buffered := replayModes(relations, sharedBuffers)
	var blocks int64
	for _, relation := range relations {
		blocks += relation.blocks
	}
	began := r.clock.Now()
	r.log().Info("dispatch: cache replay began", "postmaster_start", started, "replayed_start", replayed,
		"relations", len(relations), "blocks", blocks, "shared_buffers_bytes", sharedBuffers,
		"buffer_budget_bytes", sharedBuffers/cacheReplayBufferShare, "buffer_bytes", buffered)
	var loaded int64
	gaveUp := 0
	for _, relation := range relations {
		relationBegan := r.clock.Now()
		read, ranges, err := r.load(ctx, relation)
		loaded += read
		if err != nil {
			if _, cut := FailoverCut(err); cut || ctx.Err() != nil {
				return fmt.Errorf("load %s: %w", relation.name, err)
			}
			gaveUp++
			r.log().Warn("dispatch: cache replay gave up a relation", "relation", relation.name, "list", relation.list,
				"mode", relation.mode, "blocks_loaded", read, "blocks", relation.blocks, "error", err)
			continue
		}
		r.log().Info("dispatch: cache replay loaded a relation", "relation", relation.name, "list", relation.list,
			"mode", relation.mode, "bytes", relation.bytes, "blocks", read, "ranges", ranges,
			"elapsed_ms", r.clock.Now().Sub(relationBegan).Milliseconds())
	}
	if _, err := r.pool.Exec(ctx, `insert into cache_replay (one, postmaster_start) values (true, $1)
		on conflict (one) do update set postmaster_start = excluded.postmaster_start, replayed_at = now()`, started); err != nil {
		return fmt.Errorf("record the start replayed: %w", err)
	}
	r.log().Info("dispatch: cache replay ended", "postmaster_start", started, "relations", len(relations),
		"given_up", gaveUp, "blocks", loaded, "elapsed_ms", r.clock.Now().Sub(began).Milliseconds())
	return nil
}

// relations reads the list the replay loads (cacheReplayRelations).
func (r *cacheReplay) relations(ctx context.Context) ([]replayRelation, error) {
	rows, err := r.pool.Query(ctx, cacheReplayRelations, r.tables, r.indexes)
	if err != nil {
		return nil, fmt.Errorf("list the relations to replay: %w", err)
	}
	var relations []replayRelation
	var relation replayRelation
	var list int
	if _, err := pgx.ForEachRow(rows, []any{&relation.oid, &relation.name, &list, &relation.bytes, &relation.blocks}, func() error {
		relation.list = cacheReplayLists[list]
		relations = append(relations, relation)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("list the relations to replay: %w", err)
	}
	return relations, nil
}

// load reads relation's blocks a range at a time, one statement each (loadRange), resting after
// each statement as long as it ran, and answers the blocks it loaded and its ranges.
func (r *cacheReplay) load(ctx context.Context, relation replayRelation) (int64, int, error) {
	var loaded int64
	ranges := 0
	for first := int64(0); first < relation.blocks; first += r.rangeBlocks {
		began := r.clock.Now()
		read, ok, err := r.loadRange(ctx, relation, first, min(first+r.rangeBlocks, relation.blocks)-1)
		if err != nil || !ok {
			return loaded, ranges, err
		}
		loaded += read
		ranges++
		if err := r.clock.Sleep(ctx, r.clock.Now().Sub(began)); err != nil {
			return loaded, ranges, err
		}
	}
	return loaded, ranges, nil
}

// loadRange loads the blocks first to last of relation in its mode (cacheReplayRange) in a batch
// whose first statement sets the range's bounds (cacheReplayBounds), and answers the blocks it
// loaded, and false where the relation is gone or ends before first.
func (r *cacheReplay) loadRange(ctx context.Context, relation replayRelation, first, last int64) (int64, bool, error) {
	var loaded int64
	found := true
	batch := &pgx.Batch{}
	batch.Queue(cacheReplayBounds)
	batch.Queue(cacheReplayRange, relation.oid, relation.mode, first, last).QueryRow(func(row pgx.Row) error {
		err := row.Scan(&loaded)
		if errors.Is(err, pgx.ErrNoRows) {
			found = false
			return nil
		}
		return err
	})
	if err := r.pool.SendBatch(ctx, batch).Close(); err != nil {
		return 0, false, err
	}
	return loaded, found, nil
}
