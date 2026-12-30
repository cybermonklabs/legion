package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	workActivation    = "2026-12-29T09:00:00Z"
	workStepsAtMost   = 200
	workLateSession   = "late-use"
	workOpenedAlready = -12 * time.Minute
)

func workMessage(number int) string {
	return fmt.Sprintf("70000000-0000-4000-8000-%012d", number)
}

func openWorkStore(t *testing.T, projects ...string) *Store {
	t.Helper()
	database := openTestStore(t)
	for _, project := range projects {
		changeRow(t, database, `insert into projects (key, name, default_assignee, visibility, owner) values ($1, $1, 'alice', 'private', 'alice')`, project)
		prepareWork(t, database, project, 1)
	}
	return database
}

func prepareWork(t *testing.T, database *Store, project string, revision int64) {
	t.Helper()
	changeRow(t, database, `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		values ($1, $2, 'preparing', 'alice', now())`, project, revision)
}

func storeWorkMessage(t *testing.T, database *Store, number int, session string) {
	t.Helper()
	changeRow(t, database, `insert into messages (id, target, author, body)
		values ($1, 'person:dave', jsonb_build_object('kind', 'session', 'id', $2::text), 'words')`, workMessage(number), session)
}

func openedWork(project string) sessionUseWork {
	return sessionUseWork{project: project, revision: 1, since: time.Now().Add(workOpenedAlready), rows: sessionUseWorkRows}
}

func stepWork(t *testing.T, process interface {
	Begin(context.Context) (pgx.Tx, error)
}, work sessionUseWork) SessionUseWorkStep {
	t.Helper()
	var step SessionUseWorkStep
	if err := pgx.BeginFunc(t.Context(), process, func(tx pgx.Tx) (err error) {
		step, err = work.step(t.Context(), tx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return step
}

func finishWork(t *testing.T, database *Store, work sessionUseWork) SessionUseWorkStep {
	t.Helper()
	for range workStepsAtMost {
		var step SessionUseWorkStep
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) (err error) {
			step, err = StepSessionUseWork(t.Context(), tx, work.project, work.revision, work.since, work.brokerConfigured)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if !step.Progressed {
			return step
		}
	}
	t.Fatalf("the work on %s still progresses after %d steps", work.project, workStepsAtMost)
	return SessionUseWorkStep{}
}

func requireWorkMissing(t *testing.T, database *Store, work sessionUseWork, want SessionUseMissing) {
	t.Helper()
	missing, err := ReadSessionUseMissing(t.Context(), database.Pool, work.project, work.revision, work.since, work.brokerConfigured)
	if err != nil || missing != want {
		t.Errorf("project %s revision %d misses %q (%v), want %q", work.project, work.revision, missing, err, want)
	}
}

func requireProtectedMessages(t *testing.T, database *Store, project, want string) {
	t.Helper()
	if held := evidenceSQL(t, database, `select coalesce(string_agg(right(id::text, 2), ',' order by id), '')
		from messages where $1 = any(target_project_keys)`, project); held != want {
		t.Errorf("messages held to %s: %q, want %q", project, held, want)
	}
}

func workCursor(t *testing.T, database *Store) string {
	t.Helper()
	return evidenceSQL(t, database, `select coalesce((select after_key ->> 'id' from session_use_work where source_table = 'messages'), '')`)
}

func finishWorkBeforeMessages(t *testing.T, database *Store, work sessionUseWork) {
	t.Helper()
	for range workStepsAtMost {
		stepWork(t, database.Pool, work)
		if next := evidenceSQL(t, database, `select coalesce(min(source_table), '') from session_use_work where done_at is null`); next == "messages" {
			return
		}
	}
	t.Fatalf("the work on %s does not reach the messages in %d steps", work.project, workStepsAtMost)
}

func requireEveryTableMarkedDone(t *testing.T, database *Store) {
	t.Helper()
	if marked := evidenceSQL(t, database, `select bool_and(done_at is not null)::text from session_use_work`); marked != "true" {
		t.Errorf("every table is marked done = %s, want true", marked)
	}
}

func openWorkProcess(t *testing.T, database *Store) *pgxpool.Pool {
	t.Helper()
	process, err := pgxpool.NewWithConfig(context.Background(), database.Pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(process.Close)
	return process
}

func activateWorkRules(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `update row_security_switch set turned_on_at = $1::timestamptz, seen_at = null`, workActivation)
	finishEvidenceCensus(t, database)
}

func endWorkTakeover(t *testing.T, database *Store, ago string) {
	t.Helper()
	changeRow(t, database, `update session_use_state set takeover_end = now() - $1::interval, takeover_activation = $2`, ago, workActivation)
}

func TestSessionUseWorkResumesAfterItsRecordedEntry(t *testing.T) {
	t.Parallel()
	database := openWorkStore(t, "PA")
	for number := range 5 {
		storeWorkMessage(t, database, number+1, workLateSession)
	}
	recordEvidenceOwn(t, database, personalEvidence(workLateSession, "PA"))
	work := openedWork("PA")
	finishWorkBeforeMessages(t, database, work)
	work.rows = 2
	for range workStepsAtMost {
		if workCursor(t, database) != "" {
			break
		}
		stepWork(t, database.Pool, work)
	}
	if cursor := workCursor(t, database); cursor != workMessage(2) {
		t.Fatalf("the first page ends at %q, want %q", cursor, workMessage(2))
	}
	requireProtectedMessages(t, database, "PA", "01,02")

	changeRow(t, database, `update messages set copied_project_keys = '{}' where id = $1`, workMessage(1))
	restarted := openWorkProcess(t, database)
	stepWork(t, restarted, work)
	requireProtectedMessages(t, database, "PA", "02,03,04")

	changeRow(t, database, `update session_use_work set after_key = null where source_table = 'messages'`)
	stepWork(t, restarted, work)
	requireProtectedMessages(t, database, "PA", "01,02,03,04")
}

func TestSessionUseWorkIsKeptForEachProjectAndRevision(t *testing.T) {
	t.Parallel()
	database := openWorkStore(t, "PA", "QA")
	prepareWork(t, database, "PA", 2)
	storeWorkMessage(t, database, 1, workLateSession)
	recordEvidenceOwn(t, database, personalEvidence(workLateSession, "PA", "QA"))
	first, second, other := openedWork("PA"), openedWork("PA"), openedWork("QA")
	second.revision = 2

	if step := finishWork(t, database, first); step.Missing != SessionUseNothingMissing {
		t.Fatalf("the finished work on PA misses %q", step.Missing)
	}
	requireWorkMissing(t, database, first, SessionUseNothingMissing)
	requireWorkMissing(t, database, second, SessionUseMissingDeciding)
	requireWorkMissing(t, database, other, SessionUseMissingDeciding)
	requireProtectedMessages(t, database, "PA", "01")
	requireProtectedMessages(t, database, "QA", "")

	finishWork(t, database, other)
	requireWorkMissing(t, database, other, SessionUseNothingMissing)
	requireWorkMissing(t, database, second, SessionUseMissingDeciding)
	requireProtectedMessages(t, database, "QA", "01")

	unprepared := openedWork("PA")
	unprepared.revision = 9
	requireWorkMissing(t, database, unprepared, SessionUseMissingDeciding)
	err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := StepSessionUseWork(t.Context(), tx, unprepared.project, unprepared.revision, unprepared.since, false)
		return err
	})
	if !ReadSQLState(err).Is("23503") {
		t.Errorf("work on a revision that nobody prepared: %v, want a foreign key violation", err)
	}
}

func TestAMovedTakeoverOrALaterSinceReopensTheDeciding(t *testing.T) {
	t.Parallel()
	database := openWorkStore(t, "PA")
	activateWorkRules(t, database)
	work := openedWork("PA")
	work.since = work.since.Add(-time.Hour)
	work.brokerConfigured = true
	if step := finishWork(t, database, work); step.Missing != SessionUseMissingBroker {
		t.Fatalf("before the takeover ends the work misses %q, want %q", step.Missing, SessionUseMissingBroker)
	}
	requireEveryTableMarkedDone(t, database)

	endWorkTakeover(t, database, "20 minutes")
	finishWork(t, database, work)
	requireWorkMissing(t, database, work, SessionUseNothingMissing)

	endWorkTakeover(t, database, "10 minutes")
	requireEveryTableMarkedDone(t, database)
	requireWorkMissing(t, database, work, SessionUseMissingDeciding)

	endWorkTakeover(t, database, "20 minutes")
	requireWorkMissing(t, database, work, SessionUseNothingMissing)
	later := work
	later.since = time.Now()
	requireWorkMissing(t, database, later, SessionUseMissingDeciding)

	changeRow(t, database, `update row_security_switch set turned_on_at = turned_on_at + interval '1 minute', seen_at = null`)
	requireEveryTableMarkedDone(t, database)
	requireWorkMissing(t, database, work, SessionUseMissingBroker)
}

func TestAPreliminarySweepIsRepeatedAfterTheBound(t *testing.T) {
	t.Parallel()
	database := openWorkStore(t, "PA")
	storeWorkMessage(t, database, 2, workLateSession)
	recordEvidenceOwn(t, database, personalEvidence(workLateSession, "PA"))
	work := openedWork("PA")
	work.since = time.Now()
	if step := finishWork(t, database, work); step.Missing != SessionUseMissingDeciding {
		t.Fatalf("a sweep before the bound misses %q, want %q", step.Missing, SessionUseMissingDeciding)
	}
	requireEveryTableMarkedDone(t, database)
	requireProtectedMessages(t, database, "PA", "02")

	storeWorkMessage(t, database, 1, workLateSession)
	finishWork(t, database, work)
	requireProtectedMessages(t, database, "PA", "02")

	changeRow(t, database, `update session_use_work set started_at = started_at - interval '1 hour', done_at = done_at - interval '1 hour'`)
	work.since = work.since.Add(-30 * time.Minute)
	if step := finishWork(t, database, work); step.Missing != SessionUseNothingMissing {
		t.Fatalf("a sweep after the bound misses %q", step.Missing)
	}
	requireProtectedMessages(t, database, "PA", "01,02")
}

func TestAListedTableWithoutWorkIsStillMissing(t *testing.T) {
	t.Parallel()
	database := openWorkStore(t, "PA")
	work := openedWork("PA")
	finishWork(t, database, work)
	requireWorkMissing(t, database, work, SessionUseNothingMissing)

	changeRow(t, database, `delete from session_use_work where source_table = 'user_document_reads'`)
	requireEveryTableMarkedDone(t, database)
	requireWorkMissing(t, database, work, SessionUseMissingDeciding)

	finishWork(t, database, work)
	requireWorkMissing(t, database, work, SessionUseNothingMissing)
}

func TestTwoProcessesWorkDifferentTables(t *testing.T) {
	t.Parallel()
	database := openWorkStore(t, "PA")
	work := openedWork("PA")
	stepWork(t, database.Pool, work)
	other := openWorkProcess(t, database)
	first, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(context.Background())
	second, err := other.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer second.Rollback(context.Background())
	for _, tx := range []pgx.Tx{first, second} {
		if step, err := work.step(t.Context(), tx); err != nil || !step.Progressed {
			t.Fatalf("a step beside another process's open step: %+v (%v), want progress", step, err)
		}
	}
	for _, tx := range []pgx.Tx{first, second} {
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if done := evidenceSQL(t, database, `select count(*)::text from session_use_work where done_at is not null`); done != "3" {
		t.Errorf("three steps finished %s tables, want 3", done)
	}
}

func TestACrashedStepLeavesNeitherEntryNorCursor(t *testing.T) {
	t.Parallel()
	database := openWorkStore(t, "PA")
	storeWorkMessage(t, database, 1, workLateSession)
	recordEvidenceOwn(t, database, personalEvidence(workLateSession, "PA"))
	work := openedWork("PA")
	finishWorkBeforeMessages(t, database, work)
	work.rows = 1
	errCrash := errors.New("the process ends before its commit")
	crashed := false
	for range workStepsAtMost {
		err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := work.step(t.Context(), tx); err != nil {
				return err
			}
			if err := tx.QueryRow(t.Context(), `select 'PA' = any(target_project_keys) from messages where id = $1`, workMessage(1)).Scan(&crashed); err != nil {
				return err
			}
			if crashed {
				return errCrash
			}
			return nil
		})
		if crashed && errors.Is(err, errCrash) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if !crashed {
		t.Fatal("no step reached the message")
	}
	requireProtectedMessages(t, database, "PA", "")
	if cursor := workCursor(t, database); cursor != "" {
		t.Errorf("the crashed step left the cursor %q", cursor)
	}

	stepWork(t, database.Pool, work)
	requireProtectedMessages(t, database, "PA", "01")
	if cursor := workCursor(t, database); cursor != workMessage(1) {
		t.Errorf("the repeated step left the cursor %q, want %q", cursor, workMessage(1))
	}
}

func TestOldEntriesAreDecidedByTheTimeTheyWereWritten(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('PA', 'work made private later', 'alice'), ('RA', 'open work', 'alice')`)
	plant(t, database, "issues", map[string]any{"key": "RA-1", "project_key": "RA"})
	changeRow(t, database, `update row_security_switch set turned_on_at = $1::timestamptz, seen_at = null`, workActivation)

	storeWorkMessage(t, database, 1, "timed")
	use := evidenceUse(10, "timed", "PA")
	use.ProjectScope = new("person")
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{use}, BrokerNewest: 10,
		KnewRowRulesSince: new(workActivation), KnewEffectiveOn: new(true)})
	yes := evidenceRow(20, oauthwire.IssuedWithYes, "timed")
	yes.UseNumber = new(int64(10))
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 10, Uses: []oauthwire.NumberedUse{yes}, BrokerNewest: 20,
		KnewRowRulesSince: new(workActivation), KnewEffectiveOn: new(true)})
	storeWorkMessage(t, database, 2, "timed")
	storeWorkMessage(t, database, 3, "never-used")
	changeRow(t, database, `insert into messages (id, issue_key, author, body)
		values ($1, 'RA-1', '{"kind":"session","id":"timed"}', 'words')`, workMessage(4))
	changeRow(t, database, `update projects set visibility = 'private', owner = 'alice' where key = 'PA'`)
	prepareWork(t, database, "PA", 1)

	outside := Viewer{Person: "dave", Open: true, Sees: []string{"RA"}}
	inside := Viewer{Person: "dave", Open: true, Sees: []string{"PA", "RA"}}
	requireReads := func(when string, viewer Viewer, want ...int) {
		t.Helper()
		for place, count := range want {
			if held := eventSessionRequestCount(t, database, viewer, `select count(*) from messages where id = $1::uuid`, workMessage(place+1)); held != count {
				t.Errorf("%s, a reader of %v reads message %d %d times, want %d", when, viewer.Sees, place+1, held, count)
			}
		}
	}
	requireReads("before the sweep", outside, 1, 1, 1, 1)
	if step := finishWork(t, database, openedWork("PA")); step.Missing != SessionUseNothingMissing {
		t.Fatalf("the finished work misses %q", step.Missing)
	}
	requireReads("after the sweep", outside, 1, 0, 1, 1)
	requireReads("after the sweep", inside, 1, 1, 1, 1)
}

func TestAnEntryWithoutStorageIsNeverCountedAsDecided(t *testing.T) {
	t.Parallel()
	database := openWorkStore(t, "PA")
	changeRow(t, database, `insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'capture', 'capture', 'file', jsonb_build_object('kind', 'session', 'id', $1::text))`, workLateSession)
	recordEvidenceOwn(t, database, personalEvidence(workLateSession, "PA"))
	tables, err := sessionUseWorkTables()
	if err != nil {
		t.Fatal(err)
	}
	table := tables["artifacts"]
	for _, row := range []struct {
		stores bool
		want   sessionUseSwept
		marked string
	}{
		{false, sessionUseSwept{unstorable: true}, "false"},
		{true, sessionUseSwept{progressed: true}, "true"},
	} {
		table.stores = row.stores
		work := openedWork("PA")
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `insert into session_use_work (project_key, revision, source_table) values ('PA', 1, 'artifacts') on conflict do nothing`); err != nil {
				return err
			}
			swept, err := work.sweep(t.Context(), tx, table, sessionUseClaim{table: "artifacts", startedAt: time.Now()})
			if swept != row.want {
				t.Errorf("a pass over a table that stores=%t answers %+v, want %+v", row.stores, swept, row.want)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if marked := evidenceSQL(t, database, `select (done_at is not null)::text from session_use_work where source_table = 'artifacts'`); marked != row.marked {
			t.Errorf("after a pass over a table that stores=%t, artifacts is marked done = %s, want %s", row.stores, marked, row.marked)
		}
	}
}

func TestAReplyKeepsTheProtectionOfTheEntryItQuotes(t *testing.T) {
	t.Parallel()
	database := openWorkStore(t, "PA", "QA")
	storeWorkMessage(t, database, 9, workLateSession)
	changeRow(t, database, `insert into messages (id, target, author, body, in_reply_to, replies_to_quote, copied_project_keys) values
		($1, 'person:dave', '{"kind":"user","id":"carol"}', 'a quoting reply', $3, 'words', '{QA}'),
		($2, 'person:dave', '{"kind":"user","id":"carol"}', 'a plain reply', $3, null, '{}')`, workMessage(1), workMessage(2), workMessage(9))
	recordEvidenceOwn(t, database, personalEvidence(workLateSession, "PA"))
	if step := finishWork(t, database, openedWork("PA")); step.Missing != SessionUseNothingMissing {
		t.Fatalf("the finished work misses %q", step.Missing)
	}
	requireProtectedMessages(t, database, "PA", "01,09")
	requireProtectedMessages(t, database, "QA", "01")
}
