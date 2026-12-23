// Package linequery runs a query file of packages/envoy/docs/queries with the pinned DuckDB, as the
// measurement runs it over its copy of the log store: each kept line or record becomes a Cloud
// Logging entry in the form of testdata/copied-entry.json, an entry read from the store, and the
// stream read, the consumer-list reads, the repeated session-registry reads and the native-context
// head reads are written in docs/queries/schemas.md's schema.
//
// DUCKDB names the DuckDB command-line program of .github/ci-tools.yaml's duckdb row: an absolute
// path, or a path in the test's runfiles as Bazel's $(rlocationpath //bazel/tools:duckdb) gives
// it. A test without it fails; it never skips.
package linequery

import (
	"bytes"
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/docs/queries"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Entry is one line or record that a program wrote to standard error, as the copy keeps it.
type Entry struct {
	// Line is the JSON object the program wrote. Its `time` (RFC 3339) is the entry's own
	// timestamp, and its `severity`, or its `level` where it has none, the entry's severity; the
	// whole object is the entry's jsonPayload.
	Line string
	// Received is when Logging received the entry; the zero time is the line's own time.
	Received time.Time
}

// StoredMessage is one row of the stream read.
type StoredMessage struct {
	Seq          uint64    `json:"seq"`
	Time         time.Time `json:"time"`
	Subject      string    `json:"subject"`
	Family       string    `json:"family"`
	DataBytes    uint64    `json:"data_bytes"`
	SenderNotice string    `json:"sender_notice"`
}

// Consumer is one consumer of one consumer-list read. A nil Filters or Metadata is written as an
// empty list or object, as schemas.md has them.
type Consumer struct {
	ReadTime           time.Time         `json:"read_time"`
	Name               string            `json:"name"`
	Created            time.Time         `json:"created"`
	Filters            []string          `json:"filters"`
	Metadata           map[string]string `json:"metadata"`
	DeliveredStreamSeq uint64            `json:"delivered_stream_seq"`
	AckFloorStreamSeq  uint64            `json:"ack_floor_stream_seq"`
}

// RegistryEntry is one session's entry in one repeated session-registry read.
type RegistryEntry struct {
	ReadTime  time.Time `json:"read_time"`
	SessionID string    `json:"session_id"`
	UpdatedAt time.Time `json:"updated_at"`
}

// NativeRead is one candidate request of one native-context head read. A nil MatchedHeads or
// Response is written as null, a read with no decoded response.
type NativeRead struct {
	ReadID         string            `json:"read_id"`
	Kind           string            `json:"kind"`
	Day            string            `json:"day"`
	StartedAt      time.Time         `json:"started_at"`
	CompletedAt    time.Time         `json:"completed_at"`
	Mode           string            `json:"mode"`
	Account        string            `json:"account"`
	StoreAccount   string            `json:"store_account"`
	StoreAccounts  []string          `json:"store_accounts"`
	ReaderAccounts map[string]string `json:"reader_accounts"`
	BucketStore    string            `json:"bucket_store"`
	Result         string            `json:"result"`
	MatchedHeads   *int              `json:"matched_heads"`
	Response       json.RawMessage   `json:"response"`
}

// Input is what a query file reads: the window's bounds and the files of the copy and the reads.
type Input struct {
	WindowStart, WindowEnd time.Time
	// Entries are the copy's entries, in the order the copy holds them.
	Entries []Entry
	// EntriesPerFile splits Entries into files of the copy of this many entries each, in order;
	// 0 writes them all to one file.
	EntriesPerFile int
	Stream         []StoredMessage
	Consumers      []Consumer
	Registry       []RegistryEntry
	NativeReads    []NativeRead
}

// Query is the text of the query file name, as the docs hold it.
func Query(t testing.TB, name string) string {
	t.Helper()
	text, err := queries.Files.ReadFile(name)
	if err != nil {
		t.Fatalf("packages/envoy/docs/queries holds no query file %s: %v", name, err)
	}
	return string(text)
}

// Run runs the query file name over in and returns its rows, each the JSON object that DuckDB
// prints for it, in the file's order. DuckDB's refusal fails t.
func Run(t testing.TB, name string, in Input) []string {
	t.Helper()
	rows, err := Rows(t, Query(t, name), in)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return rows
}

// Rows runs sql, the text of a query file, over in as Run does, and returns DuckDB's refusal as
// an error. Anything that keeps DuckDB from running fails t.
func Rows(t testing.TB, sql string, in Input) ([]string, error) {
	t.Helper()
	program := duckdb(t)
	if in.WindowStart.IsZero() || in.WindowEnd.IsZero() {
		t.Fatal("linequery: the input names no window: give WindowStart and WindowEnd")
	}
	// DuckDB reads each input path as a glob pattern, so a `*`, `?` or `[` in it could match other
	// names, or none.
	dir := testtmp.Without(t, "", "*?[")
	entries := writeEntries(t, dir, in.Entries, in.EntriesPerFile)
	stream := writeRows(t, filepath.Join(dir, "stream.json"), in.Stream)
	consumers := make([]Consumer, len(in.Consumers))
	for i, c := range in.Consumers {
		consumers[i] = c
		if c.Filters == nil {
			consumers[i].Filters = []string{}
		}
		if c.Metadata == nil {
			consumers[i].Metadata = map[string]string{}
		}
	}
	consumerFile := writeRows(t, filepath.Join(dir, "consumers.json"), consumers)
	registry := writeRows(t, filepath.Join(dir, "registry.json"), in.Registry)
	nativeReads := writeRows(t, filepath.Join(dir, "native_reads.json"), in.NativeReads)
	query := filepath.Join(dir, "query.sql")
	if err := os.WriteFile(query, []byte(sql), 0o600); err != nil {
		t.Fatalf("linequery: write the query: %v", err)
	}
	variables := strings.Join([]string{
		"SET VARIABLE window_start = TIMESTAMPTZ " + sqlString(in.WindowStart.UTC().Format(time.RFC3339Nano)),
		"SET VARIABLE window_end = TIMESTAMPTZ " + sqlString(in.WindowEnd.UTC().Format(time.RFC3339Nano)),
		"SET VARIABLE entries = " + sqlList(entries),
		"SET VARIABLE stream = " + sqlList([]string{stream}),
		"SET VARIABLE consumers = " + sqlList([]string{consumerFile}),
		"SET VARIABLE registry = " + sqlList([]string{registry}),
		"SET VARIABLE native_reads = " + sqlList([]string{nativeReads}),
	}, "; ") + ";"
	cmd := exec.CommandContext(testwait.Context(t), program, "-no-init", "-no-agent", "-bail", "-jsonlines", "-cmd", variables, "-f", query)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("duckdb: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	var rows []string
	for line := range strings.Lines(stdout.String()) {
		if line = strings.TrimSpace(line); line != "" {
			rows = append(rows, line)
		}
	}
	return rows, nil
}

// duckdb is the program DUCKDB names, which must be an executable file.
func duckdb(t testing.TB) string {
	t.Helper()
	path := os.Getenv("DUCKDB")
	if path == "" {
		t.Fatal("DUCKDB names no DuckDB: set it to the duckdb of .github/ci-tools.yaml's duckdb row; " +
			"under Bazel the test's env gives $(rlocationpath //bazel/tools:duckdb), with that label in its data")
	}
	if !filepath.IsAbs(path) {
		root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
		if root == "" {
			t.Fatalf("DUCKDB=%s is a runfiles path, and neither RUNFILES_DIR nor TEST_SRCDIR is set", path)
		}
		path = filepath.Join(root, filepath.FromSlash(path))
	}
	info, err := os.Stat(path)
	switch {
	case err != nil:
		t.Fatalf("DUCKDB: %v", err)
	case !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0:
		t.Fatalf("DUCKDB: %s is not an executable file", path)
	}
	return path
}

//go:embed testdata/copied-entry.json
var copiedEntry []byte

// entryForm is the captured entry's keys, which every written entry keeps but for its insertId,
// jsonPayload, timestamp, receiveTimestamp and severity.
var entryForm = sync.OnceValues(func() (map[string]json.RawMessage, error) {
	var copied struct {
		Entry map[string]json.RawMessage `json:"entry"`
	}
	if err := json.Unmarshal(copiedEntry, &copied); err != nil {
		return nil, err
	}
	if copied.Entry == nil {
		return nil, fmt.Errorf("testdata/copied-entry.json holds no entry")
	}
	return copied.Entry, nil
})

// writeEntries writes entries as the copy's files of perFile entries each (all in one where
// perFile is 0) under dir and returns their paths, one file at least.
func writeEntries(t testing.TB, dir string, entries []Entry, perFile int) []string {
	t.Helper()
	form, err := entryForm()
	if err != nil {
		t.Fatalf("linequery: read testdata/copied-entry.json: %v", err)
	}
	if perFile <= 0 {
		perFile = max(len(entries), 1)
	}
	var paths []string
	for first := 0; first == 0 || first < len(entries); first += perFile {
		var file bytes.Buffer
		for i, e := range entries[first:min(first+perFile, len(entries))] {
			line, err := entryLine(form, first+i, e)
			if err != nil {
				t.Fatalf("linequery: entry %d: %v", first+i, err)
			}
			file.Write(line)
			file.WriteByte('\n')
		}
		path := filepath.Join(dir, fmt.Sprintf("entries-%04d.json", len(paths)))
		if err := os.WriteFile(path, file.Bytes(), 0o600); err != nil {
			t.Fatalf("linequery: write %s: %v", path, err)
		}
		paths = append(paths, path)
	}
	return paths
}

// entryLine is e as the copy writes it: the captured entry with e's line as its jsonPayload.
func entryLine(form map[string]json.RawMessage, n int, e Entry) ([]byte, error) {
	var stamp struct {
		Time     time.Time `json:"time"`
		Severity string    `json:"severity"`
		Level    string    `json:"level"`
	}
	if err := json.Unmarshal([]byte(e.Line), &stamp); err != nil {
		return nil, fmt.Errorf("the line is no JSON object with an RFC 3339 time: %w", err)
	}
	if stamp.Time.IsZero() {
		return nil, fmt.Errorf("the line has no time: %s", e.Line)
	}
	received := e.Received
	if received.IsZero() {
		received = stamp.Time
	}
	entry := maps.Clone(form)
	entry["jsonPayload"] = json.RawMessage(e.Line)
	for key, value := range map[string]string{
		"insertId":         fmt.Sprintf("<insertId-%d>", n),
		"timestamp":        stamp.Time.UTC().Format(time.RFC3339Nano),
		"receiveTimestamp": received.UTC().Format(time.RFC3339Nano),
		"severity":         cmp.Or(stamp.Severity, stamp.Level, "DEFAULT"),
	} {
		quoted, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		entry[key] = quoted
	}
	return json.Marshal(entry)
}

// writeRows writes rows to path as JSON lines and returns path.
func writeRows[T any](t testing.TB, path string, rows []T) string {
	t.Helper()
	var file bytes.Buffer
	encoder := json.NewEncoder(&file)
	for _, row := range rows {
		if err := encoder.Encode(row); err != nil {
			t.Fatalf("linequery: write %s: %v", path, err)
		}
	}
	if err := os.WriteFile(path, file.Bytes(), 0o600); err != nil {
		t.Fatalf("linequery: write %s: %v", path, err)
	}
	return path
}

func sqlString(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func sqlList(items []string) string {
	quoted := make([]string, len(items))
	for i, item := range items {
		quoted[i] = sqlString(item)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}
