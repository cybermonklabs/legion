package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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

type sessionThatWritesTheWindows struct {
	*pgx.Conn
	owed map[string]int64
}

func (s sessionThatWritesTheWindows) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	for _, table := range windowOwnerTables {
		if query == fmt.Sprintf(sqlWindowsOwed, table) {
			return scannedRow(func(dest any) error {
				if err := s.Conn.QueryRow(ctx, query, args...).Scan(dest); err != nil {
					return err
				}
				s.owed[table] = max(s.owed[table], *dest.(*int64))
				_, err := s.Conn.Exec(ctx, "update public."+table+" set windows_owed_at = null where windows_owed_at is not null")
				return err
			})
		}
	}
	return s.Conn.QueryRow(ctx, query, args...)
}

func TestSeedFinishEndsOnlyOnceDispatchOwesNoSearchWindows(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	conn, err := pgx.Connect(t.Context(), db.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(t.Context(), `
		set session_replication_role = replica;
		insert into document_block_versions (artifact_id, version, windows_owed_at) select gen_random_uuid(), 1, now() from generate_series(1, 4);
		insert into comment_block_state (comment_id, windows_owed_at) select gen_random_uuid(), now() from generate_series(1, 3);
		insert into message_block_state (message_id, windows_owed_at) select gen_random_uuid(), now() from generate_series(1, 2);
		insert into ask_block_state (ask_id, windows_owed_at) select gen_random_uuid(), now();
		set session_replication_role = origin`); err != nil {
		t.Fatalf("make a seed that is owed its search windows: %v", err)
	}
	session := sessionThatWritesTheWindows{conn, map[string]int64{}}
	fin := seedFinisher{timeout: time.Minute, poll: time.Millisecond, lg: log.New(io.Discard, "", 0)}
	if err := fin.finish(t.Context(), session); err != nil {
		t.Fatalf("seed-finish on a seed whose windows are written while it waits: %v", err)
	}
	want := map[string]int64{"document_block_versions": 4, "comment_block_state": 3, "message_block_state": 2, "ask_block_state": 1}
	if !maps.Equal(session.owed, want) {
		t.Errorf("seed-finish waited for these owed windows: %v, want %v", session.owed, want)
	}
	if _, err := conn.Exec(t.Context(), "alter table ask_block_state drop column windows_owed_at cascade"); err != nil {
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
		}
		s[query] = s[query][1:]
		return nil
	})
}

func TestSeedFinishTimeoutCountsFromTheLastTimeACountFell(t *testing.T) {
	t.Parallel()
	owed := fmt.Sprintf(sqlWindowsOwed, "document_block_versions")
	for _, c := range []struct {
		name    string
		answers []any
		want    string
	}{
		{"a count that falls for longer than the timeout", []any{int64(5), int64(4), int64(3), int64(2), int64(1), int64(0)}, ""},
		{"a count that stops falling", []any{int64(5), int64(4), int64(4), int64(4), int64(4), int64(4)},
			"Dispatch still owes the search windows of 4 rows of document_block_versions, and that number has not fallen for 1 s"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				session := sessionAnswering{sqlUnpublishedEvents: {int64(0)}, sqlBlockIndexTables: {false}, sqlRequestKeysTable: {false}, owed: c.answers}
				for _, table := range windowOwnerTables {
					session[fmt.Sprintf(sqlWindowsColumn, table)] = []any{table == "document_block_versions"}
				}
				fin := seedFinisher{timeout: time.Second, poll: 600 * time.Millisecond, lg: log.New(io.Discard, "", 0)}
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
			fmt.Sprintf(sqlWindowsColumn, "document_block_versions"): {true},
			fmt.Sprintf(sqlWindowsOwed, "document_block_versions"):   {int64(7)},
		}, "at the last answer, Dispatch still owes the search windows of 7 rows of document_block_versions"},
		{"the count after the delete", sessionAnswering{
			sqlUnpublishedEvents: {int64(0)}, sqlBlockIndexTables: {false}, sqlRequestKeysTable: {true},
			fmt.Sprintf(sqlWindowsColumn, "document_block_versions"): {false},
			fmt.Sprintf(sqlWindowsColumn, "comment_block_state"):     {false},
			fmt.Sprintf(sqlWindowsColumn, "message_block_state"):     {false},
			fmt.Sprintf(sqlWindowsColumn, "ask_block_state"):         {false},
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
