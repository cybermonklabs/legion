package api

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

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const counterSession = "s1"

const (
	frozenInsertMessage = `
			insert into messages (id, issue_key, author, body, target, in_reply_to, replies_to_block, replies_to_quote, replies_to_occurrence, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		`
	frozenClear = `
			insert into user_agent_state (login, session_id, cleared_before)
			values ($1, $2, least($3::timestamptz, now()))
			on conflict (login, session_id) do update set cleared_before = excluded.cleared_before
		`
	frozenReadMark = `
			insert into user_agent_read (login, session_id, read_through)
			values ($1, $2, least($3::timestamptz, now()))
			on conflict (login, session_id) do update set
				read_through = greatest(user_agent_read.read_through, excluded.read_through)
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
	liveUnreadCounts = `
	with recursive` + unreadDirectRepliesCTE + `,
	unread as (
		select session_id, count(*)::int as unread from unread_direct_replies group by session_id
	)
	select session_id, unread from unread`
)

type unreadPair struct{ login, session string }

func (p unreadPair) String() string { return p.login + "/" + p.session }

func sameCount(a, b int) bool { return a == b }

func liveUnread(t *testing.T, database *store.Store) map[unreadPair]int {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select lower(author->>'id') from messages
		where issue_key is null and in_reply_to is null and target like 'session:%' and author->>'kind' = 'user'
		union select lower(login) from user_agent_read
		union select lower(login) from user_agent_state
		union select lower(login) from user_agent_reply_read`)
	if err != nil {
		t.Fatalf("list the people with direct messages or marks: %v", err)
	}
	people, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the people with direct messages or marks: %v", err)
	}
	live := map[unreadPair]int{}
	for _, login := range people {
		counts, err := database.Pool.Query(ctx, liveUnreadCounts, login, login, nil)
		if err != nil {
			t.Fatalf("run the live walk for %s: %v", login, err)
		}
		for counts.Next() {
			var session string
			var unread int
			if err := counts.Scan(&session, &unread); err != nil {
				t.Fatalf("read the live walk for %s: %v", login, err)
			}
			live[unreadPair{login, session}] = unread
		}
		if counts.Close(); counts.Err() != nil {
			t.Fatalf("read the live walk for %s: %v", login, counts.Err())
		}
	}
	return live
}

func requireUnreadKept(t *testing.T, database *store.Store, what string) {
	t.Helper()
	live := liveUnread(t, database)
	rows, err := database.Pool.Query(context.Background(), `select login, session_id, unread from user_agent_unread`)
	if err != nil {
		t.Fatalf("after %s, read user_agent_unread, each person's kept count of each session's unread replies: %v", what, err)
	}
	kept := map[unreadPair]int{}
	for rows.Next() {
		var pair unreadPair
		var unread int
		if err := rows.Scan(&pair.login, &pair.session, &unread); err != nil {
			t.Fatalf("after %s, read user_agent_unread: %v", what, err)
		}
		if unread <= 0 {
			t.Errorf("after %s, user_agent_unread holds a row of %d for %v, where it holds a row only for a count above zero", what, unread, pair)
		}
		kept[pair] = unread
	}
	if rows.Close(); rows.Err() != nil {
		t.Fatalf("after %s, read user_agent_unread: %v", what, rows.Err())
	}
	requireKeptEqualsLive(t, what, agentUnreadTable, kept, live, sameCount)
}

type counterRig struct {
	handler    http.Handler
	database   *store.Store
	aliceRoot  model.Message
	aliceReply model.Message
	bobRoot    model.Message
	extra      model.Message
}

func newCounterRig(t *testing.T) *counterRig {
	t.Helper()
	database, _ := rosterTemplate.open(t)
	live := true
	sent := []map[string]any{}
	listener := sessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, _, _ := newTestServer(t, testServerOptions{store: database, envoyURL: listener.URL})
	rig := &counterRig{handler: handler, database: database}
	rig.aliceRoot = rig.send(t, "alice", "Where is the dashboard?")
	rig.aliceReply = rig.reply(t, rig.aliceRoot.ID, "On it.")
	rig.bobRoot = rig.send(t, "bob", "Where are the logs?")
	rig.reply(t, rig.bobRoot.ID, "Looking.")
	return rig
}

func (rig *counterRig) send(t *testing.T, login, body string, fields ...any) model.Message {
	t.Helper()
	input := map[string]any{"body": body, "delivery": "aside"}
	for index := 0; index+1 < len(fields); index += 2 {
		input[fields[index].(string)] = fields[index+1]
	}
	response := postAgentMessage(t, rig.handler, counterSession, input, login)
	return decodeBody[model.Message](t, wantStatus(t, login+"'s message to s1", response, http.StatusCreated))
}

func (rig *counterRig) reply(t *testing.T, rootID, body string) model.Message {
	t.Helper()
	response := replyTo(t, rig.handler, rootID, body)
	return decodeBody[model.Message](t, wantStatus(t, "s1's reply to "+rootID, response, http.StatusCreated))
}

func (rig *counterRig) putState(t *testing.T, login string, body map[string]any) {
	t.Helper()
	wantStatus(t, login+"'s state of s1", dispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/me/agents/"+counterSession+"/state", body, login), http.StatusOK)
}

func (rig *counterRig) patchMark(t *testing.T, body map[string]any) {
	t.Helper()
	wantStatus(t, "alice's agent mark on s1", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks/agent/"+counterSession, body, "alice"), http.StatusOK)
}

func (rig *counterRig) now(t *testing.T) time.Time {
	t.Helper()
	return databaseNow(t, rig.database.Pool)
}

func insertReplyAs(t *testing.T, runner frozenRunner, parent model.Message, at time.Time) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := runner.Exec(context.Background(), frozenInsertMessage, id, nil, sessionActorJSON(counterSession),
		"Answered as the base build answers.", "session:"+counterSession, parent.ID, nil, nil, nil, at); err != nil {
		t.Fatalf("insert s1's reply under %s in the base build's statement text: %v", parent.ID, err)
	}
	return id
}

func movedPairs(named ...string) []unreadPair {
	moved := make([]unreadPair, 0, len(named)/2)
	for index := 0; index+1 < len(named); index += 2 {
		moved = append(moved, unreadPair{named[index], named[index+1]})
	}
	return moved
}

type counterRow struct {
	name  string
	moves []unreadPair
	setup func(t *testing.T, rig *counterRig)
	write func(t *testing.T, rig *counterRig)
}

var counterSeeded = []string{listseed.Login(0), listseed.SessionID(1)}

func counterMessageRows() []counterRow {
	ctx := context.Background()
	update := func(t *testing.T, rig *counterRig, statement string, arguments ...any) {
		t.Helper()
		if tag, err := rig.database.Pool.Exec(ctx, statement, arguments...); err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("%s: %d rows, %v", oneLine(statement), tag.RowsAffected(), err)
		}
	}
	beforeTheMark := func(rig *counterRig) time.Time { return rig.aliceReply.CreatedAt.Add(-time.Millisecond) }
	return []counterRow{
		{
			name: "a person's direct message (api/messages.go)",
			write: func(t *testing.T, rig *counterRig) {
				rig.send(t, "alice", "Another question?")
			},
		},
		{
			name:  "a session's reply to a direct message (api/message_delivery.go)",
			moves: movedPairs("alice", counterSession),
			setup: func(t *testing.T, rig *counterRig) { rig.extra = rig.send(t, "alice", "A second question?") },
			write: func(t *testing.T, rig *counterRig) { rig.reply(t, rig.extra.ID, "A second answer.") },
		},
		{
			name:  "a session's follow-up, threaded under its first reply (api/message_delivery.go)",
			moves: movedPairs("alice", counterSession),
			write: func(t *testing.T, rig *counterRig) { rig.reply(t, rig.aliceRoot.ID, "And one more thing.") },
		},
		{
			name:  "a session's reply under a chain of 65 of the person's own replies to her direct message",
			moves: movedPairs("alice", counterSession),
			setup: func(t *testing.T, rig *counterRig) {
				at := rig.now(t)
				parent := rig.aliceRoot.ID
				for range 65 {
					id := uuid.NewString()
					if _, err := rig.database.Pool.Exec(context.Background(), frozenInsertMessage, id, nil,
						[]byte(`{"kind":"user","id":"alice"}`), "And another thing.", "session:"+counterSession, parent, nil, nil, nil, at); err != nil {
						t.Fatalf("insert alice's reply under %s: %v", parent, err)
					}
					parent = id
				}
				rig.extra = model.Message{ID: parent}
			},
			write: func(t *testing.T, rig *counterRig) { insertReplyAs(t, rig.database.Pool, rig.extra, rig.now(t)) },
		},
		{
			name:  "a broadcast's copy (api/broadcasts.go), and the session's reply to it",
			moves: movedPairs("alice", counterSession),
			setup: func(t *testing.T, rig *counterRig) {
				response := postBroadcast(t, rig.handler, map[string]any{
					"body": "Report status.", "delivery": "aside", "session_ids": []string{counterSession},
				}, "alice")
				wantStatus(t, "alice's broadcast", response, http.StatusCreated)
				created := decodeBody[broadcastResponse](t, response)
				if len(created.Recipients) != 1 {
					t.Fatalf("the broadcast reached %d sessions, want s1 alone: %s", len(created.Recipients), response.Body.String())
				}
				rig.extra = created.Recipients[0].Message
			},
			write: func(t *testing.T, rig *counterRig) { rig.reply(t, rig.extra.ID, "Status: green.") },
		},
		{
			name:  "a person's own reply in a session's thread, which marks the thread's unread replies read (api/messages.go, ownAgentReplyMarksRead)",
			moves: movedPairs("alice", counterSession),
			write: func(t *testing.T, rig *counterRig) {
				rig.send(t, "alice", "Thanks.", "in_reply_to", rig.aliceReply.ID)
			},
		},
		{
			name:  "the end-to-end seed's setCreatedAt moving a reply from after the read mark to before it",
			moves: movedPairs("alice", counterSession),
			setup: func(t *testing.T, rig *counterRig) {
				rig.putState(t, "alice", map[string]any{"read_through": apiform.Timestamp(beforeTheMark(rig))})
			},
			write: func(t *testing.T, rig *counterRig) {
				update(t, rig, frozenSetMessageCreated, apiform.Timestamp(beforeTheMark(rig).Add(-time.Minute)), rig.aliceReply.ID)
			},
		},
		{
			name:  "the end-to-end seed's setCreatedAt moving a reply from before the read mark to after it",
			moves: movedPairs("alice", counterSession),
			setup: func(t *testing.T, rig *counterRig) {
				rig.putState(t, "alice", map[string]any{"read_through": apiform.Timestamp(rig.aliceReply.CreatedAt)})
			},
			write: func(t *testing.T, rig *counterRig) {
				update(t, rig, frozenSetMessageCreated, apiform.Timestamp(rig.aliceReply.CreatedAt.Add(time.Minute)), rig.aliceReply.ID)
			},
		},
		{
			name:  "an update of a reply's author, from its session to a person",
			moves: movedPairs("alice", counterSession),
			write: func(t *testing.T, rig *counterRig) {
				update(t, rig, `update messages set author = '{"kind":"user","id":"alice"}'::jsonb where id = $1::uuid`, rig.aliceReply.ID)
			},
		},
		{
			name:  "an update of a reply's in_reply_to, to another person's direct message",
			moves: movedPairs("alice", counterSession, "bob", counterSession),
			write: func(t *testing.T, rig *counterRig) {
				update(t, rig, `update messages set in_reply_to = $2::uuid where id = $1::uuid`, rig.aliceReply.ID, rig.bobRoot.ID)
			},
		},
		{
			name:  "an update of a reply's in_reply_to, to a reply under it",
			moves: movedPairs("alice", counterSession),
			setup: func(t *testing.T, rig *counterRig) {
				rig.extra = model.Message{ID: insertReplyAs(t, rig.database.Pool, rig.aliceReply, rig.now(t))}
			},
			write: func(t *testing.T, rig *counterRig) {
				update(t, rig, `update messages set in_reply_to = $2::uuid where id = $1::uuid`, rig.aliceReply.ID, rig.extra.ID)
			},
		},
		{
			name:  "an update of a direct message's target, to another session",
			moves: movedPairs("alice", counterSession, "alice", "s2"),
			write: func(t *testing.T, rig *counterRig) {
				update(t, rig, `update messages set target = 'session:s2' where id = $1::uuid`, rig.aliceRoot.ID)
			},
		},
		{
			name:  "an update giving a direct message an issue",
			moves: movedPairs("alice", counterSession),
			write: func(t *testing.T, rig *counterRig) {
				update(t, rig, `update messages set issue_key = $2 where id = $1::uuid`, rig.aliceRoot.ID, listseed.BigIssue)
			},
		},
		{
			name: "a message id update refused by its ordinary block state foreign key",
			setup: func(t *testing.T, rig *counterRig) {
				rig.extra = model.Message{ID: insertReplyAs(t, rig.database.Pool, rig.aliceRoot, rig.now(t))}
			},
			write: func(t *testing.T, rig *counterRig) {
				var pgErr *pgconn.PgError
				_, err := rig.database.Pool.Exec(ctx, `update messages set id = $2::uuid where id = $1::uuid`, rig.extra.ID, uuid.NewString())
				if !errors.As(err, &pgErr) || pgErr.Code != "23503" || pgErr.ConstraintName != "message_block_state_message_id_fkey" {
					t.Fatalf("change an ordinarily inserted message's id: %v, want SQLSTATE 23503 from message_block_state_message_id_fkey", err)
				}
			},
		},
		{
			name:  "a message id update after deleting its block state leaves its old read on the missing id",
			moves: movedPairs("alice", counterSession),
			setup: func(t *testing.T, rig *counterRig) {
				rig.extra = model.Message{ID: insertReplyAs(t, rig.database.Pool, rig.aliceRoot, rig.now(t))}
				if _, err := rig.database.Pool.Exec(ctx, frozenReplyRead, "alice", counterSession, []string{rig.extra.ID}); err != nil {
					t.Fatalf("read the reply under its original id: %v", err)
				}
			},
			write: func(t *testing.T, rig *counterRig) {
				tx := beginRowTx(t, rig.database)
				if tag, err := tx.Exec(ctx, `delete from message_block_state where message_id = $1::uuid`, rig.extra.ID); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("delete the reply's block state: %d rows, %v", tag.RowsAffected(), err)
				}
				if tag, err := tx.Exec(ctx, `update messages set id = $2::uuid where id = $1::uuid`, rig.extra.ID, uuid.NewString()); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("change the reply's id without dropping any foreign key: %d rows, %v", tag.RowsAffected(), err)
				}
				commitTx(t, tx, "the message's new id")
			},
		},
		{
			name:  "a message id update after deleting its block state publishes an id already marked read while missing",
			moves: movedPairs("alice", counterSession),
			setup: func(t *testing.T, rig *counterRig) {
				rig.extra = model.Message{ID: insertReplyAs(t, rig.database.Pool, rig.aliceRoot, rig.now(t))}
			},
			write: func(t *testing.T, rig *counterRig) {
				published := uuid.NewString()
				if _, err := rig.database.Pool.Exec(ctx, frozenReplyRead, "alice", counterSession, []string{published}); err != nil {
					t.Fatalf("read the reply's still-missing new id: %v", err)
				}
				tx := beginRowTx(t, rig.database)
				if tag, err := tx.Exec(ctx, `delete from message_block_state where message_id = $1::uuid`, rig.extra.ID); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("delete the reply's block state: %d rows, %v", tag.RowsAffected(), err)
				}
				if tag, err := tx.Exec(ctx, `update messages set id = $2::uuid where id = $1::uuid`, rig.extra.ID, published); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("publish the reply under its new id without dropping any foreign key: %d rows, %v", tag.RowsAffected(), err)
				}
				commitTx(t, tx, "publication of the message's previously missing id")
			},
		},
		{
			name:  "a delete of an unread reply",
			moves: movedPairs(counterSeeded...),
			write: func(t *testing.T, rig *counterRig) {
				update(t, rig, `delete from messages where id = $1::uuid`, listseed.ID(listseed.Login(0)+"/answer", 1))
			},
		},
		{
			name:  "a delete of a direct message and its thread in one statement",
			moves: movedPairs(counterSeeded...),
			write: func(t *testing.T, rig *counterRig) {
				prefix := listseed.Login(0) + "/"
				update(t, rig, `delete from messages where id = any($1::uuid[])`,
					[]string{listseed.ID(prefix+"root", 3), listseed.ID(prefix+"answer", 3), listseed.ID(prefix+"own-reply", 3)})
			},
		},
		{
			name:  "a delete of a person's own reply and the session's reply under it, leaving the direct message",
			moves: movedPairs("alice", counterSession),
			setup: func(t *testing.T, rig *counterRig) {
				rig.extra = model.Message{ID: uuid.NewString()}
				if _, err := rig.database.Pool.Exec(context.Background(), frozenInsertMessage, rig.extra.ID, nil,
					[]byte(`{"kind":"user","id":"alice"}`), "And another thing.", "session:"+counterSession,
					rig.aliceRoot.ID, nil, nil, nil, rig.now(t)); err != nil {
					t.Fatalf("insert alice's own reply under her direct message: %v", err)
				}
				insertReplyAs(t, rig.database.Pool, rig.extra, rig.now(t))
			},
			write: func(t *testing.T, rig *counterRig) {
				update(t, rig, `delete from messages where id = $1::uuid or in_reply_to = $1::uuid`, rig.extra.ID)
			},
		},
		{
			name:  "the end-to-end reset's delete of every message and every mark (seed.ts)",
			moves: movedPairs(append([]string{"alice", counterSession, "bob", counterSession}, counterSeeded...)...),
			write: func(t *testing.T, rig *counterRig) {
				resetDelete(t, rig.database, "messages", "user_agent_state", "user_agent_pin", "user_agent_read", "user_agent_reply_read", "user_agent_thread_dismissed")
			},
		},
		{
			name:  "a truncate of messages",
			moves: movedPairs(append([]string{"alice", counterSession, "bob", counterSession}, counterSeeded...)...),
			write: func(t *testing.T, rig *counterRig) {
				execAll(t, rig.database.Pool, "truncate messages", `truncate messages cascade`)
			},
		},
	}
}

func counterMarkRows() []counterRow {
	alice := movedPairs("alice", counterSession)
	return []counterRow{
		{
			name:  "a read mark (PUT /api/v1/me/agents/{session_id}/state, writeUserAgentStateIn)",
			moves: alice,
			write: func(t *testing.T, rig *counterRig) {
				rig.putState(t, "alice", map[string]any{"read_through": apiform.Timestamp(rig.now(t))})
			},
		},
		{
			name:  "a Clear (PUT /api/v1/me/agents/{session_id}/state, writeUserAgentStateIn)",
			moves: alice,
			write: func(t *testing.T, rig *counterRig) {
				rig.putState(t, "alice", map[string]any{"cleared_before": apiform.Timestamp(rig.now(t))})
			},
		},
		{
			name:  "a reply read by id (PUT /api/v1/me/agents/{session_id}/state's read_replies)",
			moves: alice,
			write: func(t *testing.T, rig *counterRig) {
				rig.putState(t, "alice", map[string]any{"read_replies": []string{rig.aliceReply.ID}})
			},
		},
		{
			name:  "a reply read by id under the session that wrote it, in a thread to another session (PUT /api/v1/me/agents/s2/state's read_replies)",
			moves: alice,
			setup: func(t *testing.T, rig *counterRig) {
				rig.extra = model.Message{ID: uuid.NewString()}
				if _, err := rig.database.Pool.Exec(context.Background(), frozenInsertMessage, rig.extra.ID, nil, sessionActorJSON("s2"),
					"A successor answers.", "session:"+counterSession, rig.aliceRoot.ID, nil, nil, nil, rig.now(t)); err != nil {
					t.Fatalf("insert s2's reply under alice's message to s1: %v", err)
				}
			},
			write: func(t *testing.T, rig *counterRig) {
				wantStatus(t, "alice's state of s2", dispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/me/agents/s2/state",
					map[string]any{"read_replies": []string{rig.extra.ID}}, "alice"), http.StatusOK)
			},
		},
		{
			name:  "a reply-read key update to an unused reply id",
			moves: alice,
			setup: func(t *testing.T, rig *counterRig) {
				if _, err := rig.database.Pool.Exec(context.Background(), frozenReplyRead, "alice", counterSession, []string{rig.aliceReply.ID}); err != nil {
					t.Fatalf("read alice's reply by id: %v", err)
				}
			},
			write: func(t *testing.T, rig *counterRig) {
				if tag, err := rig.database.Pool.Exec(context.Background(), `
					update user_agent_reply_read set reply_id = $2::uuid where login = 'alice' and reply_id = $1::uuid`,
					rig.aliceReply.ID, uuid.NewString()); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("move alice's reply read to an unused id: %d rows, %v", tag.RowsAffected(), err)
				}
			},
		},
		{
			name:  "a reply-read key update to another pair's reply id",
			moves: movedPairs("alice", counterSession, "alice", "s2"),
			setup: func(t *testing.T, rig *counterRig) {
				root := rig.send(t, "alice", "A question for the other session?")
				if _, err := rig.database.Pool.Exec(context.Background(), `update messages set target = 'session:s2' where id = $1::uuid`, root.ID); err != nil {
					t.Fatalf("target alice's second thread at s2: %v", err)
				}
				rig.extra = model.Message{ID: insertReplyAs(t, rig.database.Pool, root, rig.now(t))}
				if _, err := rig.database.Pool.Exec(context.Background(), frozenReplyRead, "alice", counterSession, []string{rig.aliceReply.ID}); err != nil {
					t.Fatalf("read alice's reply from s1: %v", err)
				}
			},
			write: func(t *testing.T, rig *counterRig) {
				if tag, err := rig.database.Pool.Exec(context.Background(), `
					update user_agent_reply_read set reply_id = $2::uuid where login = 'alice' and reply_id = $1::uuid`,
					rig.aliceReply.ID, rig.extra.ID); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("move the read from alice/s1 to alice/s2: %d rows, %v", tag.RowsAffected(), err)
				}
			},
		},
		{
			name:  "a reply-read key update transfers both login and reply_id to another reader's pair",
			moves: movedPairs("alice", counterSession, "bob", counterSession),
			setup: func(t *testing.T, rig *counterRig) {
				ctx := context.Background()
				if err := rig.database.Pool.QueryRow(ctx, `select id from messages where in_reply_to = $1::uuid`, rig.bobRoot.ID).Scan(&rig.extra.ID); err != nil {
					t.Fatalf("find bob's only reply: %v", err)
				}
				if _, err := rig.database.Pool.Exec(ctx, frozenReplyRead, "alice", counterSession, []string{rig.aliceReply.ID}); err != nil {
					t.Fatalf("read alice's reply before transferring the mark: %v", err)
				}
				live := liveUnread(t, rig.database)
				if alice, bob := live[unreadPair{"alice", counterSession}], live[unreadPair{"bob", counterSession}]; alice != 0 || bob != 1 {
					t.Fatalf("before transferring the mark, live alice/s1=%d bob/s1=%d, want 0 and 1", alice, bob)
				}
				requireUnreadKept(t, rig.database, "the mark before its login and reply_id both change")
			},
			write: func(t *testing.T, rig *counterRig) {
				ctx := context.Background()
				if tag, err := rig.database.Pool.Exec(ctx, `
					update user_agent_reply_read set login = 'bob', reply_id = $2::uuid
					where login = 'alice' and reply_id = $1::uuid`,
					rig.aliceReply.ID, rig.extra.ID); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("transfer the reply read from alice's reply to bob's: %d rows, %v", tag.RowsAffected(), err)
				}
				live := liveUnread(t, rig.database)
				if alice, bob := live[unreadPair{"alice", counterSession}], live[unreadPair{"bob", counterSession}]; alice != 1 || bob != 0 {
					t.Errorf("after transferring the mark, live alice/s1=%d bob/s1=%d, want 1 and 0", alice, bob)
				}
				var alice, bob int
				if err := rig.database.Pool.QueryRow(ctx, `
					select coalesce((select unread from user_agent_unread where login = 'alice' and session_id = $1), 0),
					       coalesce((select unread from user_agent_unread where login = 'bob' and session_id = $1), 0)`,
					counterSession).Scan(&alice, &bob); err != nil {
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
			setup: func(t *testing.T, rig *counterRig) {
				if _, err := rig.database.Pool.Exec(context.Background(), frozenReplyRead, "alice", counterSession, []string{rig.aliceReply.ID}); err != nil {
					t.Fatalf("read alice's reply by id: %v", err)
				}
			},
			write: func(t *testing.T, rig *counterRig) {
				if tag, err := rig.database.Pool.Exec(context.Background(), `
					update user_agent_reply_read set login = 'bob' where login = 'alice' and reply_id = $1::uuid`,
					rig.aliceReply.ID); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("change the reply read's login from alice to bob: %d rows, %v", tag.RowsAffected(), err)
				}
			},
		},
		{
			name:  "a reply-read key update changing its login to the thread's sender",
			moves: alice,
			setup: func(t *testing.T, rig *counterRig) {
				if _, err := rig.database.Pool.Exec(context.Background(), frozenReplyRead, "bob", counterSession, []string{rig.aliceReply.ID}); err != nil {
					t.Fatalf("store bob's read of alice's reply: %v", err)
				}
			},
			write: func(t *testing.T, rig *counterRig) {
				if tag, err := rig.database.Pool.Exec(context.Background(), `
					update user_agent_reply_read set login = 'alice' where login = 'bob' and reply_id = $1::uuid`,
					rig.aliceReply.ID); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("change the reply read's login from bob to alice: %d rows, %v", tag.RowsAffected(), err)
				}
			},
		},
		{
			name: "a reply-read session_id-only update leaves the thread's count unchanged",
			setup: func(t *testing.T, rig *counterRig) {
				if _, err := rig.database.Pool.Exec(context.Background(), frozenReplyRead, "alice", counterSession, []string{rig.aliceReply.ID}); err != nil {
					t.Fatalf("read alice's reply by id: %v", err)
				}
			},
			write: func(t *testing.T, rig *counterRig) {
				if tag, err := rig.database.Pool.Exec(context.Background(), `
					update user_agent_reply_read set session_id = 's2' where login = 'alice' and reply_id = $1::uuid`,
					rig.aliceReply.ID); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("change only the reply read's session_id: %d rows, %v", tag.RowsAffected(), err)
				}
			},
		},
		{
			name:  "a read mark passing a reply read by id, whose row the PUT prunes (pruneAgentReplies)",
			moves: alice,
			setup: func(t *testing.T, rig *counterRig) {
				rig.extra = rig.reply(t, rig.aliceRoot.ID, "A second reply.")
				rig.putState(t, "alice", map[string]any{"read_replies": []string{rig.extra.ID}})
			},
			write: func(t *testing.T, rig *counterRig) {
				rig.putState(t, "alice", map[string]any{"read_through": apiform.Timestamp(rig.extra.CreatedAt)})
			},
		},
		{
			name:  "a read mark (PATCH /api/v2/me/marks/agent/{id})",
			moves: alice,
			write: func(t *testing.T, rig *counterRig) {
				rig.patchMark(t, map[string]any{"read_through": apiform.Timestamp(rig.now(t))})
			},
		},
		{
			name:  "a Clear (PATCH /api/v2/me/marks/agent/{id})",
			moves: alice,
			write: func(t *testing.T, rig *counterRig) {
				rig.patchMark(t, map[string]any{"cleared_before": apiform.Timestamp(rig.now(t))})
			},
		},
		{
			name:  "the Inbox's mark-all (POST /api/v1/me/inbox/read, inboxReadMarkAgentReplies)",
			moves: alice,
			write: func(t *testing.T, rig *counterRig) {
				wantStatus(t, "alice's mark-all", postInboxRead(t, rig.handler, "alice", map[string]any{"read_through": apiform.Timestamp(rig.now(t))}), http.StatusOK)
			},
		},
		{
			name:  "the Inbox's mark-all pruning a reply read by id that a read mark already covers (inbox_read.go)",
			moves: alice,
			setup: func(t *testing.T, rig *counterRig) {
				ctx := context.Background()
				rig.extra = rig.reply(t, rig.aliceRoot.ID, "A second reply.")
				if _, err := rig.database.Pool.Exec(ctx, frozenReplyRead, "alice", counterSession, []string{rig.aliceReply.ID}); err != nil {
					t.Fatalf("read the first reply by id: %v", err)
				}
				if _, err := rig.database.Pool.Exec(ctx, frozenReadMark, "alice", counterSession, rig.aliceReply.CreatedAt); err != nil {
					t.Fatalf("mark the first reply read: %v", err)
				}
			},
			write: func(t *testing.T, rig *counterRig) {
				wantStatus(t, "alice's mark-all", postInboxRead(t, rig.handler, "alice", map[string]any{"read_through": apiform.Timestamp(rig.now(t))}), http.StatusOK)
			},
		},
		{
			name:  "the Inbox's dismissal (POST /api/v1/me/inbox/dismiss)",
			moves: alice,
			write: func(t *testing.T, rig *counterRig) { dismissThrough(t, rig.handler, "alice", rig.now(t), nil) },
		},
		{
			name:  "a filtered write of the marks (PATCH /api/v2/me/marks, patchMarksByFilter)",
			moves: alice,
			write: func(t *testing.T, rig *counterRig) {
				wantStatus(t, "alice's filtered marks write", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks", map[string]any{
					"filter": map[string]any{}, "set": map[string]any{"read_through": apiform.Timestamp(rig.now(t))},
				}, "alice"), http.StatusOK)
			},
		},
		{
			name:  "a direct message whose author another casing spells, as an older image stored it, and the session's reply to it",
			moves: alice,
			setup: func(t *testing.T, rig *counterRig) {
				rig.extra = rig.send(t, "alice", "Asked under another casing?")
				if _, err := rig.database.Pool.Exec(context.Background(), `update messages set author = '{"kind":"user","id":"Alice"}'::jsonb where id = $1::uuid`, rig.extra.ID); err != nil {
					t.Fatalf("spell the message's author Alice: %v", err)
				}
			},
			write: func(t *testing.T, rig *counterRig) { rig.reply(t, rig.extra.ID, "Answered under another casing.") },
		},
		{
			name:  "a read mark sent under another casing of the login (aLiCe)",
			moves: alice,
			write: func(t *testing.T, rig *counterRig) {
				rig.putState(t, "aLiCe", map[string]any{"read_through": apiform.Timestamp(rig.now(t))})
			},
		},
	}
}

func counterFrozenRows() []counterRow {
	ctx := context.Background()
	alice := movedPairs("alice", counterSession)
	exec := func(t *testing.T, rig *counterRig, what, statement string, arguments ...any) {
		t.Helper()
		if tag, err := rig.database.Pool.Exec(ctx, statement, arguments...); err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("%s in the base build's statement text: %d rows, %v", what, tag.RowsAffected(), err)
		}
	}
	return []counterRow{
		{
			name:  "the base build's insert of a session's reply (frozen message_delivery.go statement)",
			moves: alice,
			write: func(t *testing.T, rig *counterRig) { insertReplyAs(t, rig.database.Pool, rig.aliceRoot, rig.now(t)) },
		},
		{
			name:  "the base build's read mark (frozen state.go statement)",
			moves: alice,
			write: func(t *testing.T, rig *counterRig) {
				exec(t, rig, "a read mark", frozenReadMark, "alice", counterSession, rig.now(t))
			},
		},
		{
			name:  "the base build's Clear (frozen state.go statement)",
			moves: alice,
			write: func(t *testing.T, rig *counterRig) {
				exec(t, rig, "a Clear", frozenClear, "alice", counterSession, rig.now(t))
			},
		},
		{
			name:  "the base build's reply read by id (frozen state.go statement)",
			moves: alice,
			write: func(t *testing.T, rig *counterRig) {
				exec(t, rig, "a reply read by id", frozenReplyRead, "alice", counterSession, []string{rig.aliceReply.ID})
			},
		},
		{
			name: "the base build's prune of a reply read by id that a read mark covers (frozen pruneAgentReplies)",
			setup: func(t *testing.T, rig *counterRig) {
				exec(t, rig, "a reply read by id", frozenReplyRead, "alice", counterSession, []string{rig.aliceReply.ID})
				exec(t, rig, "a read mark", frozenReadMark, "alice", counterSession, rig.aliceReply.CreatedAt)
			},
			write: func(t *testing.T, rig *counterRig) {
				exec(t, rig, "the prune", frozenPruneReplies, "alice", []string{counterSession})
			},
		},
	}
}

func counterRaceRows() []counterRow {
	return []counterRow{
		{
			name: "a rolled-back reply, whose trigger ran before the rollback",
			write: func(t *testing.T, rig *counterRig) {
				tx := beginRowTx(t, rig.database)
				insertReplyAs(t, tx, rig.aliceRoot, rig.now(t))
				immediately(t, tx)
				if err := tx.Rollback(context.Background()); err != nil {
					t.Fatalf("roll the reply back: %v", err)
				}
			},
		},
		{
			name:  "two replies to one session committing at once (frozen message_delivery.go statement)",
			moves: movedPairs("alice", counterSession),
			write: func(t *testing.T, rig *counterRig) {
				holder := beginRowTx(t, rig.database)
				insertReplyAs(t, holder, rig.aliceRoot, rig.now(t))
				immediately(t, holder)
				var second pgx.Tx
				at := rig.now(t)
				answered := raceBehind(t, rig.database, holder, "the second reply", func(ctx context.Context, conn *pgx.Conn) error {
					tx, err := conn.Begin(ctx)
					if err != nil {
						return err
					}
					second = tx
					if _, err := tx.Exec(ctx, frozenInsertMessage, uuid.NewString(), nil, sessionActorJSON(counterSession),
						"A second reply at once.", "session:"+counterSession, rig.aliceReply.ID, nil, nil, nil, at); err != nil {
						return err
					}
					_, err = tx.Exec(ctx, `set constraints all immediate`)
					return err
				})
				commitTx(t, holder, "the first reply")
				if err := testwait.Receive(t, "the second reply", answered); err != nil {
					t.Fatalf("the second reply: %v", err)
				}
				commitTx(t, second, "the second reply")
			},
		},
		{
			name:  "a write racing the fill (user_agent_unread_fill_batch)",
			moves: movedPairs("alice", counterSession, "bob", counterSession),
			write: func(t *testing.T, rig *counterRig) {
				ctx := context.Background()
				execAll(t, rig.database.Pool, "owe the fill every pair", `delete from user_agent_unread`)
				for passed := (unreadPair{}); passed != (unreadPair{login: "alice", session: counterSession}); {
					var taken int
					if err := rig.database.Pool.QueryRow(ctx, `select user_agent_unread_fill_batch(1)`).Scan(&taken); err != nil {
						t.Fatalf("run a batch of the fill: %v", err)
					}
					if taken != 1 {
						t.Fatalf("the fill took %d pairs before it reached alice's, want 1", taken)
					}
					if err := rig.database.Pool.QueryRow(ctx, `select login, session_id from user_agent_unread_fill`).Scan(&passed.login, &passed.session); err != nil {
						t.Fatalf("read the fill's cursor: %v", err)
					}
				}
				rig.reply(t, rig.aliceRoot.ID, "Written after the fill passed alice.")
				holder := beginRowTx(t, rig.database)
				insertReplyAs(t, holder, rig.bobRoot, rig.now(t))
				immediately(t, holder)
				answered := raceBehind(t, rig.database, holder, "a batch of the fill", func(ctx context.Context, conn *pgx.Conn) error {
					var taken int
					return conn.QueryRow(ctx, `select user_agent_unread_fill_batch(100000)`).Scan(&taken)
				})
				commitTx(t, holder, "the reply racing the fill")
				if err := testwait.Receive(t, "the batch of the fill that raced the reply", answered); err != nil {
					t.Fatalf("the batch of the fill that raced the reply: %v", err)
				}
				if _, err := rig.database.FillUserAgentUnread(ctx); err != nil {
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
	t.Run(asOfCorpusDeriveRowName, func(t *testing.T) {
		t.Parallel()
		database := deriveSmallAsOfCorpus(t)
		live := liveUnread(t, database)
		if live[unreadPair{login: "alice", session: "ses-corpus-2"}] != 1 {
			t.Fatalf("derived corpus live unread = %v, want alice/ses-corpus-2 = 1", live)
		}
		requireUnreadKept(t, database, asOfCorpusDeriveRowName)
		requireFillCursorEmpty(t, database, "user_agent_unread_fill")
	})
	rows := slices.Concat(counterMessageRows(), counterMarkRows(), counterFrozenRows(), counterRaceRows())
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCounterRig(t)
			if row.setup != nil {
				row.setup(t, rig)
			}
			before := liveUnread(t, rig.database)
			row.write(t, rig)
			requireMoved(t, before, liveUnread(t, rig.database), sameCount, row.moves)
			requireUnreadKept(t, rig.database, row.name)
		})
	}
}
