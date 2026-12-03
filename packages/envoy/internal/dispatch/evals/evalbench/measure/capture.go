package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The instrument: pg_stat_statements for each statement's database time, and Postgres's statement
// log (log_min_duration_statement 0, in jsonlog, whose query_id is pg_stat_statements' queryid)
// for the parameters each execution was bound with, so each statement is explained as the server
// ran it.

// statement is one row of pg_stat_statements: a statement and what its executions cost since the
// last reset. planMs is its planning time, which pg_stat_statements counts with track_planning on
// (job.sh sets it): a statement the server prepares is planned at its first executions after a
// start, the first paint's, so a read's database time is its planning and its execution together
// (dbMs).
type statement struct {
	queryID int64
	query   string
	calls   int64
	planMs  float64
	execMs  float64
	rows    int64
	hit     int64
	read    int64
}

// resetStatements empties pg_stat_statements.
func resetStatements(ctx context.Context, pool *store.Pool) error {
	if _, err := pool.Exec(ctx, `select pg_stat_statements_reset()`); err != nil {
		return fmt.Errorf("reset pg_stat_statements (is it in shared_preload_libraries, and is the role a superuser?): %w", err)
	}
	return nil
}

// snapshotStatements is every statement this database ran since the last reset, the instrument's
// own reads of pg_stat_statements left out.
func snapshotStatements(ctx context.Context, pool *store.Pool) ([]statement, error) {
	rows, err := pool.Query(ctx, `
		select queryid, query, calls, total_plan_time, total_exec_time, rows, shared_blks_hit, shared_blks_read
		from pg_stat_statements
		where dbid = (select oid from pg_database where datname = current_database())
		  and calls > 0 and query not like '%pg_stat_statements%'
		order by total_plan_time + total_exec_time desc`)
	if err != nil {
		return nil, fmt.Errorf("read pg_stat_statements: %w", err)
	}
	var all []statement
	var one statement
	if _, err := pgx.ForEachRow(rows, []any{&one.queryID, &one.query, &one.calls, &one.planMs, &one.execMs, &one.rows, &one.hit, &one.read}, func() error {
		all = append(all, one)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read pg_stat_statements: %w", err)
	}
	return all, nil
}

// The buffer cache. INFRA-979's architect ruled
// (dispatch://INFRA-6238/comment/082ea23f-74af-46ae-861c-95c5d36cd434, condition 1) that each run
// records shared_buffers and, for each timed read and write, the hit share of the tables and
// indexes it touches beside the whole database's: a run at 1 GB of buffers missed a bound through
// disk reads alone, and these lines let a reader tell a read or write whose pages were not in
// Postgres's buffers from one whose code is slow. The paint prints the cache it runs on once
// (cacheSettings). The timed reads keep the spacing they had, back to back with no wait for
// Postgres's flush of its statistics between them (pgstatIdleInterval), since a wait there would
// move each later read of a paint further from the server's restart and make k8's and k16's reads
// gentler (dispatch://INFRA-6238/comment/96fc59e0-e5d7-4546-b971-ab5ea448fbc5): each timed read
// prints its own exact share from pg_stat_statements on a cache-read line (cacheReadLine), and one
// cache-window line (cacheWindowLine) of the cumulative statistics' deltas covers each group of
// reads made back to back (window=group) and each timed write k16 makes (moveDefault, holdWrite,
// window=write), its after-snapshot taken flushWait after the group or the write ends. The lines
// are records: they fail nothing and change no verdict, budget or timing judgement, and a window
// whose counters could not be read says so on its line in place of them.
//
// A block counted as hit was in Postgres's buffers; one counted as read was not, and Postgres read
// it from the kernel, whose page cache or disk served it, which these counters do not tell apart. A
// read's own statements' share (own) is exact: pg_stat_statements counts each statement's buffers
// as it ends, and the statement log tells the read's own statements from the background's
// (ownAndBackground). The database's share and each table's and index's are deltas of Postgres's
// cumulative statistics (pg_stat_database, pg_statio_user_tables, pg_statio_user_indexes) between a
// snapshot before the group of reads or the write and one after it, so they count every backend's
// blocks in the window: the server's background loops' beside the reads', the refresher's passes and
// the bench's own polls in a write's window, and, in the database's figure alone, the catalog pages
// of the instrument's own reads of these views and of pg_stat_statements.

// pgstatIdleInterval is how long a backend may keep the blocks it counted before it flushes them
// into the cumulative statistics pg_stat_database and pg_statio_* read: it flushes them from its
// pending counts, not at each statement. In Postgres 18, which the bench runs (job.sh's PGBIN, the
// newest /usr/lib/postgresql/*/bin), as postgres/postgres holds it at REL_18_7:
//
//   - src/backend/utils/activity/pgstat.c:126-130 sets PGSTAT_MIN_INTERVAL to 1000 (ms),
//     PGSTAT_MAX_INTERVAL to 60000 and PGSTAT_IDLE_INTERVAL to 10000;
//   - pgstat_report_stat, which a backend calls unforced as it goes idle outside a transaction,
//     keeps the counts pending where its last flush was less than PGSTAT_MIN_INTERVAL before the
//     transaction's end and answers PGSTAT_IDLE_INTERVAL (pgstat.c:739-754), and flushes them
//     otherwise (pgstat.c:758-784);
//   - the idle path of src/backend/tcop/postgres.c (4630-4635) then arms IDLE_STATS_UPDATE_TIMEOUT
//     for that interval, unless one is armed already, which fires sooner, and ProcessInterrupts
//     (postgres.c:3525-3529) forces the flush when it fires while the backend is still idle
//     outside a transaction;
//   - a relation's flush adds its blocks to its database's entry too
//     (src/backend/utils/activity/pgstat_relation.c:881-882 and 898-899), so pg_stat_database's
//     blocks move with the relations'.
//
// So each backend that ran a read's statements has flushed their blocks PGSTAT_IDLE_INTERVAL after
// it went idle at the latest, but one a background loop took for a transaction still open then,
// which flushes them once that transaction ends; a window's after-snapshot taken sooner would
// credit them to the next window. REL_18_0 holds the same constants and the same logic.
const pgstatIdleInterval = 10 * time.Second

// flushMargin is how long past pgstatIdleInterval a window waits too (flushWait): for the timeout's
// own lateness, the wake of a backend waiting on its client and the flush, which takes the shared
// statistics' locks, each well under a second on a node the bench has to itself.
const flushMargin = time.Second

// flushWait is how long after the end of what a window times its after-snapshot is taken, and how
// long a window that follows other work waits before its before-snapshot (openCacheWindow), so each
// window counts the blocks of its own read group or write and none of the work before it.
const flushWait = pgstatIdleInterval + flushMargin

// blocks is a count of blocks Postgres read through its buffers: those its buffers held (hit) and
// those it read into them from the kernel (read).
type blocks struct{ hit, read int64 }

func (b blocks) minus(before blocks) blocks { return blocks{b.hit - before.hit, b.read - before.read} }

func (b blocks) moved() bool { return b.hit != 0 || b.read != 0 }

// String is b as a cache-read or cache-window line writes it, hit/read/share: its share is
// hit/(hit+read) to four places, or unknown where it counts no block.
func (b blocks) String() string {
	share := "unknown"
	if total := b.hit + b.read; total > 0 {
		share = strconv.FormatFloat(float64(b.hit)/float64(total), 'f', 4, 64)
	}
	return fmt.Sprintf("%d/%d/%s", b.hit, b.read, share)
}

// ownBlocks is the blocks statements counted, pg_stat_statements' shared_blks_hit and
// shared_blks_read summed: over a read's own statements (measuredCase.own), its own share.
func ownBlocks(statements []statement) blocks {
	var total blocks
	for _, one := range statements {
		total.hit += one.hit
		total.read += one.read
	}
	return total
}

// tableBlocks is a table's row of pg_statio_user_tables: the blocks of its heap, of its indexes
// together, of its TOAST table and of its TOAST table's index. name is the table's, qualified by
// its schema where that is not public.
type tableBlocks struct {
	name                       string
	heap, idx, toast, toastIdx blocks
}

func (t tableBlocks) minus(before tableBlocks) tableBlocks {
	return tableBlocks{name: t.name, heap: t.heap.minus(before.heap), idx: t.idx.minus(before.idx),
		toast: t.toast.minus(before.toast), toastIdx: t.toastIdx.minus(before.toastIdx)}
}

func (t tableBlocks) moved() bool {
	return t.heap.moved() || t.idx.moved() || t.toast.moved() || t.toastIdx.moved()
}

// indexBlocks is an index's row of pg_statio_user_indexes, its name qualified as tableBlocks' is.
type indexBlocks struct {
	name string
	blocks
}

// blockSnapshot is the buffer cache's counters at one moment (snapshotBlocks): the database's, and
// each user table's and index's by its oid, so a relation made between two snapshots is one the
// first does not hold, whatever its name.
type blockSnapshot struct {
	at       time.Time
	database blocks
	tables   map[int64]tableBlocks
	indexes  map[int64]indexBlocks
}

// windowedTables are the tables each cache-window line names even where their counters did not
// move, beside every stored-figure table (figureTable): the day rows the stored figures are folded
// from and their members (eval_days, eval_day_members), and the delivery tables the Delivery reads
// read (timelineCases, baseCases and mainCases; api's readDeliveryRows and delivery's reads under it:
// GetSettings, ReadWindowRows, ListPullRequestsWaitingAt, CountUnfetchablePullRequests,
// ListSessionGroups and ListRunJobs), which are delivery_settings, delivery_pull_requests,
// delivery_runs, delivery_run_jobs, delivery_session_groups and delivery_session_group_members. A
// table the catalog does not hold, as a base's may not, is named by no line.
var windowedTables = []string{"eval_days", "eval_day_members", "delivery_settings", "delivery_pull_requests",
	"delivery_runs", "delivery_run_jobs", "delivery_session_groups", "delivery_session_group_members"}

// figureTable matches the name of a table of the stored figures: eval_range_figures and
// eval_day_figures, and every other eval_*figure* table the catalog holds, at this head
// eval_figure_cuts_stale, eval_figures_built, eval_rebuild_range_figures and
// eval_rebuild_day_figures. It is read from each snapshot, so a table a later migration adds is
// named too.
var figureTable = regexp.MustCompile(`^eval_.*figure`)

// windowedTable reports whether each cache-window line names the table name, moved or not.
func windowedTable(name string) bool {
	return slices.Contains(windowedTables, name) || figureTable.MatchString(name)
}

// cacheDelta is what a window's two snapshots show (cacheDeltaOf): the database's blocks, each
// table whose counters moved and each table windowedTable names, and each index whose counters
// moved, the tables and the indexes each by name.
type cacheDelta struct {
	database blocks
	tables   []tableBlocks
	indexes  []indexBlocks
}

// cacheDeltaOf is what the window from before to after shows: each count after less the same
// count before, a relation before does not hold, made in the window, counting from none, and one
// after does not hold, dropped in it, left out.
func cacheDeltaOf(before, after blockSnapshot) cacheDelta {
	delta := cacheDelta{database: after.database.minus(before.database)}
	for oid, table := range after.tables {
		if moved := table.minus(before.tables[oid]); moved.moved() || windowedTable(table.name) {
			delta.tables = append(delta.tables, moved)
		}
	}
	for oid, index := range after.indexes {
		if moved := index.blocks.minus(before.indexes[oid].blocks); moved.moved() {
			delta.indexes = append(delta.indexes, indexBlocks{name: index.name, blocks: moved})
		}
	}
	slices.SortFunc(delta.tables, func(a, b tableBlocks) int { return strings.Compare(a.name, b.name) })
	slices.SortFunc(delta.indexes, func(a, b indexBlocks) int { return strings.Compare(a.name, b.name) })
	return delta
}

// cacheWindow is one read group's or one write's window over the buffer cache's counters: before,
// taken before what it times began, and after, taken flushWait after end, the moment that ended
// (openCacheWindow, close); err is the error of a snapshot that could not be read, which its line
// states.
//
// Consecutive timed reads run back to back with no flushWait between them, so a read meets the
// server as it did before there was a window (capture.go's note on the buffer cache says why): each
// read reports its own exact pg_stat_statements share on a cache-read line (cacheReadLine), one
// cacheWindow (window=group) covers each group of reads made back to back and one (window=write)
// each timed write. The wait after a group or a write lengthens the refresher's lease
// (staleMarkReads) and the held writes' share-mode hold of the stored figures (holdWrite) by about
// flushWait a group or a write; neither has a bound such a wait could break.
// The lease is a session-level advisory lock with no TTL and no renewal, given back only when the
// fallback's pass returns (duty.Exclusive with no period; its leaseCallTimeout bounds the take and
// the unlock, not the pass), and the server's refresher, kept out meanwhile, tries again a
// RefresherGap later. The hold is a transaction on a connection of its own that no
// idle_in_transaction_session_timeout, transaction_timeout, lock_timeout or statement_timeout ends
// (job.sh sets none, Postgres's defaults are off, and store's connections set only jit and
// application_name), and the server's fold of the first paints waits for it with no bound of its
// own (evals' foldOwedFirstPaintIn).
type cacheWindow struct {
	before, after *blockSnapshot
	end           time.Time
	err           error
}

// openCacheWindow opens a window at from, the after-snapshot of the window just before it where
// the instrument has run nothing between the two, or, where from is nil, at a snapshot taken
// flushWait later, once every backend has flushed what the work before it counted.
func openCacheWindow(ctx context.Context, pool *store.Pool, from *blockSnapshot) cacheWindow {
	if from != nil {
		return cacheWindow{before: from}
	}
	time.Sleep(flushWait)
	before, err := snapshotBlocks(ctx, pool)
	return cacheWindow{before: before, err: err}
}

// close ends the window at end, the moment what it times ended, with a snapshot taken flushWait
// after end, once every backend that took part has flushed what it counted (pgstatIdleInterval). A
// window whose before-snapshot was not read takes none.
func (w *cacheWindow) close(ctx context.Context, pool *store.Pool, end time.Time) {
	w.end = end
	if w.err != nil {
		return
	}
	time.Sleep(time.Until(end.Add(flushWait)))
	w.after, w.err = snapshotBlocks(ctx, pool)
}

// cacheReadLine is one timed read's cache-read line: label names the read (its case, and its write
// and cut for held writes), and own is its own statements' shared_blks_hit and shared_blks_read
// summed from pg_stat_statements (ownBlocks), exact with zero pgstat flush lag.
func cacheReadLine(label string, own blocks) string {
	return fmt.Sprintf("cache-read %s own=%s", label, own)
}

// cacheWindowLine is a window's cache-window line: label names what it times (a read group, or a
// write and its phase), kind is its window ("group" or "write"); then how long the window was open
// (window_ms, from its before-snapshot to its after-snapshot) and how long after the end of what it
// times its after-snapshot was taken (wait_ms); the database's blocks; and each table and index
// cacheDeltaOf keeps, a table as table:<name>=heap:<blocks>,idx:<blocks>, its TOAST table's and
// TOAST index's added (,toast:<blocks>,toast_idx:<blocks>) where they moved, an index as
// index:<name>=<blocks>, each count as hit/read/share (blocks.String). A window a snapshot of which
// was not read says so in place of its counts.
func cacheWindowLine(label, kind string, window cacheWindow) string {
	line := "cache-window " + label + " window=" + kind
	switch {
	case window.err != nil:
		return fmt.Sprintf("%s unread: the buffer cache's counters could not be read, so the window shows nothing: %v", line, window.err)
	case window.before == nil || window.after == nil:
		return line + " unread: the window was not closed, so it shows nothing"
	}
	delta := cacheDeltaOf(*window.before, *window.after)
	var text strings.Builder
	fmt.Fprintf(&text, "%s window_ms=%d wait_ms=%d database=%s", line, window.after.at.Sub(window.before.at).Milliseconds(),
		window.after.at.Sub(window.end).Milliseconds(), delta.database)
	for _, table := range delta.tables {
		fmt.Fprintf(&text, " table:%s=heap:%s,idx:%s", table.name, table.heap, table.idx)
		if table.toast.moved() {
			fmt.Fprintf(&text, ",toast:%s", table.toast)
		}
		if table.toastIdx.moved() {
			fmt.Fprintf(&text, ",toast_idx:%s", table.toastIdx)
		}
	}
	for _, index := range delta.indexes {
		fmt.Fprintf(&text, " index:%s=%s", index.name, index.blocks)
	}
	return text.String()
}

// snapshotBlocks reads the buffer cache's counters: this database's blocks in pg_stat_database and
// each user table's and index's in pg_statio_user_tables and pg_statio_user_indexes, in one
// read-only transaction that reads the three from one snapshot of the statistics
// (stats_fetch_consistency = snapshot). A table with no index, no TOAST table or no TOAST index
// reads none for it.
func snapshotBlocks(ctx context.Context, pool *store.Pool) (*blockSnapshot, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin the read of the buffer cache's counters: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local stats_fetch_consistency = snapshot`); err != nil {
		return nil, fmt.Errorf("read the statistics from one snapshot: %w", err)
	}
	snapshot := &blockSnapshot{at: time.Now(), tables: map[int64]tableBlocks{}, indexes: map[int64]indexBlocks{}}
	if err := tx.QueryRow(ctx, `select blks_hit, blks_read from pg_stat_database where datname = current_database()`).
		Scan(&snapshot.database.hit, &snapshot.database.read); err != nil {
		return nil, fmt.Errorf("read pg_stat_database: %w", err)
	}
	rows, err := tx.Query(ctx, `
		select relid::bigint, case when schemaname = 'public' then relname else schemaname || '.' || relname end,
		       heap_blks_hit, heap_blks_read, coalesce(idx_blks_hit, 0), coalesce(idx_blks_read, 0),
		       coalesce(toast_blks_hit, 0), coalesce(toast_blks_read, 0), coalesce(tidx_blks_hit, 0), coalesce(tidx_blks_read, 0)
		from pg_statio_user_tables`)
	if err != nil {
		return nil, fmt.Errorf("read pg_statio_user_tables: %w", err)
	}
	var oid int64
	var table tableBlocks
	if _, err := pgx.ForEachRow(rows, []any{&oid, &table.name, &table.heap.hit, &table.heap.read, &table.idx.hit, &table.idx.read,
		&table.toast.hit, &table.toast.read, &table.toastIdx.hit, &table.toastIdx.read}, func() error {
		snapshot.tables[oid] = table
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read pg_statio_user_tables: %w", err)
	}
	rows, err = tx.Query(ctx, `
		select indexrelid::bigint, case when schemaname = 'public' then indexrelname else schemaname || '.' || indexrelname end,
		       idx_blks_hit, idx_blks_read
		from pg_statio_user_indexes`)
	if err != nil {
		return nil, fmt.Errorf("read pg_statio_user_indexes: %w", err)
	}
	var index indexBlocks
	if _, err := pgx.ForEachRow(rows, []any{&oid, &index.name, &index.hit, &index.read}, func() error {
		snapshot.indexes[oid] = index
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read pg_statio_user_indexes: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("end the read of the buffer cache's counters: %w", err)
	}
	return snapshot, nil
}

// cacheSettings is shared_buffers and effective_cache_size as the running Postgres reports them
// (current_setting), which each paint prints once (paint's cache-settings line), so a run's lines
// name the cache they were measured on.
func cacheSettings(ctx context.Context, pool *store.Pool) (sharedBuffers, effectiveCacheSize string, err error) {
	err = pool.QueryRow(ctx, `select current_setting('shared_buffers'), current_setting('effective_cache_size')`).Scan(&sharedBuffers, &effectiveCacheSize)
	return sharedBuffers, effectiveCacheSize, err
}

// setStatementLog turns Postgres's log of every statement, with its parameters, on or off.
func setStatementLog(ctx context.Context, pool *store.Pool, on bool) error {
	change := `alter system reset log_min_duration_statement`
	if on {
		change = `alter system set log_min_duration_statement = 0`
	}
	if _, err := pool.Exec(ctx, change); err != nil {
		return fmt.Errorf("set the statement log (the role must be a superuser): %w", err)
	}
	if _, err := pool.Exec(ctx, `select pg_reload_conf()`); err != nil {
		return fmt.Errorf("reload Postgres's configuration: %w", err)
	}
	return nil
}

// logged is one execution the statement log holds: when it ended, the backend that ran it (its
// pid), the transaction it ran in (vxid, its virtual transaction id, procNumber/localXid, which
// every statement of one transaction carries, with a local id of 0 once the transaction has ended),
// the transaction id that transaction holds (xid, 0 where it has taken none, as a read never does),
// its query id, its text and the literals of its parameters, in order.
type logged struct {
	at      time.Time
	pid     int64
	vxid    string
	xid     int64
	queryID int64
	text    string
	params  []string
}

// transaction is one transaction the statement log shows: the backend that ran it and the virtual
// transaction id each of its statements carries.
type transaction struct {
	pid  int64
	vxid string
}

// transactionOf is the transaction one ran in, and whether the log names one: a vxid whose local
// id is not 0. A statement outside a transaction block that the extended protocol runs is a
// transaction of its own; one the simple protocol runs is logged once its transaction has ended.
func transactionOf(one logged) (transaction, bool) {
	slash := strings.LastIndexByte(one.vxid, '/')
	if slash < 0 || one.vxid[slash+1:] == "" || one.vxid[slash+1:] == "0" {
		return transaction{}, false
	}
	return transaction{pid: one.pid, vxid: one.vxid}, true
}

// executed reads a duration line's statement: an extended-protocol execute or a simple query.
var executed = regexp.MustCompile(`(?s)^duration: [0-9.]+ ms  (?:execute [^:]*|statement): (.*)$`)

// fileSize is how long path is now, where a later read of what was appended starts.
func fileSize(path string) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// readStatementLog reads every execution the jsonlog file at path holds after offset.
func readStatementLog(path string, offset int64) ([]logged, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open the statement log: %w", err)
	}
	defer file.Close()
	if _, err := file.Seek(offset, 0); err != nil {
		return nil, err
	}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 64<<20)
	var all []logged
	for scanner.Scan() {
		var line struct {
			Timestamp string `json:"timestamp"`
			PID       int64  `json:"pid"`
			VXID      string `json:"vxid"`
			TxID      int64  `json:"txid"`
			Message   string `json:"message"`
			Detail    string `json:"detail"`
			QueryID   int64  `json:"query_id"`
		}
		if json.Unmarshal(scanner.Bytes(), &line) != nil || line.QueryID == 0 {
			continue
		}
		match := executed.FindStringSubmatch(line.Message)
		if match == nil {
			continue
		}
		at, err := time.Parse("2006-01-02 15:04:05.000 MST", line.Timestamp)
		if err != nil {
			continue
		}
		params, err := parseParameters(line.Detail)
		if err != nil {
			return nil, fmt.Errorf("read the parameters of query %d at %s: %w", line.QueryID, line.Timestamp, err)
		}
		all = append(all, logged{at: at.UTC(), pid: line.PID, vxid: line.VXID, xid: line.TxID, queryID: line.QueryID, text: match[1], params: params})
	}
	return all, scanner.Err()
}

// parseParameters reads a statement log's detail, `Parameters: $1 = '…', $2 = NULL`, into the
// parameters' literals in order, each as SQL writes it: quoted, or NULL.
func parseParameters(detail string) ([]string, error) {
	rest, found := strings.CutPrefix(detail, "Parameters: ")
	if !found {
		return nil, nil
	}
	var params []string
	for index := 1; rest != ""; index++ {
		head := "$" + strconv.Itoa(index) + " = "
		if !strings.HasPrefix(rest, head) {
			return nil, fmt.Errorf("parameter %d does not start %q", index, head)
		}
		rest = rest[len(head):]
		var literal string
		switch {
		case strings.HasPrefix(rest, "NULL"):
			literal, rest = "NULL", rest[len("NULL"):]
		case strings.HasPrefix(rest, "'"):
			end := 1
			for {
				next := strings.IndexByte(rest[end:], '\'')
				if next < 0 {
					return nil, fmt.Errorf("parameter %d has no closing quote", index)
				}
				end += next + 1
				if end < len(rest) && rest[end] == '\'' {
					end++
					continue
				}
				break
			}
			literal, rest = rest[:end], rest[end:]
		default:
			return nil, fmt.Errorf("parameter %d is neither quoted nor NULL", index)
		}
		params = append(params, literal)
		rest = strings.TrimPrefix(rest, ", ")
	}
	return params, nil
}

// explainer runs `explain (analyze, buffers)` on a connection of its own, in the simple protocol,
// so its prepared statements are its own and nothing else on the connection caches one.
type explainer struct {
	conn *pgx.Conn
}

func newExplainer(ctx context.Context, url string) (*explainer, error) {
	config, err := pgx.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	config.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("connect the explainer: %w", err)
	}
	return &explainer{conn: conn}, nil
}

// utility is a statement explain cannot run.
var utility = regexp.MustCompile(`(?i)^\s*(begin|commit|rollback|set|show|reset|savepoint|release|deallocate|discard|listen|unlisten|notify|prepare|execute|declare|fetch|close|lock|start|end)\b`)

// explain is the plan of text bound with params, as `explain (analyze, buffers)` answers it, and
// its execution time. It runs in a transaction it rolls back, so a write the statement makes is
// undone; text with parameters is prepared first and executed with their literals, which plans it
// as the server's own bound execution was planned.
func (e *explainer) explain(ctx context.Context, text string, params []string) (string, float64, error) {
	return e.explainAfter(ctx, nil, text, params)
}

// explainAfter is explain with first, where it is not nil, run before the statement in the same
// transaction: a change the rollback undoes, such as a dropped index.
func (e *explainer) explainAfter(ctx context.Context, first func(ctx context.Context, tx pgx.Tx) error, text string, params []string) (string, float64, error) {
	if utility.MatchString(text) {
		return "", 0, errUtility
	}
	tx, err := e.conn.Begin(ctx)
	if err != nil {
		return "", 0, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
		_, _ = e.conn.Exec(ctx, `deallocate all`)
	}()
	if first != nil {
		if err := first(ctx, tx); err != nil {
			return "", 0, err
		}
	}
	query := "explain (analyze, buffers) " + text
	if len(params) > 0 {
		if _, err := tx.Exec(ctx, "prepare evalbench_explained as "+text); err != nil {
			return "", 0, fmt.Errorf("prepare: %w", err)
		}
		query = "explain (analyze, buffers) execute evalbench_explained(" + strings.Join(params, ", ") + ")"
	}
	return e.planOf(ctx, tx, query)
}

// planOf runs an explain and reads its plan and execution time.
func (e *explainer) planOf(ctx context.Context, tx pgx.Tx, query string) (string, float64, error) {
	rows, err := tx.Query(ctx, query)
	if err != nil {
		return "", 0, err
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", 0, err
	}
	plan := strings.Join(lines, "\n")
	return plan, executionTime(plan), nil
}

// errUtility is explain's answer for a statement it cannot explain.
var errUtility = fmt.Errorf("a utility statement, which explain does not run")

// executionTimeLine matches a plan's `Execution Time` line, with its milliseconds.
var executionTimeLine = regexp.MustCompile(`Execution Time: ([0-9.]+) ms`)

// executionTime is a plan's `Execution Time`, in milliseconds.
func executionTime(plan string) float64 {
	match := executionTimeLine.FindStringSubmatch(plan)
	if match == nil {
		return -1
	}
	ms, _ := strconv.ParseFloat(match[1], 64)
	return ms
}

// scannedRelation matches each scan of a relation in a plan: the scan, the index it uses if any,
// and the relation's name.
var scannedRelation = regexp.MustCompile(`((?:Parallel )?(?:Seq Scan|Index Scan|Index Only Scan|Bitmap Heap Scan|Tid Scan|Tid Range Scan|Sample Scan))(?: Backward)?(?: using (\S+))? on (\S+)`)

// namedJobCondition matches a plan whose index condition names the jobs it reads (`name =
// ANY`): the run-jobs read that names the judged jobs in SQL.
var namedJobCondition = regexp.MustCompile(`Index Cond: .*\bname = ANY`)

// runJobsScanNode matches a text plan's line that is a scan of delivery_run_jobs, with the index
// it reads through, if any.
var runJobsScanNode = regexp.MustCompile(`^(?:->  )?((?:Parallel )?(?:Seq Scan|Index Scan|Index Only Scan|Bitmap Heap Scan|Tid Scan|Tid Range Scan|Sample Scan))(?: Backward)?(?: using (\S+))? on delivery_run_jobs\b`)

// bitmapIndexScanNode matches a text plan's line that is a bitmap index scan, with its index.
var bitmapIndexScanNode = regexp.MustCompile(`^->  Bitmap Index Scan on (\S+)`)

// jobNameCondition matches an index condition that names the jobs it reads: `name = ANY (…)` or
// one `name = '…'`.
var jobNameCondition = regexp.MustCompile(`\bname = (?:ANY \(|')`)

// failedJobsCondition matches an index condition that keeps a run's failed jobs alone.
var failedJobsCondition = regexp.MustCompile(`\bconclusion = 'failure'`)

// failedJobsPredicate is the predicate, as pg_get_expr writes it, of an index of
// delivery_run_jobs that holds the failed jobs alone (migration 20261126203311's
// delivery_run_jobs_failed). Postgres plans no condition its index's predicate implies, so a scan
// through such an index states no failure in its index condition, and the index says it.
const failedJobsPredicate = `(conclusion = 'failure'::text)`

// failureIndexes is the indexes of delivery_run_jobs whose predicate is failedJobsPredicate, from
// the catalog.
func failureIndexes(ctx context.Context, pool *store.Pool) (map[string]bool, error) {
	rows, err := pool.Query(ctx, `
		select c.relname from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = 'delivery_run_jobs'::regclass and pg_get_expr(i.indpred, i.indrelid) = $1
	`, failedJobsPredicate)
	if err != nil {
		return nil, fmt.Errorf("read the indexes of delivery_run_jobs' failed jobs: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the indexes of delivery_run_jobs' failed jobs: %w", err)
	}
	indexes := make(map[string]bool, len(names))
	for _, name := range names {
		indexes[name] = true
	}
	return indexes, nil
}

// jobScan is one scan of delivery_run_jobs in a plan, and how each index it reads through keys it:
// "name" where the index condition names the jobs, "failure" where the condition or the index's
// own predicate keeps the failed jobs alone, "none" otherwise. A scan through no index is "none".
type jobScan struct {
	node string
	keys []string
}

// runJobsScans is every scan of delivery_run_jobs in a text plan: an index scan judged by its own
// index condition and its index, a bitmap heap scan by each bitmap index scan under it. failed is
// failureIndexes.
func runJobsScans(plan string, failed map[string]bool) []jobScan {
	lines := strings.Split(plan, "\n")
	var scans []jobScan
	for i, line := range lines {
		match := runJobsScanNode.FindStringSubmatch(strings.TrimLeft(line, " "))
		if match == nil {
			continue
		}
		scan := jobScan{node: strings.TrimPrefix(match[0], "->  ")}
		switch {
		case strings.HasPrefix(match[1], "Bitmap Heap Scan"):
			for j := i + 1; j < nodeEnd(lines, i); j++ {
				if index := bitmapIndexScanNode.FindStringSubmatch(strings.TrimLeft(lines[j], " ")); index != nil {
					scan.keys = append(scan.keys, indexKey(ownIndexCond(lines, j), index[1], failed))
				}
			}
		case match[2] != "":
			scan.keys = []string{indexKey(ownIndexCond(lines, i), match[2], failed)}
		}
		if len(scan.keys) == 0 {
			scan.keys = []string{"none"}
		}
		scans = append(scans, scan)
	}
	return scans
}

// everyScanKeyed reports whether every index each of scans reads through keys it by the job's
// name or by its failure.
func everyScanKeyed(scans []jobScan) bool {
	for _, scan := range scans {
		if slices.Contains(scan.keys, "none") {
			return false
		}
	}
	return true
}

// indexKey is how one read of delivery_run_jobs through index under cond is keyed (jobScan).
func indexKey(cond, index string, failed map[string]bool) string {
	switch {
	case jobNameCondition.MatchString(cond):
		return "name"
	case failedJobsCondition.MatchString(cond) || failed[index]:
		return "failure"
	}
	return "none"
}

// nodeColumn is the column a text plan's node line's own text starts at, past its arrow: the
// node's properties and children are indented two columns past it.
func nodeColumn(line string) int {
	text := strings.TrimLeft(line, " ")
	column := len(line) - len(text)
	if strings.HasPrefix(text, "->  ") {
		column += len("->  ")
	}
	return column
}

// nodeEnd is the index of the first line past the node at line i's properties and children.
func nodeEnd(lines []string, i int) int {
	inner := nodeColumn(lines[i]) + 2
	end := i + 1
	for ; end < len(lines); end++ {
		text := strings.TrimLeft(lines[end], " ")
		if text != "" && len(lines[end])-len(text) < inner {
			break
		}
	}
	return end
}

// ownIndexCond is the index condition of the node at line i, a property line at the node's own
// indent rather than a child's, or empty where it has none.
func ownIndexCond(lines []string, i int) string {
	inner := nodeColumn(lines[i]) + 2
	for j := i + 1; j < nodeEnd(lines, i); j++ {
		text := strings.TrimLeft(lines[j], " ")
		if len(lines[j])-len(text) == inner && strings.HasPrefix(text, "Index Cond: ") {
			return text
		}
	}
	return ""
}

// relations is each relation a plan scans, with the scans of it.
func relations(plan string) map[string][]string {
	found := map[string][]string{}
	for _, match := range scannedRelation.FindAllStringSubmatch(plan, -1) {
		found[match[3]] = append(found[match[3]], strings.TrimSpace(match[1]+" "+match[2]))
	}
	return found
}

// seqScanned reports whether a plan reads table by a sequential scan.
func seqScanned(plan, table string) bool {
	for _, scan := range relations(plan)[table] {
		if strings.Contains(scan, "Seq Scan") {
			return true
		}
	}
	return false
}

// usesIndex reports whether a plan reads through index.
func usesIndex(plan, index string) bool {
	return strings.Contains(plan, "using "+index+" ") || strings.Contains(plan, "Bitmap Index Scan on "+index)
}

// readsOnlyThrough reports whether a text plan scans table and reads it through index alone: each
// scan of it an index scan or an index-only scan using index, or a bitmap heap scan every bitmap
// index scan under which is on index. A sequential scan of it, or a read of it through any other
// index beside index, is false, as is a plan that does not scan it.
func readsOnlyThrough(plan, table, index string) bool {
	lines := strings.Split(plan, "\n")
	scans := 0
	for i, line := range lines {
		match := scannedRelation.FindStringSubmatch(strings.TrimPrefix(strings.TrimLeft(line, " "), "->  "))
		if match == nil || match[3] != table {
			continue
		}
		scans++
		switch {
		case strings.HasPrefix(match[1], "Bitmap Heap Scan"):
			bitmaps := 0
			for j := i + 1; j < nodeEnd(lines, i); j++ {
				if bitmap := bitmapIndexScanNode.FindStringSubmatch(strings.TrimLeft(lines[j], " ")); bitmap != nil {
					if bitmap[1] != index {
						return false
					}
					bitmaps++
				}
			}
			if bitmaps == 0 {
				return false
			}
		case strings.HasPrefix(strings.TrimPrefix(match[1], "Parallel "), "Index") && match[2] == index:
		default:
			return false
		}
	}
	return scans > 0
}

// measuredNumbers matches a plan node's measured numbers: its cost, its actual time and rows, or
// its "never executed".
var measuredNumbers = regexp.MustCompile(`\s*\((?:cost|actual|never)[^)]*\)`)

// planShape is a plan's nodes and conditions with every measured number taken out, which two runs
// of one plan share: what "the same plan" compares.
func planShape(plan string) string {
	var shape []string
	for _, line := range strings.Split(plan, "\n") {
		trimmed := strings.TrimSpace(line)
		keep := strings.HasPrefix(trimmed, "->") || len(shape) == 0
		for _, condition := range []string{"Index Cond:", "Recheck Cond:", "Filter:", "Sort Key:", "Join Filter:", "Hash Cond:"} {
			keep = keep || strings.HasPrefix(trimmed, condition)
		}
		if keep && !strings.HasPrefix(trimmed, "Planning") && !strings.HasPrefix(trimmed, "Execution") {
			shape = append(shape, measuredNumbers.ReplaceAllString(line, ""))
		}
	}
	return strings.Join(shape, "\n")
}

// oneLine is a statement's text on one line, for a RESULT line.
func oneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}
