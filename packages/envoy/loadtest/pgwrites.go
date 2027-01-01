package main

import (
	"context"
	"encoding/csv"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const searchRecordsFile = "search-records.csv"

var searchRecordsColumns = []string{"searched_at", "source", "shape", "status", "http_status", "fallback_reason", "total_us", "embed_us", "steps",
	"keyword_read", "as_of", "member_kind", "named_project", "degraded", "degraded_cause"}

var searchRecordsFormerColumns = []int{9, 13}

type pgWritesReading struct {
	inserted, updated, deleted, walBytes, statementsWALBytes, checkpointsTimed, checkpointsRequested int64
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
}

func (d *pgxStatsDB) writes(ctx context.Context) (pgWritesReading, error) {
	var r pgWritesReading
	err := d.conn.QueryRow(ctx, `select tup_inserted, tup_updated, tup_deleted, (pg_current_wal_insert_lsn() - '0/0')::bigint,
	(select coalesce(sum(wal_bytes), 0)::bigint from pg_stat_statements where dbid = datid and toplevel), num_timed, num_requested
from pg_catalog.pg_stat_database, pg_catalog.pg_stat_checkpointer where datname = current_database()`).
		Scan(&r.inserted, &r.updated, &r.deleted, &r.walBytes, &r.statementsWALBytes, &r.checkpointsTimed, &r.checkpointsRequested)
	return r, err
}

func (d *pgxStatsDB) searchRecords(ctx context.Context, from, to time.Time, row func([]string) error) error {
	rows, err := d.conn.Query(ctx, `select searched_at, source, shape, status, coalesce(http_status::text, ''), coalesce(fallback_reason, ''), total_us,
	coalesce(embed_us::text, ''), (select coalesce(string_agg(concat_ws(' ', s->>'name', s->>'us', s->>'outcome',
		'asked=' || (s->'helpers'->>'asked'), 'opened=' || (s->'helpers'->>'opened')), ';' order by n), '')
		from jsonb_array_elements(steps) with ordinality e(s, n)),
	(select coalesce(string_agg(concat_ws(' ', s->>'outcome', s->>'path'), ';' order by n), '')
		from jsonb_array_elements(steps) with ordinality e(s, n) where s->>'name' = 'bm25_read'),
	coalesce(filters->>'as_of', ''), coalesce((select member_kind from people where caller_kind = 'user' and email = caller_id), ''),
	(filters ? 'projects')::text, coalesce(to_jsonb(search_records)->>'degraded', ''), coalesce(to_jsonb(search_records)->>'degraded_cause', '')
from search_records where searched_at >= $1 and searched_at < $2 order by searched_at, id`, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var at time.Time
		var total int64
		r := make([]string, len(searchRecordsColumns))
		if err := rows.Scan(&at, &r[1], &r[2], &r[3], &r[4], &r[5], &total, &r[7], &r[8], &r[9], &r[10], &r[11], &r[12], &r[13], &r[14]); err != nil {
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
		CheckpointsTimed: end.checkpointsTimed - start.checkpointsTimed, CheckpointsRequested: end.checkpointsRequested - start.checkpointsRequested}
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
