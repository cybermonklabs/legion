package tablecensus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/tablecensus/censusstore"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// controlEnv names the negative control a run of these tests makes. This file reads it and no
// other file of the package does: no non-test file of internal/dispatch reads the environment.
const controlEnv = "TABLECENSUS_TEST_CONTROL"

// The negative controls, each a census with one of its seams set against what a test asserts.
const (
	// skipAndDuplicate leaves skippedTable out of each pass's tables and lists repeatedTable
	// twice (the listed seam): the census test must fail naming both.
	skipAndDuplicate = "skip-and-duplicate"
	// servedRegardless reports every pass as having served its day, whatever happened (the
	// reported seam): the census test must fail naming the day whose pass failed.
	servedRegardless = "served-regardless"
	// noLockTimeout sets the census's lock_timeout to 0, which is no bound: the lock test must
	// fail naming census_locked.
	noLockTimeout = "no-lock-timeout"
	// totalShort makes each pass's total line read totalShortBy bytes less than
	// pg_database_size (totalRow): the census test must fail on requireTheTables's total message,
	// naming the first day it compares.
	totalShort = "total-short"
)

// The tables the skip-and-duplicate control leaves out and lists twice, two of Dispatch's own.
const (
	skippedTable  = "public.issues"
	repeatedTable = "public.comments"
)

// control is the negative control this run makes, or "" for none. A value that names no control
// fails the test, so a mistyped control is never read as a run that passed.
func control(t *testing.T) string {
	t.Helper()
	value := os.Getenv(controlEnv)
	switch value {
	case "", skipAndDuplicate, servedRegardless, noLockTimeout, totalShort:
		return value
	}
	t.Fatalf("%s=%q names no control of this package: want %q, %q, %q or %q", controlEnv, value,
		skipAndDuplicate, servedRegardless, noLockTimeout, totalShort)
	return ""
}

// errListRefused is the failure a refusingDB gives a list read while its switch is on.
var errListRefused = errors.New("the test refuses this list read")

// refusingDB is the DB a census loop of the census test reads through: its process's pool, every
// list read of whose transactions fails while refuse is on. The switch is shared by every loop of
// the test, so whichever loop takes the lease at a tick, and any that takes it after, fails. short
// is the total-short control's switch, set for the whole run (process.census), and totals is the
// test's note of each of the census's reads of the total (totalRow).
type refusingDB struct {
	DB
	refuse *atomic.Bool
	short  bool
	totals *totalReads
}

func (db refusingDB) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := db.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return refusingTx{Tx: tx, refuse: db.refuse, short: db.short, totals: db.totals}, nil
}

// refusingTx is a transaction of a refusingDB.
type refusingTx struct {
	pgx.Tx
	refuse *atomic.Bool
	short  bool
	totals *totalReads
}

// Query refuses each query while refuse is on: the list read is the census's one Query, and each
// of its other reads is a QueryRow (censusstore.List).
func (tx refusingTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if tx.refuse.Load() {
		return nil, errListRefused
	}
	return tx.Tx.Query(ctx, sql, args...)
}

// QueryRow hands the total read, the census's one statement that reads pg_database_size
// (censusstore.ReadTotal), a totalRow, and every other read its row as Postgres sends it.
func (tx refusingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	row := tx.Tx.QueryRow(ctx, sql, args...)
	if !strings.Contains(sql, "pg_database_size") {
		return row
	}
	return totalRow{Row: row, ctx: ctx, tx: tx.Tx, short: tx.short, totals: tx.totals}
}

// totalShortBy is how much less than pg_database_size the total-short control makes a total line
// read: a mebibyte, more than the init file and the slack (requireTheTables) together.
const totalShortBy = 1 << 20

// totalRow is the row of the census's total read. Its Scan scans the row as Postgres sent it, and
// then reads the bytes of every relation (relationBytes) in the next statement of the same
// transaction: the total Postgres sent less those bytes is the bytes outside every relation that
// the census's total counted (readOutsideNow), which say whether the relation cache init file was
// in it (initFile.presentAt). Under the total-short control it then lowers the census's total by
// totalShortBy. It notes the total as the census's line will read it and those outside bytes in
// totals.
type totalRow struct {
	pgx.Row
	ctx    context.Context
	tx     pgx.Tx
	short  bool
	totals *totalReads
}

func (r totalRow) Scan(dest ...any) error {
	if err := r.Row.Scan(dest...); err != nil {
		return err
	}
	var total *int64
	for _, into := range dest {
		if bytes, ok := into.(*int64); ok {
			total = bytes
		}
	}
	if total == nil {
		return errors.New("the test finds no int64 total among what the census's total read scans into")
	}
	var relations int64
	if err := r.tx.QueryRow(r.ctx, relationBytes).Scan(&relations); err != nil {
		return fmt.Errorf("the test's read of every relation's bytes after the census's total read: %w", err)
	}
	outside := *total - relations
	if r.short {
		*total -= totalShortBy
	}
	r.totals.note(totalRead{total: *total, outside: outside})
	return nil
}

// totalReads is the test's note of each of the census's reads of the total (totalRow), oldest
// first. The census test owns it, and the refusingDB of every one of its census loops notes into
// it.
type totalReads struct {
	mu    sync.Mutex
	reads []totalRead
}

// totalRead is one read of the total: the total as the census's line reads it, and the bytes
// outside every relation that the total Postgres sent counted.
type totalRead struct {
	total, outside int64
}

func (r *totalReads) note(read totalRead) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads = append(r.reads, read)
}

// newest is the newest read whose total is total, and whether there is one.
func (r *totalReads) newest(total int64) (totalRead, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.reads) - 1; i >= 0; i-- {
		if r.reads[i].total == total {
			return r.reads[i], true
		}
	}
	return totalRead{}, false
}

// skipOneRepeatOne is the listed seam of the skip-and-duplicate control: the tables the list read
// named, without skippedTable and with repeatedTable twice.
func skipOneRepeatOne(tables []censusstore.Table) []censusstore.Table {
	kept := make([]censusstore.Table, 0, len(tables)+1)
	for _, listed := range tables {
		switch listed.Schema + "." + listed.Name {
		case skippedTable:
			continue
		case repeatedTable:
			kept = append(kept, listed)
		}
		kept = append(kept, listed)
	}
	return kept
}

// process is one envoy-dispatch process of the census test: its store, its lease pool, that lease
// pool's connections for flushProcesses to flush, and the log its census loop writes to.
type process struct {
	database   *store.Store
	leases     *store.LeasePool
	leaseConns *pgxpool.Pool
	log        *logtest.Buffer
}

func newProcess(t *testing.T, database *store.Store) process {
	t.Helper()
	return process{database: database, leases: storetest.Leases(t, database.Pool),
		leaseConns: storetest.RawLeases(t, database.Pool), log: &logtest.Buffer{}}
}

// census is the census this process's loop runs: Run's, reading through refuse's wrap of the
// process's pool, which notes each of its reads of the total in totals, and writing its lines to
// log, with the run's control set on it.
func (p process) census(ctrl string, refuse *atomic.Bool, totals *totalReads, log io.Writer) *census {
	db := refusingDB{DB: p.database.Pool, refuse: refuse, short: ctrl == totalShort, totals: totals}
	c := newCensus(db, slog.New(slog.NewJSONHandler(log, nil)))
	switch ctrl {
	case skipAndDuplicate:
		c.listed = skipOneRepeatOne
	case servedRegardless:
		c.reported = func(bool) bool { return true }
	}
	return c
}

// loops is the census loops of one test on one fake clock.
type loops struct {
	t    *testing.T
	fake *clocktest.Fake
	// started counts the loops started, and running those of them whose context no cut ended.
	started, running int
	// cutDay is the day whose first total line, of all the loops' lines, ends the context of the
	// loop that writes it (cuttingLog).
	cutDay string
	// cutOnce makes that one cut; cut is closed once it is made, and cutEnded is the ended channel
	// of the loop it ended.
	cutOnce  sync.Once
	cut      chan struct{}
	cutEnded <-chan struct{}
}

// newLoops is the census loops of one test on a fake clock that reads start, of which the one that
// writes the first total line of cutDay has its context ended there.
func newLoops(t *testing.T, start time.Time, cutDay string) *loops {
	return &loops{t: t, fake: clocktest.New(start), cutDay: cutDay, cut: make(chan struct{})}
}

// start runs p's census loop on the fake, with the run's control, refuse's switch and the test's
// totals set on it (process.census), until the test ends, when it is stopped and waited for, or
// until its log cuts it (cuttingLog). The cleanup is registered after the store the loop reads
// through was opened, so it runs before that store closes.
func (l *loops) start(p process, ctrl string, refuse *atomic.Bool, totals *totalReads) {
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	c := p.census(ctrl, refuse, totals, &cuttingLog{loops: l, log: p.log, cancel: cancel, ended: ended})
	go func() {
		defer close(ended)
		c.run(ctx, l.fake, p.leases)
	}()
	l.started++
	l.running++
	loop := l.started
	l.t.Cleanup(func() {
		cancel()
		testwait.Receive(l.t, fmt.Sprintf("census loop %d to return once its context ended", loop), ended)
	})
}

// cuttingLog is the log a census loop of the census test writes to: its process's log, which
// ends the loop's context as the loop writes the first total line of the loops' cutDay, as a
// shutdown that arrives after the pass wrote that line and before duty records the day. Only the
// first such line of all the loops makes the cut, so any later pass of that day writes its lines
// whole. slog's JSON handler writes each line in one write.
type cuttingLog struct {
	loops  *loops
	log    *logtest.Buffer
	cancel context.CancelFunc
	ended  <-chan struct{}
}

func (w *cuttingLog) Write(p []byte) (int, error) {
	written, err := w.log.Write(p)
	line := string(p)
	if strings.Contains(line, `"msg":"`+TotalMsg+`"`) && strings.Contains(line, `"day":"`+w.loops.cutDay+`"`) {
		w.loops.cutOnce.Do(func() {
			w.cancel()
			w.loops.cutEnded = w.ended
			close(w.loops.cut)
		})
	}
	return written, err
}

// ticked waits until the tick of every running loop at the fake's present has returned: a loop
// arms its next tick, an interval on, only once the work of the tick before it is done.
func (l *loops) ticked() {
	l.t.Helper()
	now := l.fake.Now()
	l.fake.AwaitArmedCountAt(l.t, fmt.Sprintf("the next tick of each of %d census loops, once its tick at %s returned",
		l.running, now.Format(time.RFC3339)), now.Add(Interval), l.running)
}

// advance moves the fake an hour, which ticks every loop once, and waits for those ticks.
func (l *loops) advance() {
	l.t.Helper()
	l.fake.Advance(Interval)
	l.ticked()
}

// cutAndTicked moves the fake an hour, which ticks every loop once and makes the cut
// (cuttingLog), waits for the loop the cut ended to return, and then for the ticks of the loops
// still running, which no longer count that one.
func (l *loops) cutAndTicked() {
	l.t.Helper()
	l.fake.Advance(Interval)
	testwait.Receive(l.t, "a census loop to write the first total line of "+l.cutDay+", which ends its context", l.cut)
	testwait.Receive(l.t, "the census loop whose context the first total line of "+l.cutDay+" ended to return", l.cutEnded)
	l.running--
	l.ticked()
}

// idlePool is a pool whose idle connections a test can take: *store.Pool and *pgxpool.Pool.
type idlePool interface {
	AcquireAllIdle(ctx context.Context) []*pgxpool.Conn
}

// flushNow is the statement flushStatistics runs on each idle connection, and the last the test
// runs on a connection it holds itself before it lets that connection go.
const flushNow = `select pg_stat_force_next_flush()`

// flushStatistics makes every idle connection of pools flush the statistics it holds, which a
// backend otherwise flushes up to 10 s after it goes idle: pg_stat_force_next_flush() makes it
// flush them as the statement's transaction ends, before it answers. Once a loop's tick has
// returned every connection the census read through and its lease's connection are idle, so no
// write or read of the census's waits to change what pg_stat_all_tables reads.
func flushStatistics(t *testing.T, pools ...idlePool) {
	t.Helper()
	ctx := context.Background()
	for _, pool := range pools {
		for _, conn := range pool.AcquireAllIdle(ctx) {
			_, err := conn.Exec(ctx, flushNow)
			conn.Release()
			if err != nil {
				t.Fatalf("flush a connection's statistics: %v", err)
			}
		}
	}
}

// flushProcesses is flushStatistics of every pool of processes: the census's and the lease's.
func flushProcesses(t *testing.T, processes ...process) {
	t.Helper()
	for _, p := range processes {
		flushStatistics(t, p.database.Pool, p.leaseConns)
	}
}

// text is the string line holds at key, or "".
func text(line map[string]any, key string) string {
	value, _ := line[key].(string)
	return value
}

// number is the number line holds at key, failing t when it holds none.
func number(t *testing.T, line map[string]any, key string) int64 {
	t.Helper()
	value, ok := line[key].(float64)
	if !ok {
		t.Fatalf("the line %v holds no number %s", line, key)
	}
	return int64(value)
}

// tableName is the schema-qualified name of the table a table line names.
func tableName(line map[string]any) string {
	return text(line, "schema") + "." + text(line, "table")
}

// dayLines is every line of logs whose day is day, each log's in the order it holds them.
func dayLines(t *testing.T, day string, logs ...*logtest.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, log := range logs {
		for _, line := range logtest.JSONLines(t, log.String()) {
			if text(line, "day") == day {
				lines = append(lines, line)
			}
		}
	}
	return lines
}

// set is the lines of one pass: its table lines and its total line.
type set struct {
	pass   string
	tables []map[string]any
	total  map[string]any
}

// oneSet is the one set of lines the loops whose logs these are logged for day between them:
// every table and total line of the day is one pass's, and that pass wrote its total line.
func oneSet(t *testing.T, day string, logs ...*logtest.Buffer) set {
	t.Helper()
	passes := map[string]*set{}
	for _, line := range dayLines(t, day, logs...) {
		msg := text(line, "msg")
		if msg != TableMsg && msg != TotalMsg {
			continue
		}
		pass := text(line, "pass")
		if passes[pass] == nil {
			passes[pass] = &set{pass: pass}
		}
		if msg == TableMsg {
			passes[pass].tables = append(passes[pass].tables, line)
		} else {
			passes[pass].total = line
		}
	}
	switch len(passes) {
	case 0:
		t.Fatalf("no census loop logged a set of lines for %s: no pass served the day", day)
	case 1:
	default:
		t.Fatalf("the census loops logged table or total lines of %d passes for %s, want one set between them: %v",
			len(passes), day, slices.Sorted(maps.Keys(passes)))
	}
	for _, only := range passes {
		if only.total == nil {
			t.Fatalf("pass %s of %s logged %d table lines and no %s line: the day has no whole set",
				only.pass, day, len(only.tables), TotalMsg)
		}
		return *only
	}
	return set{}
}

// requireTheNames fails t unless lines, the table lines of pass of day, name each table of want
// once and no other table.
func requireTheNames(t *testing.T, day, pass string, lines []map[string]any, want []string) {
	t.Helper()
	counts := map[string]int{}
	for _, line := range lines {
		counts[tableName(line)]++
	}
	var missing, unknown, repeated []string
	for _, table := range want {
		if counts[table] == 0 {
			missing = append(missing, table)
		}
	}
	for table, count := range counts {
		if !slices.Contains(want, table) {
			unknown = append(unknown, table)
		}
		if count > 1 {
			repeated = append(repeated, fmt.Sprintf("%s (%d lines)", table, count))
		}
	}
	if len(missing)+len(unknown)+len(repeated) == 0 {
		return
	}
	t.Fatalf("the lines of %s's pass %s leave out %s, name %s, which pg_class does not list, and name %s more than once; want each of the %d tables pg_class lists named once",
		day, pass, names(missing), names(unknown), names(repeated), len(want))
}

// names is tables sorted and joined, or "none".
func names(tables []string) string {
	if len(tables) == 0 {
		return "none"
	}
	return strings.Join(slices.Sorted(slices.Values(tables)), ", ")
}

// sizes is the six values of a table's line.
type sizes struct {
	total, heap, index, toast, live, dead int64
}

// lineSizes is the six values of a table's line.
func lineSizes(t *testing.T, line map[string]any) sizes {
	t.Helper()
	return sizes{
		total: number(t, line, "total_bytes"), heap: number(t, line, "heap_bytes"),
		index: number(t, line, "index_bytes"), toast: number(t, line, "toast_bytes"),
		live: number(t, line, "live_rows"), dead: number(t, line, "dead_rows"),
	}
}

// reading is what the test reads of one table: the six values a line of it carries, and whether
// it is a shared catalog.
type reading struct {
	sizes
	shared bool
}

// readTablesNow is the test's own reading of every table of kind r, p and m in every schema, from
// the size functions, the TOAST relation's total size and pg_stat_all_tables.
const readTablesNow = `
select n.nspname || '.' || c.relname, c.relisshared,
	pg_total_relation_size(c.oid), pg_relation_size(c.oid), pg_indexes_size(c.oid),
	coalesce(pg_total_relation_size(nullif(c.reltoastrelid, 0::oid)), 0),
	coalesce(s.n_live_tup, 0), coalesce(s.n_dead_tup, 0)
from pg_catalog.pg_class c
join pg_catalog.pg_namespace n on n.oid = c.relnamespace
left join pg_catalog.pg_stat_all_tables s on s.relid = c.oid
where c.relkind in ('r', 'p', 'm')`

// readTables is readTablesNow, by each table's schema-qualified name.
func readTables(t *testing.T, database *store.Store) map[string]reading {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), readTablesNow)
	if err != nil {
		t.Fatalf("read the tables: %v", err)
	}
	read := map[string]reading{}
	for rows.Next() {
		var name string
		var table reading
		if err := rows.Scan(&name, &table.shared, &table.total, &table.heap, &table.index,
			&table.toast, &table.live, &table.dead); err != nil {
			t.Fatalf("read a table: %v", err)
		}
		read[name] = table
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the tables: %v", err)
	}
	return read
}

// session is what the test sends a statement of its own through: a connection of its own
// (*pgx.Conn), a pooled one (*pgxpool.Conn), or the pool (*store.Pool), which runs each statement
// on a pooled connection.
type session interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// runOn runs each statement on conn in turn, failing t on the first that fails, with doing, what
// the statements are for.
func runOn(t *testing.T, conn session, doing string, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := conn.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %s: %v", doing, statement, err)
		}
	}
}

// relationBytes reads the bytes of each fork of each relation pg_class lists but the shared
// catalogs, whose files are in the server's global directory and not the database's.
const relationBytes = `
select sum(pg_relation_size(c.oid, 'main') + pg_relation_size(c.oid, 'fsm')
	+ pg_relation_size(c.oid, 'vm') + pg_relation_size(c.oid, 'init'))::bigint
from pg_catalog.pg_class c
where not c.relisshared`

// readOutsideNow reads the database's name, its total and the bytes of its directory outside
// every relation: pg_database_size less relationBytes. The CTE reads pg_database_size once, so the
// total and the bytes outside the relations count the same files. What is left is the directory's
// own files: PG_VERSION, pg_filenode.map and, while it is there, the relation cache init file
// (initFile). The test reads that file no other way: pg_stat_file and pg_ls_dir are a superuser's,
// or a role's that is granted them, and the test's role in a Legion pod is neither.
const readOutsideNow = `
with total as (select pg_database_size(current_database()) as bytes),
relations(bytes) as (` + relationBytes + `)
select current_database(), total.bytes, total.bytes - relations.bytes
from total, relations`

// readOutside is readOutsideNow, read on conn.
func readOutside(t *testing.T, conn session) (database string, total, outside int64) {
	t.Helper()
	if err := conn.QueryRow(context.Background(), readOutsideNow).Scan(&database, &total, &outside); err != nil {
		t.Fatalf("read the database's total and its bytes outside every relation: %v", err)
	}
	return database, total, outside
}

// initFile is the relation cache init file of the census test's database, pg_internal.init, as
// measureInitFile measured it: its bytes, and absent, the bytes the database holds outside every
// relation (readOutsideNow) while the file is gone. pg_database_size counts every file of the
// database's directory, this one too. A new backend writes the file as it starts where it is
// missing, but skips the write when a relcache invalidation arrives while it builds its cache.
// Postgres unlinks the file when any transaction in this database commits a relcache invalidation
// of a syscache catalog, a shared one such as pg_database included: an ANALYZE of
// pg_catalog.pg_class that changes pg_class's own row does, and so does autovacuum where it
// vacuums or analyzes such a catalog from this database, on its own schedule, which databases
// created and dropped on the same server bring on for pg_database. So the file can be in the
// census's read of the total and not in the test's, or the other way round.
type initFile struct {
	bytes, absent int64
}

// presentAt reports whether the file is there at a read that found outside bytes outside every
// relation: nearer absent plus the file's bytes than absent.
func (f initFile) presentAt(outside int64) bool {
	return 2*(outside-f.absent) > f.bytes
}

// found says what a read that found outside bytes outside every relation found of the file.
func (f initFile) found(outside int64) string {
	state := "the relation cache init file (pg_internal.init) is gone"
	if f.presentAt(outside) {
		state = "the relation cache init file (pg_internal.init) is there"
	}
	return fmt.Sprintf("%d bytes outside every relation, where the database holds %d without the file and %d with it: %s",
		outside, f.absent, f.absent+f.bytes, state)
}

// held says which of the pass's read of the total and the test's read after it had the file.
func (f initFile) held(passHad, testHad bool) string {
	switch {
	case passHad && testHad:
		return fmt.Sprintf("the pass's read of the total and the test's both had the relation cache init file (pg_internal.init, %d bytes)", f.bytes)
	case passHad:
		return fmt.Sprintf("the pass's read of the total had the relation cache init file (pg_internal.init, %d bytes) and the test's did not", f.bytes)
	case testHad:
		return fmt.Sprintf("the test's read had the relation cache init file (pg_internal.init, %d bytes) and the pass's read of the total did not", f.bytes)
	}
	return fmt.Sprintf("neither the pass's read of the total nor the test's had the relation cache init file (pg_internal.init, %d bytes)", f.bytes)
}

// recordSlack is how much more pg_database_size may read after a pass than the pass's total line
// says for the record of the day: four 8 KiB pages. The pass reads the total before duty records
// the day, and the record upserts two rows of duty_passes, which on the first day extends its heap
// by a page and gives its primary key its first leaf page; the later days' updates of the same two
// rows fit in those pages. The test writes nothing else to the database between the two reads, but
// an ANALYZE, which autovacuum runs in the test's database on its own schedule, may grow
// pg_statistic between them, so requireTheTables allows, beside recordSlack, what pg_statistic
// grew by from the pass's line of it to the test's reading of the tables, which it takes after
// its read of pg_database_size. Beyond those it allows only the relation cache init file's bytes,
// where the file is in one of the two reads and not in the other (requireTheTables): not every
// byte outside the relations, which would pass a total that left out any other file of the
// database, and no fixed number.
const recordSlack = 4 * 8192

// requireTheTables fails t unless s, the set of day, holds a line for each table pg_class lists in
// every schema and no other, each line carrying the sizes and rows the test reads of its table
// after the pass, and a total line whose tables counts the table lines and whose total is 0 to
// recordSlack, plus what pg_statistic grew by after its line, below pg_database_size after the
// pass, that range moved by the relation cache init file's bytes where the file is in one of the
// two reads and not in the other. The pass's read is the newest of totals whose total is the
// line's, and the test reads its own total and the bytes outside every relation in one statement
// (readOutsideNow); the bytes outside every relation at each read say whether the file was in it
// (initFile.presentAt). Where both reads had the file or neither did, the range stays; where only
// the test's read had it, the range moves up by the file's bytes, and where only the pass's read
// had it, down. It returns whether the pass's read and the test's had the file. duty_passes,
// pg_statistic and the shared catalogs are not held to the test's values, nor, where
// classAnalyzed says the test analyzed pg_catalog.pg_class after the pass, are that table's live
// and dead rows, which the ANALYZE set; each is logged with its reason.
func requireTheTables(t *testing.T, day string, s set, database *store.Store, file initFile,
	totals *totalReads, classAnalyzed bool) (passHad, testHad bool) {
	t.Helper()
	name, total, outside := readOutside(t, database.Pool)
	testHad = file.presentAt(outside)
	want := readTables(t, database)
	requireTheNames(t, day, s.pass, s.tables, slices.Collect(maps.Keys(want)))
	var statisticGrew int64
	for _, line := range s.tables {
		table := tableName(line)
		read := want[table]
		switch {
		case table == "public.duty_passes":
			t.Logf("%s: %s is not compared with the test's reading: it is the lease's own record of the day, which duty writes after the pass's reads",
				day, table)
			continue
		case table == "pg_catalog.pg_statistic":
			statisticGrew = max(0, read.total-number(t, line, "total_bytes"))
			t.Logf("%s: %s is not compared with the test's reading: an ANALYZE, which autovacuum runs in the test's database on its own schedule, writes it between the census's read and the test's",
				day, table)
			continue
		case read.shared:
			t.Logf("%s: %s is not compared with the test's reading: it is a shared catalog (pg_class.relisshared), which other databases on the same server change when tests create and drop databases",
				day, table)
			continue
		}
		if failure, failed := line["error"]; failed {
			t.Errorf("%s: the line of %s names a failure, %v, where it should carry the table's sizes", day, table, failure)
			continue
		}
		got, wanted := lineSizes(t, line), read.sizes
		if classAnalyzed && table == "pg_catalog.pg_class" {
			t.Logf("%s: the live and dead rows of %s are not compared with the test's reading, only its four sizes: the test's ANALYZE of it after the pass set them in pg_stat_all_tables from its sample",
				day, table)
			got.live, got.dead, wanted.live, wanted.dead = 0, 0, 0, 0
		}
		if got != wanted {
			t.Errorf("%s: the line of %s reads %+v, and the test reads %+v of it after the pass", day, table, got, wanted)
		}
	}
	if got := text(s.total, "database"); got != name {
		t.Errorf("%s: the total line names the database %q, want %q", day, got, name)
	}
	if got := number(t, s.total, "tables"); got != int64(len(s.tables)) {
		t.Errorf("%s: the total line counts %d tables, and its pass wrote %d table lines", day, got, len(s.tables))
	}
	lineTotal := number(t, s.total, "total_bytes")
	passRead, found := totals.newest(lineTotal)
	if !found {
		t.Fatalf("%s: the test noted no read of the total by the census that reads %d bytes, the total line's, so it cannot tell whether the pass's read had the relation cache init file (pg_internal.init)",
			day, lineTotal)
	}
	passHad = file.presentAt(passRead.outside)
	held := file.held(passHad, testHad)
	var shift int64
	switch {
	case testHad && !passHad:
		shift = file.bytes
	case passHad && !testHad:
		shift = -file.bytes
	}
	slack := recordSlack + statisticGrew
	grew := total - lineTotal
	if grew < shift || grew > shift+slack {
		t.Errorf("%s: the total line reads %d bytes and pg_database_size reads %d after the pass, %+d, want %+d to %+d (%d for the record of the day and the %d bytes pg_statistic grew by from the pass's line of it to the test's reading of it, moved by %+d since %s)",
			day, lineTotal, total, grew, shift, shift+slack, recordSlack, statisticGrew, shift, held)
		return passHad, testHad
	}
	if shift != 0 {
		t.Logf("%s: the total line reads %d bytes and pg_database_size reads %d after the pass, %+d, within %+d to %+d, the range moved by %+d since %s",
			day, lineTotal, total, grew, shift, shift+slack, shift, held)
	}
	return passHad, testHad
}

// prunePgClass reads every row of pg_class, which prunes the dead row versions of each of its
// pages that has little room left (addTable).
const prunePgClass = `select sum(pg_column_size(c)) from pg_catalog.pg_class c`

// addTable creates census_added, as a migration adds a table, with three rows of which one was
// updated, so its line counts three live rows and one dead. It then reads every row of pg_class:
// the create left dead row versions there, and a read prunes those of a page with little room
// left, which lowers pg_class's dead rows in pg_stat_all_tables once that reader flushes its
// statistics. Pruned by this read, whose statistics are flushed at once, they are not pruned
// between the census's read of pg_class's dead rows and the test's. Each statement runs on one
// connection, which flushes its statistics last.
func addTable(t *testing.T, database *store.Store) {
	t.Helper()
	conn, err := database.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire a connection to add a table: %v", err)
	}
	defer conn.Release()
	runOn(t, conn, "add a table",
		`create table census_added (id bigint primary key, note text)`,
		`insert into census_added (id, note) values (1, 'one'), (2, 'two'), (3, 'three')`,
		`update census_added set note = 'two again' where id = 2`,
		prunePgClass,
		flushNow)
}

// measureInitFile measures the relation cache init file of database (initFile) before the census
// loops start. Each round (measureRound) opens a new backend of its own, reads the bytes outside
// every relation, creates a table, census_init_probe_<round>, which adds a row to pg_class,
// analyzes pg_catalog.pg_class, reads those bytes again and closes the backend. The first round
// whose second read is below its first measured the file: the drop is its bytes, and the second
// read the bytes without it. A round can miss, and the next round goes again, ten rounds at most:
// its backend skipped the write of the file, so its first read is already without it; its ANALYZE
// counted as many rows as pg_class's reltuples and left pg_class's own row as it was, which the
// next round's new row changes; or another backend wrote the file again between its two reads.
//
// It drops nothing and leaves no dead row in a table requireTheTables compares: its ANALYZEs
// update pg_class's row in place, and pg_statistic, whose rows they rewrite, is not compared. A
// later read can prune the dead rows a DROP or an UPDATE of a catalog row leaves, and change their
// count between the census's read and the test's (addTable). Each round ends as addTable does,
// with the prune read of pg_class and a flush of its backend's statistics, so what its own reads
// pruned is counted before the census's first read.
func measureInitFile(t *testing.T, database *store.Store) initFile {
	t.Helper()
	var name string
	var rounds []string
	for round := range 10 {
		var first, second int64
		name, first, second = measureRound(t, database, round)
		rounds = append(rounds, fmt.Sprintf("%d then %d", first, second))
		if second < first {
			file := initFile{bytes: first - second, absent: second}
			t.Logf("the relation cache init file (pg_internal.init) of %s holds %d bytes: round %d's new backend read %d bytes outside every relation, and %d after the ANALYZE of pg_catalog.pg_class that followed its new row of pg_class",
				name, file.bytes, round, first, second)
			return file
		}
	}
	t.Fatalf("%s holds these bytes outside every relation in each of %d rounds, read on a new backend and again after a new row of pg_class and an ANALYZE of pg_catalog.pg_class on it: %s; no second read is below its first, so no round measured the relation cache init file (pg_internal.init)",
		name, len(rounds), strings.Join(rounds, ", "))
	return initFile{}
}

// measureRound is round of measureInitFile, on a new backend of its own, which it closes again:
// the database's name, and the bytes outside every relation before and after its new row of
// pg_class and its ANALYZE of pg_catalog.pg_class.
func measureRound(t *testing.T, database *store.Store, round int) (name string, first, second int64) {
	t.Helper()
	ctx := context.Background()
	conn, err := database.Pool.Dedicated(ctx, "census-init-file")
	if err != nil {
		t.Fatalf("open a new backend for round %d of the measure of the relation cache init file: %v", round, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	name, _, first = readOutside(t, conn)
	runOn(t, conn, "have Postgres delete the relation cache init file",
		fmt.Sprintf(`create table census_init_probe_%d ()`, round), `analyze pg_catalog.pg_class`)
	_, _, second = readOutside(t, conn)
	runOn(t, conn, "prune pg_class and flush the statistics of a backend that measured the relation cache init file",
		prunePgClass, flushNow)
	return name, first, second
}

// writeInitFile opens a connection of its own on database and closes it again: a new backend,
// which may write the relation cache init file (initFile) as it starts. It logs what that
// connection's read of the bytes outside every relation finds of the file, and never fails on it:
// the write is a best effort, and requireTheTables classifies the pass's own read of the total
// (totalRow). The connection's read reads pg_class, which can prune it, so the connection flushes
// its statistics before it closes (addTable).
func writeInitFile(t *testing.T, database *store.Store, file initFile, day string) {
	t.Helper()
	ctx := context.Background()
	conn, err := database.Pool.Dedicated(ctx, "census-init-file-writer")
	if err != nil {
		t.Fatalf("%s: open a new backend before the pass: %v", day, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	_, _, outside := readOutside(t, conn)
	runOn(t, conn, "flush the statistics of the backend that may have written the relation cache init file", flushNow)
	t.Logf("%s: a new backend opened before the pass reads %s", day, file.found(outside))
}

// deleteInitFile analyzes pg_catalog.pg_class on a connection of database's pool. pg_class most
// likely holds rows the last ANALYZE of it did not count, addTable's, so the ANALYZE changes
// pg_class's own row, and that unlinks the relation cache init file (initFile). It logs what that
// connection's read of the bytes outside every relation finds of the file, and never fails on it:
// requireTheTables reads the file's state at its own read. The connection flushes its statistics,
// the ANALYZE's and the read's, and goes back to the pool, whose next read, requireTheTables's,
// most likely takes that connection again rather than a new backend, which may write the file.
func deleteInitFile(t *testing.T, database *store.Store, file initFile, day string) {
	t.Helper()
	conn, err := database.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("%s: acquire a connection to analyze pg_catalog.pg_class: %v", day, err)
	}
	defer conn.Release()
	runOn(t, conn, "analyze pg_catalog.pg_class", `analyze pg_catalog.pg_class`)
	_, _, outside := readOutside(t, conn)
	runOn(t, conn, "flush the statistics of the connection that analyzed pg_catalog.pg_class", flushNow)
	t.Logf("%s: after the pass, the connection that analyzed pg_catalog.pg_class reads %s", day, file.found(outside))
}

// Two envoy-dispatch processes run the census loop on one database and one clock, and between
// them log one whole set of lines each UTC day: a line for each table pg_class lists, in every
// schema, carrying what the size functions and pg_stat_all_tables read of it, and a total line.
// The test compares each line with its own reading after the pass, save those requireTheTables
// leaves out. The relation cache init file, pg_internal.init, which pg_database_size counts, can
// be in the pass's read of the total and not in the test's, or the other way round (initFile). The
// test measures the file before the loops start (measureInitFile), reads whether it is there at
// the pass's own read of the total, in the census's transaction (totalRow), and at its own read,
// and allows its bytes only where the two differ (requireTheTables). The second day aims at a pass
// whose read has the file and a test's read without it: a new backend may write the file before
// the pass, and an ANALYZE of pg_catalog.pg_class unlinks it after the pass. Where the two reads
// came out so, requireTheTables admits the total only in the range moved down by the file's bytes;
// any other pair of states is logged.
// The other hours of a day log nothing, nor does a third process started later the same day. A
// table added during a day is in the next day's set. A pass whose list read fails leaves its day
// unserved, and the next tick, an hour on, logs the day's set. A pass whose loop's context ends
// just after it wrote its total line, as a shutdown that lands then, has served its day: duty
// records the day, and the next tick of the day, an hour on in the loops still running, logs
// nothing.
//
// Controls: skip-and-duplicate leaves public.issues out of every pass and lists public.comments
// twice, and the test fails naming both; served-regardless reports the third day's failed pass as
// one that served its day, so the day is recorded served, no set of it comes, and the test fails
// naming 2026-12-03; total-short makes each pass's total line read a mebibyte less than
// pg_database_size, more than the init file and the slack allow, and the test fails on the total
// line of 2026-12-01, the first day it compares. A fourth control is an edit of duty rather than a
// value of controlEnv: an exclusiveOn that reads ctx before the pass's report reads the fourth
// day's first pass, whose context ended after its total line, as one shutdown cut short, so
// 2026-12-04 is left unserved, a later tick logs a second set of it, and the test fails naming
// 2026-12-04.
//
// It stays serial: its passes read every table of its database, sizes included, and it changes
// nothing another test shares, so it could run beside others, but the package keeps the default.
func TestTheCensusLogsEveryTableOfTheDatabaseOnceADayAcrossTwoProcesses(t *testing.T) {
	ctrl := control(t)
	ctx := context.Background()
	database := storetest.Open(t)
	file := measureInitFile(t, database)
	first := newProcess(t, database)
	second := newProcess(t, storetest.SecondProcess(t, database))
	refuse := &atomic.Bool{}
	totals := &totalReads{}
	const day4 = "2026-12-04"
	l := newLoops(t, time.Date(2026, 12, 1, 0, 30, 0, 0, time.UTC), day4)
	l.start(first, ctrl, refuse, totals)
	l.start(second, ctrl, refuse, totals)
	l.ticked()

	const day1 = "2026-12-01"
	flushProcesses(t, first, second)
	firstDay := oneSet(t, day1, first.log, second.log)
	requireTheTables(t, day1, firstDay, database, file, totals, false)

	for range 11 {
		l.advance()
	}
	// 12:30: a process restarted in the day, on a store of its own.
	l.advance()
	third := newProcess(t, storetest.SecondProcess(t, database))
	l.start(third, ctrl, refuse, totals)
	l.ticked()
	for range 11 {
		l.advance()
	}
	oneSet(t, day1, first.log, second.log, third.log)
	if lines := dayLines(t, day1, third.log); len(lines) > 0 {
		t.Errorf("the loop started at 12:30 logged %d lines of %s, want none: the day was served", len(lines), day1)
	}
	all := []*logtest.Buffer{first.log, second.log, third.log}

	const day2 = "2026-12-02"
	flushProcesses(t, first, second, third)
	addTable(t, database)
	writeInitFile(t, database, file, day2)
	l.advance()
	flushProcesses(t, first, second, third)
	secondDay := oneSet(t, day2, all...)
	if !slices.ContainsFunc(secondDay.tables, func(line map[string]any) bool {
		return tableName(line) == "public.census_added"
	}) {
		t.Errorf("%s's set holds no line of public.census_added, the table added on %s", day2, day1)
	}
	deleteInitFile(t, database, file, day2)
	if passHad, testHad := requireTheTables(t, day2, secondDay, database, file, totals, true); !passHad || testHad {
		t.Logf("%s: %s, so the day does not compare a pass's read with the file against a test's read without it",
			day2, file.held(passHad, testHad))
	}
	for range 23 {
		l.advance()
	}
	oneSet(t, day2, all...)

	const day3 = "2026-12-03"
	refuse.Store(true)
	l.advance()
	refuse.Store(false)
	var failedPasses []string
	for _, line := range dayLines(t, day3, all...) {
		switch text(line, "msg") {
		case FailedMsg:
			if text(line, "level") != "ERROR" || !strings.Contains(text(line, "error"), errListRefused.Error()) {
				t.Errorf("%s: the failed pass's line reads %v, want an ERROR naming the refused list read", day3, line)
			}
			failedPasses = append(failedPasses, text(line, "pass"))
		default:
			t.Errorf("%s: a pass whose list read failed logged %v, want no table or total line", day3, line)
		}
	}
	if len(failedPasses) == 0 {
		t.Fatalf("%s: no %s line after the tick at which every list read failed", day3, FailedMsg)
	}
	served, err := duty.PeriodServed(ctx, database.Pool, Lease, l.fake.Now(), Period)
	if err != nil {
		t.Fatalf("read whether %s is served: %v", day3, err)
	}
	if served {
		t.Errorf("duty.PeriodServed reads %s served after its only pass failed at its list read", day3)
	}
	flushProcesses(t, first, second, third)
	l.advance()
	flushProcesses(t, first, second, third)
	thirdDay := oneSet(t, day3, all...)
	if slices.Contains(failedPasses, thirdDay.pass) {
		t.Errorf("%s's set is pass %s's, which also logged that its list read failed", day3, thirdDay.pass)
	}
	requireTheTables(t, day3, thirdDay, database, file, totals, false)
	for range 22 {
		l.advance()
	}
	oneSet(t, day3, all...)

	// 00:30: the first pass of the fourth day, in whichever loop takes the lease, has its loop's
	// context ended just after it writes its total line (cuttingLog), and that loop returns.
	flushProcesses(t, first, second, third)
	l.cutAndTicked()
	flushProcesses(t, first, second, third)
	served, err = duty.PeriodServed(ctx, database.Pool, Lease, l.fake.Now(), Period)
	if err != nil {
		t.Fatalf("read whether %s is served: %v", day4, err)
	}
	if !served {
		t.Errorf("duty.PeriodServed reads %s unserved after its first pass wrote its total line, whose loop's context ended only after that line",
			day4)
	}
	fourthDay := oneSet(t, day4, all...)
	requireTheTables(t, day4, fourthDay, database, file, totals, false)
	l.advance()
	oneSet(t, day4, all...)
}

// stampedLog is the census's log writer in the lock test: a logtest.Buffer that keeps the moment
// of each write, and closes locked once a line names census_locked. slog's JSON handler writes
// each line in one write.
type stampedLog struct {
	logtest.Buffer
	mu     sync.Mutex
	stamps []time.Time
	locked chan struct{}
	once   sync.Once
}

func (l *stampedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	l.stamps = append(l.stamps, time.Now())
	l.mu.Unlock()
	written, err := l.Buffer.Write(p)
	if strings.Contains(string(p), `"table":"census_locked"`) {
		l.once.Do(func() { close(l.locked) })
	}
	return written, err
}

// stamp is the moment of the write of line index, and of the last line when index is -1.
func (l *stampedLog) stamp(index int) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	if index < 0 {
		index = len(l.stamps) - 1
	}
	return l.stamps[index]
}

// lineGap is the longest the census's line for a table held by a lock may come after the line
// before it: its second of lock_timeout, and a second for the transaction around the read.
const lineGap = 2 * time.Second

// insertBound is the longest the insert into census_written may take: well under the second a
// census read waits for a lock, so an insert queued behind such a read would miss it.
const insertBound = 500 * time.Millisecond

// rows is a table's inserted, updated and deleted rows as pg_stat_all_tables counts them, and
// whether it is a shared catalog.
type rows struct {
	inserted, updated, deleted int64
	shared                     bool
}

// rowWrites is rows of every table of kind r, p and m, by its schema-qualified name.
func rowWrites(t *testing.T, database *store.Store) map[string]rows {
	t.Helper()
	read, err := database.Pool.Query(context.Background(), `
		select n.nspname || '.' || c.relname, c.relisshared, s.n_tup_ins, s.n_tup_upd, s.n_tup_del
		from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		join pg_catalog.pg_stat_all_tables s on s.relid = c.oid
		where c.relkind in ('r', 'p', 'm')`)
	if err != nil {
		t.Fatalf("read the tables' row writes: %v", err)
	}
	written := map[string]rows{}
	for read.Next() {
		var name string
		var table rows
		if err := read.Scan(&name, &table.shared, &table.inserted, &table.updated, &table.deleted); err != nil {
			t.Fatalf("read a table's row writes: %v", err)
		}
		written[name] = table
	}
	if err := read.Err(); err != nil {
		t.Fatalf("read the tables' row writes: %v", err)
	}
	return written
}

// passSet is the one set of lines log holds, failing t unless its total line counts its table lines.
func passSet(t *testing.T, day string, log *logtest.Buffer) set {
	t.Helper()
	s := oneSet(t, day, log)
	if got := number(t, s.total, "tables"); got != int64(len(s.tables)) {
		t.Errorf("%s: the total line counts %d tables, and its pass wrote %d table lines", day, got, len(s.tables))
	}
	return s
}

// lineOf is the line of s that names table, failing t when there is none.
func lineOf(t *testing.T, s set, table string) map[string]any {
	t.Helper()
	line, found := logtest.LineWhere(s.tables, func(line map[string]any) bool { return tableName(line) == table })
	if !found {
		t.Fatalf("pass %s wrote no line for %s", s.pass, table)
	}
	return line
}

// requireTheListedRows fails t unless line, the line of table, carries the live and dead rows of
// want, the test's reading of table, and, when the line is at WARN, none of the four byte counts
// that its error stands in place of.
func requireTheListedRows(t *testing.T, line map[string]any, table string, want reading) {
	t.Helper()
	for _, count := range []struct {
		key  string
		want int64
	}{{"live_rows", want.live}, {"dead_rows", want.dead}} {
		got, found := line[count.key].(float64)
		switch {
		case !found:
			t.Errorf("the line of %s carries no %s, where it should carry the %d the test reads of the table: %v",
				table, count.key, count.want, line)
		case int64(got) != count.want:
			t.Errorf("the line of %s carries %s %d, and the test reads %d of the table", table, count.key, int64(got), count.want)
		}
	}
	if text(line, "level") != "WARN" {
		return
	}
	for _, key := range []string{"total_bytes", "heap_bytes", "index_bytes", "toast_bytes"} {
		if value, found := line[key]; found {
			t.Errorf("the line of %s, at WARN, carries %s %v, where its error stands in place of the four byte counts",
				table, key, value)
		}
	}
}

// A census read waits a second for a lock and no longer: while another transaction holds
// census_locked's ACCESS EXCLUSIVE lock, the census's line for it names the lock timeout and comes
// within two seconds of the line before it, every other table gets its sized line, and an insert
// into another table made meanwhile does not wait. The pass writes no row of any table but its
// lease's record; the test does not compare the row writes of pg_statistic, which an ANALYZE,
// which autovacuum runs in the test's database on its own schedule, writes between the test's
// readings before and after the pass. A table dropped after the list read gets a line saying it
// is gone, in a pass of its own, since a drop writes catalog rows. Each of the two failed lines
// carries its error in place of the four byte counts, and keeps the live_rows and dead_rows the
// list read counted, which the seed makes more than 0, so a line that carries 0 for them does not
// pass.
//
// Controls: no-lock-timeout sets the census's lock_timeout to 0, so the census waits on
// census_locked past the two seconds, and the test fails naming the table. A second control is an
// edit of logTable rather than a value of controlEnv: a logTable whose WARN lines leave out
// live_rows and dead_rows fails the test naming public.census_locked and public.census_dropped.
//
// It stays serial: it holds wall-clock bounds (lineGap, insertBound) that the load of tests run
// beside it could make a correct census miss.
func TestTheCensusWaitsASecondForALockGoesOnAndWritesNothing(t *testing.T) {
	ctrl := control(t)
	ctx := context.Background()
	database := storetest.Open(t)
	leases := storetest.Leases(t, database.Pool)
	leaseConns := storetest.RawLeases(t, database.Pool)
	// census_locked holds three live rows and census_dropped two, and each one dead row, which its
	// update left, so the lines of their failed reads have counts other than 0 to keep.
	runOn(t, database.Pool, "seed",
		`create table census_locked (id bigint primary key, note text)`,
		`insert into census_locked (id, note) values (1, 'one'), (2, 'two'), (3, 'three')`,
		`update census_locked set note = 'two again' where id = 2`,
		`create table census_written (id bigint primary key, note text)`,
		`create table census_dropped (id bigint primary key, note text)`,
		`insert into census_dropped (id, note) values (1, 'one'), (2, 'two')`,
		`update census_dropped set note = 'two again' where id = 2`)
	// The seed's writes, its creates' catalog rows and its tables' rows, are counted by the
	// backend that ran them, which flushes them only once it is idle. The holder below may take
	// that very connection and keep it in a transaction until after the pass, so they are flushed
	// here, while every connection is idle, or they would land after the reading taken before the
	// pass and read as the census's, and the census's list read could miss the rows the test reads
	// of the two tables after the pass.
	flushStatistics(t, database.Pool, leaseConns)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder's transaction: %v", err)
	}
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		if err := holder.Rollback(ctx); err != nil {
			t.Errorf("end the holder's transaction: %v", err)
		}
	}
	t.Cleanup(release)
	if _, err := holder.Exec(ctx, `lock table census_locked in access exclusive mode`); err != nil {
		t.Fatalf("lock census_locked: %v", err)
	}

	flushStatistics(t, database.Pool, leaseConns)
	before := rowWrites(t, database)
	log := &stampedLog{locked: make(chan struct{})}
	c := newCensus(database.Pool, slog.New(slog.NewJSONHandler(log, nil)))
	if ctrl == noLockTimeout {
		c.lockTimeout = "0"
	}
	const day = "2026-12-01"
	ended := make(chan struct{})
	var served bool
	go func() {
		defer close(ended)
		served = c.tick(ctx, leases, time.Date(2026, 12, 1, 0, 30, 0, 0, time.UTC))
	}()
	t.Cleanup(func() {
		release()
		testwait.Receive(t, "the census pass to return", ended)
	})

	testwait.Until(t, "the census to queue behind the holder of census_locked's lock, or to log census_locked's line",
		func() (string, bool) {
			select {
			case <-log.locked:
				return "census_locked's line is logged", true
			default:
			}
			waiting, err := storetest.LockWaiters(ctx, holder)
			if err != nil {
				t.Fatalf("read the backends waiting behind the holder: %v", err)
			}
			return fmt.Sprintf("backends waiting behind the holder: %d", waiting), waiting > 0
		})
	inserter, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the inserter's connection: %v", err)
	}
	began := time.Now()
	_, err = inserter.Exec(ctx, `insert into census_written (id, note) values (1, 'written while the census ran')`)
	took := time.Since(began)
	inserter.Release()
	if err != nil {
		t.Fatalf("insert into census_written: %v", err)
	}
	if took >= insertBound {
		t.Errorf("the insert into census_written made while the census ran took %s, want under %s: it waited", took, insertBound)
	}
	bound := time.NewTimer(time.Until(log.stamp(-1).Add(lineGap)))
	select {
	case <-log.locked:
	case <-bound.C:
		t.Errorf("the census logged no line for public.census_locked within %s of the line before it: it still waits for the lock another transaction holds on census_locked",
			lineGap)
	}
	bound.Stop()
	release()
	testwait.Receive(t, "the census pass to return", ended)
	if !served {
		t.Errorf("the pass that met census_locked's lock did not serve %s", day)
	}

	flushStatistics(t, database.Pool, leaseConns)
	after := rowWrites(t, database)
	for _, table := range slices.Sorted(maps.Keys(after)) {
		was, now := before[table], after[table]
		switch {
		case table == "public.duty_passes":
			t.Logf("%s's row writes are not compared: it is the lease's record of the day", table)
		case table == "public.census_written":
			t.Logf("%s's row writes are not compared: the test inserted into it while the census ran", table)
		case table == "pg_catalog.pg_statistic":
			t.Logf("%s's row writes are not compared: an ANALYZE, which autovacuum runs in the test's database on its own schedule, writes it between the test's readings before and after the pass",
				table)
		case now.shared:
			t.Logf("%s's row writes are not compared: it is a shared catalog (pg_class.relisshared), which other databases on the same server write when tests create and drop databases",
				table)
		case was != now:
			t.Errorf("%s counts %+v row writes after the pass and %+v before it: the census wrote its rows", table, now, was)
		}
	}

	s := passSet(t, day, &log.Buffer)
	read := readTables(t, database)
	for _, table := range []string{"public.census_locked", "public.census_dropped"} {
		if read[table].live <= 0 || read[table].dead <= 0 {
			t.Fatalf("the test reads %d live and %d dead rows of %s, want both above 0: at 0 this test cannot tell a line that keeps the list read's counts from one that carries 0",
				read[table].live, read[table].dead, table)
		}
	}
	requireTheNames(t, day, s.pass, s.tables, slices.Collect(maps.Keys(read)))
	locked := lineOf(t, s, "public.census_locked")
	if failure := text(locked, "error"); text(locked, "level") != "WARN" ||
		!strings.Contains(failure, "lock timeout") || !strings.Contains(failure, "SQLSTATE 55P03") {
		t.Errorf("the line of public.census_locked reads %v, want a WARN whose error is the lock timeout (SQLSTATE 55P03)", locked)
	}
	requireTheListedRows(t, locked, "public.census_locked", read["public.census_locked"])
	lines := logtest.JSONLines(t, log.String())
	at := slices.IndexFunc(lines, func(line map[string]any) bool {
		return text(line, "msg") == TableMsg && tableName(line) == "public.census_locked"
	})
	if at < 1 {
		t.Fatalf("the line of public.census_locked is line %d of the log, want a line before it", at)
	}
	if gap := log.stamp(at).Sub(log.stamp(at - 1)); gap >= lineGap {
		t.Errorf("the line of public.census_locked came %s after the line before it, want under %s", gap, lineGap)
	}
	for _, line := range s.tables {
		if table := tableName(line); table != "public.census_locked" {
			if failure, failed := line["error"]; failed {
				t.Errorf("the line of %s names a failure, %v, where it should carry the table's sizes", table, failure)
				continue
			}
			lineSizes(t, line)
		}
	}

	dropLog := &logtest.Buffer{}
	dropping := newCensus(database.Pool, slog.New(slog.NewJSONHandler(dropLog, nil)))
	dropping.lockTimeout = c.lockTimeout
	dropping.afterList = func(ctx context.Context) {
		if _, err := database.Pool.Exec(ctx, `drop table census_dropped`); err != nil {
			t.Errorf("drop census_dropped after the list read: %v", err)
		}
	}
	const nextDay = "2026-12-02"
	if !dropping.tick(ctx, leases, time.Date(2026, 12, 2, 0, 30, 0, 0, time.UTC)) {
		t.Errorf("the pass that met census_dropped gone did not serve %s", nextDay)
	}
	dropped := lineOf(t, passSet(t, nextDay, dropLog), "public.census_dropped")
	if text(dropped, "level") != "WARN" || !strings.HasPrefix(text(dropped, "error"), "gone") {
		t.Errorf("the line of public.census_dropped, dropped after the list read, reads %v, want a WARN whose error starts \"gone\"", dropped)
	}
	requireTheListedRows(t, dropped, "public.census_dropped", read["public.census_dropped"])
}

// A pass names the partitioned tables and the materialized views beside the plain tables, each
// with the bytes the size functions read of it: the census reads every relation of kind r, p and
// m, and a database of Dispatch's migrations holds none of kind p or m, so the census test's
// comparison with pg_class cannot tell a census that leaves them out from one that names them.
// A partitioned table has no storage of its own, so its line reads 0 bytes, and its partition is
// a plain table with a line of its own.
func TestTheCensusNamesPartitionedTablesAndMaterializedViews(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	leases := storetest.Leases(t, database.Pool)
	runOn(t, database.Pool, "seed",
		`create table census_parted (id bigint not null, note text) partition by range (id)`,
		`create table census_parted_low partition of census_parted for values from (0) to (100)`,
		`create index on census_parted (id)`,
		`insert into census_parted (id, note) values (1, 'one'), (2, 'two')`,
		`create materialized view census_view as select id, note from census_parted`)
	kinds := map[string]string{}
	for table, want := range map[string]string{
		"public.census_parted": "p", "public.census_parted_low": "r", "public.census_view": "m",
	} {
		var kind string
		if err := database.Pool.QueryRow(ctx, `select relkind::text from pg_catalog.pg_class where oid = $1::regclass`,
			table).Scan(&kind); err != nil {
			t.Fatalf("read the kind of %s: %v", table, err)
		}
		if kind != want {
			t.Fatalf("%s is of kind %q, want %q, so this test measures nothing", table, kind, want)
		}
		kinds[table] = kind
	}

	log := &logtest.Buffer{}
	c := newCensus(database.Pool, slog.New(slog.NewJSONHandler(log, nil)))
	const day = "2026-12-01"
	if !c.tick(ctx, leases, time.Date(2026, 12, 1, 0, 30, 0, 0, time.UTC)) {
		t.Fatalf("the pass did not serve %s:\n%s", day, log.String())
	}
	s := passSet(t, day, log)
	read := readTables(t, database)
	requireTheNames(t, day, s.pass, s.tables, slices.Collect(maps.Keys(read)))
	for _, table := range slices.Sorted(maps.Keys(kinds)) {
		line := lineOf(t, s, table)
		if failure, failed := line["error"]; failed {
			t.Errorf("the line of %s, of kind %s, names a failure, %v, where it should carry its sizes", table, kinds[table], failure)
			continue
		}
		// The rows are the statistics' counts, which the census test holds; the bytes are this
		// test's.
		got, want := lineSizes(t, line), read[table].sizes
		got.live, got.dead, want.live, want.dead = 0, 0, 0, 0
		if got != want {
			t.Errorf("the line of %s, of kind %s, reads %+v, and the size functions read %+v of it", table, kinds[table], got, want)
		}
	}
}

// boundsLog is what a boundsDB notes: the lock_timeout and statement_timeout each read of the
// census ran under, one entry for each read.
type boundsLog struct {
	mu    sync.Mutex
	reads []censusstore.Bounds
}

// boundsDB is a DB whose transactions note, in the transaction and just before each read the
// census sends, the lock_timeout and statement_timeout that read runs under.
type boundsDB struct {
	DB
	log *boundsLog
}

func (db boundsDB) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := db.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return boundsTx{Tx: tx, log: db.log}, nil
}

// boundsTx is a transaction of a boundsDB.
type boundsTx struct {
	pgx.Tx
	log *boundsLog
}

// showBounds reads the two settings a read of the census runs under.
const showBounds = `select current_setting('lock_timeout'), current_setting('statement_timeout')`

func (tx boundsTx) note(ctx context.Context) {
	var bounds censusstore.Bounds
	if err := tx.Tx.QueryRow(ctx, showBounds).Scan(&bounds.LockTimeout, &bounds.StatementTimeout); err != nil {
		bounds = censusstore.Bounds{LockTimeout: "unread: " + err.Error(), StatementTimeout: "unread"}
	}
	tx.log.mu.Lock()
	tx.log.reads = append(tx.log.reads, bounds)
	tx.log.mu.Unlock()
}

// Query notes the bounds of the list read, the census's one Query (censusstore.List).
func (tx boundsTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx.note(ctx)
	return tx.Tx.Query(ctx, sql, args...)
}

// QueryRow notes the bounds of a size read and of the total read.
func (tx boundsTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx.note(ctx)
	return tx.Tx.QueryRow(ctx, sql, args...)
}

// Every read of a pass runs with lock_timeout 1s and statement_timeout 1min, and neither outlives
// the read's own transaction: every connection of the pool the census read through reads both
// settings after the pass as it read them before. A bound set for the session rather than the
// transaction would stay on a connection of the shared pool, which serves every request, and cut
// a request's lock wait at a second and its statement at a minute.
func TestTheCensusBoundsEachReadAndOnlyItsOwnTransaction(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	leases := storetest.Leases(t, database.Pool)
	// The census's bounds, as Postgres shows them, written out rather than read from the
	// package's constants (lockTimeout, statementTimeout), so a change of a constant fails here.
	census := censusstore.Bounds{LockTimeout: "1s", StatementTimeout: "1min"}
	var before censusstore.Bounds
	if err := database.Pool.QueryRow(ctx, showBounds).Scan(&before.LockTimeout, &before.StatementTimeout); err != nil {
		t.Fatalf("read the pool's settings before the pass: %v", err)
	}
	if before.LockTimeout == census.LockTimeout || before.StatementTimeout == census.StatementTimeout {
		t.Fatalf("the pool's connections already read %+v, which shares a value with the census's %+v, so this test measures nothing",
			before, census)
	}

	notes := &boundsLog{}
	log := &logtest.Buffer{}
	c := newCensus(boundsDB{DB: database.Pool, log: notes}, slog.New(slog.NewJSONHandler(log, nil)))
	const day = "2026-12-01"
	if !c.tick(ctx, leases, time.Date(2026, 12, 1, 0, 30, 0, 0, time.UTC)) {
		t.Fatalf("the pass did not serve %s:\n%s", day, log.String())
	}
	s := passSet(t, day, log)
	// The list read, a size read for each table line and the total read.
	if want := len(s.tables) + 2; len(notes.reads) != want {
		t.Fatalf("the census sent %d reads through its transactions, want %d (the list, %d tables and the total)",
			len(notes.reads), want, len(s.tables))
	}
	var wrong []int
	for i, got := range notes.reads {
		if got != census {
			wrong = append(wrong, i)
		}
	}
	if len(wrong) > 0 {
		t.Errorf("%d of the pass's %d reads ran under other bounds than %+v; the first, read %d, ran under %+v",
			len(wrong), len(notes.reads), census, wrong[0], notes.reads[wrong[0]])
	}

	conns := database.Pool.AcquireAllIdle(ctx)
	if len(conns) == 0 {
		t.Fatal("the pool holds no idle connection after the pass, so this test reads nothing")
	}
	for i, conn := range conns {
		var after censusstore.Bounds
		err := conn.QueryRow(ctx, showBounds).Scan(&after.LockTimeout, &after.StatementTimeout)
		conn.Release()
		if err != nil {
			t.Fatalf("read the settings of the pool's connection %d after the pass: %v", i, err)
		}
		if after != before {
			t.Errorf("the pool's connection %d reads %+v after the pass and %+v before it: the census's bounds outlived its transaction",
				i, after, before)
		}
	}
}
