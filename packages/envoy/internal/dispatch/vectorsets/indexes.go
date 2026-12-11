package vectorsets

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Index is one index of a set of the new store: its name and the statement that builds it.
type Index struct {
	Name, Statement string
}

// MeaningKinds is the kinds the meaning arms read, as a SQL list, in the order main's
// embeddings_kind_project (migration 20261110155257) lists them in its predicate, which the
// B-tree of a set lists too. It is exported because a caller that writes a set's rows itself
// (cmd/dispatch-seed) splices the same list rather than keeping a copy of it.
const MeaningKinds = `('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')`

// setRowsTable is the table of every set of the new store, which the index statements name as
// main's index migrations name theirs, without the schema.
const setRowsTable = "embedding_set_rows"

// kindIndexKinds is each kind whose meaning arm reads an HNSW index of the kind's vectors alone,
// beside the index of every kind's (dispatch://INFRA-6601), in the order of main's migrations that
// build those indexes for the set embeddings holds: 20261206023335_embeddings_cosine_issue,
// 20261206023336_embeddings_cosine_ask_part and 20261206023337_embeddings_cosine_message_block.
var kindIndexKinds = []string{"issue", "ask_part", "message_block"}

// IndexStatements is the base indexes of set, at its size, in the shape main builds for the set
// embeddings holds (case B of dispatch://INFRA-5538's plan: dispatch://INFRA-6548's per-kind and
// per-project indexes are not on main): the B-tree on kind and project that the scoped meaning
// arms read, as main's embeddings_kind_project (20261110155257); one HNSW index over the set's
// vectors of every kind, as main's embeddings_cosine (0072), which the document and comment arms
// walk; and, in dispatch://INFRA-6601's shape, one HNSW index over the set's vectors of each kind
// of kindIndexKinds alone, partial on `kind = '<kind>' and embedding is not null`, as main's
// embeddings_cosine_issue, embeddings_cosine_ask_part and embeddings_cosine_message_block
// (20261206023335 to 20261206023337), which the issue, ask and message arms walk. Each HNSW index
// takes those migrations' options (none: pgvector's defaults). Each index is partial on the set's
// id, written as a literal, since the planner proves a partial index's predicate only from
// literals, and each is built concurrently (BuildIndexes). The HNSW indexes' expression is
// vectorExpression, the one a reader orders by (OrderExpression), so the planner matches the two.
//
// The embeddings store's set answers none: its indexes are main's, which its migrations build.
func IndexStatements(set Set) []Index {
	if set.Store != SetRowsStore {
		return nil
	}
	id := strconv.FormatInt(set.ID, 10)
	kindProject := setRowsTable + "_" + id + "_kind_project"
	cosine := setRowsTable + "_" + id + "_cosine"
	hnsw := " on " + setRowsTable + " using hnsw ((" + vectorExpression(set, "embedding") + ") vector_cosine_ops) where set_id = " + id
	indexes := make([]Index, 0, 2+len(kindIndexKinds))
	indexes = append(indexes,
		Index{kindProject, "create index concurrently if not exists " + kindProject + " on " + setRowsTable +
			" (kind, project_key) where set_id = " + id + " and kind in " + MeaningKinds},
		Index{cosine, "create index concurrently if not exists " + cosine + hnsw + " and embedding is not null"})
	for _, kind := range kindIndexKinds {
		name := cosine + "_" + kind
		indexes = append(indexes, Index{name,
			"create index concurrently if not exists " + name + hnsw + " and kind = '" + kind + "' and embedding is not null"})
	}
	return indexes
}

// vectorExpression is column, a set's stored vector, as its HNSW index holds it and its readers
// order by it: cast to the set's size for a set of the new store, whose column has none, and as it
// stands for the embeddings store's, whose column is vector(1536).
func vectorExpression(set Set, column string) string {
	if set.Store != SetRowsStore {
		return column
	}
	return column + "::vector(" + strconv.Itoa(set.Dimension) + ")"
}

// OrderExpression is the distance a reader of set orders its candidates by: the cosine distance
// from column, a reader's stored vector (`e.embedding`), to query, its query vector
// (`$9::vector`). For the embeddings store's set it is main's text, `e.embedding <=> $9::vector`;
// for a set of the new store it is the expression the set's HNSW index holds (vectorExpression),
// `(e.embedding::vector(N)) <=> $9::vector`, which the planner reads that index by
// (TestTheReadersOrderExpressionMatchesTheIndex).
func OrderExpression(set Set, column, query string) string {
	if set.Store != SetRowsStore {
		return column + " <=> " + query
	}
	return "(" + vectorExpression(set, column) + ") <=> " + query
}

// indexStates answers, of the indexes of embedding_set_rows named names, whether each is valid and
// ready, as pg_index holds them; an index the catalog does not hold is absent from the answer.
const indexStates = `
	select c.relname::text, i.indisvalid and i.indisready
	from pg_index i join pg_class c on c.oid = i.indexrelid
	where i.indrelid = to_regclass('public.embedding_set_rows') and c.relname = any($1)`

// indexed reads, for each index of names, whether pg_index holds it valid and ready.
func indexed(ctx context.Context, q querier, names []string) (map[string]bool, error) {
	rows, err := q.Query(ctx, indexStates, names)
	if err != nil {
		return nil, err
	}
	states := map[string]bool{}
	var name string
	var ready bool
	if _, err := pgx.ForEachRow(rows, []any{&name, &ready}, func() error {
		states[name] = ready
		return nil
	}); err != nil {
		return nil, err
	}
	return states, nil
}

// allStand reports whether states, as indexed reads them, holds every index of names valid and
// ready.
func allStand(names []string, states map[string]bool) bool {
	for _, name := range names {
		if !states[name] {
			return false
		}
	}
	return true
}

// Indexed reports whether pg_index holds every index of IndexStatements(set) valid and ready. It
// reads the catalog each time and no stored flag, so a set whose rows came from a restore, whose
// indexes no build has made yet, is not indexed. The embeddings store's set, whose indexes its
// migrations build, has no index of IndexStatements and is always indexed.
func Indexed(ctx context.Context, database *store.Store, set Set) (bool, error) {
	names := IndexNames(set)
	states, err := indexed(ctx, database.Pool, names)
	if err != nil {
		return false, fmt.Errorf("read whether the indexes of %s stand: %w", set, err)
	}
	return allStand(names, states), nil
}

// IndexNames is the name of each index of IndexStatements(set), none for the embeddings store's
// set, as IndexesStand takes them and as indexed and allStand read them: it is the one builder of
// that list. It is never nil: IndexesStand binds it as a text[] and compares
// pg_catalog.cardinality of it, which a NULL would make unknown rather than true, so a nil slice
// would leave the embeddings store's set never filled and never moved to.
func IndexNames(set Set) []string {
	indexes := IndexStatements(set)
	names := make([]string, len(indexes))
	for i, index := range indexes {
		names[i] = index.Name
	}
	return names
}

// IndexesStand is a condition of a statement that holds where pg_index holds every index names
// names valid and ready, read as Indexed reads it: names is a text[] expression of the statement,
// a parameter bound to IndexNames, and an empty array, the embeddings store's set's, holds. The move
// (Move) and embedqueue's coverage report read it in the statement they read the counts with, so
// both read the catalog each time, as Indexed does.
func IndexesStand(names string) string {
	return `((select count(*) from pg_catalog.pg_index i join pg_catalog.pg_class c on c.oid = i.indexrelid
		where i.indrelid = pg_catalog.to_regclass('public.embedding_set_rows') and c.relname = any(` + names + `)
		  and i.indisvalid and i.indisready) = pg_catalog.cardinality(` + names + `))`
}

// indexBuilderLock is the session advisory lock the index builder holds while it builds
// (BuildIndexes), so two processes' builders build one at a time and the second finds the first's
// indexes valid. A single 64-bit key ("DVSETIDX"), as registrationLock is.
const indexBuilderLock int64 = 0x4456534554494458

// The pauses between two tries for indexBuilderLock: as the migration runner's for its key
// (store's migrationLockFirstPause and migrationLockMaxPause), for the same reason, since a builder
// that waits waits out another's concurrent builds.
const (
	indexBuilderFirstPause = 50 * time.Millisecond
	indexBuilderMaxPause   = time.Second
)

// lockIndexBuilder takes indexBuilderLock on conn, session-level, by polling pg_try_advisory_lock
// with nothing open between two tries, as the migration runner takes its key (store's
// lockMigrations) and for its reason: a backend blocked on the lock keeps the snapshot its
// statement took, and the concurrent build the holder runs waits for every older snapshot, so a
// blocking wait and that build deadlock. The wait ends when the lock is granted or ctx ends.
func lockIndexBuilder(ctx context.Context, conn *pgx.Conn) error {
	pause := indexBuilderFirstPause
	for {
		var granted bool
		if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1)`, indexBuilderLock).Scan(&granted); err != nil {
			return fmt.Errorf("take the vector set index builder's lock: %w", err)
		}
		if granted {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
		pause = min(2*pause, indexBuilderMaxPause)
	}
}

// liveSetsOfTheNewStore is every live set of the new store, in the order of their ids.
const liveSetsOfTheNewStore = selectSets + ` where store = 'embedding_set_rows' and dropped_at is null order by id`

// BuildIndexes builds every index of IndexStatements of every live set of the new store that
// pg_index does not hold valid and ready, the sets of other processes and restored ones among
// them, and answers the first failure. It runs at boot (cmd/dispatch), so a set registered then
// takes its indexes while it is still empty, and again on each later call.
//
// It reads the live sets and their indexes on the pool first and returns where every index
// stands, which is every call of a deployment whose sets are built, the default deployment's with
// no set of the new store among them: a build takes a connection out of the pool, so a call that
// has nothing to build would otherwise cost that connection's set-up and close at each recheck
// (embedqueue's maintainSets, every identityRecheckInterval). The read under the lock below
// stands: a builder of another process can build between the two, and only the one under the lock
// decides what this call builds.
//
// It builds on a connection of its own, out of the pool and closed when it returns, under
// indexBuilderLock (lockIndexBuilder), with the session the migration runner pins for a concurrent
// build (pgmigrate.PinIndexBuildSession: each lock wait bounded at pgmigrate.IndexBuildLockTimeout,
// which says why) and a marked migration's build settings (pgmigrate.SetIndexBuildSettings:
// pgmigrate.IndexBuildMaintenanceWorkMem or the session's larger maintenance_work_mem, no parallel
// maintenance worker, statement_timeout and transaction_timeout 0, and client_min_messages error,
// each for its reason there). The connection is closed after the builds, so nothing gives
// the session its earlier values back. Before each build it drops an INVALID index of the index's
// own name on embedding_set_rows, which a build that failed, was cancelled or was killed leaves, so
// it is built again rather than skipped by IF NOT EXISTS (pgmigrate.DropLeftoverIndex, the
// runner's own recovery).
func BuildIndexes(ctx context.Context, database *store.Store) error {
	live, err := LiveSets(ctx, database)
	if err != nil {
		return fmt.Errorf("build the vector sets' indexes: %w", err)
	}
	var names []string
	for _, set := range live {
		names = append(names, IndexNames(set)...)
	}
	states, err := indexed(ctx, database.Pool, names)
	if err != nil {
		return fmt.Errorf("build the vector sets' indexes: read whether they stand: %w", err)
	}
	if allStand(names, states) {
		return nil
	}
	pooled, err := database.Pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("build the vector sets' indexes: %w", err)
	}
	conn := pooled.Hijack()
	defer func() {
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), pgmigrate.LockTimeout)
		defer cancel()
		_ = conn.Close(closing)
	}()
	if err := lockIndexBuilder(ctx, conn); err != nil {
		return err
	}
	if err := pgmigrate.PinIndexBuildSession(ctx, conn); err != nil {
		return fmt.Errorf("build the vector sets' indexes: pin the session: %w", err)
	}
	if err := pgmigrate.SetIndexBuildSettings(ctx, conn); err != nil {
		return fmt.Errorf("build the vector sets' indexes: %w", err)
	}
	rows, err := conn.Query(ctx, liveSetsOfTheNewStore)
	if err != nil {
		return fmt.Errorf("build the vector sets' indexes: read the live sets: %w", err)
	}
	sets, err := pgx.CollectRows(rows, scanSet)
	if err != nil {
		return fmt.Errorf("build the vector sets' indexes: read the live sets: %w", err)
	}
	signIn := database.Pool.Config().BeforeConnect
	for _, set := range sets {
		indexes := IndexStatements(set)
		states, err := indexed(ctx, conn, IndexNames(set))
		if err != nil {
			return fmt.Errorf("build the indexes of %s: %w", set, err)
		}
		for _, index := range indexes {
			if states[index.Name] {
				continue
			}
			subject := fmt.Sprintf("vector set %d's index %s", set.ID, index.Name)
			build := pgmigrate.IndexBuild{Subject: subject, Noun: "build", Builder: "the vector set index builder", Name: subject}
			if err := pgmigrate.DropLeftoverIndex(ctx, conn, build, pgx.Identifier{setRowsTable}, index.Name, signIn); err != nil {
				return fmt.Errorf("build the indexes of %s: %w", set, err)
			}
			started := time.Now()
			if _, err := conn.Exec(ctx, index.Statement, pgx.QueryExecModeExec); err != nil {
				return fmt.Errorf("build the index %s of %s: %w", index.Name, set, err)
			}
			slog.Info("dispatch vectorsets: built an index of a vector set", "set", set.ID, "index", index.Name,
				"elapsed_ms", time.Since(started).Milliseconds())
		}
	}
	return nil
}
