package store

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/logtest"
)

func TestUndeliveredMarksRepairAfterTheIdentityFillFinished(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	first := seedLiveNote(t, database)
	var second int64
	if err := database.Pool.QueryRow(ctx, `insert into events
		(issue_key, type, actor, payload, notify, seq, copied_project_keys)
		values ('HOME-1', 'comment.created', '{"kind":"user","id":"carol"}', '{}', false, 2, '{SOURCE}')
		returning id`).Scan(&second); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `insert into outbox_role_undelivered_notes
		(event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		values ($1, 'reviewer', 'HOME-1', 'comment.created', 1, 'expired', now())`, second)
	const message = "61616161-6161-4161-8161-616161616161"
	changeRow(t, database, `insert into messages (id, issue_key, author, body, copied_project_keys)
		values ($1, 'HOME-1', '{"kind":"system","id":"dispatch-outbox"}', 'earlier summary', '{MOVED}')`, message)
	changeRow(t, database, `insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through)
		values ('carol', $1, 'message', 'HOME', 'HOME-1', now())`, message)
	changeRow(t, database, `insert into messages (issue_key, author, body)
		values ('HOME-1', '{"kind":"user","id":"carol"}', 'ordinary positive control')`)
	if err := database.FillKeys(ctx, discardLog); err != nil {
		t.Fatal(err)
	}
	if record := readKeyFill(t, database, "messages_undelivered_identities"); !record.done {
		t.Fatalf("identity fill is not finished: %+v", record)
	}
	var ordinaryBefore, fillsBefore string
	if err := database.Pool.QueryRow(ctx, `select to_jsonb(t)::text from messages t
		where body = 'ordinary positive control'`).Scan(&ordinaryBefore); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `select jsonb_agg(to_jsonb(t) order by table_name)::text from key_fills t`).Scan(&fillsBefore); err != nil {
		t.Fatal(err)
	}
	for index, payload := range []map[string]any{
		{"id": message}, {"message_id": message},
		{"event_id": first, "role": "reviewer"}, {"event_id": second, "role": "reviewer"},
	} {
		kind := "message.created"
		if index == 1 {
			kind = "message.updated"
		} else if index > 1 {
			kind = "role.undelivered"
		}
		plant(t, database, "events", map[string]any{
			"issue_key": "HOME-1", "type": kind, "actor": map[string]any{"kind": "system", "id": "dispatch-outbox"},
			"payload": payload, "seq": index + 3, "notify": false, "subject_project": "HOME",
			"copied_project_keys": "{MOVED}", "copied_owner_required": false, "copied_parties": "{}",
			"target_project_keys": "{MOVED}", "target_owner_required": false, "target_parties": "{}",
		})
	}
	changeRow(t, database, `update outbox_role_undelivered_notes set message_id = $1, posted_at = now()
		where role = 'reviewer' and event_id = any($2::bigint[])`, message, []int64{second, first})
	taken, repaired, err := database.DrainUndeliveredMarks(ctx)
	if err != nil || taken != 2 || repaired != 1 {
		t.Fatalf("drain took %d marks and repaired %d messages (%v), want 2 and 1", taken, repaired, err)
	}
	var role string
	var ids []int64
	if err := database.Pool.QueryRow(ctx, `select undelivered_role, undelivered_event_ids from messages where id = $1`, message).
		Scan(&role, &ids); err != nil || role != "reviewer" || !slices.Equal(ids, []int64{first, second}) {
		t.Fatalf("repaired identity role=%s ids=%v (%v)", role, ids, err)
	}
	rows, err := database.Pool.Query(ctx, `select target_project_keys from messages where id = $1
		union all select target_project_keys from events
		where type like 'message.%' or type = 'role.undelivered'
		union all select target_project_keys from user_threads where thread_id = $1`, message)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for rows.Next() {
		var projects []string
		if err := rows.Scan(&projects); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		if !slices.Equal(projects, []string{"HOME", "MOVED", "SOURCE"}) {
			t.Errorf("copied protection projects=%v, want [HOME MOVED SOURCE]", projects)
		}
		count++
	}
	rows.Close()
	if err := rows.Err(); err != nil || count != 6 {
		t.Fatalf("read %d repaired rows (%v), want the message, four events and the thread", count, err)
	}
	var ordinaryAfter, fillsAfter string
	if err := database.Pool.QueryRow(ctx, `select to_jsonb(t)::text from messages t
		where body = 'ordinary positive control'`).Scan(&ordinaryAfter); err != nil || ordinaryAfter != ordinaryBefore {
		t.Fatalf("ordinary message changed (%v)\nbefore %s\nafter %s", err, ordinaryBefore, ordinaryAfter)
	}
	if err := database.Pool.QueryRow(ctx, `select jsonb_agg(to_jsonb(t) order by table_name)::text from key_fills t`).Scan(&fillsAfter); err != nil || fillsAfter != fillsBefore {
		t.Fatalf("late marker repair changed key-fill progress (%v)\nbefore %s\nafter %s", err, fillsBefore, fillsAfter)
	}
	if taken, repaired, err := database.DrainUndeliveredMarks(ctx); err != nil || taken != 0 || repaired != 0 {
		t.Fatalf("second drain took %d marks and repaired %d messages (%v), want empty", taken, repaired, err)
	}
}

func TestUndeliveredMarksKeepAMarkCommittedDuringTheDrain(t *testing.T) {
	t.Parallel()
	gate := &undeliveredMarkCommit{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns = 2
		config.ConnConfig.Tracer = gate
	})
	ctx := t.Context()
	event := seedLiveNote(t, database)
	const message = "62626262-6262-4262-8262-626262626262"
	changeRow(t, database, `insert into messages (id, issue_key, author, body)
		values ($1, 'HOME-1', '{"kind":"system","id":"dispatch-outbox"}', 'summary awaiting its mark')`, message)
	changeRow(t, database, `update outbox_role_undelivered_notes set message_id = $2, posted_at = now() where event_id = $1`, event, message)
	var markErr error
	gate.commit = func() {
		_, markErr = database.Pool.Exec(ctx, `insert into live_undelivered_marks_owed (message_id) values ($1)`, message)
	}
	taken, repaired, err := database.DrainUndeliveredMarks(ctx)
	if err != nil || taken != 1 || repaired != 1 || markErr != nil || gate.commit != nil {
		t.Fatalf("overlapping drain took=%d repaired=%d err=%v mark=%v fired=%t", taken, repaired, err, markErr, gate.commit == nil)
	}
	taken, repaired, err = database.DrainUndeliveredMarks(ctx)
	if err != nil || taken != 1 || repaired != 0 {
		t.Fatalf("next drain took=%d repaired=%d (%v), want the newly committed mark consumed", taken, repaired, err)
	}
}

type undeliveredMarkCommit struct{ commit func() }

func (g *undeliveredMarkCommit) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if g.commit != nil && strings.Contains(data.SQL, "delete from public.live_undelivered_marks_owed") {
		commit := g.commit
		g.commit = nil
		commit()
	}
	return ctx
}

func (*undeliveredMarkCommit) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

//nolint:paralleltest // It captures the process-wide default logger through logtest.SetDefault.
func TestUndeliveredMarksRetainUnverifiedSourcesWithoutBlockingLaterMarks(t *testing.T) {
	for _, problem := range []struct {
		name, cause string
	}{
		{"no-notes", "notes"},
		{"different-roles", "role"},
		{"different-issue", "issue"},
		{"empty-role", "role"},
		{"missing-source", "events"},
		{"cross-issue-source", "issue"},
		{"missing-source-issue", "issue"},
		{"pending-source", ""},
		{"pending-note", ""},
		{"partial-identity", "identity"},
		{"wrong-identity", "identity"},
		{"wrong-author", "author"},
		{"missing-author", "author"},
		{"missing-issue", "issue"},
	} {
		t.Run(problem.name, func(t *testing.T) {
			database := openTestStore(t)
			ctx := t.Context()
			event := seedLiveNote(t, database)
			const message = "63636363-6363-4363-8363-636363636363"
			changeRow(t, database, `insert into messages (id, issue_key, author, body)
				values ($1, 'HOME-1', '{"kind":"system","id":"dispatch-outbox"}', 'unverified summary')`, message)
			changeRow(t, database, `update outbox_role_undelivered_notes set message_id = $2, posted_at = now() where event_id = $1`, event, message)
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
					return err
				}
				var statement string
				switch problem.name {
				case "no-notes":
					statement = `update outbox_role_undelivered_notes set message_id = null, posted_at = null`
				case "different-roles":
					statement = `insert into outbox_role_undelivered_notes
						(event_id, role, issue_key, event_type, keeps, reason, window_opened_at, message_id, posted_at)
						select event_id, 'other-role', issue_key, event_type, keeps, reason, window_opened_at, message_id, posted_at
						from outbox_role_undelivered_notes`
				case "different-issue":
					statement = `update outbox_role_undelivered_notes set issue_key = 'HOME-2'`
				case "empty-role":
					statement = `update outbox_role_undelivered_notes set role = ' '`
				case "missing-source":
					statement = `update outbox_role_undelivered_notes set event_id = event_id + 1000000`
				case "cross-issue-source":
					statement = `update events set issue_key = 'HOME-2'`
				case "missing-source-issue":
					statement = `update events set issue_key = null`
				case "pending-source":
					statement = `update events set target_project_keys = null`
				case "pending-note":
					statement = `update outbox_role_undelivered_notes set target_project_keys = null`
				case "partial-identity":
					statement = `update messages set undelivered_event_ids = array[1::bigint]`
				case "wrong-identity":
					statement = `update messages set undelivered_role = 'other-role',
						undelivered_event_ids = array(select event_id from outbox_role_undelivered_notes order by event_id)`
				case "wrong-author":
					statement = `update messages set author = '{"kind":"user","id":"carol"}'`
				case "missing-author":
					statement = `update messages set author = '{}'`
				case "missing-issue":
					statement = `update messages set issue_key = null, target = 'session:recipient'`
				}
				_, err := tx.Exec(ctx, statement)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			const reply = "67676767-6767-4767-8767-676767676767"
			changeRow(t, database, `insert into messages (id, issue_key, target, author, body, in_reply_to, replies_to_quote)
				select $1, issue_key, target, '{"kind":"user","id":"dave"}', 'a reply', id, 'unverified summary' from messages where id = $2`, reply, message)
			changeRow(t, database, `insert into events (issue_key, type, actor, payload, notify, seq)
				select issue_key, 'message.created', author, jsonb_build_object('id', id), false, 7 from messages where id = $1`, message)
			changeRow(t, database, `insert into live_undelivered_marks_owed (message_id)
				select $1::uuid from generate_series(1, $2::integer)`, message, UndeliveredMarksBatch)
			const retained = `select
				(select jsonb_agg(to_jsonb(mark) - 'next_attempt_at' order by id)::text from live_undelivered_marks_owed mark),
				(select to_jsonb(m)::text from messages m where id = $1::uuid)`
			var marksBefore, messageBefore string
			if err := database.Pool.QueryRow(ctx, retained, message).Scan(&marksBefore, &messageBefore); err != nil {
				t.Fatal(err)
			}
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			for _, want := range []int{UndeliveredMarksBatch, 1, 0} {
				before := len(records.Records())
				if taken, repaired, err := database.DrainUndeliveredMarks(ctx); err != nil || taken != want || repaired != 0 {
					t.Fatalf("unverified drain took=%d repaired=%d (%v), want %d pending marks and no repair", taken, repaired, err, want)
				}
				warnings := 0
				for _, record := range records.Records()[before:] {
					if record.Level != slog.LevelWarn {
						continue
					}
					warnings++
					if got := loggedAttr(t, record, "message_id").String(); got != message {
						t.Errorf("warning message_id=%q, want %q", got, message)
					}
					reason := loggedAttr(t, record, "reason").String()
					if problem.cause == "" || !strings.Contains(strings.ToLower(reason), problem.cause) {
						t.Errorf("warning reason=%q, want a cause about %q", reason, problem.cause)
					}
				}
				if got, wantWarning := warnings > 0, want > 0 && problem.cause != ""; got != wantWarning {
					t.Errorf("drain took %d marks and logged %d warnings, want warning=%t", want, warnings, wantWarning)
				}
			}
			var pending int
			if err := database.Pool.QueryRow(ctx, `select count(*) from live_undelivered_marks_owed`).Scan(&pending); err != nil || pending != UndeliveredMarksBatch+1 {
				t.Fatalf("unverified queue has %d marks (%v), want every mark retained", pending, err)
			}
			var marksAfter, messageAfter string
			if err := database.Pool.QueryRow(ctx, retained, message).Scan(&marksAfter, &messageAfter); err != nil || marksAfter != marksBefore || messageAfter != messageBefore {
				t.Fatalf("unverified drain changed retained marks or message (%v)\nmarks before %s\nmarks after %s\nmessage before %s\nmessage after %s",
					err, marksBefore, marksAfter, messageBefore, messageAfter)
			}
			var deferred bool
			if err := database.Pool.QueryRow(ctx, `select bool_and(next_attempt_at > now()) from live_undelivered_marks_owed`).Scan(&deferred); err != nil || !deferred {
				t.Fatalf("retained marks deferred=%t (%v), want every next attempt in the future", deferred, err)
			}
			if problem.name == "pending-source" {
				changeRow(t, database, `update events set target_project_keys = '{SOURCE}' where id = $1`, event)
				changeRow(t, database, `update live_undelivered_marks_owed set next_attempt_at = '-infinity'`)
				if taken, repaired, err := database.DrainUndeliveredMarks(ctx); err != nil || taken != UndeliveredMarksBatch || repaired != 1 {
					t.Fatalf("resolved source took=%d repaired=%d (%v), want a retried repair", taken, repaired, err)
				}
				return
			}

			age := func() {
				changeRow(t, database, `update live_undelivered_marks_owed set next_attempt_at = '-infinity', created_at = now() - $1::interval`, undeliveredMarkPatience)
			}
			everybody := []string{"HOME", "SOURCE", "MOVED", EveryProjectTarget}
			if got := readableUndelivered(t, database, everybody...); got != 3 {
				t.Fatalf("an all-public deployment shows %d of the summary, its reply and its event before the mark ends", got)
			}
			age()
			if problem.name != "pending-note" {
				changeRow(t, database, `insert into live_undelivered_marks_owed (message_id, next_attempt_at) values ($1, 'infinity')`, message)
				if _, repaired, err := database.DrainUndeliveredMarks(ctx); err != nil || repaired != 0 {
					t.Fatalf("drain beside a new mark repaired=%d (%v), want the message kept for a write that explains it", repaired, err)
				}
				age()
			}
			for {
				taken, _, err := database.DrainUndeliveredMarks(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if taken == 0 {
					break
				}
			}
			if err := database.Pool.QueryRow(ctx, `select count(*) from live_undelivered_marks_owed`).Scan(&pending); err != nil {
				t.Fatal(err)
			}
			if problem.cause == "" {
				if pending == 0 {
					t.Fatal("a mark ended while a key of its source was still owed")
				}
				return
			}
			if pending != 0 {
				t.Fatalf("%d marks outlived %s", pending, undeliveredMarkPatience)
			}
			if got := readableUndelivered(t, database, everybody...); got != 3 {
				t.Fatalf("an all-public deployment shows %d of the summary, its reply and its event once the mark ended", got)
			}
			if err := database.FillKeys(ctx, discardLog); err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, `update messages set body = body || ' edited' where id = $1`, message)
			changeRow(t, database, `update projects set visibility = 'private' where key = 'MOVED'`)
			if got := readableUndelivered(t, database, "HOME", "SOURCE", "MOVED"); got != 0 {
				t.Errorf("a member who may not read every project reads %d of the summary, its reply and its event", got)
			}
			if got := readableUndelivered(t, database, everybody...); got != 3 {
				t.Errorf("a member of every project reads %d of the summary, its reply and its event", got)
			}
		})
	}
}

//nolint:paralleltest // It captures the process-wide default logger through logtest.SetDefault.
func readableUndelivered(t *testing.T, database *Store, sees ...string) int {
	t.Helper()
	var readable int
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `select set_config('dispatch.viewer_person', 'dave', true),
			set_config('dispatch.viewer_open', 'true', true), set_config('dispatch.viewer_sees', $1, true)`, strings.Join(sees, ",")); err != nil {
			return err
		}
		return tx.QueryRow(t.Context(), `select (select count(*) from messages) + (select count(*) from events where type = 'message.created')`).Scan(&readable)
	}); err != nil {
		t.Fatal(err)
	}
	return readable
}

func TestUndeliveredMarksDeferALockedMessageAndRepairTheNextOne(t *testing.T) {
	database := openTestStore(t)
	ctx := t.Context()
	event := seedLiveNote(t, database)
	const held = "64646464-6464-4464-8464-646464646464"
	const next = "65656565-6565-4565-8565-656565656565"
	for _, message := range []string{held, next} {
		changeRow(t, database, `insert into messages (id, issue_key, author, body)
			values ($1, 'HOME-1', '{"kind":"system","id":"dispatch-outbox"}', 'summary')`, message)
	}
	changeRow(t, database, `update outbox_role_undelivered_notes set message_id = $2, posted_at = now() where event_id = $1`, event, held)
	changeRow(t, database, `insert into outbox_role_undelivered_notes
		(event_id, role, issue_key, event_type, keeps, reason, window_opened_at, message_id, posted_at)
		values ($1, 'another-role', 'HOME-1', 'comment.created', 1, 'expired', now(), $2, now())`, event, next)
	owner, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Rollback(ctx)
	if _, err := owner.Exec(ctx, `select id from messages where id = $1 for no key update`, held); err != nil {
		t.Fatal(err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	if taken, repaired, err := database.DrainUndeliveredMarks(ctx); err != nil || taken != 2 || repaired != 1 {
		t.Fatalf("locked drain took=%d repaired=%d (%v), want one deferred and one repaired", taken, repaired, err)
	}
	for _, record := range records.Records() {
		if record.Level == slog.LevelWarn {
			t.Errorf("locked message logged a warning: %s", record.Message)
		}
	}
	var queued string
	if err := database.Pool.QueryRow(ctx, `select message_id::text from live_undelivered_marks_owed`).Scan(&queued); err != nil || queued != held {
		t.Fatalf("queue retained %q (%v), want the locked message alone", queued, err)
	}
}

//nolint:paralleltest // It captures the process-wide default logger through logtest.SetDefault.
func TestUndeliveredMarksOfAMissingMessageEnd(t *testing.T) {
	database := openTestStore(t)
	changeRow(t, database, `insert into live_undelivered_marks_owed (message_id) values (gen_random_uuid())`)
	if taken, repaired, err := database.DrainUndeliveredMarks(t.Context()); err != nil || taken != 1 || repaired != 0 {
		t.Fatalf("drain took=%d repaired=%d (%v), want the mark taken with nothing to repair", taken, repaired, err)
	}
	var pending int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from live_undelivered_marks_owed`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("%d marks of a missing message remain (%v)", pending, err)
	}
}

func TestUndeliveredMarksDeferAnOwnerWithoutLockingItsMessage(t *testing.T) {
	database := openTestStore(t)
	ctx := t.Context()
	event := seedLiveNote(t, database)
	plant(t, database, "issues", map[string]any{"key": "HOME-2", "project_key": "HOME", "number": 2})
	var nextEvent int64
	if err := database.Pool.QueryRow(ctx, `insert into events
		(issue_key, type, actor, payload, notify, seq, copied_project_keys)
		values ('HOME-2', 'comment.created', '{"kind":"user","id":"carol"}', '{}', false, 1, '{SOURCE}')
		returning id`).Scan(&nextEvent); err != nil {
		t.Fatal(err)
	}
	const held = "72727272-7272-4272-8272-727272727272"
	const next = "73737373-7373-4373-8373-737373737373"
	for _, row := range []struct {
		id, issue string
		event     int64
	}{
		{held, "HOME-1", event},
		{next, "HOME-2", nextEvent},
	} {
		changeRow(t, database, `insert into messages (id, issue_key, author, body)
			values ($1, $2, '{"kind":"system","id":"dispatch-outbox"}', 'summary')`, row.id, row.issue)
		changeRow(t, database, `insert into outbox_role_undelivered_notes
			(event_id, role, issue_key, event_type, keeps, reason, window_opened_at, message_id, posted_at)
			values ($1, 'owner-test', $2, 'comment.created', 1, 'expired', now(), $3, now())`, row.event, row.issue, row.id)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if err := LockOwner(ctx, holder, IssueOwner("HOME-1")); err != nil {
		t.Fatal(err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	if taken, repaired, err := database.DrainUndeliveredMarks(ctx); err != nil || taken != 2 || repaired != 1 {
		t.Fatalf("owner-held drain took=%d repaired=%d (%v), want one deferred and one repaired", taken, repaired, err)
	}
	for _, record := range records.Records() {
		if record.Level == slog.LevelWarn {
			t.Errorf("held owner logged a warning: %s", record.Message)
		}
	}
	if _, err := holder.Exec(ctx, `select id from messages where id = $1 for no key update nowait`, held); err != nil {
		t.Fatalf("deferred owner acquired its message row: %v", err)
	}
	var queued string
	if err := database.Pool.QueryRow(ctx, `select message_id::text from live_undelivered_marks_owed`).Scan(&queued); err != nil || queued != held {
		t.Fatalf("owner-held queue retained %q (%v), want held message alone", queued, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update live_undelivered_marks_owed set next_attempt_at = '-infinity'`)
	if taken, repaired, err := database.DrainUndeliveredMarks(ctx); err != nil || taken != 1 || repaired != 1 {
		t.Fatalf("released-owner drain took=%d repaired=%d (%v), want the pending message repaired", taken, repaired, err)
	}
}
