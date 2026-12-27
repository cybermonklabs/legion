package pgmigrate

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
)

const asksToRepeat = "-- pgmigrate:repeat-after-statement-timeout\n"

func slowTriggerFile(asks, limit string, slowTries int, rest string) string {
	return "-- 0001_capture.up.sql\n" + asks + fmt.Sprintf(`
set local statement_timeout = '%s';
create function capture() returns trigger language plpgsql as $$ begin return null; end $$;
create trigger capture after insert on log for each row execute function capture();
select pg_sleep(case when nextval('tries') <= %d then 60 else 0 end);
%s`, limit, slowTries, rest)
}

//nolint:paralleltest // each row reads the lines the runner logs through slog's default logger, which the process shares.
func TestAFileThatAsksRunsAgainAfterItsOwnStatementTimeout(t *testing.T) {
	const everyTry = 100
	for _, row := range []struct {
		name        string
		asks        string
		slowTries   int
		rest        string
		spends      time.Duration
		endsContext bool
		tries       int
		applied     bool
		failsWith   []string
		logged      int
	}{
		{name: "slow once", asks: asksToRepeat, slowTries: 1, tries: 2, applied: true, logged: 1},
		{name: "slow on every try", asks: asksToRepeat, slowTries: everyTry, tries: 3, failsWith: []string{"after 3 attempts", "0001_capture.up.sql", "statement_timeout of 200ms", "SQLSTATE 57014"}, logged: 3},
		{name: "a limit and no request", slowTries: everyTry, tries: 1, failsWith: []string{"0001_capture.up.sql", "SQLSTATE 57014"}},
		{name: "another error on the second try", asks: asksToRepeat, slowTries: 1, rest: "select 1/0;", tries: 2, failsWith: []string{"0001_capture.up.sql", "SQLSTATE 22012"}, logged: 1},
		{name: "tries so long that the run's budget ends them before their number", asks: asksToRepeat, slowTries: everyTry, spends: 100 * time.Second, tries: 2, failsWith: []string{"after 2 attempts", "0001_capture.up.sql", "statement_timeout of 200ms", "SQLSTATE 57014"}, logged: 2},
		{name: "a context that ended", asks: asksToRepeat, slowTries: everyTry, endsContext: true, tries: 1, failsWith: []string{"0001_capture.up.sql", "SQLSTATE 57014"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var lines logtest.Recorder
			logtest.SetDefault(t, &lines)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			url := testpg.URL(t)
			runner, observer := connect(t, ctx, url), connect(t, testwait.Context(t), url)
			if _, err := observer.Exec(ctx, "create table log (id int); create sequence tries"); err != nil {
				t.Fatal(err)
			}
			set, err := LoadBuilt(fstest.MapFS{"migrations/0001_capture.up.sql": file(slowTriggerFile(row.asks, "200ms", row.slowTries, row.rest))}, "migrations")
			if err != nil {
				t.Fatal(err)
			}

			fake := clocktest.New(time.Unix(0, 0).UTC())
			locking := Locking{Clock: fake, Deadline: giveUp(t)}
			ended := make(chan struct{}, everyTry)
			done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
				return locking.RetryLockTimeouts(ctx, set[0].Name, func(ctx context.Context) error {
					err := pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error { return locking.Exec(ctx, tx, set[0], nil) })
					fake.Advance(row.spends)
					if row.endsContext {
						cancel()
					}
					ended <- struct{}{}
					return err
				})
			})
			pause := LockTimeoutRetryPause
			for n := 1; n < row.tries; n++ {
				testwait.Receive(t, fmt.Sprintf("try %d to end", n), ended)
				awaitRetryPause(t, fake, done, fmt.Sprintf("the pause after try %d", n), fake.Now().Add(pause))
				fake.Advance(pause)
				pause = nextPause(pause)
			}
			err = testwait.Receive(t, "the runner to return", done)

			if (err == nil) != row.applied {
				t.Errorf("the runner answered %v, want applied %t", err, row.applied)
			}
			for _, want := range row.failsWith {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("the runner answered %v, which lacks %q", err, want)
				}
			}
			var tries int
			var applied bool
			if err := observer.QueryRow(testwait.Context(t), "select (select last_value from tries), exists (select from pg_trigger where tgname = 'capture')").Scan(&tries, &applied); err != nil {
				t.Fatal(err)
			}
			if tries != row.tries || applied != row.applied {
				t.Errorf("the file ran %d times and left its trigger %t, want %d and %t", tries, applied, row.tries, row.applied)
			}
			records := lines.Records()
			if len(records) != row.logged {
				t.Errorf("the runner logged %d lines, want %d", len(records), row.logged)
			}
			for i, record := range records {
				line := record.Message
				for attr := range record.Attrs {
					line += " " + attr.String()
				}
				for _, want := range []string{"statement_timeout", "0001_capture.up.sql", fmt.Sprintf("attempt=%d", i+1), "200ms"} {
					if !strings.Contains(line, want) {
						t.Errorf("line %d is %q, which lacks %q", i+1, line, want)
					}
				}
				if strings.Contains(line, "waiting for a lock") {
					t.Errorf("line %d is %q: no lock was waited for", i+1, line)
				}
			}
		})
	}
}

func TestLoadRefusesARequestToRepeatThatNoRunnerCanKeep(t *testing.T) {
	t.Parallel()
	const limit = "set local statement_timeout = '1s';\n"
	for name, row := range map[string]struct{ sql, want string }{
		"in a non-transactional file": {nonTransactionalMarker + "\n" + asksToRepeat + "drop index concurrently if exists slow;", "migration 0001_slow.up.sql line 2 asks to repeat after a statement timeout, and is non-transactional"},
		"after the first statement":   {limit + asksToRepeat + "select 1;", "migration 0001_slow.up.sql line 2"},
		"with a value":                {strings.TrimSpace(asksToRepeat) + " 3\n" + limit, "migration 0001_slow.up.sql line 1"},
		"misspelt":                    {"--pgmigrate:Repeat-After-Statement-Timeout\n" + limit, "migration 0001_slow.up.sql line 1"},
		"not alone on its line":       {"/* x */ " + asksToRepeat + limit, "migration 0001_slow.up.sql line 1"},
		"twice":                       {asksToRepeat + asksToRepeat + limit, "migration 0001_slow.up.sql line 2"},
		"with no limit of its own":    {asksToRepeat + "select 1;", "migration 0001_slow.up.sql line 1 asks to repeat after a statement timeout, and sets no statement_timeout"},
		"with its limit in a comment, a literal and a function's body": {
			asksToRepeat + "-- set local statement_timeout = '1s';\nselect 'set local statement_timeout = 1';\ncreate function f() returns void language sql as $$ set local statement_timeout = '1s'; $$;",
			"migration 0001_slow.up.sql line 1 asks to repeat after a statement timeout, and sets no statement_timeout",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			set := fstest.MapFS{"migrations/0001_slow.up.sql": file(row.sql)}
			migrations, err := LoadBuilt(set, "migrations")
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("LoadBuilt answered %+v and %v, want a refusal with %q", migrations, err, row.want)
			}
		})
	}
}
