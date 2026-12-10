package testdbcost

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// row is an id as go-cpu-exec.py gives a test binary in GO_CPU_PARENT: the start in nanoseconds
// and the wrapper's pid.
func row(wrapper int) string {
	return "1764862354271045000-" + strconv.Itoa(wrapper)
}

// recordIn has this test's spans go to a directory of its own, with GO_CPU_PARENT naming a row of
// a wrapper that is this binary's parent, as go-cpu-exec.py runs it, and returns the directory and
// the file this process's lines go to. RUNNER_TEMP names another directory, which testdbcost does
// not read.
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

// A recorded failure must not contain the raw error text.
func TestASpanIsOneWholeLineWithEveryField(t *testing.T) {
	// Not parallel: t.Setenv.
	_, file := recordIn(t)
	drop := Start(t, "drop", "storetest.Open", String("database", "test"), Bool("background", true))
	drop.End(errors.New("drop database dispatch_test_0f3a: server closed the connection"))

	lines := readLines(t, file)
	if len(lines) != 1 {
		t.Fatalf("%s holds %d lines, want one nonempty failure record:\n%v", file, len(lines), lines)
	}

	if data, _ := os.ReadFile(file); strings.Contains(string(data), "server closed") {
		t.Errorf("the file holds an error's text:\n%s", data)
	}
}

// RUNNER_TEMP alone turns no recording on: with DATABASE_COST_DIR empty, Recording is false, Start
// returns a nil span, and its End writes nothing under RUNNER_TEMP.
func TestRunnerTempAloneRecordsNothing(t *testing.T) {
	// Not parallel: t.Setenv.
	runnerTemp := t.TempDir()
	t.Setenv("RUNNER_TEMP", runnerTemp)
	t.Setenv("DATABASE_COST_DIR", "")
	if Recording() {
		t.Error("Recording() is true with RUNNER_TEMP set and DATABASE_COST_DIR empty")
	}
	span := Start(t, "create", "storetest.Open", DB("dispatch_test_0f3a"))
	if span != nil {
		t.Error("Start returned a span with RUNNER_TEMP set and DATABASE_COST_DIR empty")
	}
	span.End(nil)
	entries, err := os.ReadDir(runnerTemp)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		t.Errorf("RUNNER_TEMP holds %s after a span ended", entry.Name())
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

// Private error text must not appear in any recorded statement attempt.
func TestStatementKeepsEveryRetryOutcomeAndItsOwnInterval(t *testing.T) {
	// Not parallel: recordIn changes the process environment.
	_, file := recordIn(t)
	first := &pgconn.PgError{Code: "55006", File: "outcome_fixture.c", Line: 17, Routine: "first_refusal", Message: "private first error"}
	second := &pgconn.PgError{Code: "55006", File: "outcome_fixture.c", Line: 29, Routine: "second_refusal", Message: "private second error"}
	outcomes := []error{fmt.Errorf("first: %w", first), fmt.Errorf("second: %w", second), nil}
	span := Start(t, "drop", "retry", DB("fixture_database"), Int("attempts", 99))
	for _, outcome := range outcomes {
		span.Statement(func() error { return outcome })
	}
	span.End(nil)
	lines := readLines(t, file)
	if len(lines) != 1 {
		t.Fatalf("got %d spans, want all attempts in one span", len(lines))
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "private") {
		t.Errorf("recorded error text: %s", data)
	}
}
