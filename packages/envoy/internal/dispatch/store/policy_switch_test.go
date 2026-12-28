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

func switchTimes(t *testing.T, database *Store) (held string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select format('on at %s, seen at %s', turned_on_at, seen_at) from row_security_switch`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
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
	unchecked, err := keyChecksMissing(t.Context(), database.Pool)
	if err != nil || len(unchecked) != 1 {
		t.Fatalf("a database without checks of the stored keys lacks %q (%v), want one line", unchecked, err)
	}
	checks := unchecked[0]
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
		if slices.Sort(missing); err != nil || !since.IsZero() || !slices.Equal(missing, slices.Sorted(slices.Values(row.want))) {
			t.Errorf("after %s turning row security on = since %v, lacking %q (%v); want no time, and %q", row.change, since, missing, err, row.want)
		}
		if got, want := switchTimes(t, database), "on at , seen at "; got != want {
			t.Errorf("after %s and the refusal the switch holds %q, want %q", row.change, got, want)
		}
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

// TestRowSecurityStaysOffWhileAStoredKeyHasNoValidatedCheck gives each table that lacks its check a validated one, and
// then takes away the check, or its validation, of one table at a time.
func TestRowSecurityStaysOffWhileAStoredKeyHasNoValidatedCheck(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if err := database.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	exec := func(tx pgx.Tx, statement string) {
		t.Helper()
		if _, err := tx.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const lacks = "the database has no validated checks of the stored keys of "
	requireMissing := func(when string, tx pgx.Tx, want ...string) {
		t.Helper()
		if missing, err := keyChecksMissing(t.Context(), tx); err != nil || !slices.Equal(missing, want) {
			t.Errorf("%s turning row security on lacks %q (%v), want %q", when, missing, err, want)
		}
	}

	missing, err := keyChecksMissing(t.Context(), tx)
	if err != nil || len(missing) != 1 {
		t.Fatalf("without a check turning row security on lacks %q (%v), want one line", missing, err)
	}
	unchecked := strings.Split(strings.TrimPrefix(missing[0], lacks), ", ")
	for _, name := range []string{"comments", "search_records", "search_opened_hits"} {
		if !slices.Contains(unchecked, name) {
			t.Errorf("a new database names %v without a check, want %s among them", unchecked, name)
		}
	}
	added := map[string]string{}
	for _, name := range unchecked {
		_, complete, found := RowSecurityKeyCheck(RowSecurityClasses, name)
		if !found {
			complete = rowSecurityMetadataOf(t, name).Complete
		}
		added[name] = `alter table public.` + name + ` add constraint ` + name + rowSecurityKeyCheckSuffix + ` check (` + complete + `)`
		exec(tx, added[name])
	}
	requireMissing("with a validated check on each table", tx)
	for _, name := range unchecked {
		one, err := tx.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		exec(one, `alter table public.`+name+` drop constraint `+name+rowSecurityKeyCheckSuffix)
		requireMissing("without the check of "+name, one, lacks+name)
		exec(one, added[name]+` not valid`)
		requireMissing("with a check of "+name+" that is not validated", one, lacks+name)
		if err := one.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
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
			before := switchTimes(t, database)
			if hidden, err := database.TurnRowSecurityOff(t.Context()); err != nil || !slices.Equal(hidden, []string{row.want}) {
				t.Errorf("turning it off names %q (%v), want %q", hidden, err, row.want)
			}
			if after := switchTimes(t, database); after != before {
				t.Errorf("the refusal left the switch %q, want %q as before", after, before)
			}
			changeRow(t, database, row.show)
			if hidden, err := database.TurnRowSecurityOff(t.Context()); err != nil || len(hidden) > 0 {
				t.Errorf("turning it off once nothing is hidden names %q (%v), want nothing", hidden, err)
			}
			requireSwitch(t, database, "after it was turned off", "off")
		})
	}
}

// TestNothingIsHiddenWhileARequestOfTheOpenRoleIsOpenFromBeforeTheSwitch: the login may take OpenRole and nothing else.
// The write takes OpenRole out of RequestRole in its own transaction, so the login counts by OpenRole alone and no other
// test on the server sees the change. The control is the same write once the request has ended.
func TestNothingIsHiddenWhileARequestOfTheOpenRoleIsOpenFromBeforeTheSwitch(t *testing.T) {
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
	hide := func() error {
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
	if err := hide(); !errors.Is(err, ErrRowSecurityNotReady) || !strings.Contains(err.Error(), named) {
		t.Errorf("a write that hides rows beside the older request is answered %v, want a refusal that names %q", err, named)
	}
	if err := request.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := hide(); err != nil {
		t.Errorf("once the older request has ended a write that hides rows is refused: %v, want it to go on", err)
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

// TestTurningOffAndAWriteThatHidesRowsPassEachOther: the later of the two waits for the earlier, and then sees what it
// wrote.
func TestTurningOffAndAWriteThatHidesRowsPassEachOther(t *testing.T) {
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
	const makePrivate = `update projects set visibility = 'private' where key = 'ALPHA'`
	// behind calls call on one connection of its own, and returns once that waits for holder.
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
		hidden, err := one.TurnRowSecurityOff(t.Context())
		return fmt.Sprintf("%q, %v", hidden, err)
	}
	requireOffRefused := func(t *testing.T, database *Store, write pgx.Tx, off <-chan string) {
		t.Helper()
		if err := write.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got, want := testwait.Receive(t, "turning row security off", off), `["the project ALPHA is private"], <nil>`; got != want {
			t.Errorf("turning it off behind the write is answered %s, want %s", got, want)
		}
		requireSwitch(t, database, "after the write", "on")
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
		off := behind(t, database, write, turnOff)
		exec(t, write, makePrivate)
		requireOffRefused(t, database, write, off)
	})

	t.Run("the write is first and went past a limiting", func(t *testing.T) {
		t.Parallel()
		database := openTestStore(t)
		plant(t, database, "projects", map[string]any{"key": "ALPHA"})
		turnRowSecurityOnForTest(t, database)
		if err := LockRestriction(t.Context(), hold(t, database)); err != nil {
			t.Fatal(err)
		}
		write := hold(t, database)
		exec(t, write, `select from row_security_switch for share`)
		exec(t, write, makePrivate)
		requireOffRefused(t, database, write, behind(t, database, write, turnOff))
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
		if got, want := testwait.Receive(t, "the write that hides rows", write), ErrRowSecurityNotReady.Error()+": row security is off"; got != want {
			t.Errorf("the write behind turning it off is answered %q, want %q", got, want)
		}
	})
}
