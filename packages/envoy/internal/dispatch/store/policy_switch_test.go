package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// turnRowSecurityOnForTest turns row security on whether or not its conditions hold, as storetest.TurnRowSecurityOn
// does for the packages that can import it.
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

// requireHiding asks what a write that hides rows asks, in a transaction of its own. An empty want lets it go on.
func requireHiding(t *testing.T, pool *Pool, when, want string) {
	t.Helper()
	ctx := WithViewer(t.Context(), Viewer{Person: "carol", Open: true})
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return RequireRowSecurity(ctx, tx) })
	if want == "" {
		if err != nil {
			t.Errorf("%s a write that hides rows is refused: %v, want it to go on", when, err)
		}
		return
	}
	if !errors.Is(err, ErrRowSecurityNotReady) || !strings.Contains(err.Error(), want) {
		t.Errorf("%s a write that hides rows is answered %v, want a refusal that says %q", when, err, want)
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
	_, request := openSwitchStore(t)
	ctx := WithViewer(t.Context(), Viewer{Person: "dave", Open: true})
	for _, statement := range []string{
		`select turned_on_at from public.row_security_switch`,
		`insert into public.row_security_switch default values`,
		`update public.row_security_switch set turned_on_at = null, seen_at = null`,
		`delete from public.row_security_switch`,
	} {
		if _, err := request.Exec(ctx, statement); !ReadSQLState(err).Is("42501") {
			t.Errorf("%s in a request: %v, want SQLSTATE 42501", statement, err)
		}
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
		_, missing, err := database.TurnRowSecurityOn(t.Context())
		if slices.Sort(missing); err != nil || !slices.Equal(missing, slices.Sorted(slices.Values(row.want))) {
			t.Errorf("after %s turning row security on lacks %q (%v), want %q", row.change, missing, err, row.want)
		}
		requireSwitch(t, database, "after "+row.change, "off")
	}
	requireHiding(t, request, "while it is off", "row security is off")
	since, gaps, err := database.RowSecurityGaps(t.Context())
	if err != nil || since != nil || !slices.Contains(gaps, checks) || !slices.Contains(gaps, "row security is off") {
		t.Errorf("the state while it is off is since %v, %q (%v); want no time, and both that it is off and what turning it on lacks", since, gaps, err)
	}

	on, missing, err := database.turnRowSecurityOn(t.Context(), nil)
	if err != nil || len(missing) > 0 || on.IsZero() {
		t.Fatalf("turn row security on where nothing is missing = %v, %q, %v", on, missing, err)
	}
	requireSwitch(t, database, "once it was turned on", "on")
	requireHiding(t, request, "once it was turned on", "")
	young, record := "row security has been on for less than 24 hours", "the record of who used each session has no start, which the first limited person needs"
	for _, step := range []struct {
		change string
		want   []string
	}{
		{`delete from session_history_complete`, []string{young, record}},
		{`insert into session_history_complete (complete_from) values (now())`, []string{young}},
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
	requireHiding(t, request, "while the second transaction is missing", "not finished")
	since, missing, err := database.TurnRowSecurityOn(t.Context())
	if err != nil || len(missing) > 0 || !since.Equal(first) {
		t.Errorf("turn it on again = since %v, %q, %v; want since %v", since, missing, err, first)
	}
	requireSwitch(t, database, "after the second call", "on")
	requireHiding(t, request, "after the second call", "")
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
	if hidden, err := database.TurnRowSecurityOff(t.Context()); err != nil || len(hidden) > 0 {
		t.Fatalf("turn it off = %q, %v", hidden, err)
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
	requireHiding(t, request, "after the late second step", "not finished")
	if err := database.noteRowSecuritySeen(t.Context(), stands); err != nil {
		t.Errorf("the second step of the turning on that stands: %v", err)
	}
	requireSwitch(t, database, "after its own second step", "on")
}

// TestNothingIsHiddenWhileATransactionFromBeforeTheSwitchIsOpen: each case has as its control the same write with a
// transaction open that began after the switch.
func TestNothingIsHiddenWhileATransactionFromBeforeTheSwitchIsOpen(t *testing.T) {
	t.Parallel()
	database, request := openSwitchStore(t)
	var superuser bool
	if err := database.Pool.QueryRow(t.Context(), `select rolsuper from pg_roles where rolname = session_user`).Scan(&superuser); err != nil {
		t.Fatal(err)
	}
	if superuser {
		t.Fatal("the test's login is a superuser, which reads the start of every transaction: run the test with the server's kind of login")
	}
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
	requireHiding(t, request, "while an older transaction that only read is open", olderNamed)
	if _, gaps, err := database.RowSecurityGaps(t.Context()); err != nil || !strings.Contains(strings.Join(gaps, "; "), olderNamed) || strings.Contains(strings.Join(gaps, "; "), newerNamed) {
		t.Errorf("the state while an older transaction is open lacks %q (%v), want that transaction named and not the newer one", gaps, err)
	}
	if err := RequireRowSecurity(t.Context(), older); !errors.Is(err, ErrRowSecurityNotReady) || !strings.Contains(err.Error(), olderNamed) {
		t.Errorf("a write that hides rows in the older transaction itself is answered %v, want a refusal that names it", err)
	}
	if err := older.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireHiding(t, request, "once the older transaction has ended", "")

	begun := `(select xact_start from pg_stat_activity where format('process %s of', pid) = $1)`
	changeRow(t, database, `update row_security_switch set seen_at = `+begun, newerNamed)
	requireHiding(t, request, "while a transaction is open that began at the switch's very time", newerNamed)
	changeRow(t, database, `update row_security_switch set seen_at = `+begun+` - interval '1 microsecond'`, newerNamed)
	requireHiding(t, request, "while the transaction began a microsecond later", "")

	var asRequest []string
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		var seen time.Time
		if err := tx.QueryRow(t.Context(), `select seen_at from row_security_switch`).Scan(&seen); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `set local role `+RequestRole); err != nil {
			return err
		}
		return tx.QueryRow(t.Context(), transactionsFromBeforeSQL, seen).Scan(&asRequest)
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(asRequest, func(named string) bool {
		return strings.HasPrefix(named, newerNamed) && strings.HasSuffix(named, "whose start cannot be read")
	}) {
		t.Errorf("as %s, which may not read its start, the newer transaction is missing from %q: want it to count as older", RequestRole, asRequest)
	}
}

// TestNoWriteHidesRowsFromAFixedSnapshot: the transaction took its snapshot while row security was on, and it was turned
// off before the write. The control is the same write at read committed, which the switch itself refuses.
func TestNoWriteHidesRowsFromAFixedSnapshot(t *testing.T) {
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
		requireHiding(t, request, "while it is on", "")
		tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level.isolation})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `select from row_security_switch`); err != nil {
			t.Fatal(err)
		}
		if hidden, err := database.TurnRowSecurityOff(t.Context()); err != nil || len(hidden) > 0 {
			t.Fatalf("turn it off = %q, %v", hidden, err)
		}
		if err := RequireRowSecurity(t.Context(), tx); !errors.Is(err, ErrRowSecurityNotReady) || !strings.Contains(err.Error(), level.want) {
			t.Errorf("a write that hides rows at %s is answered %v, want a refusal that says %q", level.isolation, err, level.want)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// TestRowSecurityStaysOnWhileSomethingIsHidden: each case ends with the control, where nothing is hidden any more.
func TestRowSecurityStaysOnWhileSomethingIsHidden(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ hide, show, want string }{
		"a private project": {`update projects set visibility = 'private' where key = 'ALPHA'`,
			`update projects set visibility = 'public' where key = 'ALPHA'`, "the project ALPHA is private"},
		"a project being made private": {`insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('ALPHA', 1, 'preparing', 'carol', now())`,
			`insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('ALPHA', 2, 'cancelled', 'carol', now())`, "the project ALPHA is being made private"},
		"a limited person": {`insert into people (email, member_kind) values ('dave@example.com', 'restricted')`,
			`update people set member_kind = 'full'`, "the person dave@example.com is limited"},
		"a project of a visibility that nobody knows": {`alter table projects drop constraint projects_visibility_check; update projects set visibility = 'unlisted' where key = 'ALPHA'`,
			`update projects set visibility = 'public' where key = 'ALPHA'`, "the project ALPHA is private"},
		"a preparation in a state that nobody knows": {`alter table project_privacy_preparations drop constraint project_privacy_preparations_state_check;
			insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('ALPHA', 1, 'paused', 'carol', now())`,
			`insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('ALPHA', 2, 'cancelled', 'carol', now())`, "the project ALPHA is being made private"},
		"a person of a kind that nobody knows": {`alter table people drop constraint people_member_kind_check; insert into people (email, member_kind) values ('dave@example.com', 'guest')`,
			`update people set member_kind = 'full'`, "the person dave@example.com is limited"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			plant(t, database, "projects", map[string]any{"key": "ALPHA"})
			turnRowSecurityOnForTest(t, database)
			changeRow(t, database, row.hide)
			if hidden, err := database.TurnRowSecurityOff(t.Context()); err != nil || !slices.Equal(hidden, []string{row.want}) {
				t.Errorf("turning it off names %q (%v), want %q", hidden, err, row.want)
			}
			requireSwitch(t, database, "after the refusal", "on")
			changeRow(t, database, row.show)
			if hidden, err := database.TurnRowSecurityOff(t.Context()); err != nil || len(hidden) > 0 {
				t.Errorf("turning it off once nothing is hidden names %q (%v), want nothing", hidden, err)
			}
			requireSwitch(t, database, "after it was turned off", "off")
		})
	}
}

// TestTurningOffAndAWriteThatHidesRowsPassEachOther: the later of the two waits for the earlier, and then sees what it
// wrote.
func TestTurningOffAndAWriteThatHidesRowsPassEachOther(t *testing.T) {
	t.Parallel()
	awaitBehind := func(t *testing.T, holder pgx.Tx) {
		t.Helper()
		testwait.Until(t, "a transaction to wait for the held lock", func() (bool, bool) {
			var waits bool
			if err := holder.QueryRow(t.Context(), waitingBehind("pg_backend_pid()")+`select exists (select from waiting)`).Scan(&waits); err != nil {
				t.Fatalf("read the waiting transactions: %v", err)
			}
			return waits, waits
		})
	}
	hold := func(t *testing.T, database *Store) pgx.Tx {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}

	t.Run("the write is first", func(t *testing.T) {
		t.Parallel()
		database := openTestStore(t)
		plant(t, database, "projects", map[string]any{"key": "ALPHA"})
		turnRowSecurityOnForTest(t, database)
		write := hold(t, database)
		if err := RequireRowSecurity(t.Context(), write); err != nil {
			t.Fatal(err)
		}
		type answer struct {
			hidden []string
			err    error
		}
		answered := make(chan answer, 1)
		go func() {
			hidden, err := database.TurnRowSecurityOff(t.Context())
			answered <- answer{hidden, err}
		}()
		awaitBehind(t, write)
		if _, err := write.Exec(t.Context(), `update projects set visibility = 'private' where key = 'ALPHA'`); err != nil {
			t.Fatal(err)
		}
		if err := write.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		off := testwait.Receive(t, "turning row security off", answered)
		if off.err != nil || !slices.Equal(off.hidden, []string{"the project ALPHA is private"}) {
			t.Errorf("turning it off behind the write names %q (%v), want the project that the write hid", off.hidden, off.err)
		}
		requireSwitch(t, database, "after the write", "on")
	})

	t.Run("turning off is first", func(t *testing.T) {
		t.Parallel()
		database := openTestStore(t)
		turnRowSecurityOnForTest(t, database)
		off := hold(t, database)
		if err := LockRestriction(t.Context(), off); err != nil {
			t.Fatal(err)
		}
		answered := make(chan error, 1)
		go func() {
			answered <- pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error { return RequireRowSecurity(t.Context(), tx) })
		}()
		awaitBehind(t, off)
		if _, err := off.Exec(t.Context(), `update row_security_switch set turned_on_at = null, seen_at = null`); err != nil {
			t.Fatal(err)
		}
		if err := off.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the write that hides rows", answered); !errors.Is(err, ErrRowSecurityNotReady) || !strings.Contains(err.Error(), "row security is off") {
			t.Errorf("the write behind turning it off is answered %v, want a refusal because it is off", err)
		}
	})
}
