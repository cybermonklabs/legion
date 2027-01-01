package store

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openWithAReader(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	turnRowSecurityOnForTest(t, database)
	setSessionHistory(t, database, "-infinity")
	changeRow(t, database, `insert into people (email, member_kind) values ('carol', 'full')`)
	changeRow(t, database, `insert into agent_sessions (id, person) values ('shared', 'carol')`)
	wantStoredText(t, database, `select parties::text from agent_sessions where id = $1`, "shared", "{person:carol}")
	return database
}

func turnOffForTest(t *testing.T, database *Store) {
	t.Helper()
	if limited, err := database.TurnRowSecurityOff(t.Context()); err != nil || len(limited) != 0 {
		t.Fatalf("turn row security off = %q, %v", limited, err)
	}
}

func fillAsTheJob(ctx context.Context, database *Store) error {
	return database.FillKeysInBackground(ctx, discardLog, clock.Real(), func(float64, int64, time.Duration, int64) time.Duration { return 0 })
}

func fillsWithoutStoredReaders(t *testing.T) []keyFill {
	t.Helper()
	const condition = " or t.parties <> '{}'"
	rows := RowSecurityClasses.fillRows("agent_sessions")
	if strings.Count(rows, condition) != 1 {
		t.Fatalf("the rows that the step takes do not hold %q once: %s", condition, rows)
	}
	statement, err := RowSecurityClasses.keyStatementAnswering("agent_sessions", strings.Replace(rows, condition, "", 1), false, "returning false as strayed",
		"(select count(*) from stale), (select count(*) from changed), (select count(*) from changed where strayed)")
	if err != nil {
		t.Fatal(err)
	}
	fills := rowSecurityKeyFills()
	fills[slices.IndexFunc(fills, func(fill keyFill) bool { return fill.progress == sessionReadersStep })].statement = statement
	return fills
}

// TestAStoredReaderIsGoneAfterRowSecurityWentOffAndTheStepHasEnded: carol alone used the session, and bob was tied to it
// while row security was off. Until the step has ended, nobody turns row security on or limits carol, also where the watch
// of the fill has ended. The control's step passes over a session that has its keys, and carol still reads it.
func TestAStoredReaderIsGoneAfterRowSecurityWentOffAndTheStepHasEnded(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		fills func(*testing.T) []keyFill
		reads bool
	}{
		{"the step", func(*testing.T) []keyFill { return rowSecurityKeyFills() }, false},
		{"control: without its condition on stored readers", fillsWithoutStoredReaders, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := openWithAReader(t)
			carolReads := func(when string, want bool) {
				t.Helper()
				var session bool
				var logins []string
				if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
					if err := SetViewer(t.Context(), tx, Viewer{Person: "carol"}); err != nil {
						return err
					}
					if _, err := tx.Exec(t.Context(), `set local role `+RequestRole); err != nil {
						return err
					}
					return tx.QueryRow(t.Context(), `select exists (select from agent_sessions where id = 'shared'),
						array(select login from session_owners where session_id = 'shared')`).Scan(&session, &logins)
				}); err != nil {
					t.Fatal(err)
				}
				if session != want || slices.Contains(logins, "bob") != want {
					t.Errorf("%s a limited carol reads the session's row: %t, and the logins %q; want both to show: %t", when, session, logins, want)
				}
			}
			turnsOn := func(when string, want bool) {
				t.Helper()
				_, missing, err := database.turnRowSecurityOn(t.Context(), []rowSecurityCondition{keyFillsLeft, sessionReadersLeft})
				if err != nil || (len(missing) == 0) != want {
					t.Errorf("%s turning row security on lacks %q (%v), want it to go on: %t", when, missing, err, want)
				}
				requireSwitch(t, database, when, map[bool]string{true: "on", false: "off"}[want])
			}
			limits := func(when string, want bool) {
				t.Helper()
				err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error { return RequireRowSecurity(t.Context(), tx) })
				if (err == nil) != want || err != nil && !errors.Is(err, ErrRowSecurityNotReady) {
					t.Errorf("%s a write that limits a person is answered %v, want it to go on: %t", when, err, want)
				}
			}
			limits("before row security went off", true)

			turnOffForTest(t, database)
			changeRow(t, database, `insert into session_owners (session_id, login) values ('shared', 'bob')`)
			turnsOn("while the step is open", false)
			changeRow(t, database, `update key_fill_control set watched_until = now() - interval '1 second'`)
			if err := fillAsTheJob(t.Context(), database); !errors.Is(err, ErrKeyFillUnwatched) {
				t.Errorf("the fill whose watch has ended is answered %v, want %v", err, ErrKeyFillUnwatched)
			}
			turnsOn("once the watch has ended", false)
			turnRowSecurityOnForTest(t, database)
			setSessionHistory(t, database, time.Now().UTC().Format(time.RFC3339Nano))
			limits("while row security is on beside the open step", false)
			carolReads("before the step", true)

			changeRow(t, database, `update key_fill_control set watched_until = null`)
			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, row.fills(t)); err != nil {
				t.Fatal(err)
			}
			limits("once the step has ended", true)
			carolReads("once the step has ended", row.reads)
			turnOffByRow := `update row_security_switch set turned_on_at = null, seen_at = null`
			changeRow(t, database, turnOffByRow)
			turnsOn("once the step has ended", true)
		})
	}
}

// TestTurningRowSecurityOffMissesNoSessionThatIsBeingWritten: turning it off waits for each transaction that still works
// with the old readers, so the step that it begins again sees what that one leaves.
func TestTurningRowSecurityOffMissesNoSessionThatIsBeingWritten(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		before, after func(*testing.T, pgx.Tx)
	}{
		{"a batch of the step that has found nothing to fill", func(t *testing.T, tx pgx.Tx) {
			guard := RowSecurityClasses.guardKeyFill("agent_sessions", true)
			if err := guard.begin(t.Context(), tx); err != nil {
				t.Fatal(err)
			}
			statement, err := RowSecurityClasses.batchStatement("agent_sessions")
			if err != nil {
				t.Fatal(err)
			}
			var stale, changed, strayed int64
			if _, err := tx.Exec(t.Context(), `select from key_fills where table_name = $1 for update`, sessionReadersStep); err != nil {
				t.Fatal(err)
			}
			if err := tx.QueryRow(t.Context(), statement, firstRowPlace, pastRowPlaces).Scan(&stale, &changed, &strayed); err != nil || stale != 0 {
				t.Fatalf("the batch before row security goes off finds %d rows to fill (%v), want none", stale, err)
			}
		}, func(t *testing.T, tx pgx.Tx) {
			if _, err := tx.Exec(t.Context(), `update key_fills set next_block = 0, stale = 0, done_at = now() where table_name = $1`, sessionReadersStep); err != nil {
				t.Fatal(err)
			}
		}},
		{"the first use of a session", func(t *testing.T, tx pgx.Tx) {
			var parties []string
			if err := tx.QueryRow(t.Context(), `insert into agent_sessions (id, person) values ('late', 'carol') returning parties`).Scan(&parties); err != nil || !slices.Equal(parties, []string{"person:carol"}) {
				t.Fatalf("the session that is being written stores the readers %q (%v), want carol", parties, err)
			}
		}, func(*testing.T, pgx.Tx) {}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := openWithAReader(t)
			changeRow(t, database, `update key_fills set done_at = null where table_name = $1`, sessionReadersStep)
			writer := holdTransaction(t, database)
			row.before(t, writer)
			off := answerBehind(t, database, writer, func(one *Store) error {
				limited, err := one.TurnRowSecurityOff(t.Context())
				if err == nil && len(limited) != 0 {
					return errors.New("somebody is limited")
				}
				return err
			})
			row.after(t, writer)
			if err := writer.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "turning row security off", off); err != nil {
				t.Fatalf("turn row security off behind the write: %v", err)
			}
			if err := fillAsTheJob(t.Context(), database); err != nil {
				t.Fatal(err)
			}
			contentWant(t, database, `select coalesce(string_agg(id || ' ' || parties::text, ', ' order by id), 'none') from agent_sessions where parties <> '{}'`, "none")
		})
	}
}

// TestWhatHoldsTheStepOfTheReadersIsNamedWithTheStatementThatStartsIt runs the statement as it is named. The control is a
// fill that nothing holds, which needs none.
func TestWhatHoldsTheStepOfTheReadersIsNamedWithTheStatementThatStartsIt(t *testing.T) {
	t.Parallel()
	named := regexp.MustCompile("`(update key_fill_control set [^`]+)`")
	for _, row := range []struct {
		name, change  string
		runs, stopped bool
	}{
		{name: "control: nothing", change: `update key_fill_control set watched_until = now() + interval '1 hour'`, runs: true},
		{name: "an ended watch", change: `update key_fill_control set watched_until = now() - interval '1 second'`},
		{name: "a pause", change: `update key_fill_control set paused = true`},
		{name: "a pause and an ended watch", change: `update key_fill_control set paused = true, watched_until = now() - interval '1 second'`},
		{name: "a stop", change: `update key_fill_control set paused = true, stopped_because = 'broken'`, stopped: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := openWithAReader(t)
			reason := func() string {
				t.Helper()
				left, err := database.SessionReadersLeft(t.Context())
				if err != nil || len(left) != 1 {
					t.Fatalf("the open step gives the reasons %q (%v), want one", left, err)
				}
				return left[0]
			}
			if left, err := database.SessionReadersLeft(t.Context()); err != nil || len(left) != 0 {
				t.Errorf("before row security went off the readers are left as %q (%v), want nothing left", left, err)
			}
			turnOffForTest(t, database)
			changeRow(t, database, row.change)
			if row.stopped {
				if said := reason(); named.MatchString(said) || !strings.Contains(said, "clear-stop") {
					t.Errorf("a stopped fill is named as %q, want the command that clears the stop and no statement, which the table would refuse", said)
				}
				if err := database.ClearKeyFillStop(t.Context(), "broken", "repaired"); err != nil {
					t.Fatal(err)
				}
			}
			statement := named.FindStringSubmatch(reason())
			if (statement == nil) != row.runs {
				t.Fatalf("the reason is %q, want a statement in it: %t", reason(), !row.runs)
			}
			if !row.runs {
				if err := fillAsTheJob(t.Context(), database); !errors.Is(err, ErrKeyFillPaused) {
					t.Errorf("before the statement the fill is answered %v, want %v", err, ErrKeyFillPaused)
				}
				changeRow(t, database, statement[1])
			}
			if err := fillAsTheJob(t.Context(), database); err != nil {
				t.Errorf("the fill after %q: %v", statement, err)
			}
			if left, err := database.SessionReadersLeft(t.Context()); err != nil || len(left) != 0 {
				t.Errorf("after the step the readers are left as %q (%v), want nothing left", left, err)
			}
		})
	}
}
