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
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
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
	return f, f.resolve(fs)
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

func TestSeedFinishOnlyTakesAKnownBootWorkAndNoEmbeddingFlag(t *testing.T) {
	pgFile := credentialFileAt(t, "pg-url", "postgres://dispatch:pg-secret@10.139.0.3:5432/dispatch\n")
	tokenFile := credentialFileAt(t, "dispatch-token", "dispatch-agent-token\n")
	only := []string{"-pg-file", pgFile, "-only", "meaning_vectors"}
	if f, err := seedFinishResolve(t, only...); err != nil || f.only != "meaning_vectors" {
		t.Fatalf("-only meaning_vectors resolved to %q (%v), want meaning_vectors", f.only, err)
	}
	_, err := seedFinishResolve(t, "-pg-file", pgFile, "-only", "search_indexes")
	if err == nil || !strings.Contains(err.Error(), "search_indexes") || !strings.Contains(err.Error(), "meaning_vectors") {
		t.Errorf("-only search_indexes: refusal %v, want one naming it and meaning_vectors", err)
	}
	if f, err := seedFinishResolve(t, "-pg-file", pgFile, "-only", "search_upkeep"); err != nil || f.only != seedFinishUpkeep {
		t.Errorf("-only search_upkeep resolved to %q (%v), want search_upkeep", f.only, err)
	}
	for _, extra := range [][]string{
		{"-url", "http://10.138.0.21:8766", "-token-file", tokenFile},
		{"-embed-timeout", "1h"},
		{"-embed-progress", filepath.Join(t.TempDir(), "seedfinish.embed.json")},
	} {
		_, err := seedFinishResolve(t, append(slices.Clone(only), extra...)...)
		if err == nil || !strings.Contains(err.Error(), extra[0]) || !strings.Contains(err.Error(), "-only") {
			t.Errorf("-only with %s: refusal %v, want one naming %s and -only", extra[0], err, extra[0])
		}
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

func openServedDatabase(t *testing.T) *store.Store {
	t.Helper()
	db := storetest.Open(t)
	if err := texttreefill.RecordBuild(t.Context(), db.Pool, "seed-finish-test"); err != nil {
		t.Fatalf("record the build that serves the database: %v", err)
	}
	if _, err := texttreefill.FinishRows(t.Context(), db.Pool); err != nil {
		t.Fatal(err)
	}
	for seeded := false; !seeded; {
		batch, err := refs.SeedOneSourceBatch(t.Context(), db.Pool, 1000, text.Origins{}, clock.Real())
		if err != nil {
			t.Fatalf("seed the queue of the one source rule: %v", err)
		}
		seeded = batch.Done
	}
	endFirstCount(t, db)
	return db
}

func TestSeedFinishEndsWithTheCommitTimeTrigger(t *testing.T) {
	db := openServedDatabase(t)
	pgFile := credentialFileAt(t, "pg-url", db.Pool.Config().ConnString()+"\n")
	if err := runSeedFinish([]string{"-pg-file", pgFile, "-timeout", "1m"}); err != nil {
		t.Fatalf("seed-finish waited for work that a database with its display trees filled does not owe: %v", err)
	}
	var recorder bool
	if err := db.Pool.QueryRow(t.Context(), "select to_regclass('public.loadtest_event_commits') is not null").Scan(&recorder); err != nil || !recorder {
		t.Errorf("seed-finish ended without its last step, the commit-time trigger (%v)", err)
	}
}

func TestSeedFinishRunsWithoutTheRolesStatementTimeout(t *testing.T) {
	t.Parallel()
	db := openServedDatabase(t)
	if _, err := db.Pool.Exec(t.Context(), `
		create function refuse_a_bounded_delete() returns trigger language plpgsql as $$
		begin
			if current_setting('statement_timeout') <> '0' then
				raise exception 'the delete runs under statement_timeout %', current_setting('statement_timeout');
			end if;
			return null;
		end $$;
		create trigger refuse_a_bounded_delete before delete on public.request_keys
			for each statement execute function refuse_a_bounded_delete()`); err != nil {
		t.Fatalf("make the delete of the seed's idempotency keys read its bound: %v", err)
	}
	pgFile := credentialFileAt(t, "pg-url", db.Pool.Config().ConnString()+"\n")
	if err := runSeedFinish([]string{"-pg-file", pgFile, "-timeout", "1m"}); err != nil {
		t.Errorf("seed-finish kept the role's statement_timeout on the seed's idempotency keys: %v", err)
	}
}

func TestSeedFinishTimeoutEndsAWaitOnABlockedCount(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	endFirstCount(t, db)
	blocker, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blocker.Rollback(context.Background()) })
	if _, err := blocker.Exec(t.Context(), "lock table public.events in access exclusive mode"); err != nil {
		t.Fatalf("hold the table that seed-finish counts: %v", err)
	}
	pgFile := credentialFileAt(t, "pg-url", db.Pool.Config().ConnString()+"\n")
	ended := make(chan error, 1)
	go func() { ended <- runSeedFinish([]string{"-pg-file", pgFile, "-timeout", "200ms"}) }()
	err = testwait.Receive(t, "seed-finish to end its wait on the blocked count", ended)
	if err == nil || !strings.Contains(err.Error(), sqlUnpublishedEvents) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("seed-finish ended with %v, want the blocked count named and its deadline", err)
	}
}

type sessionAnswering map[string][]any

type scannedRow func(dest any) error

func (r scannedRow) Scan(dest ...any) error { return r(dest[0]) }

func (s sessionAnswering) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (s sessionAnswering) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("sessionAnswering answers no Query")
}

func (s sessionAnswering) QueryRow(ctx context.Context, query string, _ ...any) pgx.Row {
	return scannedRow(func(dest any) error {
		if present, asks := dest.(*bool); asks && len(s[query]) == 0 && strings.HasPrefix(query, "select to_regclass(") {
			*present = false
			return nil
		}
		if len(s[query]) == 0 {
			<-ctx.Done()
			return ctx.Err()
		}
		switch d := dest.(type) {
		case *int64:
			*d = s[query][0].(int64)
		case *bool:
			*d = s[query][0].(bool)
		}
		s[query] = s[query][1:]
		return nil
	})
}

func TestSeedFinishTimeoutEndsACountThatStopsAnswering(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		session sessionAnswering
		want    string
	}{
		{"a later poll", sessionAnswering{sqlUnpublishedEvents: {int64(3)}}, "at the last answer, the outbox still holds 3 unpublished events"},
		{"the count after the delete", sessionAnswering{
			sqlUnpublishedEvents: {int64(0)}, sqlRequestKeysTable: {true},
		}, sqlRequestKeysCount},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fin := seedFinisher{timeout: 100 * time.Millisecond, poll: time.Millisecond, now: time.Now,
					sleep: func(ctx context.Context, d time.Duration) bool { return sleepUntil(ctx, time.Now().Add(d)) }, lg: log.New(io.Discard, "", 0)}
				err := fin.finish(t.Context(), c.session)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("seed-finish ended with %v, want %q named", err, c.want)
				}
			})
		})
	}
}
