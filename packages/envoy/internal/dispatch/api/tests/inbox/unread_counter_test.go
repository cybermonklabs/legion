//go:build testhooks

package inbox_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	frozenClear = `
			insert into user_agent_state (login, session_id, cleared_before)
			values ($1, $2, least($3::timestamptz, now()))
			on conflict (login, session_id) do update set cleared_before = excluded.cleared_before
		`
	frozenReplyRead = `
			insert into user_agent_reply_read (login, session_id, reply_id)
			select $1, $2, wanted.id
			from unnest($3::uuid[]) with ordinality as wanted(id, position)
			where not exists (
				select 1 from messages
				join user_agent_read on user_agent_read.login = $1 and user_agent_read.session_id = $2
				where messages.id = wanted.id and messages.created_at <= user_agent_read.read_through
			)
			order by wanted.position
			on conflict do nothing
		`
	frozenPruneReplies = `
	with locked as materialized (
		select user_agent_reply_read.reply_id
		from user_agent_reply_read, messages, user_agent_read
		where user_agent_reply_read.login = $1 and user_agent_reply_read.session_id = any($2::text[])
		  and user_agent_read.login = $1 and user_agent_read.session_id = user_agent_reply_read.session_id
		  and messages.id = user_agent_reply_read.reply_id
		  and messages.created_at <= user_agent_read.read_through
		order by user_agent_reply_read.reply_id
		for no key update of user_agent_reply_read
	)
	delete from user_agent_reply_read
	using locked
	where user_agent_reply_read.login = $1 and user_agent_reply_read.reply_id = locked.reply_id`
)

type counterRow struct {
	name  string
	moves []apitest.UnreadPair
	setup func(t *testing.T, rig *testserver.CounterRig)
	write func(t *testing.T, rig *testserver.CounterRig)
}

var counterSeeded = []string{listseed.Login(0), listseed.SessionID(1)}

func counterMessageRows() []counterRow {
	ctx := context.Background()
	update := func(t *testing.T, rig *testserver.CounterRig, statement string, arguments ...any) {
		t.Helper()
		if tag, err := rig.Database.Pool.Exec(ctx, statement, arguments...); err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("%s: %d rows, %v", apitest.OneLine(statement), tag.RowsAffected(), err)
		}
	}
	beforeTheMark := func(rig *testserver.CounterRig) time.Time { return rig.AliceReply.CreatedAt.Add(-time.Millisecond) }
	return []counterRow{
		{
			name: "a person's direct message (api/messages.go)",
			write: func(t *testing.T, rig *testserver.CounterRig) {
				rig.Send(t, "alice", "Another question?")
			},
		},
		{
			name:  "a session's reply to a direct message (api/message_delivery.go)",
			moves: apitest.MovedPairs("alice", apitest.CounterSession),
			setup: func(t *testing.T, rig *testserver.CounterRig) { rig.Extra = rig.Send(t, "alice", "A second question?") },
			write: func(t *testing.T, rig *testserver.CounterRig) { rig.Reply(t, rig.Extra.ID, "A second answer.") },
		},
		{
			name:  "a session's follow-up, threaded under its first reply (api/message_delivery.go)",
			moves: apitest.MovedPairs("alice", apitest.CounterSession),
			write: func(t *testing.T, rig *testserver.CounterRig) { rig.Reply(t, rig.AliceRoot.ID, "And one more thing.") },
		},
		{
			name: "a session's reply in a conversation the person muted, which is recorded as read (migration 20261229043146)",
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				update(t, rig, `insert into user_agent_thread_dismissed (login, message_id, dismissed_at, muted) values ('alice', $1, now(), true)`, rig.AliceRoot.ID)
			},
			write: func(t *testing.T, rig *testserver.CounterRig) { rig.Reply(t, rig.AliceRoot.ID, "And one last thing.") },
		},
		{
			name:  "a session's reply under a chain of 65 of the person's own replies to her direct message",
			moves: apitest.MovedPairs("alice", apitest.CounterSession),
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				at := rig.Now(t)
				parent := rig.AliceRoot.ID
				for range 65 {
					id := uuid.NewString()
					if _, err := rig.Database.Pool.Exec(context.Background(), apitest.FrozenInsertMessage, id, nil,
						[]byte(`{"kind":"user","id":"alice"}`), "And another thing.", "session:"+apitest.CounterSession, parent, nil, nil, nil, at); err != nil {
						t.Fatalf("insert alice's reply under %s: %v", parent, err)
					}
					parent = id
				}
				rig.Extra = model.Message{ID: parent}
			},
			write: func(t *testing.T, rig *testserver.CounterRig) {
				apitest.InsertReplyAs(t, rig.Database.Pool, rig.Extra, rig.Now(t))
			},
		},
		{
			name:  "a broadcast's copy (api/broadcasts.go), and the session's reply to it",
			moves: apitest.MovedPairs("alice", apitest.CounterSession),
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				response := apitest.PostBroadcast(t, rig.Handler, map[string]any{
					"body": "Report status.", "delivery": "aside", "session_ids": []string{apitest.CounterSession},
				}, "alice")
				apitest.WantStatus(t, "alice's broadcast", response, http.StatusCreated)
				created := apitest.DecodeBody[apitest.BroadcastResponse](t, response)
				if len(created.Recipients) != 1 {
					t.Fatalf("the broadcast reached %d sessions, want s1 alone: %s", len(created.Recipients), response.Body.String())
				}
				rig.Extra = created.Recipients[0].Message
			},
			write: func(t *testing.T, rig *testserver.CounterRig) { rig.Reply(t, rig.Extra.ID, "Status: green.") },
		},
		{
			name:  "a person's own reply in a session's thread, which marks the thread's unread replies read (api/messages.go, ownAgentReplyMarksRead)",
			moves: apitest.MovedPairs("alice", apitest.CounterSession),
			write: func(t *testing.T, rig *testserver.CounterRig) {
				rig.Send(t, "alice", "Thanks.", "in_reply_to", rig.AliceReply.ID)
			},
		},
		{
			name:  "the end-to-end seed's setCreatedAt moving a reply from after the read mark to before it",
			moves: apitest.MovedPairs("alice", apitest.CounterSession),
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				rig.PutState(t, "alice", map[string]any{"read_through": apiform.Timestamp(beforeTheMark(rig))})
			},
			write: func(t *testing.T, rig *testserver.CounterRig) {
				update(t, rig, frozenSetMessageCreated, apiform.Timestamp(beforeTheMark(rig).Add(-time.Minute)), rig.AliceReply.ID)
			},
		},
		{
			name:  "the end-to-end seed's setCreatedAt moving a reply from before the read mark to after it",
			moves: apitest.MovedPairs("alice", apitest.CounterSession),
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				rig.PutState(t, "alice", map[string]any{"read_through": apiform.Timestamp(rig.AliceReply.CreatedAt)})
			},
			write: func(t *testing.T, rig *testserver.CounterRig) {
				update(t, rig, frozenSetMessageCreated, apiform.Timestamp(rig.AliceReply.CreatedAt.Add(time.Minute)), rig.AliceReply.ID)
			},
		},
		{
			name:  "an update of a reply's author, from its session to a person",
			moves: apitest.MovedPairs("alice", apitest.CounterSession),
			write: func(t *testing.T, rig *testserver.CounterRig) {
				update(t, rig, `update messages set author = '{"kind":"user","id":"alice"}'::jsonb where id = $1::uuid`, rig.AliceReply.ID)
			},
		},
		{
			name:  "an update of a reply's in_reply_to, to another person's direct message",
			moves: apitest.MovedPairs("alice", apitest.CounterSession, "bob", apitest.CounterSession),
			write: func(t *testing.T, rig *testserver.CounterRig) {
				update(t, rig, `update messages set in_reply_to = $2::uuid where id = $1::uuid`, rig.AliceReply.ID, rig.BobRoot.ID)
			},
		},
		{
			name:  "an update of a reply's in_reply_to, to a reply under it",
			moves: apitest.MovedPairs("alice", apitest.CounterSession),
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				rig.Extra = model.Message{ID: apitest.InsertReplyAs(t, rig.Database.Pool, rig.AliceReply, rig.Now(t))}
			},
			write: func(t *testing.T, rig *testserver.CounterRig) {
				update(t, rig, `update messages set in_reply_to = $2::uuid where id = $1::uuid`, rig.AliceReply.ID, rig.Extra.ID)
			},
		},
		{
			name:  "an update of a direct message's target, to another session",
			moves: apitest.MovedPairs("alice", apitest.CounterSession, "alice", "s2"),
			write: func(t *testing.T, rig *testserver.CounterRig) {
				update(t, rig, `update messages set target = 'session:s2' where id = $1::uuid`, rig.AliceRoot.ID)
			},
		},
		{
			name:  "an update giving a direct message an issue",
			moves: apitest.MovedPairs("alice", apitest.CounterSession),
			write: func(t *testing.T, rig *testserver.CounterRig) {
				update(t, rig, `update messages set issue_key = $2 where id = $1::uuid`, rig.AliceRoot.ID, listseed.BigIssue)
			},
		},
		{
			name: "a message id update refused by its ordinary block state foreign key",
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				rig.Extra = model.Message{ID: apitest.InsertReplyAs(t, rig.Database.Pool, rig.AliceRoot, rig.Now(t))}
			},
			write: func(t *testing.T, rig *testserver.CounterRig) {
				var pgErr *pgconn.PgError
				_, err := rig.Database.Pool.Exec(ctx, `update messages set id = $2::uuid where id = $1::uuid`, rig.Extra.ID, uuid.NewString())
				if !errors.As(err, &pgErr) || pgErr.Code != "23503" || pgErr.ConstraintName != "message_block_state_message_id_fkey" {
					t.Fatalf("change an ordinarily inserted message's id: %v, want SQLSTATE 23503 from message_block_state_message_id_fkey", err)
				}
			},
		},
		{
			name:  "a message id update after deleting its block state leaves its old read on the missing id",
			moves: apitest.MovedPairs("alice", apitest.CounterSession),
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				rig.Extra = model.Message{ID: apitest.InsertReplyAs(t, rig.Database.Pool, rig.AliceRoot, rig.Now(t))}
				if _, err := rig.Database.Pool.Exec(ctx, frozenReplyRead, "alice", apitest.CounterSession, []string{rig.Extra.ID}); err != nil {
					t.Fatalf("read the reply under its original id: %v", err)
				}
			},
			write: func(t *testing.T, rig *testserver.CounterRig) {
				tx := apitest.BeginRowTx(t, rig.Database)
				if tag, err := tx.Exec(ctx, `delete from message_block_state where message_id = $1::uuid`, rig.Extra.ID); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("delete the reply's block state: %d rows, %v", tag.RowsAffected(), err)
				}
				if tag, err := tx.Exec(ctx, `update messages set id = $2::uuid where id = $1::uuid`, rig.Extra.ID, uuid.NewString()); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("change the reply's id without dropping any foreign key: %d rows, %v", tag.RowsAffected(), err)
				}
				apitest.CommitTx(t, tx, "the message's new id")
			},
		},
		{
			name:  "a message id update after deleting its block state publishes an id already marked read while missing",
			moves: apitest.MovedPairs("alice", apitest.CounterSession),
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				rig.Extra = model.Message{ID: apitest.InsertReplyAs(t, rig.Database.Pool, rig.AliceRoot, rig.Now(t))}
			},
			write: func(t *testing.T, rig *testserver.CounterRig) {
				published := uuid.NewString()
				if _, err := rig.Database.Pool.Exec(ctx, frozenReplyRead, "alice", apitest.CounterSession, []string{published}); err != nil {
					t.Fatalf("read the reply's still-missing new id: %v", err)
				}
				tx := apitest.BeginRowTx(t, rig.Database)
				if tag, err := tx.Exec(ctx, `delete from message_block_state where message_id = $1::uuid`, rig.Extra.ID); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("delete the reply's block state: %d rows, %v", tag.RowsAffected(), err)
				}
				if tag, err := tx.Exec(ctx, `update messages set id = $2::uuid where id = $1::uuid`, rig.Extra.ID, published); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("publish the reply under its new id without dropping any foreign key: %d rows, %v", tag.RowsAffected(), err)
				}
				apitest.CommitTx(t, tx, "publication of the message's previously missing id")
			},
		},
		{
			name:  "a delete of an unread reply",
			moves: apitest.MovedPairs(counterSeeded...),
			write: func(t *testing.T, rig *testserver.CounterRig) {
				update(t, rig, `delete from messages where id = $1::uuid`, listseed.ID(listseed.Login(0)+"/answer", 1))
			},
		},
		{
			name:  "a delete of a direct message and its thread in one statement",
			moves: apitest.MovedPairs(counterSeeded...),
			write: func(t *testing.T, rig *testserver.CounterRig) {
				prefix := listseed.Login(0) + "/"
				update(t, rig, `delete from messages where id = any($1::uuid[])`,
					[]string{listseed.ID(prefix+"root", 3), listseed.ID(prefix+"answer", 3), listseed.ID(prefix+"own-reply", 3)})
			},
		},
		{
			name:  "a delete of a person's own reply and the session's reply under it, leaving the direct message",
			moves: apitest.MovedPairs("alice", apitest.CounterSession),
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				rig.Extra = model.Message{ID: uuid.NewString()}
				if _, err := rig.Database.Pool.Exec(context.Background(), apitest.FrozenInsertMessage, rig.Extra.ID, nil,
					[]byte(`{"kind":"user","id":"alice"}`), "And another thing.", "session:"+apitest.CounterSession,
					rig.AliceRoot.ID, nil, nil, nil, rig.Now(t)); err != nil {
					t.Fatalf("insert alice's own reply under her direct message: %v", err)
				}
				apitest.InsertReplyAs(t, rig.Database.Pool, rig.Extra, rig.Now(t))
			},
			write: func(t *testing.T, rig *testserver.CounterRig) {
				update(t, rig, `delete from messages where id = $1::uuid or in_reply_to = $1::uuid`, rig.Extra.ID)
			},
		},
		{
			name:  "the end-to-end reset's delete of every message and every mark (seed.ts)",
			moves: apitest.MovedPairs(append([]string{"alice", apitest.CounterSession, "bob", apitest.CounterSession}, counterSeeded...)...),
			write: func(t *testing.T, rig *testserver.CounterRig) {
				apitest.ResetDelete(t, rig.Database, "messages", "user_agent_state", "user_agent_pin", "user_agent_read", "user_agent_reply_read", "user_agent_thread_dismissed")
			},
		},
		{
			name:  "a truncate of messages",
			moves: apitest.MovedPairs(append([]string{"alice", apitest.CounterSession, "bob", apitest.CounterSession}, counterSeeded...)...),
			write: func(t *testing.T, rig *testserver.CounterRig) {
				apitest.ExecAll(t, rig.Database.Pool, "truncate messages", `truncate messages cascade`)
			},
		},
	}
}

func counterMarkRows() []counterRow {
	alice := apitest.MovedPairs("alice", apitest.CounterSession)
	return []counterRow{
		{
			name:  "a read mark (PUT /api/v1/me/agents/{session_id}/state, writeUserAgentStateIn)",
			moves: alice,
			write: func(t *testing.T, rig *testserver.CounterRig) {
				rig.PutState(t, "alice", map[string]any{"read_through": apiform.Timestamp(rig.Now(t))})
			},
		},
		{
			name:  "a Clear (PUT /api/v1/me/agents/{session_id}/state, writeUserAgentStateIn)",
			moves: alice,
			write: func(t *testing.T, rig *testserver.CounterRig) {
				rig.PutState(t, "alice", map[string]any{"cleared_before": apiform.Timestamp(rig.Now(t))})
			},
		},
		{
			name:  "a reply read by id (PUT /api/v1/me/agents/{session_id}/state's read_replies)",
			moves: alice,
			write: func(t *testing.T, rig *testserver.CounterRig) {
				rig.PutState(t, "alice", map[string]any{"read_replies": []string{rig.AliceReply.ID}})
			},
		},
		{
			name:  "a reply read by id under the session that wrote it, in a thread to another session (PUT /api/v1/me/agents/s2/state's read_replies)",
			moves: alice,
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				rig.Extra = model.Message{ID: uuid.NewString()}
				if _, err := rig.Database.Pool.Exec(context.Background(), apitest.FrozenInsertMessage, rig.Extra.ID, nil, apitest.SessionActorJSON("s2"),
					"A successor answers.", "session:"+apitest.CounterSession, rig.AliceRoot.ID, nil, nil, nil, rig.Now(t)); err != nil {
					t.Fatalf("insert s2's reply under alice's message to s1: %v", err)
				}
			},
			write: func(t *testing.T, rig *testserver.CounterRig) {
				apitest.WantStatus(t, "alice's state of s2", apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v1/me/agents/s2/state",
					map[string]any{"read_replies": []string{rig.Extra.ID}}, "alice"), http.StatusOK)
			},
		},
		{
			name:  "a reply-read key update to an unused reply id",
			moves: alice,
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				if _, err := rig.Database.Pool.Exec(context.Background(), frozenReplyRead, "alice", apitest.CounterSession, []string{rig.AliceReply.ID}); err != nil {
					t.Fatalf("read alice's reply by id: %v", err)
				}
			},
			write: func(t *testing.T, rig *testserver.CounterRig) {
				if tag, err := rig.Database.Pool.Exec(context.Background(), `
					update user_agent_reply_read set reply_id = $2::uuid where login = 'alice' and reply_id = $1::uuid`,
					rig.AliceReply.ID, uuid.NewString()); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("move alice's reply read to an unused id: %d rows, %v", tag.RowsAffected(), err)
				}
			},
		},
		{
			name:  "a reply-read key update to another pair's reply id",
			moves: apitest.MovedPairs("alice", apitest.CounterSession, "alice", "s2"),
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				root := rig.Send(t, "alice", "A question for the other session?")
				if _, err := rig.Database.Pool.Exec(context.Background(), `update messages set target = 'session:s2' where id = $1::uuid`, root.ID); err != nil {
					t.Fatalf("target alice's second thread at s2: %v", err)
				}
				rig.Extra = model.Message{ID: apitest.InsertReplyAs(t, rig.Database.Pool, root, rig.Now(t))}
				if _, err := rig.Database.Pool.Exec(context.Background(), frozenReplyRead, "alice", apitest.CounterSession, []string{rig.AliceReply.ID}); err != nil {
					t.Fatalf("read alice's reply from s1: %v", err)
				}
			},
			write: func(t *testing.T, rig *testserver.CounterRig) {
				if tag, err := rig.Database.Pool.Exec(context.Background(), `
					update user_agent_reply_read set reply_id = $2::uuid where login = 'alice' and reply_id = $1::uuid`,
					rig.AliceReply.ID, rig.Extra.ID); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("move the read from alice/s1 to alice/s2: %d rows, %v", tag.RowsAffected(), err)
				}
			},
		},
		{
			name:  "a reply-read key update transfers both login and reply_id to another reader's pair",
			moves: apitest.MovedPairs("alice", apitest.CounterSession, "bob", apitest.CounterSession),
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				ctx := context.Background()
				if err := rig.Database.Pool.QueryRow(ctx, `select id from messages where in_reply_to = $1::uuid`, rig.BobRoot.ID).Scan(&rig.Extra.ID); err != nil {
					t.Fatalf("find bob's only reply: %v", err)
				}
				if _, err := rig.Database.Pool.Exec(ctx, frozenReplyRead, "alice", apitest.CounterSession, []string{rig.AliceReply.ID}); err != nil {
					t.Fatalf("read alice's reply before transferring the mark: %v", err)
				}
				live := testserver.LiveUnread(t, rig.Database)
				if alice, bob := live[apitest.UnreadPair{Login: "alice", Session: apitest.CounterSession}], live[apitest.UnreadPair{Login: "bob", Session: apitest.CounterSession}]; alice != 0 || bob != 1 {
					t.Fatalf("before transferring the mark, live alice/s1=%d bob/s1=%d, want 0 and 1", alice, bob)
				}
				testserver.RequireUnreadKept(t, rig.Database, "the mark before its login and reply_id both change")
			},
			write: func(t *testing.T, rig *testserver.CounterRig) {
				ctx := context.Background()
				if tag, err := rig.Database.Pool.Exec(ctx, `
					update user_agent_reply_read set login = 'bob', reply_id = $2::uuid
					where login = 'alice' and reply_id = $1::uuid`,
					rig.AliceReply.ID, rig.Extra.ID); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("transfer the reply read from alice's reply to bob's: %d rows, %v", tag.RowsAffected(), err)
				}
				live := testserver.LiveUnread(t, rig.Database)
				if alice, bob := live[apitest.UnreadPair{Login: "alice", Session: apitest.CounterSession}], live[apitest.UnreadPair{Login: "bob", Session: apitest.CounterSession}]; alice != 1 || bob != 0 {
					t.Errorf("after transferring the mark, live alice/s1=%d bob/s1=%d, want 1 and 0", alice, bob)
				}
				var alice, bob int
				if err := rig.Database.Pool.QueryRow(ctx, `
					select coalesce((select unread from user_agent_unread where login = 'alice' and session_id = $1), 0),
					       coalesce((select unread from user_agent_unread where login = 'bob' and session_id = $1), 0)`,
					apitest.CounterSession).Scan(&alice, &bob); err != nil {
					t.Fatalf("read both kept counts after transferring the mark: %v", err)
				}
				if alice != 1 || bob != 0 {
					t.Errorf("after transferring the mark, kept alice/s1=%d bob/s1=%d, want 1 and 0", alice, bob)
				}
			},
		},
		{
			name:  "a reply-read key update changing its login away from the thread's sender",
			moves: alice,
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				if _, err := rig.Database.Pool.Exec(context.Background(), frozenReplyRead, "alice", apitest.CounterSession, []string{rig.AliceReply.ID}); err != nil {
					t.Fatalf("read alice's reply by id: %v", err)
				}
			},
			write: func(t *testing.T, rig *testserver.CounterRig) {
				if tag, err := rig.Database.Pool.Exec(context.Background(), `
					update user_agent_reply_read set login = 'bob' where login = 'alice' and reply_id = $1::uuid`,
					rig.AliceReply.ID); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("change the reply read's login from alice to bob: %d rows, %v", tag.RowsAffected(), err)
				}
			},
		},
		{
			name:  "a reply-read key update changing its login to the thread's sender",
			moves: alice,
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				if _, err := rig.Database.Pool.Exec(context.Background(), frozenReplyRead, "bob", apitest.CounterSession, []string{rig.AliceReply.ID}); err != nil {
					t.Fatalf("store bob's read of alice's reply: %v", err)
				}
			},
			write: func(t *testing.T, rig *testserver.CounterRig) {
				if tag, err := rig.Database.Pool.Exec(context.Background(), `
					update user_agent_reply_read set login = 'alice' where login = 'bob' and reply_id = $1::uuid`,
					rig.AliceReply.ID); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("change the reply read's login from bob to alice: %d rows, %v", tag.RowsAffected(), err)
				}
			},
		},
		{
			name: "a reply-read session_id-only update leaves the thread's count unchanged",
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				if _, err := rig.Database.Pool.Exec(context.Background(), frozenReplyRead, "alice", apitest.CounterSession, []string{rig.AliceReply.ID}); err != nil {
					t.Fatalf("read alice's reply by id: %v", err)
				}
			},
			write: func(t *testing.T, rig *testserver.CounterRig) {
				if tag, err := rig.Database.Pool.Exec(context.Background(), `
					update user_agent_reply_read set session_id = 's2' where login = 'alice' and reply_id = $1::uuid`,
					rig.AliceReply.ID); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("change only the reply read's session_id: %d rows, %v", tag.RowsAffected(), err)
				}
			},
		},
		{
			name:  "a read mark passing a reply read by id, whose row the PUT prunes (pruneAgentReplies)",
			moves: alice,
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				rig.Extra = rig.Reply(t, rig.AliceRoot.ID, "A second reply.")
				rig.PutState(t, "alice", map[string]any{"read_replies": []string{rig.Extra.ID}})
			},
			write: func(t *testing.T, rig *testserver.CounterRig) {
				rig.PutState(t, "alice", map[string]any{"read_through": apiform.Timestamp(rig.Extra.CreatedAt)})
			},
		},
		{
			name:  "a read mark (PATCH /api/v2/me/marks/agent/{id})",
			moves: alice,
			write: func(t *testing.T, rig *testserver.CounterRig) {
				rig.PatchMark(t, map[string]any{"read_through": apiform.Timestamp(rig.Now(t))})
			},
		},
		{
			name:  "a Clear (PATCH /api/v2/me/marks/agent/{id})",
			moves: alice,
			write: func(t *testing.T, rig *testserver.CounterRig) {
				rig.PatchMark(t, map[string]any{"cleared_before": apiform.Timestamp(rig.Now(t))})
			},
		},
		{
			name:  "the Inbox's mark-all (POST /api/v1/me/inbox/read, inboxReadMarkAgentReplies)",
			moves: alice,
			write: func(t *testing.T, rig *testserver.CounterRig) {
				apitest.WantStatus(t, "alice's mark-all", apitest.PostInboxRead(t, rig.Handler, "alice", map[string]any{"read_through": apiform.Timestamp(rig.Now(t))}), http.StatusOK)
			},
		},
		{
			name:  "the Inbox's mark-all pruning a reply read by id that a read mark already covers (inbox_read.go)",
			moves: alice,
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				ctx := context.Background()
				rig.Extra = rig.Reply(t, rig.AliceRoot.ID, "A second reply.")
				if _, err := rig.Database.Pool.Exec(ctx, frozenReplyRead, "alice", apitest.CounterSession, []string{rig.AliceReply.ID}); err != nil {
					t.Fatalf("read the first reply by id: %v", err)
				}
				if _, err := rig.Database.Pool.Exec(ctx, apitest.FrozenReadMark, "alice", apitest.CounterSession, rig.AliceReply.CreatedAt); err != nil {
					t.Fatalf("mark the first reply read: %v", err)
				}
			},
			write: func(t *testing.T, rig *testserver.CounterRig) {
				apitest.WantStatus(t, "alice's mark-all", apitest.PostInboxRead(t, rig.Handler, "alice", map[string]any{"read_through": apiform.Timestamp(rig.Now(t))}), http.StatusOK)
			},
		},
		{
			name:  "the Inbox's dismissal (POST /api/v1/me/inbox/dismiss)",
			moves: alice,
			write: func(t *testing.T, rig *testserver.CounterRig) {
				apitest.DismissThrough(t, rig.Handler, "alice", rig.Now(t), nil)
			},
		},
		{
			name:  "a filtered write of the marks (PATCH /api/v2/me/marks, patchMarksByFilter)",
			moves: alice,
			write: func(t *testing.T, rig *testserver.CounterRig) {
				apitest.WantStatus(t, "alice's filtered marks write", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v2/me/marks", map[string]any{
					"filter": map[string]any{}, "set": map[string]any{"read_through": apiform.Timestamp(rig.Now(t))},
				}, "alice"), http.StatusOK)
			},
		},
		{
			name:  "a direct message whose author another casing spells, as an older image stored it, and the session's reply to it",
			moves: alice,
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				rig.Extra = rig.Send(t, "alice", "Asked under another casing?")
				if _, err := rig.Database.Pool.Exec(context.Background(), `update messages set author = '{"kind":"user","id":"Alice"}'::jsonb where id = $1::uuid`, rig.Extra.ID); err != nil {
					t.Fatalf("spell the message's author Alice: %v", err)
				}
			},
			write: func(t *testing.T, rig *testserver.CounterRig) {
				rig.Reply(t, rig.Extra.ID, "Answered under another casing.")
			},
		},
		{
			name:  "a read mark sent under another casing of the login (aLiCe)",
			moves: alice,
			write: func(t *testing.T, rig *testserver.CounterRig) {
				rig.PutState(t, "aLiCe", map[string]any{"read_through": apiform.Timestamp(rig.Now(t))})
			},
		},
	}
}

func counterFrozenRows() []counterRow {
	ctx := context.Background()
	alice := apitest.MovedPairs("alice", apitest.CounterSession)
	exec := func(t *testing.T, rig *testserver.CounterRig, what, statement string, arguments ...any) {
		t.Helper()
		if tag, err := rig.Database.Pool.Exec(ctx, statement, arguments...); err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("%s in the base build's statement text: %d rows, %v", what, tag.RowsAffected(), err)
		}
	}
	return []counterRow{
		{
			name:  "the base build's insert of a session's reply (frozen message_delivery.go statement)",
			moves: alice,
			write: func(t *testing.T, rig *testserver.CounterRig) {
				apitest.InsertReplyAs(t, rig.Database.Pool, rig.AliceRoot, rig.Now(t))
			},
		},
		{
			name:  "the base build's read mark (frozen state.go statement)",
			moves: alice,
			write: func(t *testing.T, rig *testserver.CounterRig) {
				exec(t, rig, "a read mark", apitest.FrozenReadMark, "alice", apitest.CounterSession, rig.Now(t))
			},
		},
		{
			name:  "the base build's Clear (frozen state.go statement)",
			moves: alice,
			write: func(t *testing.T, rig *testserver.CounterRig) {
				exec(t, rig, "a Clear", frozenClear, "alice", apitest.CounterSession, rig.Now(t))
			},
		},
		{
			name:  "the base build's reply read by id (frozen state.go statement)",
			moves: alice,
			write: func(t *testing.T, rig *testserver.CounterRig) {
				exec(t, rig, "a reply read by id", frozenReplyRead, "alice", apitest.CounterSession, []string{rig.AliceReply.ID})
			},
		},
		{
			name: "the base build's prune of a reply read by id that a read mark covers (frozen pruneAgentReplies)",
			setup: func(t *testing.T, rig *testserver.CounterRig) {
				exec(t, rig, "a reply read by id", frozenReplyRead, "alice", apitest.CounterSession, []string{rig.AliceReply.ID})
				exec(t, rig, "a read mark", apitest.FrozenReadMark, "alice", apitest.CounterSession, rig.AliceReply.CreatedAt)
			},
			write: func(t *testing.T, rig *testserver.CounterRig) {
				exec(t, rig, "the prune", frozenPruneReplies, "alice", []string{apitest.CounterSession})
			},
		},
	}
}

func counterRaceRows() []counterRow {
	return []counterRow{
		{
			name: "a rolled-back reply, whose trigger ran before the rollback",
			write: func(t *testing.T, rig *testserver.CounterRig) {
				tx := apitest.BeginRowTx(t, rig.Database)
				apitest.InsertReplyAs(t, tx, rig.AliceRoot, rig.Now(t))
				apitest.Immediately(t, tx)
				if err := tx.Rollback(context.Background()); err != nil {
					t.Fatalf("roll the reply back: %v", err)
				}
			},
		},
		{
			name:  "two replies to one session committing at once (frozen message_delivery.go statement)",
			moves: apitest.MovedPairs("alice", apitest.CounterSession),
			write: func(t *testing.T, rig *testserver.CounterRig) {
				holder := apitest.BeginRowTx(t, rig.Database)
				apitest.InsertReplyAs(t, holder, rig.AliceRoot, rig.Now(t))
				apitest.Immediately(t, holder)
				var second pgx.Tx
				at := rig.Now(t)
				answered := apitest.RaceBehind(t, rig.Database, holder, "the second reply", func(ctx context.Context, conn *pgx.Conn) error {
					tx, err := conn.Begin(ctx)
					if err != nil {
						return err
					}
					second = tx
					if _, err := tx.Exec(ctx, apitest.FrozenInsertMessage, uuid.NewString(), nil, apitest.SessionActorJSON(apitest.CounterSession),
						"A second reply at once.", "session:"+apitest.CounterSession, rig.AliceReply.ID, nil, nil, nil, at); err != nil {
						return err
					}
					_, err = tx.Exec(ctx, `set constraints all immediate`)
					return err
				})
				apitest.CommitTx(t, holder, "the first reply")
				if err := testwait.Receive(t, "the second reply", answered); err != nil {
					t.Fatalf("the second reply: %v", err)
				}
				apitest.CommitTx(t, second, "the second reply")
			},
		},
		{
			name:  "a write racing the fill (user_agent_unread_fill_batch)",
			moves: apitest.MovedPairs("alice", apitest.CounterSession, "bob", apitest.CounterSession),
			write: func(t *testing.T, rig *testserver.CounterRig) {
				ctx := context.Background()
				apitest.ExecAll(t, rig.Database.Pool, "owe the fill every pair", `delete from user_agent_unread`)
				for passed := (apitest.UnreadPair{}); passed != (apitest.UnreadPair{Login: "alice", Session: apitest.CounterSession}); {
					var taken int
					if err := rig.Database.Pool.QueryRow(ctx, `select user_agent_unread_fill_batch(1)`).Scan(&taken); err != nil {
						t.Fatalf("run a batch of the fill: %v", err)
					}
					if taken != 1 {
						t.Fatalf("the fill took %d pairs before it reached alice's, want 1", taken)
					}
					if err := rig.Database.Pool.QueryRow(ctx, `select login, session_id from user_agent_unread_fill`).Scan(&passed.Login, &passed.Session); err != nil {
						t.Fatalf("read the fill's cursor: %v", err)
					}
				}
				rig.Reply(t, rig.AliceRoot.ID, "Written after the fill passed alice.")
				holder := apitest.BeginRowTx(t, rig.Database)
				apitest.InsertReplyAs(t, holder, rig.BobRoot, rig.Now(t))
				apitest.Immediately(t, holder)
				answered := apitest.RaceBehind(t, rig.Database, holder, "a batch of the fill", func(ctx context.Context, conn *pgx.Conn) error {
					var taken int
					return conn.QueryRow(ctx, `select user_agent_unread_fill_batch(100000)`).Scan(&taken)
				})
				apitest.CommitTx(t, holder, "the reply racing the fill")
				if err := testwait.Receive(t, "the batch of the fill that raced the reply", answered); err != nil {
					t.Fatalf("the batch of the fill that raced the reply: %v", err)
				}
				if _, err := rig.Database.FillUserAgentUnread(ctx); err != nil {
					t.Fatalf("run the boot's fill of the unread counter: %v", err)
				}
			},
		},
	}
}

// TestTheKeptUnreadCountEqualsTheWalkAfterEachWrite: after each writer of the walk's inputs, a pod
// of the older build, a rollback, two replies at once and the fill among them, every person's kept
// count of every session's unread replies is what the conversation window's walk answers
// (unreadDirectRepliesCTE), with a row only where the count is above zero.
func TestTheKeptUnreadCountEqualsTheWalkAfterEachWrite(t *testing.T) {
	t.Parallel()
	t.Run(apitest.AsOfCorpusDeriveRowName, func(t *testing.T) {
		t.Parallel()
		database := apitest.DeriveSmallAsOfCorpus(t)
		live := testserver.LiveUnread(t, database)
		if live[apitest.UnreadPair{Login: "alice", Session: "ses-corpus-2"}] != 1 {
			t.Fatalf("derived corpus live unread = %v, want alice/ses-corpus-2 = 1", live)
		}
		testserver.RequireUnreadKept(t, database, apitest.AsOfCorpusDeriveRowName)
		apitest.RequireFillCursorEmpty(t, database, "user_agent_unread_fill")
	})
	rows := slices.Concat(counterMessageRows(), counterMarkRows(), counterFrozenRows(), counterRaceRows())
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCounterRig(t)
			if row.setup != nil {
				row.setup(t, rig)
			}
			before := testserver.LiveUnread(t, rig.Database)
			row.write(t, rig)
			apitest.RequireMoved(t, before, testserver.LiveUnread(t, rig.Database), apitest.SameCount, row.moves)
			testserver.RequireUnreadKept(t, rig.Database, row.name)
		})
	}
}
