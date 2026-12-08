// Package testdbcost records what a test's databases cost: each create, drop, migration and seed
// a test helper makes, and each reading of a Postgres server a test starts itself, as one JSON
// line in a file of the test binary's own. A reader joins those lines to the test events and to
// the row .github/scripts/go-cpu-exec.py writes for the binary.
//
// A helper times one operation with a span: Start before it takes its admin connection, End after
// its last statement for that operation. A span sends no statement to any server. A create or drop
// span runs each CREATE DATABASE or DROP DATABASE it times, each attempt of a retry apart, through
// its Statement, which records that statement's own start, seconds and outcome beside the
// helper's.
//
//	span := testdbcost.Start(t, "create", "storetest.Open", testdbcost.String("database", "test"),
//		testdbcost.String("from", "template"), testdbcost.DB(name))
//	err := span.Statement(func() error { return create(ctx, name) })
//	span.End(err)
//
// The lines go to the directory DATABASE_COST_DIR names, else to go-test-events/database-cost
// under RUNNER_TEMP, else nowhere: with neither set, Start returns a nil span, End does nothing,
// and the package writes no file. It reads the two variables at each Start, ServerReading and
// reported migration, so a test's t.Setenv moves its lines, and Divert moves them while a test runs
// and copies them back into the record at its end. Each binary's lines go to
// <dir>/<exec row>-<pid>.jsonl, where the exec row is GO_CPU_PARENT, the id of the wrapper's row
// that go-cpu-exec.py gives a test binary, or "none".
// Each line is appended with one write(2) of the whole line, so lines that processes append to one
// file beside each other stay whole.
//
// A key or an attribute is a constant label of the helper, never a URL, a DSN, a host or a
// statement's argument: a key, an attribute's name, or a text value holding "://" or "@" is
// recorded as "refused", so no address or password reaches a line. A line says whether the
// operation failed, never its error's text, which can hold a statement or an address; a
// statement's entry holds, of its error, only the SQLSTATE and the server's source location that a
// *pgconn.PgError names.
//
// A binary that links this package and starts with its directory set records at its start, before
// any test runs: one "open" line in its file, so a binary that made no database work still leaves
// a file, and in a copy of a test binary that a test started (its parent is not the wrapper whose
// row GO_CPU_PARENT names) one "child" line naming its pid in its parent's file, so the reader
// expects the copy's file too. It also sets the migrationtime observer, so every migration the
// binary applies is a "migrate" span whoever applies it.
//
// It is a public package of the envoy module so that the daemon module's tests import it as they
// import testpool. It imports the standard library, migrationtime and pgx's pgconn alone, pgconn
// for the typed PostgreSQL error whose SQLSTATE and source location a statement's entry holds, so
// a test binary that links it links nothing more than pgconn and what pgconn imports. A test that
// reads a server's counters asks Recording first, so that with nothing recording it opens no
// connection to the server, then runs CountersQuery with its own client and hands the typed values
// to ServerReading.
package testdbcost

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/migrationtime"
)

// refused is what a line holds in place of a key, an attribute's name or a text value that could
// be an address or hold a password.
const refused = "refused"

// Attr is one attribute of a span: a constant name and its value.
type Attr struct {
	Key   string
	Value any
}

// String is a text attribute.
func String(key, value string) Attr { return Attr{Key: key, Value: value} }

// Bool is a true-or-false attribute.
func Bool(key string, value bool) Attr { return Attr{Key: key, Value: value} }

// Int is a whole-number attribute.
func Int(key string, value int) Attr { return Attr{Key: key, Value: value} }

// Int64 is a whole-number attribute too wide for an int on some machine: a byte count, a version.
func Int64(key string, value int64) Attr { return Attr{Key: key, Value: value} }

// Float64 is a fractional attribute.
func Float64(key string, value float64) Attr { return Attr{Key: key, Value: value} }

// DB names the database a span works on, the random name its helper made.
func DB(name string) Attr { return String("db", name) }

// Server names a server a test started itself; id is the whole label, "own:" and its InstanceID.
func Server(id string) Attr { return String("server", id) }

// Span is one timed operation. A nil Span, which Start returns when no directory is set, records
// nothing: its Statement only runs its statement. A span belongs to the goroutine that started it:
// Set, Statement and End are not to be called on one span from two goroutines at once.
type Span struct {
	dir   string
	test  string
	kind  string
	key   string
	attrs []Attr
	start time.Time
	ended bool

	// statements is each Statement call's entry, in order. Its first entry is in first, an array
	// in the span itself, so a helper's one statement costs no allocation of its own; a second
	// call moves the entries to an array of their own.
	statements []statement
	first      [1]statement
}

// Start starts a span of kind (create, drop, migrate, seed, prepare, rename) for the helper key
// names. t is the test the operation is for, or nil for work no test owns, such as a TestMain's.
// It returns nil, and records nothing, when no directory is set.
func Start(t testing.TB, kind, key string, attrs ...Attr) *Span {
	dir := directory()
	if dir == "" {
		return nil
	}
	// Clipped, so a Set appends to a copy rather than into a slice the caller passed with room.
	s := &Span{dir: dir, kind: kind, key: key, attrs: slices.Clip(attrs), start: time.Now()}
	if t != nil {
		s.test = t.Name()
	}
	return s
}

// Set adds attributes to the span, or replaces those of the same name, before End: the database a
// helper named after its span started, how many attempts a drop took.
func (s *Span) Set(attrs ...Attr) {
	if s == nil {
		return
	}
	s.attrs = append(s.attrs, attrs...)
}

// Statement runs run, which sends one statement of a create or drop span, a CREATE DATABASE or a
// DROP DATABASE or one attempt of a retried one, and returns run's error unchanged. Each call adds
// an entry to the span's line, in order: when run started (stmt_start) and, once run returned,
// its seconds (stmt_seconds), whether it returned no error (created in a create span, dropped in
// a drop span) and, where its error is or wraps a *pgconn.PgError, the SQLSTATE and the server's
// source location that error names (sqlstate, pg_file, pg_line, pg_routine), each where the
// server sent it; never the error's text. The entry is in the span before run starts, so a run
// that never returns, one that calls runtime.Goexit or panics, leaves its start and no outcome:
// unknown, never "not run". A nil or ended span, or a span of another kind, only runs run, with
// no clock and no entry. Statement keeps no reference to run.
func (s *Span) Statement(run func() error) error {
	if s == nil || s.ended || statementOutcome(s.kind) == "" {
		return run()
	}
	if s.statements == nil {
		s.statements = s.first[:0]
	}
	i := len(s.statements)
	start := time.Now()
	s.statements = append(s.statements, statement{start: start})
	err := run()
	seconds := time.Since(start).Seconds()
	// By its index, since a Statement inside run can move the entries to a larger array.
	st := &s.statements[i]
	st.returned, st.seconds, st.failed = true, seconds, err != nil
	if pg, ok := errors.AsType[*pgconn.PgError](err); ok {
		st.sqlstate, st.file, st.line, st.routine = pg.Code, pg.File, pg.Line, pg.Routine
	}
	return err
}

// End stops the span's clock and appends its line, which says whether err, the helper's whole
// result, is non-nil. A create or drop span's line holds its statements beside it: under
// statements each Statement call's entry, in order, an empty array where there was none, and
// statement, "ran" where there was one and "not run" where there was none; the two replace an
// attribute of their names. A second End does nothing.
func (s *Span) End(err error) {
	if s == nil || s.ended {
		return
	}
	s.ended = true
	seconds := time.Since(s.start).Seconds()
	attrs := attrMap(s.attrs)
	if outcome := statementOutcome(s.kind); outcome != "" {
		entries := make([]map[string]any, len(s.statements))
		for i := range s.statements {
			entries[i] = s.statements[i].attrs(outcome)
		}
		if attrs == nil {
			attrs = make(map[string]any, 2)
		}
		attrs["statements"] = entries
		attrs["statement"] = "not run"
		if len(entries) > 0 {
			attrs["statement"] = "ran"
		}
	}
	record(s.dir, false, entry{Test: s.test, Kind: s.kind, Key: s.key, Attrs: attrs,
		Start: unixSeconds(s.start), Seconds: seconds, Error: err != nil})
}

// Migration runs fn, a migration a test applies by its own code and no store reports, in a
// "migrate" span of key "direct" that names the database, the version and the name, and returns
// fn's error unchanged.
func Migration(t testing.TB, database string, version int64, name string, fn func() error) error {
	s := Start(t, "migrate", "direct", DB(database), Int64("version", version), String("name", name))
	err := fn()
	s.End(err)
	return err
}

// Divert has the lines this process writes from now to t's end go to a directory of t's own, which
// it returns, and at t's end appends every line written there to the file of its name in the
// directory the lines went to before, so the record keeps them. A test that checks the spans its
// helpers record reads them there apart from the binary's other lines; a t.Setenv of
// DATABASE_COST_DIR alone would take out of the record every line the binary wrote while the test
// ran: the create and migrate of a shared template the test was the first of its binary to need, a
// template a helper built inside it, a background drop that ended meanwhile. storetest's
// TestTheHarnessRecordsASpanForEachDatabaseItMakes, the daemon store's
// TestTheStoreTestHelpersRecordASpanForTheirDatabaseWork and testdb's
// TestTheHelpersRecordASpanForEachDatabaseTheyMakeAndDrop divert so.
//
// The copy runs once t's DATABASE_COST_DIR is restored, holding the lock this process's appends
// take, so no line of the process falls inside it, and appends each file whole, in its order. With
// no directory set before the divert, the lines were going nowhere, and it copies nothing. A span
// that started before the divert ends in the directory it started under; one that starts within it
// and ends after t's cleanups is lost with t's directory. Like t.Setenv, it is not for a parallel
// test.
func Divert(t testing.TB) (dir string) {
	before := directory()
	dir = t.TempDir()
	// Registered before t.Setenv's restore, so it runs after it, and before the removal of dir,
	// which t.TempDir registered: a span started from then on writes under before, not into dir.
	t.Cleanup(func() {
		if before != "" {
			copyLines(dir, before)
		}
	})
	t.Setenv("DATABASE_COST_DIR", dir)
	return dir
}

// directory is where the lines go: DATABASE_COST_DIR, else go-test-events/database-cost under
// RUNNER_TEMP, else "", which records nothing.
func directory() string {
	if dir := os.Getenv("DATABASE_COST_DIR"); dir != "" {
		return dir
	}
	if runnerTemp := os.Getenv("RUNNER_TEMP"); runnerTemp != "" {
		return filepath.Join(runnerTemp, "go-test-events", "database-cost")
	}
	return ""
}

// Recording is whether this process's lines go anywhere now: whether DATABASE_COST_DIR or
// RUNNER_TEMP names a directory (directory). It reads the two variables at each call, as Start
// does, so a test's t.Setenv turns it on and off. Work done only for the record, a reading of a
// server's counters, runs only where it is true.
func Recording() bool { return directory() != "" }

// execRow is the id of the go-cpu-exec.py row of the binary's execution, or "none" outside it.
func execRow() string {
	if row := os.Getenv("GO_CPU_PARENT"); row != "" {
		return row
	}
	return "none"
}

// binaryPackage is the import path of the package the binary tests: its main package's path
// without the ".test" go gives a test binary's.
var binaryPackage = sync.OnceValue(func() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	return strings.TrimSuffix(info.Path, ".test")
})

// entry is one line of a span file.
type entry struct {
	V       int            `json:"v"`
	Package string         `json:"package"`
	PID     int            `json:"pid"`
	PPID    int            `json:"ppid"`
	ExecRow string         `json:"exec_row"`
	Test    string         `json:"test"`
	Kind    string         `json:"kind"`
	Key     string         `json:"key"`
	Attrs   map[string]any `json:"attrs,omitempty"`
	Start   float64        `json:"start"`
	Seconds float64        `json:"seconds"`
	Error   bool           `json:"error"`
}

// statement is the entry of one Statement call: when its run started and, once run returned, its
// seconds, whether it returned an error, and the fields of a *pgconn.PgError it returned, copied,
// so the span holds nothing of the error's text.
type statement struct {
	start    time.Time
	seconds  float64
	sqlstate string
	file     string
	routine  string
	line     int32
	returned bool
	failed   bool
}

// statementOutcome is the name of a statement entry's result in a span of kind: "created" in a
// create, "dropped" in a drop, and "" in a span of any other kind, which records no statement.
func statementOutcome(kind string) string {
	switch kind {
	case "create":
		return "created"
	case "drop":
		return "dropped"
	}
	return ""
}

// attrs is the entry as a line holds it, outcome naming its result. An entry whose run has not
// returned holds its start alone. A field of the PostgreSQL error that the server did not send is
// left out, and a text field that could be an address is refused, as an attribute's value is.
func (st *statement) attrs(outcome string) map[string]any {
	m := map[string]any{"stmt_start": unixSeconds(st.start)}
	if !st.returned {
		return m
	}
	m["stmt_seconds"] = st.seconds
	m[outcome] = !st.failed
	if st.sqlstate != "" {
		m["sqlstate"] = refuseAddress(st.sqlstate)
	}
	if st.file != "" {
		m["pg_file"] = refuseAddress(st.file)
	}
	if st.line != 0 {
		m["pg_line"] = st.line
	}
	if st.routine != "" {
		m["pg_routine"] = refuseAddress(st.routine)
	}
	return m
}

// writeMu holds one process's appends one at a time.
var writeMu sync.Mutex

// dropped is whether a line has failed to be written, so that the failure is said once.
var dropped atomic.Bool

// record fills the process's fields of e and appends it to <dir>/<exec row>-<pid>.jsonl, or to its
// parent's file, <exec row>-<ppid>.jsonl, where toParent. A line it cannot write is not written,
// and the first such failure of the process is one line on standard error: no test's result
// depends on the record, and the reader finds a file that is missing.
func record(dir string, toParent bool, e entry) {
	e.V = 1
	e.Package = binaryPackage()
	e.PID = os.Getpid()
	e.PPID = os.Getppid()
	e.ExecRow = execRow()
	e.Key = refuseAddress(e.Key)
	file := e.PID
	if toParent {
		file = e.PPID
	}
	if err := appendLine(dir, e.ExecRow+"-"+strconv.Itoa(file)+".jsonl", e); err != nil {
		drop(err)
	}
}

// drop says on standard error that a line was not written, and why, the first time of the process.
func drop(err error) {
	if dropped.CompareAndSwap(false, true) {
		fmt.Fprintf(os.Stderr, "testdbcost: a span line was not written, and this process writes no more of these notes: %v\n", err)
	}
}

// appendLine appends e and a newline to the file name in dir with one write(2).
func appendLine(dir, name string, e entry) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	writeMu.Lock()
	defer writeMu.Unlock()
	return appendFile(dir, name, line)
}

// copyLines appends each file of from to the file of its name in to, whole and in its order, with
// one write(2) each, holding writeMu. A file it cannot read or append is not copied, and is said
// as record says a line it cannot write.
func copyLines(from, to string) {
	writeMu.Lock()
	defer writeMu.Unlock()
	entries, err := os.ReadDir(from)
	if err != nil {
		drop(err)
		return
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(from, entry.Name()))
		if err == nil && len(data) > 0 {
			err = appendFile(to, entry.Name(), data)
		}
		if err != nil {
			drop(err)
		}
	}
}

// appendFile appends data to the file name in dir, which it makes, with one write(2). The caller
// holds writeMu.
func appendFile(dir, name string, data []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// attrMap is attrs as a line holds them, a later attribute replacing an earlier one of its name,
// with each name and text value that could be an address refused; nil when there are none.
func attrMap(attrs []Attr) map[string]any {
	if len(attrs) == 0 {
		return nil
	}
	m := make(map[string]any, len(attrs))
	for _, a := range attrs {
		value := a.Value
		if text, ok := value.(string); ok {
			value = refuseAddress(text)
		}
		m[refuseAddress(a.Key)] = value
	}
	return m
}

// refuseAddress is text, or "refused" where it holds "://" or "@", as a URL, a DSN's user and host
// or a password can.
func refuseAddress(text string) string {
	if strings.Contains(text, "://") || strings.Contains(text, "@") {
		return refused
	}
	return text
}

// unixSeconds is t in Unix seconds, to the microsecond, as go-cpu-exec.py writes a row's start.
func unixSeconds(t time.Time) float64 {
	return float64(t.UnixMicro()) / 1e6
}

// recordRun is the migrationtime observer: one "migrate" span of key "store" for each migration a
// store, or pgmigrate, applied in this process.
func recordRun(r migrationtime.Run) {
	dir := directory()
	if dir == "" {
		return
	}
	record(dir, false, entry{Kind: "migrate", Key: "store",
		Attrs: attrMap([]Attr{String("source", "store"), DB(r.Database), Int64("version", r.Version), String("name", r.Name)}),
		Start: unixSeconds(r.Start), Seconds: r.Seconds, Error: r.Failed})
}

// open writes the lines a binary writes at its start: one "open" line in its own file and, in a
// copy of a test binary that a test started, one "child" line in its parent's. A binary is such a
// copy when GO_CPU_PARENT names a row whose wrapper pid, the number after its last "-", is not
// the binary's parent: the wrapper starts the test binary itself, and a copy's parent is the test
// binary that started it, whose environment it inherited.
func open(dir string) {
	now := unixSeconds(time.Now())
	record(dir, false, entry{Kind: "open", Key: "init", Start: now})
	row := os.Getenv("GO_CPU_PARENT")
	cut := strings.LastIndexByte(row, '-')
	if cut < 0 {
		return
	}
	wrapper, err := strconv.Atoi(row[cut+1:])
	if err != nil || wrapper == os.Getppid() {
		return
	}
	record(dir, true, entry{Kind: "child", Key: "child", Attrs: attrMap([]Attr{Int("child_pid", os.Getpid())}), Start: now})
}

func init() {
	if dir := directory(); dir != "" {
		migrationtime.Observe(recordRun)
		open(dir)
	}
}
