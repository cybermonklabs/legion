package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	meaningGraphM              = 16
	meaningGraphEFConstruction = 64
)

// MeaningVectorGraphSuffix ends the name of each HNSW graph of meaning_vectors (MeaningGraphName).
// A partition's name followed by it alone names the partition's one graph of every kind, which no
// release builds any longer and RetireIndexes drops.
const MeaningVectorGraphSuffix = "_hnsw"

var meaningGraphSuffixesSQL = func() string {
	quoted := make([]string, len(MeaningGraphKinds))
	for i, kind := range MeaningGraphKinds {
		quoted[i] = QuoteLiteral(MeaningGraphName("", kind.Key))
	}
	return "array[" + strings.Join(quoted, ", ") + "]"
}()

var meaningVectorPartitionAwaitsGraph = meaningVectorPartitionAwaitsGraphWhere("true")

func meaningVectorPartitionAwaitsGraphWhere(condition string) string {
	return `exists (select 1 from pg_inherits h
		join pg_class c on c.oid = h.inhrelid join pg_namespace n on n.oid = c.relnamespace
		join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
		cross join unnest(` + meaningGraphSuffixesSQL + `) s(suffix)
		where h.inhparent = 'public.meaning_vectors'::regclass and n.nspname = 'public' and not ` + HiddenProjectSQL + `
		  and not exists (select 1 from pg_class x join pg_index i on i.indexrelid = x.oid
			where x.relnamespace = c.relnamespace and x.relname = c.relname || s.suffix and i.indrelid = c.oid
			  and ` + searchIndexReadable + `) and ` + condition + `)`
}

var meaningVectorIndexesPending = `select f.done and not f.paused,
	` + meaningVectorPartitionAwaitsGraph + `,
	case when f.done and not f.paused then (select count(*) from public.meaning_vectors_default held
		where not exists (select from public.projects p where p.key = held.project_key and ` + HiddenProjectSQL + `)) else 0 end
	from public.meaning_vectors_fill f where f.singleton`

func meaningVectorPartitionHasGraph(partition string) string {
	return `exists (select from pg_class x where x.relnamespace = 'public'::regnamespace
		and x.relname = any(array(select ` + partition + ` || g from unnest(` + meaningGraphSuffixesSQL + `) g)))`
}

var meaningVectorGraphsSQL = `select c.relname::text, coalesce(p.key, ''), s.suffix,
		coalesce((select ` + searchIndexReadable + ` from pg_class x join pg_index i on i.indexrelid = x.oid
			where x.relnamespace = c.relnamespace and x.relname = c.relname || s.suffix and i.indrelid = c.oid), false),
		` + meaningVectorPartitionHasGraph("c.relname") + `
	from pg_inherits h
	join pg_class c on c.oid = h.inhrelid join pg_namespace n on n.oid = c.relnamespace
	left join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key) and not ` + HiddenProjectSQL + `
	cross join unnest(` + meaningGraphSuffixesSQL + `) with ordinality s(suffix, place)
	where h.inhparent = 'public.meaning_vectors'::regclass and n.nspname = 'public'
	order by pg_relation_size(c.oid) + coalesce(pg_total_relation_size(c.reltoastrelid), 0), c.relname, s.place`

const meaningVectorPartitionTakesNoGraph = `exists (select from public.projects p
	where public.meaning_vectors_partition_name(p.key) = $1 and (` + HiddenProjectSQL + ` or not ` + meaningVectorProjectHasPartition + `))`

func (s *Store) MeaningVectorWorkSettled(ctx context.Context) (bool, error) {
	var settled bool
	if err := s.Pool.QueryRow(ctx, `select not exists (select 1 from public.projects p where `+meaningVectorPartitionOwed+`)
		and not exists (select 1 from public.projects p where `+meaningVectorPartitionMustGo+`)
		and (f.paused or (f.done and not `+meaningVectorPartitionAwaitsGraph+`))
		from public.meaning_vectors_fill f where f.singleton`).Scan(&settled); err != nil {
		return false, fmt.Errorf("read meaning vector work: %w", ProgressRowGone(ErrMeaningVectorsFillProgressGone, err))
	}
	return settled, nil
}

type MeaningGraphBuild struct {
	Partition string
	Kind      MeaningGraphKind
	Rows      int64
	Index     pgmigrate.IndexBuild
}

func meaningGraphIndexBuild(partition string, kind MeaningGraphKind) pgmigrate.IndexBuild {
	name := MeaningGraphName(partition, kind.Key)
	definition := fmt.Sprintf("using hnsw (%s %s) with (m = %d, ef_construction = %d)",
		kind.Column, kind.OpClass, meaningGraphM, meaningGraphEFConstruction)
	if kind.Predicate != "" {
		definition += " where " + kind.Predicate
	}
	return pgmigrate.IndexBuild{Name: "meaning graph " + name, Schema: "public", Table: partition, Index: name, Definition: definition}
}

func (s *Store) BuildMeaningVectorIndexes(ctx context.Context, budget GraphBuildBudget) (built []string, err error) {
	var ready, pending bool
	var defaultRows int64
	if err := s.Pool.QueryRow(ctx, meaningVectorIndexesPending).Scan(&ready, &pending, &defaultRows); err != nil {
		return nil, fmt.Errorf("read meaning vector fill: %w", err)
	}
	if defaultRows != 0 {
		slog.Warn("dispatch: meaning vector default partition contains rows; use an exact scan", "rows", defaultRows)
	}
	if err := s.clearMeaningGraphFirstTries(ctx); err != nil {
		return nil, err
	}
	if !ready || !pending {
		return nil, nil
	}
	return s.runMeaningGraphBuilds(ctx, budget, prepareAwaitedMeaningGraphs)
}

func prepareAwaitedMeaningGraphs(ctx context.Context, coordinator *pgx.Conn) ([]MeaningGraphBuild, error) {
	builds, first, err := awaitedMeaningGraphs(ctx, coordinator)
	if err != nil {
		return nil, err
	}
	for _, partition := range first {
		var skip bool
		if err := coordinatorStatement(ctx, coordinator, 0, func() error {
			return coordinator.QueryRow(ctx, `select `+meaningVectorPartitionTakesNoGraph, partition).Scan(&skip)
		}); err != nil {
			return nil, fmt.Errorf("read whether %s takes a graph: %w", partition, err)
		}
		if skip {
			continue
		}
		err := markPartitionRepeats(ctx, coordinator, partition)
		if ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(builds, func(b MeaningGraphBuild) bool { return b.Partition == partition && !meaningSliceExact(b.Kind, b.Rows) }) {
			continue
		}
		if err := coordinatorStatement(ctx, coordinator, StatementTimeout(meaningPartitionAnalyzeBound), func() error {
			return analyzeMeaningPartition(ctx, coordinator, partition)
		}); err != nil {
			if ctx.Err() != nil || errors.Is(err, ErrIndexBuildGaveWay) {
				return nil, fmt.Errorf("analyze %s: %w", partition, err)
			}
			slog.Warn(meaningPartitionAnalyzeFailedLine, "partition", partition, "error", err)
		}
	}
	return builds, nil
}

const meaningPartitionAnalyzeFailedLine = "dispatch: analyzing a meaning vector partition before its first graph build failed; its graphs are built, and a search can read a large slice of it exactly until an autovacuum analyzes it"

const meaningPartitionAnalyzeBound = pgmigrate.MigrationStatementTimeout

func analyzeMeaningPartition(ctx context.Context, conn *pgx.Conn, partition string) error {
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, StatementTimeoutSetting(meaningPartitionAnalyzeBound)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `analyze `+pgx.Identifier{"public", partition}.Sanitize())
		return err
	})
}

func awaitedMeaningGraphs(ctx context.Context, conn *pgx.Conn) (builds []MeaningGraphBuild, first []string, err error) {
	type graph struct {
		partition, project, suffix string
		ready, partitionBuilt      bool
	}
	var graphs []graph
	if err := coordinatorStatement(ctx, conn, 0, func() error {
		rows, err := conn.Query(ctx, meaningVectorGraphsSQL)
		if err != nil {
			return err
		}
		graphs, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (graph, error) {
			var g graph
			err := row.Scan(&g.partition, &g.project, &g.suffix, &g.ready, &g.partitionBuilt)
			return g, err
		})
		return err
	}); err != nil {
		return nil, nil, fmt.Errorf("list meaning vector graphs: %w", err)
	}
	foundDefault := false
	var awaiting []string
	for _, g := range graphs {
		switch {
		case g.partition == "meaning_vectors_default":
			foundDefault = true
		case g.project == "":
			slog.Debug("dispatch: skipping a meaning vector partition that gets no graph", "partition", g.partition)
		case !g.ready:
			kind, ok := meaningGraphKindOfSuffix(g.suffix)
			if !ok {
				return nil, nil, fmt.Errorf("no graph kind ends %q", g.suffix)
			}
			var count int64
			err := coordinatorStatement(ctx, conn, 0, func() error {
				return conn.QueryRow(ctx, `select count(*) from `+pgx.Identifier{"public", g.partition}.Sanitize()+` where kind = $1`,
					kind.VectorKind).Scan(&count)
			})
			if ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
				continue
			}
			if err != nil {
				return nil, nil, fmt.Errorf("count %s's %s rows: %w", g.partition, kind.VectorKind, err)
			}
			builds = append(builds, MeaningGraphBuild{Partition: g.partition, Kind: kind, Rows: count, Index: meaningGraphIndexBuild(g.partition, kind)})
			awaiting = append(awaiting, MeaningGraphName(g.partition, kind.Key))
			if !g.partitionBuilt && (len(first) == 0 || first[len(first)-1] != g.partition) {
				first = append(first, g.partition)
			}
		}
	}
	if !foundDefault {
		return nil, nil, errors.New("meaning vector table has no default partition")
	}
	if len(awaiting) != 0 {
		slog.Info("dispatch: meaning vector graphs awaiting their builds", "graphs", awaiting)
	}
	return builds, first, nil
}

func meaningGraphKindOfSuffix(suffix string) (MeaningGraphKind, bool) {
	for _, kind := range MeaningGraphKinds {
		if MeaningGraphName("", kind.Key) == suffix {
			return kind, true
		}
	}
	return MeaningGraphKind{}, false
}

const meaningVectorRepeatRanges = 256

func markPartitionRepeats(ctx context.Context, conn *pgx.Conn, partition string) error {
	var project string
	var windows bool
	if err := coordinatorStatement(ctx, conn, 0, func() error {
		return conn.QueryRow(ctx, `select p.key, exists (select from `+pgx.Identifier{"public", partition}.Sanitize()+`
				where kind in ('document_block', 'comment_block'))
			from public.projects p where public.meaning_vectors_partition_name(p.key) = $1`, partition).Scan(&project, &windows)
	}); err != nil {
		return fmt.Errorf("read %s's windows: %w", partition, err)
	}
	if !windows {
		return nil
	}
	start := time.Now()
	for i := range meaningVectorRepeatRanges {
		lo := fmt.Sprintf("%02x", i)
		if i == 0 {
			lo = ""
		}
		var hi *string
		if i+1 < meaningVectorRepeatRanges {
			next := fmt.Sprintf("%02x", i+1)
			hi = &next
		}
		for {
			err := coordinatorStatement(ctx, conn, 0, func() error { return markRepeatRange(ctx, conn, project, lo, hi) })
			if err == nil {
				break
			}
			if state := ReadSQLState(err); ctx.Err() != nil || !state.Is(pgerrcode.LockNotAvailable, pgerrcode.SerializationFailure, pgerrcode.DeadlockDetected) {
				return fmt.Errorf("mark %s's repeats of owners from %q: %w", partition, lo, err)
			}
		}
	}
	slog.Info("dispatch: marked a meaning vector partition's repeated windows before its first graph build", "partition", partition, "took", time.Since(start).String())
	return nil
}

func markRepeatRange(ctx context.Context, conn *pgx.Conn, project, lo string, hi *string) error {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	batch := &pgx.Batch{}
	QueueExec(batch, "bound the range", `set local lock_timeout = '2s'`)
	QueueExec(batch, "delete the range's queue rows", `delete from public.meaning_vectors_repeat_queue q
		where q.project_key = $1 and q.kind in ('document_block', 'comment_block')
		  and q.owner_id >= $2 and ($3::text is null or q.owner_id < $3)`, project, lo, hi)
	QueueExec(batch, "mark the range", `select public.meaning_vectors_set_repeats($1, null, $2, $3)`, project, lo, hi)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
