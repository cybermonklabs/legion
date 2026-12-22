package store

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// MovedCommentVectorExactWindows is the most copies of one project in moved_comment_vectors that
// the search by meaning of the moved posts reads exactly. A project holding more is walked through
// its partition's own HNSW index, which the index pass builds once the vector copy has recorded its
// end (BuildMovedCommentVectorIndexes), and is left out of the search until that index is valid.
// At production's split one project holds more (45,429 copies) and the next 6,327, so every other
// project is read exactly, about 21,500 copies together.
const MovedCommentVectorExactWindows = 10_000

// MovedCommentVectorPath is how the search by meaning of the moved posts reads one project's
// copies (MovedCommentVectorPaths).
type MovedCommentVectorPath string

const (
	// MovedCommentVectorExact reads every copy of the project, through its partition's primary key,
	// and sorts them by distance: a project at or below the bound, and one still in the default
	// partition, which has no index.
	MovedCommentVectorExact MovedCommentVectorPath = "exact"
	// MovedCommentVectorIndex walks the project's partition through its own HNSW index: a project
	// above the bound whose index is valid, ready and live.
	MovedCommentVectorIndex MovedCommentVectorPath = "index"
	// MovedCommentVectorSkipped reads nothing of the project: one above the bound whose index is not
	// valid yet, whose answer is marked meaning_partial.
	MovedCommentVectorSkipped MovedCommentVectorPath = "skipped"
)

// movedCommentVectorsPartitionAttachLockKey keeps two attaches of a partition of
// moved_comment_vectors apart, as meaningVectorsPartitionAttachLockKey does for meaning_vectors.
const movedCommentVectorsPartitionAttachLockKey int64 = 0x4d43565041525431

// MovedCommentVectorRepairBatch bounds each maintenance pass of RepairMovedCommentVectors.
const MovedCommentVectorRepairBatch = 100

var movedCommentVectorRepairQueue = repairQueue{
	table: "public.moved_comment_vector_repairs", stalled: "dispatch: moved comment vector repair stalled",
}

// movedCommentVectorFacts is, for each project the SQL select projects names, under the alias p:
// its key; the name of its own partition of moved_comment_vectors, null while its copies are in the
// default partition; how many copies it holds, counted to at most the parameter cap, so a large
// project costs the count no more than the bound; and whether its partition's HNSW index
// (<partition>_hnsw) is valid, ready and live. The search, the index pass and the settle of the
// copy all read a project's size and index through it, so they count alike.
func movedCommentVectorFacts(projects, cap string) string {
	return `select p.key, c.relname::text,
	       (select count(*) from (select from public.moved_comment_vectors v where v.project_key = p.key limit ` + cap + `) n),
	       coalesce((select ` + searchIndexReadable + ` from pg_class x join pg_index i on i.indexrelid = x.oid
	                  where x.relnamespace = c.relnamespace and x.relname = c.relname || '_hnsw' and i.indrelid = c.oid), false)
	  from (` + projects + `) p
	  left join lateral (
	    select c.oid, c.relname, c.relnamespace from pg_inherits h join pg_class c on c.oid = h.inhrelid
	     where h.inhparent = 'public.moved_comment_vectors'::regclass and c.relnamespace = 'public'::regnamespace
	       and c.relname = public.moved_comment_vectors_partition_name(p.key)
	  ) c on true`
}

// movedCommentVectorFact is one row of movedCommentVectorFacts.
type movedCommentVectorFact struct {
	project, partition string
	copies             int64
	indexed            bool
}

func (f movedCommentVectorFact) path(bound int) MovedCommentVectorPath {
	switch {
	case f.partition == "", f.copies <= int64(bound):
		return MovedCommentVectorExact
	case f.indexed:
		return MovedCommentVectorIndex
	}
	return MovedCommentVectorSkipped
}

func readMovedCommentVectorFacts(ctx context.Context, q Queryer, statement string, args ...any) ([]movedCommentVectorFact, error) {
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	return scanMovedCommentVectorFacts(rows)
}

func scanMovedCommentVectorFacts(rows pgx.Rows) ([]movedCommentVectorFact, error) {
	defer rows.Close()
	var facts []movedCommentVectorFact
	for rows.Next() {
		var fact movedCommentVectorFact
		var partition *string
		if err := rows.Scan(&fact.project, &partition, &fact.copies, &fact.indexed); err != nil {
			return nil, err
		}
		if partition != nil {
			fact.partition = *partition
		}
		facts = append(facts, fact)
	}
	return facts, rows.Err()
}

// movedCommentVectorPathsStatement is the read of MovedCommentVectorPaths: $1 every project, $2
// the projects named, $3 the count's cap, the bound plus one.
var movedCommentVectorPathsStatement = movedCommentVectorFacts(`select key from public.projects where $1 or key = any($2::text[])`, `$3`)

// MovedCommentVectorPaths answers how the search by meaning of the moved posts reads each project
// it reads: each of projects, or, where every is true, every project. Each project is decided
// apart, by its own copies counted to bound plus one and its own index, so a project the search
// does not read changes no path of another. It reads in q.
func MovedCommentVectorPaths(ctx context.Context, q Queryer, projects []string, every bool, bound int) (map[string]MovedCommentVectorPath, error) {
	if !every && len(projects) == 0 {
		return map[string]MovedCommentVectorPath{}, nil
	}
	facts, err := readMovedCommentVectorFacts(ctx, q, movedCommentVectorPathsStatement, every, projects, bound+1)
	if err != nil {
		return nil, fmt.Errorf("read the moved posts' copies of each project: %w", err)
	}
	return movedCommentVectorPathsOf(facts, bound), nil
}

// QueueMovedCommentVectorPaths queues on batch the read MovedCommentVectorPaths makes, so a caller
// that sends a batch anyway pays no round trip of its own for it, and sets *paths from its rows
// once the batch's results are read. A read of no project queues nothing.
func QueueMovedCommentVectorPaths(batch *pgx.Batch, projects []string, every bool, bound int, paths *map[string]MovedCommentVectorPath) {
	*paths = map[string]MovedCommentVectorPath{}
	if !every && len(projects) == 0 {
		return
	}
	batch.Queue(movedCommentVectorPathsStatement, every, projects, bound+1).Query(func(rows pgx.Rows) error {
		facts, err := scanMovedCommentVectorFacts(rows)
		if err != nil {
			return fmt.Errorf("read the moved posts' copies of each project: %w", err)
		}
		*paths = movedCommentVectorPathsOf(facts, bound)
		return nil
	})
}

func movedCommentVectorPathsOf(facts []movedCommentVectorFact, bound int) map[string]MovedCommentVectorPath {
	paths := make(map[string]MovedCommentVectorPath, len(facts))
	for _, fact := range facts {
		paths[fact.project] = fact.path(bound)
	}
	return paths
}

// EnsureMovedCommentVectorPartitions gives each project with no partition of moved_comment_vectors
// its own, as EnsureMeaningVectorPartitions does for meaning_vectors: per project, in a transaction
// of its own, the project's copies moved out of the default partition into a table made like the
// parent, which is then attached (attachMovedCommentVectorPartitionInTx). An attach that times out
// is logged at INFO and tried again on the next pass.
func (s *Store) EnsureMovedCommentVectorPartitions(ctx context.Context) error {
	rows, err := s.Pool.Query(ctx, `select p.key, public.moved_comment_vectors_partition_name(p.key)
		from public.projects p
		where not exists (
		  select from pg_inherits h join pg_class c on c.oid = h.inhrelid
		   where h.inhparent = 'public.moved_comment_vectors'::regclass and c.relnamespace = 'public'::regnamespace
		     and c.relname = public.moved_comment_vectors_partition_name(p.key))
		order by p.key`)
	if err != nil {
		return fmt.Errorf("list missing moved comment vector partitions: %w", err)
	}
	type project struct{ key, table string }
	missing, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (project, error) {
		var p project
		return p, row.Scan(&p.key, &p.table)
	})
	if err != nil {
		return fmt.Errorf("list missing moved comment vector partitions: %w", err)
	}
	for _, p := range missing {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			return attachMovedCommentVectorPartitionInTx(ctx, tx, p.key, p.table)
		})
		if err == nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			slog.Info("dispatch: moved comment vector partition attach timed out", "project", p.key, "error", err)
		} else {
			slog.Error("dispatch: moved comment vector partition attach failed", "project", p.key, "error", err)
		}
	}
	return ctx.Err()
}

// attachMovedCommentVectorPartitionInTx makes the project key's partition table of
// moved_comment_vectors in tx, moves the project's copies out of the default partition into it,
// queues each moved comment's repair, and attaches it, under lock_timeout = '500ms' and a try of
// the attach key. A copies trigger planned before the attach commits can still write against the
// default partition after the rows move, so each comment whose copies moved is repaired once the
// writers older than the attach have ended (RepairMovedCommentVectors).
func attachMovedCommentVectorPartitionInTx(ctx context.Context, tx pgx.Tx, key, table string) error {
	if _, err := tx.Exec(ctx, `set local lock_timeout = '500ms'`); err != nil {
		return err
	}
	var locked bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1)`, movedCommentVectorsPartitionAttachLockKey).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return nil
	}
	var attached bool
	if err := tx.QueryRow(ctx, `select exists (select from pg_inherits h join pg_class c on c.oid = h.inhrelid
		where h.inhparent = 'public.moved_comment_vectors'::regclass and c.relnamespace = 'public'::regnamespace
		  and c.relname = $1)`, table).Scan(&attached); err != nil {
		return err
	}
	if attached {
		return nil
	}
	if _, err := tx.Exec(ctx, `lock table public.moved_comment_vectors_default in access exclusive mode`); err != nil {
		return err
	}
	var literal string
	if err := tx.QueryRow(ctx, `select quote_literal($1::text)`, key).Scan(&literal); err != nil {
		return err
	}
	child := pgx.Identifier{"public", table}.Sanitize()
	constraint := pgx.Identifier{table + "_project_check"}.Sanitize()
	if _, err := tx.Exec(ctx, `create table `+child+` (like public.moved_comment_vectors including all)`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `alter table `+child+` add constraint `+constraint+` check (project_key = `+literal+`)`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `with moved as (delete from public.moved_comment_vectors_default where project_key = $1 returning *),
		copied as (insert into `+child+` select * from moved returning comment_id)
		insert into public.moved_comment_vector_repairs (comment_id) select distinct comment_id from copied`, key); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `alter table public.moved_comment_vectors attach partition `+child+` for values in (`+literal+`)`)
	return err
}

// BuildMovedCommentVectorIndexes builds the HNSW index of each partition of moved_comment_vectors
// whose project holds more than bound copies and whose index is not valid, never the default
// partition's, and answers the names it built. It builds nothing until the vector copy has
// recorded its end (embeddings_copy.ended), so the copy's batches make no graph inserts. It reads
// what is owed on a pooled connection first, and takes a build session only when an index is owed,
// under the key of the meaning vectors' index builds, whatever the state of meaning_vectors_fill:
// a build of meaning_vectors that holds the key makes this pass build nothing
// (ErrMeaningVectorIndexBuildHeld), and the next pass tries again. Each build is a concurrent build
// of `using hnsw (embedding vector_cosine_ops)` with meaning_vectors' m and ef_construction, the
// graphs the base's message arm walked for these posts, so a walk above the bound loses no hit to a
// sparser graph. It goes through the runner's IndexBuild, which first drops an index of the name a
// failed build left invalid.
func (s *Store) BuildMovedCommentVectorIndexes(ctx context.Context, bound int) (built []string, err error) {
	var ended bool
	if err := s.Pool.QueryRow(ctx, `select ended from embeddings_copy where singleton`).Scan(&ended); err != nil {
		return nil, fmt.Errorf("read whether the copy of the moved posts' windows ended: %w", err)
	}
	if !ended {
		return nil, nil
	}
	owed, err := s.owedMovedCommentVectorIndexes(ctx, s.Pool, bound)
	if err != nil || len(owed) == 0 {
		return nil, err
	}
	pooled, err := s.acquireIndexBuildSession(ctx, meaningVectorsIndexLockKey, ErrMeaningVectorIndexBuildHeld)
	if err != nil {
		return nil, err
	}
	var outlived bool
	defer func() {
		if !outlived {
			err = s.finishIndexBuildSession(ctx, pooled, meaningVectorsIndexLockKey, "the meaning vector index build lock", err)
		}
	}()
	locking := s.locking
	locking.WatchConn = s.searchIndexWatchConn
	for _, part := range owed {
		name := part + "_hnsw"
		table := pgx.Identifier{"public", part}.Sanitize()
		state, err := searchIndexStateOn(ctx, pooled.Conn(), table, name)
		if err != nil {
			return built, err
		}
		if state == searchIndexValid {
			continue
		}
		build := pgmigrate.IndexBuild{
			Name: "moved comment vector index " + name, Schema: "public", Table: part, Index: name,
			Definition: fmt.Sprintf(`using hnsw (embedding vector_cosine_ops)
			with (m = %d, ef_construction = %d)`, meaningVectorsHNSWM, meaningVectorsHNSWEFConstruction),
		}
		started := time.Now()
		slog.Info("dispatch: building a moved comment vector index", "index", name, "leftover", state == searchIndexLeftover)
		var buildErr error
		outlived, buildErr = s.buildOutlivingContext(ctx, pooled, name, table, func(sent func()) error {
			return locking.ExecIndexBuildOutlivingCancel(ctx, pooled.Conn(), build, nil, sent)
		})
		if buildErr != nil {
			return built, fmt.Errorf("build moved comment vector index %s: %w", name, buildErr)
		}
		slog.Info("dispatch: built a moved comment vector index", "index", name, "took", time.Since(started).String())
		built = append(built, name)
	}
	return built, nil
}

// owedMovedCommentVectorIndexes is the name of each partition of moved_comment_vectors whose project
// holds more than bound copies and whose index is not valid, in name order.
func (s *Store) owedMovedCommentVectorIndexes(ctx context.Context, q Queryer, bound int) ([]string, error) {
	facts, err := readMovedCommentVectorFacts(ctx, q, movedCommentVectorFacts(`select key from public.projects`, `$1`), bound+1)
	if err != nil {
		return nil, fmt.Errorf("list the moved comment vector partitions owed an index: %w", err)
	}
	var owed []string
	for _, f := range facts {
		if f.path(bound) == MovedCommentVectorSkipped {
			owed = append(owed, f.partition)
		}
	}
	slices.Sort(owed)
	return owed, nil
}

// RepairMovedCommentVectors writes again from embeddings the copies of at most limit queued moved
// posts (moved_comment_vector_repairs), each once every transaction older than the pass's first
// sight of its row has ended, as RepairMeaningVectorOwners repairs meaning_vectors' owners, and
// answers how many it repaired. The posts are one batch in one short transaction
// (repairMovedCommentVectorBatch), which takes each post's message-side key of
// meaning_vectors_sync by a try, the key a window write of the post and a batch of the vector copy
// hold, and leaves a post whose key is held queued for a later pass. The caller holds the
// maintenance sweep lease.
func RepairMovedCommentVectors(ctx context.Context, pool *Pool, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	limit = min(limit, MovedCommentVectorRepairBatch)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := observeRepairs(ctx, pool, movedCommentVectorRepairQueue, limit); err != nil {
		return 0, err
	}
	return repairMovedCommentVectorBatch(ctx, pool, limit)
}

// repairMovedCommentVectorBatch claims at most limit queued posts, skipping rows another pass holds,
// takes the key of each it can, deletes every copy of those posts from every partition, the
// default among them, in one statement, since a copies trigger planned before an attach can have
// written a post's copy where its project's partition no longer is, copies each post's marked
// windows that hold a vector and a project anew, and deletes their queue rows. A post whose key is
// held keeps its row for a later pass. A statement that meets a lock it cannot take within the
// repair's lock_timeout, as the attach's lock of the default partition, ends the batch with
// nothing repaired.
func repairMovedCommentVectorBatch(ctx context.Context, pool *Pool, limit int) (int, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, fmt.Errorf("begin a moved comment vector repair: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, meaningVectorOwnerRepairBounds); err != nil {
		return 0, fmt.Errorf("bound a moved comment vector repair: %w", err)
	}
	horizon, err := readRepairHorizon(ctx, tx)
	if err != nil {
		return 0, err
	}
	if horizon.preparedGID != nil {
		return 0, warnStalledRepair(ctx, tx, movedCommentVectorRepairQueue, horizon)
	}
	var ids []int64
	var posts []string
	if err := tx.QueryRow(ctx, `with claimed as (
		select r.id, r.comment_id from public.moved_comment_vector_repairs r
		 where r.seen_at is not null and ($1::timestamptz is null or r.seen_at < $1::timestamptz)
		 order by r.seen_at, r.id limit $2 for update skip locked
	), keyed as materialized (
		select c.id, c.comment_id
		  from claimed c
		 where pg_try_advisory_xact_lock(hashtextextended('meaning_vectors:message_block/message/' || c.comment_id::text, 0))
	)
	select coalesce(array_agg(id), '{}'), coalesce(array_agg(distinct comment_id::text), '{}') from keyed`,
		horizon.oldest, limit).Scan(&ids, &posts); err != nil {
		return 0, fmt.Errorf("claim moved comment vector repairs: %w", err)
	}
	if len(ids) == 0 {
		if horizon.oldest != nil {
			return 0, warnStalledRepair(ctx, tx, movedCommentVectorRepairQueue, horizon)
		}
		return 0, nil
	}
	owners := make([]string, len(posts))
	for i, post := range posts {
		owners[i] = "comment/" + post
	}
	repair := &pgx.Batch{}
	repair.Queue(`delete from public.moved_comment_vectors where comment_id = any($1::uuid[])`, posts)
	repair.Queue(`insert into public.moved_comment_vectors
		  (project_key, id, comment_id, covers, model, embedded_at, embedded_hash, content_hash, embedding)
		select e.project_key, e.id, split_part(split_part(e.id, '#', 1), '/', 2)::uuid, e.covers, e.model, e.embedded_at,
		       e.embedded_hash, e.content_hash, e.embedding
		  from public.embeddings e
		 where e.kind = 'comment_block' and split_part(e.id, '#', 1) = any($1::text[])
		   and e.moved and e.embedding is not null and e.model is not null and e.project_key is not null`, owners)
	repair.Queue(`delete from public.moved_comment_vector_repairs where id = any($1::bigint[])`, ids)
	if err := tx.SendBatch(ctx, repair).Close(); err != nil {
		if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			return 0, nil
		}
		return 0, fmt.Errorf("repair the copies of %d moved posts: %w", len(posts), err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit a moved comment vector repair: %w", err)
	}
	return len(posts), nil
}
