package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

const (
	continuationCountersStatement = `
		select s.relname::text,
		       s.seq_tup_read, coalesce(s.idx_tup_fetch, 0), s.n_tup_del,
		       coalesce(io.heap_blks_hit, 0), coalesce(io.heap_blks_read, 0),
		       coalesce(io.idx_blks_hit, 0), coalesce(io.idx_blks_read, 0),
		       coalesce(io.toast_blks_hit, 0), coalesce(io.toast_blks_read, 0),
		       coalesce(io.tidx_blks_hit, 0), coalesce(io.tidx_blks_read, 0),
		       s.vacuum_count + s.autovacuum_count, s.analyze_count + s.autoanalyze_count,
		       coalesce((select (extract(epoch from p.boundary) * 1000000)::bigint from duty_passes p where p.lease = $1), 0)
		  from pg_stat_user_tables s
		  join pg_statio_user_tables io on io.relid = s.relid
		 where s.relid in ('issue_continuations'::regclass, 'issue_continuation_keys'::regclass)`
	continuationBoundaryStatement = `
		select coalesce((select (extract(epoch from boundary) * 1000000)::bigint from duty_passes where lease = $1), 0)`
	continuationWALStatement     = `select wal_records, wal_fpi, wal_bytes from pg_stat_wal`
	continuationSizesStatement   = `select pg_total_relation_size('issue_continuations'), pg_total_relation_size('issue_continuation_keys')`
	continuationLargestStatement = `select id from issue_continuations order by total desc, created_at desc limit 1`
	continuationSizeStatement    = `
		select pg_column_size(c.*) + r.bytes, r.key_bytes, r.key_rows, r.largest, c.total
		  from issue_continuations c
		  cross join lateral (
		        select coalesce(sum(pg_column_size(k.*)), 0) as bytes,
		               coalesce(sum(pg_column_size(k.keys)), 0) as key_bytes,
		               count(*) as key_rows,
		               coalesce(max(pg_column_size(k.*)), 0) as largest
		          from issue_continuation_keys k where k.continuation_id = c.id) r
		 where c.id = $1`
	continuationProjectCountsStatement = `select project_key, count(*) from issues where project_key = any($1::text[]) group by project_key`
	continuationActiveStatement        = `
		select statement, count(*)::int
		  from (select coalesce(nullif(left(btrim(regexp_replace(regexp_replace(query, '(''|\$[A-Za-z_]*\$).*$', '…'), '\s+', ' ', 'g')), 80), ''),
		                        '(' || coalesce(backend_type, 'backend') || ')') as statement
		          from pg_stat_activity
		         where datname = current_database() and pid <> pg_backend_pid() and state = 'active') a
		 group by statement
		 order by statement`
	continuationVacuumStatement              = `vacuum (analyze) issue_continuations, issue_continuation_keys`
	continuationTablesAutovacuumOffStatement = `alter table issue_continuations set (autovacuum_enabled = false, toast.autovacuum_enabled = false);
		alter table issue_continuation_keys set (autovacuum_enabled = false, toast.autovacuum_enabled = false)`
	continuationTablesAutovacuumResetStatement = `alter table issue_continuations reset (autovacuum_enabled, toast.autovacuum_enabled);
		alter table issue_continuation_keys reset (autovacuum_enabled, toast.autovacuum_enabled)`
	continuationIssuesPagesStatement     = `select relpages, relallvisible from pg_class where oid = 'public.issues'::regclass`
	continuationAutovacuumOffStatement   = `alter table public.issues set (autovacuum_enabled = false)`
	continuationAutovacuumResetStatement = `alter table public.issues reset (autovacuum_enabled)`
	continuationDirtyStatement           = `
		update public.issues
		   set last_seq = last_seq, last_event_at = last_event_at, last_event_at_seq = last_event_at_seq, updated_at = updated_at
		 where ctid in (
		       select distinct on (block) ctid
		         from (select ctid, (ctid::text::point)[0]::bigint as block from public.issues) pages
		        where block % 10 = 0
		        order by block, ctid)`
	continuationAnalyzeIssuesStatement      = `analyze public.issues`
	continuationLogAutovacuumStatement      = `alter table public.issues set (log_autovacuum_min_duration = 0)`
	continuationLogAutovacuumResetStatement = `alter table public.issues reset (log_autovacuum_min_duration)`
	continuationAutovacuumStatement         = `
		select coalesce(autovacuum_count, 0), last_autovacuum
		  from pg_stat_user_tables where relid = 'public.issues'::regclass`
)

var continuationLeaseStatement = `select exists (select from pg_locks l where ` + duty.LeaseHeldCondition("l", "$1") + `)`

type continuationDB struct{ conn *pgx.Conn }

type costDatabase interface {
	visibleCounts(ctx context.Context, caller string) ([]continuationProjectCount, error)
	wal(ctx context.Context, at string) (walReading, error)
	sizes(ctx context.Context, sent int) (continuationSizes, error)
	largest(ctx context.Context) (continuationSize, error)
	boundary(ctx context.Context) (int64, error)
	counters(ctx context.Context, window string, try int, phase string, read int, opened int64) (counterReading, error)
	issuesPages(ctx context.Context) (relationVisibility, error)
	exec(ctx context.Context, statement string) (int64, error)
	restore(ctx context.Context, statement string) error
	autovacuum(ctx context.Context) (autovacuumReading, error)
	filterValues(ctx context.Context) (continuationFilterValues, error)
	keysCompression(ctx context.Context) (string, error)
	issueListTimes(ctx context.Context, at string) (issueListTimesReading, error)
}

const continuationIssueListTimesStatement = `
	select (select count(*) from issue_list_times), (select count(*) from issues),
	       pg_total_relation_size('issue_list_times')`

type issueListTimesReading struct {
	At     string `json:"at"`
	Rows   int64  `json:"rows"`
	Issues int64  `json:"issues"`
	Bytes  int64  `json:"bytes"`
}

func (t issueListTimesReading) bytesPerIssue() float64 {
	if t.Issues == 0 {
		return 0
	}
	return float64(t.Bytes) / float64(t.Issues)
}

func (d continuationDB) issueListTimes(ctx context.Context, at string) (issueListTimesReading, error) {
	reading := issueListTimesReading{At: at}
	if err := d.conn.QueryRow(ctx, continuationIssueListTimesStatement).Scan(&reading.Rows, &reading.Issues, &reading.Bytes); err != nil {
		return reading, fmt.Errorf("read issue_list_times %s: %w", at, err)
	}
	return reading, nil
}

func (d continuationDB) issuesPages(ctx context.Context) (relationVisibility, error) {
	var pages relationVisibility
	if err := d.conn.QueryRow(ctx, continuationIssuesPagesStatement).Scan(&pages.Pages, &pages.AllVisible); err != nil {
		return pages, fmt.Errorf("read relpages and relallvisible of public.issues in pg_class: %w", err)
	}
	return pages, nil
}

const continuationFilterValuesStatement = `
	with n as (select count(*) as issues from issues)
	select (select l from issues, unnest(labels) l group by l order by count(*) desc, l limit 1),
	       (select percentile_disc(array[0.1, 0.5, 0.9]) within group (order by updated_at) from issues),
	       array[(select min(closed_at) from issues),
	             (select closed_at from issues where closed_at is not null order by closed_at desc
	               offset (select greatest(issues / 2 - 1, 0) from n) limit 1),
	             (select closed_at from issues where closed_at is not null order by closed_at desc
	               offset (select greatest(issues / 10 - 1, 0) from n) limit 1)],
	       array(select id from priority_nodes where kind = 'priority' order by id),
	       (select percentile_disc(0.5) within group (order by closed_at) from issues),
	       array(select key from issues order by md5(key), key limit $1)`

const continuationSubtreeStatement = `
	with recursive tree as (
		select key as root, key from issues where parent_key is null
		union all
		select t.root, c.key from tree t join issues c on c.parent_key = t.key
	)
	select t.root, i.project_key, count(*) - 1
	  from tree t join issues i on i.key = t.root
	 group by t.root, i.project_key order by 3 desc, 1 limit 1`

const continuationKeysCompressionStatement = `
	select case attcompression when 'l' then 'lz4' when 'p' then 'pglz'
	            else 'the server''s default, ' || current_setting('default_toast_compression') end
	  from pg_attribute where attrelid = 'public.issue_continuation_keys'::regclass and attname = 'keys'`

type continuationSubtree struct {
	Root    string
	Project string
	Below   int
}

type continuationFilterValues struct {
	Label        string
	Updated      []time.Time
	Closed       []time.Time
	ClosedMedian time.Time
	Priorities   []string
	Keys         []string
	Subtree      continuationSubtree
}

func (d continuationDB) filterValues(ctx context.Context) (continuationFilterValues, error) {
	var held *string
	var closed []*time.Time
	var closedMedian *time.Time
	var v continuationFilterValues
	if err := d.conn.QueryRow(ctx, continuationFilterValuesStatement, continuationNamedKeys).Scan(&held, &v.Updated, &closed, &v.Priorities, &closedMedian, &v.Keys); err != nil {
		return v, fmt.Errorf("read the filtered groups' values: %w", err)
	}
	for _, at := range closed {
		if at != nil {
			v.Closed = append(v.Closed, *at)
		}
	}
	if held == nil || len(v.Priorities) == 0 || len(v.Updated) != 3 || len(v.Closed) != 3 {
		return v, fmt.Errorf("read the filtered groups' values: the database holds no label (%v), %d priorities, %d updated_at windows and %d of the 3 closed_at windows",
			held != nil, len(v.Priorities), len(v.Updated), len(v.Closed))
	}
	v.Label, v.ClosedMedian = *held, *closedMedian
	if err := d.conn.QueryRow(ctx, continuationSubtreeStatement).Scan(&v.Subtree.Root, &v.Subtree.Project, &v.Subtree.Below); err != nil {
		return v, fmt.Errorf("find the largest subtree of the issues: %w", err)
	}
	return v, nil
}

func (d continuationDB) keysCompression(ctx context.Context) (string, error) {
	var compression string
	if err := d.conn.QueryRow(ctx, continuationKeysCompressionStatement).Scan(&compression); err != nil {
		return "", fmt.Errorf("read the compression of %s.keys: %w", keysTable, err)
	}
	return compression, nil
}

func (d continuationDB) exec(ctx context.Context, statement string) (int64, error) {
	tag, err := d.conn.Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (d continuationDB) restore(ctx context.Context, statement string) error {
	if d.conn.IsClosed() {
		_ = d.conn.PgConn().Conn().Close()
	}
	conn, err := pgx.ConnectConfig(ctx, d.conn.Config())
	if err != nil {
		return err
	}
	defer closeContinuationConnection(conn)
	_, err = conn.Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol)
	return err
}

func closeContinuationConnection(conn *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = conn.Close(ctx)
	_ = conn.PgConn().Conn().Close()
}

type autovacuumReading struct {
	Count int64
	Last  *time.Time
}

func (d continuationDB) autovacuum(ctx context.Context) (autovacuumReading, error) {
	var reading autovacuumReading
	if _, err := d.conn.Exec(ctx, "select pg_stat_clear_snapshot()"); err != nil {
		return reading, fmt.Errorf("clear the statistics snapshot: %w", err)
	}
	if err := d.conn.QueryRow(ctx, continuationAutovacuumStatement).Scan(&reading.Count, &reading.Last); err != nil {
		return reading, fmt.Errorf("read autovacuum_count and last_autovacuum of public.issues: %w", err)
	}
	return reading, nil
}

func (d continuationDB) counters(ctx context.Context, window string, try int, phase string, read int, opened int64) (counterReading, error) {
	reading := counterReading{Window: window, Try: try, Phase: phase, Read: read, OpenedUs: opened, Tables: map[string]tableCounters{}}
	if _, err := d.conn.Exec(ctx, "select pg_stat_clear_snapshot()"); err != nil {
		return reading, fmt.Errorf("clear the statistics snapshot: %w", err)
	}
	rows, err := d.conn.Query(ctx, continuationCountersStatement, continuationPassKey)
	if err != nil {
		return reading, fmt.Errorf("read the continuation tables' counters: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var counters tableCounters
		dest := []any{&name}
		for _, field := range counters.fields() {
			dest = append(dest, field)
		}
		if err := rows.Scan(append(dest, &reading.BoundaryUs)...); err != nil {
			return reading, fmt.Errorf("read the continuation tables' counters: %w", err)
		}
		reading.Tables[name] = counters
	}
	if err := rows.Err(); err != nil {
		return reading, err
	}
	if err := d.conn.QueryRow(ctx, continuationLeaseStatement, continuationLease).Scan(&reading.LeaseHeld); err != nil {
		return reading, fmt.Errorf("read whether the lease %s is held: %w", continuationLease, err)
	}
	return reading, nil
}

func (d continuationDB) boundary(ctx context.Context) (int64, error) {
	var boundary int64
	if err := d.conn.QueryRow(ctx, continuationBoundaryStatement, continuationPassKey).Scan(&boundary); err != nil {
		return 0, fmt.Errorf("read the maintenance pass's boundary: %w", err)
	}
	return boundary, nil
}

func (d continuationDB) active(ctx context.Context) ([]string, error) {
	rows, err := d.conn.Query(ctx, continuationActiveStatement)
	if err != nil {
		return nil, fmt.Errorf("read the active backends in pg_stat_activity: %w", err)
	}
	defer rows.Close()
	var active []string
	for rows.Next() {
		var statement string
		var backends int
		if err := rows.Scan(&statement, &backends); err != nil {
			return nil, fmt.Errorf("read the active backends in pg_stat_activity: %w", err)
		}
		if backends > 1 {
			statement = fmt.Sprintf("%s (%d backends)", statement, backends)
		}
		active = append(active, statement)
	}
	return active, rows.Err()
}

func (d continuationDB) wal(ctx context.Context, at string) (walReading, error) {
	reading := walReading{At: at}
	if _, err := d.conn.Exec(ctx, "select pg_stat_clear_snapshot()"); err != nil {
		return reading, fmt.Errorf("clear the statistics snapshot: %w", err)
	}
	if err := d.conn.QueryRow(ctx, continuationWALStatement).Scan(&reading.WALRecords, &reading.WALFPI, &reading.WALBytes); err != nil {
		return reading, fmt.Errorf("read pg_stat_wal: %w", err)
	}
	return reading, nil
}

type continuationSizes struct {
	Sent   int   `json:"sent"`
	Header int64 `json:"issue_continuations_bytes"`
	Keys   int64 `json:"issue_continuation_keys_bytes"`
	Total  int64 `json:"total_bytes"`
}

func (d continuationDB) sizes(ctx context.Context, sent int) (continuationSizes, error) {
	s := continuationSizes{Sent: sent}
	if err := d.conn.QueryRow(ctx, continuationSizesStatement).Scan(&s.Header, &s.Keys); err != nil {
		return s, fmt.Errorf("read the continuation tables' sizes: %w", err)
	}
	s.Total = s.Header + s.Keys
	return s, nil
}

type continuationSize struct {
	Bytes         int64 `json:"bytes"`
	KeyBytes      int64 `json:"key_bytes"`
	KeyRows       int64 `json:"key_rows"`
	ChunkRowBytes int64 `json:"chunk_row_bytes"`
	Total         int64 `json:"total"`
}

func (d continuationDB) largest(ctx context.Context) (continuationSize, error) {
	var size continuationSize
	var id string
	if err := d.conn.QueryRow(ctx, continuationLargestStatement).Scan(&id); err != nil {
		return size, fmt.Errorf("find the largest continuation: %w", err)
	}
	if err := d.conn.QueryRow(ctx, continuationSizeStatement, id).Scan(&size.Bytes, &size.KeyBytes, &size.KeyRows, &size.ChunkRowBytes, &size.Total); err != nil {
		return size, fmt.Errorf("read the largest continuation's size: %w", err)
	}
	return size, nil
}

func (d continuationDB) visibleCounts(ctx context.Context, caller string) ([]continuationProjectCount, error) {
	var sees []string
	var restricted, private, listed bool
	if err := d.conn.QueryRow(ctx, access.VisibleProjectsSQL, caller, false, true, []string(nil), false, nil).Scan(&sees, &restricted, &private, &listed); err != nil {
		return nil, fmt.Errorf("read the projects %s sees: %w", caller, err)
	}
	rows, err := d.conn.Query(ctx, continuationProjectCountsStatement, sees)
	if err != nil {
		return nil, fmt.Errorf("count the issues of the projects %s sees: %w", caller, err)
	}
	counted, err := pgx.CollectRows(rows, pgx.RowToStructByPos[continuationProjectCount])
	if err != nil {
		return nil, fmt.Errorf("count the issues of the projects %s sees: %w", caller, err)
	}
	slices.SortFunc(counted, func(a, b continuationProjectCount) int {
		return cmp.Or(b.Issues-a.Issues, strings.Compare(a.Key, b.Key))
	})
	return counted, nil
}

type continuationProjectCount struct {
	Key    string `json:"key"`
	Issues int    `json:"issues"`
}
