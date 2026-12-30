package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

const pgStatementsExtension = "pg_stat_statements"

const pgLockInterval = 2 * time.Second

const pgTopStatements = 50

const (
	pgStatementTextMax = 2000
	pgLockQueryTextMax = 200
)

const pgReadTimeout = 30 * time.Second

const pgLockReadTimeout = 10 * time.Second

type pgLockWaitGroup struct {
	LockType     string    `json:"lock_type"`
	Target       string    `json:"target"`
	Mode         string    `json:"mode"`
	WaiterQuery  string    `json:"waiter_query"`
	BlockerQuery string    `json:"blocker_query"`
	Observations int       `json:"observations"`
	FirstSeen    time.Time `json:"first_seen"`
	LastSeen     time.Time `json:"last_seen"`
	SeenForS     float64   `json:"seen_for_s"`
	WaitMsMax    *float64  `json:"wait_ms_max"`
	WaitMsMean   *float64  `json:"wait_ms_mean"`
}

type pgStatementsOut struct {
	Database           string               `json:"database"`
	ServerVersion      string               `json:"server_version"`
	Extension          string               `json:"extension"`
	ExtensionVersion   string               `json:"extension_version"`
	StartedAt          time.Time            `json:"started_at"`
	EndedAt            time.Time            `json:"ended_at"`
	WindowS            float64              `json:"window_s"`
	Statements         []rankedStatement    `json:"statements"`
	StatementsPartial  bool                 `json:"statements_partial"`
	StatementsStart    []pgStatementReading `json:"statements_start"`
	StatementsEnd      []pgStatementReading `json:"statements_end"`
	LockSamples        int                  `json:"lock_samples"`
	LockSampleFailures int                  `json:"lock_sample_failures"`
	LockIntervalS      float64              `json:"lock_interval_s"`
	LockWaitSource     string               `json:"lock_wait_source"`
	LockWaits          []pgLockWaitGroup    `json:"lock_waits"`
	WALFsync           walFsyncReading      `json:"wal_fsync"`

	IOTimed                bool              `json:"io_timed"`
	ParallelWorkersCounted bool              `json:"parallel_workers_counted"`
	LockMsByQueryID        map[int64]float64 `json:"lock_ms_by_queryid"`
}

type pgSizeOut struct {
	Database   string     `json:"database"`
	StartAt    time.Time  `json:"start_at"`
	StartBytes int64      `json:"start_bytes"`
	EndAt      *time.Time `json:"end_at"`
	EndBytes   *int64     `json:"end_bytes"`
}

type pgLockObservation struct {
	LockType     string
	Mode         string
	Target       string
	WaiterQuery  string
	BlockerQuery string
	WaitMs       *float64
	QueryID      int64
}

type pgLockSample struct {
	At    time.Time
	Waits []pgLockObservation
}

type pgStatsDB interface {
	database(ctx context.Context) (string, error)
	serverVersion(ctx context.Context) (string, error)
	extensionVersion(ctx context.Context, name string) (string, error)
	relationColumns(ctx context.Context, relation string) ([]string, error)
	windowStatements(ctx context.Context) ([]pgStatementReading, error)
	statementTimings(ctx context.Context) (ioTimed, workersCounted bool, err error)
	statementsDealloc(ctx context.Context) (int64, error)
	lockWaits(ctx context.Context, waitstart bool) ([]pgLockObservation, error)
	databaseSize(ctx context.Context) (int64, error)
	walFsyncs(ctx context.Context) (walFsyncCounters, error)
	close()
}

var openPGStats = func(ctx context.Context, url string) (pgStatsDB, error) {
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return nil, err
	}
	return &pgxStatsDB{conn: conn}, nil
}

var pgStatementsWindowStart = metaWindowStart

type pgxStatsDB struct{ conn *pgx.Conn }

func (d *pgxStatsDB) close() { d.conn.Close(context.Background()) }

func (d *pgxStatsDB) database(ctx context.Context) (string, error) {
	var name string
	err := d.conn.QueryRow(ctx, `select current_database()`).Scan(&name)
	return name, err
}

func (d *pgxStatsDB) serverVersion(ctx context.Context) (string, error) {
	var v string
	err := d.conn.QueryRow(ctx, `select current_setting('server_version')`).Scan(&v)
	return v, err
}

func (d *pgxStatsDB) extensionVersion(ctx context.Context, name string) (string, error) {
	var v string
	err := d.conn.QueryRow(ctx, `select extversion from pg_catalog.pg_extension where extname = $1`, name).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (d *pgxStatsDB) relationColumns(ctx context.Context, relation string) ([]string, error) {
	rows, err := d.conn.Query(ctx, `select a.attname from pg_catalog.pg_attribute a
where a.attrelid = $1::regclass and a.attnum > 0 and not a.attisdropped
order by a.attnum`, relation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		cols = append(cols, c)
	}
	return cols, rows.Err()
}

func (d *pgxStatsDB) windowStatements(ctx context.Context) ([]pgStatementReading, error) {
	columns, err := d.relationColumns(ctx, pgStatementsExtension)
	if err != nil {
		return nil, err
	}
	rows, err := d.conn.Query(ctx, pgStatementsWindowQuery(columns))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pgStatementReading
	for rows.Next() {
		var r pgStatementReading
		if err := rows.Scan(&r.QueryID, &r.Calls, &r.TotalExecTime, &r.Rows, &r.SharedBlksRead, &r.SharedBlksHit, &r.IOTime, &r.ParallelWorkers, &r.Query); err != nil {
			return nil, err
		}
		out = append(out, r.classified())
	}
	return out, rows.Err()
}

func (d *pgxStatsDB) statementTimings(ctx context.Context) (ioTimed, workersCounted bool, err error) {
	columns, err := d.relationColumns(ctx, pgStatementsExtension)
	if err != nil {
		return false, false, err
	}
	err = d.conn.QueryRow(ctx, `select current_setting('track_io_timing') = 'on'`).Scan(&ioTimed)
	return ioTimed, slices.Contains(columns, pgParallelWorkersColumn), err
}

func (d *pgxStatsDB) statementsDealloc(ctx context.Context) (int64, error) {
	var dealloc int64
	err := d.conn.QueryRow(ctx, `select dealloc from pg_stat_statements_info`).Scan(&dealloc)
	return dealloc, err
}

func (d *pgxStatsDB) lockWaits(ctx context.Context, waitstart bool) ([]pgLockObservation, error) {
	rows, err := d.conn.Query(ctx, pgLockWaitsQuery(waitstart), commitOrderLockClassID, commitOrderLockObjID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pgLockObservation
	for rows.Next() {
		var o pgLockObservation
		if err := rows.Scan(&o.LockType, &o.Mode, &o.Target, &o.WaiterQuery, &o.BlockerQuery, &o.WaitMs, &o.QueryID); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (d *pgxStatsDB) databaseSize(ctx context.Context) (int64, error) {
	var size int64
	err := d.conn.QueryRow(ctx, `select pg_catalog.pg_database_size(current_database())`).Scan(&size)
	return size, err
}

func pgLockWaitsQuery(waitstart bool) string {
	wait, queryID := "null::float8", "0::bigint"
	if waitstart {
		queryID = "coalesce(a.query_id, 0)"
		wait = "case when w.waitstart is null then null else extract(epoch from (clock_timestamp() - w.waitstart)) * 1000 end"
	}
	cols := ""
	if waitstart {
		cols = ", waitstart"
	}
	return fmt.Sprintf(`with l as materialized (
  select locktype, mode, pid, granted, database, relation, page, tuple, virtualxid, transactionid,
         classid, objid, objsubid%s
  from pg_locks
),
w as (
  select l.*,
    (select h.pid from l h
     where h.granted and h.pid is distinct from l.pid and h.locktype = l.locktype
       and h.database is not distinct from l.database and h.relation is not distinct from l.relation
       and h.page is not distinct from l.page and h.tuple is not distinct from l.tuple
       and h.virtualxid is not distinct from l.virtualxid
       and h.transactionid is not distinct from l.transactionid
       and h.classid is not distinct from l.classid and h.objid is not distinct from l.objid
       and h.objsubid is not distinct from l.objsubid
     order by h.pid limit 1) as blocker
  from l
  where not l.granted
)
select w.locktype, w.mode,
  case
    when w.locktype = 'advisory' and w.classid = $1 and w.objid = $2 then 'commit_order_lock'
    when w.locktype = 'advisory' then w.classid::text || ':' || w.objid::text
    when w.locktype = 'object' and w.classid = 'pg_database'::regclass and w.objid = 0 then 'notify_commit_lock'
    when w.locktype in ('relation', 'tuple') and w.database in (0, (select oid from pg_database where datname = current_database())) then w.relation::regclass::text
    when w.locktype = 'transactionid' then 'row_wait'
    else concat_ws(':', w.database, w.relation, w.page, w.tuple, w.virtualxid, w.transactionid, w.classid, w.objid, w.objsubid)
  end,
  coalesce(left(regexp_replace(a.query, '\s+', ' ', 'g'), %d), ''),
  coalesce(left(regexp_replace(b.query, '\s+', ' ', 'g'), %d), ''),
  %s,
  %s
from w
left join pg_stat_activity a on a.pid = w.pid
left join pg_stat_activity b on b.pid = w.blocker`, cols, pgLockQueryTextMax, pgLockQueryTextMax, wait, queryID)
}

func summarizePGLockWaits(samples []pgLockSample, interval time.Duration) []pgLockWaitGroup {
	type key struct{ lockType, target, mode, waiter, blocker string }
	index := map[key]int{}
	groups := make([]pgLockWaitGroup, 0, 8)
	sums := map[int]float64{}
	counts := map[int]int{}
	for _, s := range samples {
		for _, w := range s.Waits {
			k := key{w.LockType, w.Target, w.Mode, w.WaiterQuery, w.BlockerQuery}
			i, ok := index[k]
			if !ok {
				i = len(groups)
				index[k] = i
				groups = append(groups, pgLockWaitGroup{
					LockType: w.LockType, Target: w.Target, Mode: w.Mode,
					WaiterQuery: w.WaiterQuery, BlockerQuery: w.BlockerQuery,
					FirstSeen: s.At,
				})
			}
			g := &groups[i]
			g.Observations++
			g.LastSeen = s.At
			if w.WaitMs != nil {
				sums[i] += *w.WaitMs
				counts[i]++
				if g.WaitMsMax == nil || *w.WaitMs > *g.WaitMsMax {
					g.WaitMsMax = new(*w.WaitMs)
				}
			}
		}
	}
	for i := range groups {
		g := &groups[i]
		g.SeenForS = g.LastSeen.Sub(g.FirstSeen).Seconds() + interval.Seconds()
		if n := counts[i]; n > 0 {
			g.WaitMsMean = new(sums[i] / float64(n))
		}
	}
	sort.SliceStable(groups, func(a, b int) bool {
		x, y := groups[a], groups[b]
		xw, yw := 0.0, 0.0
		if x.WaitMsMax != nil {
			xw = *x.WaitMsMax
		}
		if y.WaitMsMax != nil {
			yw = *y.WaitMsMax
		}
		if xw != yw {
			return xw > yw
		}
		if x.Observations != y.Observations {
			return x.Observations > y.Observations
		}
		return x.Target < y.Target
	})
	return groups
}

func lockMsByQueryID(samples []pgLockSample, interval time.Duration) map[int64]float64 {
	out := map[int64]float64{}
	for _, s := range samples {
		for _, w := range s.Waits {
			if w.QueryID != 0 {
				out[w.QueryID] += float64(interval) / float64(time.Millisecond)
			}
		}
	}
	return out
}

type pgStatementsOptions struct {
	top         int
	interval    time.Duration
	window      time.Duration
	windowStart func() (time.Time, bool)
	walEvery    time.Duration
	readings    *dbReadingsRun
	lg          *log.Logger
}

func collectPGStatements(ctx context.Context, db pgStatsDB, opt pgStatementsOptions) (pgStatementsOut, error) {
	out := pgStatementsOut{
		Extension:     pgStatementsExtension,
		LockIntervalS: opt.interval.Seconds(),
		Statements:    []rankedStatement{},
		LockWaits:     []pgLockWaitGroup{},
	}
	setup, cancel := context.WithTimeout(ctx, pgReadTimeout)
	defer cancel()
	var err error
	if out.Database, err = db.database(setup); err != nil {
		return out, err
	}
	if out.ServerVersion, err = db.serverVersion(setup); err != nil {
		return out, err
	}
	if out.ExtensionVersion, err = db.extensionVersion(setup, pgStatementsExtension); err != nil {
		return out, err
	}
	if out.ExtensionVersion == "" {
		return out, fmt.Errorf("the database %s has no %s extension, so this step has no statements to record: the instance carries it as the database flags %s.track and %s.max, but a database it was never created in holds no view, and a database made from a template holds only what that template holds; run `create extension if not exists %s` in %s (and in the template the step's database is made from) before the step",
			out.Database, pgStatementsExtension, pgStatementsExtension, pgStatementsExtension, pgStatementsExtension, out.Database)
	}
	lockCols, err := db.relationColumns(setup, "pg_locks")
	if err != nil {
		return out, err
	}
	waitstart := slices.Contains(lockCols, "waitstart")
	out.LockWaitSource = "the samples' count and span"
	if waitstart {
		out.LockWaitSource = "pg_locks.waitstart"
	}
	if out.IOTimed, out.ParallelWorkersCounted, err = db.statementTimings(setup); err != nil {
		return out, err
	}
	cancel()

	if err := untilWindowStart(ctx, opt.windowStart, opt.interval); err != nil {
		return out, err
	}
	out.StartedAt = time.Now().UTC()
	startReadings := opt.readings.begin(dbReadingEdgeStart, out.StartedAt)
	defer startReadings()
	wal := newWALFsyncSampler(opt.walEvery, opt.lg)
	wal.read(db, out.StartedAt)
	edge, edgeCancel := context.WithTimeout(ctx, pgReadTimeout)
	defer edgeCancel()
	startStatements, err := db.windowStatements(edge)
	if err != nil {
		return out, err
	}
	startDealloc, err := db.statementsDealloc(edge)
	if err != nil {
		return out, err
	}

	start := time.Now()
	until := start.Add(365 * 24 * time.Hour)
	if opt.window > 0 {
		until = start.Add(opt.window)
	}
	samples := make([]pgLockSample, 0, 1024)
	out.LockSampleFailures = poll(ctx, start, until, opt.interval, "pg-statements lock waits", opt.lg, func(context.Context) error {
		if now := time.Now(); wal.due(now) {
			wal.read(db, now)
		}
		read, cancel := context.WithTimeout(context.Background(), pgLockReadTimeout)
		defer cancel()
		waits, err := db.lockWaits(read, waitstart)
		if err != nil {
			return err
		}
		samples = append(samples, pgLockSample{At: time.Now().UTC(), Waits: waits})
		return nil
	})
	out.LockSamples = len(samples)
	out.LockWaits = append(out.LockWaits, summarizePGLockWaits(samples, opt.interval)...)
	out.LockMsByQueryID = lockMsByQueryID(samples, opt.interval)
	out.WALFsync = wal.reading()

	startReadings()
	endReadings := opt.readings.begin(dbReadingEdgeEnd, time.Now().UTC())
	defer endReadings()
	end, endCancel := context.WithTimeout(context.Background(), pgReadTimeout)
	defer endCancel()
	endStatements, err := db.windowStatements(end)
	if err != nil {
		return out, err
	}
	endDealloc, err := db.statementsDealloc(end)
	if err != nil {
		return out, err
	}
	ranked, partial := topStatementsByIncrease(startStatements, endStatements, endDealloc > startDealloc, opt.top)
	out.Statements = append(out.Statements, ranked...)
	out.StatementsPartial = partial
	out.StatementsStart, out.StatementsEnd = startStatements, endStatements
	out.EndedAt = time.Now().UTC()
	out.WindowS = out.EndedAt.Sub(out.StartedAt).Seconds()
	return out, nil
}

func untilWindowStart(ctx context.Context, windowStart func() (time.Time, bool), interval time.Duration) error {
	for {
		if ws, known := windowStart(); known {
			select {
			case <-ctx.Done():
				return fmt.Errorf("the step ended before the window's start at %s, so no start edge was read", ws.UTC().Format(time.RFC3339))
			case <-time.After(time.Until(ws)):
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return errors.New("the step ended before the run named its window's start in its meta.json, so no start edge was read")
		case <-time.After(interval):
		}
	}
}

func runPGStatements(args []string) error {
	fs := newCommandFlagSet("pg-statements", "", "")
	step := fs.String("step", "", "the step directory the file is written in (required)")
	out := fs.String("out", "", "where the JSON is written (default <step>/"+pgStatementsFileName+")")
	top := fs.Int("top", pgTopStatements, "how many statements to keep, ranked by the increase of their total execution time")
	interval := fs.Duration("interval", pgLockInterval, "how often pg_locks is read for the step's lock waits")
	window := fs.Duration("window", 0, "how long to sample before writing the file; 0 samples until SIGTERM or SIGINT")
	meta := fs.String("meta", "", "the run's meta.json, whose window_start loadgen run writes before its window opens: the start edge is read at that time, so the warm-up's statements are out (without it, at once: for a harness whose run writes its meta.json on another machine)")
	var pg, pgFile string
	var pgGiven argvFlag
	pgGiven.register(fs, "pg", &pg, pgValueRefusal, "direct Postgres URL of the step's database, with no password in it (required, or -pg-file)")
	fs.StringVar(&pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen pg-statements -step <step dir> (-pg <postgres url> | -pg-file <path>) [-meta <step>/meta.json] [-top <n>] [-interval <duration>] [-window <duration>] [-reading NAME:EDGES:LIMIT=FILE]...")
		_, _ = fmt.Fprintln(fs.Output(), "Reads every row of "+pgStatementsExtension+" at the window's start (-meta's window_start), samples the lock waits of")
		_, _ = fmt.Fprintln(fs.Output(), "pg_locks and, each minute from the window's start, the WAL's fsyncs in pg_stat_io, and on SIGTERM reads every row")
		_, _ = fmt.Fprintln(fs.Output(), "again and writes the ranked increases, those waits and the fsyncs of each minute as "+pgStatementsFileName+".")
		_, _ = fmt.Fprintln(fs.Output(), "Each -reading runs its statement at its edges, as the rows are read there, on a connection of its own to the")
		_, _ = fmt.Fprintln(fs.Output(), "same database, in a read-only transaction under a statement_timeout of LIMIT, and writes "+dbReadingsFileName+" beside")
		_, _ = fmt.Fprintln(fs.Output(), pgStatementsFileName+"; a statement of more than three parameters is refused before the window.")
		_, _ = fmt.Fprintln(fs.Output(), `
pg-statements.json fields:
  database, server_version, extension, extension_version, started_at, ended_at,
  window_s, statements, statements_partial, lock_samples, lock_sample_failures,
  lock_interval_s, lock_wait_source, lock_waits, wal_fsync, io_timed
  (track_io_timing), parallel_workers_counted (PostgreSQL 18) and
  lock_ms_by_queryid (the samples in which a statement waited for a lock, each
  counted as one interval).
  Each statements entry has queryid, query, calls_increase, total_exec_time_increase,
  rows_increase, shared_blks_read_increase and shared_blks_hit_increase.
  Each lock_waits entry has lock_type, target, mode, waiter_query, blocker_query,
  observations, first_seen, last_seen, seen_for_s, wait_ms_max and wait_ms_mean.
  wal_fsync has source, minutes, failures (the reads that failed) and reason (why
  it read no minute: a server before PostgreSQL 18, or track_wal_io_timing off).
  Each minutes entry, from one read to the next a minute later, has from, to,
  fsyncs, fsync_time_ms and mean_ms (null for a minute of no fsync). A minute
  with a failed read at either end, or that spans more than a minute and a half,
  is left out.

db-readings.json fields:
  window_start, window_end, start_xmax (pg_current_snapshot()'s xmax at the start
  edge), start_xmax_error and readings. Each readings entry has name, edges, limit,
  sha256 (of the statement's file) and results, one an edge it reached, each with
  edge, at, duration_ms, state, sqlstate, reason, columns, rows (each a JSON array
  of the row's values; at most 1000 rows and 256 KiB) and truncated. state is ok;
  not_run where Postgres answers 42P01 or 42703 (the build lacks the table or the
  column); timed_out (57014, past LIMIT); or failed, with the SQLSTATE and message
  (25006: the statement writes).`)
		fs.PrintDefaults()
	}
	var readings dbReadingFlags
	fs.Var(&readings, "reading", "NAME:EDGES:LIMIT=FILE, repeatable: the read-only statement in FILE (at most 64 KiB), run at EDGES (start, end or start,end) under a statement_timeout of LIMIT (a Go duration, at most 2m) and kept in "+dbReadingsFileName+" as NAME (a-z, 0-9 and '-', each its own); it takes "+dbReadingParamsText)
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if err := readCredentials(credentialFile{"-pg", "-pg-file", pgFile, &pg}); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *step == "":
		return errors.New("-step is required: the step directory the file is written in")
	case pg == "":
		return errors.New("-pg or -pg-file is required: the step's database")
	case *top <= 0:
		return fmt.Errorf("-top must be above 0, not %d", *top)
	case *interval <= 0:
		return fmt.Errorf("-interval must be above 0, not %s", *interval)
	case *window < 0:
		return fmt.Errorf("-window must not be below 0, not %s", *window)
	}
	if _, ok := parsePG(pg); !ok {
		return fmt.Errorf("-pg %s is not a Postgres URL", redactPG(pg))
	}
	if *out == "" {
		*out = filepath.Join(*step, pgStatementsFileName)
	}
	lg := newLogger("pg-statements")

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	connect, cancel := context.WithTimeout(ctx, pgReadTimeout)
	defer cancel()
	var readingsRun *dbReadingsRun
	if len(readings) > 0 {
		conn, err := pgx.Connect(connect, pg)
		if err != nil {
			return fmt.Errorf("-reading: connecting to %s: %w", redactPG(pg), err)
		}
		defer conn.Close(context.Background())
		readingsRun = newDBReadingsRun(conn, readings)
		if err := readingsRun.check(connect); err != nil {
			return err
		}
	}
	db, err := openPGStats(connect, pg)
	if err != nil {
		return err
	}
	defer db.close()

	windowStart := func() (time.Time, bool) { return time.Time{}, true }
	if *meta != "" {
		windowStart = pgStatementsWindowStart(*meta)
	}
	f, err := collectPGStatements(ctx, db, pgStatementsOptions{top: *top, interval: *interval, window: *window, windowStart: windowStart, walEvery: walFsyncEvery, readings: readingsRun, lg: lg})
	readingsOut := filepath.Join(filepath.Dir(*out), dbReadingsFileName)
	if err := errors.Join(err, readingsRun.write(readingsOut)); err != nil {
		return err
	}
	if readingsRun != nil {
		lg.Printf("wrote %s: %d readings", readingsOut, len(readings))
	}
	if err := writeIndentedJSON(*out, f); err != nil {
		return err
	}
	lg.Printf("wrote %s: %d statements and %d lock waits of %s over %.0f s, from %d samples (%d failed); %d minutes of WAL fsyncs (%d reads failed)",
		*out, len(f.Statements), len(f.LockWaits), f.Database, f.WindowS, f.LockSamples, f.LockSampleFailures, len(f.WALFsync.Minutes), f.WALFsync.Failures)
	return nil
}

const (
	pgSizePhaseStart = "start"
	pgSizePhaseEnd   = "end"
)

func runPGSize(args []string) error {
	fs := newCommandFlagSet("pg-size", "", "")
	step := fs.String("step", "", "the step directory the file is written in (required)")
	out := fs.String("out", "", "where the JSON is written (default <step>/"+pgSizeFileName+")")
	phase := fs.String("phase", "", "start, before the load, or end, after it (required)")
	var pg, pgFile string
	var pgGiven argvFlag
	pgGiven.register(fs, "pg", &pg, pgValueRefusal, "direct Postgres URL of the step's database, with no password in it (required, or -pg-file)")
	fs.StringVar(&pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen pg-size -step <step dir> -phase start|end (-pg <postgres url> | -pg-file <path>)")
		_, _ = fmt.Fprintln(fs.Output(), "Writes "+pgSizeFileName+" with database, start_at, start_bytes, end_at and end_bytes.")
		_, _ = fmt.Fprintln(fs.Output(), "-phase start writes the start values. end_at and end_bytes are null until -phase end writes them.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if err := readCredentials(credentialFile{"-pg", "-pg-file", pgFile, &pg}); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *step == "":
		return errors.New("-step is required: the step directory the file is written in")
	case *phase != pgSizePhaseStart && *phase != pgSizePhaseEnd:
		return fmt.Errorf("-phase is %q; it is %s, before the load, or %s, after it", *phase, pgSizePhaseStart, pgSizePhaseEnd)
	case pg == "":
		return errors.New("-pg or -pg-file is required: the step's database")
	}
	if _, ok := parsePG(pg); !ok {
		return fmt.Errorf("-pg %s is not a Postgres URL", redactPG(pg))
	}
	if *out == "" {
		*out = filepath.Join(*step, pgSizeFileName)
	}
	ctx, cancel := context.WithTimeout(context.Background(), pgReadTimeout)
	defer cancel()
	db, err := openPGStats(ctx, pg)
	if err != nil {
		return err
	}
	defer db.close()
	name, err := db.database(ctx)
	if err != nil {
		return err
	}
	size, err := db.databaseSize(ctx)
	if err != nil {
		return err
	}
	f, err := pgSizeRecord(*out, *phase, name, size, time.Now().UTC())
	if err != nil {
		return err
	}
	if err := writeIndentedJSON(*out, f); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "loadgen pg-size: wrote %s: %s of %s is %d bytes (%.0f MiB)\n",
		*out, *phase, name, size, mib(float64(size)))
	return nil
}

func pgSizeRecord(path, phase, database string, size int64, at time.Time) (pgSizeOut, error) {
	if phase == pgSizePhaseStart {
		return pgSizeOut{Database: database, StartAt: at, StartBytes: size}, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return pgSizeOut{}, fmt.Errorf("-phase %s has no %s to add the end size to: %w; the step runs -phase %s before the load",
			pgSizePhaseEnd, path, err, pgSizePhaseStart)
	}
	var f pgSizeOut
	if err := json.Unmarshal(b, &f); err != nil {
		return pgSizeOut{}, fmt.Errorf("%s is not a size record: %w", path, err)
	}
	if f.StartBytes <= 0 {
		return pgSizeOut{}, fmt.Errorf("%s holds no start size, so this step has no size at its start to compare the end with", path)
	}
	f.EndAt, f.EndBytes = new(at), new(size)
	return f, nil
}

type pgStatementReading struct {
	QueryID        int64   `json:"queryid"`
	Calls          int64   `json:"calls"`
	TotalExecTime  float64 `json:"total_exec_time"`
	Rows           int64   `json:"rows"`
	SharedBlksRead int64   `json:"shared_blks_read"`
	SharedBlksHit  int64   `json:"shared_blks_hit"`
	Query          string  `json:"query"`

	IOTime          float64 `json:"io_time"`
	ParallelWorkers int64   `json:"parallel_workers"`
	SearchKind      string  `json:"search_kind,omitempty"`
}

func (r pgStatementReading) classified() pgStatementReading {
	r.SearchKind = searchKindOf(r.Query)
	if text := []rune(r.Query); len(text) > pgStatementTextMax {
		r.Query = string(text[:pgStatementTextMax])
	}
	return r
}

var pgStatementColumnsCSV = []string{"queryid", "calls", "total_exec_time", "rows", "shared_blks_read", "shared_blks_hit", "query"}

const pgParallelWorkersColumn = "parallel_workers_launched"

func pgStatementsWindowQuery(columns []string) string {
	ioTime, workers := "0::float8", "0::bigint"
	var timed []string
	for _, c := range columns {
		switch {
		case strings.HasSuffix(c, "blk_read_time"), strings.HasSuffix(c, "blk_write_time"):
			timed = append(timed, c)
		case c == pgParallelWorkersColumn:
			workers = "sum(" + c + ")"
		}
	}
	if len(timed) > 0 {
		ioTime = "sum(" + strings.Join(timed, " + ") + ")"
	}
	return "select queryid, sum(calls) as calls, sum(total_exec_time) as total_exec_time, sum(rows) as rows, " +
		"sum(shared_blks_read) as shared_blks_read, sum(shared_blks_hit) as shared_blks_hit, " + ioTime + " as io_time, " +
		workers + " as parallel_workers, min(query) as query\nfrom " + pgStatementsExtension +
		"\nwhere dbid = (select oid from pg_database where datname = current_database())\ngroup by queryid"
}

func parsePGStatementCSV(r io.Reader) ([]pgStatementReading, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = len(pgStatementColumnsCSV)
	records, err := cr.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("the statements CSV did not parse: %w", err)
	}
	if len(records) == 0 {
		return nil, errors.New("the statements CSV is empty, with no header row")
	}
	if !slices.Equal(records[0], pgStatementColumnsCSV) {
		return nil, fmt.Errorf("the statements CSV header is %v, want %v", records[0], pgStatementColumnsCSV)
	}
	var rows []pgStatementReading
	for i, rec := range records[1:] {
		qid, err1 := strconv.ParseInt(rec[0], 10, 64)
		calls, err2 := strconv.ParseInt(rec[1], 10, 64)
		total, err3 := strconv.ParseFloat(rec[2], 64)
		nrows, err4 := strconv.ParseInt(rec[3], 10, 64)
		read, err5 := strconv.ParseInt(rec[4], 10, 64)
		hit, err6 := strconv.ParseInt(rec[5], 10, 64)
		if err := errors.Join(err1, err2, err3, err4, err5, err6); err != nil {
			return nil, fmt.Errorf("statements CSV row %d: %w", i+1, err)
		}
		rows = append(rows, pgStatementReading{QueryID: qid, Calls: calls, TotalExecTime: total,
			Rows: nrows, SharedBlksRead: read, SharedBlksHit: hit, Query: rec[6]})
	}
	return rows, nil
}

type rankedStatement struct {
	QueryID                int64   `json:"queryid"`
	Query                  string  `json:"query"`
	CallsIncrease          int64   `json:"calls_increase"`
	TotalExecTimeIncrease  float64 `json:"total_exec_time_increase"`
	RowsIncrease           int64   `json:"rows_increase"`
	SharedBlksReadIncrease int64   `json:"shared_blks_read_increase"`
	SharedBlksHitIncrease  int64   `json:"shared_blks_hit_increase"`
}

func topStatementsByIncrease(start, end []pgStatementReading, deallocRose bool, top int) (ranked []rankedStatement, partial bool) {
	startByID := sumStatementsByQueryID(start)
	for _, e := range sumStatementsByQueryID(end) {
		base := startByID[e.QueryID]
		increase := e.TotalExecTime - base.TotalExecTime
		if increase <= 0 {
			continue
		}
		ranked = append(ranked, rankedStatement{
			QueryID:                e.QueryID,
			Query:                  e.Query,
			CallsIncrease:          e.Calls - base.Calls,
			TotalExecTimeIncrease:  increase,
			RowsIncrease:           e.Rows - base.Rows,
			SharedBlksReadIncrease: e.SharedBlksRead - base.SharedBlksRead,
			SharedBlksHitIncrease:  e.SharedBlksHit - base.SharedBlksHit,
		})
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].TotalExecTimeIncrease != ranked[j].TotalExecTimeIncrease {
			return ranked[i].TotalExecTimeIncrease > ranked[j].TotalExecTimeIncrease
		}
		return ranked[i].QueryID < ranked[j].QueryID
	})
	if top > 0 && len(ranked) > top {
		ranked = ranked[:top]
	}
	return ranked, deallocRose
}

func sumStatementsByQueryID(rows []pgStatementReading) map[int64]pgStatementReading {
	out := map[int64]pgStatementReading{}
	for _, s := range rows {
		agg := out[s.QueryID]
		agg.QueryID = s.QueryID
		agg.Calls += s.Calls
		agg.TotalExecTime += s.TotalExecTime
		agg.Rows += s.Rows
		agg.SharedBlksRead += s.SharedBlksRead
		agg.SharedBlksHit += s.SharedBlksHit
		agg.IOTime += s.IOTime
		agg.ParallelWorkers += s.ParallelWorkers
		if agg.Query == "" {
			agg.Query, agg.SearchKind = s.Query, s.SearchKind
		}
		out[s.QueryID] = agg
	}
	return out
}
