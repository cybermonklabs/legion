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
		{"-embed-drain", "1h"},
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
	queues     bool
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
	case sqlEmbeddingQueueTable:
		return fakeRow{db.queues}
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
	if _, err := db.Pool.Exec(t.Context(), "update anchor_artifact_spelling_fill set done = true"); err != nil {
		t.Fatalf("end the anchors' spelling fill, as a server's boot does where no anchor needs it: %v", err)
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

func TestSeedFinishEndsOnlyOnceDispatchOwesNoSearchWindows(t *testing.T) {
	t.Parallel()
	db := openServedDatabase(t)
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Pool.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`
		set session_replication_role = replica;
		insert into document_block_versions (artifact_id, version, windows_owed_at) select gen_random_uuid(), 1, now() from generate_series(1, 4);
		insert into comment_block_state (comment_id, body_sha256, owed_at, windows_owed_at) select gen_random_uuid(), 'sum', null, now() from generate_series(1, 3);
		insert into message_block_state (message_id, body_sha256, owed_at, windows_owed_at) select gen_random_uuid(), 'sum', null, now() from generate_series(1, 2);
		insert into ask_block_state (ask_id, body_sha256, owed_at, windows_owed_at) select gen_random_uuid(), 'sum', null, now();
		set session_replication_role = origin`)
	f, clock := fakeFinisher(time.Minute, &logtest.Buffer{})
	tables, polls := []string{"document_block_versions", "comment_block_state", "message_block_state", "ask_block_state"}, 0
	f.sleep = func(_ context.Context, d time.Duration) bool {
		*clock = clock.Add(d)
		exec("update " + tables[polls%len(tables)] + " set windows_owed_at = null where windows_owed_at is not null")
		if polls++; polls == len(tables) {
			exec("update document_block_versions set windows_owed_at = now() where artifact_id = (select min(artifact_id::text)::uuid from document_block_versions)")
		}
		return true
	}
	if err := f.finish(t.Context(), db.Pool); err != nil {
		t.Fatalf("seed-finish on a seed whose windows are written while it waits: %v", err)
	}
	var owed int
	if err := db.Pool.QueryRow(t.Context(), `
		select (select count(windows_owed_at) from document_block_versions) + (select count(windows_owed_at) from comment_block_state)
		     + (select count(windows_owed_at) from message_block_state) + (select count(windows_owed_at) from ask_block_state)`).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	if want := len(tables) + 1; polls != want || owed != 0 {
		t.Errorf("seed-finish ended after %d polls with %d windows owed, want %d polls, the last for a document owed its windows again, and none owed", polls, owed, want)
	}
	exec("alter table ask_block_state drop column windows_owed_at cascade")
	if err := f.finish(t.Context(), db.Pool); err != nil {
		t.Errorf("seed-finish on a build with no windows_owed_at in ask_block_state: %v", err)
	}
}

func TestSeedFinishDrainsTheEmbedderBeforeItSettles(t *testing.T) {
	t.Parallel()
	for _, build := range []struct {
		name    string
		queues  bool
		waiting string
	}{
		{"a build with the embedding queue", true, sqlTextsWaitingOrQueued},
		{"a build older than the embedding queue", false, sqlTextsWaiting},
	} {
		t.Run(build.name, func(t *testing.T) {
			t.Parallel()
			drain := func(bound time.Duration, waiting, embedded []int64) (*fakeSeedDB, string, error) {
				var logged logtest.Buffer
				f, _ := fakeFinisher(15*time.Minute, &logged)
				f.poll, f.embedDrain = 20*time.Second, bound
				db := &fakeSeedDB{keyed: true, queues: build.queues, counts: map[string][]int64{
					sqlUnpublishedEvents: {0}, sqlRequestKeysCount: {0}, build.waiting: waiting, sqlTextsEmbedded: embedded,
				}}
				err := f.finish(t.Context(), db)
				return db, logged.String(), err
			}
			db, logged, err := drain(time.Hour, []int64{1500, 1400, 1300, 1200, 0}, []int64{200, 300, 400, 500, 1700})
			if err != nil {
				t.Fatalf("texts embedded within the bound: seed-finish ended with %v", err)
			}
			if keys := slices.Index(db.ran, sqlRequestKeysDel); keys < 0 || count(db.ran[:keys], build.waiting) != 5 {
				t.Errorf("seed-finish ran %q, want five counts of the texts that wait, then the delete of the keys", db.ran)
			}
			for _, want := range []string{
				"waiting up to 3600 s for the embedder: 1500 texts pending, 200 embedded\n",
				"1200 texts pending, 500 embedded after 60 s, 300 a minute since the wait began\n",
				"no text waits for its vector, after 80 s\n",
			} {
				if !strings.Contains(logged, want) {
					t.Errorf("the log lacks %q:\n%s", want, logged)
				}
			}
			db, _, err = drain(5*time.Second, []int64{300}, []int64{100})
			if want := "300 texts still wait for their vectors after 5 s, 100 embedded, 0 a minute since the wait began"; err == nil || err.Error() != want {
				t.Errorf("texts that wait past the bound: seed-finish ended with %v, want %q", err, want)
			}
			if count(db.ran, sqlRequestKeysDel)+count(db.ran, sqlVacuumAnalyze) != 0 {
				t.Errorf("a stopped drain went on to the keys or the vacuum: %q", db.ran)
			}
			if db, _, err = drain(0, nil, nil); err != nil || count(db.ran, build.waiting) != 0 {
				t.Errorf("without -embed-drain seed-finish ended with %v after %q, want no count of the texts that wait", err, db.ran)
			}
		})
	}
	if _, err := seedFinishResolve(t, "-pg", "postgres://dispatch@127.0.0.1/dispatch", "-embed-drain", "-1s"); err == nil || !strings.Contains(err.Error(), "-embed-drain must be 0") {
		t.Errorf("-embed-drain -1s: refusal %v, want one naming the flag", err)
	}
}

func TestSeedFinishDrainEndsOnlyWhenNeitherPlaceHoldsAWaitingText(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Pool.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`insert into embedding_queue (kind, id, text_snapshot, content_hash, dead) values
		('comment_block', 'queued', 'one', 'h1', false), ('comment_block', 'both', 'two', 'h2', false), ('comment_block', 'dead', 'three', 'h3', true)`)
	exec(`insert into embeddings (kind, id, text_snapshot, content_hash, dead) values
		('issue', 'alone', 'four', 'h4', false), ('comment_block', 'both', 'two', 'h2', false), ('comment_block', 'dead', 'three', 'h3', true)`)
	var logged logtest.Buffer
	f, clock := fakeFinisher(time.Minute, &logged)
	f.embedDrain = time.Hour
	polls := 0
	f.sleep = func(_ context.Context, d time.Duration) bool {
		*clock = clock.Add(d)
		switch polls++; polls {
		case 1:
			exec(`update embeddings set embedded_hash = content_hash where id = 'both'`)
			exec(`delete from embedding_queue where not dead`)
		case 2:
			exec(`update embeddings set embedded_hash = content_hash where id = 'alone'`)
		}
		return true
	}
	if err := f.waitEmbeddingDrained(t.Context(), db.Pool); err != nil {
		t.Fatal(err)
	}
	var alone int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from embeddings where embedded_hash is distinct from content_hash and not dead`).Scan(&alone); err != nil {
		t.Fatal(err)
	}
	if polls != 2 || alone != 0 {
		t.Errorf("the drain ended after %d polls with %d texts that wait in embeddings alone, want 2 polls and none", polls, alone)
	}
	if want := "3 texts pending"; !strings.Contains(logged.String(), want) {
		t.Errorf("the drain began with another count than %q, a text of both places counted once and a dead one not at all:\n%s", want, logged.String())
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

func TestSeedFinishTimeoutCountsFromTheLastTimeACountFell(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		answers []any
		want    string
	}{
		{"a count that falls for longer than the timeout", []any{int64(5), int64(4), int64(3), int64(2), int64(1), int64(0)}, ""},
		{"a count that stops falling", []any{int64(5), int64(4), int64(4), int64(4), int64(4), int64(4), int64(0)},
			"the outbox still holds 4 unpublished events after 1 s"},
		{"a count that goes up and down", []any{int64(5), int64(3), int64(5), int64(4), int64(5), int64(4), int64(0)},
			"the outbox still holds 5 unpublished events after 1 s, and 3 at the least"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f, _ := fakeFinisher(time.Second, &logtest.Buffer{})
			f.poll = 400 * time.Millisecond
			err := f.waitZero(t.Context(), sessionAnswering{sqlUnpublishedEvents: c.answers}, sqlUnpublishedEvents, "the outbox still holds %d unpublished events")
			if got := fmt.Sprint(err); c.want == "" && err != nil || c.want != "" && got != c.want {
				t.Errorf("the wait ended with %v, want %q", err, c.want)
			}
		})
	}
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
