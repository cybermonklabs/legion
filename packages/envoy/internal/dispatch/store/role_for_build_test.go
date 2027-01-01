package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func shippedText(t *testing.T, path string) string {
	t.Helper()
	text, err := migrationFiles.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

const (
	roleReplaced     = "20261229080403"
	waitForRolesPath = "migrations/20261229080404_role_for_build_wait.up.sql"
	waitForRoles     = "interval '10 minutes'"
	shortWait        = "interval '300 milliseconds'"
)

// waitThatGoesOn lets the next files run even if a save is still open.
func waitThatGoesOn(bound time.Duration) string {
	return `do $$
declare
  wait_end constant timestamptz := clock_timestamp() + interval '1 millisecond' * ` + fmt.Sprint(bound.Milliseconds()) + `;
  still_open bigint;
  oldest interval;
begin
  loop
    select count(*), date_trunc('second', clock_timestamp() - min(xact_start)) into still_open, oldest
    from pg_catalog.pg_stat_activity
    where datname = current_database() and usename = session_user
      and pid <> pg_backend_pid() and xact_start < transaction_timestamp();
    exit when still_open = 0;
    if clock_timestamp() >= wait_end then
      raise warning 'the release goes on past % open transaction(s) that may still work as dispatch_app; the oldest is open for %',
        still_open, oldest;
      exit;
    end if;
    perform pg_sleep(0.05);
    perform pg_stat_clear_snapshot();
  end loop;
end
$$;`
}

// openReplacingRelease opens a database from before a release, and gives the files of that release: the function that chooses a
// request's role is replaced, the wait follows, and the last file closes a table to the role that the function gave before.
func openReplacingRelease(t *testing.T, wait string, configure ...func(*pgxpool.Config)) (*Store, fstest.MapFS) {
	t.Helper()
	database := openIsolatedStoreWithPool(t, func(config *pgxpool.Config) {
		for _, set := range configure {
			set(config)
		}
	})
	changeRow(t, database, `do $$ begin create role dispatch_app nologin; exception when duplicate_object or unique_violation then null; end $$`)
	changeRow(t, database, `create table public.closed_probe (id integer primary key)`)
	changeRow(t, database, `grant insert on public.closed_probe to dispatch_app`)
	file := func(sql string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(sql)} }
	return database, fstest.MapFS{
		"migrations/" + roleReplaced + "_role_for_build_step_two.up.sql": file(`create function public.dispatch_role_for_build(build_step integer) returns text language sql as $$ select 'none' $$`),
		waitForRolesPath: file(wait),
		"migrations/30000101000000_close_probe.up.sql": file(`revoke insert on public.closed_probe from dispatch_app`),
	}
}

func shortened(t *testing.T, wait string) string {
	t.Helper()
	if strings.Count(wait, waitForRoles) != 1 {
		t.Fatalf("the wait names its bound, %s, %d times, want once", waitForRoles, strings.Count(wait, waitForRoles))
	}
	return strings.Replace(wait, waitForRoles, shortWait, 1)
}

func probeIsClosed(t *testing.T, database *Store) bool {
	t.Helper()
	var closed bool
	if err := database.Pool.QueryRow(t.Context(), `select not has_table_privilege('dispatch_app', 'public.closed_probe', 'insert')`).Scan(&closed); err != nil {
		t.Fatal(err)
	}
	return closed
}

// TestASaveThatIsOpenAtTheReplacementIsServed holds a real save open longer than one statement may run.
// The shipped wait lets it finish before revoking access. The control goes on at the statement bound
// and refuses the same save.
func TestASaveThatIsOpenAtTheReplacementIsServed(t *testing.T) {
	t.Parallel()
	const statementBound = 4 * time.Second
	const pause = statementBound / 4
	const saveDuration = 4 * statementBound
	// Each statement has its own timeout, while the full save keeps the same transaction and role.
	saveSQL := strings.Repeat(fmt.Sprintf("select pg_sleep(%g); ", pause.Seconds()), int(saveDuration/pause)) +
		"insert into public.closed_probe values (1)"
	for _, release := range []struct {
		name, wait string
		refused    bool
	}{
		{"as released", shippedText(t, waitForRolesPath), false},
		// Scale the old 30 s early-release behavior with the fixture's statement bound.
		{"control: a wait that goes on after 30 s", shippedText(t, waitForRolesPath), true},
	} {
		t.Run(release.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database, files := openReplacingRelease(t, release.wait)
			save, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := save.Exec(ctx, StatementTimeoutSetting(statementBound)); err != nil {
				t.Fatal(err)
			}
			if _, err := save.Exec(ctx, `set local role dispatch_app`); err != nil {
				t.Fatal(err)
			}
			var effectiveMilliseconds int64
			if err := save.QueryRow(ctx, `select setting::bigint from pg_catalog.pg_settings where name = 'statement_timeout'`).Scan(&effectiveMilliseconds); err != nil || effectiveMilliseconds != statementBound.Milliseconds() {
				t.Fatalf("the save's statement_timeout is %d ms (%v), want %d ms", effectiveMilliseconds, err, statementBound.Milliseconds())
			}
			started := time.Now()
			saved := startRowSecurityStatement(t, ctx, save, saveSQL)
			released := make(chan error, 1)
			go func() { released <- database.migrate(ctx, files) }()
			err := testwait.Receive(t, "the save that was open when the release began", saved)
			t.Logf("save held for %v under the %v statement bound, with %v pauses", time.Since(started), statementBound, pause)
			if refused := ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege); refused != release.refused || !refused && err != nil {
				t.Errorf("the save ended with %v, want it refused = %t", err, release.refused)
			}
			if err == nil {
				if probeIsClosed(t, database) {
					t.Error("the table was closed while the save was still open")
				}
				if err := save.Commit(ctx); err != nil {
					t.Errorf("commit the save: %v", err)
				}
			}
			if err := testwait.Receive(t, "the release to end", released); err != nil {
				t.Errorf("the release ended with %v", err)
			}
			if !probeIsClosed(t, database) {
				t.Error("the release ended and left the table open")
			}
		})
	}
}

// TestTheReleaseFailsBesideATransactionThatStaysOpen: an operator reads which transactions hold the release up, when the wait
// begins and when it has failed, without a word of their queries. One whose start PostgreSQL does not show counts among them.
// No later file has run then, so the save can still be made. The next try gets past a transaction that began after the
// function was replaced.
func TestTheReleaseFailsBesideATransactionThatStaysOpen(t *testing.T) {
	t.Parallel()
	const words = "words of a private item"
	if limit := 10 * time.Minute; contracts.IdempotencyRunLimit != limit {
		t.Fatalf("a write may run for %v and the release waits for %s", contracts.IdempotencyRunLimit, waitForRoles)
	}
	ctx := testwait.Context(t)
	var warned []string
	database, files := openReplacingRelease(t, shortened(t, shippedText(t, waitForRolesPath)), func(config *pgxpool.Config) {
		config.ConnConfig.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
			if notice.SeverityUnlocalized == "WARNING" {
				warned = append(warned, notice.Message)
			}
		}
	})
	var held []pgx.Tx
	want := []string{"3 open transaction(s) may still work as dispatch_app, the oldest for ", "idle in transaction"}
	for _, transaction := range []struct {
		application string
		startHidden bool
	}{{"dispatch-issue-patch", false}, {"dispatch-settlement", false}, {"dispatch-comment", true}} {
		tx, pid := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
		statements := []string{`set local role dispatch_app`, `set local application_name = '` + transaction.application + `'`, `select '` + words + `'`}
		if transaction.startHidden {
			statements = append([]string{`set local track_activities = off`, `set local track_activities = on`}, statements...)
		}
		for _, statement := range statements {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		var begun string
		if err := tx.QueryRow(ctx, `select date_trunc('second', transaction_timestamp())::text`).Scan(&begun); err != nil {
			t.Fatal(err)
		}
		named := fmt.Sprintf(`process %d, begun at %s, application "%s", `, pid, begun, transaction.application)
		if transaction.startHidden {
			named = fmt.Sprintf(`process %d, `, pid)
		}
		held, want = append(held, tx), append(want, named)
	}
	err := database.migrate(ctx, files)
	if err == nil {
		t.Fatal("the release goes on past three transactions that keep their role")
	}
	if len(warned) != 1 {
		t.Fatalf("the release warns %q, want one line, from the start of its wait", warned)
	}
	for _, said := range []string{err.Error(), warned[0]} {
		for _, part := range want {
			if !strings.Contains(said, part) {
				t.Errorf("the release says %q, which lacks %q", said, part)
			}
		}
		if strings.Contains(said, words) {
			t.Errorf("the release says the words of an open query: %s", said)
		}
	}
	contentWant(t, database, `select string_agg(version::text, ', ' order by version) from public.schema_migrations`, roleReplaced)
	for i, tx := range held {
		if _, err := tx.Exec(ctx, `insert into public.closed_probe values ($1)`, i); err != nil {
			t.Errorf("a save after the release failed: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Errorf("commit a save after the release failed: %v", err)
		}
	}
	changeRow(t, database, `update public.schema_migrations set applied_at = now() - interval '6 minutes'`)
	beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if err := database.migrate(ctx, files); err != nil {
		t.Errorf("the next try, beside a transaction that began after the replacement, ended with %v", err)
	}
	if !probeIsClosed(t, database) {
		t.Error("the next try left the table open")
	}
}

// TestTheReleaseWaitsForNothingThatServesNoRequest: a backup, the vacuum of the embeddings' index and another login can
// each hold a transaction open for longer than any write may run.
func TestTheReleaseWaitsForNothingThatServesNoRequest(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, files := openReplacingRelease(t, shortened(t, shippedText(t, waitForRolesPath)))
	for _, application := range []string{"pg_dump", "dispatch-hnsw-freeze", "dispatch/dispatch-hnsw-freeze"} {
		tx, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
		if _, err := tx.Exec(ctx, `set local application_name = '`+application+`'`); err != nil {
			t.Fatal(err)
		}
	}
	login, password := "role_wait_"+randomDatabaseSuffix(t), randomDatabaseSuffix(t)
	changeRow(t, database, "create role "+login+" login password '"+password+"'")
	t.Cleanup(func() { dropRoleAfterTestDatabase(t, database, login) })
	config := database.Pool.Config().ConnConfig.Copy()
	config.User, config.Password = login, password
	person, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect as another login: %v", err)
	}
	t.Cleanup(func() { _ = person.Close(context.Background()) })
	if _, err := person.Exec(ctx, `begin`); err != nil {
		t.Fatal(err)
	}
	if err := database.migrate(ctx, files); err != nil {
		t.Errorf("the release beside transactions that serve no request ended with %v", err)
	}
	if !probeIsClosed(t, database) {
		t.Error("the release left the table open")
	}
}

// TestARequestOfThisBuildWorksAsTheOwnerWhileRowSecurityIsOff holds the step that this build sends: 1. The open role has no
// right on a table that is closed to requests, and handlers still read such tables. So the step goes up once, in a change
// of its own that does nothing else, after the last release whose handlers read one has left production. That change turns
// this test around.
func TestARequestOfThisBuildWorksAsTheOwnerWhileRowSecurityIsOff(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	changeRow(t, database, `
		create table public.step_asked (step integer, answer text);
		alter function public.dispatch_role_for_build(integer) rename to dispatch_role_for_step;
		create function public.dispatch_role_for_build(build_step integer) returns text
		language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
		declare
			answer text := public.dispatch_role_for_step(build_step);
		begin
			insert into public.step_asked values (build_step, answer);
			return answer;
		end $$;
		revoke all on function public.dispatch_role_for_build(integer) from public;
		grant execute on function public.dispatch_role_for_build(integer) to dispatch_app`)
	request, err := openRequestPoolAtItsShare(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	reader := WithViewer(ctx, Viewer{Person: "carol@example.com", Open: true})
	works := func(when, asked, want string) {
		t.Helper()
		changeRow(t, database, `truncate public.step_asked`)
		var role string
		if err := request.QueryRow(reader, `select current_user::text`).Scan(&role); err != nil || role != want {
			t.Errorf("%s, a request works as %q (%v), want %s", when, role, err, want)
		}
		contentWant(t, database, `select coalesce(string_agg(step || ' ' || answer, ', '), 'nothing') from public.step_asked`, asked)
	}
	works("with row security off", "1 none", database.Pool.Config().ConnConfig.User)
	turnRowSecurityOnForTest(t, database)
	works("with row security on", "1 dispatch_app", RequestRole)
}
