package store_test

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	snoozesInThreadsVersion = 20270102061500

	snoozedWithPart  = "a0000000-0000-4000-8000-000000000001"
	snoozedAlone     = "a0000000-0000-4000-8000-000000000002"
	snoozeTimePassed = "a0000000-0000-4000-8000-000000000003"
	snoozedOnPaper   = "a0000000-0000-4000-8000-000000000004"
	snoozedPaper     = "d0000000-0000-4000-8000-000000000001"
)

func snoozeExec(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%v\n%s", err, statement)
	}
}

// seedSnoozedQuestions stores four questions. Bob has an unread part in the first one, which they dismissed, and no part
// in the others. The last one stands on a document of the project.
func seedSnoozedQuestions(t *testing.T, database *store.Store) {
	t.Helper()
	snoozeExec(t, database, `insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`)
	snoozeExec(t, database, `insert into issues (key, project_key, number, title, created_by, rank) values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U')`)
	snoozeExec(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by) values ($1, 'CORE', 'paper', 'paper.md', 'doc', '{"kind":"user","id":"alice"}')`, snoozedPaper)
	snoozeExec(t, database, `insert into asks (id, issue_key, author, question)
		select id, 'CORE-1', '{"kind":"session","id":"s1"}', 'Which?' from unnest($1::uuid[]) id`, []string{snoozedWithPart, snoozedAlone, snoozeTimePassed})
	snoozeExec(t, database, `insert into asks (id, artifact_id, author, question) values ($1, $2, '{"kind":"session","id":"s1"}', 'Whose?')`, snoozedOnPaper, snoozedPaper)
	snoozeExec(t, database, `insert into comments (issue_key, ask_id, author, body) values ('CORE-1', $1, '{"kind":"user","id":"bob"}', 'Mine?')`, snoozedWithPart)
	snoozeExec(t, database, `insert into comments (issue_key, ask_id, author, body) values ('CORE-1', $1, '{"kind":"session","id":"s1"}', 'Yours.')`, snoozedWithPart)
	snoozeExec(t, database, `update user_threads set dismissed_at = '2030-02-03T04:05:06Z' where login = 'bob'`)
}

func bobsThreadRows(t *testing.T, database *store.Store) map[string]map[string]any {
	t.Helper()
	rows := map[string]map[string]any{}
	for _, stored := range storetest.ThreadRowsOf(t, database, "bob") {
		var row map[string]any
		if err := json.Unmarshal([]byte(stored), &row); err != nil {
			t.Fatal(err)
		}
		rows[row["thread_id"].(string)] = row
	}
	return rows
}

func TestSnoozesMoveIntoThreads(t *testing.T) {
	t.Parallel()
	database := store.OpenMigratedTestStoreForTest(t, storetest.MigrationBefore(t, snoozesInThreadsVersion))
	seedSnoozedQuestions(t, database)
	until := map[string]string{
		snoozedWithPart: "2031-02-03T04:05:06.789+00:00", snoozedAlone: "2032-02-03T04:05:06+00:00",
		snoozeTimePassed: "2021-02-03T04:05:06+00:00", snoozedOnPaper: "2033-02-03T04:05:06+00:00",
	}
	for question, at := range until {
		snoozeExec(t, database, `insert into user_ask_snooze (login, ask_id, snoozed_until) values ('bob', $1, $2::timestamptz)`, question, at)
	}
	before := bobsThreadRows(t, database)
	if part := before[snoozedWithPart]; len(before) != 1 || part["unread"] != true || part["dismissed_at"] == nil {
		t.Fatalf("before the migration bob's rows are %v, want one unread and dismissed row on %s", before, snoozedWithPart)
	}

	if err := storetest.MigrateThrough(t.Context(), database, snoozesInThreadsVersion); err != nil {
		t.Fatal(err)
	}

	want := map[string]map[string]any{}
	for question, at := range until {
		row := maps.Clone(before[snoozedWithPart])
		if question != snoozedWithPart {
			for _, column := range []string{"read_through", "replied_at", "last_reply_id", "dismissed_at"} {
				row[column] = nil
			}
			row["thread_id"], row["unread"], row["version"] = question, false, float64(0)
		}
		if question == snoozedOnPaper {
			row["issue_key"], row["artifact_id"] = nil, snoozedPaper
		}
		row["snoozed_until"] = at
		want[question] = row
	}
	got := bobsThreadRows(t, database)
	for _, question := range slices.Sorted(maps.Keys(until)) {
		if !maps.EqualFunc(got[question], want[question], func(a, b any) bool { return jsonText(t, a) == jsonText(t, b) }) {
			t.Errorf("after the migration bob's row on %s is\n%s\nwant\n%s", question, jsonText(t, got[question]), jsonText(t, want[question]))
		}
	}
	if len(got) != len(want) {
		t.Errorf("after the migration bob has %d rows, want %d", len(got), len(want))
	}
	if apart := storetest.SnoozesApart(t, database); len(apart) != 0 {
		t.Errorf("after the migration these snoozes differ: %v", apart)
	}
}

func TestTheMoveOfSnoozesStopsAtOneThatItCannotMove(t *testing.T) {
	t.Parallel()
	database := store.OpenMigratedTestStoreForTest(t, storetest.MigrationBefore(t, snoozesInThreadsVersion))
	seedSnoozedQuestions(t, database)
	snoozeExec(t, database, `insert into user_ask_snooze (login, ask_id, snoozed_until) values ('bob', $1, now())`, snoozedAlone)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `delete from asks where id = $1`, snoozedAlone)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	err := storetest.MigrateThrough(t.Context(), database, snoozesInThreadsVersion)
	if err == nil || !strings.Contains(err.Error(), "user_threads does not hold the snoozes of user_ask_snooze") {
		t.Fatalf("the migration of a snooze on a question that is gone ends with %v, want it stopped", err)
	}
}

func jsonText(t *testing.T, value any) string {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

type snoozeWrite struct {
	name       string
	statements []string
	ends       bool
}

var (
	olderSnoozeSet = snoozeWrite{name: "the older build puts aside", statements: []string{`
		with previous as (
			select snoozed_until from user_ask_snooze where login = 'bob' and ask_id = $1
		), snoozed as (
			insert into user_ask_snooze (login, ask_id, snoozed_until)
			select 'bob', id, $2::timestamptz from asks where id = $1
			on conflict (login, ask_id) do update set snoozed_until = excluded.snoozed_until
			returning snoozed_until
		)
		select (select snoozed_until from snoozed), (select snoozed_until from previous)`}}
	olderSnoozeEnd = snoozeWrite{name: "the older build takes back", ends: true, statements: []string{
		`delete from user_ask_snooze where login = 'bob' and ask_id = $1`}}
	newerSnoozeSet = snoozeWrite{name: "the newer build puts aside", statements: []string{`
		insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, snoozed_until)
		select 'bob', id, 'ask', 'CORE', issue_key, artifact_id, $2::timestamptz from asks where id = $1
		on conflict (login, thread_id) do update set snoozed_until = excluded.snoozed_until`}}
	newerSnoozeEnd = snoozeWrite{name: "the newer build takes back", ends: true, statements: []string{
		`delete from user_threads where login = 'bob' and thread_id = $1 and read_through is null`,
		`update user_threads set snoozed_until = null where login = 'bob' and thread_id = $1 and snoozed_until is not null`}}
	snoozedRowGone = snoozeWrite{name: "the row goes", ends: true, statements: []string{
		`delete from user_threads where login = 'bob' and thread_id = $1`}}
)

func (write snoozeWrite) run(t *testing.T, database *store.Store, question string, until time.Time) {
	t.Helper()
	for _, statement := range write.statements {
		args := []any{question}
		if !write.ends {
			args = append(args, until)
		}
		snoozeExec(t, database, statement, args...)
	}
}

func TestEachWriteOfASnoozeReachesTheOtherSide(t *testing.T) {
	t.Parallel()
	writes := []snoozeWrite{
		olderSnoozeSet, olderSnoozeSet, newerSnoozeSet, newerSnoozeSet, olderSnoozeSet, olderSnoozeEnd, olderSnoozeEnd,
		newerSnoozeSet, newerSnoozeEnd, newerSnoozeEnd, newerSnoozeSet, olderSnoozeEnd, olderSnoozeSet, newerSnoozeEnd,
		olderSnoozeSet, snoozedRowGone,
	}
	for name, question := range map[string]string{
		"with a part": snoozedWithPart, "without a part": snoozedAlone, "on a document": snoozedOnPaper,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := store.OpenLatestMigratedTestStore(t)
			seedSnoozedQuestions(t, database)
			part := bobsThreadRows(t, database)[question]
			for step, write := range writes {
				until := time.Date(2031, 1, 1+step, 0, 0, 0, 0, time.UTC)
				write.run(t, database, question, until)
				if apart := storetest.SnoozesApart(t, database); len(apart) != 0 {
					t.Fatalf("step %d, %s: these snoozes differ: %v", step, write.name, apart)
				}
				row, stands := bobsThreadRows(t, database)[question]
				gone := write.ends && part == nil || write.name == snoozedRowGone.name
				switch {
				case gone && stands:
					t.Fatalf("step %d, %s: bob's row is %s, want none", step, write.name, jsonText(t, row))
				case gone:
					continue
				case !stands:
					t.Fatalf("step %d, %s: bob has no row", step, write.name)
				}
				var want any
				if !write.ends {
					want = until.Format("2006-01-02T15:04:05-07:00")
				}
				if row["snoozed_until"] != want {
					t.Fatalf("step %d, %s: bob's snooze ends at %v, want %v", step, write.name, row["snoozed_until"], want)
				}
				var issue, document any = "CORE-1", nil
				if question == snoozedOnPaper {
					issue, document = nil, snoozedPaper
				}
				if row["issue_key"] != issue || row["artifact_id"] != document {
					t.Fatalf("step %d, %s: bob's row stands on the issue %v and the document %v, want %v and %v", step, write.name, row["issue_key"], row["artifact_id"], issue, document)
				}
				if part != nil {
					row["snoozed_until"] = nil
					if jsonText(t, row) != jsonText(t, part) {
						t.Fatalf("step %d, %s: bob's part is\n%s\nwant it as it was:\n%s", step, write.name, jsonText(t, row), jsonText(t, part))
					}
				}
			}
		})
	}
}

func TestSnoozesApartNamesTheQuestionOfAWriteThatATriggerMissed(t *testing.T) {
	t.Parallel()
	for _, missed := range []struct {
		table, trigger string
		held           bool
		write          snoozeWrite
	}{
		{table: "user_ask_snooze", trigger: "user_ask_snooze_moves_to_threads", write: olderSnoozeSet},
		{table: "user_threads", trigger: "user_threads_snooze_states_old_set", write: newerSnoozeSet},
		{table: "user_threads", trigger: "user_threads_snooze_states_old_ended", held: true, write: newerSnoozeEnd},
		{table: "user_threads", trigger: "user_threads_snooze_states_old_removed", held: true, write: snoozedRowGone},
	} {
		t.Run(missed.trigger, func(t *testing.T) {
			t.Parallel()
			database := store.OpenLatestMigratedTestStore(t)
			seedSnoozedQuestions(t, database)
			if missed.held {
				newerSnoozeSet.run(t, database, snoozedWithPart, time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC))
			}
			snoozeExec(t, database, `alter table `+missed.table+` disable trigger `+missed.trigger)
			missed.write.run(t, database, snoozedWithPart, time.Date(2032, 1, 1, 0, 0, 0, 0, time.UTC))
			if apart := storetest.SnoozesApart(t, database); len(apart) != 1 || !strings.HasPrefix(apart[0], "bob on "+snoozedWithPart+":") {
				t.Errorf("with %s disabled, after %s these snoozes differ: %v, want bob's of %s alone", missed.trigger, missed.write.name, apart, snoozedWithPart)
			}
		})
	}
}

func TestARowWithoutAPartHoldsASnoozeOfAQuestionAlone(t *testing.T) {
	t.Parallel()
	database := store.OpenLatestMigratedTestStore(t)
	seedSnoozedQuestions(t, database)
	for name, row := range map[string]struct{ values, constraint string }{
		"nothing":                         {`'ask', null, null, null`, "user_threads_snooze_alone"},
		"a snooze and a reply":            {`'ask', now(), now(), null`, "user_threads_snooze_alone"},
		"a snooze and a dismissal":        {`'ask', now(), null, now()`, "user_threads_snooze_alone"},
		"a snooze on a comment":           {`'comment', now(), null, null`, "user_threads_snoozed_kind"},
		"a snooze on a question, allowed": {`'ask', now(), null, null`, ""},
	} {
		_, err := database.Pool.Exec(t.Context(), `
			insert into user_threads (login, thread_id, project_key, issue_key, kind, snoozed_until, replied_at, dismissed_at)
			values ('carol', $1, 'CORE', 'CORE-1', `+row.values+`)`, snoozedAlone)
		var refused *pgconn.PgError
		switch {
		case row.constraint == "" && err != nil:
			t.Errorf("a row with %s: %v", name, err)
		case row.constraint != "" && (!errors.As(err, &refused) || refused.Code != pgerrcode.CheckViolation || refused.ConstraintName != row.constraint):
			t.Errorf("a row with %s: %v, want it refused by %s", name, err, row.constraint)
		}
	}
}
