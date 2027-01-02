package store

import (
	"context"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	taskTextsCopyVersion  = 20270101082000
	taskTextsCopyFile     = "20270101082000_task_texts_and_report_answers.up.sql"
	taskTextsWaitVersion  = 20270101082001
	taskTextsWaitFile     = "20270101082001_task_texts_and_report_answers_settled.up.sql"
	taskTextsViewsVersion = 20270101082002
	taskTextsViewsFile    = "20270101082002_task_texts_and_report_answers_views.up.sql"
)

const seedTaskTextStarts = `
	insert into projects (key, name, default_assignee) values ('MOVE', 'Move', 'alice');
	insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('MOVE-1', 'MOVE', 1, 'Move', 'in_progress', '{"kind":"user","id":"alice"}', 'U');
	insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, retired, durable_reports) values
		('MOVE-1', '00000000-0000-4000-8000-000000000001', 1, 'work', 'task', 0, 1, 'first', gen_random_uuid(), true, true),
		('MOVE-1', '00000000-0000-4000-8000-000000000001', 2, 'work', 'task', 0, 1, 'second', gen_random_uuid(), false, true),
		('MOVE-1', '00000000-0000-4000-8000-000000000002', 1, 'other', 'task', 0, 1, 'third', gen_random_uuid(), false, true);
	insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, state, reason) values
		('00000000-0000-4000-8000-0000000000a1', 'MOVE-1', '00000000-0000-4000-8000-000000000001', 1, 'done', 'pass', '', '{}', 'returned', 'Do it again.'),
		('00000000-0000-4000-8000-0000000000a2', 'MOVE-1', '00000000-0000-4000-8000-000000000001', 2, 'done', 'pass', '', '{}', 'accepted', '');`

const seedTaskTextsAndAnswers = `
	insert into workflow_launch_task_texts (issue_key, run_id, launch, text, plan_id, plan_version, bound_at, read_at) values
		('MOVE-1', '00000000-0000-4000-8000-000000000001', 1, 'The first text.', 'plan', 3, '2026-12-30 10:00:00.123456+00', '2026-12-30 10:00:05.654321+00'),
		('MOVE-1', '00000000-0000-4000-8000-000000000001', 2, '', 'plan', 4, '2026-12-30 11:00:00+00', null);
	insert into workflow_run_report_refusals (key_owner, request_key, request_digest, issue_key, run_id, launch, submitter_session, status, code, reason, submission_digest) values
		('owner', 'refused', 'digest-refused', 'MOVE-1', '00000000-0000-4000-8000-000000000002', 1, 'third', 409, 'STALE', 'Another start took over.', sha256('refused')),
		('owner', 'refused-without', 'digest-refused', 'MOVE-1', '00000000-0000-4000-8000-000000000002', 1, 'third', 409, 'STALE', 'Another start took over.', null);
	insert into workflow_run_report_acceptances (key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply, submission_digest) values
		('owner', 'taken', 'digest-taken', 'second', '00000000-0000-4000-8000-0000000000a2', '\x7b7d', sha256('taken')),
		('owner', 'taken-without', 'digest-taken', 'second', '00000000-0000-4000-8000-0000000000a2', '\x7b7d', null);`

const seedAnswerWithoutReply = `
	alter table workflow_run_report_acceptances drop constraint workflow_run_report_acceptance_original_reply;
	insert into workflow_run_report_acceptances (key_owner, request_key, request_digest, submitter_session, receipt_id)
		values ('owner', 'taken-early', 'digest-early', 'first', '00000000-0000-4000-8000-0000000000a1');
	alter table workflow_run_report_acceptances add constraint workflow_run_report_acceptance_original_reply check (original_reply is not null) not valid;`

const (
	textsAndAnswersByTheirOldNames = `select jsonb_build_object(
		'texts', (select jsonb_agg(to_jsonb(t) order by t.run_id, t.launch) from workflow_launch_task_texts t),
		'refusals', (select jsonb_agg(to_jsonb(r) order by r.request_key) from workflow_run_report_refusals r),
		'acceptances', (select jsonb_agg(to_jsonb(a) order by a.request_key) from workflow_run_report_acceptances a))::text`
	textsAndAnswersWhereTheyStand = `select jsonb_build_object(
		'texts', (select jsonb_agg(jsonb_build_object('issue_key', issue_key, 'run_id', run_id, 'launch', launch, 'text', task_text, 'plan_id', task_text_plan_id,
				'plan_version', task_text_plan_version, 'bound_at', task_text_bound_at, 'read_at', task_text_read_at) order by run_id, launch)
			from workflow_run_launches where num_nonnulls(task_text, task_text_plan_id, task_text_plan_version, task_text_bound_at, task_text_read_at) > 0),
		'refusals', (select jsonb_agg(to_jsonb(r) - 'receipt_id' - 'original_reply' order by request_key)
			from workflow_run_report_answers r where receipt_id is null and original_reply is null),
		'acceptances', (select jsonb_agg(jsonb_build_object('key_owner', key_owner, 'request_key', request_key, 'request_digest', request_digest,
				'submitter_session', submitter_session, 'receipt_id', receipt_id, 'original_reply', original_reply,
				'submission_digest', submission_digest) order by request_key)
			from workflow_run_report_answers where num_nonnulls(issue_key, run_id, launch, status, code, reason) = 0))::text`
)

func readOneText(t *testing.T, db *Store, query string) string {
	t.Helper()
	var text string
	if err := db.Pool.QueryRow(t.Context(), query).Scan(&text); err != nil {
		t.Fatal(err)
	}
	return text
}

func TestTheTextsAndAnswersMoveWhole(t *testing.T) {
	t.Parallel()

	t.Run("values stored before the move", func(t *testing.T) {
		t.Parallel()
		db := openMigratedTestStore(t, migrationBefore(t, taskTextsCopyVersion))
		for _, seed := range []string{seedTaskTextStarts, seedTaskTextsAndAnswers, seedAnswerWithoutReply} {
			execScript(t, t.Context(), db, "seed the older build's rows", seed)
		}
		before := readOneText(t, db, textsAndAnswersByTheirOldNames)
		if strings.Count(before, `"request_key"`) != 5 || strings.Count(before, `"submission_digest": null`) != 3 || strings.Count(before, `"plan_id"`) != 2 {
			t.Fatalf("the seed stored %s, want two texts and five answers, two of them with the digest of the submission", before)
		}
		migrateThrough(t, db, math.MaxInt)
		if stands := readOneText(t, db, textsAndAnswersWhereTheyStand); stands != before {
			t.Errorf("after the move the starts and the answers hold\n%s\nwant\n%s", stands, before)
		}
		if named := readOneText(t, db, textsAndAnswersByTheirOldNames); named != before {
			t.Errorf("after the move the old names show\n%s\nwant\n%s", named, before)
		}
	})

	t.Run("a write between the copy and the views, and a transaction older than the copy", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		db := openMigratedTestStore(t, migrationBefore(t, taskTextsCopyVersion))
		execScript(t, ctx, db, "seed the starts", seedTaskTextStarts)
		older, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
		if err != nil {
			t.Fatal(err)
		}
		defer older.Rollback(context.Background())
		if _, err := older.Exec(ctx, `select from projects`); err != nil {
			t.Fatal(err)
		}
		migrateThrough(t, db, taskTextsCopyVersion)

		const patience = "1..600"
		wait := readMigrationText(t, taskTextsWaitFile)
		if !strings.Contains(wait, patience) {
			t.Fatalf("%s waits without the bound %s, which this test shortens", taskTextsWaitFile, patience)
		}
		short := strings.Replace(wait, patience, "1..10", 1)
		if err := runScript(ctx, db, short); err != nil {
			t.Errorf("with no text and no answer stored, nothing can be missed, and the wait refused: %v", err)
		}
		execScript(t, ctx, db, "write as the older build", seedTaskTextsAndAnswers)
		execScript(t, ctx, db, "read a text as the older build", `update workflow_launch_task_texts set read_at = '2026-12-30 12:00:00+00' where launch = 2`)
		if err := runScript(ctx, db, short); !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			t.Errorf("while a transaction older than the copy is open, the wait answered %v, want %s for the runner to try again", err, pgerrcode.LockNotAvailable)
		}
		if err := older.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		before := readOneText(t, db, textsAndAnswersByTheirOldNames)
		migrateThrough(t, db, math.MaxInt)
		if stands := readOneText(t, db, textsAndAnswersWhereTheyStand); stands != before {
			t.Errorf("after the move the starts and the answers hold\n%s\nwant the writes that followed the copy\n%s", stands, before)
		}
	})

	t.Run("a copy that differs stops the move", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		db := openMigratedTestStore(t, migrationBefore(t, taskTextsCopyVersion))
		execScript(t, ctx, db, "seed the starts", seedTaskTextStarts)
		execScript(t, ctx, db, "seed the older build's rows", seedTaskTextsAndAnswers)
		migrateThrough(t, db, taskTextsWaitVersion)
		views := readMigrationText(t, taskTextsViewsFile)
		for what, change := range map[string]string{
			"another text":       `update workflow_run_launches set task_text = 'Changed.' where launch = 2`,
			"another first read": `update workflow_run_launches set task_text_read_at = null where launch = 1`,
			"a text of its own":  `update workflow_run_launches set task_text = 'New.', task_text_plan_id = 'plan', task_text_plan_version = 1, task_text_bound_at = now() where session = 'third'`,
			"a refusal is gone":  `delete from workflow_run_report_answers where request_key = 'refused'`,
			"another refusal":    `update workflow_run_report_answers set code = 'OTHER' where request_key = 'refused'`,
			"another reply":      `update workflow_run_report_answers set original_reply = '\x00' where request_key = 'taken'`,
			"a refusal without the digest of its submission":  `update workflow_run_report_answers set submission_digest = null where request_key = 'refused'`,
			"a receipt with another digest of its submission": `update workflow_run_report_answers set submission_digest = sha256('other') where request_key = 'taken'`,
			"an answer of its own": `insert into workflow_run_report_answers (key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply)
				values ('owner', 'new', 'digest', 'second', '00000000-0000-4000-8000-0000000000a2', '\x00')`,
		} {
			err := runScript(ctx, db, "begin;"+change+";"+views+";rollback;")
			if err == nil || !strings.Contains(err.Error(), "differ from their copy") {
				t.Errorf("%s: the move answered %v, want a refusal because the copy differs", what, err)
			}
		}
		migrateThrough(t, db, math.MaxInt)
	})
}

var tableLockStrength = []string{"AccessShareLock", "RowShareLock", "RowExclusiveLock", "ShareUpdateExclusiveLock", "ShareLock",
	"ShareRowExclusiveLock", "ExclusiveLock", "AccessExclusiveLock"}

func strongestTableLocks(t *testing.T, tx pgx.Tx, standing map[string]bool) map[string]int {
	t.Helper()
	rows, err := tx.Query(t.Context(), `select l.relation::regclass::text, l.mode from pg_locks l join pg_class c on c.oid = l.relation
		where l.pid = pg_backend_pid() and l.locktype = 'relation' and c.relkind in ('r', 'p') and c.relnamespace = 'public'::regnamespace`)
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]int{}
	var table, mode string
	if _, err := pgx.ForEachRow(rows, []any{&table, &mode}, func() error {
		if standing[table] {
			held[table] = max(held[table], slices.Index(tableLockStrength, mode))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return held
}

// A migration that waits for a table while it holds another one ends in a deadlock with a request that takes the two in
// the other order, and a foreign key reaches a table that the text of the statement does not name.
func TestTheMovesOpenWithEachLockThatTheyTake(t *testing.T) {
	t.Parallel()
	for version, file := range map[int]string{taskTextsCopyVersion: taskTextsCopyFile, taskTextsViewsVersion: taskTextsViewsFile} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := openMigratedTestStore(t, migrationBefore(t, version))
			conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(context.Background())
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			standing := map[string]bool{}
			rows, err := tx.Query(ctx, `select oid::regclass::text from pg_class where relkind in ('r', 'p') and relnamespace = 'public'::regnamespace`)
			if err != nil {
				t.Fatal(err)
			}
			tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			for _, table := range tables {
				standing[table] = true
			}
			statements := pgmigrate.Statements(readMigrationText(t, file))
			locks := slices.IndexFunc(statements, func(statement string) bool {
				return !strings.HasPrefix(statement, "set local lock_timeout") && !strings.HasPrefix(statement, "lock table ")
			})
			for _, statement := range statements[:locks] {
				if strings.HasPrefix(statement, "lock table ") && !strings.HasSuffix(statement, " nowait") {
					t.Errorf("%s waits for a lock: %s", file, statement)
				}
				if _, err := tx.Exec(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			opened := strongestTableLocks(t, tx, standing)
			for _, statement := range statements[locks:] {
				if _, err := tx.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			for table, mode := range strongestTableLocks(t, tx, standing) {
				if held, found := opened[table]; mode > 0 && (!found || held < mode) {
					t.Errorf("%s takes %s on %s, and opens with none that is as strong", file, tableLockStrength[mode], table)
				}
			}
		})
	}
}

func TestADeletedTaskTextLeavesItsStart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, latestVersion)
	execScript(t, ctx, db, "seed the starts", seedTaskTextStarts)
	execScript(t, ctx, db, "save the texts as an older build", seedTaskTextsAndAnswers)
	remove := func() int64 {
		t.Helper()
		tag, err := db.Pool.Exec(ctx, `delete from workflow_launch_task_texts where run_id = '00000000-0000-4000-8000-000000000001' and launch = 1`)
		if err != nil {
			t.Fatal(err)
		}
		return tag.RowsAffected()
	}
	if removed := remove(); removed != 1 {
		t.Fatalf("the delete of a text through its old name answered %d rows, want 1", removed)
	}
	var session string
	var values int
	if err := db.Pool.QueryRow(ctx, `select session, num_nonnulls(task_text, task_text_plan_id, task_text_plan_version, task_text_bound_at, task_text_read_at)
		from workflow_run_launches where run_id = '00000000-0000-4000-8000-000000000001' and launch = 1`).Scan(&session, &values); err != nil {
		t.Fatalf("read the start whose text was deleted: %v", err)
	}
	if session != "first" || values != 0 {
		t.Errorf("the start whose text was deleted has the session %q and %d values of a text, want first and none", session, values)
	}
	if removed := remove(); removed != 0 {
		t.Errorf("a delete of no text answered %d rows, want 0", removed)
	}
	execScript(t, ctx, db, "save a new text as an older build", `insert into workflow_launch_task_texts (issue_key, run_id, launch, text, plan_id, plan_version)
		values ('MOVE-1', '00000000-0000-4000-8000-000000000001', 1, 'The next text.', 'plan', 5)`)
	if text := readOneText(t, db, `select task_text from workflow_run_launches where session = 'first' and task_text_bound_at is not null and task_text_read_at is null`); text != "The next text." {
		t.Errorf("the start has the text %q, want the one saved after the delete", text)
	}
}
