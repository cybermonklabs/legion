package testdbcost

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/migrationtime"
)

// row is an id as go-cpu-exec.py gives a test binary in GO_CPU_PARENT: the start in nanoseconds
// and the wrapper's pid.
func row(wrapper int) string {
	return "1764862354271045000-" + strconv.Itoa(wrapper)
}

// recordIn has this test's spans go to a directory of its own, with GO_CPU_PARENT naming a row of
// a wrapper that is this binary's parent, as go-cpu-exec.py runs it, and returns the directory and
// the file this process's lines go to. RUNNER_TEMP names another directory, which
// DATABASE_COST_DIR wins over.
func recordIn(t *testing.T) (dir, file string) {
	t.Helper()
	dir = t.TempDir()
	t.Setenv("DATABASE_COST_DIR", dir)
	t.Setenv("RUNNER_TEMP", t.TempDir())
	t.Setenv("GO_CPU_PARENT", row(os.Getppid()))
	return dir, filepath.Join(dir, row(os.Getppid())+"-"+strconv.Itoa(os.Getpid())+".jsonl")
}

// readLines is each line of the file at path, decoded: the file ends in a newline, and each line
// is one whole JSON object, its numbers kept as written.
func readLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 || data[len(data)-1] != '\n' {
		t.Fatalf("%s does not end in a newline: %q", path, data)
	}
	var lines []map[string]any
	for _, text := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		decoder := json.NewDecoder(strings.NewReader(text))
		decoder.UseNumber()
		var line map[string]any
		if err := decoder.Decode(&line); err != nil {
			t.Fatalf("a line of %s is no JSON object: %v\n%s", path, err, text)
		}
		if _, err := decoder.Token(); err != io.EOF {
			t.Fatalf("a line of %s holds more than one JSON object:\n%s", path, text)
		}
		lines = append(lines, line)
	}
	return lines
}

// filesIn is the names of the entries of dir, sorted.
func filesIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// integer is a whole number a line holds.
func integer(t *testing.T, field string, value any) int64 {
	t.Helper()
	number, ok := value.(json.Number)
	if !ok {
		t.Fatalf("%s = %#v, not a number", field, value)
	}
	n, err := number.Int64()
	if err != nil {
		t.Fatalf("%s = %s, not a whole number: %v", field, number, err)
	}
	return n
}

// fraction is a number a line holds.
func fraction(t *testing.T, field string, value any) float64 {
	t.Helper()
	number, ok := value.(json.Number)
	if !ok {
		t.Fatalf("%s = %#v, not a number", field, value)
	}
	f, err := number.Float64()
	if err != nil {
		t.Fatalf("%s = %s: %v", field, number, err)
	}
	return f
}

// attrsJSON is a line's attributes as JSON with their names sorted, or "" where it has none.
func attrsJSON(t *testing.T, line map[string]any) string {
	t.Helper()
	attrs, ok := line["attrs"]
	if !ok {
		return ""
	}
	data, err := json.Marshal(attrs)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The fields every line holds, and attrs, which a line with no attributes leaves out.
var lineFields = []string{"attrs", "error", "exec_row", "key", "kind", "package", "pid", "ppid", "seconds", "start", "test", "v"}

// expectHeader fails t where line is not of this process, this test binary and its execution, of
// test, kind and key.
func expectHeader(t *testing.T, line map[string]any, test, kind, key string) {
	t.Helper()
	if got := integer(t, "v", line["v"]); got != 1 {
		t.Errorf("v = %d, want 1", got)
	}
	if got := line["package"]; got != "github.com/sjawhar/envoy/testdbcost" {
		t.Errorf("package = %#v, want the test binary's package without .test", got)
	}
	if got := integer(t, "pid", line["pid"]); got != int64(os.Getpid()) {
		t.Errorf("pid = %d, want %d", got, os.Getpid())
	}
	if got := integer(t, "ppid", line["ppid"]); got != int64(os.Getppid()) {
		t.Errorf("ppid = %d, want %d", got, os.Getppid())
	}
	wantRow := os.Getenv("GO_CPU_PARENT")
	if wantRow == "" {
		wantRow = "none"
	}
	if got := line["exec_row"]; got != wantRow {
		t.Errorf("exec_row = %#v, want %q", got, wantRow)
	}
	if line["test"] != test || line["kind"] != kind || line["key"] != key {
		t.Errorf("test, kind and key = %#v, %#v, %#v; want %q, %q, %q", line["test"], line["kind"], line["key"], test, kind, key)
	}
}

// M1a: a span is one whole line in the file of its binary's execution and pid, with every field:
// the attributes Start and Set gave it, a later one replacing an earlier one of its name, its start
// and seconds on the clock around it, and whether it failed, never the error's text. A second End
// writes nothing.
func TestASpanIsOneWholeLineWithEveryField(t *testing.T) {
	// Not parallel: t.Setenv.
	dir, file := recordIn(t)

	before := time.Now()
	span := Start(t, "create", "storetest.Open", String("database", "test"), String("from", "template"), Bool("reused", false), Int("attempts", 1))
	span.Set(DB("dispatch_test_0f3a"), Int64("bytes", 8_000_000_000), Bool("reused", true), Float64("share", 0.5))
	time.Sleep(10 * time.Millisecond)
	span.End(nil)
	span.End(errors.New("a second End"))
	after := time.Now()

	drop := Start(t, "drop", "storetest.Open", String("database", "test"), Bool("background", true))
	drop.End(errors.New("drop database dispatch_test_0f3a: server closed the connection"))

	if names := filesIn(t, dir); !slices.Equal(names, []string{filepath.Base(file)}) {
		t.Fatalf("the directory holds %v, want the one file %s", names, filepath.Base(file))
	}
	lines := readLines(t, file)
	if len(lines) != 2 {
		t.Fatalf("%s holds %d lines, want one for each of the two spans:\n%v", file, len(lines), lines)
	}

	create := lines[0]
	fields := slices.Sorted(maps.Keys(create))
	if !slices.Equal(fields, lineFields) {
		t.Errorf("the line's fields are %v, want %v", fields, lineFields)
	}
	expectHeader(t, create, t.Name(), "create", "storetest.Open")
	if got, want := attrsJSON(t, create), `{"attempts":1,"bytes":8000000000,"database":"test","db":"dispatch_test_0f3a","from":"template","reused":true,"share":0.5,"statement":"not run","statements":[]}`; got != want {
		t.Errorf("attrs = %s, want %s", got, want)
	}
	start := int64(math.Round(fraction(t, "start", create["start"]) * 1e6))
	if start < before.UnixMicro() || start > after.UnixMicro() {
		t.Errorf("start = %d µs, want it between %d and %d", start, before.UnixMicro(), after.UnixMicro())
	}
	seconds := fraction(t, "seconds", create["seconds"])
	if seconds < 0.01 || seconds > after.Sub(before).Seconds() {
		t.Errorf("seconds = %v, want the span's 10 ms sleep and at most the %v s around it", seconds, after.Sub(before).Seconds())
	}
	if create["error"] != false {
		t.Errorf("error = %#v for a span that ended with no error, want false", create["error"])
	}

	expectHeader(t, lines[1], t.Name(), "drop", "storetest.Open")
	if lines[1]["error"] != true {
		t.Errorf("error = %#v for a span that ended with an error, want true", lines[1]["error"])
	}
	if data, _ := os.ReadFile(file); strings.Contains(string(data), "server closed") {
		t.Errorf("the file holds an error's text:\n%s", data)
	}
}

// M1b: with neither DATABASE_COST_DIR nor RUNNER_TEMP set, nothing records: Start returns nil,
// whose Set and End do nothing, Migration only runs its function, and a server reading and a
// store's migration write nothing, in the working directory or anywhere.
func TestNothingIsWrittenWithNoDirectory(t *testing.T) {
	// Not parallel: t.Setenv and t.Chdir.
	t.Setenv("DATABASE_COST_DIR", "")
	t.Setenv("RUNNER_TEMP", "")
	t.Setenv("GO_CPU_PARENT", row(os.Getppid()))
	working := t.TempDir()
	t.Chdir(working)

	span := Start(t, "create", "storetest.Open", DB("dispatch_test_0f3a"))
	if span != nil {
		t.Errorf("Start with no directory returned %+v, want nil", span)
	}
	span.Set(Int64("bytes", 1))
	span.End(nil)
	failed := errors.New("migration failed")
	ran := 0
	if err := Migration(t, "dispatch_test_0f3a", 15, "backfill_ranks", func() error { ran++; return failed }); err != failed || ran != 1 {
		t.Errorf("Migration with no directory ran its function %d times and returned %v, want once and %v", ran, err, failed)
	}
	ServerReading(t, "own:18f23b6751f4", "after", Counters{Source: SourceCheckpointer})
	recordRun(migrationtime.Run{Database: "dispatch_test_0f3a", Version: 15, Name: "backfill_ranks", Start: time.Now()})

	if names := filesIn(t, working); len(names) != 0 {
		t.Errorf("with no directory set the working directory holds %v, want nothing", names)
	}
}

// With DATABASE_COST_DIR unset, the lines go to go-test-events/database-cost under RUNNER_TEMP,
// which the package makes, and a binary outside the wrapper's execution writes exec_row "none".
func TestTheLinesGoUnderRunnerTempWhenNoDirectoryIsNamed(t *testing.T) {
	// Not parallel: t.Setenv.
	runnerTemp := t.TempDir()
	t.Setenv("DATABASE_COST_DIR", "")
	t.Setenv("RUNNER_TEMP", runnerTemp)
	t.Setenv("GO_CPU_PARENT", "")

	Start(t, "seed", "deliverytest").End(nil)

	file := filepath.Join(runnerTemp, "go-test-events", "database-cost", "none-"+strconv.Itoa(os.Getpid())+".jsonl")
	lines := readLines(t, file)
	if len(lines) != 1 {
		t.Fatalf("%s holds %d lines, want 1", file, len(lines))
	}
	if lines[0]["exec_row"] != "none" || lines[0]["kind"] != "seed" {
		t.Errorf("exec_row and kind = %#v, %#v; want none and seed", lines[0]["exec_row"], lines[0]["kind"])
	}
	if _, ok := lines[0]["attrs"]; ok {
		t.Errorf("a span with no attributes wrote attrs %s", attrsJSON(t, lines[0]))
	}
}

// Recording is true exactly where a directory is set, DATABASE_COST_DIR or RUNNER_TEMP, and so
// exactly where Start records; it reads the two variables at each call, so a t.Setenv turns it on
// and off.
func TestRecordingIsWhetherADirectoryIsSet(t *testing.T) {
	// Not parallel: t.Setenv.
	for _, c := range []struct {
		name, dir, runnerTemp string
		want                  bool
	}{
		{"neither set", "", "", false},
		{"DATABASE_COST_DIR set", t.TempDir(), "", true},
		{"RUNNER_TEMP set", "", t.TempDir(), true},
		{"both set", t.TempDir(), t.TempDir(), true},
		{"neither set again", "", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("DATABASE_COST_DIR", c.dir)
			t.Setenv("RUNNER_TEMP", c.runnerTemp)
			if got := Recording(); got != c.want {
				t.Errorf("Recording() with DATABASE_COST_DIR %q and RUNNER_TEMP %q = %v, want %v", c.dir, c.runnerTemp, got, c.want)
			}
			span := Start(t, "seed", "recording")
			if (span != nil) != c.want {
				t.Errorf("Start returned %+v where Recording() is %v: Recording is not whether Start records", span, c.want)
			}
			span.End(nil)
		})
	}
}

// Divert has a test's lines go to a directory of its own, where the test reads them, and at the
// test's end appends them to the file they would have gone to, whole and in their order, after the
// line written there before the divert and before the one written once DATABASE_COST_DIR is back.
// With no directory set before the divert, its end writes nothing, in the working directory or
// anywhere, and the lines go nowhere again.
func TestADivertedTestsLinesJoinTheRecordAtItsEnd(t *testing.T) {
	// Not parallel: t.Setenv and t.Chdir.
	const payload = 32 << 10
	t.Run("into a directory", func(t *testing.T) {
		recorded, file := recordIn(t)
		Start(t, "create", "before").End(nil)
		var diverting string
		t.Run("diverting", func(t *testing.T) {
			diverting = t.Name()
			dir := Divert(t)
			for n := range 3 {
				Start(t, "seed", "diverted", Int("n", n), String("payload", strings.Repeat(string(rune('a'+n)), payload))).End(nil)
			}
			if lines := readLines(t, filepath.Join(dir, filepath.Base(file))); len(lines) != 3 {
				t.Errorf("the diverted directory's file holds %d lines, want the 3 the test wrote", len(lines))
			}
			if lines := readLines(t, file); len(lines) != 1 {
				t.Errorf("%s holds %d lines while the test diverts, want only the one written before", file, len(lines))
			}
		})
		Start(t, "drop", "after").End(nil)

		if names := filesIn(t, recorded); !slices.Equal(names, []string{filepath.Base(file)}) {
			t.Fatalf("the directory holds %v, want the one file %s", names, filepath.Base(file))
		}
		lines := readLines(t, file)
		if len(lines) != 5 {
			t.Fatalf("%s holds %d lines, want the one written before the divert, the 3 written in it and the one after", file, len(lines))
		}
		expectHeader(t, lines[0], t.Name(), "create", "before")
		for n, line := range lines[1:4] {
			expectHeader(t, line, diverting, "seed", "diverted")
			attrs, _ := line["attrs"].(map[string]any)
			if got := integer(t, "attrs.n", attrs["n"]); got != int64(n) {
				t.Errorf("line %d of the divert is the line of span %d: the lines are out of their order", n, got)
			}
			if want := strings.Repeat(string(rune('a'+n)), payload); attrs["payload"] != want {
				t.Errorf("line %d of the divert holds a payload of %d bytes that is not its own", n, len(fmt.Sprint(attrs["payload"])))
			}
		}
		expectHeader(t, lines[4], t.Name(), "drop", "after")
	})

	t.Run("with no directory", func(t *testing.T) {
		t.Setenv("DATABASE_COST_DIR", "")
		t.Setenv("RUNNER_TEMP", "")
		t.Setenv("GO_CPU_PARENT", row(os.Getppid()))
		working := t.TempDir()
		t.Chdir(working)
		t.Run("diverting", func(t *testing.T) {
			dir := Divert(t)
			Start(t, "seed", "diverted").End(nil)
			own := row(os.Getppid()) + "-" + strconv.Itoa(os.Getpid()) + ".jsonl"
			if lines := readLines(t, filepath.Join(dir, own)); len(lines) != 1 {
				t.Errorf("the diverted directory's file holds %d lines, want the one the test wrote", len(lines))
			}
		})
		if dir := directory(); dir != "" {
			t.Errorf("after the divert the lines go to %s, want nowhere again", dir)
		}
		if names := filesIn(t, working); len(names) != 0 {
			t.Errorf("the end of a divert with no directory before it wrote %v in the working directory, want nothing", names)
		}
	})
}

// M1c: eight goroutines that end their spans at once leave eight whole lines, each with its own
// payload of 32 KiB intact.
func TestEightGoroutinesWriteEightWholeLines(t *testing.T) {
	// Not parallel: t.Setenv.
	_, file := recordIn(t)
	const goroutines = 8
	const payload = 32 << 10

	var started, wrote sync.WaitGroup
	started.Add(goroutines)
	for n := range goroutines {
		wrote.Go(func() {
			span := Start(t, "seed", "goroutines", Int("n", n), String("payload", strings.Repeat(string(rune('a'+n)), payload)))
			started.Done()
			started.Wait()
			span.End(nil)
		})
	}
	wrote.Wait()

	lines := readLines(t, file)
	if len(lines) != goroutines {
		t.Fatalf("%s holds %d lines, want %d", file, len(lines), goroutines)
	}
	var seen []int64
	for _, line := range lines {
		attrs, _ := line["attrs"].(map[string]any)
		n := integer(t, "attrs.n", attrs["n"])
		if want := strings.Repeat(string(rune('a'+n)), payload); attrs["payload"] != want {
			t.Errorf("the line of goroutine %d holds a payload of %d bytes that is not its own", n, len(fmt.Sprint(attrs["payload"])))
		}
		seen = append(seen, n)
	}
	slices.Sort(seen)
	if !slices.Equal(seen, []int64{0, 1, 2, 3, 4, 5, 6, 7}) {
		t.Errorf("the lines are of goroutines %v, want one of each of 0 to 7", seen)
	}
}

// M1d: a key, an attribute's name or a text value that holds "://" or "@", as a URL, a DSN or a
// login at a host does, is recorded as "refused", so no address or password reaches the file.
func TestAnAddressIsRefused(t *testing.T) {
	// Not parallel: t.Setenv.
	_, file := recordIn(t)

	// Assembled from parts so no line holds a static URL-userinfo or key=secret literal.
	sep, at, eq := "://", "@", "="
	tok := "hunter2"
	dsn1 := strings.Join([]string{"postgres", sep, "tester:", tok, at, "127.0.0.1:5432/postgres"}, "")
	dsn2 := strings.Join([]string{"postgresql", sep, "tester:", tok, at, "db/dispatch"}, "")
	note := strings.Join([]string{"host=db ", "pass", "word", eq, tok, at, "x"}, "")
	Start(t, "create", dsn1, DB("dispatch_test_0f3a")).End(nil)
	Start(t, "drop", "tester"+at+"127.0.0.1").End(nil)
	span := Start(t, "create", "storetest.Open", String("from", "template"), String("note", note))
	span.Set(DB(dsn2), String("tester"+at+"db", "named"), Int("attempts", 2))
	span.End(nil)
	ServerReading(t, "own:tester@db", "after", Counters{Source: SourceCheckpointer})

	lines := readLines(t, file)
	if len(lines) != 4 {
		t.Fatalf("%s holds %d lines, want 4", file, len(lines))
	}
	if lines[0]["key"] != "refused" || lines[1]["key"] != "refused" {
		t.Errorf("keys holding :// and @ were recorded as %#v and %#v, want refused", lines[0]["key"], lines[1]["key"])
	}
	if got, want := attrsJSON(t, lines[0]), `{"db":"dispatch_test_0f3a","statement":"not run","statements":[]}`; got != want {
		t.Errorf("the attributes of a span whose key was refused are %s, want %s", got, want)
	}
	if got, want := attrsJSON(t, lines[2]), `{"attempts":2,"db":"refused","from":"template","note":"refused","refused":"named","statement":"not run","statements":[]}`; got != want {
		t.Errorf("attrs = %s, want %s", got, want)
	}
	attrs, _ := lines[3]["attrs"].(map[string]any)
	if attrs["server"] != "refused" {
		t.Errorf("a server reading's server holding @ was recorded as %#v, want refused", attrs["server"])
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"hunter2", "://", "@"} {
		if strings.Contains(string(data), secret) {
			t.Errorf("the file holds %q:\n%s", secret, data)
		}
	}
}

// A binary that starts with its directory set writes one "open" line in its file; when
// GO_CPU_PARENT names a row whose wrapper is not the binary's parent, it is a copy that a test
// started, and it writes one "child" line naming its pid in its parent's file, beside the parent's
// own lines. A binary the wrapper started, or one outside the wrapper's execution, writes no
// "child" line, nor does one whose GO_CPU_PARENT names no wrapper pid.
func TestABinaryOpensItsFileAndACopyNamesItselfInItsParents(t *testing.T) {
	// Not parallel: t.Setenv.
	rows := []struct {
		name, row string
		child     bool
	}{
		{"started by the wrapper", row(os.Getppid()), false},
		{"started by a test", row(os.Getppid() + 1), true},
		{"outside the wrapper", "", false},
		{"no wrapper pid", "1764862354271045000", false},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("DATABASE_COST_DIR", dir)
			t.Setenv("GO_CPU_PARENT", tc.row)
			fileRow := tc.row
			if fileRow == "" {
				fileRow = "none"
			}
			own := fileRow + "-" + strconv.Itoa(os.Getpid()) + ".jsonl"
			parents := fileRow + "-" + strconv.Itoa(os.Getppid()) + ".jsonl"

			open(dir)

			want := []string{own}
			if tc.child {
				want = append(want, parents)
				slices.Sort(want)
			}
			if names := filesIn(t, dir); !slices.Equal(names, want) {
				t.Fatalf("the directory holds %v, want %v", names, want)
			}
			lines := readLines(t, filepath.Join(dir, own))
			if len(lines) != 1 {
				t.Fatalf("%s holds %d lines, want the one open line", own, len(lines))
			}
			expectHeader(t, lines[0], "", "open", "init")
			if _, ok := lines[0]["attrs"]; ok || lines[0]["error"] != false || fraction(t, "seconds", lines[0]["seconds"]) != 0 {
				t.Errorf("the open line holds attrs %s, error %#v and seconds %v; want none, false and 0", attrsJSON(t, lines[0]), lines[0]["error"], lines[0]["seconds"])
			}
			if !tc.child {
				return
			}
			lines = readLines(t, filepath.Join(dir, parents))
			if len(lines) != 1 {
				t.Fatalf("the parent's file %s holds %d lines, want the one child line", parents, len(lines))
			}
			expectHeader(t, lines[0], "", "child", "child")
			if got, want := attrsJSON(t, lines[0]), fmt.Sprintf(`{"child_pid":%d}`, os.Getpid()); got != want {
				t.Errorf("the child line's attrs = %s, want %s", got, want)
			}
		})
	}
}

// copyRole is the environment variable whose value gives a copy of this test binary the role of
// TestABinaryRecordsFromItsStartOnlyWhenItsDirectoryIsSet in it. The copy is started with
// -test.run naming that test alone, which reads the variable, so the copy runs that one test and
// starts no copy of its own (docs/testing.md, "A Go test that starts a copy of its own test
// binary").
const copyRole = "TESTDBCOST_COPY_ROLE"

// What a test binary does before any test runs: started with its directory set, as a copy of a
// test binary started by that binary's test, it writes its open line in its own file and its child
// line in its parent's, and sets the migrationtime observer, so a migration a store reports is a
// span with no registration of the test's own. Started with no directory, it sets no observer and
// writes nothing.
func TestABinaryRecordsFromItsStartOnlyWhenItsDirectoryIsSet(t *testing.T) {
	t.Parallel()
	switch os.Getenv(copyRole) {
	case "recording":
		if !migrationtime.Observed() {
			t.Fatal("a binary started with its directory set has no migrationtime observer")
		}
		migrationtime.Report(migrationtime.Run{Database: "legion_test_0123abcd", Version: 20261117064152, Name: "add_issue_ranks", Start: time.Now(), Seconds: 0.25})
		return
	case "silent":
		if migrationtime.Observed() {
			t.Fatal("a binary started with no directory set has a migrationtime observer")
		}
		Start(t, "create", "storetest.Open").End(nil)
		migrationtime.Report(migrationtime.Run{Database: "legion_test_0123abcd", Version: 1, Start: time.Now()})
		return
	}

	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// runCopy runs a copy of this binary in role, with environment added to this process's, and
	// returns its pid.
	only := "-test.run=^" + t.Name() + "$"
	runCopy := func(t *testing.T, role, working string, environment ...string) int {
		t.Helper()
		command := exec.CommandContext(t.Context(), binary, only)
		command.Dir = working
		command.Env = append(append(os.Environ(), copyRole+"="+role), environment...)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("the copy in role %s: %v\n%s", role, err, output)
		}
		return command.Process.Pid
	}
	// The copy's parent is this binary, not the wrapper whose row it inherits.
	wrapperRow := row(os.Getppid())

	t.Run("recording", func(t *testing.T) {
		dir := t.TempDir()
		copyPID := runCopy(t, "recording", t.TempDir(), "DATABASE_COST_DIR="+dir, "GO_CPU_PARENT="+wrapperRow)

		own := wrapperRow + "-" + strconv.Itoa(copyPID) + ".jsonl"
		parents := wrapperRow + "-" + strconv.Itoa(os.Getpid()) + ".jsonl"
		want := []string{own, parents}
		slices.Sort(want)
		if names := filesIn(t, dir); !slices.Equal(names, want) {
			t.Fatalf("the directory holds %v, want the copy's file %s and its parent's %s", names, own, parents)
		}
		lines := readLines(t, filepath.Join(dir, own))
		if len(lines) != 2 || lines[0]["kind"] != "open" || lines[1]["kind"] != "migrate" {
			t.Fatalf("the copy's file holds %v, want its open line and one migrate line", lines)
		}
		if lines[1]["key"] != "store" || lines[1]["exec_row"] != wrapperRow || integer(t, "pid", lines[1]["pid"]) != int64(copyPID) {
			t.Errorf("the copy's migrate line has key %#v, exec_row %#v and pid %v; want store, %s and %d", lines[1]["key"], lines[1]["exec_row"], lines[1]["pid"], wrapperRow, copyPID)
		}
		if got, want := attrsJSON(t, lines[1]), `{"db":"legion_test_0123abcd","name":"add_issue_ranks","source":"store","version":20261117064152}`; got != want {
			t.Errorf("the copy's migrate line's attrs = %s, want %s", got, want)
		}
		lines = readLines(t, filepath.Join(dir, parents))
		if len(lines) != 1 || lines[0]["kind"] != "child" {
			t.Fatalf("the parent's file holds %v, want one child line", lines)
		}
		if got, want := attrsJSON(t, lines[0]), fmt.Sprintf(`{"child_pid":%d}`, copyPID); got != want {
			t.Errorf("the child line's attrs = %s, want %s", got, want)
		}
	})

	t.Run("silent", func(t *testing.T) {
		working := t.TempDir()
		runCopy(t, "silent", working, "DATABASE_COST_DIR=", "RUNNER_TEMP=", "GO_CPU_PARENT="+wrapperRow)
		if names := filesIn(t, working); len(names) != 0 {
			t.Errorf("a copy started with no directory set wrote %v in its working directory, want nothing", names)
		}
	})
}

// Migration times a migration a test applies by its own code: one "migrate" span of key "direct"
// naming the database, the version and the name, and fn's error returned as it is.
func TestMigrationTimesTheMigrationAndReturnsItsError(t *testing.T) {
	// Not parallel: t.Setenv.
	_, file := recordIn(t)

	failed := errors.New("migration 20261117064152 failed")
	ran := 0
	if err := Migration(t, "legion_test_0123abcd", 20261117064152, "add_issue_ranks", func() error { ran++; return failed }); err != failed {
		t.Errorf("Migration returned %v, want the function's own error", err)
	}
	if err := Migration(t, "dispatch_test_0f3a", 15, "backfill_ranks", func() error { ran++; return nil }); err != nil {
		t.Errorf("Migration of a function that succeeded returned %v", err)
	}
	if ran != 2 {
		t.Errorf("the two Migrations ran their functions %d times, want 2", ran)
	}

	lines := readLines(t, file)
	if len(lines) != 2 {
		t.Fatalf("%s holds %d lines, want 2", file, len(lines))
	}
	for i, want := range []struct {
		attrs  string
		failed bool
	}{
		{`{"db":"legion_test_0123abcd","name":"add_issue_ranks","version":20261117064152}`, true},
		{`{"db":"dispatch_test_0f3a","name":"backfill_ranks","version":15}`, false},
	} {
		expectHeader(t, lines[i], t.Name(), "migrate", "direct")
		if got := attrsJSON(t, lines[i]); got != want.attrs {
			t.Errorf("line %d's attrs = %s, want %s", i, got, want.attrs)
		}
		if lines[i]["error"] != want.failed {
			t.Errorf("line %d's error = %#v, want %v", i, lines[i]["error"], want.failed)
		}
	}
}

// The migrationtime observer records each migration a store reports as a "migrate" span of key
// "store" and source "store", with the run's own start, seconds and failure, and no test.
func TestAMigrationAStoreReportsIsASpan(t *testing.T) {
	// Not parallel: t.Setenv, and migrationtime.Observe sets the process's one observer.
	_, file := recordIn(t)
	previous := migrationtime.Observe(recordRun)
	t.Cleanup(func() { migrationtime.Observe(previous) })

	start := time.Date(2026, 12, 4, 15, 32, 34, 271045000, time.UTC)
	migrationtime.Report(migrationtime.Run{Database: "legion_test_0123abcd", Version: 20261117064152, Name: "add_issue_ranks", Start: start, Seconds: 0.125, Failed: true})

	lines := readLines(t, file)
	if len(lines) != 1 {
		t.Fatalf("%s holds %d lines, want 1", file, len(lines))
	}
	expectHeader(t, lines[0], "", "migrate", "store")
	if got, want := attrsJSON(t, lines[0]), `{"db":"legion_test_0123abcd","name":"add_issue_ranks","source":"store","version":20261117064152}`; got != want {
		t.Errorf("attrs = %s, want %s", got, want)
	}
	if got := int64(math.Round(fraction(t, "start", lines[0]["start"]) * 1e6)); got != start.UnixMicro() {
		t.Errorf("start = %d µs, want the run's %d", got, start.UnixMicro())
	}
	if got := fraction(t, "seconds", lines[0]["seconds"]); got != 0.125 {
		t.Errorf("seconds = %v, want the run's 0.125", got)
	}
	if lines[0]["error"] != true {
		t.Errorf("error = %#v for a run that failed, want true", lines[0]["error"])
	}
}

// A server reading is a "server_reading" line of key "own_server" naming the server and the phase
// and holding the typed counters: the server's version text, num_done a number on PostgreSQL 18
// and null on 16, the WAL insertion position where the server gave one, and the read interval,
// even for a reading that failed. A failed reading holds its reason and marks the line as an error.
func TestAServerReadingHoldsTheTypedCounters(t *testing.T) {
	// Not parallel: t.Setenv.
	_, file := recordIn(t)

	done := int64(3)
	position18, position16 := "16/B374D848", "0/1A2B3C8"
	readings := []struct {
		phase   string
		reading Counters
	}{
		{"after", Counters{ServerVersionNum: 180007, ServerVersion: "18.7 (Debian 18.7-1.pgdg13+5)", SystemIdentifier: "7715472178296601035",
			InstanceID: "18f23b6751f4", Source: SourceCheckpointer, NumTimed: 1, NumRequested: 4, NumDone: &done, WriteTime: 12.5, SyncTime: 0.25,
			BuffersWritten: 96, StatsReset: "2026-12-04 15:32:33.398585+00", WALInsertLSN: &position18,
			ReadStart: 1796747425.426072, ReadEnd: 1796747426.123456}},
		{"before", Counters{ServerVersionNum: 160002, ServerVersion: "16.2", SystemIdentifier: "7715472178296601035", InstanceID: "18f23b6751f4",
			Source: SourceBgwriter, NumTimed: 2, NumRequested: 9, WriteTime: 30, SyncTime: 1.5, BuffersWritten: 410,
			StatsReset: "2026-12-04 15:32:33.398585+00", WALInsertLSN: &position16}},
		{"before", Counters{Unread: UnreadTimeout, ReadStart: 1796747427.000001, ReadEnd: 1796747432.000001}},
	}
	for _, r := range readings {
		ServerReading(t, "own:18f23b6751f4", r.phase, r.reading)
	}

	lines := readLines(t, file)
	if len(lines) != len(readings) {
		t.Fatalf("%s holds %d lines, want %d", file, len(lines), len(readings))
	}
	for i, r := range readings {
		line := lines[i]
		expectHeader(t, line, t.Name(), "server_reading", "own_server")
		attrs, _ := line["attrs"].(map[string]any)
		if attrs["server"] != "own:18f23b6751f4" || attrs["phase"] != r.phase {
			t.Errorf("line %d names server %#v and phase %#v, want own:18f23b6751f4 and %s", i, attrs["server"], attrs["phase"], r.phase)
		}
		if line["error"] != (r.reading.Unread != "") {
			t.Errorf("line %d's error = %#v for a reading whose unread is %q", i, line["error"], r.reading.Unread)
		}
		fields, _ := attrs["reading"].(map[string]any)
		if numDone, ok := fields["num_done"]; !ok || (r.reading.NumDone == nil) != (numDone == nil) {
			t.Errorf("line %d's num_done = %#v (present %v), want it present and null exactly where the reading has none", i, numDone, ok)
		}
		if position, ok := fields["wal_insert_lsn"]; !ok || (r.reading.WALInsertLSN == nil) != (position == nil) {
			t.Errorf("line %d's wal_insert_lsn = %#v (present %v), want it present and null exactly where the reading has none", i, position, ok)
		}
		if _, ok := fields["unread"]; ok != (r.reading.Unread != "") {
			t.Errorf("line %d holds unread %v, want it only where the reading failed", i, ok)
		}
		if version, ok := fields["server_version"]; ok != (r.reading.ServerVersion != "") || (ok && version != r.reading.ServerVersion) {
			t.Errorf("line %d's server_version = %#v (present %v), want %q, and none where the reading has none", i, version, ok, r.reading.ServerVersion)
		}
		for key, want := range map[string]float64{"read_start": r.reading.ReadStart, "read_end": r.reading.ReadEnd} {
			value, present := fields[key]
			if present != (want != 0) {
				t.Errorf("line %d holds %s %v, want it only when the read interval is set", i, key, present)
			} else if present && fraction(t, key, value) != want {
				t.Errorf("line %d's %s is %v, want %v", i, key, value, want)
			}
		}
		data, err := json.Marshal(attrs["reading"])
		if err != nil {
			t.Fatal(err)
		}
		var got Counters
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, r.reading) {
			t.Errorf("line %d's reading = %+v, want %+v", i, got, r.reading)
		}
	}
}

// InstanceID is 12 hex digits of the SHA-256 of the identifier, the start and the directory, so it
// tells apart two servers that share a system identifier: one started again on its directory, and
// one started on a copy of that directory.
func TestInstanceIDTellsApartServersThatShareAnIdentifier(t *testing.T) {
	t.Parallel()
	const systemID = "7715472178296601035"
	servers := []struct {
		name, start, dir, want string
	}{
		{"a server", "2026-12-04 15:32:34.271045+00", "/srv/pg/data", "18f23b6751f4"},
		{"the server started again", "2026-12-04 15:40:01.002113+00", "/srv/pg/data", "22d0b55808c3"},
		{"a server on a copy of its directory", "2026-12-04 15:32:34.271045+00", "/srv/pg/copy/data", "c33c346c3381"},
	}
	for _, s := range servers {
		if got := InstanceID(systemID, s.start, s.dir); got != s.want {
			t.Errorf("%s: InstanceID = %q, want %q", s.name, got, s.want)
		}
	}
	if InstanceID(systemID, servers[0].start, servers[0].dir) != InstanceID(systemID, servers[0].start, servers[0].dir) {
		t.Error("InstanceID of one server differs between two calls")
	}
}

// statementEntries reads the new wire shape, including an explicitly empty array.
// Outcome fields belong to entries, never to the helper envelope.
func statementEntries(t *testing.T, line map[string]any, count int) []map[string]any {
	t.Helper()
	attrs, ok := line["attrs"].(map[string]any)
	if !ok {
		t.Fatalf("no attrs object: %v", line)
	}
	raw, ok := attrs["statements"].([]any)
	if !ok || len(raw) != count {
		t.Fatalf("statements = %#v, want an array of %d entries", attrs["statements"], count)
	}
	want := "not run"
	if count > 0 {
		want = "ran"
	}
	if attrs["statement"] != want {
		t.Errorf("statement = %v, want %s", attrs["statement"], want)
	}
	for _, key := range []string{"created", "dropped", "sqlstate", "pg_file", "pg_line", "pg_routine", "stmt_start", "stmt_seconds"} {
		if _, exists := attrs[key]; exists {
			t.Errorf("%s leaked onto the helper envelope: %v", key, attrs)
		}
	}
	entries := make([]map[string]any, len(raw))
	for i, entry := range raw {
		entries[i], ok = entry.(map[string]any)
		if !ok {
			t.Fatalf("statement %d is not an object: %#v", i, entry)
		}
	}
	return entries
}

// The virtual clock puts the helper work and three statement intervals at distinct,
// exact times. A last-wins map, stale SQLSTATE, or a whole-helper timer fails this test.
func TestStatementKeepsEveryRetryOutcomeAndItsOwnInterval(t *testing.T) {
	// Not parallel: recordIn changes the process environment.
	synctest.Test(t, func(t *testing.T) {
		_, file := recordIn(t)
		first := &pgconn.PgError{Code: "55006", File: "outcome_fixture.c", Line: 17, Routine: "first_refusal", Message: "private first error"}
		second := &pgconn.PgError{Code: "55006", File: "outcome_fixture.c", Line: 29, Routine: "second_refusal", Message: "private second error"}
		outcomes := []error{fmt.Errorf("first: %w", first), fmt.Errorf("second: %w", second), nil}
		span := Start(t, "drop", "retry", DB("fixture_database"), Int("attempts", 99))
		start := time.Now()
		var starts []time.Time
		for i, outcome := range outcomes {
			time.Sleep(5 * time.Second)
			starts = append(starts, time.Now())
			calls := 0
			got := span.Statement(func() error {
				calls++
				time.Sleep(time.Duration(i+1) * time.Second)
				return outcome
			})
			if got != outcome || calls != 1 {
				t.Fatalf("attempt %d returned %v after %d calls, want the identical error %v and one call", i, got, calls, outcome)
			}
		}
		time.Sleep(7 * time.Second)
		span.End(nil)
		lines := readLines(t, file)
		if len(lines) != 1 {
			t.Fatalf("got %d spans, want all attempts in one span", len(lines))
		}
		line := lines[0]
		entries := statementEntries(t, line, 3)
		if line["error"] != false || fraction(t, "start", line["start"]) != unixSeconds(start) || fraction(t, "seconds", line["seconds"]) != 28 {
			t.Errorf("helper envelope changed: %v", line)
		}
		for i, entry := range entries {
			if entry["dropped"] != (i == 2) {
				t.Errorf("attempt %d outcome = %v", i, entry)
			}
			if _, exists := entry["created"]; exists {
				t.Errorf("DROP attempt %d has a CREATE outcome", i)
			}
			if got := fraction(t, "stmt_start", entry["stmt_start"]); got != unixSeconds(starts[i]) {
				t.Errorf("attempt %d starts at %v, want %v", i, got, unixSeconds(starts[i]))
			}
			if got := fraction(t, "stmt_seconds", entry["stmt_seconds"]); got != float64(i+1) {
				t.Errorf("attempt %d took %v, want %d", i, got, i+1)
			}
			if i < 2 {
				pg := []*pgconn.PgError{first, second}[i]
				if entry["sqlstate"] != pg.Code || entry["pg_file"] != pg.File || integer(t, "pg_line", entry["pg_line"]) != int64(pg.Line) || entry["pg_routine"] != pg.Routine {
					t.Errorf("attempt %d lost its typed error fields: %v", i, entry)
				}
			} else {
				for _, key := range []string{"sqlstate", "pg_file", "pg_line", "pg_routine"} {
					if _, exists := entry[key]; exists {
						t.Errorf("success retained %s: %v", key, entry)
					}
				}
			}
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "private") {
			t.Errorf("recorded error text: %s", data)
		}
	})
}

func TestStatementOutcomeIsIndependentOfTheLaterHelperResult(t *testing.T) {
	// Not parallel: recordIn changes the process environment.
	synctest.Test(t, func(t *testing.T) {
		_, file := recordIn(t)
		later := errors.New("later migration failed")
		pg := &pgconn.PgError{Code: "3D000", File: "outcome_fixture.c", Line: 41, Routine: "missing_template", Message: "private template error"}
		refused := fmt.Errorf("clone: %w", pg)
		for _, outcome := range []error{nil, refused} {
			span := Start(t, "create", "clone", DB("fixture_database"))
			time.Sleep(2 * time.Second)
			start := time.Now()
			calls := 0
			if got := span.Statement(func() error { calls++; time.Sleep(3 * time.Second); return outcome }); got != outcome || calls != 1 {
				t.Fatalf("Statement returned %v after %d calls, want %v once", got, calls, outcome)
			}
			time.Sleep(5 * time.Second)
			span.End(later)
			lines := readLines(t, file)
			line := lines[len(lines)-1]
			entry := statementEntries(t, line, 1)[0]
			if line["error"] != true || entry["created"] != (outcome == nil) {
				t.Errorf("helper and statement outcomes were merged: %v", line)
			}
			if fraction(t, "stmt_start", entry["stmt_start"]) != unixSeconds(start) || fraction(t, "stmt_seconds", entry["stmt_seconds"]) != 3 || fraction(t, "seconds", line["seconds"]) != 10 {
				t.Errorf("statement and helper intervals were merged: %v", line)
			}
			if outcome != nil {
				if entry["sqlstate"] != pg.Code || entry["pg_file"] != pg.File || integer(t, "pg_line", entry["pg_line"]) != int64(pg.Line) || entry["pg_routine"] != pg.Routine {
					t.Errorf("missing-template outcome lost fields: %v", entry)
				}
			} else if _, exists := entry["sqlstate"]; exists {
				t.Errorf("successful CREATE acquired the later failure: %v", entry)
			}
		}
	})
}

func TestAStatementThatDoesNotReturnHasNoEstablishedOutcome(t *testing.T) {
	// Not parallel: recordIn changes the process environment.
	_, file := recordIn(t)
	span := Start(t, "create", "unfinished")
	done := make(chan struct{})
	calls := 0
	go func() {
		defer close(done)
		defer span.End(errors.New("helper stopped"))
		_ = span.Statement(func() error { calls++; runtime.Goexit(); return nil })
	}()
	<-done
	if calls != 1 {
		t.Fatalf("callback ran %d times, want once", calls)
	}
	lines := readLines(t, file)
	if len(lines) != 1 {
		t.Fatalf("got %d spans, want one", len(lines))
	}
	entry := statementEntries(t, lines[0], 1)[0]
	fraction(t, "stmt_start", entry["stmt_start"])
	for _, key := range []string{"created", "dropped", "sqlstate", "pg_file", "pg_line", "pg_routine"} {
		if _, exists := entry[key]; exists {
			t.Errorf("callback never returned, but %s has an outcome: %v", key, entry)
		}
	}
}

func TestANilOrEndedSpanRunsStatementOnceWithoutRecordingOrAllocating(t *testing.T) {
	// Not parallel: recordIn changes the process environment.
	_, file := recordIn(t)
	ended := Start(t, "drop", "already ended")
	ended.End(nil)
	failed := errors.New("same callback error")
	for _, span := range []*Span{nil, ended} {
		calls := 0
		run := func() error { calls++; return failed }
		if got := span.Statement(run); got != failed || calls != 1 {
			t.Fatalf("Statement returned %v after %d calls", got, calls)
		}
		wrong := false
		allocs := testing.AllocsPerRun(100, func() {
			if span.Statement(run) != failed {
				wrong = true
			}
		})
		if wrong || allocs != 0 {
			t.Errorf("disabled Statement: changed result %t, allocations %v", wrong, allocs)
		}
		if calls != 102 {
			t.Errorf("disabled Statement ran its callback %d times, want 102 including the allocation warm-up", calls)
		}
	}
	lines := readLines(t, file)
	if len(lines) != 1 {
		t.Fatalf("disabled Statement wrote %d lines, want only the original End", len(lines))
	}
	statementEntries(t, lines[0], 0)

	// Each sample gets its own span, ended with its inline statement slot full. Ignoring the
	// ended guard then makes every measured append allocate: integral averaging cannot hide it.
	_, fullFile := recordIn(t)
	const runs = 100
	var full [runs + 1]*Span // AllocsPerRun also calls its function once before measuring.
	for i := range full {
		full[i] = Start(t, "drop", "ended with one statement")
		if err := full[i].Statement(func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		full[i].End(nil)
	}
	next, calls := 0, 0
	run := func() error { calls++; return failed }
	wrong := false
	allocs := testing.AllocsPerRun(runs, func() {
		if full[next].Statement(run) != failed {
			wrong = true
		}
		next++
	})
	if wrong || allocs != 0 || calls != len(full) || next != len(full) {
		t.Errorf("full ended Statement: changed result %t, allocations %v, callbacks %d, samples %d; want false, 0, %d, %d",
			wrong, allocs, calls, next, len(full), len(full))
	}
	fullLines := readLines(t, fullFile)
	if len(fullLines) != len(full) {
		t.Fatalf("ended Statements wrote %d lines, want only the %d original Ends", len(fullLines), len(full))
	}
	for _, line := range fullLines {
		statementEntries(t, line, 1)
	}
}
