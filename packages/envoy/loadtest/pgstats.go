package main

// loadgen pg-statements and loadgen pg-size: the readings of R6 that Postgres itself holds and
// that no other command of this package takes -- the window's slowest statements, its lock waits,
// and the database's size at the step's start and at its end. Cloud Monitoring gives the
// instance's CPU and memory from outside (cloudsqlcpu.go); these two read the server.

import (
	"cmp"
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
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

// pgStatementsExtension is the extension the window's statements come from. The load-test
// instance carries it as a database flag (pg_stat_statements.track=all), so a database that does
// not hold it is a deployment that was not made as it should have been, and the watcher says so
// by name rather than recording a step with no statement.
const pgStatementsExtension = "pg_stat_statements"

// pgLockInterval is how often the watcher reads pg_locks. The run's own ungranted-lock sampler
// reads every second (locksampler.go) and this read is the heavier of the two -- it joins
// pg_stat_activity twice, for the statement at each end of the wait -- so it reads half as often
// beside it, which still sees a wait of a few seconds and costs the instance little.
const pgLockInterval = 2 * time.Second

// pgActivityInterval is how often the watcher counts pg_stat_activity's active backends by
// wait-event type: once a minute, the grain of the instance's other readings by minute.
const pgActivityInterval = time.Minute

// pgTopStatements is how many statements the file keeps, slowest by total time first.
const pgTopStatements = 50

// pgStatementTextMax and pgLockQueryTextMax are how much of a statement's text is kept: the whole
// normalized statement for pg_stat_statements' own rows, and one line of it for the two ends of a
// lock wait, where the point is which statement waited, not its whole text.
const (
	pgStatementTextMax = 2000
	pgLockQueryTextMax = 200
)

// pgReadTimeout is how long the reads around the window are given: the sizes and the dealloc
// counter are single rows, and the window's statements are one read of the view's rows.
const pgReadTimeout = 30 * time.Second

// pgLockReadTimeout bounds one read of pg_locks. It is generous beside the interval: the read
// takes tens of milliseconds with tens of waiters, and a read this bound cancels is a server
// that stopped answering, not a slow window.
const pgLockReadTimeout = 10 * time.Second

// pgLockWaitGroup is one (lock, waiter, blocker) of the window's lock waits, as the samples saw
// it. A wait that is over leaves no row in pg_locks, so these come from sampling: Observations is
// how many reads saw this wait, and SeenForS is how long it was in view, a lower bound on its
// length. WaitMsMax and WaitMsMean are the real thing where the server offers it --
// pg_locks.waitstart, which Postgres 14 added -- and null where it does not.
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

// pgStatementsOut is a step's pg-statements.json.
type pgStatementsOut struct {
	Database         string    `json:"database"`
	ServerVersion    string    `json:"server_version"`
	Extension        string    `json:"extension"`
	ExtensionVersion string    `json:"extension_version"`
	StartedAt        time.Time `json:"started_at"`
	EndedAt          time.Time `json:"ended_at"`
	WindowS          float64   `json:"window_s"`
	// Statements are the window's statements ranked by the increase of their total execution
	// time, the two edge reads subtracted by queryid; StatementsPartial says pg_stat_statements
	// evicted a statement between the reads (dealloc rose), so a start figure was lost.
	Statements        []rankedStatement `json:"statements"`
	StatementsPartial bool              `json:"statements_partial"`
	// The lock-wait sampling: how many reads it took, how many failed, how often it read, and
	// where each wait's length comes from.
	LockSamples        int               `json:"lock_samples"`
	LockSampleFailures int               `json:"lock_sample_failures"`
	LockIntervalS      float64           `json:"lock_interval_s"`
	LockWaitSource     string            `json:"lock_wait_source"`
	LockWaits          []pgLockWaitGroup `json:"lock_waits"`
	// IO is pg_stat_io over the window, null in a file written before the watcher read it.
	IO *pgIOWindow `json:"io"`
	// HotSet is the sizes of the -hot-set-relations list at the window's start, absent for a
	// watcher given no list.
	HotSet *pgHotSet `json:"hot_set,omitempty"`
	// MeaningGraphs is whether each meaning graph was walkable at the window's two edges, absent
	// for a watcher not given -meaning-graphs.
	MeaningGraphs *pgMeaningGraphsWindow `json:"meaning_graphs,omitempty"`
	// DatabaseBytes is the database's size and SharedBuffersBytes the server's shared_buffers at
	// the window's start, each null in a file written before the watcher read it; Extensions are
	// the database's extensions and their versions then.
	DatabaseBytes      *int64        `json:"database_bytes"`
	SharedBuffersBytes *int64        `json:"shared_buffers_bytes"`
	Extensions         []pgExtension `json:"extensions"`
	// Activity is pg_stat_activity's active backends by wait-event type, read once every
	// -activity-interval through the window.
	Activity *pgActivityWindow `json:"activity"`
	// SearchStatements are the window's statements of the search route, by -search-statements,
	// absent for a watcher given no such list.
	SearchStatements *pgSearchStatements `json:"search_statements,omitempty"`
}

// pgExtension is one extension of the database and its installed version.
type pgExtension struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// pgActivityWindow is the window's samples of pg_stat_activity, one every IntervalS seconds, and
// how many reads of it failed.
type pgActivityWindow struct {
	IntervalS float64            `json:"interval_s"`
	Samples   []pgActivitySample `json:"samples"`
	Failures  int                `json:"failures"`
}

// pgActivitySample is one read of pg_stat_activity: the backends of every database in state active,
// and those of them waiting, by wait_event_type; an active backend with none is not waiting. A
// login without pg_read_all_stats reads no state of another login's backends, which then count for
// none.
type pgActivitySample struct {
	At      time.Time      `json:"at"`
	Active  int            `json:"active"`
	Waiting map[string]int `json:"waiting"`
}

// pgSearchStatements are the window's statements whose text one of Patterns matches, every one of
// them, ranked as the statements are, so none is lost below -top.
type pgSearchStatements struct {
	Patterns   []string          `json:"patterns"`
	Statements []rankedStatement `json:"statements"`
}

// pgMeaningGraphsWindow is loadgen graph-walkable's reading (graph_walkable.go) at the window's
// start and at its end.
type pgMeaningGraphsWindow struct {
	Start meaningGraphsReading `json:"start"`
	End   meaningGraphsReading `json:"end"`
}

// pgIOWindow is pg_stat_io over the window: the end read minus the start read by (backend_type,
// object, context), what a reset at the window's start would read, without the reset, which a
// login needs a superuser's grant for and which would empty every other reader's counts. Rows
// holds each of them that read in the window, most reads first, Totals every row summed,
// ClientBackend the client backends' rows summed and Relation the rows of object relation, the
// relations' reads. A read's time is counted only with track_io_timing on, so TrackIOTiming, on at
// both edges, says whether the times are readings; ReadBytesSource names the column the bytes came
// from, empty where the server gives none, whose bytes are null.
type pgIOWindow struct {
	TrackIOTiming   bool        `json:"track_io_timing"`
	ReadBytesSource string      `json:"read_bytes_source"`
	Rows            []pgIODelta `json:"rows"`
	Totals          pgIOTotals  `json:"totals"`
	ClientBackend   pgIOTotals  `json:"client_backend"`
	Relation        pgIOTotals  `json:"relation"`
}

// pgIODelta is one pg_stat_io row's reads over the window.
type pgIODelta struct {
	BackendType string  `json:"backend_type"`
	Object      string  `json:"object"`
	Context     string  `json:"context"`
	Reads       int64   `json:"reads"`
	ReadTimeMs  float64 `json:"read_time_ms"`
	ReadBytes   *int64  `json:"read_bytes"`
}

// pgIOTotals are the reads of several pg_stat_io rows over the window.
type pgIOTotals struct {
	Reads      int64   `json:"reads"`
	ReadTimeMs float64 `json:"read_time_ms"`
	ReadBytes  *int64  `json:"read_bytes"`
}

// pgHotSet is the size of each relation of the hot-set list at the window's start, from
// pg_relation_size and pg_total_relation_size; TotalBytes sums the relations' total_bytes, and
// Missing names each listed relation the database does not hold.
type pgHotSet struct {
	At         time.Time        `json:"at"`
	Relations  []pgRelationSize `json:"relations"`
	TotalBytes int64            `json:"total_bytes"`
	Missing    []string         `json:"missing"`
}

// pgRelationSize is one relation of the hot set.
type pgRelationSize struct {
	Name       string `json:"name"`
	Bytes      int64  `json:"bytes"`
	TotalBytes int64  `json:"total_bytes"`
}

// pgSizeOut is a step's pg-size.json. The end is written by the second phase, so a step whose end
// phase never ran holds null there: a reader tells that from a database that did not grow.
type pgSizeOut struct {
	Database   string     `json:"database"`
	StartAt    time.Time  `json:"start_at"`
	StartBytes int64      `json:"start_bytes"`
	EndAt      *time.Time `json:"end_at"`
	EndBytes   *int64     `json:"end_bytes"`
}

// --- what these commands read from Postgres ----------------------------------------------------

// pgLockObservation is one ungranted lock a sample saw.
type pgLockObservation struct {
	LockType     string
	Mode         string
	Target       string
	WaiterQuery  string
	BlockerQuery string
	// WaitMs is how long the waiter had waited when the sample read it, from pg_locks.waitstart;
	// nil on a server whose pg_locks has no waitstart.
	WaitMs *float64
}

// pgLockSample is one read of every ungranted lock.
type pgLockSample struct {
	At    time.Time
	Waits []pgLockObservation
}

// pgIOReading is one row of a read of pg_stat_io: its counters since the server's statistics
// began. ReadBytes is nil where the server gives no bytes.
type pgIOReading struct {
	BackendType, Object, Context string
	Reads                        int64
	ReadTimeMs                   float64
	ReadBytes                    *int64
}

// pgRelationSizeReading is a relation's sizes by its name, both nil where the database holds no
// relation of that name.
type pgRelationSizeReading struct {
	Name              string
	Bytes, TotalBytes *int64
}

// pgStatsDB is the Postgres these collectors read. It is an interface so the commands' own
// behaviour -- the window's two edge reads of pg_stat_statements, the sampling, the summaries
// and every file they write -- is tested without a server (pgstats_test.go), while the
// one implementation below holds the SQL.
type pgStatsDB interface {
	database(ctx context.Context) (string, error)
	serverVersion(ctx context.Context) (string, error)
	extensionVersion(ctx context.Context, name string) (string, error)
	relationColumns(ctx context.Context, relation string) ([]string, error)
	windowStatements(ctx context.Context) ([]pgStatementReading, error)
	statementsDealloc(ctx context.Context) (int64, error)
	lockWaits(ctx context.Context, waitstart bool) ([]pgLockObservation, error)
	databaseSize(ctx context.Context) (int64, error)
	// statIO reads pg_stat_io, its bytes from bytesSource (pgIOBytesSource).
	statIO(ctx context.Context, bytesSource string) ([]pgIOReading, error)
	ioTiming(ctx context.Context) (bool, error)
	relationSizes(ctx context.Context, names []string) ([]pgRelationSizeReading, error)
	// meaningGraphs reads whether each meaning graph is walkable, its partition's copies of each
	// kind judged by that kind's bound in bounds (readMeaningGraphs).
	meaningGraphs(ctx context.Context, bounds map[string]meaningBound) (meaningGraphsReading, error)
	// extensions are the database's extensions and their versions, by name.
	extensions(ctx context.Context) ([]pgExtension, error)
	// sharedBuffers is the server's shared_buffers in bytes.
	sharedBuffers(ctx context.Context) (int64, error)
	// activity reads pg_stat_activity's active backends by wait-event type now.
	activity(ctx context.Context) (pgActivitySample, error)
	close()
}

// openPGStats connects to the step's database. It is a variable so a test runs the whole command
// against a fake server.
var openPGStats = func(ctx context.Context, url string) (pgStatsDB, error) {
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return nil, err
	}
	return &pgxStatsDB{conn: conn}, nil
}

// pgxStatsDB is pgStatsDB over one direct connection.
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

// extensionVersion is the installed version of the extension, or "" when the database does not
// hold it.
func (d *pgxStatsDB) extensionVersion(ctx context.Context, name string) (string, error) {
	var v string
	err := d.conn.QueryRow(ctx, `select extversion from pg_catalog.pg_extension where extname = $1`, name).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// relationColumns are a relation's column names in order, from the catalogue.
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

// windowStatements reads every row of pg_stat_statements for the current database, with no limit,
// so both edges of the window read the same population (pgStatementsWindowQuery).
func (d *pgxStatsDB) windowStatements(ctx context.Context) ([]pgStatementReading, error) {
	rows, err := d.conn.Query(ctx, pgStatementsWindowQuery())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pgStatementReading
	for rows.Next() {
		var r pgStatementReading
		if err := rows.Scan(&r.QueryID, &r.Calls, &r.TotalExecTime, &r.Rows, &r.SharedBlksRead, &r.SharedBlksHit, &r.SharedBlkReadTime, &r.Query); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// statementsDealloc is pg_stat_statements_info.dealloc, how many times the server has evicted the
// least-used statements; a rise between the window's two reads marks the ranked list partial.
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
		if err := rows.Scan(&o.LockType, &o.Mode, &o.Target, &o.WaiterQuery, &o.BlockerQuery, &o.WaitMs); err != nil {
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

func (d *pgxStatsDB) statIO(ctx context.Context, bytesSource string) ([]pgIOReading, error) {
	bytes := "null::bigint"
	switch bytesSource {
	case pgIOReadBytes:
		bytes = "read_bytes::bigint"
	case pgIOOpBytes:
		bytes = "(coalesce(reads, 0) * op_bytes)::bigint"
	}
	rows, err := d.conn.Query(ctx, `select backend_type, object, context, coalesce(reads, 0), coalesce(read_time, 0), `+bytes+`
from pg_catalog.pg_stat_io`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pgIOReading
	for rows.Next() {
		var r pgIOReading
		if err := rows.Scan(&r.BackendType, &r.Object, &r.Context, &r.Reads, &r.ReadTimeMs, &r.ReadBytes); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (d *pgxStatsDB) ioTiming(ctx context.Context) (bool, error) {
	var setting string
	err := d.conn.QueryRow(ctx, `show track_io_timing`).Scan(&setting)
	return setting == "on", err
}

// relationSizes reads every name's sizes in one statement; to_regclass answers null, and so do
// both sizes, for a name the database holds no relation of.
func (d *pgxStatsDB) relationSizes(ctx context.Context, names []string) ([]pgRelationSizeReading, error) {
	rows, err := d.conn.Query(ctx, `select u.name, pg_catalog.pg_relation_size(r.oid), pg_catalog.pg_total_relation_size(r.oid)
from unnest($1::text[]) with ordinality as u(name, i)
cross join lateral (select pg_catalog.to_regclass(u.name) as oid) r
order by u.i`, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pgRelationSizeReading
	for rows.Next() {
		var r pgRelationSizeReading
		if err := rows.Scan(&r.Name, &r.Bytes, &r.TotalBytes); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (d *pgxStatsDB) meaningGraphs(ctx context.Context, bounds map[string]meaningBound) (meaningGraphsReading, error) {
	return readMeaningGraphs(ctx, d.conn, bounds)
}

func (d *pgxStatsDB) extensions(ctx context.Context) ([]pgExtension, error) {
	rows, err := d.conn.Query(ctx, `select extname, extversion from pg_catalog.pg_extension order by extname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []pgExtension{}
	for rows.Next() {
		var e pgExtension
		if err := rows.Scan(&e.Name, &e.Version); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (d *pgxStatsDB) sharedBuffers(ctx context.Context) (int64, error) {
	var bytes int64
	err := d.conn.QueryRow(ctx, `select pg_catalog.pg_size_bytes(pg_catalog.current_setting('shared_buffers'))`).Scan(&bytes)
	return bytes, err
}

// activity counts the backends of every database in state active, by wait_event_type, the
// watcher's own left out; a null type is an active backend that waits on nothing.
func (d *pgxStatsDB) activity(ctx context.Context) (pgActivitySample, error) {
	rows, err := d.conn.Query(ctx, `select coalesce(wait_event_type, ''), count(*)::int from pg_catalog.pg_stat_activity
where state = 'active' and pid <> pg_catalog.pg_backend_pid()
group by 1`)
	if err != nil {
		return pgActivitySample{}, err
	}
	defer rows.Close()
	s := pgActivitySample{At: time.Now().UTC(), Waiting: map[string]int{}}
	for rows.Next() {
		var kind string
		var n int
		if err := rows.Scan(&kind, &n); err != nil {
			return pgActivitySample{}, err
		}
		s.Active += n
		if kind != "" {
			s.Waiting[kind] = n
		}
	}
	return s, rows.Err()
}

// The columns pg_stat_io gives its read bytes in: Postgres 18's read_bytes, or 16 and 17's
// op_bytes, the bytes of one read.
const (
	pgIOReadBytes = "read_bytes"
	pgIOOpBytes   = "op_bytes"
)

// pgIOBytesSource is the column of cols, pg_stat_io's, that its read bytes come from, "" for none.
func pgIOBytesSource(cols []string) string {
	switch {
	case slices.Contains(cols, pgIOReadBytes):
		return pgIOReadBytes
	case slices.Contains(cols, pgIOOpBytes):
		return pgIOOpBytes
	}
	return ""
}

// summarizePGIO is the window's pg_stat_io: each row's end read minus its start read, a row new in
// the window counted from zero, with the rows that read nothing in it left out.
func summarizePGIO(start, end []pgIOReading, bytesSource string, timing bool) pgIOWindow {
	type key struct{ backendType, object, context string }
	base := make(map[key]pgIOReading, len(start))
	for _, r := range start {
		base[key{r.BackendType, r.Object, r.Context}] = r
	}
	w := pgIOWindow{TrackIOTiming: timing, ReadBytesSource: bytesSource, Rows: []pgIODelta{}}
	if bytesSource != "" {
		w.Totals.ReadBytes, w.ClientBackend.ReadBytes, w.Relation.ReadBytes = new(int64(0)), new(int64(0)), new(int64(0))
	}
	for _, e := range end {
		s := base[key{e.BackendType, e.Object, e.Context}]
		d := pgIODelta{BackendType: e.BackendType, Object: e.Object, Context: e.Context,
			Reads: e.Reads - s.Reads, ReadTimeMs: e.ReadTimeMs - s.ReadTimeMs}
		if d.Reads == 0 {
			continue
		}
		if bytesSource != "" {
			d.ReadBytes = new(derefOr(e.ReadBytes) - derefOr(s.ReadBytes))
		}
		w.Rows = append(w.Rows, d)
		totals := []*pgIOTotals{&w.Totals}
		if d.BackendType == "client backend" {
			totals = append(totals, &w.ClientBackend)
		}
		if d.Object == pgIORelationObject {
			totals = append(totals, &w.Relation)
		}
		for _, t := range totals {
			t.Reads += d.Reads
			t.ReadTimeMs += d.ReadTimeMs
			if d.ReadBytes != nil {
				*t.ReadBytes += *d.ReadBytes
			}
		}
	}
	slices.SortStableFunc(w.Rows, func(a, b pgIODelta) int { return cmp.Compare(b.Reads, a.Reads) })
	return w
}

// pgIORelationObject is pg_stat_io's object of a relation's blocks; its others are temporary
// relations and, from Postgres 18, the WAL.
const pgIORelationObject = "relation"

func derefOr(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// --- the catalogue's answers, turned into the reads -------------------------------------------

// pgLockWaitsQuery reads every ungranted heavyweight lock once, with the statement at each end of
// the wait. Like the run's own sampler it names each waiter's blocker from the same scan -- a
// granted holder of the same lock, the lowest pid -- and never calls pg_blocking_pids, which
// takes exclusive access to the lock manager's shared state (locksampler.go). $1 and $2 are the
// commit-order lock's classid and objid. waitstart says whether pg_locks has the column Postgres
// 14 added, which the catalogue answers.
func pgLockWaitsQuery(waitstart bool) string {
	wait := "null::float8"
	if waitstart {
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
  %s
from w
left join pg_stat_activity a on a.pid = w.pid
left join pg_stat_activity b on b.pid = w.blocker`, cols, pgLockQueryTextMax, pgLockQueryTextMax, wait)
}

// summarizePGLockWaits groups the samples' waits by the lock and the two statements, longest wait
// first. A wait no sample saw is not here: a wait that is over leaves no row in pg_locks, which
// is why the watcher samples rather than reading once.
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
		// One sample sees a wait that lasted at least up to that read; the interval is what a
		// second sighting adds to what is known.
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

// --- loadgen pg-statements --------------------------------------------------------------------

// pgStatementsOptions are the watcher's settings, as its flags give them. windowStart is the
// window's start once the run has named it (metaWindowStart over its meta.json); hotSet is the
// -hot-set-relations list, nil for none, and searchStatements the -search-statements patterns,
// nil for none.
type pgStatementsOptions struct {
	top              int
	interval         time.Duration
	activityInterval time.Duration
	window           time.Duration
	windowStart      func() (time.Time, bool)
	hotSet           []string
	searchStatements []*regexp.Regexp
	meaningGraphs    map[string]meaningBound
	lg               *log.Logger
}

// collectPGStatements reads every row of pg_stat_statements and pg_stat_statements_info.dealloc at
// the measured window's start, as the run's meta.json names it once its warm-up is under way, so
// the warm-up's statements are out; samples the lock waits until ctx ends or the window is over;
// then reads every row and dealloc again at the window's end, before the drain. It never resets the
// statistics: the window's statements are the increase of each row between the two reads, by
// queryid, ranked by total execution time, and the list is partial when dealloc rose between the
// reads (a statement the server evicted lost its start figures). pg_stat_io and track_io_timing
// are read at the same two edges, and, where meaningGraphs holds bounds, whether each meaning graph
// is walkable at them; the hot set's sizes, the database's size, shared_buffers and the extensions
// are read at the start, and pg_stat_activity once every activityInterval from it. A database with
// no pg_stat_statements is refused, since a step that read none is a reading a quiet step could not
// be told from, and so is a step that ends before the run names its window's start, whose
// statements no start edge counts from.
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
	ioCols, err := db.relationColumns(setup, "pg_stat_io")
	if err != nil {
		return out, err
	}
	bytesSource := pgIOBytesSource(ioCols)
	cancel()

	// The window's start edge, once the window has started.
	if err := untilWindowStart(ctx, opt.windowStart, opt.interval); err != nil {
		return out, err
	}
	out.StartedAt = time.Now().UTC()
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
	startIO, err := db.statIO(edge, bytesSource)
	if err != nil {
		return out, err
	}
	startTiming, err := db.ioTiming(edge)
	if err != nil {
		return out, err
	}
	if opt.hotSet != nil {
		if out.HotSet, err = readPGHotSet(edge, db, opt.hotSet); err != nil {
			return out, err
		}
	}
	if opt.meaningGraphs != nil {
		out.MeaningGraphs = &pgMeaningGraphsWindow{Start: meaningGraphsAt(edge, db, opt.meaningGraphs)}
	}
	size, err := db.databaseSize(edge)
	if err != nil {
		return out, err
	}
	buffers, err := db.sharedBuffers(edge)
	if err != nil {
		return out, err
	}
	out.DatabaseBytes, out.SharedBuffersBytes = &size, &buffers
	if out.Extensions, err = db.extensions(edge); err != nil {
		return out, err
	}

	// The window: every pgLockInterval until the step ends, which is a signal or -window, and
	// pg_stat_activity at each slot that is activityInterval past its last read. One connection
	// serves both, so the two reads take turns.
	start := time.Now()
	until := start.Add(365 * 24 * time.Hour)
	if opt.window > 0 {
		until = start.Add(opt.window)
	}
	samples := make([]pgLockSample, 0, 1024)
	out.Activity = &pgActivityWindow{IntervalS: opt.activityInterval.Seconds(), Samples: []pgActivitySample{}}
	nextActivity := start
	out.LockSampleFailures = poll(ctx, start, until, opt.interval, "pg-statements lock waits", opt.lg, func(context.Context) error {
		// The read has a context of its own rather than the window's: a signal that reached the
		// watcher while a query was in flight would cancel it, and pgx closes a connection whose
		// query was cancelled -- the very connection the end edge is read over once the window
		// has ended. The loop still stops on the signal, at its next sleep.
		read, cancel := context.WithTimeout(context.Background(), pgLockReadTimeout)
		defer cancel()
		if now := time.Now(); !now.Before(nextActivity) {
			nextActivity = now.Add(opt.activityInterval)
			if s, err := db.activity(read); err != nil {
				out.Activity.Failures++
				opt.lg.Printf("pg-statements activity: %v", err)
			} else {
				out.Activity.Samples = append(out.Activity.Samples, s)
			}
		}
		waits, err := db.lockWaits(read, waitstart)
		if err != nil {
			return err
		}
		samples = append(samples, pgLockSample{At: time.Now().UTC(), Waits: waits})
		return nil
	})
	out.LockSamples = len(samples)
	out.LockWaits = append(out.LockWaits, summarizePGLockWaits(samples, opt.interval)...)

	// The window's end edge, before the drain: the same reads again, each with a context of its
	// own since the window has ended and ctx is done.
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
	endIO, err := db.statIO(end, bytesSource)
	if err != nil {
		return out, err
	}
	endTiming, err := db.ioTiming(end)
	if err != nil {
		return out, err
	}
	if opt.meaningGraphs != nil {
		out.MeaningGraphs.End = meaningGraphsAt(end, db, opt.meaningGraphs)
	}
	out.IO = new(summarizePGIO(startIO, endIO, bytesSource, startTiming && endTiming))
	ranked, partial := topStatementsByIncrease(startStatements, endStatements, endDealloc > startDealloc, opt.top)
	out.Statements = append(out.Statements, ranked...)
	out.StatementsPartial = partial
	if opt.searchStatements != nil {
		out.SearchStatements = &pgSearchStatements{Statements: matchingStatements(startStatements, endStatements, opt.searchStatements)}
		for _, re := range opt.searchStatements {
			out.SearchStatements.Patterns = append(out.SearchStatements.Patterns, re.String())
		}
	}
	out.EndedAt = time.Now().UTC()
	out.WindowS = out.EndedAt.Sub(out.StartedAt).Seconds()
	return out, nil
}

// readPGHotSet reads each named relation's sizes now, keeping the names the database does not hold
// apart.
func readPGHotSet(ctx context.Context, db pgStatsDB, names []string) (*pgHotSet, error) {
	h := &pgHotSet{At: time.Now().UTC(), Relations: []pgRelationSize{}, Missing: []string{}}
	sizes, err := db.relationSizes(ctx, names)
	if err != nil {
		return nil, err
	}
	for _, s := range sizes {
		if s.Bytes == nil || s.TotalBytes == nil {
			h.Missing = append(h.Missing, s.Name)
			continue
		}
		h.Relations = append(h.Relations, pgRelationSize{Name: s.Name, Bytes: *s.Bytes, TotalBytes: *s.TotalBytes})
		h.TotalBytes += *s.TotalBytes
	}
	return h, nil
}

// untilWindowStart returns once the window has started: once windowStart, read every interval,
// names its start and that time has come. A ctx that ends first is an error: the step ended before
// its window started, or before the run named its start.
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
	hotSetFile := fs.String("hot-set-relations", "", "file of relation names, one a line (# begins a comment), whose sizes are read at the window's start into hot_set (default: none)")
	searchFile := fs.String("search-statements", "", "file of regular expressions (RE2), one a line (# begins a comment), any of which matches the normalized text of a statement of the search route: every such statement of the window goes into search_statements, however low it ranks (default: none)")
	activityInterval := fs.Duration("activity-interval", pgActivityInterval, "how often pg_stat_activity's active backends are counted by wait-event type into activity")
	meaningGraphs := fs.Bool("meaning-graphs", false, "read at the window's start and at its end whether each meaning graph is walkable at the -bound given (loadgen graph-walkable's reading), into meaning_graphs")
	meaningBounds := meaningBoundsFlag{}
	fs.Var(meaningBounds, "bound", "with -meaning-graphs, a kind's exact-read bound, KIND>N or KIND>=N, repeated or comma-separated, as loadgen graph-walkable's -bound (required with -meaning-graphs)")
	var pg, pgFile string
	var pgGiven argvFlag
	pgGiven.register(fs, "pg", &pg, pgValueRefusal, "direct Postgres URL of the step's database, with no password in it (required, or -pg-file)")
	fs.StringVar(&pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen pg-statements -step <step dir> (-pg <postgres url> | -pg-file <path>) [-meta <step>/meta.json] [-top <n>] [-interval <duration>] [-activity-interval <duration>] [-window <duration>] [-hot-set-relations <file>] [-search-statements <file>] [-meaning-graphs -bound <KIND>N|KIND>=N>...]")
		_, _ = fmt.Fprintln(fs.Output(), "Reads every row of "+pgStatementsExtension+" and pg_stat_io at the window's start (-meta's window_start), samples the lock waits of")
		_, _ = fmt.Fprintln(fs.Output(), "pg_locks and the active backends of pg_stat_activity, and on SIGTERM reads every row again and writes the")
		_, _ = fmt.Fprintln(fs.Output(), "ranked increases, those waits and backends and pg_stat_io's reads over the window as "+pgStatementsFileName+";")
		_, _ = fmt.Fprintln(fs.Output(), "neither view is reset: the end read minus the start read is what a reset at the window's start would read.")
		_, _ = fmt.Fprintln(fs.Output(), `
pg-statements.json fields:
  database, server_version, extension, extension_version, started_at, ended_at,
  window_s, statements, statements_partial, lock_samples, lock_sample_failures,
  lock_interval_s, lock_wait_source, lock_waits, io, database_bytes, shared_buffers_bytes,
  extensions, activity, with -hot-set-relations, hot_set, with -search-statements,
  search_statements and, with -meaning-graphs, meaning_graphs.
  Each statements entry has queryid, query, calls_increase, total_exec_time_increase,
  rows_increase, shared_blks_read_increase, shared_blks_hit_increase and
  shared_blk_read_time_increase (ms; pg_stat_statements' shared_blk_read_time, Postgres 17
  and later, counted only with track_io_timing on).
  Each lock_waits entry has lock_type, target, mode, waiter_query, blocker_query,
  observations, first_seen, last_seen, seen_for_s, wait_ms_max and wait_ms_mean.
  io is pg_stat_io's end read minus its start read by (backend_type, object, context):
  track_io_timing (on at both edges, so read_time_ms is a reading), read_bytes_source
  (read_bytes on Postgres 18, op_bytes on 16 and 17, "" where the server gives neither),
  rows (backend_type, object, context, reads, read_time_ms and read_bytes, null without a
  source, for each row that read in the window, most reads first), totals (every row),
  client_backend (the client backends' rows) and relation (the rows of object relation,
  the relations' reads), each with reads, read_time_ms and read_bytes.
  database_bytes is pg_database_size of the database and shared_buffers_bytes the server's
  shared_buffers, each at the window's start; extensions is each extension of the database
  then, name and version.
  activity is interval_s, failures (reads of pg_stat_activity that failed) and samples, one
  every -activity-interval from the window's start: at, active (the backends of every
  database in state active, the watcher's own left out) and waiting (those of them waiting,
  by wait_event_type; an active backend with none waits on nothing). A login without
  pg_read_all_stats reads no state of another login's backends, which then count for none.
  search_statements is patterns (the -search-statements expressions) and statements, every
  statement of the window whose text one of them matches, in the form of statements.
  hot_set is at (when the sizes were read), relations (name, bytes from pg_relation_size and
  total_bytes from pg_total_relation_size, which holds a table's indexes and TOAST),
  total_bytes (the relations' total_bytes summed) and missing (each listed name the
  database holds no relation of).
  meaning_graphs is start and end, each loadgen graph-walkable's reading without -wait at
  the -bound given (see loadgen graph-walkable -h for its fields); a reading that failed,
  or that found copies of a kind -bound names no bound for, is recorded with no graph and
  unmeasured, its error, and the watcher goes on.`)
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
	case pg == "":
		return errors.New("-pg or -pg-file is required: the step's database")
	case *top <= 0:
		return fmt.Errorf("-top must be above 0, not %d", *top)
	case *interval <= 0:
		return fmt.Errorf("-interval must be above 0, not %s", *interval)
	case *window < 0:
		return fmt.Errorf("-window must not be below 0, not %s", *window)
	case *activityInterval <= 0:
		return fmt.Errorf("-activity-interval must be above 0, not %s", *activityInterval)
	case *meaningGraphs && len(meaningBounds) == 0:
		return errors.New("-meaning-graphs needs -bound: each kind's exact-read bound, as loadgen meaning-bounds prints them from the server's build")
	case !*meaningGraphs && len(meaningBounds) > 0:
		return errors.New("-bound is the bound of -meaning-graphs, which is not given")
	}
	var hotSet []string
	if *hotSetFile != "" {
		var err error
		if hotSet, err = readRelationList(*hotSetFile); err != nil {
			return fmt.Errorf("-hot-set-relations: %w", err)
		}
	}
	var search []*regexp.Regexp
	if *searchFile != "" {
		var err error
		if search, err = readStatementPatterns(*searchFile); err != nil {
			return fmt.Errorf("-search-statements: %w", err)
		}
	}
	if _, ok := parsePG(pg); !ok {
		return fmt.Errorf("-pg %s is not a Postgres URL", redactPG(pg))
	}
	if *out == "" {
		*out = filepath.Join(*step, pgStatementsFileName)
	}
	lg := newLogger("pg-statements")

	// The step ends the watcher with a signal, as it ends the cgroup sampler (vm/vm.sh).
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	connect, cancel := context.WithTimeout(ctx, pgReadTimeout)
	defer cancel()
	db, err := openPGStats(connect, pg)
	if err != nil {
		return err
	}
	defer db.close()

	windowStart := func() (time.Time, bool) { return time.Time{}, true }
	if *meta != "" {
		windowStart = metaWindowStart(*meta)
	}
	opt := pgStatementsOptions{top: *top, interval: *interval, activityInterval: *activityInterval, window: *window,
		windowStart: windowStart, hotSet: hotSet, searchStatements: search, lg: lg}
	if *meaningGraphs {
		opt.meaningGraphs = meaningBounds
	}
	f, err := collectPGStatements(ctx, db, opt)
	if err != nil {
		return err
	}
	if err := writeIndentedJSON(*out, f); err != nil {
		return err
	}
	lg.Printf("wrote %s: %d statements and %d lock waits of %s over %.0f s, from %d samples (%d failed)",
		*out, len(f.Statements), len(f.LockWaits), f.Database, f.WindowS, f.LockSamples, f.LockSampleFailures)
	return nil
}

// --- loadgen pg-size ----------------------------------------------------------------------------

// pgSizePhaseStart and pgSizePhaseEnd are -phase's two values: the size before the load and the
// size after it, which R6 asks for as the database's size at the start and the end.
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

// pgSizeRecord is the file the phase writes: the start phase begins it, and the end phase adds
// its size to the start phase's file. An end phase with no file to add to is refused by the path
// it looked in: a start_bytes of 0 is no reading, and a file holding one would read as a step
// whose database was empty when it began.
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

// readRelationList reads a list of relation names, one a line: text after a `#` is a comment, and
// a line with no name left is skipped. A list that names none is refused, since a reading of no
// relation reads as one that found nothing.
func readRelationList(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the relation list: %w", err)
	}
	var names []string
	for line := range strings.Lines(string(b)) {
		name, _, _ := strings.Cut(line, "#")
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("the relation list %s names no relation", path)
	}
	return names, nil
}

// readStatementPatterns reads the regular expressions of a statement list, one a line, as
// readRelationList reads its names; one that does not compile is refused by its line, and a list of
// none is refused, since a reading of no statement reads as a route that ran none.
func readStatementPatterns(path string) ([]*regexp.Regexp, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the statement list: %w", err)
	}
	var patterns []*regexp.Regexp
	n := 0
	for line := range strings.Lines(string(b)) {
		n++
		text, _, _ := strings.Cut(line, "#")
		if text = strings.TrimSpace(text); text == "" {
			continue
		}
		re, err := regexp.Compile(text)
		if err != nil {
			return nil, fmt.Errorf("the statement list %s line %d: %w", path, n, err)
		}
		patterns = append(patterns, re)
	}
	if len(patterns) == 0 {
		return nil, fmt.Errorf("the statement list %s holds no expression", path)
	}
	return patterns, nil
}

// --- the window read of pg_stat_statements (Part D of dispatch://INFRA-7159's plan) -------------
//
// The judge's statements diagnostic is a window read: every row of pg_stat_statements for the
// database is read, with no limit, at the measured window's start and at its end (before the
// drain), subtracted by queryid (never a reset), and ranked by the increase of total execution
// time. The list is marked partial when pg_stat_statements_info.dealloc rose between the two
// reads, since a statement the server evicted between them loses its start figures. The live read
// is pgxStatsDB.windowStatements over pgStatementsWindowQuery; the psql -X --csv form of queryid,
// calls, total_exec_time, rows, shared_blks_read, shared_blks_hit, shared_blk_read_time and
// left(query, 200) is how the test fixtures were captured, which parsePGStatementCSV reads.
// pgStatementReading holds one row.

// pgStatementReading is one row of a window read of pg_stat_statements. SharedBlkReadTime is the
// milliseconds its shared block reads waited (shared_blk_read_time, Postgres 17 and later).
type pgStatementReading struct {
	QueryID           int64
	Calls             int64
	TotalExecTime     float64
	Rows              int64
	SharedBlksRead    int64
	SharedBlksHit     int64
	SharedBlkReadTime float64
	Query             string
}

// pgStatementColumnsCSV are the columns each window read asks for, in order, as the CSV header
// names them.
var pgStatementColumnsCSV = []string{"queryid", "calls", "total_exec_time", "rows", "shared_blks_read", "shared_blks_hit", "shared_blk_read_time", "query"}

// pgStatementsWindowQuery is the read of every row of pg_stat_statements for the current database,
// with no limit, so both edges of the window read the same population. pg_stat_statements holds one
// row per (userid, dbid, queryid, toplevel), so the read sums by queryid to a single row per
// statement; a statement run by two roles or at both levels is one row, not several.
func pgStatementsWindowQuery() string {
	return "select queryid, sum(calls) as calls, sum(total_exec_time) as total_exec_time, sum(rows) as rows, " +
		"sum(shared_blks_read) as shared_blks_read, sum(shared_blks_hit) as shared_blks_hit, " +
		"sum(shared_blk_read_time) as shared_blk_read_time, left(min(query), " +
		strconv.Itoa(pgStatementTextMax) + ") as query\nfrom " + pgStatementsExtension +
		"\nwhere dbid = (select oid from pg_database where datname = current_database())\ngroup by queryid"
}

// parsePGStatementCSV reads the rows of one window read from psql's --csv output: a header row of
// pgStatementColumnsCSV, then one row per statement. A row whose queryid or a figure is not a
// number is an error, so a malformed read is never counted as no statement.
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
		readTime, err7 := strconv.ParseFloat(rec[6], 64)
		if err := errors.Join(err1, err2, err3, err4, err5, err6, err7); err != nil {
			return nil, fmt.Errorf("statements CSV row %d: %w", i+1, err)
		}
		rows = append(rows, pgStatementReading{QueryID: qid, Calls: calls, TotalExecTime: total,
			Rows: nrows, SharedBlksRead: read, SharedBlksHit: hit, SharedBlkReadTime: readTime, Query: rec[7]})
	}
	return rows, nil
}

// rankedStatement is one statement's increase over the window: its figures at the window's end
// minus its figures at the start, by queryid. A statement with no start row is new in the window
// and counts from zero.
type rankedStatement struct {
	QueryID                   int64   `json:"queryid"`
	Query                     string  `json:"query"`
	CallsIncrease             int64   `json:"calls_increase"`
	TotalExecTimeIncrease     float64 `json:"total_exec_time_increase"`
	RowsIncrease              int64   `json:"rows_increase"`
	SharedBlksReadIncrease    int64   `json:"shared_blks_read_increase"`
	SharedBlksHitIncrease     int64   `json:"shared_blks_hit_increase"`
	SharedBlkReadTimeIncrease float64 `json:"shared_blk_read_time_increase"`
}

// matchingStatements are the window's statements whose text one of patterns matches, every one of
// them, ranked as topStatementsByIncrease ranks them.
func matchingStatements(start, end []pgStatementReading, patterns []*regexp.Regexp) []rankedStatement {
	all, _ := topStatementsByIncrease(start, end, false, 0)
	out := []rankedStatement{}
	for _, s := range all {
		if slices.ContainsFunc(patterns, func(re *regexp.Regexp) bool { return re.MatchString(s.Query) }) {
			out = append(out, s)
		}
	}
	return out
}

// topStatementsByIncrease subtracts the window's two reads by queryid and ranks the statements by
// the increase of their total execution time, the greatest first, keeping top of them. A statement
// in the end read and not the start counts from zero; one only in the start (the server evicted it)
// is dropped, since its window increase cannot be read. deallocRose, true when
// pg_stat_statements_info.dealloc rose between the reads, marks the list partial: a statement the
// server evicted lost its start figures. Only statements whose total time grew are kept.
func topStatementsByIncrease(start, end []pgStatementReading, deallocRose bool, top int) (ranked []rankedStatement, partial bool) {
	startByID := sumStatementsByQueryID(start)
	for _, e := range sumStatementsByQueryID(end) {
		base := startByID[e.QueryID] // zero value when the statement is new in the window
		increase := e.TotalExecTime - base.TotalExecTime
		if increase <= 0 {
			continue
		}
		ranked = append(ranked, rankedStatement{
			QueryID:                   e.QueryID,
			Query:                     e.Query,
			CallsIncrease:             e.Calls - base.Calls,
			TotalExecTimeIncrease:     increase,
			RowsIncrease:              e.Rows - base.Rows,
			SharedBlksReadIncrease:    e.SharedBlksRead - base.SharedBlksRead,
			SharedBlksHitIncrease:     e.SharedBlksHit - base.SharedBlksHit,
			SharedBlkReadTimeIncrease: e.SharedBlkReadTime - base.SharedBlkReadTime,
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

// sumStatementsByQueryID sums each read's rows by queryid, so a statement pg_stat_statements holds
// several rows for (one per userid or toplevel) is one reading. The query text is the same for a
// queryid, so the first non-empty one is kept.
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
		agg.SharedBlkReadTime += s.SharedBlkReadTime
		if agg.Query == "" {
			agg.Query = s.Query
		}
		out[s.QueryID] = agg
	}
	return out
}
