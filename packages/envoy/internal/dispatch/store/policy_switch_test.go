//go:build testhooks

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

// requireLimiting checks a write that limits a person on pool: it goes on where want is empty, and is refused with want
// in the refusal otherwise. Beside a refusal that it did not expect, its report names the sessions of the database twice:
// as the refused transaction read them (activityInRefusal), and right after the refusal (activityAfterRefusal).
func requireLimiting(t testing.TB, pool *Pool, when, want string) {
	t.Helper()
	requireLimitingThen(t, pool, when, want, nil)
}

// requireLimitingThen is requireLimiting. Where the check did not expect a refusal, afterRefusal runs in the refused
// transaction before the check reads the sessions.
func requireLimitingThen(t testing.TB, pool *Pool, when, want string, afterRefusal func()) {
	t.Helper()
	ctx := WithViewer(t.Context(), Viewer{Person: "carol", Open: true})
	expected := func(err error) bool {
		if want == "" {
			return err == nil
		}
		return errors.Is(err, ErrRowSecurityNotReady) && strings.Contains(err.Error(), want)
	}
	var inRefusal string
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		err := RequireRowSecurity(ctx, tx)
		if err != nil && !expected(err) {
			if afterRefusal != nil {
				afterRefusal()
			}
			inRefusal = activityInRefusal(ctx, tx)
		}
		return err
	})
	if expected(err) {
		return
	}
	sessions := ""
	if err != nil {
		if inRefusal != "" {
			sessions = "; " + inRefusal
		}
		sessions += "; " + activityAfterRefusal(t.Context(), pool)
	}
	if want == "" {
		t.Errorf("%s a write that limits a person is refused: %v, want it to go on%s", when, err, sessions)
		return
	}
	t.Errorf("%s a write that limits a person is answered %v, want a refusal that says %q%s", when, err, want, sessions)
}

// activityInRefusal names each other session of the database as the refused transaction tx read them. PostgreSQL keeps a
// transaction's one reading of the sessions until the transaction ends or calls pg_stat_clear_snapshot, which this read
// does not do. So where the refusal read the sessions, this is the list on which it decided, and it holds a session whose
// connection has ended since. It reads as the login, as RequireRowSecurity does: the role of a request may not read the
// transactions of other logins.
func activityInRefusal(ctx context.Context, tx pgx.Tx) string {
	var sessions string
	if err := AsOwner(ctx, tx, OwnerReadsAccess, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, sessionsSQL, "the sessions of the database in the refused transaction").Scan(&sessions)
	}); err != nil {
		return "the sessions of the database in the refused transaction cannot be read: " + err.Error()
	}
	return sessions
}

// activityAfterRefusal names each other session of pool's database as the system pool reads it right after a refusal
// that the test did not expect: its process, kind, login, application and client, when its connection, its transaction
// and its statement began, its state and its statement. The session that the refusal names may have ended by then. One
// whose connection began before the test came from outside it.
func activityAfterRefusal(ctx context.Context, pool *Pool) string {
	system := pool
	if pool.request != nil {
		system = pool.request.system
	}
	var sessions string
	if err := system.QueryRow(ctx, sessionsSQL, "the sessions of the database right after the refusal").Scan(&sessions); err != nil {
		return "the sessions of the database right after the refusal cannot be read: " + err.Error()
	}
	return sessions
}

// sessionsSQL names each other session of the database after the heading $1.
const sessionsSQL = `select $1::text || ': ' || coalesce(string_agg(format(
	'[process %s, %s, login %s, application %s, client %s, connection from %s, transaction from %s, statement from %s, %s: %s]',
	a.pid, a.backend_type, a.usename, a.application_name, a.client_addr, t.connection, t.transaction, t.statement, a.state,
	left(regexp_replace(a.query, '\s+', ' ', 'g'), 200)), ' ' order by a.pid), 'none')
from pg_stat_activity a
cross join lateral (select
	to_char(a.backend_start at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') as connection,
	to_char(a.xact_start at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') as transaction,
	to_char(a.query_start at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') as statement) t
where a.datname = current_database() and a.pid <> pg_backend_pid()`

// errorfRecorder keeps what a check reports through Errorf, so that a test can read the report of a check it makes fail.
type errorfRecorder struct {
	testing.TB
	reports []string
}

func (r *errorfRecorder) Helper() {}

func (r *errorfRecorder) Errorf(format string, args ...any) {
	r.reports = append(r.reports, fmt.Sprintf(format, args...))
}

// TestAnUnexpectedRefusalNamesTheSessionsOfTheDatabase: a transaction open from before the switch was seen refuses a
// write that the check expects to go on. The report names that session, with the start of its transaction, beside the
// refusal, and the refusal itself names the session alone. The control is the same check with nothing open, which
// reports nothing.
func TestAnUnexpectedRefusalNamesTheSessionsOfTheDatabase(t *testing.T) {
	t.Parallel()
	database, request := openSwitchStore(t)
	turnRowSecurityOnForTest(t, database)
	quiet := &errorfRecorder{TB: t}
	requireLimiting(quiet, request, "with nothing open", "")
	if len(quiet.reports) > 0 {
		t.Fatalf("with nothing open, the check reports %q, want nothing", quiet.reports)
	}
	open, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = open.Rollback(context.Background()) }()
	if _, err := open.Exec(t.Context(), `select 1`); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update row_security_switch set seen_at = clock_timestamp()`)
	named := fmt.Sprintf("process %d of", BackendPID(open))
	ctx := WithViewer(t.Context(), Viewer{Person: "carol", Open: true})
	refusal := pgx.BeginFunc(ctx, request, func(tx pgx.Tx) error { return RequireRowSecurity(ctx, tx) })
	if !errors.Is(refusal, ErrRowSecurityNotReady) || !strings.Contains(refusal.Error(), named) || strings.Contains(refusal.Error(), "the sessions of the database") {
		t.Fatalf("the write beside the open transaction is answered %v, want a refusal that names %q and no session list", refusal, named)
	}
	planted := &errorfRecorder{TB: t}
	requireLimiting(planted, request, "with a transaction open from before", "")
	report := strings.Join(planted.reports, "\n")
	session := fmt.Sprintf("[process %d, client backend, login ", BackendPID(open))
	_, after, found := strings.Cut(report, session)
	entry, _, _ := strings.Cut(after, "]")
	if len(planted.reports) != 1 || !strings.Contains(report, named) || !found || !strings.Contains(entry, "transaction from 20") {
		t.Errorf("the check beside the open transaction reports %q, want one report that holds the refusal of %q and the session %q with the start of its transaction", planted.reports, named, session)
	}
}

// TestTheRefusedTransactionNamesASessionThatEndedSince: the session in the way ends its connection after the refusal and
// before the check reads the sessions. The refused transaction still lists that session whole, with the start of its
// transaction: PostgreSQL keeps a transaction's one reading of the sessions until the transaction ends, and the refusal
// made that reading. The control is the list read right after the refusal, where the session is gone.
func TestTheRefusedTransactionNamesASessionThatEndedSince(t *testing.T) {
	t.Parallel()
	database, request := openSwitchStore(t)
	turnRowSecurityOnForTest(t, database)
	open, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = open.Rollback(context.Background()) }()
	if _, err := open.Exec(t.Context(), `select 1`); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update row_security_switch set seen_at = clock_timestamp()`)
	pid := int32(BackendPID(open))
	planted := &errorfRecorder{TB: t}
	requireLimitingThen(planted, request, "with a transaction open from before that ends after the refusal", "", func() {
		var ended bool
		if err := database.Pool.QueryRow(t.Context(), `select pg_terminate_backend($1, 10000)`, pid).Scan(&ended); err != nil || !ended {
			t.Fatalf("the connection in the way did not end: %t, %v", ended, err)
		}
		testwait.Eventually(t, "the session in the way to leave pg_stat_activity", func() bool {
			var gone bool
			err := database.Pool.QueryRow(t.Context(), `select not exists (select from pg_stat_activity where pid = $1)`, pid).Scan(&gone)
			return err == nil && gone
		})
	})
	report := strings.Join(planted.reports, "\n")
	session := fmt.Sprintf("[process %d, client backend, login ", pid)
	inRefusal, afterRefusal, split := strings.Cut(report, "the sessions of the database right after the refusal")
	_, entry, found := strings.Cut(inRefusal, session)
	entry, _, _ = strings.Cut(entry, "]")
	if len(planted.reports) != 1 || !split || !found || !strings.Contains(entry, "transaction from 20") || strings.Contains(afterRefusal, session) {
		t.Errorf("the check whose session in the way ended after the refusal reports %q, want the session %q with the start of its transaction in the list of the refused transaction, and not in the list right after the refusal", planted.reports, session)
	}
}

func openSwitchStore(t *testing.T) (database *Store, request *Pool) {
	t.Helper()
	database = openTestStore(t)
	request, err := openRequestPoolAtItsShare(t.Context(), database.Pool)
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
			if _, err := request.Exec(ctx, statement); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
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
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	unchecked, err := KeyTablesWithoutRule(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	checks := "the database has no validated checks of the stored keys of " + strings.Join(slices.Sorted(slices.Values(append(unchecked, KeyCountTables()...))), ", ")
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
		since, missing, err := database.TurnRowSecurityOn(t.Context(), "asked")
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
	if since, gaps, err = database.rowSecurityGaps(t.Context(), nil); err != nil || since == nil || !since.Equal(on) || len(gaps) > 0 {
		t.Errorf("the state while it is on and no condition is open is since %v, %q (%v); want since %v and nothing open", since, gaps, err, on)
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
	since, missing, err := database.TurnRowSecurityOn(t.Context(), "asked")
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
		untrackedNamed := fmt.Sprintf("process %d of", BackendPID(untracked))
		changeRow(t, database, `update row_security_switch set seen_at = clock_timestamp()`)
		requireLimiting(t, request, "while a transaction is open "+untrackedBy.name, untrackedNamed)
		var opened time.Time
		if err := database.Pool.QueryRow(t.Context(), `select backend_start from pg_stat_activity where pid = $1`, BackendPID(untracked)).Scan(&opened); err != nil {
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
		requireLimiting(t, request, "while it is on (before the "+string(level.isolation)+" write)", "")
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
			changeRow(t, database, limit)
			before := switchTimes(t, database)
			if limited, err := database.TurnRowSecurityOff(t.Context()); err != nil || !slices.Equal(limited, []string{"the person dave@example.com is limited"}) {
				t.Errorf("turning it off names %q (%v), want dave@example.com alone", limited, err)
			}
			if after := switchTimes(t, database); after != before {
				t.Errorf("the refusal left the switch %q, want %q as before", after, before)
			}
			changeRow(t, database, `update people set member_kind = 'full'`)
			if limited, err := database.TurnRowSecurityOff(t.Context()); err != nil || len(limited) > 0 {
				t.Errorf("turning it off once nobody is limited names %q (%v), want nobody", limited, err)
			}
			requireSwitch(t, database, "after it was turned off", "off")
		})
	}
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

func connectAsNewLogin(t *testing.T, database *Store, prefix string) (login string, conn *pgx.Conn) {
	t.Helper()
	login, password := prefix+randomDatabaseSuffix(t), randomDatabaseSuffix(t)
	changeRow(t, database, `create role `+login+` login nosuperuser password '`+password+`'`)
	t.Cleanup(func() { dropRoleAfterTestDatabase(t, database, login) })
	config, err := pgx.ParseConfig(database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	config.User, config.Password = login, password
	if conn, err = pgx.ConnectConfig(t.Context(), config); err != nil {
		t.Fatalf("connect as %s: %v", login, err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return login, conn
}

// TestALoginIsToldWhichRolesOfRequestsItMayNotTake: with the right to take both of them it is told of none.
func TestALoginIsToldWhichRolesOfRequestsItMayNotTake(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	login, conn := connectAsNewLogin(t, database, "no_request_role_")
	for _, row := range []struct {
		given   string
		refused []string
	}{
		{"", []string{RequestRole, OpenRole}},
		{RequestRole, []string{OpenRole}},
		{OpenRole, nil},
	} {
		if row.given != "" {
			changeRow(t, database, `grant `+row.given+` to `+login+` with set true, inherit false`)
		}
		unusable, err := requestRolesUnusable(t.Context(), conn)
		if err != nil {
			t.Fatal(err)
		}
		if len(unusable) != len(row.refused) {
			t.Errorf("once given %q, %s is told %q, want one sentence for each of %q", row.given, login, unusable, row.refused)
			continue
		}
		for index, role := range row.refused {
			if want := "may not work as the role " + role + ","; !strings.Contains(unusable[index], want) {
				t.Errorf("once given %q, %s is told %q, want %q in it", row.given, login, unusable[index], want)
			}
		}
	}
}

// TestRowSecurityStaysOffWhileARoleOfRequestsCannotHoldThem: while the switch is off, a server that gets this refusal of its
// request store works as the tables' owner, so the switch waits for the repair. The control is the same call once the role
// owns nothing.
func TestRowSecurityStaysOffWhileARoleOfRequestsCannotHoldThem(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	conditions := []rowSecurityCondition{requestRolesUnusable}
	const want = "owns 1 relations of schema public"
	changeRow(t, database, `create table public.owned_by_requests (id int)`)
	changeRow(t, database, `alter table public.owned_by_requests owner to `+RequestRole)
	if _, err := OpenRequestStore(t.Context(), database); !errors.Is(err, ErrRequestRolesUnusable) || !strings.Contains(err.Error(), want) {
		t.Errorf("open the request store where %s owns a table: %v, want ErrRequestRolesUnusable that says %q", RequestRole, err, want)
	}
	since, missing, err := database.turnRowSecurityOn(t.Context(), conditions)
	if err != nil || !since.IsZero() || len(missing) != 1 || !strings.Contains(missing[0], want) {
		t.Errorf("turning row security on where %s owns a table = since %v, lacking %q (%v); want no time, and one sentence that says %q", RequestRole, since, missing, err, want)
	}
	requireSwitch(t, database, "while the role of requests owns a table", "off")

	changeRow(t, database, `drop table public.owned_by_requests`)
	if since, missing, err := database.turnRowSecurityOn(t.Context(), conditions); err != nil || since.IsZero() || len(missing) > 0 {
		t.Errorf("turning row security on where %s owns nothing = since %v, lacking %q (%v); want a time and nothing missing", RequestRole, since, missing, err)
	}
	requireSwitch(t, database, "once the role of requests owns nothing", "on")
}

// TestNobodyIsLimitedWhileARequestOfTheOpenRoleIsOpenFromBeforeTheSwitch: the login may take OpenRole and nothing else.
// The write takes OpenRole out of RequestRole in its own transaction, so the login counts by OpenRole alone and no other
// test on the server sees the change. The control is the same write once the request has ended.
func TestNobodyIsLimitedWhileARequestOfTheOpenRoleIsOpenFromBeforeTheSwitch(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	login, conn := connectAsNewLogin(t, database, "open_role_")
	changeRow(t, database, `grant `+OpenRole+` to `+login+` with set true, inherit false`)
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

// TestTurningOnAsksForTheBuildLast: a server of another build holds the switch back only where everything else holds and row
// security is off. It starts while the command waits for the lock of the switch.
func TestTurningOnAsksForTheBuildLast(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const other = "00000000-0000-4000-8000-0000000000b2"
	build := []rowSecurityCondition{oneBuildRuns("asked")}
	serve := func(commit string) {
		t.Helper()
		changeRow(t, database, `delete from server_process_session_recording`)
		changeRow(t, database, `delete from server_processes`)
		changeRow(t, database, `insert into server_processes (instance, commit, signing_keys, owner_lock_protocol) values ($1, $2, '{fingerprint}', $3)`, other, commit, OwnerLockProtocol)
		changeRow(t, database, `insert into server_process_session_recording (instance, session_recording) values ($1, 1)`, other)
	}
	type answer struct {
		since   time.Time
		missing []string
		err     error
	}
	stays := func(when string, got answer, want string) {
		t.Helper()
		if got.err != nil || !got.since.IsZero() || len(got.missing) != 1 || !strings.Contains(got.missing[0], want) {
			t.Errorf("%s turning row security on is answered %+v, want only %q", when, got, want)
		}
		requireSwitch(t, database, when, "off")
	}
	turnOn := func(stages ...[]rowSecurityCondition) (got answer) {
		got.since, got.missing, got.err = database.turnRowSecurityOn(t.Context(), stages...)
		return got
	}

	stays("without a server", turnOn(nil, build), "names no server")
	serve("another")
	stays("where a check is missing too", turnOn([]rowSecurityCondition{keyChecksMissing}, build), "no validated checks")
	stays("beside another build", turnOn(nil, build), "the server "+other+" runs commit another")

	serve("asked")
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `select from row_security_switch for update`); err != nil {
		t.Fatal(err)
	}
	one, pid := singleConnection(t, database)
	answered := make(chan answer, 1)
	go func() {
		since, missing, err := one.turnRowSecurityOn(t.Context(), nil, build)
		answered <- answer{since, missing, err}
	}()
	if got, early := awaitBlockedBy(t, database, BackendPID(holder), pid, answered); early {
		t.Fatalf("the command did not wait for the lock of the switch, and was answered %+v", got)
	}
	serve("another")
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	stays("beside a server that started during the wait", testwait.Receive(t, "turning row security on behind the lock", answered), "runs commit another")

	changeRow(t, database, `update row_security_switch set turned_on_at = now() - interval '1 hour'`)
	if got := turnOn([]rowSecurityCondition{keyChecksMissing}, build); got.err != nil || got.since.IsZero() || len(got.missing) > 0 {
		t.Errorf("finish a switch that is on already, beside another build: %+v, want it finished", got)
	}
	requireSwitch(t, database, "once it was finished", "on")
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
	if later, early := awaitBlockedBy(t, database, BackendPID(first), pid, answered); early {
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
		if answer, early := awaitBlockedBy(t, database, BackendPID(holder), pid, answered); early {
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
