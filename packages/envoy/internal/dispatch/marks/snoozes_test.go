package marks

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

const (
	onIssue    = "a0000000-0000-4000-8000-000000000001"
	onDocument = "a0000000-0000-4000-8000-000000000002"
	document   = "d0000000-0000-4000-8000-000000000001"
)

var (
	firstSnooze = time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	laterSnooze = firstSnooze.Add(24 * time.Hour)
)

func openQuestions(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into artifacts (id, project_key, slug, name, kind, created_by) values ('` + document + `', 'CORE', 'paper', 'paper.md', 'doc', '{"kind":"user","id":"alice"}')`,
		`insert into asks (id, issue_key, author, question) values ('` + onIssue + `', 'CORE-1', '{"kind":"session","id":"s1"}', 'Which?')`,
		`insert into asks (id, artifact_id, author, question) values ('` + onDocument + `', '` + document + `', '{"kind":"session","id":"s1"}', 'Whose?')`,
		`insert into comments (issue_key, ask_id, author, body) values ('CORE-1', '` + onIssue + `', '{"kind":"user","id":"bob"}', 'Mine?')`,
		`insert into comments (issue_key, ask_id, author, body) values ('CORE-1', '` + onIssue + `', '{"kind":"session","id":"s1"}', 'Yours.')`,
		`update user_threads set dismissed_at = now() where login = 'bob'`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%v\n%s", err, statement)
		}
	}
	return database
}

func inProject(t *testing.T, database *store.Store, write func(pgx.Tx, store.OwnerLock) error) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		lock, err := store.HoldOwner(t.Context(), tx, store.ProjectOwner("CORE"))
		if err != nil {
			return err
		}
		return write(tx, lock)
	}); err != nil {
		t.Fatal(err)
	}
}

func rowOf(t *testing.T, database *store.Store, login, question string) map[string]any {
	t.Helper()
	for _, stored := range storetest.ThreadRowsOf(t, database, login) {
		var row map[string]any
		if err := json.Unmarshal([]byte(stored), &row); err != nil {
			t.Fatal(err)
		}
		if row["thread_id"] == question {
			return row
		}
	}
	return nil
}

func requireRow(t *testing.T, step string, got, want map[string]any) {
	t.Helper()
	gotText, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	wantText, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotText) != string(wantText) {
		t.Errorf("%s: the row is\n%s\nwant\n%s", step, gotText, wantText)
	}
}

func snoozedRow(row map[string]any, until time.Time) map[string]any {
	snoozed := maps.Clone(row)
	snoozed["snoozed_until"] = until.Format("2006-01-02T15:04:05-07:00")
	return snoozed
}

type snoozeCase struct {
	name, login, question string
	stands                store.Owner
	before, alone         map[string]any
}

func snoozeCases(t *testing.T, database *store.Store) []snoozeCase {
	t.Helper()
	part := rowOf(t, database, "bob", onIssue)
	if part == nil || part["dismissed_at"] == nil || part["last_reply_id"] == nil {
		t.Fatalf("bob's row before a snooze is %v, want a dismissed thread with a reply", part)
	}
	alone := func(login, question string) map[string]any {
		row := maps.Clone(part)
		for _, column := range []string{"read_through", "replied_at", "last_reply_id", "dismissed_at"} {
			row[column] = nil
		}
		row["login"], row["thread_id"], row["unread"], row["version"] = login, question, false, float64(0)
		return row
	}
	ofDocument := alone("bob", onDocument)
	ofDocument["issue_key"], ofDocument["artifact_id"] = nil, document
	return []snoozeCase{
		{"with a part", "bob", onIssue, store.IssueOwner("CORE-1"), part, part},
		{"without a part", "carol", onIssue, store.IssueOwner("CORE-1"), nil, alone("carol", onIssue)},
		{"on a document", "bob", onDocument, store.ArtifactOwner(document), nil, ofDocument},
	}
}

func TestSnooze(t *testing.T) {
	t.Parallel()
	database := openQuestions(t)
	for _, c := range snoozeCases(t, database) {
		for _, step := range []struct {
			name     string
			until    time.Time
			previous *time.Time
		}{{"the first snooze", firstSnooze, nil}, {"the second snooze", laterSnooze, &firstSnooze}} {
			inProject(t, database, func(tx pgx.Tx, lock store.OwnerLock) error {
				stored, previous, err := Snooze(t.Context(), tx, lock, "CORE", c.login, c.question, c.stands, step.until)
				if err == nil && (!stored.Equal(step.until) || (previous == nil) != (step.previous == nil) || previous != nil && !previous.Equal(*step.previous)) {
					t.Errorf("%s, %s: stored %v after %v, want %v after %v", c.name, step.name, stored, previous, step.until, step.previous)
				}
				return err
			})
			requireRow(t, c.name+", "+step.name, rowOf(t, database, c.login, c.question), snoozedRow(c.alone, step.until))
		}
	}

	err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		lock, err := store.HoldOwner(t.Context(), tx, store.ProjectOwner("CORE"))
		if err != nil {
			return err
		}
		_, _, err = Snooze(t.Context(), tx, lock, "CORE", "carol", onIssue, store.IssueOwner("CORE-9"), firstSnooze)
		return err
	})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("a snooze of a question on no issue: %v, want pgx.ErrNoRows", err)
	}
}

func unsnooze(t *testing.T, database *store.Store, login, question string) (ended bool) {
	t.Helper()
	inProject(t, database, func(tx pgx.Tx, lock store.OwnerLock) (err error) {
		ended, err = Unsnooze(t.Context(), tx, lock, "CORE", login, question)
		return err
	})
	return ended
}

func TestUnsnooze(t *testing.T) {
	t.Parallel()
	database := openQuestions(t)
	for _, c := range snoozeCases(t, database) {
		inProject(t, database, func(tx pgx.Tx, lock store.OwnerLock) error {
			_, _, err := Snooze(t.Context(), tx, lock, "CORE", c.login, c.question, c.stands, firstSnooze)
			return err
		})
		for step, want := range []bool{true, false} {
			if ended := unsnooze(t, database, c.login, c.question); ended != want {
				t.Errorf("%s: end %d of the snooze answered %t, want %t", c.name, step+1, ended, want)
			}
			requireRow(t, c.name+", after the end", rowOf(t, database, c.login, c.question), c.before)
		}
	}
}

func TestTheEndOfASnoozeWaitsForAMentionAndLeavesItsPart(t *testing.T) {
	t.Parallel()
	const olderEnd = `delete from user_ask_snooze where login = $1 and ask_id = $2`
	for name, end := range map[string]struct {
		waiting string
		run     func(context.Context, pgx.Tx, store.OwnerLock) (bool, error)
	}{
		"this build": {takeBackAlone, func(ctx context.Context, tx pgx.Tx, lock store.OwnerLock) (bool, error) {
			return Unsnooze(ctx, tx, lock, "CORE", "carol", onIssue)
		}},
		"the build before": {olderEnd, func(ctx context.Context, tx pgx.Tx, _ store.OwnerLock) (bool, error) {
			changed, err := tx.Exec(ctx, olderEnd, "carol", onIssue)
			return changed.RowsAffected() > 0, err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := openQuestions(t)
			ctx := t.Context()
			inProject(t, database, func(tx pgx.Tx, lock store.OwnerLock) error {
				_, _, err := Snooze(ctx, tx, lock, "CORE", "carol", onIssue, store.IssueOwner("CORE-1"), firstSnooze)
				return err
			})
			if _, err := database.Pool.Exec(ctx, `insert into comments (id, issue_key, ask_id, author, body, created_at)
				values ('c0000000-0000-4000-8000-000000000001', 'CORE-1', $1, '{"kind":"session","id":"s1"}', 'Carol?', '2031-01-01 00:00:00+00')`, onIssue); err != nil {
				t.Fatal(err)
			}
			mention, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = mention.Rollback(context.Background()) })
			post := Enrolment{
				Thread: "'" + onIssue + "'::uuid", Kind: "'ask'", IssueKey: "'CORE-1'", ArtifactID: "null::uuid",
				At: "timestamptz '2031-01-01 00:00:00+00'", Write: "'c0000000-0000-4000-8000-000000000001'::uuid",
			}
			if _, err := mention.Exec(ctx, EnrolSQL("(values ('carol', 'CORE')) reached(login, project_key)", post)); err != nil {
				t.Fatal(err)
			}

			type answer struct {
				ended bool
				err   error
			}
			answered := make(chan answer, 1)
			go func() {
				var ended bool
				err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
					lock, err := store.HoldOwner(ctx, tx, store.ProjectOwner("CORE"))
					if err == nil {
						ended, err = end.run(ctx, tx, lock)
					}
					return err
				})
				answered <- answer{ended, err}
			}()
			storetest.WaitForStatementBehindBeforeAnswer(t, database, mention, end.waiting, "the end of the snooze", answered)
			if err := mention.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if got := <-answered; got.err != nil || !got.ended {
				t.Fatalf("the end of the snooze behind the mention answered %t, %v, want true", got.ended, got.err)
			}
			row := rowOf(t, database, "carol", onIssue)
			if row == nil || row["snoozed_until"] != nil || row["unread"] != true || row["last_reply_id"] != "c0000000-0000-4000-8000-000000000001" {
				t.Errorf("after the end of the snooze carol's row is %v, want the unread part of the mention and no snooze", row)
			}
			if apart := storetest.SnoozesApart(t, database); len(apart) != 0 {
				t.Errorf("after the end of the snooze these snoozes differ: %v", apart)
			}
		})
	}
}

func TestASnoozeNeedsTheLockOfItsAsksProject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openQuestions(t)
	for name, write := range map[string]func(pgx.Tx, store.OwnerLock) error{
		"Snooze": func(tx pgx.Tx, lock store.OwnerLock) error {
			_, _, err := Snooze(ctx, tx, lock, "CORE", "alice", onIssue, store.IssueOwner("CORE-1"), firstSnooze)
			return err
		},
		"Unsnooze": func(tx pgx.Tx, lock store.OwnerLock) error {
			_, err := Unsnooze(ctx, tx, lock, "CORE", "alice", onIssue)
			return err
		},
	} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		ofIssue, err := store.HoldOwner(ctx, tx, store.IssueOwner("CORE-1"))
		if err != nil {
			t.Fatal(err)
		}
		for held, lock := range map[string]store.OwnerLock{"no lock": {}, "the lock of the ask's issue": ofIssue} {
			if err := write(tx, lock); !errors.Is(err, store.ErrOwnerNotLocked) {
				t.Errorf("%s with %s: %v, want ErrOwnerNotLocked", name, held, err)
			}
		}
		ofProject, err := store.HoldOwner(ctx, tx, store.ProjectOwner("CORE"))
		if err != nil {
			t.Fatal(err)
		}
		if err := write(tx, ofProject); err != nil {
			t.Errorf("%s with the lock of the ask's project: %v", name, err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
