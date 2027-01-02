package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

func TestSeedFinishEndsWithTheCommitTimeTrigger(t *testing.T) {
	db := storetest.Open(t)
	pgFile := credentialFileAt(t, "pg-url", db.Pool.Config().ConnString()+"\n")
	if err := runSeedFinish([]string{"-pg-file", pgFile, "-timeout", "1m"}); err != nil {
		t.Fatalf("seed-finish waited for work that a migrated database does not owe: %v", err)
	}
	var recorder bool
	if err := db.Pool.QueryRow(t.Context(), "select to_regclass('public.loadtest_event_commits') is not null").Scan(&recorder); err != nil || !recorder {
		t.Errorf("seed-finish ended without its last step, the commit-time trigger (%v)", err)
	}
}

func TestSeedFinishRunsWithoutTheRolesStatementTimeout(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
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
	fin := seedFinisher{}
	deadline := time.Now().Add(time.Minute)
	var count int64
	if err := fin.read(ctx, db.Pool, deadline, sqlUnpublishedEvents, "", &count); err != nil || count != 1 {
		t.Fatalf("previous-schema unpublished count = %d, %v; want 1", count, err)
	}
	if err := fin.read(ctx, db.Pool, deadline, "select count(*) from public.absent_seed_finish_table", "", &count); err == nil {
		t.Fatal("an unrelated query failure was accepted")
	}
}

func TestSeedFinishWaitsForEveryEventButAParkedControllerFeed(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	const feed = `'controller.feed', '{"kind": "system", "id": "controller-feed"}', '{"project": "FEED", "text": "Created FEED-1: Seeded issue"}', true`
	if _, err := db.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, last_seq) values ('FEED', 'Feed', 'alice', 1);
		insert into events (project_key, seq, type, actor, payload, notify, next_attempt_at)
		values ('FEED', 1, `+feed+`, 'infinity')`); err != nil {
		t.Fatalf("write a controller feed the outbox parked: %v", err)
	}
	pgFile := credentialFileAt(t, "pg-url", db.Pool.Config().ConnString()+"\n")
	if err := runSeedFinish([]string{"-pg-file", pgFile, "-timeout", "5s"}); err != nil {
		t.Errorf("seed-finish waited for a parked controller feed, which waits for a claim of its project's controller role that a seed never makes: %v", err)
	}
	if _, err := db.Pool.Exec(t.Context(), `
		update projects set last_seq = 2 where key = 'FEED';
		insert into events (project_key, seq, type, actor, payload, notify, attempt_count, next_attempt_at)
		values ('FEED', 2, `+feed+`, 3, now() + interval '1 hour')`); err != nil {
		t.Fatalf("write a controller feed backed off for its role's holder: %v", err)
	}
	const stillOne = "the outbox still holds 1 unpublished events, and that number has not fallen below 1"
	if err := runSeedFinish([]string{"-pg-file", pgFile, "-timeout", "3s"}); err == nil || !strings.Contains(err.Error(), stillOne) {
		t.Errorf("seed-finish beside a feed backed off for its role's holder ended with %v, want its wait refused with that 1 feed still held", err)
	}
	if _, err := db.Pool.Exec(t.Context(), `
		update events set published_at = now(), next_attempt_at = null where project_key = 'FEED' and seq = 2;
		insert into events (seq, type, actor, payload, notify)
		values (0, 'result.recorded', '{"kind": "session", "id": "legion-daemon:TT"}', '{}', false)`); err != nil {
		t.Fatalf("publish the backed-off feed and write an event the outbox publishes with no holder: %v", err)
	}
	if err := runSeedFinish([]string{"-pg-file", pgFile, "-timeout", "3s"}); err == nil || !strings.Contains(err.Error(), stillOne) {
		t.Errorf("seed-finish beside an unpublished result.recorded ended with %v, want its wait refused with that 1 event still held", err)
	}
}

type sessionThatWritesTheWindows struct {
	*store.Pool
	reindexed bool
}

func (s *sessionThatWritesTheWindows) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if !strings.Contains(query, "windows_owed_at is not null") {
		return s.Pool.QueryRow(ctx, query, args...)
	}
	return scannedRow(func(dest any) error {
		if err := s.Pool.QueryRow(ctx, query, args...).Scan(dest); err != nil {
			return err
		}
		for _, table := range []string{"document_block_versions", "comment_block_state", "message_block_state", "ask_block_state"} {
			if !strings.Contains(query, table) {
				continue
			}
			if _, err := s.Pool.Exec(ctx, "update "+table+" set windows_owed_at = null where windows_owed_at is not null"); err != nil {
				return err
			}
		}
		if s.reindexed || !strings.Contains(query, "message_block_state") {
			return nil
		}
		s.reindexed = true
		_, err := s.Pool.Exec(ctx, "update comment_block_state set windows_owed_at = now() where comment_id = (select min(comment_id::text)::uuid from comment_block_state)")
		return err
	})
}

func TestSeedFinishEndsOnlyOnceDispatchOwesNoSearchWindows(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	if _, err := db.Pool.Exec(t.Context(), `
		set session_replication_role = replica;
		insert into document_block_versions (artifact_id, version, windows_owed_at) select gen_random_uuid(), 1, now() from generate_series(1, 4);
		insert into comment_block_state (comment_id, windows_owed_at) select gen_random_uuid(), now() from generate_series(1, 3);
		insert into message_block_state (message_id, windows_owed_at) select gen_random_uuid(), now() from generate_series(1, 2);
		insert into ask_block_state (ask_id, windows_owed_at) select gen_random_uuid(), now();
		set session_replication_role = origin`); err != nil {
		t.Fatalf("make a seed that is owed its search windows: %v", err)
	}
	session := &sessionThatWritesTheWindows{Pool: db.Pool}
	fin := seedFinisher{timeout: time.Minute, poll: time.Millisecond, lg: log.New(io.Discard, "", 0)}
	if err := fin.finish(t.Context(), session); err != nil {
		t.Fatalf("seed-finish on a seed whose windows are written while it waits: %v", err)
	}
	var documents, comments, messages, asks int
	if err := db.Pool.QueryRow(t.Context(), `
		select (select count(windows_owed_at) from document_block_versions), (select count(windows_owed_at) from comment_block_state),
		       (select count(windows_owed_at) from message_block_state), (select count(windows_owed_at) from ask_block_state)`).Scan(&documents, &comments, &messages, &asks); err != nil {
		t.Fatal(err)
	}
	if !session.reindexed || documents+comments+messages+asks != 0 {
		t.Errorf("seed-finish ended while Dispatch owed the windows of %d documents, %d comments, %d messages and %d asks (a comment indexed again during the wait: %t)",
			documents, comments, messages, asks, session.reindexed)
	}
	if _, err := db.Pool.Exec(t.Context(), "alter table ask_block_state drop column windows_owed_at cascade"); err != nil {
		t.Fatal(err)
	}
	if err := fin.finish(t.Context(), session); err != nil {
		t.Errorf("seed-finish on a build with no windows_owed_at in ask_block_state: %v", err)
	}
}

type sessionAnswering map[string][]any

type scannedRow func(dest any) error

func (r scannedRow) Scan(dest ...any) error { return r(dest[0]) }

func (s sessionAnswering) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (s sessionAnswering) QueryRow(ctx context.Context, query string, _ ...any) pgx.Row {
	return scannedRow(func(dest any) error {
		if len(s[query]) == 0 {
			<-ctx.Done()
			return ctx.Err()
		}
		switch d := dest.(type) {
		case *int64:
			*d = s[query][0].(int64)
		case *bool:
			*d = s[query][0].(bool)
		case *[]string:
			*d = s[query][0].([]string)
		}
		s[query] = s[query][1:]
		return nil
	})
}

func TestSeedFinishTimeoutCountsFromTheLastTimeACountFell(t *testing.T) {
	t.Parallel()
	comments := []string{"comment_block_state"}
	for _, c := range []struct {
		name    string
		answers []any
		want    string
	}{
		{"a count that falls for longer than the timeout", []any{int64(5), int64(4), int64(3), int64(2), int64(1), int64(0)}, ""},
		{"a count that stops falling", []any{int64(5), int64(4), int64(4), int64(4), int64(4), int64(4), int64(0)},
			"the search windows of 4 documents, comments, messages and asks, and that number has not fallen below 4 for 1 s"},
		{"a count that goes up and down", []any{int64(5), int64(3), int64(5), int64(4), int64(5), int64(4), int64(0)},
			"the search windows of 4 documents, comments, messages and asks, and that number has not fallen below 3 for 1 s"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				session := sessionAnswering{
					sqlUnpublishedEvents: {int64(0)}, sqlBlockIndexTables: {false}, sqlRequestKeysTable: {false},
					sqlWindowsTables: {comments}, sqlWindowsOwed(comments): c.answers,
				}
				fin := seedFinisher{timeout: time.Second, poll: 400 * time.Millisecond, lg: log.New(io.Discard, "", 0)}
				switch err := fin.finish(t.Context(), session); {
				case c.want == "" && err != nil:
					t.Errorf("seed-finish ended a wait whose count still fell: %v", err)
				case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
					t.Errorf("seed-finish ended with %v, want %q", err, c.want)
				}
			})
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
		{"the search windows that Dispatch owes", sessionAnswering{
			sqlUnpublishedEvents: {int64(0)}, sqlBlockIndexTables: {false},
			sqlWindowsTables: {[]string{"ask_block_state"}}, sqlWindowsOwed([]string{"ask_block_state"}): {int64(7)},
		}, "at the last answer, Dispatch still owes the search windows of 7 documents, comments, messages and asks"},
		{"the read of the tables that owe windows", sessionAnswering{sqlUnpublishedEvents: {int64(0)}, sqlBlockIndexTables: {false}}, sqlWindowsTables},
		{"the count after the delete", sessionAnswering{
			sqlUnpublishedEvents: {int64(0)}, sqlBlockIndexTables: {false}, sqlWindowsTables: {[]string{}}, sqlRequestKeysTable: {true},
		}, sqlRequestKeysCount},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fin := seedFinisher{timeout: 100 * time.Millisecond, poll: time.Millisecond, lg: log.New(io.Discard, "", 0)}
				err := fin.finish(t.Context(), c.session)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("seed-finish ended with %v, want %q named", err, c.want)
				}
			})
		})
	}
}
