package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/bootwork"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const seedFinishStandstill = 15 * time.Minute

const (
	sqlCopyProgressTable = "select to_regclass('public.loadtest_copy_progress') is not null"
	sqlDumpOwedUntil     = `select (record #>> '{clone,recovery_point}')::timestamptz + make_interval(secs => (record ->> 'time_shift_seconds')::float8)
		from public.loadtest_copy_progress
		where step = '` + copyStepCensus + `' and table_name = '' and replica = 0 and record #>> '{source,kind}' = '` + copySourceDump + `'
		order by done_at desc limit 1`
)

var seedFinishDumpWorks = func() map[string]string {
	works := map[string]string{
		seedFinishDocuments: `select b.artifact_id as id, coalesce(b.store_owed_at, b.windows_owed_at, (
				select max(v.created_at) from public.artifact_versions v where v.artifact_id = b.artifact_id)) as since
			from public.document_block_versions b
			where (b.version is null or ` + refs.OwedMarkListed("b", strconv.Itoa(refs.BlockIndexMarkingRule)) + `) and ` + refs.DocumentNotRetired("b.artifact_id"),
		"document_windows":        `select v.artifact_id as id, v.windows_owed_at as since ` + documentWindowsOwed,
		"doc_settlements_pending": `select artifact_id as id, marked_at as since from public.doc_settlements_pending`,
	}
	for _, kind := range []string{"comment", "message", "ask"} {
		works[kind+"_block_index"] = `select ` + kind + `_id as id, owed_at as since from public.` + kind + `_block_state where owed_at is not null`
		works[kind+"_windows"] = `select s.` + kind + `_id as id, s.windows_owed_at as since ` + itemWindowsOwed(kind)
	}
	for _, queue := range copyOwedTables() {
		works[queue] = `select id, enqueued_at as since from public.` + queue
	}
	return works
}()

func readDumpOwedUntil(ctx context.Context, db pgSession) (*time.Time, error) {
	var copied bool
	if err := scanOn(ctx, db, sqlCopyProgressTable, &copied); err != nil || !copied {
		return nil, err
	}
	var until time.Time
	err := scanOn(ctx, db, sqlDumpOwedUntil, &until)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &until, nil
}

func (f seedFinisher) dumpWork(work string) (rows string, ok bool) {
	if f.dumpOwedUntil == nil {
		return "", false
	}
	rows, ok = seedFinishDumpWorks[work]
	return rows, ok
}

func (f seedFinisher) owed(ctx context.Context, db pgSession, work bootwork.Work) (int64, error) {
	rows, ok := f.dumpWork(work.Name)
	if !ok {
		n, err := work.Owed(ctx, db)
		if n <= f.never(work.Name) {
			n = 0
		}
		return n, err
	}
	present, err := work.Present(ctx, db)
	if err != nil || !present {
		return 0, err
	}
	var n int64
	if err := db.QueryRow(ctx, `select count(*) from (`+rows+`) owed where since > $1`, *f.dumpOwedUntil).Scan(&n); err != nil {
		return 0, fmt.Errorf("%s: count what is owed since the dump: %w", work.Name, err)
	}
	return n, nil
}

func (f seedFinisher) waitDumpWork(ctx context.Context, db pgSession, work bootwork.Work, rows string) error {
	f.timeout = min(f.timeout, seedFinishStandstill)
	var left string
	if err := f.waitOwed(ctx, func(ctx context.Context) (int64, error) {
		n, err := f.owed(ctx, db, work)
		if err != nil || n == 0 {
			return n, err
		}
		if err := db.QueryRow(ctx, `select string_agg(id::text, ', ' order by since, id) from (
			select id, since from (`+rows+`) owed where since > $1 order by since, id limit 20) first`, *f.dumpOwedUntil).Scan(&left); err != nil {
			return 0, fmt.Errorf("%s: list what is owed since the dump: %w", work.Name, err)
		}
		return n, nil
	}, func(n int64) string {
		return fmt.Sprintf("Dispatch still owes %s since the dump, %s (the first 20 at most: %s)", bootwork.Debt{Name: work.Name, Count: n}, work.What, left)
	}); err != nil {
		return err
	}
	var kept int64
	if err := db.QueryRow(ctx, `select count(*) from (`+rows+`) owed`).Scan(&kept); err != nil {
		return fmt.Errorf("%s: count what the dump owed: %w", work.Name, err)
	}
	if kept > 0 {
		f.lg.Printf("%s: %d of the dump's own stay (owed since %s or before)", work.Name, kept, f.dumpOwedUntil.UTC().Format(time.RFC3339Nano))
	}
	return nil
}
