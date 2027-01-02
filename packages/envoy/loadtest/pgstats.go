package main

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
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const pgStatementsExtension = "pg_stat_statements"

const pgLockInterval = 2 * time.Second

const pgActivityInterval = time.Second

// pgStatementsApplication names each connection of pg-statements, so a sample of the active backends
// leaves out all of them.
const pgStatementsApplication = "loadgen-pg-statements"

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
	Database             string                 `json:"database"`
	ServerVersion        string                 `json:"server_version"`
	Extension            string                 `json:"extension"`
	ExtensionVersion     string                 `json:"extension_version"`
	StartedAt            time.Time              `json:"started_at"`
	EndedAt              time.Time              `json:"ended_at"`
	WindowS              float64                `json:"window_s"`
	Statements           []rankedStatement      `json:"statements"`
	StatementsPartial    bool                   `json:"statements_partial"`
	StatementsStart      []pgStatementReading   `json:"statements_start"`
	StatementsEnd        []pgStatementReading   `json:"statements_end"`
	LockSamples          int                    `json:"lock_samples"`
	LockSampleFailures   int                    `json:"lock_sample_failures"`
	LockIntervalS        float64                `json:"lock_interval_s"`
	LockWaitSource       string                 `json:"lock_wait_source"`
	LockWaits            []pgLockWaitGroup      `json:"lock_waits"`
	IO                   *pgIOWindow            `json:"io"`
	HotSet               *pgHotSet              `json:"hot_set,omitempty"`
	MeaningGraphs        *pgMeaningGraphsWindow `json:"meaning_graphs,omitempty"`
	DatabaseBytes        *int64                 `json:"database_bytes"`
	SharedBuffersBytes   *int64                 `json:"shared_buffers_bytes"`
	Extensions           []pgExtension          `json:"extensions"`
	Activity             *pgActivityWindow      `json:"activity"`
	SearchStatements     *pgSearchStatements    `json:"search_statements,omitempty"`
	QueueCount           *pgQueueCount          `json:"queue_count"`
	QueueCountStatements []rankedStatement      `json:"queue_count_statements"`
	RecountStatements    *recountStatements     `json:"recount_statements"`
	JoinStatements       []rankedStatement      `json:"join_statements"`
	Writes               *pgWritesWindow        `json:"writes"`
	BlocksRead           *pgBlocksRead          `json:"blocks_read"`

	IOTimed                bool              `json:"io_timed"`
	ParallelWorkersCounted bool              `json:"parallel_workers_counted"`
	LockMsByQueryID        map[int64]float64 `json:"lock_ms_by_queryid"`
}

type pgExtension struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type pgActivityWindow struct {
	IntervalS float64            `json:"interval_s"`
	Samples   []pgActivitySample `json:"samples"`
	Failures  int                `json:"failures"`
}

type pgActivitySample struct {
	At      time.Time      `json:"at"`
	Active  int            `json:"active"`
	Waiting map[string]int `json:"waiting"`
	// Sending are the active backends that wait for their client to take what they send (ClientWrite).
	Sending int `json:"sending"`
}

type pgSearchStatements struct {
	Patterns   []string          `json:"patterns"`
	Statements []rankedStatement `json:"statements"`
}

type pgMeaningGraphsWindow struct {
	Start meaningGraphsReading `json:"start"`
	End   meaningGraphsReading `json:"end"`
}

type pgIOWindow struct {
	TrackIOTiming   bool        `json:"track_io_timing"`
	ReadBytesSource string      `json:"read_bytes_source"`
	Rows            []pgIODelta `json:"rows"`
	Totals          pgIOTotals  `json:"totals"`
	ClientBackend   pgIOTotals  `json:"client_backend"`
	Relation        pgIOTotals  `json:"relation"`
}

type pgIODelta struct {
	BackendType string  `json:"backend_type"`
	Object      string  `json:"object"`
	Context     string  `json:"context"`
	Reads       int64   `json:"reads"`
	ReadTimeMs  float64 `json:"read_time_ms"`
	ReadBytes   *int64  `json:"read_bytes"`
}

type pgIOTotals struct {
	Reads      int64   `json:"reads"`
	ReadTimeMs float64 `json:"read_time_ms"`
	ReadBytes  *int64  `json:"read_bytes"`
}

type pgHotSet struct {
	At         time.Time        `json:"at"`
	Relations  []pgRelationSize `json:"relations"`
	TotalBytes int64            `json:"total_bytes"`
	Missing    []string         `json:"missing"`
}

type pgRelationSize struct {
	Name       string `json:"name"`
	Bytes      int64  `json:"bytes"`
	TotalBytes int64  `json:"total_bytes"`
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

type pgIOReading struct {
	BackendType, Object, Context string
	Reads                        int64
	ReadTimeMs                   float64
	ReadBytes                    *int64
}

type pgRelationSizeReading struct {
	Name              string
	Bytes, TotalBytes *int64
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
	statIO(ctx context.Context, bytesSource string) ([]pgIOReading, error)
	ioTiming(ctx context.Context) (bool, error)
	relationSizes(ctx context.Context, names []string) ([]pgRelationSizeReading, error)
	meaningGraphs(ctx context.Context, kinds meaningGraphKinds) (meaningGraphsReading, error)
	extensions(ctx context.Context) ([]pgExtension, error)
	sharedBuffers(ctx context.Context) (int64, error)
	activity(ctx context.Context) (pgActivitySample, error)
	tableExists(ctx context.Context, name string) (bool, error)
	queueCount(ctx context.Context) (int64, error)
	writes(ctx context.Context) (pgWritesReading, error)
	relationBlocks(ctx context.Context) (pgBlocksReading, error)
	searchRecords(ctx context.Context, from, to time.Time, row func([]string) error) error
	lateJobs(ctx context.Context) (lateJobsCount, error)
	close()
}

// The parts of a table that are read apart: its rows, its values of over about 2 kB (TOAST) with their own index,
// and each index.
const (
	blocksPartTable     = "table"
	blocksPartLongTexts = "long texts"
	blocksPartIndex     = "index"
)

const pgTopBlocksStatements = 10

// blocksTables are the tables whose blocks are kept however few they are.
var blocksTables = []string{"search_items", "graph_nodes", "embeddings", "meaning_vectors", "document_search"}

// relationBlocks is what one part of a table read from outside shared_buffers. Of is the partitioned table that
// Table is a part of.
type relationBlocks struct {
	oid       uint32
	Table     string `json:"table"`
	Of        string `json:"of,omitempty"`
	Part      string `json:"part"`
	Index     string `json:"index,omitempty"`
	Method    string `json:"method,omitempty"`
	ReadBytes int64  `json:"read_bytes"`
	Hits      int64  `json:"hits"`
	SizeBytes int64  `json:"size_bytes"`
	Unread    string `json:"unread,omitempty"`
}

func (r relationBlocks) root() string { return cmp.Or(r.Of, r.Table) }

func (r relationBlocks) name() [3]string { return [3]string{r.Table, r.Part, r.Index} }

type statementBlocks struct {
	QueryID     int64    `json:"queryid"`
	Name        string   `json:"name,omitempty"`
	Calls       int64    `json:"calls"`
	BlocksRead  int64    `json:"blocks_read"`
	MsEachBlock *float64 `json:"ms_each_block,omitempty"`
}

type pgBlocksRead struct {
	Unread            string            `json:"unread,omitempty"`
	Relations         []relationBlocks  `json:"relations,omitempty"`
	StatementsUnread  string            `json:"statements_unread,omitempty"`
	StatementsPartial bool              `json:"statements_partial,omitempty"`
	Statements        []statementBlocks `json:"statements,omitempty"`
}

// pgBlocksReading is the counts at one edge of the window. since and statementsSince change where the counts
// began anew. They are read before the relations, so a lock on one table, which fails those, leaves the
// statements comparable.
type pgBlocksReading struct {
	since, statementsSince string
	relations              []relationBlocks
	unread                 string
}

func pgBlocksAt(ctx context.Context, db pgStatsDB, edge string) pgBlocksReading {
	r, err := db.relationBlocks(ctx)
	if err != nil {
		r.unread = "the window's " + edge + ": " + err.Error()
	}
	return r
}

func pgBlocksBetween(start, end pgBlocksReading, startStatements, endStatements []pgStatementReading, timed bool) *pgBlocksRead {
	unread := cmp.Or(start.unread, end.unread)
	out := &pgBlocksRead{Unread: unread}
	switch {
	case unread != "":
	case start.since == end.since:
		out.Relations = relationBlocksBetween(start.relations, end.relations)
	default:
		out.Unread = "the database's counts began anew in the window: a restart or a reset"
	}
	switch {
	case unread != "" && (start.statementsSince == "" || end.statementsSince == ""):
		out.StatementsUnread = unread
	case start.statementsSince == end.statementsSince:
		out.Statements = statementBlocksBetween(startStatements, endStatements, timed)
	default:
		out.StatementsUnread = "the statements' counts began anew in the window: a reset"
	}
	return out
}

// relationBlocksBetween compares each relation by its oid. An index that took the place of one of its name was
// rebuilt without a lock and began with the old one's counts, so it has no difference.
func relationBlocksBetween(start, end []relationBlocks) []relationBlocks {
	byOID, names := map[uint32]relationBlocks{}, map[[3]string]bool{}
	for _, r := range start {
		byOID[r.oid], names[r.name()] = r, true
	}
	var out []relationBlocks
	for _, r := range end {
		base, held := byOID[r.oid]
		if !held && names[r.name()] {
			r.ReadBytes, r.Hits, r.Unread = 0, 0, "rebuilt in the window"
		}
		r.ReadBytes, r.Hits = r.ReadBytes-base.ReadBytes, r.Hits-base.Hits
		if r.ReadBytes > 0 || r.Unread != "" || slices.Contains(blocksTables, r.root()) {
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, func(a, b relationBlocks) int { return cmp.Compare(b.ReadBytes, a.ReadBytes) })
	return out
}

func statementBlocksBetween(start, end []pgStatementReading, timed bool) []statementBlocks {
	all, _ := topStatementsByIncrease(start, end, false, 0)
	all = slices.DeleteFunc(all, func(s rankedStatement) bool { return s.SharedBlksReadIncrease <= 0 })
	slices.SortStableFunc(all, func(a, b rankedStatement) int { return cmp.Compare(b.SharedBlksReadIncrease, a.SharedBlksReadIncrease) })
	var out []statementBlocks
	for _, s := range all[:min(len(all), pgTopBlocksStatements)] {
		b := statementBlocks{QueryID: s.QueryID, Name: knownStatement(s.Query), Calls: s.CallsIncrease, BlocksRead: s.SharedBlksReadIncrease}
		if timed {
			b.MsEachBlock = new(s.SharedBlkReadTimeIncrease / float64(s.SharedBlksReadIncrease))
		}
		out = append(out, b)
	}
	return out
}

// knownStatement is the name that the report gives a statement elsewhere, or "". A statement's text can hold a
// row's value, so the text itself never leaves pg-statements.json.
func knownStatement(query string) string {
	matches := func(re *regexp.Regexp) bool { return re.MatchString(query) }
	switch kind := searchKindOf(query); {
	case slices.ContainsFunc(coverageRecountTexts, matches):
		return "the coverage counts' recount"
	case slices.ContainsFunc(upkeepRecountTexts, matches):
		return "the search upkeep's daily recount"
	case matches(queueCountStatement):
		return "the count of " + queueCountTable
	case kind != "":
		return "search: " + kind
	}
	return ""
}

var openPGStats = func(ctx context.Context, url string) (pgStatsDB, error) {
	conn, err := connectAs(ctx, url, pgStatementsApplication)
	if err != nil {
		return nil, err
	}
	return &pgxStatsDB{conn: conn}, nil
}

var pgStatementsWindowStart = metaWindowStart

type pgxStatsDB struct{ conn *pgx.Conn }

func (d *pgxStatsDB) close() { d.conn.Close(context.Background()) }

func (d *pgxStatsDB) lateJobs(ctx context.Context) (lateJobsCount, error) {
	return countLateJobs(ctx, d.conn)
}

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

func (d *pgxStatsDB) tableExists(ctx context.Context, name string) (bool, error) {
	var held bool
	err := d.conn.QueryRow(ctx, `select to_regclass($1) is not null`, name).Scan(&held)
	return held, err
}

func (d *pgxStatsDB) queueCount(ctx context.Context) (int64, error) {
	var n int64
	err := d.conn.QueryRow(ctx, queueCountQuery).Scan(&n)
	return n, err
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
		if err := rows.Scan(&r.QueryID, &r.Calls, &r.TotalExecTime, &r.Rows, &r.SharedBlksRead, &r.SharedBlksHit, &r.SharedBlkReadTime, &r.IOTime, &r.ParallelWorkers, &r.WALBytes, &r.Query); err != nil {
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

func (d *pgxStatsDB) meaningGraphs(ctx context.Context, kinds meaningGraphKinds) (meaningGraphsReading, error) {
	return readMeaningGraphs(ctx, d.conn, kinds)
}

// relationBlocks reads under limits of the server's own: a context that ends closes the connection, which the
// window's other readings share, and the size of a relation waits for a lock on it.
func (d *pgxStatsDB) relationBlocks(ctx context.Context) (pgBlocksReading, error) {
	var r pgBlocksReading
	err := pgx.BeginFunc(ctx, d.conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local statement_timeout = '8s'; set local lock_timeout = '2s'`); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select concat(stats_reset, ' ', pg_catalog.pg_postmaster_start_time()), (select concat(stats_reset) from pg_stat_statements_info)
from pg_catalog.pg_stat_database where datname = current_database()`).Scan(&r.since, &r.statementsSince); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `with t as materialized (
  select s.*, c.reltoastrelid as toast, case when p.oid <> s.relid then p.relname else '' end as root
  from pg_catalog.pg_statio_user_tables s
  join pg_catalog.pg_class c on c.oid = s.relid
  join pg_catalog.pg_class p on p.oid = coalesce(pg_catalog.pg_partition_root(s.relid)::oid, s.relid)
  where s.schemaname = 'public'
), b as (
  select relid as oid, relname, root, $2::text as part, '' as index, '' as method, heap_blks_read as read, heap_blks_hit as hit, pg_catalog.pg_relation_size(relid) as size from t
  union all
  select toast, relname, root, $3::text, '', '', toast_blks_read + coalesce(tidx_blks_read, 0), toast_blks_hit + coalesce(tidx_blks_hit, 0),
    pg_catalog.pg_relation_size(toast) + pg_catalog.pg_indexes_size(toast) from t where toast <> 0
  union all
  select i.indexrelid, t.relname, t.root, $4::text, i.indexrelname, a.amname, i.idx_blks_read, i.idx_blks_hit, pg_catalog.pg_relation_size(i.indexrelid)
  from pg_catalog.pg_statio_user_indexes i join t on t.relid = i.relid
  join pg_catalog.pg_class c on c.oid = i.indexrelid join pg_catalog.pg_am a on a.oid = c.relam
)
select oid, relname, root, part, index, method, (coalesce(read, 0) * $1::bigint)::bigint, coalesce(hit, 0)::bigint, coalesce(size, 0)::bigint from b`,
			prewarmBlockBytes, blocksPartTable, blocksPartLongTexts, blocksPartIndex)
		if err != nil {
			return err
		}
		r.relations, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (relationBlocks, error) {
			var b relationBlocks
			err := row.Scan(&b.oid, &b.Table, &b.Of, &b.Part, &b.Index, &b.Method, &b.ReadBytes, &b.Hits, &b.SizeBytes)
			return b, err
		})
		return err
	})
	return r, err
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

func (d *pgxStatsDB) activity(ctx context.Context) (pgActivitySample, error) {
	rows, err := d.conn.Query(ctx, `select coalesce(wait_event_type, ''), count(*)::int, (count(*) filter (where wait_event = 'ClientWrite'))::int from pg_catalog.pg_stat_activity
where state = 'active' and application_name is distinct from $1
group by 1`, pgStatementsApplication)
	if err != nil {
		return pgActivitySample{}, err
	}
	defer rows.Close()
	s := pgActivitySample{At: time.Now().UTC(), Waiting: map[string]int{}}
	for rows.Next() {
		var kind string
		var n, sending int
		if err := rows.Scan(&kind, &n, &sending); err != nil {
			return pgActivitySample{}, err
		}
		s.Active, s.Sending = s.Active+n, s.Sending+sending
		if kind != "" {
			s.Waiting[kind] = n
		}
	}
	return s, rows.Err()
}

// sampleActivity counts the active backends once an interval, on a connection of its own: a read of
// pg_locks can take longer than the interval.
func sampleActivity(ctx context.Context, url string, from, to time.Time, interval time.Duration, lg *log.Logger) *pgActivityWindow {
	a := &pgActivityWindow{IntervalS: interval.Seconds(), Samples: []pgActivitySample{}}
	const name = "pg-statements activity"
	db, err := openPGStats(ctx, url)
	if err != nil {
		lg.Printf("%s: its connection failed: %v", name, err)
		a.Failures = 1
		return a
	}
	defer db.close()
	a.Failures = poll(ctx, from, to, interval, name, lg, func(context.Context) error {
		read, cancel := context.WithTimeout(context.Background(), pgLockReadTimeout)
		defer cancel()
		s, err := db.activity(read)
		if err != nil {
			return err
		}
		a.Samples = append(a.Samples, s)
		return nil
	})
	return a
}

const (
	pgIOReadBytes = "read_bytes"
	pgIOOpBytes   = "op_bytes"
)

func pgIOBytesSource(cols []string) string {
	switch {
	case slices.Contains(cols, pgIOReadBytes):
		return pgIOReadBytes
	case slices.Contains(cols, pgIOOpBytes):
		return pgIOOpBytes
	}
	return ""
}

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

const pgIORelationObject = "relation"

func derefOr(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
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
	top              int
	interval         time.Duration
	activityInterval time.Duration
	window           time.Duration
	windowStart      func() (time.Time, bool)
	hotSet           []string
	searchStatements []*regexp.Regexp
	meaningGraphs    meaningGraphKinds
	pg               string
	counting         context.Context
	queued           chan<- pgQueueCount
	lg               *log.Logger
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
	ioCols, err := db.relationColumns(setup, "pg_stat_io")
	if err != nil {
		return out, err
	}
	bytesSource := pgIOBytesSource(ioCols)
	if out.IOTimed, out.ParallelWorkersCounted, err = db.statementTimings(setup); err != nil {
		return out, err
	}
	cancel()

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
	startWrites := readPGWrites(edge, db, opt.lg)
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
	startBlocks := pgBlocksAt(edge, db, "start")

	start := time.Now()
	until := start.Add(365 * 24 * time.Hour)
	if opt.window > 0 {
		until = start.Add(opt.window)
	}
	sampler, counting, to, queued := &queueSampler{}, ctx, until, make(chan pgQueueCount, 1)
	sent := chan<- pgQueueCount(queued)
	if opt.counting != nil {
		counting, to, sent = opt.counting, start.Add(365*24*time.Hour), opt.queued
	}
	go func() { sent <- sampler.loop(counting, opt.pg, start, to, opt.lg) }()
	samples := make([]pgLockSample, 0, 1024)
	active := make(chan *pgActivityWindow, 1)
	go func() { active <- sampleActivity(ctx, opt.pg, start, until, opt.activityInterval, opt.lg) }()
	out.LockSampleFailures = poll(ctx, start, until, opt.interval, "pg-statements lock waits", opt.lg, func(context.Context) error {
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
	out.Activity = <-active
	if opt.counting == nil {
		out.QueueCount = new(<-queued)
	}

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
	out.Writes = pgWritesBetween(startWrites, readPGWrites(end, db, opt.lg))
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
	out.StatementsStart, out.StatementsEnd = searches(startStatements), searches(endStatements)
	if opt.searchStatements != nil {
		out.SearchStatements = &pgSearchStatements{Statements: matchingStatements(startStatements, endStatements, opt.searchStatements)}
		for _, re := range opt.searchStatements {
			out.SearchStatements.Patterns = append(out.SearchStatements.Patterns, re.String())
		}
	}
	out.QueueCountStatements = matchingStatements(startStatements, endStatements, []*regexp.Regexp{queueCountStatement})
	out.RecountStatements = recountStatementsIn(startStatements, endStatements)
	out.JoinStatements = matchingStatements(startStatements, endStatements, []*regexp.Regexp{indexJoinStatement})
	out.BlocksRead = pgBlocksBetween(startBlocks, pgBlocksAt(end, db, "end"), startStatements, endStatements, startTiming && endTiming)
	out.BlocksRead.StatementsPartial = partial && out.BlocksRead.StatementsUnread == ""
	out.EndedAt = time.Now().UTC()
	out.WindowS = out.EndedAt.Sub(out.StartedAt).Seconds()
	if opt.counting != nil {
		out.QueueCount = new(sampler.through(out.EndedAt))
	}
	return out, nil
}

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
	countOut := fs.String("queue-count-out", "", "where the count of search_items_queue goes once it ends: with it, the count goes on past the window's end, which the first SIGTERM or SIGINT ends, until the second, and this file holds its every second from the window's start (default: none, the count ends with the window)")
	meta := fs.String("meta", "", "the run's meta.json, whose window_start loadgen run writes before its window opens: the start edge is read at that time, so the warm-up's statements are out (without it, at once: for a harness whose run writes its meta.json on another machine)")
	hotSetFile := fs.String("hot-set-relations", "", "file of relation names, one a line (# begins a comment), whose sizes are read at the window's start into hot_set (default: none)")
	searchFile := fs.String("search-statements", "", "file of regular expressions (RE2), one a line (# begins a comment), any of which matches the normalized text of a statement of the search route: every such statement of the window goes into search_statements, however low it ranks (default: none)")
	activityInterval := fs.Duration("activity-interval", pgActivityInterval, "how often pg_stat_activity's active backends are counted by wait-event type into activity")
	meaningGraphs := fs.Bool("meaning-graphs", false, "read at the window's start and at its end whether each meaning graph is walkable at the -bound given (loadgen graph-walkable's reading), into meaning_graphs")
	meaningBounds := meaningBoundsFlag{}
	fs.Var(meaningBounds, "bound", "with -meaning-graphs, a kind's exact-read bound, KIND>N or KIND>=N, repeated or comma-separated, as loadgen graph-walkable's -bound (required with -meaning-graphs)")
	graphKindsFile := fs.String("graph-kinds", "", "with -meaning-graphs, loadgen meaning-bounds -out's JSON record of each kind's key, column, predicate and bound (required with -meaning-graphs)")
	var pg, pgFile string
	var pgGiven argvFlag
	pgGiven.register(fs, "pg", &pg, pgValueRefusal, "direct Postgres URL of the step's database, with no password in it (required, or -pg-file)")
	fs.StringVar(&pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen pg-statements -step <step dir> (-pg <postgres url> | -pg-file <path>) [-meta <step>/meta.json] [-top <n>] [-interval <duration>] [-activity-interval <duration>] [-window <duration>] [-queue-count-out <file>] [-hot-set-relations <file>] [-search-statements <file>] [-meaning-graphs -bound <KIND>N|KIND>=N>... -graph-kinds <file>]")
		_, _ = fmt.Fprintln(fs.Output(), "Reads every row of "+pgStatementsExtension+" and pg_stat_io at the window's start (-meta's window_start), samples the lock waits of")
		_, _ = fmt.Fprintln(fs.Output(), "pg_locks and the active backends of pg_stat_activity, and on SIGTERM reads every row again and writes the")
		_, _ = fmt.Fprintln(fs.Output(), "ranked increases, those waits and backends and pg_stat_io's reads over the window as "+pgStatementsFileName+";")
		_, _ = fmt.Fprintln(fs.Output(), "neither view is reset: the end read minus the start read is what a reset at the window's start would read.")
		_, _ = fmt.Fprintln(fs.Output(), `
pg-statements.json fields:
  database, server_version, extension, extension_version, started_at, ended_at,
  window_s, statements, statements_partial, lock_samples, lock_sample_failures,
  lock_interval_s, lock_wait_source, lock_waits, io, database_bytes, shared_buffers_bytes,
  extensions, activity, queue_count, queue_count_statements,
  recount_statements, join_statements, writes, blocks_read, io_timed (track_io_timing), parallel_workers_counted
  (PostgreSQL 18), lock_ms_by_queryid (the samples in which a statement waited for a
  lock, each counted as one interval), statements_start and statements_end (the
  statements that search, at each edge of the window), with -hot-set-relations,
  hot_set, with -search-statements, search_statements and, with -meaning-graphs,
  meaning_graphs.
  Each statements entry has queryid, query, calls_increase, total_exec_time_increase,
  rows_increase, shared_blks_read_increase, shared_blks_hit_increase, wal_bytes_increase and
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
  every -activity-interval from the window's start on a connection of its own: at, active (the
  backends of every database in state active, those of pg-statements left out) and waiting
  (those of them waiting, by wait_event_type; an active backend with none waits on nothing).
  A login without pg_read_all_stats reads no state of another login's backends, which then
  count for none.
  search_statements is patterns (the -search-statements expressions) and statements, every
  statement of the window whose text one of them matches, in the form of statements.
  queue_count is the count of search_items_queue once a second from the window's start, on a
  connection of its own, one count at a time: table, table_missing (the database holds no
  such table, so nothing was counted), lost (why the count's readings are lost, where its
  connection or its read of the catalogue failed; the watcher goes on), interval_s, seconds
  (at, the second a count started, and count), missed (each second that came while the count
  before had not ended, so no count started) and failures (counts that failed). The count
  running when the window ends is dropped. queue_count_statements is every statement of the
  window whose text is that count's, in the form of statements. recount_statements is, in the
  same form, coverage, the statements of the server's recount of the coverage counts, and
  upkeep, those of the search upkeep's daily recount; pg_stat_statements adds a statement
  when it ends, so one that still runs at the window's end is not in it. join_statements is, in
  the same form, the statement in which the server joins parts of a keyword index.
  writes is the window's rows_inserted, rows_updated and rows_deleted of the database
  (pg_stat_database), instance_wal_bytes, the WAL of every database of the instance, and
  statements_wal_bytes, the WAL of this database's own statements (pg_stat_statements), and
  the instance's checkpoints_timed and checkpoints_requested (pg_stat_checkpointer), the
  second the ones that its log's size or a command asked for sooner; null
  where a read failed, which the log names. `+searchRecordsFile+`, beside this file, is one row
  for each row of search_records in the window: `+strings.Join(searchRecordsColumns, ", ")+`,
  each step as its name, its microseconds and its outcome, with no words, filters or caller;
  quoted_parts counts the words' parts in quotes, phrase_parts those of two or more words, and
  the step of a search's parallel helpers with asked=, those it wanted, and opened=, those that
  got a connection; degraded and degraded_cause are empty for an answer that was not marked, and
  where the table has no such columns.
  `+lateJobsStartFile+` and `+lateJobsEndFile+`, beside this file, are loadgen late-jobs' counts of the
  overdue background work, each on a connection of its own: the first as soon as -meta names the
  window's start, so that it costs the window little, and the second once this file is written. A
  count that failed holds unread, its error.
  blocks_read is relations, what each table of schema public (part "table"), its long texts
  (TOAST with its index) and each of its indexes read from outside shared_buffers in the window:
  read_bytes, hits (blocks found in shared_buffers), size_bytes at the window's end, of (the
  partitioned table that it is a part of) and, where it has no difference, unread; a relation
  that read nothing stands only for `+strings.Join(blocksTables, ", ")+`.
  Linux's cache may have held a block that was read, so it is no proof of a disk read. Its
  statements are the `+strconv.Itoa(pgTopBlocksStatements)+` that read the most blocks: queryid, name (none where the report
  knows the statement by no name), calls, blocks_read and ms_each_block (only with
  track_io_timing on). unread and statements_unread say why a list is missing: a reading that
  failed, or counts that began anew in the window.
  With -queue-count-out, the count goes on after the window's end, on the same connection and
  at the same rate, until a second SIGTERM or SIGINT, and that file holds queue_count's fields
  over the whole count, window_end (the window's ended_at) and ended_at (the count's end);
  queue_count above keeps the window's seconds alone.
  hot_set is at (when the sizes were read), relations (name, bytes from pg_relation_size and
  total_bytes from pg_total_relation_size, which holds a table's indexes and TOAST),
  total_bytes (the relations' total_bytes summed) and missing (each listed name the
  database holds no relation of).
  meaning_graphs is start and end, each loadgen graph-walkable's reading without -wait at
  the -bound and -graph-kinds given (see loadgen graph-walkable -h for its fields); a reading
  that failed, or that found copies of a kind -bound names no bound for, is recorded with no graph and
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
	case !*meaningGraphs && *graphKindsFile != "":
		return errors.New("-graph-kinds is the kind record of -meaning-graphs, which is not given")
	}
	var meaningKinds meaningGraphKinds
	if *meaningGraphs {
		var err error
		if meaningKinds, err = readMeaningGraphKindsFile(*graphKindsFile, meaningBounds); err != nil {
			return err
		}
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

	signals, stopSignals := pgStatementsSignals()
	defer stopSignals()
	ctx, endWindow := context.WithCancel(context.Background())
	defer endWindow()
	var counting context.Context
	endCount := context.CancelFunc(func() {})
	queued := make(chan pgQueueCount, 1)
	if *countOut != "" {
		counting, endCount = context.WithCancel(context.Background())
		defer endCount()
	}
	go func() {
		select {
		case <-signals:
			endWindow()
		case <-ctx.Done():
			return
		}
		if counting == nil {
			return
		}
		select {
		case <-signals:
			endCount()
		case <-counting.Done():
		}
	}()
	connect, cancel := context.WithTimeout(ctx, pgReadTimeout)
	defer cancel()
	db, err := openPGStats(connect, pg)
	if err != nil {
		return err
	}
	defer db.close()

	windowStart := func() (time.Time, bool) { return time.Time{}, true }
	if *meta != "" {
		windowStart = pgStatementsWindowStart(*meta)
	}
	lateAtStart := make(chan struct{})
	countAtStart := sync.OnceFunc(func() {
		go func() {
			defer close(lateAtStart)
			recordLateJobs(filepath.Join(*step, lateJobsStartFile), pg, lg)
		}()
	})
	opt := pgStatementsOptions{top: *top, interval: *interval, activityInterval: *activityInterval, window: *window,
		windowStart: func() (time.Time, bool) {
			ws, known := windowStart()
			if known {
				countAtStart()
			}
			return ws, known
		}, hotSet: hotSet, searchStatements: search, pg: pg, counting: counting, queued: queued, lg: lg}
	if *meaningGraphs {
		opt.meaningGraphs = meaningKinds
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
	records, recordsCancel := context.WithTimeout(context.Background(), pgReadTimeout)
	n, err := writeSearchRecords(records, db, *step, f.StartedAt, f.EndedAt)
	recordsCancel()
	lg.Printf("search records of the window in %s: %d (error: %v)", searchRecordsFile, n, err)
	<-lateAtStart
	recordLateJobs(filepath.Join(*step, lateJobsEndFile), pg, lg)
	if counting == nil {
		return nil
	}
	all := pgQueueCountThrough{pgQueueCount: <-queued, WindowEnd: f.EndedAt, EndedAt: time.Now().UTC()}
	if err := writeIndentedJSON(*countOut, all); err != nil {
		return err
	}
	lg.Printf("wrote %s: %d counts of %s from the window's start to %s, %d missed", *countOut, len(all.Seconds), queueCountTable,
		all.EndedAt.Format(time.RFC3339), len(all.Missed))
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

type pgStatementReading struct {
	QueryID           int64   `json:"queryid"`
	Calls             int64   `json:"calls"`
	TotalExecTime     float64 `json:"total_exec_time"`
	Rows              int64   `json:"rows"`
	SharedBlksRead    int64   `json:"shared_blks_read"`
	SharedBlksHit     int64   `json:"shared_blks_hit"`
	SharedBlkReadTime float64 `json:"shared_blk_read_time"`
	Query             string  `json:"query"`

	IOTime          float64 `json:"io_time"`
	ParallelWorkers int64   `json:"parallel_workers"`
	WALBytes        int64   `json:"wal_bytes,omitempty"`
	SearchKind      string  `json:"search_kind,omitempty"`
}

func (r pgStatementReading) classified() pgStatementReading {
	r.SearchKind = searchKindOf(r.Query)
	if text := []rune(r.Query); len(text) > pgStatementTextMax {
		r.Query = string(text[:pgStatementTextMax])
	}
	return r
}

// searches are the readings that searchCosts reads: the file holds these alone, since the readings
// of every statement at both edges are megabytes.
func searches(readings []pgStatementReading) []pgStatementReading {
	return slices.DeleteFunc(append([]pgStatementReading{}, readings...), func(r pgStatementReading) bool { return r.SearchKind == "" })
}

var pgStatementColumnsCSV = []string{"queryid", "calls", "total_exec_time", "rows", "shared_blks_read", "shared_blks_hit", "shared_blk_read_time", "query"}

const pgParallelWorkersColumn = "parallel_workers_launched"

func pgStatementsWindowQuery(columns []string) string {
	ioTime, workers, wal := "0::float8", "0::bigint", "0::bigint"
	var timed []string
	for _, c := range columns {
		switch {
		case strings.HasSuffix(c, "blk_read_time"), strings.HasSuffix(c, "blk_write_time"):
			timed = append(timed, c)
		case c == pgParallelWorkersColumn:
			workers = "sum(" + c + ")"
		case c == "wal_bytes":
			wal = "sum(wal_bytes)::bigint"
		}
	}
	if len(timed) > 0 {
		ioTime = "sum(" + strings.Join(timed, " + ") + ")"
	}
	return "select queryid, sum(calls) as calls, sum(total_exec_time) as total_exec_time, sum(rows) as rows, " +
		"sum(shared_blks_read) as shared_blks_read, sum(shared_blks_hit) as shared_blks_hit, " +
		"sum(shared_blk_read_time) as shared_blk_read_time, " + ioTime + " as io_time, " +
		workers + " as parallel_workers, " + wal + " as wal_bytes, min(query) as query\nfrom " + pgStatementsExtension +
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
		readTime, err7 := strconv.ParseFloat(rec[6], 64)
		if err := errors.Join(err1, err2, err3, err4, err5, err6, err7); err != nil {
			return nil, fmt.Errorf("statements CSV row %d: %w", i+1, err)
		}
		rows = append(rows, pgStatementReading{QueryID: qid, Calls: calls, TotalExecTime: total,
			Rows: nrows, SharedBlksRead: read, SharedBlksHit: hit, SharedBlkReadTime: readTime, Query: rec[7]})
	}
	return rows, nil
}

type rankedStatement struct {
	QueryID                   int64   `json:"queryid"`
	Query                     string  `json:"query"`
	CallsIncrease             int64   `json:"calls_increase"`
	TotalExecTimeIncrease     float64 `json:"total_exec_time_increase"`
	RowsIncrease              int64   `json:"rows_increase"`
	SharedBlksReadIncrease    int64   `json:"shared_blks_read_increase"`
	SharedBlksHitIncrease     int64   `json:"shared_blks_hit_increase"`
	SharedBlkReadTimeIncrease float64 `json:"shared_blk_read_time_increase"`
	WALBytesIncrease          int64   `json:"wal_bytes_increase,omitempty"`
}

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

func topStatementsByIncrease(start, end []pgStatementReading, deallocRose bool, top int) (ranked []rankedStatement, partial bool) {
	startByID := sumStatementsByQueryID(start)
	for _, e := range sumStatementsByQueryID(end) {
		base := startByID[e.QueryID]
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
			WALBytesIncrease:          e.WALBytes - base.WALBytes,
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
		agg.SharedBlkReadTime += s.SharedBlkReadTime
		agg.IOTime += s.IOTime
		agg.ParallelWorkers += s.ParallelWorkers
		agg.WALBytes += s.WALBytes
		if agg.Query == "" {
			agg.Query, agg.SearchKind = s.Query, s.SearchKind
		}
		out[s.QueryID] = agg
	}
	return out
}
