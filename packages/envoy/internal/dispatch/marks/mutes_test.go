package marks

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAThreadIsMutedAndSnoozedAtOnce(t *testing.T) {
	t.Parallel()
	database := openQuestions(t)
	exec := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%v\n%s", err, statement)
		}
	}
	snooze := func(login string) {
		t.Helper()
		inProject(t, database, func(tx pgx.Tx, lock store.OwnerLock) error {
			_, _, err := Snooze(t.Context(), tx, lock, "CORE", login, onIssue, store.IssueOwner("CORE-1"), firstSnooze)
			return err
		})
	}
	inTransaction := func(write func(pgx.Tx) error) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), database.Pool, write); err != nil {
			t.Fatal(err)
		}
	}
	mute := func(login string, want ...string) {
		t.Helper()
		version, _ := rowOf(t, database, login, onIssue)["version"].(float64)
		inTransaction(func(tx pgx.Tx) error {
			moved, err := MuteThreads(t.Context(), tx, login, "true", []SeenThread{{Thread{onIssue, "CORE"}, int64(version)}})
			if !slices.Equal(moved, want) {
				t.Errorf("a mute of %s moved rows of the projects %q, want %q", login, moved, want)
			}
			return err
		})
	}
	dismissed := rowOf(t, database, "bob", onIssue)["dismissed_at"]
	if dismissed == nil {
		t.Fatal("bob's row is not dismissed before the first mute")
	}
	want := func(step string, muted, snoozed bool, dismissed any) {
		t.Helper()
		row := rowOf(t, database, "bob", onIssue)
		if row == nil || row["muted"] != muted || (row["snoozed_until"] != nil) != snoozed || row["dismissed_at"] != dismissed || row["unread"] != false {
			t.Errorf("after %s bob's row is %v, want muted %t, snoozed %t, dismissed at %v and read", step, row, muted, snoozed, dismissed)
		}
	}

	snooze("bob")
	mute("bob", "CORE")
	want("a mute of a snoozed thread", true, true, dismissed)
	exec(`insert into comments (issue_key, ask_id, author, body) values ('CORE-1', '` + onIssue + `', '{"kind":"session","id":"s1"}', 'Still yours.')`)
	want("a reply", true, true, dismissed)
	unsnooze(t, database, "bob", onIssue)
	want("the end of the snooze", true, false, dismissed)
	snooze("bob")
	want("a snooze of a muted thread", true, true, dismissed)
	exec(`delete from user_ask_snooze where login = 'bob'`)
	want("the end of the snooze by an older build", true, false, dismissed)
	snooze("bob")
	for _, ends := range []bool{true, false} {
		inTransaction(func(tx pgx.Tx) error {
			ended, err := UnmuteThread(t.Context(), tx, "bob", onIssue, "CORE")
			if ended != ends {
				t.Errorf("the end of bob's mute answered %t, want %t", ended, ends)
			}
			return err
		})
		want("the end of the mute", false, true, dismissed)
	}
	mute("bob", "CORE")
	inTransaction(func(tx pgx.Tx) error {
		_, err := RestoreThreads(t.Context(), tx, "bob", nil, []Thread{{onIssue, "CORE"}})
		return err
	})
	want("the way back to the Inbox", false, true, nil)

	snooze("carol")
	alone := rowOf(t, database, "carol", onIssue)
	mute("carol")
	requireRow(t, "a mute of a row that holds a snooze alone", rowOf(t, database, "carol", onIssue), alone)
}
