package main

import (
	"cmp"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const searchRecordsFile = "search-records.csv"

var searchRecordsColumns = []string{"searched_at", "source", "shape", "status", "http_status", "fallback_reason", "total_us", "embed_us", "steps"}

type pgWritesReading struct {
	inserted, updated, deleted, walBytes, statementsWALBytes, checkpointsTimed, checkpointsRequested int64

	tables map[string]pgTableWrites
}

type pgWritesWindow struct {
	RowsInserted       int64 `json:"rows_inserted"`
	RowsUpdated        int64 `json:"rows_updated"`
	RowsDeleted        int64 `json:"rows_deleted"`
	InstanceWALBytes   int64 `json:"instance_wal_bytes"`
	StatementsWALBytes int64 `json:"statements_wal_bytes"`
	// CheckpointsRequested are the checkpoints that the log's size or a command asked for before
	// checkpoint_timeout did.
	CheckpointsTimed     int64 `json:"checkpoints_timed"`
	CheckpointsRequested int64 `json:"checkpoints_requested"`

	Tables map[string]pgTableWrites `json:"tables,omitempty"`
}

func (d *pgxStatsDB) writes(ctx context.Context) (pgWritesReading, error) {
	var r pgWritesReading
	err := d.conn.QueryRow(ctx, `select tup_inserted, tup_updated, tup_deleted, (pg_current_wal_insert_lsn() - '0/0')::bigint,
	(select coalesce(sum(wal_bytes), 0)::bigint from pg_stat_statements where dbid = datid and toplevel), num_timed, num_requested
from pg_catalog.pg_stat_database, pg_catalog.pg_stat_checkpointer where datname = current_database()`).
		Scan(&r.inserted, &r.updated, &r.deleted, &r.walBytes, &r.statementsWALBytes, &r.checkpointsTimed, &r.checkpointsRequested)
	if err != nil {
		return r, err
	}
	r.tables, err = tableWrites(ctx, d.conn)
	return r, err
}

func tableWrites(ctx context.Context, db store.Queryer) (map[string]pgTableWrites, error) {
	rows, err := db.Query(ctx, `select c.relname::text, sum(s.n_tup_ins)::bigint, sum(s.n_tup_upd)::bigint, sum(s.n_tup_del)::bigint
from pg_catalog.pg_stat_user_tables s join pg_catalog.pg_class c on c.oid = coalesce(pg_partition_root(s.relid), s.relid)
where s.schemaname = 'public' group by 1`)
	if err != nil {
		return nil, err
	}
	out := map[string]pgTableWrites{}
	var name string
	var w pgTableWrites
	_, err = pgx.ForEachRow(rows, []any{&name, &w.Inserted, &w.Updated, &w.Deleted}, func() error { out[name] = w; return nil })
	return out, err
}

func tablesBetween(start, end map[string]pgTableWrites) map[string]pgTableWrites {
	if start == nil || end == nil {
		return nil
	}
	out := map[string]pgTableWrites{}
	for name, e := range end {
		s := start[name]
		w := pgTableWrites{Inserted: e.Inserted - s.Inserted, Updated: e.Updated - s.Updated, Deleted: e.Deleted - s.Deleted}
		if w != (pgTableWrites{}) {
			out[name] = w
		}
	}
	return out
}

func (d *pgxStatsDB) searchRecords(ctx context.Context, from, to time.Time, row func([]string) error) error {
	rows, err := d.conn.Query(ctx, `select searched_at, source, shape, status, coalesce(http_status::text, ''), coalesce(fallback_reason, ''), total_us,
	coalesce(embed_us::text, ''), (select coalesce(string_agg(concat_ws(' ', s->>'name', s->>'us', s->>'outcome',
		'asked=' || (s->'helpers'->>'asked'), 'opened=' || (s->'helpers'->>'opened')), ';' order by n), '')
		from jsonb_array_elements(steps) with ordinality e(s, n))
from search_records where searched_at >= $1 and searched_at < $2 order by searched_at, id`, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var at time.Time
		var total int64
		r := make([]string, len(searchRecordsColumns))
		if err := rows.Scan(&at, &r[1], &r[2], &r[3], &r[4], &r[5], &total, &r[7], &r[8]); err != nil {
			return err
		}
		r[0], r[6] = at.UTC().Format(time.RFC3339Nano), strconv.FormatInt(total, 10)
		if err := row(r); err != nil {
			return err
		}
	}
	return rows.Err()
}

func readPGWrites(ctx context.Context, db pgStatsDB, lg *log.Logger) *pgWritesReading {
	r, err := db.writes(ctx)
	if err != nil {
		lg.Printf("pg-statements writes: %v", err)
		return nil
	}
	return &r
}

func pgWritesBetween(start, end *pgWritesReading) *pgWritesWindow {
	if start == nil || end == nil {
		return nil
	}
	return &pgWritesWindow{RowsInserted: end.inserted - start.inserted, RowsUpdated: end.updated - start.updated, RowsDeleted: end.deleted - start.deleted,
		InstanceWALBytes: end.walBytes - start.walBytes, StatementsWALBytes: end.statementsWALBytes - start.statementsWALBytes,
		CheckpointsTimed: end.checkpointsTimed - start.checkpointsTimed, CheckpointsRequested: end.checkpointsRequested - start.checkpointsRequested,
		Tables: tablesBetween(start.tables, end.tables)}
}

type pgFunctionCalls struct {
	Function    string  `json:"function"`
	Calls       int64   `json:"calls"`
	TotalTimeMs float64 `json:"total_time_ms"`
	SelfTimeMs  float64 `json:"self_time_ms"`
}

// pgFunctionsReading is pg_stat_user_functions at one time, the calls of one name's overloads summed.
type pgFunctionsReading struct {
	At        time.Time         `json:"at"`
	Tracked   string            `json:"track_functions"`
	Functions []pgFunctionCalls `json:"functions"`
}

type pgFunctionsWindow struct {
	Start *pgFunctionsReading `json:"start"`
	End   *pgFunctionsReading `json:"end"`
}

func (d *pgxStatsDB) functions(ctx context.Context) (pgFunctionsReading, error) {
	r := pgFunctionsReading{Functions: []pgFunctionCalls{}}
	if err := d.conn.QueryRow(ctx, `select now(), current_setting('track_functions')`).Scan(&r.At, &r.Tracked); err != nil {
		return r, err
	}
	rows, err := d.conn.Query(ctx, `select schemaname || '.' || funcname, sum(calls)::bigint, sum(total_time)::float8, sum(self_time)::float8
from pg_catalog.pg_stat_user_functions group by 1 order by 1`)
	if err != nil {
		return r, err
	}
	var f pgFunctionCalls
	_, err = pgx.ForEachRow(rows, []any{&f.Function, &f.Calls, &f.TotalTimeMs, &f.SelfTimeMs}, func() error { r.Functions = append(r.Functions, f); return nil })
	return r, err
}

func readPGFunctions(ctx context.Context, db pgStatsDB, lg *log.Logger) *pgFunctionsReading {
	r, err := db.functions(ctx)
	if err != nil {
		lg.Printf("pg-statements functions: %v", err)
		return nil
	}
	return &r
}

// readStepFunctions gives nil for a statements file that does not read: partPGStatements names that.
func readStepFunctions(step string) *pgFunctionsWindow {
	f, _, err := readStepFile[struct {
		Functions *pgFunctionsWindow `json:"functions"`
	}](filepath.Join(step, pgStatementsFileName), "statements", "a statements file", true)
	if err != nil {
		return nil
	}
	return f.Functions
}

// calledBetween is each function called in the window, the one with the most time of its own first.
func (w *pgFunctionsWindow) calledBetween() []pgFunctionCalls {
	before := map[string]pgFunctionCalls{}
	for _, f := range w.Start.Functions {
		before[f.Function] = f
	}
	var out []pgFunctionCalls
	for _, f := range w.End.Functions {
		s := before[f.Function]
		if f.Calls -= s.Calls; f.Calls > 0 {
			f.TotalTimeMs -= s.TotalTimeMs
			f.SelfTimeMs -= s.SelfTimeMs
			out = append(out, f)
		}
	}
	slices.SortFunc(out, func(a, b pgFunctionCalls) int {
		return cmp.Or(cmp.Compare(b.SelfTimeMs, a.SelfTimeMs), strings.Compare(a.Function, b.Function))
	})
	return out
}

func renderFunctionsMarkdown(b *strings.Builder, w *pgFunctionsWindow) {
	if w == nil || w.Start == nil || w.End == nil || w.Start.Tracked == "none" {
		return
	}
	fmt.Fprintf(b, "\n## Database functions\n\nReported, deciding nothing. A difference from production: the copy's Postgres sets `track_functions=%s`, so it counts and times each call of these functions, and production sets none. The calls are from %s to %s.\n\n",
		w.Start.Tracked, w.Start.At.UTC().Format(time.RFC3339), w.End.At.UTC().Format(time.RFC3339))
	fmt.Fprint(b, "| function | calls | total time, ms | own time, ms |\n| --- | --- | --- | --- |\n")
	for _, f := range w.calledBetween() {
		fmt.Fprintf(b, "| %s | %d | %.1f | %.1f |\n", strings.ReplaceAll(f.Function, "|", "\\|"), f.Calls, f.TotalTimeMs, f.SelfTimeMs)
	}
}

func writeSearchRecords(ctx context.Context, db pgStatsDB, step string, from, to time.Time) (int, error) {
	held, err := db.tableExists(ctx, "search_records")
	if err != nil || !held {
		return 0, err
	}
	f, err := os.Create(filepath.Join(step, searchRecordsFile))
	if err != nil {
		return 0, err
	}
	out, n := csv.NewWriter(f), 0
	err = out.Write(searchRecordsColumns)
	if err == nil {
		err = db.searchRecords(ctx, from, to, func(r []string) error { n++; return out.Write(r) })
	}
	out.Flush()
	return n, errors.Join(err, out.Error(), f.Close())
}
