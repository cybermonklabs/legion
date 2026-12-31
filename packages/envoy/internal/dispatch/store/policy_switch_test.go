package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func turnRowSecurityOnForTest(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `update row_security_switch set turned_on_at = clock_timestamp(), seen_at = null`)
	changeRow(t, database, `update row_security_switch set seen_at = clock_timestamp()`)
}

func requireSwitch(t *testing.T, database *Store, when, want string) {
	t.Helper()
	var held string
	if err := database.Pool.QueryRow(t.Context(), `select case when turned_on_at is null then 'off' when seen_at is null then 'on, not seen' else 'on' end
		from row_security_switch`).Scan(&held); err != nil || held != want {
		t.Errorf("%s the switch stands %q (%v), want %q", when, held, err, want)
	}
}

func switchTimes(t *testing.T, database *Store) (held string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select format('on at %s, seen at %s', turned_on_at, seen_at) from row_security_switch`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

func requireLimiting(t *testing.T, pool *Pool, when, want string) {
	t.Helper()
	ctx := WithViewer(t.Context(), Viewer{Person: "carol", Open: true})
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return RequireRowSecurity(ctx, tx) })
	if want == "" {
		if err != nil {
			t.Errorf("%s a write that limits a person is refused: %v, want it to go on", when, err)
		}
		return
	}
	if !errors.Is(err, ErrRowSecurityNotReady) || !strings.Contains(err.Error(), want) {
		t.Errorf("%s a write that limits a person is answered %v, want a refusal that says %q", when, err, want)
	}
}

func openSwitchStore(t *testing.T) (database *Store, request *Pool) {
	t.Helper()
	database = openTestStore(t)
	request, err := OpenRequestPool(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("open the request pool: %v", err)
	}
	return database, request
}

func TestNoRequestReadsOrTurnsTheSwitch(t *testing.T) {
	t.Parallel()
	database, request := openSwitchStore(t)
	changeRow(t, database, asksAsStepTwo)
	ctx := WithViewer(t.Context(), Viewer{Person: "dave", Open: true})
	statements := []string{
		`select turned_on_at from public.row_security_switch`,
		`insert into public.row_security_switch default values`,
		`update public.row_security_switch set turned_on_at = null, seen_at = null`,
		`delete from public.row_security_switch`,
	}
	for _, want := range []string{OpenRole, RequestRole} {
		var role string
		if err := request.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != want {
			t.Fatalf("a request works as %q (%v), want %s", role, err, want)
		}
		for _, statement := range statements {
			if _, err := request.Exec(ctx, statement); !ReadSQLState(err).Is("42501") {
				t.Errorf("%s in a request that works as %s: %v, want SQLSTATE 42501", statement, role, err)
			}
		}
		turnRowSecurityOnForTest(t, database)
	}
}

// TestRowSecurityStaysOffWhileAConditionDoesNotHold: the control turns it on with the same call and no condition.
func TestRowSecurityStaysOffWhileAConditionDoesNotHold(t *testing.T) {
	t.Parallel()
	database, request := openSwitchStore(t)
	if err := database.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatal(err)
	}
	checks := "the database has no validated checks of the stored keys"
	for _, row := range []struct {
		change string
		want   []string
	}{
		{`update key_fill_control set paused = false`, []string{checks}},
		{`update key_fills set done_at = null where table_name in ('asks', 'comments')`,
			[]string{"the key fill of asks has not ended", "the key fill of comments has not ended", checks}},
		{`update key_fill_control set paused = true`,
			[]string{"the key fill is paused", "the key fill of asks has not ended", "the key fill of comments has not ended", checks}},
	} {
		changeRow(t, database, row.change)
		since, missing, err := database.TurnRowSecurityOn(t.Context())
		missing = slices.DeleteFunc(missing, func(sentence string) bool {
			return strings.HasPrefix(sentence, "a request can read or write every row of ")
		})
		if slices.Sort(missing); err != nil || !since.IsZero() || !slices.Equal(missing, slices.Sorted(slices.Values(row.want))) {
			t.Errorf("after %s turning row security on = since %v, lacking %q (%v); want no time, and %q", row.change, since, missing, err, row.want)
		}
		if got, want := switchTimes(t, database), "on at , seen at "; got != want {
			t.Errorf("after %s and the refusal the switch holds %q, want %q", row.change, got, want)
		}
	}
	requireLimiting(t, request, "while it is off", "row security is off")
	since, gaps, err := database.RowSecurityGaps(t.Context())
	if err != nil || since != nil || !slices.Contains(gaps, checks) || !slices.Contains(gaps, "row security is off") {
		t.Errorf("the state while it is off is since %v, %q (%v); want no time, and both that it is off and what turning it on lacks", since, gaps, err)
	}

	on, missing, err := database.turnRowSecurityOn(t.Context(), nil)
	if err != nil || len(missing) > 0 || on.IsZero() {
		t.Fatalf("turn row security on where nothing is missing = %v, %q, %v", on, missing, err)
	}
	requireSwitch(t, database, "once it was turned on", "on")
	requireLimiting(t, request, "once it was turned on", "")
	young, record := "row security has been on for less than 24 hours", "the record of who used each session has no start, which the first limited person needs"
	for _, step := range []struct {
		change string
		want   []string
	}{
		{`delete from session_history_complete`, []string{young, record}},
		{`insert into session_history_complete (complete_from) values ('2099-01-02T03:04:05Z')`,
			[]string{young, "the record of who used each session is complete only from 2099-01-02T03:04:05Z on, a time still to come"}},
		{`update session_history_complete set complete_from = now()`, []string{young}},
		{`update row_security_switch set seen_at = now() - interval '25 hours'`, nil},
	} {
		changeRow(t, database, step.change)
		if since, gaps, err = database.rowSecurityGaps(t.Context(), nil); err != nil || since == nil || !since.Equal(on) || !slices.Equal(gaps, step.want) {
			t.Errorf("after %s the state while it is on is since %v, %q (%v); want since %v and %q", step.change, since, gaps, err, on, step.want)
		}
	}
	if _, gaps, err = database.RowSecurityGaps(t.Context()); err != nil || !slices.Contains(gaps, checks) {
		t.Errorf("the state while it is on lacks %q (%v), want the missing checks named still", gaps, err)
	}
}

// TestTurningOnAgainFinishesWhatTheFirstTimeLeft: the first call ended between its two transactions.
func TestTurningOnAgainFinishesWhatTheFirstTimeLeft(t *testing.T) {
	t.Parallel()
	database, request := openSwitchStore(t)
	changeRow(t, database, `update row_security_switch set turned_on_at = now() - interval '1 hour'`)
	var first time.Time
	if err := database.Pool.QueryRow(t.Context(), `select turned_on_at from row_security_switch`).Scan(&first); err != nil {
		t.Fatal(err)
	}
	requireLimiting(t, request, "while the second transaction is missing", "not finished")
	since, missing, err := database.TurnRowSecurityOn(t.Context())
	if err != nil || len(missing) > 0 || !since.Equal(first) {
		t.Errorf("turn it on again = since %v, %q, %v; want since %v", since, missing, err, first)
	}
	requireSwitch(t, database, "after the second call", "on")
	requireLimiting(t, request, "after the second call", "")
}

// TestALateSecondStepOfAnEarlierTurningOnStoresNothing: row security was turned off and on again between the two
// transactions of the first turning on. The control is the second step of the turning on that stands.
func TestALateSecondStepOfAnEarlierTurningOnStoresNothing(t *testing.T) {
	t.Parallel()
	database, request := openSwitchStore(t)
	turnedOn := func(ago string) (since time.Time) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `update row_security_switch set turned_on_at = now() - $1::interval, seen_at = null
			returning turned_on_at`, ago).Scan(&since); err != nil {
			t.Fatal(err)
		}
		return since
	}
	earlier := turnedOn("1 hour")
	if limited, err := database.TurnRowSecurityOff(t.Context()); err != nil || len(limited) > 0 {
		t.Fatalf("turn it off = %q, %v", limited, err)
	}
	requireSwitch(t, database, "after it was turned off", "off")
	if err := database.noteRowSecuritySeen(t.Context(), earlier); err == nil {
		t.Error("the late second step while it is off answers no error")
	}
	requireSwitch(t, database, "after the late second step", "off")
	stands := turnedOn("1 minute")
	if err := database.noteRowSecuritySeen(t.Context(), earlier); err == nil {
		t.Error("the late second step beside a later turning on answers no error")
	}
	requireSwitch(t, database, "after the late second step beside a later turning on", "on, not seen")
	requireLimiting(t, request, "after the late second step", "not finished")
	if err := database.noteRowSecuritySeen(t.Context(), stands); err != nil {
		t.Errorf("the second step of the turning on that stands: %v", err)
	}
	requireSwitch(t, database, "after its own second step", "on")
}

// TestNobodyIsLimitedWhileATransactionFromBeforeTheSwitchIsOpen: each case has as its control the same write with a
// transaction open that began after the switch.
func TestNobodyIsLimitedWhileATransactionFromBeforeTheSwitchIsOpen(t *testing.T) {
	t.Parallel()
	database, request := openSwitchStore(t)
	reading := func() (pgx.Tx, string) {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		var pid int
		if err := tx.QueryRow(t.Context(), `select pg_backend_pid() from (select count(*) from projects) counted`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return tx, fmt.Sprintf("process %d of", pid)
	}

	older, olderNamed := reading()
	turnRowSecurityOnForTest(t, database)
	_, newerNamed := reading()
	requireLimiting(t, request, "while an older transaction that only read is open", olderNamed)
	if _, gaps, err := database.RowSecurityGaps(t.Context()); err != nil || !strings.Contains(strings.Join(gaps, "; "), olderNamed) || strings.Contains(strings.Join(gaps, "; "), newerNamed) {
		t.Errorf("the state while an older transaction is open lacks %q (%v), want that transaction named and not the newer one", gaps, err)
	}
	if err := RequireRowSecurity(t.Context(), older); !errors.Is(err, ErrRowSecurityNotReady) || !strings.Contains(err.Error(), olderNamed) {
		t.Errorf("a write that limits a person in the older transaction itself is answered %v, want a refusal that names it", err)
	}
	if err := older.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireLimiting(t, request, "once the older transaction has ended", "")

	begun := `(select xact_start from pg_stat_activity where format('process %s of', pid) = $1)`
	changeRow(t, database, `update row_security_switch set seen_at = `+begun, newerNamed)
	requireLimiting(t, request, "while a transaction is open that began at the switch's very time", newerNamed)
	changeRow(t, database, `update row_security_switch set seen_at = `+begun+` - interval '1 microsecond'`, newerNamed)
	requireLimiting(t, request, "while the transaction began a microsecond later", "")

	fromBefore := func(at time.Time, role string) (named []string) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if role != "" {
				if _, err := tx.Exec(t.Context(), `set local role `+role); err != nil {
					return err
				}
			}
			var err error
			named, err = transactionsFromBefore(t.Context(), tx, at)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return named
	}
	for _, untrackedBy := range []struct {
		name       string
		statements []string
	}{
		{"whose start PostgreSQL does not keep", []string{`set local track_activities = off`, `select 1`}},
		{"whose state PostgreSQL shows without its start", []string{`set local track_activities = off`, `set local track_activities = on`, `select 1`}},
	} {
		untracked, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = untracked.Rollback(context.Background()) }()
		for _, statement := range untrackedBy.statements {
			if _, err := untracked.Exec(t.Context(), statement); err != nil {
				t.Fatal(err)
			}
		}
		untrackedNamed := fmt.Sprintf("process %d of", untracked.Conn().PgConn().PID())
		changeRow(t, database, `update row_security_switch set seen_at = clock_timestamp()`)
		requireLimiting(t, request, "while a transaction is open "+untrackedBy.name, untrackedNamed)
		var opened time.Time
		if err := database.Pool.QueryRow(t.Context(), `select backend_start from pg_stat_activity where pid = $1`, untracked.Conn().PgConn().PID()).Scan(&opened); err != nil {
			t.Fatal(err)
		}
		earlier := fromBefore(opened.Add(-time.Microsecond), "")
		if slices.ContainsFunc(earlier, func(named string) bool { return strings.HasPrefix(named, untrackedNamed) }) {
			t.Errorf("the transactions from before a time at which its connection was not open yet are %q, want the one %s missing", earlier, untrackedBy.name)
		}
		if err := untracked.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		requireLimiting(t, request, "once the transaction "+untrackedBy.name+" has ended", newerNamed)
	}

	var seen time.Time
	if err := database.Pool.QueryRow(t.Context(), `select seen_at from row_security_switch`).Scan(&seen); err != nil {
		t.Fatal(err)
	}
	asRequest := fromBefore(seen, RequestRole)
	if !slices.ContainsFunc(asRequest, func(named string) bool {
		return strings.HasPrefix(named, newerNamed) && strings.HasSuffix(named, "whose start cannot be read")
	}) {
		t.Errorf("as %s, which may not read its start, the newer transaction is missing from %q: want it to count as older", RequestRole, asRequest)
	}
}

// TestNoWriteLimitsAPersonFromAFixedSnapshot: the transaction took its snapshot while row security was on, and it was turned
// off before the write. The control is the same write at read committed, which the switch itself refuses.
func TestNoWriteLimitsAPersonFromAFixedSnapshot(t *testing.T) {
	t.Parallel()
	database, request := openSwitchStore(t)
	for _, level := range []struct {
		isolation pgx.TxIsoLevel
		want      string
	}{
		{pgx.RepeatableRead, "repeatable read"},
		{pgx.Serializable, "serializable"},
		{pgx.ReadCommitted, "row security is off"},
	} {
		turnRowSecurityOnForTest(t, database)
		requireLimiting(t, request, "while it is on", "")
		tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level.isolation})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `select from row_security_switch`); err != nil {
			t.Fatal(err)
		}
		if limited, err := database.TurnRowSecurityOff(t.Context()); err != nil || len(limited) > 0 {
			t.Fatalf("turn it off = %q, %v", limited, err)
		}
		if err := RequireRowSecurity(t.Context(), tx); !errors.Is(err, ErrRowSecurityNotReady) || !strings.Contains(err.Error(), level.want) {
			t.Errorf("a write that limits a person at %s is answered %v, want a refusal that says %q", level.isolation, err, level.want)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// TestRowSecurityStaysOnWhileAPersonIsLimited: each case ends with the control, where nobody is limited any more. It stands
// beside a private project, which the refusal does not name.
func TestRowSecurityStaysOnWhileAPersonIsLimited(t *testing.T) {
	t.Parallel()
	for name, limit := range map[string]string{
		"a limited person":                   `insert into people (email, member_kind) values ('dave@example.com', 'restricted')`,
		"a person of a kind nobody knows of": `alter table people drop constraint people_member_kind_check; insert into people (email, member_kind) values ('dave@example.com', 'guest')`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			plant(t, database, "projects", map[string]any{"key": "ALPHA", "visibility": "private"})
			turnRowSecurityOnForTest(t, database)
			setSessionHistory(t, database, "2026-01-02T00:00:00Z")
			changeRow(t, database, limit)
			before := switchTimes(t, database)
			if limited, err := database.TurnRowSecurityOff(t.Context()); err != nil || !slices.Equal(limited, []string{"the person dave@example.com is limited"}) {
				t.Errorf("turning it off names %q (%v), want dave@example.com alone", limited, err)
			}
			if after := switchTimes(t, database); after != before {
				t.Errorf("the refusal left the switch %q, want %q as before", after, before)
			}
			contentWant(t, database, `select count(*)::text from session_history_complete where complete_from = '2026-01-02T00:00:00Z'`, "1")
			changeRow(t, database, `update people set member_kind = 'full'`)
			if limited, err := database.TurnRowSecurityOff(t.Context()); err != nil || len(limited) > 0 {
				t.Errorf("turning it off once nobody is limited names %q (%v), want nobody", limited, err)
			}
			requireSwitch(t, database, "after it was turned off", "off")
			contentWant(t, database, `select count(*)::text from session_history_complete`, "0")
		})
	}
}

// TestTurningRowSecurityOffEndsTheRecordOfWhoUsedEachSession: bob uses carol's session while row security is off, and that
// use fails, so the session's row names carol alone. The control turns it off and keeps the time, and carol then counts as
// the only person who used the session.
func TestTurningRowSecurityOffEndsTheRecordOfWhoUsedEachSession(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, counts string
		turnOff      func(*testing.T, *Store)
	}{
		{"by the command", "nobody", func(t *testing.T, database *Store) {
			if limited, err := database.TurnRowSecurityOff(t.Context()); err != nil || len(limited) > 0 {
				t.Fatalf("turn it off = %q, %v", limited, err)
			}
		}},
		{"control: by the switch's row alone", "carol", func(t *testing.T, database *Store) {
			changeRow(t, database, `update row_security_switch set turned_on_at = null, seen_at = null`)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			use := func(session, person string) error {
				return pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
					if _, err := tx.Exec(t.Context(), `set local lock_timeout = '50ms'`); err != nil {
						return err
					}
					_, err := RecordSessionUse(t.Context(), tx, SessionUse{Session: session, Person: person})
					return err
				})
			}
			requireOnlyUser := func(when, session, want string) {
				t.Helper()
				var only string
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(public.dispatch_session_reader_person(person, first_at, seen_before), 'nobody')
					from agent_sessions where id = $1`, session).Scan(&only); err != nil || only != want {
					t.Errorf("%s the only person who used %s is %s (%v), want %s", when, session, only, err, want)
				}
			}
			turnRowSecurityOnForTest(t, database)
			setSessionHistory(t, database, "-infinity")
			if err := use("shared", "carol"); err != nil {
				t.Fatalf("record carol's use: %v", err)
			}
			requireOnlyUser("while row security is on", "shared", "carol")

			row.turnOff(t, database)
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `select from agent_sessions where id = 'shared' for update`); err != nil {
					return err
				}
				if err := use("shared", "bob"); !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
					t.Errorf("bob's use beside a held row is answered %v, want it to give up on the lock", err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			turnRowSecurityOnForTest(t, database)
			requireOnlyUser("once it is on again", "shared", row.counts)

			setSessionHistory(t, database, time.Now().UTC().Format(time.RFC3339Nano))
			if err := use("later", "carol"); err != nil {
				t.Fatalf("record carol's use of a later session: %v", err)
			}
			requireOnlyUser("after a new time was set", "shared", "nobody")
			requireOnlyUser("after a new time was set", "later", "carol")
		})
	}
}

// TestRowSecurityStaysOffWhileThePoliciesDoNotKnowTheReadersOfADirectPost: the states that hold nothing back are the
// controls of those that do.
func TestRowSecurityStaysOffWhileThePoliciesDoNotKnowTheReadersOfADirectPost(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const reason = "a comment is a post of a direct conversation, whose readers no policy knows before the step direct_posts has ended"
	require := func(when string, refused bool) {
		t.Helper()
		_, missing, err := database.TurnRowSecurityOn(t.Context())
		if err != nil || slices.Contains(missing, reason) != refused {
			t.Errorf("%s turning row security on lacks %q (%v), want the direct posts among it: %t", when, missing, err, refused)
		}
		_, gaps, err := database.RowSecurityGaps(t.Context())
		if err != nil || slices.Contains(gaps, reason) != refused {
			t.Errorf("%s the state names %q (%v), want the direct posts among it: %t", when, gaps, err, refused)
		}
	}
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA", "number": 1})
	changeRow(t, database, `insert into comments (issue_key, author, body) values ('ALPHA-1', '{"kind":"user","id":"alice"}', 'A comment.')`)
	require("beside a comment of an issue alone", false)
	changeRow(t, database, `insert into comments (direct_session_id, author, body) values ('ses_direct', '{"kind":"user","id":"alice"}', 'A post.')`)
	require("beside a direct post and no row of the step", true)
	changeRow(t, database, `insert into key_fills (table_name, started_at) values ('direct_posts', now())`)
	require("beside a direct post and a step that has begun", true)
	changeRow(t, database, `update key_fills set done_at = now() where table_name = 'direct_posts'`)
	require("beside a direct post and a step that has ended", false)
}

// TestRowSecurityGoesOnAndOffBesideAPrivateProject: the control is the same database with a limited person.
func TestRowSecurityGoesOnAndOffBesideAPrivateProject(t *testing.T) {
	t.Parallel()
	for name, hide := range map[string]string{
		"a private project":            `update projects set visibility = 'private' where key = 'ALPHA'`,
		"a project being made private": `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('ALPHA', 1, 'preparing', 'carol', now())`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			plant(t, database, "projects", map[string]any{"key": "ALPHA"})
			changeRow(t, database, hide)
			for _, round := range []string{"at first", "again"} {
				if since, missing, err := database.turnRowSecurityOn(t.Context(), nil); err != nil || len(missing) > 0 || since.IsZero() {
					t.Errorf("turning it on %s = %v, %q, %v; want it on", round, since, missing, err)
				}
				requireSwitch(t, database, "after it was turned on "+round, "on")
				if limited, err := database.TurnRowSecurityOff(t.Context()); err != nil || len(limited) > 0 {
					t.Errorf("turning it off %s = %q, %v; want it off", round, limited, err)
				}
				requireSwitch(t, database, "after it was turned off "+round, "off")
			}
			turnRowSecurityOnForTest(t, database)
			changeRow(t, database, `insert into people (email, member_kind) values ('dave@example.com', 'restricted')`)
			if limited, err := database.TurnRowSecurityOff(t.Context()); err != nil || len(limited) != 1 {
				t.Errorf("control: turning it off beside a limited person = %q, %v; want that person named", limited, err)
			}
			requireSwitch(t, database, "control: after the refusal", "on")
		})
	}
}

// TestNobodyIsLimitedWhileARequestOfTheOpenRoleIsOpenFromBeforeTheSwitch: the login may take OpenRole and nothing else.
// The write takes OpenRole out of RequestRole in its own transaction, so the login counts by OpenRole alone and no other
// test on the server sees the change. The control is the same write once the request has ended.
func TestNobodyIsLimitedWhileARequestOfTheOpenRoleIsOpenFromBeforeTheSwitch(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	login, password := "open_role_"+randomDatabaseSuffix(t), randomDatabaseSuffix(t)
	changeRow(t, database, `create role `+login+` login nosuperuser password '`+password+`'`)
	t.Cleanup(func() { dropRoleAfterTestDatabase(t, database, login) })
	changeRow(t, database, `grant `+OpenRole+` to `+login+` with set true, inherit false`)
	config, err := pgx.ParseConfig(database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	config.User, config.Password = login, password
	conn, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("connect as %s: %v", login, err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	request, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := request.Exec(t.Context(), `set local role `+OpenRole); err != nil {
		t.Fatalf("take %s as %s: %v", OpenRole, login, err)
	}
	named := fmt.Sprintf("process %d of the login %s", conn.PgConn().PID(), login)

	turnRowSecurityOnForTest(t, database)
	limit := func() error {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		var member bool
		if _, err := tx.Exec(t.Context(), `revoke `+RequestRole+` from `+OpenRole); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(t.Context(), `select pg_has_role($1::name, $2::name, 'member')`, login, RequestRole).Scan(&member); err != nil || member {
			t.Fatalf("%s is still a member of %s: %t (%v)", login, RequestRole, member, err)
		}
		return RequireRowSecurity(t.Context(), tx)
	}
	if err := limit(); !errors.Is(err, ErrRowSecurityNotReady) || !strings.Contains(err.Error(), named) {
		t.Errorf("a write that limits a person beside the older request is answered %v, want a refusal that names %q", err, named)
	}
	if err := request.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := limit(); err != nil {
		t.Errorf("once the older request has ended a write that limits a person is refused: %v, want it to go on", err)
	}
}

func TestTurningOnTwiceAtOnceKeepsTheFirstTime(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	first, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Rollback(context.Background()) })
	var want time.Time
	if err := first.QueryRow(t.Context(), `update row_security_switch set turned_on_at = clock_timestamp(), seen_at = null returning turned_on_at`).Scan(&want); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		since   time.Time
		missing []string
		err     error
	}
	one, pid := singleConnection(t, database)
	answered := make(chan answer, 1)
	go func() {
		since, missing, err := one.turnRowSecurityOn(t.Context(), nil)
		answered <- answer{since, missing, err}
	}()
	if later, early := awaitBlockedBy(t, database, first.Conn().PgConn().PID(), pid, answered); early {
		t.Fatalf("the later one did not wait for the first, and was answered %+v", later)
	}
	if err := first.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if later := testwait.Receive(t, "turning row security on behind another", answered); later.err != nil || len(later.missing) > 0 || !later.since.Equal(want) {
		t.Errorf("the later one is answered %+v, want on since %v", later, want)
	}
	requireSwitch(t, database, "after both", "on")
}

// TestTurningOffAndAWriteThatLimitsAPersonPassEachOther: the later of the two waits for the earlier, and then sees what it
// wrote.
func TestTurningOffAndAWriteThatLimitsAPersonPassEachOther(t *testing.T) {
	t.Parallel()
	hold := func(t *testing.T, database *Store) pgx.Tx {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	exec := func(t *testing.T, tx pgx.Tx, statement string) {
		t.Helper()
		if _, err := tx.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const limitDave = `insert into people (email, member_kind) values ('dave@example.com', 'restricted')`
	behind := func(t *testing.T, database *Store, holder pgx.Tx, call func(*Store) string) <-chan string {
		t.Helper()
		one, pid := singleConnection(t, database)
		answered := make(chan string, 1)
		go func() { answered <- call(one) }()
		if answer, early := awaitBlockedBy(t, database, holder.Conn().PgConn().PID(), pid, answered); early {
			t.Fatalf("the later one did not wait for the earlier, and was answered %q", answer)
		}
		return answered
	}
	turnOff := func(one *Store) string {
		limited, err := one.TurnRowSecurityOff(t.Context())
		return fmt.Sprintf("%q, %v", limited, err)
	}

	t.Run("the write is first", func(t *testing.T) {
		t.Parallel()
		database := openTestStore(t)
		turnRowSecurityOnForTest(t, database)
		write := hold(t, database)
		if err := RequireRowSecurity(t.Context(), write); err != nil {
			t.Fatal(err)
		}
		off := behind(t, database, write, turnOff)
		exec(t, write, limitDave)
		if err := write.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got, want := testwait.Receive(t, "turning row security off", off), `["the person dave@example.com is limited"], <nil>`; got != want {
			t.Errorf("turning it off behind the write is answered %s, want %s", got, want)
		}
		requireSwitch(t, database, "after the write", "on")
	})

	t.Run("turning off is first", func(t *testing.T) {
		t.Parallel()
		database := openTestStore(t)
		turnRowSecurityOnForTest(t, database)
		off := hold(t, database)
		exec(t, off, `update row_security_switch set turned_on_at = null, seen_at = null`)
		write := behind(t, database, off, func(one *Store) string {
			return fmt.Sprint(pgx.BeginFunc(t.Context(), one.Pool, func(tx pgx.Tx) error { return RequireRowSecurity(t.Context(), tx) }))
		})
		if err := off.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got, want := testwait.Receive(t, "the write that limits a person", write), ErrRowSecurityNotReady.Error()+": row security is off"; got != want {
			t.Errorf("the write behind turning it off is answered %q, want %q", got, want)
		}
	})
}
