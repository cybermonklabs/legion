package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/bootwork"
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
	case *string:
		*d = fmt.Sprint(r.v)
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
	if _, err := db.Pool.Exec(t.Context(), "update anchor_artifact_spelling_fill set done = true"); err != nil {
		t.Fatalf("end the anchors' spelling fill, as a server's boot does where no anchor needs it: %v", err)
	}
	if err := db.FillKeys(t.Context(), slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatalf("end the key fill, as a server's worker does: %v", err)
	}
	for seeded := false; !seeded; {
		batch, err := refs.SeedOneSourceBatch(t.Context(), db.Pool.Begin, 1000, text.Origins{}, clock.Real())
		if err != nil {
			t.Fatalf("seed the queue of the one source rule: %v", err)
		}
		seeded = batch.Done
	}
	endFirstCount(t, db)
	if _, err := db.RetireIndexes(t.Context()); err != nil {
		t.Fatalf("drop the indexes that the release retires, as a server's worker does: %v", err)
	}
	if _, err := db.RetireSearchUpkeep(t.Context()); err != nil {
		t.Fatalf("drop what the older search upkeep left, as a server's worker does next: %v", err)
	}
	return db
}

// passKeywordFill moves the keyword fill's cursor to the newest event. The fill writes its cursor's row at its first run, so a database that no server served holds none.
func passKeywordFill(t *testing.T, db *store.Store) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), `insert into search_text_versions_fill (id, event_id, event_at, reach, rules)
		select 1, coalesce(max(id), 0), now(), now(), 1 from events
		on conflict (id) do update set event_id = excluded.event_id`); err != nil {
		t.Fatalf("pass the keyword fill: %v", err)
	}
}

func TestSeedFinishEndsWithTheCommitTimeTrigger(t *testing.T) {
	db := openServedDatabase(t)
	pgFile := credentialFileAt(t, "pg-url", db.Pool.Config().ConnString()+"\n")
	if err := runSeedFinish([]string{"-pg-file", pgFile, "-timeout", "20s"}); err != nil {
		t.Fatalf("seed-finish waited for work that a database with its display trees filled does not owe: %v", err)
	}
	var recorder bool
	if err := db.Pool.QueryRow(t.Context(), "select to_regclass('public.loadtest_event_commits') is not null").Scan(&recorder); err != nil || !recorder {
		t.Errorf("seed-finish ended without its last step, the commit-time trigger (%v)", err)
	}
}

func TestSeedFinishWaitsForEachEventThatDispatchStillPublishes(t *testing.T) {
	t.Parallel()
	db := openServedDatabase(t)
	request := func(payload string) {
		t.Helper()
		if _, err := db.Pool.Exec(t.Context(), `insert into events (seq, type, actor, payload, notify)
			select coalesce(max(seq), 0) + 1, 'subscription.remove_requested', '{}'::jsonb, $1::jsonb, false from events`, payload); err != nil {
			t.Fatalf("append an unpublished request with the payload %s: %v", payload, err)
		}
		passKeywordFill(t, db)
	}
	f, _ := fakeFinisher(time.Minute, &logtest.Buffer{})
	request(`{"pending": true}`)
	if err := f.finish(t.Context(), db.Pool); err != nil {
		t.Errorf("seed-finish waited for a pending request, which no build of Dispatch publishes: %v", err)
	}
	request(`{}`)
	if err := f.finish(t.Context(), db.Pool); err == nil || !strings.Contains(err.Error(), "the outbox still holds 1 unpublished events") {
		t.Errorf("seed-finish ended with %v beside a request that the outbox has not published, want that one event named", err)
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
	if err := runSeedFinish([]string{"-pg-file", pgFile, "-timeout", "20s"}); err != nil {
		t.Errorf("seed-finish kept the role's statement_timeout on the seed's idempotency keys: %v", err)
	}
}

func TestSeedFinishTimeoutEndsAWaitOnABlockedCount(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, before, lock, count string }{
		{"a build that queues its unpublished events", "select", "public.event_delivery_queue", sqlUnpublishedInState},
		{"a build that marks each event published", "drop view public.event_delivery", "public.events", sqlUnpublishedEvents},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			endFirstCount(t, db)
			if _, err := db.Pool.Exec(t.Context(), c.before); err != nil {
				t.Fatalf("%s: %v", c.before, err)
			}
			blocker, err := db.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = blocker.Rollback(context.Background()) })
			if _, err := blocker.Exec(t.Context(), "lock table "+c.lock+" in access exclusive mode"); err != nil {
				t.Fatalf("hold the table that seed-finish counts: %v", err)
			}
			pgFile := credentialFileAt(t, "pg-url", db.Pool.Config().ConnString()+"\n")
			ended := make(chan error, 1)
			go func() { ended <- runSeedFinish([]string{"-pg-file", pgFile, "-timeout", "200ms"}) }()
			err = testwait.Receive(t, "seed-finish to end its wait on the blocked count", ended)
			if err == nil || !strings.Contains(err.Error(), c.count) || !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("seed-finish ended with %v, want the blocked count named and its deadline", err)
			}
		})
	}
}

func TestSeedFinishCountsEventsOnThePreviousSchema(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := t.Context()
	if _, err := db.Pool.Exec(ctx, `
		drop view public.event_delivery;
		insert into events (seq, type, actor, payload, notify)
		values (1, 'loadtest.seed_finish', '{"kind":"system","id":"test"}', '{}', false)
	`); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := scanOn(ctx, db.Pool, sqlUnpublishedEvents, &count); err != nil || count != 1 {
		t.Fatalf("previous-schema unpublished count = %d, %v; want 1", count, err)
	}
	if err := scanOn(ctx, db.Pool, "select count(*) from public.absent_seed_finish_table", &count); err == nil {
		t.Fatal("an unrelated query failure was accepted")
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

func TestSeedFinishWaitsWhileAFillPassesRowsAndRefusesOneThatStands(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	passKeywordFill(t, database)
	if err := database.NameKeyFillSteps(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ work, table, open, move, end string }{
		{"meaning_vectors", "meaning_vectors_fill", "", "id = $1", ""},
		{"search_items_bm25_terms_fill", "search_items_bm25_terms_fill", "done = false, completed_at = null", "id = $1", "done = true"},
		{"anchor_artifact_spelling_fill", "anchor_artifact_spelling_fill", "done = false", "asks = $1::text::bigint", "done = true"},
		{seedFinishKeyFill, "key_fills", "done_at = null", "next_block = $1::text::bigint", "done_at = now()"},
		{"search_text_versions_fill", "search_text_versions_fill", "", "event_id = $1::text::bigint", ""},
	} {
		query, walks := seedFinishCursors[c.work]
		if !walks {
			t.Errorf("no cursor is read for %s", c.work)
			continue
		}
		before, after := "", ""
		if err := scanOn(t.Context(), database.Pool, query, &before); err != nil {
			t.Fatal(err)
		}
		if c.open != "" {
			exec(t, "update "+c.table+" set "+c.open)
		}
		exec(t, "update "+c.table+" set "+c.move, "7")
		if err := scanOn(t.Context(), database.Pool, query, &after); err != nil {
			t.Fatal(err)
		}
		if after == before {
			t.Errorf("the cursor of %s reads %q before and after its fill moved", c.work, before)
		}
		if c.end == "" {
			continue
		}
		exec(t, "update "+c.table+" set "+c.end)
	}

	work, _ := bootWorkNamed("search_items_bm25_terms_fill")
	for _, c := range []struct {
		name  string
		polls int
		moves bool
		want  string
	}{
		{"a walk of ten times the timeout", 50, true, ""},
		{"a walk that stands still", 50, false, "Dispatch still owes search_items_bm25_terms_fill (1), " + work.What + " after 10 s"},
	} {
		t.Run(c.name, func(t *testing.T) {
			exec(t, "update search_items_bm25_terms_fill set done = false, completed_at = null, kind = 'comment', id = ''")
			f, clock := fakeFinisher(10*time.Second, &logtest.Buffer{})
			polls := 0
			f.sleep = func(_ context.Context, d time.Duration) bool {
				*clock = clock.Add(d)
				if polls++; c.moves {
					exec(t, "update search_items_bm25_terms_fill set id = $1, done = $2", fmt.Sprintf("%06d", polls), polls >= c.polls)
				}
				return true
			}
			err := f.waitWork(t.Context(), database.Pool, work)
			if got := fmt.Sprint(err); c.want == "" && err != nil || c.want != "" && got != c.want {
				t.Errorf("the wait ended with %v after %d polls, want %q", err, polls, c.want)
			}
		})
	}
}

func TestSeedFinishWaitsWhileAQueueLongerThanItsCountsCapFalls(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	const queued, perPoll = 1500, 10
	work, _ := bootWorkNamed("refs_one_source_seed_owed")
	stands := func(documents int) string {
		return fmt.Sprintf("Dispatch still owes refs_one_source_seed_owed (1000 or more), %s after 10 s; if no server can ever index the documents behind this, give their number, %d, as -unindexed-documents (cluster.sh --unindexed-documents)", work.What, documents)
	}
	for _, c := range []struct {
		name  string
		falls bool
		forms int
		want  string
	}{
		{"a queue that falls for longer than the timeout", true, 0, ""},
		{"a queue that stands still", false, 0, stands(queued)},
		{"a queue that stands still before one that owes more", false, queued + 20, stands(queued + 20)},
	} {
		t.Run(c.name, func(t *testing.T) {
			exec(t, "truncate refs_one_source_seed_owed, refs_forms_owed")
			exec(t, "insert into refs_forms_owed (kind, id) select 'comment', gen_random_uuid() from generate_series(1, $1)", c.forms)
			exec(t, "insert into refs_one_source_seed_owed (kind, id) select 'comment', gen_random_uuid() from generate_series(1, $1)", queued)
			f, clock := fakeFinisher(10*time.Second, &logtest.Buffer{})
			f.sleep = func(_ context.Context, d time.Duration) bool {
				*clock = clock.Add(d)
				if c.falls {
					exec(t, "delete from refs_one_source_seed_owed where (kind, id) in (select kind, id from refs_one_source_seed_owed limit $1)", perPoll)
				}
				return true
			}
			err := f.waitWork(t.Context(), database.Pool, work)
			if got := fmt.Sprint(err); c.want == "" && err != nil || c.want != "" && got != c.want {
				t.Errorf("the wait ended with %v, want %q", err, c.want)
			}
		})
	}
	for _, work := range bootwork.Works {
		query, queued := seedFinishRows(work)
		if !queued {
			continue
		}
		var rows int64
		if err := scanOn(t.Context(), database.Pool, query, &rows); err != nil {
			t.Errorf("%s: %v", work.Name, err)
		}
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
