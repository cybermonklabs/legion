package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/logtest"
)

func seedFinishResolve(t *testing.T, args ...string) (seedFinishFlags, error) {
	t.Helper()
	fs := flag.NewFlagSet("seed-finish", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var f seedFinishFlags
	f.register(fs)
	if err := parseArgs(fs, args); err != nil {
		return f, err
	}
	return f, f.resolve()
}

func TestSeedFinishReadsItsCredentialsFromFiles(t *testing.T) {
	const (
		pg          = "postgres://dispatch:pg-secret@10.139.0.3:5432/dispatch?sslmode=require"
		token       = "dispatch-agent-token"
		dispatchURL = "http://10.138.0.21:8766"
	)
	pgFile := credentialFileAt(t, "pg-url", pg+"\n")
	tokenFile := credentialFileAt(t, "dispatch-token", token+" \t\n")
	bothFiles := func() []string {
		return []string{"-pg-file", pgFile, "-url", dispatchURL, "-token-file", tokenFile}
	}
	given := func(replace, with string) []string {
		args := bothFiles()
		for i, a := range args {
			if a == replace {
				args[i] = with
			}
		}
		return args
	}

	f, err := seedFinishResolve(t, bothFiles()...)
	if err != nil {
		t.Fatalf("seed-finish given both its credentials as files was refused: %v", err)
	}
	if f.pg != pg || f.token != token {
		t.Errorf("-pg is %q and -token %q, want each its file's content with the trailing white space trimmed",
			redactPG(f.pg), f.token)
	}

	_, err = seedFinishResolve(t, append(bothFiles(), "-pg", "postgres://dispatch@10.139.0.3:5432/dispatch")...)
	var both *bothCredentialFormsError
	if !errors.As(err, &both) || both.Flag != "-pg" || both.FileFlag != "-pg-file" {
		t.Errorf("-pg given with -pg-file too: refusal %v, want one naming the two forms", err)
	}
	const fileSecret = "file-secret-4c2e"
	unparsed := "host=10.139.0.3 user=dispatch password = '" + fileSecret + "' sslmode=invalid"
	_, err = seedFinishResolve(t, given(pgFile, credentialFileAt(t, "unparsed-pg", unparsed+"\n"))...)
	if err == nil || !strings.Contains(err.Error(), "is not a Postgres URL") || strings.Contains(err.Error(), fileSecret) {
		t.Errorf("a -pg-file pgx cannot parse: refusal %v, want one naming -pg without the password", err)
	}
	for _, c := range []struct{ fileFlag, file string }{{"-pg-file", pgFile}, {"-token-file", tokenFile}} {
		absent := filepath.Join(t.TempDir(), "absent")
		for _, bad := range []string{absent, credentialFileAt(t, "empty", "\n")} {
			_, err := seedFinishResolve(t, given(c.file, bad)...)
			if err == nil || !strings.Contains(err.Error(), c.fileFlag) || !strings.Contains(err.Error(), bad) {
				t.Errorf("%s %s: refusal %v, want one naming the flag and the path", c.fileFlag, bad, err)
			}
		}
	}

	if _, err := seedFinishResolve(t); err == nil || !strings.Contains(err.Error(), "-pg or -pg-file is required") {
		t.Errorf("no -pg and no -pg-file: refusal %v, want one naming both forms", err)
	}
	_, err = seedFinishResolve(t, "-pg-file", pgFile, "-url", dispatchURL)
	if err == nil || !strings.Contains(err.Error(), "-token-file is required with -url") {
		t.Errorf("-url with no bearer file: refusal %v, want one naming -token-file", err)
	}
}

type fakeSeedDB struct {
	counts     map[string][]int64
	keyed      bool
	termTotals bool
	ran        []string
}

type fakeRow struct{ v any }

func (r fakeRow) Scan(dest ...any) error {
	switch d := dest[0].(type) {
	case *int64:
		*d = r.v.(int64)
	case *bool:
		*d = r.v.(bool)
	default:
		return fmt.Errorf("fakeRow: cannot scan into %T", d)
	}
	return nil
}

func (db *fakeSeedDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	db.ran = append(db.ran, sql)
	switch sql {
	case sqlRequestKeysTable:
		return fakeRow{db.keyed}
	case sqlSearchTermTotalsTable:
		return fakeRow{db.termTotals}
	}
	if strings.HasPrefix(sql, "select to_regclass(") {
		return fakeRow{false}
	}
	seq := db.counts[sql]
	if len(seq) > 1 {
		db.counts[sql] = seq[1:]
	}
	return fakeRow{seq[0]}
}

func (db *fakeSeedDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	db.ran = append(db.ran, sql)
	return pgconn.CommandTag{}, nil
}

func (db *fakeSeedDB) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	db.ran = append(db.ran, sql)
	return nil, fmt.Errorf("fakeSeedDB answers no Query: %s", sql)
}

func fakeFinisher(timeout time.Duration, logged *logtest.Buffer) (*seedFinisher, *time.Time) {
	clock := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	f := &seedFinisher{
		timeout: timeout, poll: seedFinishPoll,
		now:   func() time.Time { return clock },
		sleep: func(_ context.Context, d time.Duration) bool { clock = clock.Add(d); return true },
		lg:    log.New(logged, "", 0),
	}
	return f, &clock
}

func count(ran []string, sql string) int {
	n := 0
	for _, s := range ran {
		if s == sql {
			n++
		}
	}
	return n
}

// With -embed-drain, seed-finish waits after its other waits for the embedding queue to hold no
// pending row, logging its first count, and only then deletes the seed's keys and vacuums; a queue
// still pending at the bound stops it naming the count left and the rate, before the keys and the
// vacuum, and a run without the flag reads no count of the queue.
func TestSeedFinishDrainsTheEmbeddingQueueBeforeItSettles(t *testing.T) {
	t.Parallel()
	drain := func(bound time.Duration, pending, embedded []int64) (*fakeSeedDB, string, error) {
		var logged logtest.Buffer
		f, _ := fakeFinisher(15*time.Minute, &logged)
		f.embedDrain = bound
		db := &fakeSeedDB{keyed: true, counts: map[string][]int64{
			sqlUnpublishedEvents: {0}, sqlRequestKeysCount: {0}, embeddingQueueCount(): pending, sqlEmbeddedCount: embedded,
		}}
		err := f.finish(context.Background(), db)
		return db, logged.String(), err
	}
	db, logged, err := drain(time.Hour, []int64{300, 120, 0}, []int64{100, 280, 400})
	if err != nil {
		t.Fatalf("a queue that drains within the bound answered %v", err)
	}
	lastRead := -1
	for i, sql := range db.ran {
		if sql == embeddingQueueCount() {
			lastRead = i
		}
	}
	if reads, keys := count(db.ran, embeddingQueueCount()), slices.Index(db.ran, sqlRequestKeysDel); reads != 3 || keys < lastRead {
		t.Errorf("read the queue %d times and deleted the keys at %d of %q, want 3 reads, then the keys", reads, keys, db.ran)
	}
	if want := "embedding queue: 300 pending and 100 embedded as the wait for at most 0 pending begins (floor 0, bound 1h0m0s)"; !strings.Contains(logged, want) {
		t.Errorf("the log lacks %q:\n%s", want, logged)
	}
	db, _, err = drain(5*time.Second, []int64{300}, []int64{100})
	if err == nil || !strings.Contains(err.Error(), "embedding queue: it still holds 300 pending rows after 5s, above the target 0, at 0 embedded a minute since the wait began") {
		t.Errorf("a queue still pending at the bound answered %v, want a stop naming the count left", err)
	}
	if count(db.ran, sqlRequestKeysDel) != 0 || count(db.ran, sqlVacuumAnalyze) != 0 {
		t.Errorf("a stopped drain went on to the keys or the vacuum: %q", db.ran)
	}
	if db, logged, err = drain(0, nil, nil); err != nil || count(db.ran, embeddingQueueCount()) != 0 || !strings.Contains(logged, "no -embed-drain") {
		t.Errorf("a run without -embed-drain answered %v after %d reads of the queue, logging %q; want no read", err, count(db.ran, embeddingQueueCount()), logged)
	}
	if _, err := seedFinishResolve(t, "-pg", "postgres://dispatch@127.0.0.1/dispatch", "-embed-drain", "-1s"); err == nil || !strings.Contains(err.Error(), "-embed-drain must be 0") {
		t.Errorf("-embed-drain -1s answered %v, want a refusal", err)
	}
}
