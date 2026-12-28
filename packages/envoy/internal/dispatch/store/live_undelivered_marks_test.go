package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
)

func TestUndeliveredMarksRepairAfterTheIdentityFillFinished(t *testing.T) {
	t.Parallel()
	gate := &undeliveredMarkCommit{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = gate
	})
	keylesstest.DropConstraints(t, database.Pool)
	ctx := t.Context()
	first := seedLiveNote(t, database)
	var second int64
	if err := database.Pool.QueryRow(ctx, `insert into events
		(issue_key, type, actor, payload, notify, seq, copied_project_keys, copied_owner_required, copied_parties)
		values ('HOME-1', 'comment.created', '{"kind":"user","id":"carol"}', '{}', false, 2, '{SOURCE}', true, '{person:carol}')
		returning id`).Scan(&second); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `insert into outbox_role_undelivered_notes
		(event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		values ($1, 'reviewer', 'HOME-1', 'comment.created', 1, 'expired', now())`, second)
	const message = "61616161-6161-4161-8161-616161616161"
	changeRow(t, database, `insert into messages (id, issue_key, author, body, copied_project_keys, copied_owner_required, copied_parties)
		values ($1, 'HOME-1', '{"kind":"system","id":"dispatch-outbox"}', 'earlier summary', '{MOVED}', true, '{person:carol}')`, message)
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
			"copied_project_keys": "{MOVED}", "copied_owner_required": true, "copied_parties": "{person:carol}",
			"target_project_keys": "{MOVED}", "target_owner_required": true, "target_parties": "{person:carol}",
		})
	}
	changeRow(t, database, `update outbox_role_undelivered_notes set message_id = $1, posted_at = now()
		where role = 'reviewer' and event_id = any($2::bigint[])`, message, []int64{second, first})
	gate.watchOwners = true
	taken, repaired, err := database.DrainUndeliveredMarks(ctx)
	gate.watchOwners = false
	if err != nil || taken != 2 || repaired != 1 {
		t.Fatalf("drain took %d marks and repaired %d messages (%v), want 2 and 1", taken, repaired, err)
	}
	if !gate.messageLockStarted || gate.ownerAttempts != 1 || gate.lateOwnerAttempts != 0 {
		t.Fatalf("drain message lock started=%t owner attempts=%d after item rows=%d, want true, 1 and 0",
			gate.messageLockStarted, gate.ownerAttempts, gate.lateOwnerAttempts)
	}
	var role string
	var ids []int64
	if err := database.Pool.QueryRow(ctx, `select undelivered_role, undelivered_event_ids from messages where id = $1`, message).
		Scan(&role, &ids); err != nil || role != "reviewer" || !slices.Equal(ids, []int64{first, second}) {
		t.Fatalf("repaired identity role=%s ids=%v (%v)", role, ids, err)
	}
	rows, err := database.Pool.Query(ctx, `select target_project_keys, case when target_owner_required then target_parties end from messages where id = $1
		union all select target_project_keys, case when target_owner_required then target_parties end from events
		where type like 'message.%' or type = 'role.undelivered'`, message)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for rows.Next() {
		var projects, parties []string
		if err := rows.Scan(&projects, &parties); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		if !slices.Equal(projects, []string{"HOME", "MOVED", "SOURCE"}) || !slices.Equal(parties, []string{"person:carol"}) {
			t.Errorf("copied protection projects=%v parties=%v, want [HOME MOVED SOURCE] [person:carol]", projects, parties)
		}
		count++
	}
	rows.Close()
	if err := rows.Err(); err != nil || count != 5 {
		t.Fatalf("read %d repaired rows (%v), want the message and four events", count, err)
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
	keylesstest.DropConstraints(t, database.Pool)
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

type undeliveredMarkCommit struct {
	commit             func()
	watchOwners        bool
	messageLockStarted bool
	ownerAttempts      int
	lateOwnerAttempts  int
}

func (g *undeliveredMarkCommit) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if g.watchOwners {
		if strings.Contains(data.SQL, "public.owner_lock(") {
			g.ownerAttempts++
			if g.messageLockStarted {
				g.lateOwnerAttempts++
			}
		}
		if strings.Contains(data.SQL, "from public.messages where id = $1::uuid for no key update nowait") {
			g.messageLockStarted = true
		}
	}
	if g.commit != nil && strings.Contains(data.SQL, "delete from public.live_undelivered_marks_owed") {
		commit := g.commit
		g.commit = nil
		commit()
	}
	return ctx
}

func (*undeliveredMarkCommit) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestUndeliveredMarksRetainUnverifiedSourcesWithoutBlockingLaterMarks(t *testing.T) {
	t.Parallel()
	for _, problem := range []string{"no-notes", "different-roles", "different-issue", "missing-source", "pending-source", "pending-note", "partial-identity", "wrong-author", "missing-message"} {
		t.Run(problem, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			keylesstest.DropConstraints(t, database.Pool)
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
				switch problem {
				case "no-notes":
					statement = `update outbox_role_undelivered_notes set message_id = null, posted_at = null`
				case "different-roles":
					statement = `insert into outbox_role_undelivered_notes
						(event_id, role, issue_key, event_type, keeps, reason, window_opened_at, message_id, posted_at)
						select event_id, 'other-role', issue_key, event_type, keeps, reason, window_opened_at, message_id, posted_at
						from outbox_role_undelivered_notes`
				case "different-issue":
					statement = `update outbox_role_undelivered_notes set issue_key = 'HOME-2'`
				case "missing-source":
					statement = `update outbox_role_undelivered_notes set event_id = event_id + 1000000`
				case "pending-source":
					statement = `update events set target_project_keys = null`
				case "pending-note":
					statement = `update outbox_role_undelivered_notes set target_project_keys = null`
				case "partial-identity":
					statement = `update messages set undelivered_event_ids = array[1::bigint]`
				case "wrong-author":
					statement = `update messages set author = '{"kind":"user","id":"carol"}'`
				case "missing-message":
					statement = `delete from messages`
				}
				_, err := tx.Exec(ctx, statement)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, `insert into live_undelivered_marks_owed (message_id)
				select $1::uuid from generate_series(1, $2::integer)`, message, UndeliveredMarksBatch)
			for _, want := range []int{UndeliveredMarksBatch, 1, 0} {
				if taken, repaired, err := database.DrainUndeliveredMarks(ctx); err != nil || taken != want || repaired != 0 {
					t.Fatalf("unverified drain took=%d repaired=%d (%v), want %d pending marks and no repair", taken, repaired, err, want)
				}
			}
			var pending int
			if err := database.Pool.QueryRow(ctx, `select count(*) from live_undelivered_marks_owed`).Scan(&pending); err != nil || pending != UndeliveredMarksBatch+1 {
				t.Fatalf("unverified queue has %d marks (%v), want every mark retained", pending, err)
			}
			if problem == "pending-source" {
				changeRow(t, database, `update events set target_project_keys = '{SOURCE}' where id = $1`, event)
				changeRow(t, database, `update live_undelivered_marks_owed set next_attempt_at = '-infinity'`)
				if taken, repaired, err := database.DrainUndeliveredMarks(ctx); err != nil || taken != UndeliveredMarksBatch || repaired != 1 {
					t.Fatalf("resolved source took=%d repaired=%d (%v), want a retried repair", taken, repaired, err)
				}
			}
		})
	}
}

func TestUndeliveredMarksDeferALockedMessageAndRepairTheNextOne(t *testing.T) {
	t.Parallel()
	for _, lock := range []string{"message", "owner"} {
		t.Run(lock, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			keylesstest.DropConstraints(t, database.Pool)
			ctx := t.Context()
			event := seedLiveNote(t, database)
			plant(t, database, "issues", map[string]any{"key": "HOME-2", "project_key": "HOME", "number": 2})
			const held = "64646464-6464-4464-8464-646464646464"
			const next = "65656565-6565-4565-8565-656565656565"
			nextIssue := "HOME-1"
			if lock == "owner" {
				nextIssue = "HOME-2"
			}
			for index, message := range []string{held, next} {
				issue := "HOME-1"
				if index == 1 {
					issue = nextIssue
				}
				changeRow(t, database, `insert into messages (id, issue_key, author, body)
					values ($1, $2, '{"kind":"system","id":"dispatch-outbox"}', 'summary')`, message, issue)
			}
			var nextEvent int64
			if err := database.Pool.QueryRow(ctx, `insert into events
				(issue_key, type, actor, payload, notify, seq, copied_project_keys, copied_owner_required, copied_parties)
				values ($1, 'comment.created', '{"kind":"user","id":"carol"}', '{}', false, 2, '{SOURCE}', true, '{person:carol}')
				returning id`, nextIssue).Scan(&nextEvent); err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, `update outbox_role_undelivered_notes set message_id = $2, posted_at = now() where event_id = $1`, event, held)
			changeRow(t, database, `insert into outbox_role_undelivered_notes
				(event_id, role, issue_key, event_type, keeps, reason, window_opened_at, message_id, posted_at)
				values ($1, 'another-role', $3, 'comment.created', 1, 'expired', now(), $2, now())`, nextEvent, next, nextIssue)
			owner, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Rollback(ctx)
			if lock == "owner" {
				if err := LockOwner(ctx, owner, IssueOwner("HOME-1")); err != nil {
					t.Fatal(err)
				}
			} else if _, err := owner.Exec(ctx, `select id from messages where id = $1 for no key update`, held); err != nil {
				t.Fatal(err)
			}
			if taken, repaired, err := database.DrainUndeliveredMarks(ctx); err != nil || taken != 2 || repaired != 1 {
				t.Fatalf("locked drain took=%d repaired=%d (%v), want one deferred and one repaired", taken, repaired, err)
			}
			var queued string
			if err := database.Pool.QueryRow(ctx, `select message_id::text from live_undelivered_marks_owed`).Scan(&queued); err != nil || queued != held {
				t.Fatalf("queue retained %q (%v), want the locked message alone", queued, err)
			}
			var untouched bool
			if err := database.Pool.QueryRow(ctx, `select undelivered_role is null and undelivered_event_ids is null
				from messages where id = $1`, held).Scan(&untouched); err != nil || !untouched {
				t.Fatalf("deferred message identity changed: untouched=%t (%v)", untouched, err)
			}
			if err := owner.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, `update live_undelivered_marks_owed set next_attempt_at = '-infinity'`)
			if taken, repaired, err := database.DrainUndeliveredMarks(ctx); err != nil || taken != 1 || repaired != 1 {
				t.Fatalf("released drain took=%d repaired=%d (%v), want the deferred message repaired", taken, repaired, err)
			}
		})
	}
}

func TestUndeliveredMarksDeferAnOwnerWithoutLockingItsMessage(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	keylesstest.DropConstraints(t, database.Pool)
	ctx := t.Context()
	event := seedLiveNote(t, database)
	plant(t, database, "issues", map[string]any{"key": "HOME-2", "project_key": "HOME", "number": 2})
	var nextEvent int64
	if err := database.Pool.QueryRow(ctx, `insert into events
		(issue_key, type, actor, payload, notify, seq, copied_project_keys, copied_owner_required, copied_parties)
		values ('HOME-2', 'comment.created', '{"kind":"user","id":"carol"}', '{}', false, 1, '{SOURCE}', true, '{person:carol}')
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
	if taken, repaired, err := database.DrainUndeliveredMarks(ctx); err != nil || taken != 2 || repaired != 1 {
		t.Fatalf("owner-held drain took=%d repaired=%d (%v), want one deferred and one repaired", taken, repaired, err)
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
