package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"
)

const (
	copyDefaultTupleIndexMemoryGiB  = 8
	copyDefaultTupleIndexWorkers    = 8
	copyDefaultVectorIndexMemoryGiB = 12
)

type copyIndexSet struct {
	table, step, kept, where string
	partitions               bool
	memoryGiB, workers       int
	sessions                 int
	countEvery               time.Duration
	// serverWorkers is the session's max_parallel_workers, the most that the whole server may run while this
	// session starts its own; 0 leaves the server's.
	serverWorkers          int
	workerPause, phasePoll time.Duration
}

func copyIndexSets(opts copyOptions) (tuples, vectors copyIndexSet) {
	tuples = copyIndexSet{
		table: "graph_tuples", step: copyStepDropIndex + " graph_tuples", kept: copyScratchSchema + ".graph_tuples_indexes", where: "not x.indisprimary",
		memoryGiB: cmp.Or(opts.TupleIndexMemoryGiB, copyDefaultTupleIndexMemoryGiB), workers: opts.TupleIndexWorkers, sessions: opts.IndexBuilds,
	}
	vectors = copyIndexSet{
		table: "embeddings", step: copyStepDropIndex, kept: copyScratchSchema + ".hnsw_indexes", where: "a.amname = 'hnsw'",
		memoryGiB: cmp.Or(opts.VectorIndexMemoryGiB, copyDefaultVectorIndexMemoryGiB), sessions: opts.IndexBuilds,
	}
	return tuples, vectors
}

func copyPartitionIndexSet(opts copyOptions) copyIndexSet {
	_, set := copyIndexSets(opts)
	set.table, set.partitions = "meaning_vectors", true
	set.step, set.kept = copyStepDropIndex+" meaning_vectors", copyScratchSchema+".meaning_vectors_indexes"
	return set
}

// catalogSQL reads the indexes of the set with their definitions. A definition leaves out a keyword index's
// option compaction: a server's worker sets it once the index stands, and an index that is built with it
// stays in many pieces. It ends with the statistics set on the index's columns, which pg_get_indexdef leaves out.
func (s copyIndexSet) catalogSQL() string {
	table := "public." + quoteIdent(s.table)
	tables := "'" + table + "'::regclass"
	if s.partitions {
		tables = "select inhrelid from pg_inherits where inhparent = to_regclass('" + table + "')"
	}
	return fmt.Sprintf(`select i.relname::text as name,
			coalesce('alter table %[1]s add constraint ' || quote_ident(k.conname) || ' ' || pg_get_constraintdef(k.oid),
				regexp_replace(pg_get_indexdef(i.oid), ', compaction=[a-z]+|compaction=[a-z]+, ', '')) ||
				coalesce((select string_agg(format('; alter index public.%%I alter column %%s set statistics %%s', i.relname, c.attnum, c.attstattarget), '' order by c.attnum)
					from pg_attribute c where c.attrelid = i.oid and c.attstattarget >= 0), '') as definition,
			coalesce('alter table %[1]s drop constraint ' || quote_ident(k.conname), 'drop index public.' || quote_ident(i.relname)) as removal,
			pg_relation_size(i.oid) as bytes, x.indisvalid and x.indisready and x.indislive as valid
		from pg_index x
		join pg_class i on i.oid = x.indexrelid
		join pg_am a on a.oid = i.relam
		left join pg_constraint k on k.conindid = i.oid and k.conrelid = x.indrelid and k.contype in ('u', 'x')
		where x.indrelid in (%[3]s) and %[2]s`, table, s.where, tables)
}

func (mp *copyMultiplier) dropIndexes(ctx context.Context, set copyIndexSet) error {
	_, err := mp.runStep(ctx, set.step, "", 0, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `create table `+set.kept+` as `+set.catalogSQL()); err != nil {
			return fmt.Errorf("record the indexes of %s: %w", set.table, err)
		}
		rows, err := tx.Query(ctx, `select removal from `+set.kept+` order by name`)
		if err != nil {
			return fmt.Errorf("read the indexes of %s: %w", set.table, err)
		}
		removals, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read the indexes of %s: %w", set.table, err)
		}
		for _, removal := range removals {
			if _, err := tx.Exec(ctx, removal); err != nil {
				return fmt.Errorf("drop an index of %s: %w\n%s", set.table, err, removal)
			}
		}
		return nil
	})
	return err
}

type copyIndexBuild struct {
	set              copyIndexSet
	name, definition string
	// bytes is the size that the drop recorded, 0 where a copy begun by an older version recorded none.
	bytes int64
}

func (mp *copyMultiplier) indexesLeft(ctx context.Context, sets ...copyIndexSet) ([]copyIndexBuild, error) {
	var left []copyIndexBuild
	for _, set := range sets {
		dropped, err := mp.progress.done(ctx, set.step, "", 0)
		if err != nil {
			return nil, err
		}
		if !dropped {
			continue
		}
		rows, err := mp.db.Pool.Query(ctx, `select k.name, k.definition, coalesce((to_jsonb(k) -> 'bytes')::bigint, 0) from `+set.kept+` k
			where not exists (select 1 from public.loadtest_copy_progress p
				where p.copy_id = $1 and p.step = $2 || k.name and p.table_name = '' and p.replica = 0)
			order by (to_jsonb(k) -> 'bytes')::bigint desc nulls last, k.name`, mp.progress.copyID, copyStepBuildIndex+" ")
		if err != nil {
			return nil, fmt.Errorf("read the indexes of %s left to build: %w", set.table, err)
		}
		build := copyIndexBuild{set: set}
		if _, err := pgx.ForEachRow(rows, []any{&build.name, &build.definition, &build.bytes}, func() error {
			left = append(left, build)
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the indexes of %s left to build: %w", set.table, err)
		}
	}
	return left, nil
}

func (mp *copyMultiplier) buildIndexes(ctx context.Context, logger *log.Logger, endBy time.Time, sets ...copyIndexSet) error {
	if err := mp.buildIndexesLeft(ctx, logger, endBy, sets...); err != nil {
		return err
	}
	_, err := mp.runStep(ctx, copyStepBuildIndex, "", 0, func(tx pgx.Tx) error { return mp.checkIndexesBuilt(ctx, tx, sets...) })
	return err
}

func (mp *copyMultiplier) buildIndexesLeft(ctx context.Context, logger *log.Logger, endBy time.Time, sets ...copyIndexSet) error {
	builds, err := mp.indexesLeft(ctx, sets...)
	if err != nil {
		return err
	}
	if len(builds) > 0 && builds[0].set.sessions > 1 {
		return mp.buildIndexesAtOnce(ctx, logger, endBy, builds, builds[0].set.sessions)
	}
	var done []copyIndexRun
	for i, build := range builds {
		began := time.Now()
		logIndexForecast(logger, done, nil, builds[i:], 1, began, endBy)
		took, err := mp.buildIndex(ctx, logger, build, began, len(builds)-i-1)
		if err != nil {
			return err
		}
		done = append(done, copyIndexRun{build: build, took: took})
		if err := mp.stopper.step(); err != nil {
			return err
		}
	}
	return nil
}

// buildLargeWordIndexes builds the two indexes of search_items that take longest beside each other: each waits
// for the one worker whose piece of the table holds the long texts, while most of the machine's processors rest.
func (mp *copyMultiplier) buildLargeWordIndexes(ctx context.Context, logger *log.Logger, set copyIndexSet) error {
	builds, err := mp.indexesLeft(ctx, set)
	if err != nil {
		return err
	}
	var held int
	var places, parallel string
	if err := mp.db.Pool.QueryRow(ctx, `select count(*), current_setting('max_worker_processes'), current_setting('max_parallel_workers')
		from pg_stat_activity where backend_type = 'parallel worker'`).Scan(&held, &places, &parallel); err != nil {
		return fmt.Errorf("read the server's parallel workers before the large word indexes are built: %w", err)
	}
	logger.Printf("before the large word indexes are built the server has max_worker_processes %s and max_parallel_workers %s (%d in the sessions that build), and other sessions hold %d parallel workers",
		places, parallel, set.serverWorkers, held)
	all := len(builds)
	builds = slices.DeleteFunc(builds, func(b copyIndexBuild) bool {
		return b.name != "search_items_bm25" && b.name != "search_items_bm25_document"
	})
	builders, ctx := errgroup.WithContext(ctx)
	for _, build := range builds {
		builders.Go(func() error {
			_, err := mp.buildIndex(ctx, logger, build, time.Now(), all-len(builds))
			return err
		})
	}
	return builders.Wait()
}

// useLimits sets a build's memory and workers for its transaction. The build also reads its table from the first
// block on: a scan of a large table can start where another one stands, and a BM25 index that is built from
// the middle of its table can lose words. The transaction keeps the server's isolation level, read committed: in a
// repeatable read one, pg_textsearch's build with workers leaves out each row committed after the transaction began.
// The server counts the parallel workers of every session against the asking session's max_parallel_workers, so a
// build that can have others beside it takes a limit that holds the workers of them all.
func (s copyIndexSet) useLimits(ctx context.Context, tx pgx.Tx) (memory, workers string, err error) {
	if _, err := tx.Exec(ctx, `set local synchronize_seqscans = off`); err != nil {
		return "", "", fmt.Errorf("have the build read its table from the first block: %w", err)
	}
	if err := tx.QueryRow(ctx, `select set_config('maintenance_work_mem', $1, true), set_config('max_parallel_maintenance_workers', $2, true)`,
		fmt.Sprintf("%dGB", s.memoryGiB), strconv.Itoa(s.workers)).Scan(&memory, &workers); err != nil {
		return "", "", fmt.Errorf("set the session's memory and workers: %w", err)
	}
	if s.serverWorkers > 0 {
		if _, err := tx.Exec(ctx, `select set_config('max_parallel_workers', $1, true)`, strconv.Itoa(s.serverWorkers)); err != nil {
			return "", "", fmt.Errorf("allow the session as many parallel workers as two builds start: %w", err)
		}
	}
	if s.sessions > 1 {
		if _, err := tx.Exec(ctx, `select set_config('max_parallel_workers', greatest(current_setting('max_parallel_workers')::int, $1)::text, true)`, s.sessions*s.workers); err != nil {
			return "", "", fmt.Errorf("raise the session's limit of parallel workers: %w", err)
		}
	}
	return memory, workers, nil
}

func (mp *copyMultiplier) rebuildNumberKeys(ctx context.Context, logger *log.Logger, limits copyIndexSet) error {
	if mp.rec.Multiple < 2 {
		return nil
	}
	rows, err := mp.db.Pool.Query(ctx, `select i.relname::text
		from loadtest_copy.number_spans n
		join pg_attribute a on a.attrelid = ('public.' || quote_ident(n.table_name))::regclass and a.attname = n.column_name
		join pg_index x on x.indrelid = a.attrelid and x.indisunique and x.indnkeyatts = 1 and x.indkey[0] = a.attnum
		join pg_class i on i.oid = x.indexrelid
		order by pg_relation_size(i.oid) desc, i.relname`)
	if err != nil {
		return fmt.Errorf("read the keys that hold a row's number: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the keys that hold a row's number: %w", err)
	}
	for _, key := range keys {
		began := time.Now()
		rebuilt, err := mp.runStep(ctx, copyStepBuildIndex+" "+key, "", 0, func(tx pgx.Tx) error {
			if _, _, err := limits.useLimits(ctx, tx); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `reindex index public.`+quoteIdent(key))
			return err
		})
		if err != nil {
			return fmt.Errorf("rebuild the key %s: %w", key, err)
		}
		if rebuilt {
			logger.Printf("rebuilt the key %s in %s", key, time.Since(began).Round(time.Millisecond))
		}
	}
	return nil
}

func (mp *copyMultiplier) checkIndexesBuilt(ctx context.Context, tx pgx.Tx, sets ...copyIndexSet) error {
	for _, set := range sets {
		dropped, err := mp.progress.done(ctx, set.step, "", 0)
		if err != nil {
			return err
		}
		if !dropped {
			continue
		}
		if err := set.checkBuilt(ctx, tx); err != nil {
			return err
		}
	}
	return nil
}

func (s copyIndexSet) checkBuilt(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `select coalesce(k.name, c.name), coalesce(k.definition, 'no index'), coalesce(c.definition || case when c.valid then '' else ', not valid' end, 'no index')
		from `+s.kept+` k full join (`+s.catalogSQL()+`) c on c.name = k.name
		where k.definition is distinct from c.definition or not c.valid order by 1`)
	if err != nil {
		return fmt.Errorf("compare the indexes of %s with the dropped ones: %w", s.table, err)
	}
	var changed []string
	var name, was, is string
	if _, err := pgx.ForEachRow(rows, []any{&name, &was, &is}, func() error {
		changed = append(changed, fmt.Sprintf("%s was %q and is %q", name, was, is))
		return nil
	}); err != nil {
		return fmt.Errorf("compare the indexes of %s with the dropped ones: %w", s.table, err)
	}
	if len(changed) > 0 {
		return errors.New("the indexes of " + s.table + " are not the ones the copy dropped: " + strings.Join(changed, "; "))
	}
	return nil
}
