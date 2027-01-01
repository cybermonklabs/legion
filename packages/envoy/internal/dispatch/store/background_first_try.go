package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

var firstTryBuiltSQL = `exists (select from pg_namespace n join pg_class t on t.relnamespace = n.oid
	join pg_index i on i.indrelid = t.oid join pg_class x on x.oid = i.indexrelid
	where n.nspname = d.schema and t.relname = d.table_name and x.relname = d.index_name
	and ` + pgmigrate.BuiltIndexSQL("i", "d.unique_build") + `)`

func clearBuiltFirstTries(ctx context.Context, q *Pool) error {
	_, err := q.Exec(ctx, `delete from public.index_build_declarations d where d.version = 0 and `+firstTryBuiltSQL)
	if err != nil {
		return fmt.Errorf("clear the first tries of built indexes: %w", err)
	}
	return nil
}

// SettleFirstTries deletes each version-0 row of index_build_declarations, a search or
// meaning-vector build's first try, whose index is built, so a later drop starts a new first try.
// While meaning graphs wait and none of them has such a row, it writes one for their queue, on the
// table meaning_vectors with an index name that no index has, and deletes it once that no longer
// holds. The rows of built indexes and of the graphs are each settled even where the other fails. It
// changes no migration's declaration, and does nothing where the table does not stand.
func (s *Store) SettleFirstTries(ctx context.Context) error {
	if stands, err := runnerTableStands(ctx, s.Pool, declarationsTable); err != nil || !stands {
		return err
	}
	return errors.Join(clearBuiltFirstTries(ctx, s.Pool), s.settleMeaningGraphFirstTries(ctx))
}

func (s *Store) searchFirstTries(ctx context.Context, indexes []SearchIndex) error {
	ranking, err := s.SearchRanking(ctx, s.Pool)
	if err != nil {
		return err
	}
	if err := s.clearSearchFirstTries(ctx, ranking); err != nil {
		return err
	}
	names, err := searchBuildNames(ctx, s.Pool, ranking.needs(indexes))
	if err != nil {
		return err
	}
	return recordSearchFirstTries(ctx, s.Pool, names...)
}

func recordSearchFirstTries(ctx context.Context, session sqlExecer, names ...string) error {
	_, err := session.Exec(ctx, `insert into public.index_build_declarations
		(version, schema, table_name, index_name, unique_build, owed_since)
		select 0, 'public', 'search_items', name, false, now() from unnest($1::text[]) name
		where not exists (select from pg_index i join pg_class c on c.oid = i.indexrelid
			where i.indrelid = to_regclass('public.search_items') and c.relname = name and `+searchIndexReadable+`)
		on conflict do nothing`, names)
	if err != nil {
		return fmt.Errorf("record search index first tries: %w", err)
	}
	return nil
}

func searchBuildNames(ctx context.Context, q Queryer, indexes []SearchIndex) ([]string, error) {
	names := make([]string, 0, len(indexes))
	for _, index := range indexes {
		catalog, err := searchIndexCatalogOn(ctx, q, index)
		if err != nil {
			return nil, err
		}
		if catalog.replaced() || catalog.next != searchIndexMissing {
			names = append(names, searchIndexNext(index.Name))
		}
		if !catalog.replaced() {
			names = append(names, index.Name)
		}
	}
	return names, nil
}

// ClearSearchIndexFirstTries removes the first-try rows of valid search indexes, of replacements
// (searchIndexNext) that no definition change needs any longer, and of bm25 indexes when this process
// ranks with the built-in read and the database does not hold pg_textsearch, so a
// newer process that ranks with BM25 keeps its rows. A worker calls it at start even when it needs
// no build pass, and as its build task ends.
func (s *Store) ClearSearchIndexFirstTries(ctx context.Context) error {
	ranking, err := s.SearchRanking(ctx, s.Pool)
	if err != nil {
		return err
	}
	return s.clearSearchFirstTries(ctx, ranking)
}

func (s *Store) clearSearchFirstTries(ctx context.Context, ranking SearchRanking) error {
	needed := ranking.needs(searchIndexes)
	names, err := searchBuildNames(ctx, s.Pool, needed)
	if err != nil {
		return err
	}
	bm25Names := []string{}
	if len(needed) != len(searchIndexes) {
		for _, index := range searchIndexes {
			if index.bm25() {
				bm25Names = append(bm25Names, index.Name, searchIndexNext(index.Name))
			}
		}
	}
	_, err = s.Pool.Exec(ctx, `delete from public.index_build_declarations d
		where d.version = 0 and d.schema = 'public' and d.table_name = 'search_items'
		and (not (d.index_name = any($1::text[]) or (d.index_name = any($2::text[])
			and exists (select from pg_extension where extname = 'pg_textsearch')))
			or `+firstTryBuiltSQL+`)`, names, bm25Names)
	return err
}

const meaningGraphQueueIndex = "meaning_vectors_*_hnsw"

const meaningGraphTaskBuilds = `coalesce((select f.done and not f.paused from public.meaning_vectors_fill f where f.singleton), false)`

var clearMeaningGraphFirstTriesSQL = `delete from public.index_build_declarations d
	where d.version = 0 and d.schema = 'public'
	and (d.index_name = '` + meaningGraphQueueIndex + `' or starts_with(d.table_name, 'meaning_vectors_'))
	and (not ` + meaningGraphTaskBuilds + ` or d.index_name <> '` + meaningGraphQueueIndex + `'
		and (` + firstTryBuiltSQL + ` or not exists (select from pg_inherits h
			join pg_class c on c.oid = h.inhrelid join pg_namespace n on n.oid = c.relnamespace
			join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key) and not ` + HiddenProjectSQL + `
			where h.inhparent = 'public.meaning_vectors'::regclass and n.nspname = d.schema and c.relname = d.table_name)))`

func (s *Store) clearMeaningGraphFirstTries(ctx context.Context) error {
	if _, err := s.Pool.Exec(ctx, clearMeaningGraphFirstTriesSQL); err != nil {
		return fmt.Errorf("clear settled meaning graph first tries: %w", err)
	}
	return nil
}

var settleMeaningGraphQueueSQL = `with queue as materialized (
		select ` + meaningGraphTaskBuilds + ` and ` + meaningVectorPartitionAwaitsGraph + `
			and not exists (select from public.index_build_declarations d
				where d.version = 0 and starts_with(d.table_name, 'meaning_vectors_')) as waits
	), moved as (
		delete from public.index_build_declarations where version = 0 and schema = 'public'
			and index_name = '` + meaningGraphQueueIndex + `' and not (select waits from queue)
	)
	insert into public.index_build_declarations (version, schema, table_name, index_name, unique_build, owed_since)
		select 0, 'public', 'meaning_vectors', '` + meaningGraphQueueIndex + `', false, now() from queue where waits
	on conflict do nothing`

func (s *Store) settleMeaningGraphFirstTries(ctx context.Context) error {
	err := s.clearMeaningGraphFirstTries(ctx)
	if err == nil {
		_, err = s.Pool.Exec(ctx, settleMeaningGraphQueueSQL)
	}
	if ReadSQLState(err).Is(pgerrcode.UndefinedTable, pgerrcode.UndefinedColumn, pgerrcode.UndefinedFunction) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("settle the meaning graphs' first tries: %w", err)
	}
	return nil
}

const meaningGraphFirstTryWait = time.Second

var errFirstTryNoConnection = errors.New("no connection of the shared pool came for the first try of a meaning graph")

func (s *Store) recordMeaningGraphFirstTry(ctx context.Context, project, partition, graph string) (recorded bool, err error) {
	var opened bool
	var openingTimes []time.Duration
	var openingErrors []error
	started := time.Now()
	probe := graph == "meaning_vectors_p_mvanl_issue_hnsw"
	var sample *time.Timer
	if probe {
		sample = time.AfterFunc(400*time.Millisecond, func() {
			reading, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			var live string
			err := s.Pool.QueryRow(reading, `select coalesce(jsonb_agg(jsonb_build_object(
				'pid', a.pid, 'state', a.state, 'event_type', a.wait_event_type, 'event', a.wait_event,
				'blockers', pg_blocking_pids(a.pid), 'advisories', (select jsonb_agg(jsonb_build_array(l.classid, l.objid, l.objsubid, l.granted))
				  from pg_locks l where l.pid = a.pid and l.locktype = 'advisory'), 'taking_advisory', a.query like '%advisory%'))::text, '[]')
				from pg_stat_activity a where a.datname = current_database() and a.pid <> pg_backend_pid()`).Scan(&live)
			slog.Info("graph give-way opening sample", "graph", graph, "elapsed", time.Since(started), "activity", live, "error", err)
		})
		defer sample.Stop()
	}
	err = s.Pool.InBackground(ctx, BackgroundStep{
		Name: "meaning-graph-first-try", Subject: graph, GiveWay: meaningVectorGiveWay, Wait: meaningGraphFirstTryWait,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			opened = true
			if project == "" {
				return nil
			}
			err := LockOwner(ctx, tx, ProjectOwner(project))
			if probe {
				openingTimes = append(openingTimes, time.Since(started))
				openingErrors = append(openingErrors, err)
			}
			return err
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			recorded, err = recordMeaningGraphFirstTryInTx(ctx, tx, project, partition, graph)
			return err
		},
	})
	if probe {
		slog.Info("graph give-way opening result", "graph", graph, "project", project, "elapsed", time.Since(started),
			"opening_times", openingTimes, "opening_errors", openingErrors, "opened", opened, "error", err)
	}
	switch {
	case errors.Is(err, ErrStepWaited) && !opened:
		return false, errFirstTryNoConnection
	case errors.Is(err, ErrStepWaited):
		return false, errMeaningVectorProjectBusy
	case ReadSQLState(err).Is(pgerrcode.LockNotAvailable):
		return false, errMeaningVectorPartitionsBusy
	}
	return recorded, err
}

func recordMeaningGraphFirstTryInTx(ctx context.Context, tx pgx.Tx, project, partition, graph string) (recorded bool, err error) {
	if _, err := tx.Exec(ctx, meaningVectorLockWait); err != nil {
		return false, err
	}
	if project != "" {
		part, err := readMeaningVectorPartition(ctx, tx, project)
		if err != nil || part.hidden || !part.attached {
			return false, err
		}
	}
	if _, err := tx.Exec(ctx, `insert into public.index_build_declarations
		(version, schema, table_name, index_name, unique_build, owed_since)
		values (0, 'public', $1, $2, false, now())
		on conflict do nothing`, partition, graph); err != nil {
		return false, err
	}
	return true, deleteFirstTry(ctx, tx, "public", meaningGraphQueueIndex)
}

type sqlExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func deleteFirstTry(ctx context.Context, session sqlExecer, schema, index string) error {
	_, err := session.Exec(ctx, `delete from public.index_build_declarations where version = 0 and schema = $1 and index_name = $2`, schema, index)
	return err
}
