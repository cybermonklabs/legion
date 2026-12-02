// Package tablecensus logs the size of every table of Dispatch's database once each UTC day: one
// line for each table of each schema, then one line with the database's total.
//
// # What it is for
//
// The growth rules of dispatch://INFRA-7288 need one size of each table each day, read from one
// record. Nothing else keeps such a record: the pre-deploy migration census reads only the tables
// a pending migration touches, at a deploy, and `envoy-dispatch census --store --sizing` reads only
// the graph store's tables, when someone runs it. The census writes the record into the server's
// own log, which Cloud Logging keeps, so a table's growth is the difference of its lines on two
// days.
//
// # The loop
//
// RunOn ticks every hour (Interval) on a clock.Ticker, the first tick at its start, and hands each
// tick to duty.ExclusiveServing with the moment the tick was due and a period of exactly 24 hours
// (Period). duty places a tick in the period that starts a whole number of periods after the Unix
// epoch, which for 24 hours is the UTC midnight that begins the tick's UTC day, so every tick of
// one UTC day lies in that day's period. duty runs the pass only in the process that takes the
// lease (Lease), and only when duty_passes does not show the day served: the ticks of a second
// process, and those of a process restarted later the same day, find the day served and skip it.
// Period is handed as it is and never through duty.LeasePeriod, whose 24 hours less a tenth is
// 21.6 hours, a period that is no UTC day.
//
// The pass reports whether it served the day, which it does only once it has written its total
// line, and duty records the day only then. A pass whose list of tables or whose total read
// failed, or that shutdown cut short, leaves the day unserved, and the next tick, an hour later in
// whichever process takes the lease, logs the day's set. A tick every hour, rather than one a day,
// is what makes a failed pass good within the day. A table that a migration adds is in the next
// day's lines, since each pass lists the tables afresh.
//
// # The reads
//
// One statement lists the tables from pg_class: every relation of kind r, p and m in every schema,
// the system schemas included, with its live and dead rows from pg_stat_all_tables. A TOAST
// relation is no line of its own: its bytes are its table's toast_bytes. Each table's sizes are
// read after the list, one table to a transaction and by the table's oid: pg_total_relation_size,
// pg_relation_size (the main fork), pg_indexes_size, and pg_total_relation_size of its TOAST
// relation (0 where it has none). By its oid, a table dropped after the list answers NULL rather
// than an error, and its line says it is gone. The database's total is pg_database_size. No read
// touches a table's rows: the sizes are those of the table's files, and the rows are the
// statistics' counts. A pass reads about 240 tables.
//
// Each statement of the census waits at most a second for a lock (lock_timeout) and runs at most
// a minute (statement_timeout). Both are set with SET LOCAL in the short transaction that each
// read runs in, the list's and the total's included, so neither outlives that transaction on a
// pooled connection. A size read takes an ACCESS SHARE lock on its table, and queues behind a
// migration that holds the table's ACCESS EXCLUSIVE lock or waits for it. Postgres grants a
// table's locks in the order they were asked for, so a read left to wait keeps its place in that
// queue, the next migration's request waits behind it, and every statement on the table after
// that request waits behind both: a size read queued behind a migration's lock would hold every
// later statement on that table behind it. A table whose read fails, waits longer than its second,
// or is gone when its turn comes gets a line that names the table and the failure in place of its
// sizes, and the census goes on to the next table. The census writes no row of any table, other
// than the record of the day that its lease keeps (duty_passes).
//
// # The lines
//
// The lines are JSON lines on the *slog.Logger the caller hands in, which the server makes on
// stderr with slog.NewJSONHandler, as it makes the GitHub rate reading's. Each names the UTC day
// it serves (day, YYYY-MM-DD: the UTC date of the tick's due time, which is the day its period
// starts) and the pass that wrote it (pass, a UUID drawn for each pass).
//
//   - TableMsg, once for each table, at INFO: schema, table, total_bytes, heap_bytes, index_bytes,
//     toast_bytes, live_rows and dead_rows. A table whose read failed gets its line at WARN, with
//     error in place of those six: Postgres's message for a failed statement (a lock wait past its
//     second reads "canceling statement due to lock timeout (SQLSTATE 55P03)"), or a text that
//     starts "gone" for a table dropped after the list.
//   - TotalMsg, once the last table's line is written: database, total_bytes, and tables, the
//     number of table lines of the pass, its error lines included.
//   - FailedMsg, at ERROR, for a list or total read that failed: error, which names the read. The
//     pass then reports that it did not serve the day.
//
// A reader takes, for each day, the pass whose total line exists, and counts its table lines
// against its tables. Two passes of one day can both have written table lines - one whose total
// read failed, and the one that served the day an hour later - and only the second has a total
// line.
//
// # Reading one day's lines
//
// Cloud Logging's filter for one day's lines, one filter written on five lines:
//
//	resource.type="k8s_container"
//	AND resource.labels.namespace_name="dispatch"
//	AND resource.labels.container_name="envoy-dispatch"
//	AND jsonPayload.msg=("dispatch_table_size" OR "dispatch_database_size")
//	AND jsonPayload.day="<YYYY-MM-DD>"
//
// is read with
//
//	gcloud logging read '<filter>' --project=theorem-agent-infra --freshness=2d --format=json
//
// The filter was checked on 2026-12-02 against production's github_rate_reading lines: the
// server's container is envoy-dispatch, jsonPayload carries the JSON handler's fields, and the
// value list in parentheses parses. Over a process's stderr the same lines are
//
//	jq -cR 'fromjson?
//	  | select(.msg == "dispatch_table_size" or .msg == "dispatch_database_size")
//	  | select(.day == "<YYYY-MM-DD>")'
package tablecensus

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

const (
	// Lease is the name of the census's lease, and so of its record in duty_passes: lower case
	// and hyphenated, as every lease name is.
	Lease = "table-census"
	// Interval is the time between two ticks of the loop.
	Interval = time.Hour
	// Period is the span one pass serves: exactly one UTC day, so the period duty places a tick
	// in starts at the UTC midnight of the tick's day.
	Period = 24 * time.Hour
	// TableMsg is the message of a table's line.
	TableMsg = "dispatch_table_size"
	// TotalMsg is the message of the line with the database's total, the last line of a pass
	// that served its day.
	TotalMsg = "dispatch_database_size"
	// FailedMsg is the message of the line of a pass whose list or total read failed.
	FailedMsg = "dispatch_table_census_failed"
)

// lockTimeout is how long a statement of the census waits for a lock, and statementTimeout how
// long it runs (R2; the package documentation says why).
const (
	lockTimeout      = "1s"
	statementTimeout = "1min"
)

// gone is the error of the line of a table that was dropped after the list read named it.
const gone = "gone: the table was dropped after the census listed it"

// DB is what the census reads through: *store.Pool and *pgxpool.Pool satisfy it.
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// listTables is the list read: every table of every schema, in the order of their names, with
// the statistics' live and dead rows of each.
const listTables = `
select c.oid, n.nspname, c.relname, coalesce(s.n_live_tup, 0), coalesce(s.n_dead_tup, 0)
from pg_catalog.pg_class c
join pg_catalog.pg_namespace n on n.oid = c.relnamespace
left join pg_catalog.pg_stat_all_tables s on s.relid = c.oid
where c.relkind in ('r', 'p', 'm')
order by n.nspname, c.relname`

// readSizes reads the sizes of the table whose oid is $1: its total, its main fork, its indexes
// and its TOAST relation, each NULL but the TOAST relation's once the table is gone. The TOAST
// relation is read from the table's row as the read runs, since a rewrite gives a table a new one.
const readSizes = `
select pg_total_relation_size(t.oid), pg_relation_size(t.oid), pg_indexes_size(t.oid),
	coalesce(pg_total_relation_size(nullif(
		(select c.reltoastrelid from pg_catalog.pg_class c where c.oid = t.oid), 0::oid)), 0)
from (select $1::oid as oid) t`

// readTotal reads the database's name and its total size.
const readTotal = `select current_database(), pg_database_size(current_database())`

// table is one table the list read named, with the rows the statistics count in it.
type table struct {
	oid          uint32
	schema, name string
	live, dead   int64
}

// census is one process's census: what it reads through, the logger its lines go to, and the
// seams a test of this package sets in place of RunOn's production values.
type census struct {
	db  DB
	log *slog.Logger
	// lockTimeout is the lock_timeout each transaction of the census sets: "1s" (lockTimeout).
	lockTimeout string
	// afterList runs between the list read and the first table read; nil in production.
	afterList func(ctx context.Context)
	// listed is the tables a pass reads, given those the list read named: those, in production.
	listed func(tables []table) []table
	// reported is what a pass reports to duty, given whether it served its day: that, in
	// production.
	reported func(served bool) bool
}

// newCensus is the census RunOn runs: every seam at its production value.
func newCensus(db DB, log *slog.Logger) *census {
	return &census{
		db:          db,
		log:         log,
		lockTimeout: lockTimeout,
		listed:      func(tables []table) []table { return tables },
		reported:    func(served bool) bool { return served },
	}
}

// Run is RunOn on clock.Real().
func Run(ctx context.Context, db DB, leases duty.Leases, log *slog.Logger) {
	RunOn(ctx, clock.Real(), db, leases, log)
}

// RunOn runs the census until ctx ends: a tick every Interval on c, the first at once, each
// handed to duty.ExclusiveServing under Lease with its due time and Period, whose pass reads
// through db and writes its lines to log. duty's own lines, of a tick skipped or a pass that ran,
// go to the default logger. The lease's own statements are bounded on clock.Real() inside duty,
// so a test may move c by whole hours and days.
func RunOn(ctx context.Context, c clock.Clock, db DB, leases duty.Leases, log *slog.Logger) {
	newCensus(db, log).run(ctx, c, leases)
}

// run is the loop of clock.Ticker's documentation, whose work is one tick of the census.
func (c *census) run(ctx context.Context, clk clock.Clock, leases duty.Leases) {
	ticks := clock.NewTicker(clk, Interval, true)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case due := <-ticks.C():
			if ctx.Err() != nil {
				return
			}
			ticks.Took()
			c.tick(ctx, leases, due)
			ticks.Next()
		}
	}
}

// tick runs the pass of the tick due at due, through the lease and the record of the day, and
// reports whether it ran and served its day.
func (c *census) tick(ctx context.Context, leases duty.Leases, due time.Time) bool {
	return duty.ExclusiveServing(ctx, nil, leases, Lease, due, Period, func(ctx context.Context) bool {
		return c.reported(c.pass(ctx, due))
	})
}

// pass logs a line for each table the list read names and then the total line, and reports
// whether it served the day of due, which it did once the total line is written. A pass that
// shutdown cuts short writes no line after the cut.
func (c *census) pass(ctx context.Context, due time.Time) bool {
	log := c.log.With("day", due.UTC().Format(time.DateOnly), "pass", uuid.NewString())
	bounds := "set local lock_timeout = '" + c.lockTimeout + "'; " +
		"set local statement_timeout = '" + statementTimeout + "'"
	tables, err := c.list(ctx, bounds)
	if err != nil {
		c.failed(ctx, log, "list the tables", err)
		return false
	}
	tables = c.listed(tables)
	if c.afterList != nil {
		c.afterList(ctx)
	}
	for _, table := range tables {
		if ctx.Err() != nil {
			return false
		}
		c.logTable(ctx, log, bounds, table)
	}
	var database string
	var total int64
	err = c.bounded(ctx, bounds, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, readTotal).Scan(&database, &total)
	})
	if err != nil {
		c.failed(ctx, log, "read the database's total", err)
		return false
	}
	log.LogAttrs(ctx, slog.LevelInfo, TotalMsg, slog.String("database", database),
		slog.Int64("total_bytes", total), slog.Int("tables", len(tables)))
	return true
}

// list is the list read's tables.
func (c *census) list(ctx context.Context, bounds string) ([]table, error) {
	var tables []table
	err := c.bounded(ctx, bounds, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, listTables)
		if err != nil {
			return err
		}
		tables, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (table, error) {
			var listed table
			err := row.Scan(&listed.oid, &listed.schema, &listed.name, &listed.live, &listed.dead)
			return listed, err
		})
		return err
	})
	return tables, err
}

// logTable reads one table's sizes and logs its line: the sizes and the rows the list read
// counted, or what made the read fail. A read that shutdown cut short logs nothing.
func (c *census) logTable(ctx context.Context, log *slog.Logger, bounds string, listed table) {
	var total, heap, index *int64
	var toast int64
	err := c.bounded(ctx, bounds, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, readSizes, listed.oid).Scan(&total, &heap, &index, &toast)
	})
	switch {
	case ctx.Err() != nil:
	case err != nil:
		log.LogAttrs(ctx, slog.LevelWarn, TableMsg, slog.String("schema", listed.schema),
			slog.String("table", listed.name), slog.String("error", err.Error()))
	case total == nil || heap == nil || index == nil:
		log.LogAttrs(ctx, slog.LevelWarn, TableMsg, slog.String("schema", listed.schema),
			slog.String("table", listed.name), slog.String("error", gone))
	default:
		log.LogAttrs(ctx, slog.LevelInfo, TableMsg, slog.String("schema", listed.schema),
			slog.String("table", listed.name), slog.Int64("total_bytes", *total),
			slog.Int64("heap_bytes", *heap), slog.Int64("index_bytes", *index),
			slog.Int64("toast_bytes", toast), slog.Int64("live_rows", listed.live),
			slog.Int64("dead_rows", listed.dead))
	}
}

// failed logs the line of a pass whose read failed, naming what it was reading, unless shutdown
// ended the read: duty says that a pass was cut short.
func (c *census) failed(ctx context.Context, log *slog.Logger, reading string, err error) {
	if ctx.Err() != nil {
		return
	}
	log.LogAttrs(ctx, slog.LevelError, FailedMsg, slog.String("error", reading+": "+err.Error()))
}

// bounded runs read in a transaction of its own, whose statements set bounds first - the
// census's lock_timeout and statement_timeout, as SET LOCAL - and commits it.
func (c *census) bounded(ctx context.Context, bounds string, read func(tx pgx.Tx) error) error {
	tx, err := c.db.Begin(ctx)
	if err != nil {
		return err
	}
	// After a commit the rollback does nothing. After a statement that failed it ends the
	// aborted transaction, so the connection goes back to its pool ready for the next read.
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, bounds); err != nil {
		return err
	}
	if err := read(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
