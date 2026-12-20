package api

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// unread_counter_test.go holds user_agent_unread, each person's count of each session's replies
// they have not read, to the walk the base counts them with (unreadDirectRepliesCTE, as
// userAgentStatesQuery counts it; frozenUnreadDirectRepliesCTE, list_pages_test.go), after each
// writer of the walk's inputs. As
// agents_projection_test.go says of its two tables, the file names the counter in SQL text and
// calls its fill (store.Store.FillUserAgentUnread) in the one row that races it, so on the base
// tree every row's write runs and its comparison fails naming the table the base has not, once
// that method is supplied for the file to build; each write is made through its route, or as SQL
// in the statement text its writer sends, frozen below from 5273c550; and each row first checks
// that its write moved the live count of the pairs it names.
//
// Each row but the derived corpus's (asOfCorpusDeriveRowName) runs on a clone of rosterTemplate,
// whose three people hold direct threads to two roster sessions with read marks, Clears, pins and
// replies read by id, so every comparison reads pairs the row's write must leave alone, and adds a
// conversation of its own through the routes: alice's and bob's direct messages to s1, the
// stand-in listener's one live session (sessionListener), each with one reply of s1's.

// counterSession is the session the rows' own conversations are with: the one sessionListener
// lists live, so a person's message to it is delivered and its reply is taken.
const counterSession = "s1"

// The base build's statements of the counter's writes this file makes as SQL (5273c550), word for
// word.
const (
	// frozenInsertMessage is a message's insert (internal/dispatch/api/messages.go); a session's
	// reply (message_delivery.go) sends the same text with its returning list after it.
	frozenInsertMessage = `
			insert into messages (id, issue_key, author, body, target, in_reply_to, replies_to_block, replies_to_quote, replies_to_occurrence, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		`
	// frozenClear, frozenReadMark and frozenReplyRead are writeUserAgentStateIn's writes of a
	// Clear, a read mark and replies read by id (internal/dispatch/api/state.go).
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
	// frozenPruneReplies is pruneAgentReplies (internal/dispatch/api/state.go), the one prune of
	// user_agent_reply_read, which a read mark's write and the Inbox's mark-all run.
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
	// frozenUnreadCounts is userAgentStatesQuery's count of each session's unread replies
	// (internal/dispatch/api/state.go), its unread term alone over the frozen walk: the oracle.
	frozenUnreadCounts = `
	with recursive` + frozenUnreadDirectRepliesCTE + `,
	unread as (
		select session_id, count(*)::int as unread from unread_direct_replies group by session_id
	)
	select session_id, unread from unread`
)

// unreadPair is one person and one session the counter keeps a count for.
type unreadPair struct{ login, session string }

func (p unreadPair) String() string { return p.login + "/" + p.session }

func sameCount(a, b int) bool { return a == b }

// liveUnread is every (person, session) count the walk answers (frozenUnreadCounts), over every
// person who sent a session a direct message or holds a read mark, a Clear or a reply read by id,
// each read as the identity source names a person now, by their lowercase login, which is the
// canonical login and the raw actor id alike; a pair the walk counts no reply for is left out.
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
		counts, err := database.Pool.Query(ctx, frozenUnreadCounts, login, login, nil)
		if err != nil {
			t.Fatalf("run the frozen walk for %s: %v", login, err)
		}
		for counts.Next() {
			var session string
			var unread int
			if err := counts.Scan(&session, &unread); err != nil {
				t.Fatalf("read the frozen walk for %s: %v", login, err)
			}
			live[unreadPair{login, session}] = unread
		}
		if counts.Close(); counts.Err() != nil {
			t.Fatalf("read the frozen walk for %s: %v", login, counts.Err())
		}
	}
	return live
}

// requireUnreadKept holds user_agent_unread, for every pair either it or the walk names, to the
// walk (liveUnread), and to a row only where the count is above zero, after what.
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
	requireKept(t, what, agentUnreadTable, kept, live, sameCount)
}

// counterRig is one row's server over a clone of rosterTemplate, its listener holding s1 live,
// with alice's and bob's direct messages to s1 and one reply of s1's to each.
type counterRig struct {
	handler    http.Handler
	database   *store.Store
	aliceRoot  model.Message
	aliceReply model.Message
	bobRoot    model.Message
	// extra is a message a row's setup writes for its write to act on.
	extra model.Message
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

// send is login's direct message to s1 (POST /api/v1/agents/{session_id}/messages), with
// fields added to its body.
func (rig *counterRig) send(t *testing.T, login, body string, fields ...any) model.Message {
	t.Helper()
	input := map[string]any{"body": body, "delivery": "aside"}
	for index := 0; index+1 < len(fields); index += 2 {
		input[fields[index].(string)] = fields[index+1]
	}
	response := postAgentMessage(t, rig.handler, counterSession, input, login)
	return decodeBody[model.Message](t, wantStatus(t, login+"'s message to s1", response, http.StatusCreated))
}

// reply is s1's reply to the root rootID, as `dispatch message` answers one, a follow-up threaded
// under its first reply where it has answered before (replyTo).
func (rig *counterRig) reply(t *testing.T, rootID, body string) model.Message {
	t.Helper()
	response := replyTo(t, rig.handler, rootID, body)
	return decodeBody[model.Message](t, wantStatus(t, "s1's reply to "+rootID, response, http.StatusCreated))
}

// putState is login's PUT /api/v1/me/agents/s1/state of body.
func (rig *counterRig) putState(t *testing.T, login string, body map[string]any) {
	t.Helper()
	wantStatus(t, login+"'s state of s1", dispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/me/agents/"+counterSession+"/state", body, login), http.StatusOK)
}

// patchMark is alice's PATCH /api/v2/me/marks/agent/s1 of body.
func (rig *counterRig) patchMark(t *testing.T, body map[string]any) {
	t.Helper()
	wantStatus(t, "alice's agent mark on s1", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks/agent/"+counterSession, body, "alice"), http.StatusOK)
}

// now is the database's clock, which stamps every message and every mark a write clamps.
func (rig *counterRig) now(t *testing.T) time.Time {
	t.Helper()
	return databaseNow(t, rig.database.Pool)
}

// insertReplyAs writes s1's reply under parent in runner as the base build inserts it
// (frozenInsertMessage), dated at, and answers its id.
func insertReplyAs(t *testing.T, runner frozenRunner, parent model.Message, at time.Time) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := runner.Exec(context.Background(), frozenInsertMessage, id, nil, sessionActorJSON(counterSession),
		"Answered as the base build answers.", "session:"+counterSession, parent.ID, nil, nil, nil, at); err != nil {
		t.Fatalf("insert s1's reply under %s in the base build's statement text: %v", parent.ID, err)
	}
	return id
}

// movedPairs names the counts a row's write moves, as login and session in turn.
func movedPairs(named ...string) []unreadPair {
	moved := make([]unreadPair, 0, len(named)/2)
	for index := 0; index+1 < len(named); index += 2 {
		moved = append(moved, unreadPair{named[index], named[index+1]})
	}
	return moved
}

// counterRow is one write of an input of user_agent_unread: its writer's name, the pairs whose live
// count it moves (none for a write that moves none), what the row's rig needs first, and the
// write.
type counterRow struct {
	name  string
	moves []unreadPair
	setup func(t *testing.T, rig *counterRig)
	write func(t *testing.T, rig *counterRig)
}

// counterSeeded is the pair the rows that write the seed's own messages move: person-0 and the
// roster's second session, whose answers to person-0 no mark of person-0's reads.
var counterSeeded = []string{listseed.Login(0), listseed.SessionID(1)}

// counterMessageRows are the rows of user_agent_unread's writers on messages: each insert (a
// person's send, a session's reply and follow-up, a broadcast's copy), every update of a
// message's created_at, author, in_reply_to, target or issue, every delete and a truncate.
func counterMessageRows() []counterRow {
	ctx := context.Background()
	update := func(t *testing.T, rig *counterRig, statement string, arguments ...any) {
		t.Helper()
		if tag, err := rig.database.Pool.Exec(ctx, statement, arguments...); err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("%s: %d rows, %v", oneLine(statement), tag.RowsAffected(), err)
		}
	}
	// beforeTheMark is the read mark the created_at rows read the reply against: a millisecond
	// before the reply was written.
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
			// The climb from the reply to its root passes 65 of alice's own replies, each under
			// the one before.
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
				rig.putState(t, "alice", map[string]any{"read_through": timestampValue(beforeTheMark(rig))})
			},
			write: func(t *testing.T, rig *counterRig) {
				update(t, rig, frozenSetMessageCreated, timestampValue(beforeTheMark(rig).Add(-time.Minute)), rig.aliceReply.ID)
			},
		},
		{
			name:  "the end-to-end seed's setCreatedAt moving a reply from before the read mark to after it",
			moves: movedPairs("alice", counterSession),
			setup: func(t *testing.T, rig *counterRig) {
				rig.putState(t, "alice", map[string]any{"read_through": timestampValue(rig.aliceReply.CreatedAt)})
			},
			write: func(t *testing.T, rig *counterRig) {
				update(t, rig, frozenSetMessageCreated, timestampValue(rig.aliceReply.CreatedAt.Add(time.Minute)), rig.aliceReply.ID)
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
			// s1's second reply is under its first, so the update makes the two a cycle that no
			// root reaches: the walk down from alice's message counts neither, and the climb up
			// from the first reply's new parent never ends at a root.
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
			// in_reply_to's foreign key lets the person's reply go only with the session's reply
			// under it, and the walk up from that reply meets its deleted parent: the person's
			// reply, the topmost of the two, is what reaches the direct message. Both are written
			// as the base build inserts a message (frozenInsertMessage), so no delivery row holds
			// the person's reply and the delete is the messages' alone.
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

// counterMarkRows are the rows of user_agent_unread's writers on a person's marks: the read mark,
// the Clear and the replies read by id that writeUserAgentStateIn writes for the v1 PUT and the v2
// mark PATCH, the Inbox's mark-all and dismissal and the filtered PATCH of the marks, which write
// replies read by id, and the prunes of those rows; and a login another casing spells.
func counterMarkRows() []counterRow {
	alice := movedPairs("alice", counterSession)
	return []counterRow{
		{
			name:  "a read mark (PUT /api/v1/me/agents/{session_id}/state, writeUserAgentStateIn)",
			moves: alice,
			write: func(t *testing.T, rig *counterRig) {
				rig.putState(t, "alice", map[string]any{"read_through": timestampValue(rig.now(t))})
			},
		},
		{
			name:  "a Clear (PUT /api/v1/me/agents/{session_id}/state, writeUserAgentStateIn)",
			moves: alice,
			write: func(t *testing.T, rig *counterRig) {
				rig.putState(t, "alice", map[string]any{"cleared_before": timestampValue(rig.now(t))})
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
			// A successor's reply keeps its parent's target, so s2's reply under alice's message
			// to s1 counts for alice and s1; the route's author check admits its read by id only
			// under s2, so the row it writes names s2.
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
			name:  "a read mark passing a reply read by id, whose row the PUT prunes (pruneAgentReplies)",
			moves: alice,
			setup: func(t *testing.T, rig *counterRig) {
				rig.extra = rig.reply(t, rig.aliceRoot.ID, "A second reply.")
				rig.putState(t, "alice", map[string]any{"read_replies": []string{rig.extra.ID}})
			},
			write: func(t *testing.T, rig *counterRig) {
				rig.putState(t, "alice", map[string]any{"read_through": timestampValue(rig.extra.CreatedAt)})
			},
		},
		{
			name:  "a read mark (PATCH /api/v2/me/marks/agent/{id})",
			moves: alice,
			write: func(t *testing.T, rig *counterRig) {
				rig.patchMark(t, map[string]any{"read_through": timestampValue(rig.now(t))})
			},
		},
		{
			name:  "a Clear (PATCH /api/v2/me/marks/agent/{id})",
			moves: alice,
			write: func(t *testing.T, rig *counterRig) {
				rig.patchMark(t, map[string]any{"cleared_before": timestampValue(rig.now(t))})
			},
		},
		{
			name:  "the Inbox's mark-all (POST /api/v1/me/inbox/read, inboxReadMarkAgentReplies)",
			moves: alice,
			write: func(t *testing.T, rig *counterRig) {
				wantStatus(t, "alice's mark-all", postInboxRead(t, rig.handler, "alice", map[string]any{"read_through": timestampValue(rig.now(t))}), http.StatusOK)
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
				// A mark written alone, as frozenReadMark writes it, leaves the row it covers for
				// the next prune.
				if _, err := rig.database.Pool.Exec(ctx, frozenReadMark, "alice", counterSession, rig.aliceReply.CreatedAt); err != nil {
					t.Fatalf("mark the first reply read: %v", err)
				}
			},
			write: func(t *testing.T, rig *counterRig) {
				wantStatus(t, "alice's mark-all", postInboxRead(t, rig.handler, "alice", map[string]any{"read_through": timestampValue(rig.now(t))}), http.StatusOK)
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
					"filter": map[string]any{}, "set": map[string]any{"read_through": timestampValue(rig.now(t))},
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
				rig.putState(t, "aLiCe", map[string]any{"read_through": timestampValue(rig.now(t))})
			},
		},
	}
}

// counterFrozenRows are the rows of each write in the base build's statement text, as a pod of
// the older build makes it while a roll runs.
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

// counterRaceRows are the rows that roll a reply back, commit two replies to one session at
// once, and race a reply against the fill.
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
				// The table holds nothing a trigger wrote, as a database the migration found
				// holding messages and marks holds it: the fill owes every pair.
				execAll(t, rig.database.Pool, "owe the fill every pair", `delete from user_agent_unread`)
				// Batches of one pair each, until the fill's cursor stands on alice's pair.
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
				// A reply between two batches, to the pair the fill has passed.
				rig.reply(t, rig.aliceRoot.ID, "Written after the fill passed alice.")
				// A reply whose trigger holds bob's count, which the next batch counts, while that
				// batch waits to write it.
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
// count of every session's unread replies is what the base's walk answers
// (frozenUnreadDirectRepliesCTE, counted as userAgentStatesQuery counts it), with a row only where
// the count is above zero.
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
