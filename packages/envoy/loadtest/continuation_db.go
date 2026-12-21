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

// The statements the cost run runs on the database the server serves, as its owner and with no
// privilege beyond it, so the same statements run on the stack's Postgres and on INFRA-7159's
// Cloud SQL copy.
const (
	// continuationCountersStatement reads the two tables' counters and the boundary of the
	// duty_passes row of the maintenance lease's passes ($1): table-counters.tsv's relname, its
	// counters and boundary_us. Its lease_held is duty.LeaseHeld's, which counters reads beside it.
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
	continuationWALStatement   = `select wal_records, wal_fpi, wal_bytes from pg_stat_wal`
	continuationSizesStatement = `select pg_total_relation_size('issue_continuations'), pg_total_relation_size('issue_continuation_keys')`
	// continuationLargestStatement names the continuation of the most keys, the newest of several.
	continuationLargestStatement = `select id from issue_continuations order by total desc, created_at desc limit 1`
	// continuationSizeStatement is the size of continuation $1 in bytes, its header and every column
	// of its key rows; beside it the bytes of its keys alone, its key rows, and its largest key
	// row's bytes, a chunk row's bytes that the growth verdict allows. One lateral aggregate reads
	// the key rows once for all four.
	continuationSizeStatement = `
		select pg_column_size(c.*) + r.bytes, r.key_bytes, r.key_rows, r.largest, c.total
		  from issue_continuations c
		  cross join lateral (
		        select coalesce(sum(pg_column_size(k.*)), 0) as bytes,
		               coalesce(sum(pg_column_size(k.keys)), 0) as key_bytes,
		               count(*) as key_rows,
		               coalesce(max(pg_column_size(k.*)), 0) as largest
		          from issue_continuation_keys k where k.continuation_id = c.id) r
		 where c.id = $1`
	// continuationProjectCountsStatement counts the issues of each project of $1.
	continuationProjectCountsStatement = `select project_key, count(*) from issues where project_key = any($1::text[]) group by project_key`
	// continuationActiveStatement reads the backends of the database the run is connected to that
	// are active (state 'active' in pg_stat_activity), its own apart (pg_backend_pid()): each
	// statement they run and how many run it. A statement is cut before its first quote or dollar
	// quote, so no literal it holds is read (Dispatch sends its values as parameters, which the
	// text names $1 and the like and never holds), its whitespace folded to one space, to its first
	// 80 characters; a backend that runs none is named by its backend_type. It needs no privilege
	// beyond the database owner's, the role the counters read with: every role reads
	// pg_stat_activity, and the state and statement of each backend of its own role, which
	// Dispatch's are on the stack and on INFRA-7159's copy alike, since Dispatch and the run connect
	// as the same role there. A backend of another role shows no state to a role without
	// pg_read_all_stats (the stack's superuser holds it; the copy's owner may not, so an autovacuum
	// worker there can go unseen), and is not counted.
	continuationActiveStatement = `
		select statement, count(*)::int
		  from (select coalesce(nullif(left(btrim(regexp_replace(regexp_replace(query, '(''|\$[A-Za-z_]*\$).*$', '…'), '\s+', ' ', 'g')), 80), ''),
		                        '(' || coalesce(backend_type, 'backend') || ')') as statement
		          from pg_stat_activity
		         where datname = current_database() and pid <> pg_backend_pid() and state = 'active') a
		 group by statement
		 order by statement`
	// continuationVacuumStatement vacuums and analyzes the two continuation tables before each try
	// of measureWindow, so the window starts on tables that no dead row or stale statistics of the
	// earlier phases weigh on (the window's own request inserts nothing). A table's owner may
	// vacuum it with no privilege beyond ownership, and Exec runs it outside any transaction block
	// (VACUUM refuses one).
	continuationVacuumStatement = `vacuum (analyze) issue_continuations, issue_continuation_keys`
	// continuationTablesAutovacuumOffStatement turns autovacuum off on the two continuation tables,
	// and on their TOAST tables, for the span of measureWindow: the maintenance pass that opens a
	// window deletes the expired continuations' keys after the vacuum, tens of thousands of rows
	// at a time, and the autovacuum or autoanalyze those deletes start can end inside the window,
	// which then measures nothing. The tables' owner may alter them; each ALTER waits for the
	// table's lock, which a running autovacuum gives up to it.
	continuationTablesAutovacuumOffStatement = `alter table issue_continuations set (autovacuum_enabled = false, toast.autovacuum_enabled = false);
		alter table issue_continuation_keys set (autovacuum_enabled = false, toast.autovacuum_enabled = false)`
	// continuationTablesAutovacuumResetStatement puts autovacuum back on the two continuation
	// tables as their migration leaves them, which sets neither parameter, once measureWindow ends.
	continuationTablesAutovacuumResetStatement = `alter table issue_continuations reset (autovacuum_enabled, toast.autovacuum_enabled);
		alter table issue_continuation_keys reset (autovacuum_enabled, toast.autovacuum_enabled)`
	// continuationIssuesPagesStatement reads the pages of the issues table's heap and those of
	// them the visibility map marks all-visible, as pg_class holds them (relpages and
	// relallvisible, which the last vacuum or analyze of the table set). Every role reads pg_class.
	continuationIssuesPagesStatement = `select relpages, relallvisible from pg_class where oid = 'public.issues'::regclass`
	// continuationAutovacuumOffStatement turns autovacuum off on issues alone, for the span of a
	// dirty group (continuationCost.dirtyGroup), so no autovacuum sets the pages the group dirties
	// all-visible again before its requests are sent. The table's owner may alter it. It waits for
	// the table's lock, which a running autovacuum gives up to it.
	continuationAutovacuumOffStatement = `alter table public.issues set (autovacuum_enabled = false)`
	// continuationAutovacuumResetStatement puts autovacuum back on issues as the table's own
	// settings leave it (the migration's autovacuum_vacuum_scale_factor and
	// autovacuum_vacuum_threshold, which it does not touch), once the dirty group ends.
	continuationAutovacuumResetStatement = `alter table public.issues reset (autovacuum_enabled)`
	// continuationDirtyStatement dirties a tenth of the pages of issues' heap with committed
	// updates: on one row of each page whose block number (the first part of the row's ctid) is a
	// multiple of 10, it sets the columns the event append writes (last_seq, last_event_at,
	// last_event_at_seq and updated_at, in events.Broker's QueueAppendWithLogins) to themselves.
	// An update clears the visibility map's bit of each page it changes, and this one is heap-only
	// where the page has room, as the append's is, so it writes what a burst of event appends
	// writes and no index entry the append does not. It runs outside any transaction block, so
	// each update is committed when it ends. Its row count is the pages it dirtied.
	continuationDirtyStatement = `
		update public.issues
		   set last_seq = last_seq, last_event_at = last_event_at, last_event_at_seq = last_event_at_seq, updated_at = updated_at
		 where ctid in (
		       select distinct on (block) ctid
		         from (select ctid, (ctid::text::point)[0]::bigint as block from public.issues) pages
		        where block % 10 = 0
		        order by block, ctid)`
	// continuationAnalyzeIssuesStatement analyzes issues once a group has dirtied it, which sets
	// relpages and relallvisible in pg_class from the heap and its visibility map as they stand
	// (an autovacuum does too, and the run has turned it off). It vacuums nothing.
	continuationAnalyzeIssuesStatement = `analyze public.issues`
	// continuationLogAutovacuumStatement makes every autovacuum of issues log its elapsed time (a
	// duration of 0 logs each one), before the run puts autovacuum back at the end of its last
	// dirty group, and continuationLogAutovacuumResetStatement takes the setting off again once the
	// run has waited for one.
	continuationLogAutovacuumStatement      = `alter table public.issues set (log_autovacuum_min_duration = 0)`
	continuationLogAutovacuumResetStatement = `alter table public.issues reset (log_autovacuum_min_duration)`
	// continuationAutovacuumStatement reads how many autovacuums of issues have ended and when the
	// last one started (last_autovacuum, which an autovacuum reports with the time it started), as
	// pg_stat_user_tables holds them. Every role reads it.
	continuationAutovacuumStatement = `
		select coalesce(autovacuum_count, 0), last_autovacuum
		  from pg_stat_user_tables where relid = 'public.issues'::regclass`
)

// continuationDB is the cost run's one session on the database the server serves.
type continuationDB struct{ conn *pgx.Conn }

// costDatabase is what the cost run reads and runs on the database the server serves:
// continuationDB, or a test's fake of a window's database calls and of the statements it runs on
// issues.
type costDatabase interface {
	visibleCounts(ctx context.Context, caller string) ([]continuationProjectCount, error)
	wal(ctx context.Context, at string) (walReading, error)
	sizes(ctx context.Context, sent int) (continuationSizes, error)
	largest(ctx context.Context) (continuationSize, error)
	vacuum(ctx context.Context) error
	tablesAutovacuum(ctx context.Context, enabled bool) error
	boundary(ctx context.Context) (int64, error)
	counters(ctx context.Context, window string, try int, phase string, read int, opened int64) (counterReading, error)
	issuesPages(ctx context.Context) (relationVisibility, error)
	execIssues(ctx context.Context, statement string) (int64, error)
	autovacuum(ctx context.Context) (autovacuumReading, error)
	filterValues(ctx context.Context) (continuationFilterValues, error)
	issueListTimes(ctx context.Context, at string) (issueListTimesReading, error)
}

// continuationIssueListTimesStatement reads issue_list_times beside issues: its rows, the count of
// issues and its size with its index and TOAST.
const continuationIssueListTimesStatement = `
	select (select count(*) from issue_list_times), (select count(*) from issues),
	       pg_total_relation_size('issue_list_times')`

// issueListTimesReading is continuationIssueListTimesStatement's answer at a point of the run (At).
// Dispatch's rule for a table (dispatch://INFRA-6722/spec#b-r-database) holds it to one row for each
// issue, and the run records its size and bytes per issue.
type issueListTimesReading struct {
	At     string `json:"at"`
	Rows   int64  `json:"rows"`
	Issues int64  `json:"issues"`
	Bytes  int64  `json:"bytes"`
}

// bytesPerIssue is the table's size over the count of issues, 0 for none.
func (t issueListTimesReading) bytesPerIssue() float64 {
	if t.Issues == 0 {
		return 0
	}
	return float64(t.Bytes) / float64(t.Issues)
}

// issueListTimes reads continuationIssueListTimesStatement.
func (d continuationDB) issueListTimes(ctx context.Context, at string) (issueListTimesReading, error) {
	reading := issueListTimesReading{At: at}
	if err := d.conn.QueryRow(ctx, continuationIssueListTimesStatement).Scan(&reading.Rows, &reading.Issues, &reading.Bytes); err != nil {
		return reading, fmt.Errorf("read issue_list_times %s: %w", at, err)
	}
	return reading, nil
}

// vacuum runs continuationVacuumStatement outside any transaction block, as the tables' owner.
// continuationDB opens no transaction on conn, and passing QueryExecModeSimpleProtocol sends the
// single statement on Postgres's simple query protocol outside any transaction block.
func (d continuationDB) vacuum(ctx context.Context) error {
	if _, err := d.conn.Exec(ctx, continuationVacuumStatement, pgx.QueryExecModeSimpleProtocol); err != nil {
		return fmt.Errorf("vacuum (analyze) %s, %s: %w", headerTable, keysTable, err)
	}
	return nil
}

// tablesAutovacuum runs continuationTablesAutovacuumResetStatement where enabled, else
// continuationTablesAutovacuumOffStatement, on the simple query protocol, which runs its two
// statements in one implicit transaction.
func (d continuationDB) tablesAutovacuum(ctx context.Context, enabled bool) error {
	statement := continuationTablesAutovacuumOffStatement
	if enabled {
		statement = continuationTablesAutovacuumResetStatement
	}
	_, err := d.conn.Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol)
	return err
}

// issuesPages reads continuationIssuesPagesStatement: the pages of issues and those of them
// all-visible, as pg_class holds them.
func (d continuationDB) issuesPages(ctx context.Context) (relationVisibility, error) {
	var pages relationVisibility
	if err := d.conn.QueryRow(ctx, continuationIssuesPagesStatement).Scan(&pages.Pages, &pages.AllVisible); err != nil {
		return pages, fmt.Errorf("read relpages and relallvisible of public.issues in pg_class: %w", err)
	}
	return pages, nil
}

// continuationFilterValuesStatement reads what the filtered groups' filters take from the seeded
// database: the label most issues hold; the updated_at that nine in ten, one in two and one in ten
// issues are at or after (percentile_disc 0.1, 0.5 and 0.9); the first closed_at, which every
// closed issue is at or after, and the closed_at that one in two and one in ten of all issues are at
// or after (the count/2-th and count/10-th newest close); and every priority's id, by its id.
const continuationFilterValuesStatement = `
	with n as (select count(*) as issues from issues)
	select (select l from issues, unnest(labels) l group by l order by count(*) desc, l limit 1),
	       (select percentile_disc(array[0.1, 0.5, 0.9]) within group (order by updated_at) from issues),
	       array[(select min(closed_at) from issues),
	             (select closed_at from issues where closed_at is not null order by closed_at desc
	               offset (select greatest(issues / 2 - 1, 0) from n) limit 1),
	             (select closed_at from issues where closed_at is not null order by closed_at desc
	               offset (select greatest(issues / 10 - 1, 0) from n) limit 1)],
	       array(select id from priority_nodes where kind = 'priority' order by id)`

// continuationFilterValues is what continuationFilterValuesStatement reads: Updated and Closed
// each hold the from of the windows that keep nine in ten (every closed issue, for Closed), one in
// two and one in ten issues, in that order.
type continuationFilterValues struct {
	Label      string
	Updated    []time.Time
	Closed     []time.Time
	Priorities []string
}

// filterValues reads continuationFilterValuesStatement.
func (d continuationDB) filterValues(ctx context.Context) (continuationFilterValues, error) {
	var held *string
	var closed []*time.Time
	var v continuationFilterValues
	if err := d.conn.QueryRow(ctx, continuationFilterValuesStatement).Scan(&held, &v.Updated, &closed, &v.Priorities); err != nil {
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
	v.Label = *held
	return v, nil
}

// execIssues runs statement, one of the cost run's statements on issues (the constants above that
// alter, update or analyze it), outside any transaction block on the simple query protocol, as
// vacuum runs its statement, and answers the rows it affected.
func (d continuationDB) execIssues(ctx context.Context, statement string) (int64, error) {
	tag, err := d.conn.Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// autovacuumReading is issues' autovacuum_count and last_autovacuum (nil where none has ended).
type autovacuumReading struct {
	Count int64
	Last  *time.Time
}

// autovacuum reads continuationAutovacuumStatement after pg_stat_clear_snapshot(), so no snapshot
// of an earlier read is answered again.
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

// counters reads the two tables' counters after pg_stat_clear_snapshot(), so no snapshot of an
// earlier read is answered again, and then whether a session holds the maintenance lease
// (duty.LeaseHeld, the read of the very lock the maintenance pass takes), labelled as the reading
// of window, try, phase and read.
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
	reading.LeaseHeld, err = duty.LeaseHeld(ctx, d.conn, continuationLease)
	return reading, err
}

// boundary reads the boundary of the maintenance lease's duty_passes row, 0 where no pass has
// recorded one.
func (d continuationDB) boundary(ctx context.Context) (int64, error) {
	var boundary int64
	if err := d.conn.QueryRow(ctx, continuationBoundaryStatement, continuationPassKey).Scan(&boundary); err != nil {
		return 0, fmt.Errorf("read the maintenance pass's boundary: %w", err)
	}
	return boundary, nil
}

// active reads continuationActiveStatement: each statement a backend of the database but the
// run's own is running, "<its first 80 characters>", or "<...> (n backends)" where several run
// it; none on a quiet database.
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

// wal reads pg_stat_wal after pg_stat_clear_snapshot(), labelled at.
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

// continuationSizes is one reading of the two tables' sizes with their indexes and TOAST
// (pg_total_relation_size), after sent requests.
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

// continuationSize is the largest continuation's size: its header and every column of its key
// rows, its keys alone, its key rows, its largest key row and its total.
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

// visibleCounts reads, as the server's read rule would for caller's personal agent token
// (access.VisibleProjectsSQL: the person, no broker token, an agent credential, listing no
// project), each project caller sees with its issues, the largest first.
func (d continuationDB) visibleCounts(ctx context.Context, caller string) ([]continuationProjectCount, error) {
	var sees []string
	var restricted, private, listed bool
	if err := d.conn.QueryRow(ctx, access.VisibleProjectsSQL, caller, false, true, []string(nil)).Scan(&sees, &restricted, &private, &listed); err != nil {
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

// continuationProjectCount is one project and its issues, by SQL.
type continuationProjectCount struct {
	Key    string `json:"key"`
	Issues int    `json:"issues"`
}
