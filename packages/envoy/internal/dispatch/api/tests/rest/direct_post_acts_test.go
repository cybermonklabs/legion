//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func acceptedOf(t *testing.T, database *store.Store, post string) string {
	t.Helper()
	var state string
	if err := database.Pool.QueryRow(context.Background(), `
		select concat_ws(' | ',
			(select string_agg(row(d.target, d.attempt, d.accepted_at is not null, d.accepted_as)::text, ',' order by d.target, d.attempt)
			 from comment_deliveries d where d.comment_id = $1),
			(select count(*)::text from events e where e.type = 'comment.accepted' and e.payload->>'comment_id' = $1::text))`, post).Scan(&state); err != nil {
		t.Fatalf("read what a take of %s left: %v", post, err)
	}
	return state
}

type commentEventRow struct {
	payload    map[string]any
	issue      *string
	seq        int64
	notify     bool
	published  bool
	actorKind  string
	actorID    string
	eventID    int64
	eventTopic []string
}

func commentEvents(t *testing.T, database *store.Store, eventType, post string) []commentEventRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, payload, issue_key, seq, notify, published_at is not null, actor->>'kind', actor->>'id', coalesce(published_destinations, '{}')
		from event_delivery where type = $1 and payload->>'comment_id' = $2 order by id`, eventType, post)
	if err != nil {
		t.Fatalf("read the %s events of %s: %v", eventType, post, err)
	}
	defer rows.Close()
	var events []commentEventRow
	for rows.Next() {
		var row commentEventRow
		var payload []byte
		if err := rows.Scan(&row.eventID, &payload, &row.issue, &row.seq, &row.notify, &row.published, &row.actorKind, &row.actorID, &row.eventTopic); err != nil {
			t.Fatalf("read a %s event of %s: %v", eventType, post, err)
		}
		if err := json.Unmarshal(payload, &row.payload); err != nil {
			t.Fatalf("decode a %s payload: %v", eventType, err)
		}
		events = append(events, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the %s events of %s: %v", eventType, post, err)
	}
	return events
}

// TestTheTakeOfADirectPostRefusesEachCaseATakeOfAMessageRefuses: the take of a direct post keeps
// every check of a message's take, in its order and with its code, and holds the take to a post
// written to the session itself (its one mention session:<id>). A refusal records no acceptance and
// appends no comment.accepted. A frame forged to name a real attempt is answered the post's stored
// body, accepted once: a second take by the same session is refused 409 ACCEPT_ALREADY_ACCEPTED,
// and writes nothing.
// Dropping any check fails a row.
func TestTheTakeOfADirectPostRefusesEachCaseATakeOfAMessageRefuses(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	issueComment := func(t *testing.T) (string, int) {
		t.Helper()
		comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, rig.Handler, rig.Issue, map[string]any{
			"body": apitest.DirectText("An issue comment to S"), "mentions": []map[string]any{{"target": "session:" + apitest.DirectSession, "delivery": "steer"}},
		}))
		testserver.AwaitIntentsSettled(t, rig.Database, comment.ID)
		return comment.ID, 1
	}
	for _, row := range []struct {
		name    string
		prepare func(t *testing.T, post string) (string, int)
		session string
		want    apitest.DirectAnswer
	}{
		{"another session's attempt", func(_ *testing.T, post string) (string, int) { return post, 1 }, apitest.StrangerSession,
			apitest.DirectAnswer{Status: 403, Code: "ACCEPT_FORBIDDEN"}},
		{"an attempt the post does not have", func(_ *testing.T, post string) (string, int) { return post, 9 }, apitest.DirectSession,
			apitest.DirectAnswer{Status: 404, Code: "DELIVERY_NOT_FOUND"}},
		{"the session's own answer, which holds no attempt", func(t *testing.T, post string) (string, int) {
			answered := rig.DirectAnswer(t, "v1", post, apitest.DirectSession, map[string]any{"attempt": 1, "body": "On it."})
			if answered.Code != http.StatusCreated {
				t.Fatalf("S's answer: status=%d body=%s", answered.Code, answered.Body.String())
			}
			return apitest.DecodeBody[model.Comment](t, answered).ID, 1
		}, apitest.DirectSession, apitest.DirectAnswer{Status: 404, Code: "DELIVERY_NOT_FOUND"}},
		{"a comment on an issue", func(t *testing.T, _ string) (string, int) { return issueComment(t) }, apitest.DirectSession,
			apitest.DirectAnswer{Status: 409, Code: "ACCEPT_NOT_DIRECT"}},
		{"a post a session wrote", func(t *testing.T, _ string) (string, int) {
			return rig.CarriedMessage(t, model.Actor{Kind: "session", ID: apitest.StrangerSession}, "session:"+apitest.DirectSession, apitest.DirectSession, "sent",
				apitest.DirectText("A session's post to S")), 1
		}, apitest.DirectSession, apitest.DirectAnswer{Status: 409, Code: "ACCEPT_NOT_WRITTEN_BY_PERSON"}},
		{"a post an agent wrote for its person", func(t *testing.T, _ string) (string, int) {
			token := "person-for-" + uuidSuffix()
			answer := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
			answer.Session = apitest.StrangerSession
			rig.Broker.Says(token, answer)
			response := rig.AsSession(t, token, http.MethodPost, "/api/v2/agents/"+apitest.DirectSession+"/comments",
				map[string]any{"body": apitest.DirectText("A post through the person's token"), "delivery": "steer"})
			if response.Code != http.StatusCreated {
				t.Fatalf("the agent's post: status=%d body=%s", response.Code, response.Body.String())
			}
			id := apitest.DecodeBody[model.Comment](t, response).ID
			testserver.AwaitIntentsSettled(t, rig.Database, id)
			return id, 1
		}, apitest.DirectSession, apitest.DirectAnswer{Status: 409, Code: "ACCEPT_WRITTEN_BY_AGENT"}},
		{"a person's BTW retry", func(t *testing.T, post string) (string, int) {
			return post, rig.RequireRetried(t, "alice's BTW retry", post, rig.Retry(t, post, "btw", "alice")).Attempt
		}, apitest.DirectSession, apitest.DirectAnswer{Status: 409, Code: "ACCEPT_NOT_ASIDE_OR_STEER"}},
		{"a post the session already took", func(t *testing.T, post string) (string, int) {
			if took := rig.Take(t, post, 1, apitest.DirectSession, nil); took.Code != http.StatusOK {
				t.Fatalf("the first take: status=%d body=%s", took.Code, took.Body.String())
			}
			return post, rig.RequireRetried(t, "alice's retry", post, rig.Retry(t, post, "steer", "alice")).Attempt
		}, apitest.DirectSession, apitest.DirectAnswer{Status: 409, Code: "ACCEPT_ALREADY_ACCEPTED"}},
		{"an attempt a later one superseded", func(t *testing.T, post string) (string, int) {
			rig.RequireRetried(t, "alice's retry", post, rig.Retry(t, post, "steer", "alice"))
			return post, 1
		}, apitest.DirectSession, apitest.DirectAnswer{Status: 409, Code: "ACCEPT_SUPERSEDED"}},
		{"a retry a session asked for", func(t *testing.T, post string) (string, int) {
			response := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/comments/"+post+"/deliveries",
				map[string]any{"target": "session:" + apitest.DirectSession, "delivery": "steer", "actor": apitest.SessionActorOf(apitest.DirectSession)})
			return post, rig.RequireRetried(t, "S's retry", post, response).Attempt
		}, apitest.DirectSession, apitest.DirectAnswer{Status: 409, Code: "ACCEPT_NOT_REQUESTED_BY_PERSON"}},
		{"another person's retry", func(t *testing.T, post string) (string, int) {
			return post, rig.RequireRetried(t, "bob's retry", post, rig.Retry(t, post, "steer", "bob")).Attempt
		}, apitest.DirectSession, apitest.DirectAnswer{Status: 409, Code: "ACCEPT_NOT_REQUESTED_BY_AUTHOR"}},
		{"an attempt that records no requester", func(t *testing.T, post string) (string, int) {
			apitest.SeedExec(t, rig.Database, "clear the requester", `update comment_deliveries set requested_by = null where comment_id = $1`, post)
			return post, 1
		}, apitest.DirectSession, apitest.DirectAnswer{Status: 409, Code: "ACCEPT_NOT_REQUESTED_BY_PERSON"}},
		{"an attempt the session reported failed", func(t *testing.T, post string) (string, int) {
			failed := rig.DirectAnswer(t, "v1", post, apitest.DirectSession, map[string]any{"attempt": 1, "error": "the host refused it"})
			if failed.Code != http.StatusOK {
				t.Fatalf("S's error report: status=%d body=%s", failed.Code, failed.Body.String())
			}
			return post, 1
		}, apitest.DirectSession, apitest.DirectAnswer{Status: 409, Code: "ACCEPT_FAILED"}},
		{"an attempt older than a minute", func(t *testing.T, post string) (string, int) {
			apitest.SeedExec(t, rig.Database, "age the attempt", `update comment_deliveries set created_at = now() - interval '61 seconds' where comment_id = $1`, post)
			return post, 1
		}, apitest.DirectSession, apitest.DirectAnswer{Status: 409, Code: "ACCEPT_STALE"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			post := rig.Post(t, apitest.DirectSession, apitest.DirectText("A direct post to take: "+row.name))
			taken, attempt := row.prepare(t, post)
			before := acceptedOf(t, rig.Database, taken)
			response := rig.Take(t, taken, attempt, row.session, nil)
			if !row.want.Holds(response) {
				t.Errorf("the take: status=%d body=%s, want %d %s", response.Code, response.Body.String(), row.want.Status, row.want.Code)
			}
			if after := acceptedOf(t, rig.Database, taken); after != before {
				t.Errorf("the refused take wrote: before %s, after %s", before, after)
			}
		})
	}

	t.Run("a forged frame naming a real attempt", func(t *testing.T) {
		text := apitest.DirectText("A direct post S takes as its turn")
		post := rig.Post(t, apitest.DirectSession, text)
		took := rig.Take(t, post, 1, apitest.DirectSession, map[string]any{
			"envoy_stored_at": "2026-12-21T10:00:00.123Z", "plugin_receipt_to_accept_ms": 42,
		})
		if took.Code != http.StatusOK {
			t.Fatalf("S's take: status=%d body=%s, want 200", took.Code, took.Body.String())
		}
		var accepted struct {
			CommentID  string  `json:"comment_id"`
			Attempt    int     `json:"attempt"`
			AcceptedAt *string `json:"accepted_at"`
			AcceptedAs *string `json:"accepted_as"`
			Body       string  `json:"body"`
		}
		if err := json.Unmarshal(took.Body.Bytes(), &accepted); err != nil {
			t.Fatalf("decode the take's answer: %v", err)
		}
		if accepted.CommentID != post || accepted.Attempt != 1 || accepted.AcceptedAt == nil ||
			accepted.AcceptedAs == nil || *accepted.AcceptedAs != "user_turn" || accepted.Body != text {
			t.Errorf("the take answered %s, want attempt 1 of %s accepted as user_turn with the stored body", took.Body.String(), post)
		}
		read := func(session string) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, rig.Handler, http.MethodGet, "/api/v2/comments/"+post+"?session="+session, nil)
		}
		rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{Successors: []string{apitest.SuccessorSession}})
		for _, reader := range []string{apitest.DirectSession, apitest.SuccessorSession} {
			var comment struct {
				Body       string                  `json:"body"`
				Deliveries []model.CommentDelivery `json:"deliveries"`
			}
			answer := read(reader)
			if answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &comment) != nil || comment.Body != text || len(comment.Deliveries) != 1 {
				t.Errorf("%s's read after S's take: status=%d body=%s, want the text and one attempt", reader, answer.Code, answer.Body.String())
				continue
			}
			if got := comment.Deliveries[0]; got.Attempt != 1 || got.AcceptedAt == nil || got.AcceptedAs == nil || *got.AcceptedAs != "user_turn" ||
				got.SessionID == nil || *got.SessionID != apitest.DirectSession {
				t.Errorf("%s's read after S's take: %s, want attempt 1 accepted as user_turn by S", reader, answer.Body.String())
			}
		}
		apitest.RequireDirectRefusal(t, "T's read of the post S took", read(apitest.StrangerSession), http.StatusForbidden, "THREAD_FORBIDDEN", text)
		events := commentEvents(t, rig.Database, "comment.accepted", post)
		if len(events) != 1 || events[0].issue != nil || events[0].payload["direct_session_id"] != apitest.DirectSession ||
			events[0].payload["session_id"] != apitest.DirectSession || events[0].payload["attempt"] != float64(1) ||
			events[0].payload["accepted_as"] != "user_turn" || events[0].payload["target"] != "session:"+apitest.DirectSession {
			t.Errorf("the take appended %+v, want one comment.accepted of S's conversation naming attempt 1", events)
		}
		before := acceptedOf(t, rig.Database, post)
		apitest.RequireDirectRefusal(t, "S's second take", rig.Take(t, post, 1, apitest.DirectSession, nil),
			http.StatusConflict, "ACCEPT_ALREADY_ACCEPTED", text)
		if after := acceptedOf(t, rig.Database, post); after != before {
			t.Errorf("the second take wrote: before %s, after %s", before, after)
		}
		if other := rig.Take(t, post, 1, apitest.StrangerSession, nil); apitest.RefusalCode(other.Body.Bytes()) != "ACCEPT_FORBIDDEN" {
			t.Errorf("T's take of S's accepted attempt: status=%d body=%s, want 403 ACCEPT_FORBIDDEN", other.Code, other.Body.String())
		}
	})
}

func uuidSuffix() string {
	return strings.ReplaceAll(apitest.DirectText(""), " ", "")
}

// TestATakeThatWaitsOnAStopsWithdrawalIsRefused: a take that comes while a Stop records the
// withdrawal of its attempt, holding the post's lock as recordWithdrawals holds it, waits on that
// lock, and once the Stop commits it is refused 409 ACCEPT_WITHDRAWN with no acceptance and no
// comment.accepted. A take that read the attempt without waiting on the Stop's lock would accept it
// and fail.
func TestATakeThatWaitsOnAStopsWithdrawalIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	post := rig.Post(t, apitest.DirectSession, apitest.DirectText("A Send whose take waits on its Stop"))
	ctx := context.Background()
	stop, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the Stop's transaction: %v", err)
	}
	defer stop.Rollback(ctx)
	if err := conversations.LockWithdrawnPostsForTest(ctx, stop, []string{post}); err != nil {
		t.Fatalf("take the Stop's lock on the post: %v", err)
	}
	if _, err := stop.Exec(ctx, `update comment_deliveries set withdrawn_at = now() where comment_id = $1 and attempt = 1`, post); err != nil {
		t.Fatalf("record the withdrawal: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.Take(t, post, 1, apitest.DirectSession, nil) }()
	apitest.WaitForLockWait(t, rig.Database, "%from comments where id = $1 for no key update%", answered)
	if err := stop.Commit(ctx); err != nil {
		t.Fatalf("commit the Stop's withdrawal: %v", err)
	}
	took := <-answered
	if took.Code != http.StatusConflict || apitest.RefusalCode(took.Body.Bytes()) != "ACCEPT_WITHDRAWN" {
		t.Errorf("the take that waited on the Stop: status=%d body=%s, want 409 ACCEPT_WITHDRAWN", took.Code, took.Body.String())
	}
	if state, want := acceptedOf(t, rig.Database, post), "(session:"+apitest.DirectSession+",1,f,) | 0"; state != want {
		t.Errorf("the refused take left %s, want %s", state, want)
	}
}

// TestALockOfAThreadsPostsTakesAReplyBeforeTheFirstPost: each statement that locks several posts of a
// direct thread holds the reply while it waits for the first post, the order in which the write of a
// reply to that reply takes them, so neither can hold the post that the other waits for.
func TestALockOfAThreadsPostsTakesAReplyBeforeTheFirstPost(t *testing.T) {
	t.Parallel()
	for name, lock := range map[string]func(context.Context, pgx.Tx, []string) error{
		"a stop's withdrawn posts": conversations.LockWithdrawnPostsForTest,
		"the posts of a batch":     refs.LockCommentOwners,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewDirectPostRig(t)
			first := rig.Post(t, apitest.DirectSession, apitest.DirectText("The first post of a thread"))
			const reply = "ffffffff-ffff-4fff-bfff-ffffffffffff"
			apitest.SeedExec(t, rig.Database, "a reply whose id sorts after the first post's", `
				insert into comments (id, direct_session_id, reply_to, answers, author, body)
				select $2::uuid, direct_session_id, id, id, author, 'And one more thing.' from comments where id = $1::uuid`, first, reply)
			held := apitest.HoldGateRow(t, rig.Database, "the thread's first post", `
				select 1 from comments where id = $1::uuid for no key update`, first)
			ctx := t.Context()
			locking, err := rig.Database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that locks both posts: %v", err)
			}
			defer locking.Rollback(context.Background())
			locked := make(chan error, 1)
			go func() { locked <- lock(ctx, locking, []string{first, reply}) }()
			apitest.AwaitWaitersBehind(t, held.Tx, 1, "the lock of both posts to queue behind the first one", "the thread's first post", func() {
				select {
				case err := <-locked:
					t.Fatalf("both posts were locked while the first one was held: %v", err)
				default:
				}
			})
			_, err = rig.Database.Pool.Exec(ctx, `select 1 from comments where id = $1::uuid for no key update nowait`, reply)
			if !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
				t.Errorf("a lock of the reply while the first post is waited for answered %v, want SQLSTATE %s: the reply is held", err, pgerrcode.LockNotAvailable)
			}
			held.Release()
			if err := testwait.Receive(t, "both posts to be locked", locked); err != nil {
				t.Errorf("the lock of both posts once the first one was free: %v", err)
			}
		})
	}
}

// TestADirectPostCarriesUrgencyInItsAttemptAndFrame: a direct post's urgency is stored on its
// attempt, answered in its create's attempt, and carried by its send and by its frame's attempt; a
// post with none carries none. A relay that sent the attempt without reading its urgency, or a
// create that stored none, fails.
func TestADirectPostCarriesUrgencyInItsAttemptAndFrame(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	for _, urgency := range []string{"high", ""} {
		text := apitest.DirectText("An urgent direct post " + urgency)
		body := map[string]any{"body": text, "delivery": "steer"}
		if urgency != "" {
			body["urgency"] = urgency
		}
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/agents/"+apitest.DirectSession+"/comments", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("the post: status=%d body=%s", response.Code, response.Body.String())
		}
		created := apitest.DecodeBody[model.Comment](t, response)
		testserver.AwaitIntentsSettled(t, rig.Database, created.ID)
		if len(created.Deliveries) != 1 || core.DerefForTest(created.Deliveries[0].Urgency) != urgency {
			t.Errorf("urgency %q: the create answered %+v, want one attempt of that urgency", urgency, created.Deliveries)
		}
		var stored *string
		if err := rig.Database.Pool.QueryRow(context.Background(), `select urgency from comment_deliveries where comment_id = $1`, created.ID).Scan(&stored); err != nil {
			t.Fatalf("read the attempt's urgency: %v", err)
		}
		if core.DerefForTest(stored) != urgency {
			t.Errorf("urgency %q: the attempt stores %v", urgency, stored)
		}
		sends := rig.Listened.SendsOf(text)
		if len(sends) != 1 || sends[0].Urgency != urgency {
			t.Fatalf("urgency %q: the sends were %+v, want one carrying it", urgency, sends)
		}
		var frame struct {
			Event struct {
				Payload struct {
					Deliveries []model.CommentDelivery `json:"deliveries"`
				} `json:"payload"`
			} `json:"event"`
		}
		if err := json.Unmarshal([]byte(sends[0].Payload), &frame); err != nil {
			t.Fatalf("decode the frame %s: %v", sends[0].Payload, err)
		}
		if deliveries := frame.Event.Payload.Deliveries; len(deliveries) != 1 || core.DerefForTest(deliveries[0].Urgency) != urgency {
			t.Errorf("urgency %q: the frame's attempts are %+v", urgency, deliveries)
		}
	}
}

// TestASwitchToAStoppedSessionFailsAndIsNotQueued: a person's model switch in a direct post asks
// the listener for a session that is running now, as a direct message's does: to a stopped
// session the attempt fails with the listener's own reason, and nothing is stored for it, and to a
// running one it is sent asking for a running session. A relay that judged no switch would queue
// the switch for the stopped session.
func TestASwitchToAStoppedSessionFailsAndIsNotQueued(t *testing.T) {
	t.Parallel()
	listener := apitest.StoppedAndLive(t)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.Url)
	stopped := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/agents/s1/comments", map[string]any{"body": "/model claude-opus", "delivery": "steer"}, "alice")
	if stopped.Code != http.StatusCreated {
		t.Fatalf("the switch: status=%d body=%s", stopped.Code, stopped.Body.String())
	}
	switched := apitest.DecodeBody[model.Comment](t, stopped)
	attempts := testserver.SettledCommentDeliveries(t, database, switched.ID)
	if len(attempts) != 1 || attempts[0].State != model.DeliveryStateFailed || core.DerefForTest(attempts[0].Error) != "the session is stopped" {
		t.Errorf("the switch's attempts = %+v, want one failed: the session is stopped", attempts)
	}
	if sends := listener.SentTo("s1"); len(sends) != 0 {
		t.Errorf("the listener stored %d sends of the switch for the stopped session, want none", len(sends))
	}
	live := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/agents/s2/comments", map[string]any{"body": "/model claude-opus", "delivery": "steer"}, "alice")
	if live.Code != http.StatusCreated {
		t.Fatalf("the switch to a running session: status=%d body=%s", live.Code, live.Body.String())
	}
	running := testserver.SettledCommentDeliveries(t, database, apitest.DecodeBody[model.Comment](t, live).ID)
	if len(running) != 1 || running[0].State != model.DeliveryStateSent {
		t.Errorf("the running session's attempts = %+v, want one sent", running)
	}
	if sends := listener.SentTo("s2"); len(sends) != 1 || sends[0]["connected_only"] != true {
		t.Errorf("the switch's send = %+v, want one asking for a running session", sends)
	}
}

// TestTheSessionOfADirectPostAnswersItsFailedFirstAttempt: `dispatch message --in-reply-to`, which
// answers attempt 1 of a post, stores the answer of the session the post is for also where attempt 1
// failed before it reached a session and a Retry delivered the post; another session is 403. One row
// for each way such an attempt ends: a session that must be running and that the listener does not
// know, the end of the first day, a later attempt delivered in its place, and rows that the relay
// cannot read.
//
// Production change that fails a row: that end leaving the attempt's session_id empty.
func TestTheSessionOfADirectPostAnswersItsFailedFirstAttempt(t *testing.T) {
	t.Parallel()
	const unknown = "s-unknown"
	rig := testserver.NewDirectPostRig(t)
	untried := func(t *testing.T) string {
		post := rig.Post(t, apitest.DirectSession, apitest.DirectText("A post whose first attempt waits"))
		apitest.SeedExec(t, rig.Database, "leave attempt 1 waiting, resolved to no session", `
			update comment_deliveries set state = 'pending', envelope_id = null, session_id = null, claimed_at = now() - interval '2 minutes'
			where comment_id = $1 and attempt = 1`, post)
		apitest.StrandIntentsForARetry(t, rig.Database, post)
		return post
	}
	pastItsFirstDay := func(t *testing.T, post string) {
		day := (model.IntentMaxRetryAge + time.Minute).Seconds()
		apitest.SeedExec(t, rig.Database, "let the attempt's first day pass", `
			update comment_deliveries set created_at = created_at - make_interval(secs => $2) where comment_id = $1`, post, day)
		apitest.SeedExec(t, rig.Database, "let the first day of its intent pass, first tried at its start", `
			update delivery_intents set next_attempt_at = null, first_tried_at = created_at - make_interval(secs => $2),
			    created_at = created_at - make_interval(secs => $2)
			where post_id = $1`, post, day)
		apitest.WakeTheRelay(t, rig.Database)
		testserver.AwaitIntentsSettled(t, rig.Database, post)
	}
	deliverSecond := func(t *testing.T, post, session string) {
		apitest.SeedExec(t, rig.Database, "deliver the post by a Retry", `
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
			values ($1, 'session:' || $2::text, 2, 'steer', $2, 'sent')`, post, session)
	}
	for _, row := range []struct {
		name, session string
		end           func(t *testing.T) string
	}{
		{"a session that must be running is unknown", unknown, func(t *testing.T) string {
			post := testserver.PostID(t, rig.AnsweredComment(t, "/api/v2/agents/"+unknown+"/comments", map[string]any{
				"body": apitest.DirectText("A post for a running session"), "delivery": "steer", "connected_only": true,
			}))
			testserver.AwaitIntentsSettled(t, rig.Database, post)
			deliverSecond(t, post, unknown)
			return post
		}},
		{"its first day passed", apitest.DirectSession, func(t *testing.T) string {
			post := untried(t)
			pastItsFirstDay(t, post)
			deliverSecond(t, post, apitest.DirectSession)
			return post
		}},
		{"a later attempt was delivered", apitest.DirectSession, func(t *testing.T) string {
			post := untried(t)
			deliverSecond(t, post, apitest.DirectSession)
			if err := api.ServerSettleSupersededMentionsForTest(rig.Served, t.Context()); err != nil {
				t.Fatalf("settle the attempts a later one delivered: %v", err)
			}
			return post
		}},
		{"the relay cannot read its rows", apitest.DirectSession, func(t *testing.T) string {
			post := untried(t)
			var author string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select author::text from comments where id = $1`, post).Scan(&author); err != nil {
				t.Fatalf("read the author of %s: %v", post, err)
			}
			apitest.SeedExec(t, rig.Database, "write an author no build reads", `update comments set author = '{"kind": 7}' where id = $1`, post)
			pastItsFirstDay(t, post)
			apitest.SeedExec(t, rig.Database, "write the author again", `update comments set author = $2::jsonb where id = $1`, post, author)
			deliverSecond(t, post, apitest.DirectSession)
			return post
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			post := row.end(t)
			var state string
			if err := rig.Database.Pool.QueryRow(t.Context(), `
				select state from comment_deliveries where comment_id = $1 and attempt = 1`, post).Scan(&state); err != nil || state != model.DeliveryStateFailed {
				t.Fatalf("attempt 1 is %q (%v), want it failed", state, err)
			}
			answer := func(session string) *httptest.ResponseRecorder {
				return apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+post+"/reply", map[string]any{
					"actor": apitest.SessionActorOf(session), "attempt": 1, "body": apitest.DirectText("The answer"),
				})
			}
			apitest.RequireDirectRefusal(t, "another session's answer", answer(apitest.StrangerSession), http.StatusForbidden, "REPLY_FORBIDDEN", "")
			requireGatePassed(t, "the answer of the session the post is for", answer(row.session))
		})
	}
}

// TestAConnectedOnlyDirectPostToAKeptRoleIsNotKept: the twin of
// TestAConnectedOnlySendToAKeptRoleIsNotKept on the comment side: an attempt whose row asks for a
// running session (connected_only, as a carried post's attempt holds it) and whose mention
// resolves to a copy kept for a Legion role no session holds is refused with the listener's
// no-holder answer, and nothing is published for the role. A comment relay that does not carry
// the attempt's connected_only publishes the kept copy.
func TestAConnectedOnlyDirectPostToAKeptRoleIsNotKept(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "no holder for role " + strings.TrimPrefix(r.URL.Path, "/v1/roles/"), "reason": "unclaimed"})
		default:
			t.Errorf("unexpected request %s %s: a connected-only attempt keeps nothing for a role", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	testcleanup.Add(t, listener.Close)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A kept reviewer", "before")
	role := legionclaim.RoleToken("test", issue.Key, "reviewer")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Review this, running sessions only.", "mentions": []map[string]any{{"target": "role:" + role}},
	}))
	apitest.SeedExec(t, database, "ask the attempt for a running session", `update comment_deliveries set connected_only = 'connected_only' where comment_id = $1`, comment.ID)
	testserver.RelaySeededIntents(t, served, database, comment.ID)
	attempts := testserver.SettledCommentDeliveries(t, database, comment.ID)
	if len(attempts) != 1 || attempts[0].State != model.DeliveryStateFailed || core.DerefForTest(attempts[0].Error) != "no holder for role "+role ||
		attempts[0].EnvelopeID != nil {
		t.Errorf("the attempt = %+v, want failed with the listener's no-holder answer and nothing kept", attempts)
	}
}

// TestACommandPostRecordsItsOutcome: a person's command line in a direct post that S took as its
// turn records the outcome S reports with its answer, on the attempt; the outcome is refused, and
// nothing stored, before the take, from a session outside the conversation, from S's successor
// (who may still answer), and on a post that holds no command. A route that took command_outcome
// from any answering session, or stored it on a refused answer, fails.
func TestACommandPostRecordsItsOutcome(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{Successors: []string{apitest.SuccessorSession}})
	outcome := func(t *testing.T, post string) string {
		t.Helper()
		var stored *string
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select command_outcome || case when command_outcome_at is null then '' else '@' end
			from comment_deliveries where comment_id = $1 and attempt = 1`, post).Scan(&stored); err != nil {
			t.Fatalf("read the attempt's outcome: %v", err)
		}
		return core.DerefForTest(stored)
	}
	command := rig.Post(t, apitest.DirectSession, "/compact "+apitest.DirectText("now"))
	for _, refused := range []struct {
		name, session string
	}{{"before the take", apitest.DirectSession}, {"from a session outside the conversation", apitest.StrangerSession}} {
		response := rig.DirectAnswer(t, "v1", command, refused.session, map[string]any{"attempt": 1, "body": "Compacted.", "command_outcome": "ran"})
		apitest.RequireDirectRefusal(t, "an outcome "+refused.name, response, http.StatusForbidden, "REPLY_FORBIDDEN", "")
	}
	if took := rig.Take(t, command, 1, apitest.DirectSession, nil); took.Code != http.StatusOK {
		t.Fatalf("S's take of the command: status=%d body=%s", took.Code, took.Body.String())
	}
	successor := rig.DirectAnswer(t, "v2", command, apitest.SuccessorSession, map[string]any{"attempt": 1, "body": "Compacted, by the successor.", "command_outcome": "ran"})
	apitest.RequireDirectRefusal(t, "a successor's outcome", successor, http.StatusForbidden, "REPLY_FORBIDDEN", "")
	if got := outcome(t, command); got != "" {
		t.Errorf("the refused outcomes stored %q", got)
	}
	answered := rig.DirectAnswer(t, "v1", command, apitest.DirectSession, map[string]any{"attempt": 1, "body": "Compacted.", "command_outcome": "ran"})
	if answered.Code != http.StatusCreated {
		t.Fatalf("S's answer with its outcome: status=%d body=%s, want 201", answered.Code, answered.Body.String())
	}
	if got := outcome(t, command); got != "ran@" {
		t.Errorf("the attempt records outcome %q, want ran with its time", got)
	}
	plain := rig.Post(t, apitest.DirectSession, apitest.DirectText("No command here"))
	if took := rig.Take(t, plain, 1, apitest.DirectSession, nil); took.Code != http.StatusOK {
		t.Fatalf("S's take of the plain post: status=%d body=%s", took.Code, took.Body.String())
	}
	refused := rig.DirectAnswer(t, "v1", plain, apitest.DirectSession, map[string]any{"attempt": 1, "body": "Done.", "command_outcome": "ran"})
	apitest.RequireDirectRefusal(t, "an outcome on a post with no command", refused, http.StatusForbidden, "REPLY_FORBIDDEN", "")
	if got := outcome(t, plain); got != "" {
		t.Errorf("the plain post's attempt records outcome %q", got)
	}
}

// TestADirectPostToAnUnknownSessionIsQueuedAndReachesItOnRegister: a direct post to a session no
// store of the listener's holds is queued by Dispatch itself on the session's own subject, under
// the attempt's send key and with its frame, so the session reads it when it registers again, and
// the attempt reads queued; a mention of that session in an issue comment keeps failing. A comment
// relay that did not queue fails the first, and one that queued every comment the second.
func TestADirectPostToAnUnknownSessionIsQueuedAndReachesItOnRegister(t *testing.T) {
	t.Parallel()
	publisher := conversations.NewAgentPublishRecorder()
	rig := testserver.NewDirectPostRigOn(t, testserver.TestServerOptions{AgentPublisher: publisher})
	const unknown = "s-unknown"
	text := apitest.DirectText("A direct post to a session nobody knows")
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/agents/"+unknown+"/comments", map[string]any{"body": text, "delivery": "steer"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("the post: status=%d body=%s", response.Code, response.Body.String())
	}
	post := apitest.DecodeBody[model.Comment](t, response).ID
	testserver.AwaitIntentsSettled(t, rig.Database, post)
	attempts := testserver.SettledCommentDeliveries(t, rig.Database, post)
	if len(attempts) != 1 || attempts[0].State != model.DeliveryStateQueued || core.DerefForTest(attempts[0].SessionID) != unknown || attempts[0].EnvelopeID == nil {
		t.Errorf("the attempt = %+v, want queued for %s by Dispatch with its envelope", attempts, unknown)
	}
	var queued []contracts.Envelope
	for _, envelope := range publisher.Published() {
		if envelope.Topic == contracts.LegacyAgentSubject(unknown) {
			queued = append(queued, envelope)
		}
	}
	if len(queued) != 1 || !strings.Contains(queued[0].DedupeKey, post) || !strings.Contains(queued[0].Payload, post) {
		t.Errorf("Dispatch queued %+v, want one copy of the post's frame on %s's subject under its send key", queued, unknown)
	}
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, rig.Handler, rig.Issue, map[string]any{
		"body": apitest.DirectText("Mentioning a session nobody knows"), "mentions": []map[string]any{{"target": "session:" + unknown}},
	}))
	testserver.AwaitIntentsSettled(t, rig.Database, comment.ID)
	if mention := testserver.SettledCommentDeliveries(t, rig.Database, comment.ID); len(mention) != 1 || mention[0].State != model.DeliveryStateFailed {
		t.Errorf("the issue comment's mention = %+v, want failed", mention)
	}
}

// TestTheFirstRetryOfAnAnswerOnAnIssueWaitsForAnUnknownSession: an answer on an issue is stored with
// no attempt, so its first Retry at the message route opens attempt 1. The answered session is one
// the listener does not know, and the attempt is queued on that session's own subject, as a message
// is. Rows: an answer this release stored, and one an older build wrote. A mention that an edit
// added to the answer keeps failing, at its first attempt and at its own Retry. A first Retry that
// takes the queueing from the answer's earlier attempts alone fails each row, and one that queues
// every Retry of an answer fails at the edit's mention.
func TestTheFirstRetryOfAnAnswerOnAnIssueWaitsForAnUnknownSession(t *testing.T) {
	t.Parallel()
	publisher := conversations.NewAgentPublishRecorder()
	rig := testserver.NewDirectPostRigOn(t, testserver.TestServerOptions{AgentPublisher: publisher})
	answered := func(t *testing.T, session string) string {
		root := apitest.DecodeBody[model.Message](t, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/messages",
			map[string]any{"body": apitest.DirectText("Which build?"), "target": "session:" + session, "delivery": "steer"}, "alice")).ID
		testserver.AwaitIntentsSettled(t, rig.Database, root)
		response := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+root+"/reply", apitest.SessionAnswerOf(session, apitest.DirectText("Build one.")))
		if response.Code != http.StatusCreated {
			t.Fatalf("the session's answer: status=%d body=%s, want 201", response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Message](t, response).ID
	}
	carried := func(t *testing.T, session string) string {
		var root, answer string
		for _, write := range []struct {
			id        *string
			statement string
			values    []any
		}{
			{&root, `insert into comments (issue_key, author, body, moved)
				values ($1, '{"kind":"user","id":"alice"}', 'Which build?', true) returning id::text`, []any{rig.Issue}},
			{&answer, `insert into comments (issue_key, author, body, reply_to, answers, answer_target, moved)
				select issue_key, jsonb_build_object('kind', 'session', 'id', $2::text), 'Build one.', id, id, 'session:' || $2::text, true
				from comments where id = $1 returning id::text`, []any{&root, session}},
		} {
			if err := rig.Database.Pool.QueryRow(t.Context(), write.statement, write.values...).Scan(write.id); err != nil {
				t.Fatalf("write the older build's post: %v", err)
			}
		}
		apitest.SeedExec(t, rig.Database, "write the mention of the session", `
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1, 'session:' || $2::text, 'steer', $2)`, root, session)
		apitest.SeedExec(t, rig.Database, "write the answered attempt", `
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, reply_id, requested_by, queues_unknown_session)
			values ($1, 'session:' || $2::text, 1, 'steer', $2, 'sent', $3, '{"kind":"user","id":"alice"}', true)`, root, session, answer)
		return answer
	}
	for _, row := range []struct {
		name  string
		write func(t *testing.T, session string) string
	}{{"an answer this release stored", answered}, {"an answer an older build wrote", carried}} {
		t.Run(row.name, func(t *testing.T) {
			session, added := "s-unknown-"+uuid.NewString(), "s-added-"+uuid.NewString()
			answer := row.write(t, session)
			edited := apitest.BearerRequest(t, rig.Handler, http.MethodPatch, "/api/v1/comments/"+answer,
				map[string]any{"actor": apitest.SessionActorOf(session), "body": "Build one. [planner](dispatch://agent/" + added + ") made it."})
			if edited.Code != http.StatusOK {
				t.Fatalf("the edit that names another session: status=%d body=%s", edited.Code, edited.Body.String())
			}
			testserver.AwaitIntentsSettled(t, rig.Database, answer)
			for _, retry := range []struct {
				route string
				input map[string]any
			}{
				{"comments", map[string]any{"delivery": "steer", "target": "session:" + added}},
				{"messages", map[string]any{"delivery": "steer"}},
			} {
				response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/"+retry.route+"/"+answer+"/deliveries", retry.input, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("the Retry at %s: status=%d body=%s, want 201", retry.route, response.Code, response.Body.String())
				}
			}
			testserver.AwaitIntentsSettled(t, rig.Database, answer)
			var states []string
			for _, attempt := range testserver.SettledCommentDeliveries(t, rig.Database, answer) {
				states = append(states, fmt.Sprintf("%s:%d %s", attempt.Target, attempt.Attempt, attempt.State))
			}
			slices.Sort(states)
			if want := []string{"session:" + added + ":1 failed", "session:" + added + ":2 failed", "session:" + session + ":1 queued"}; !slices.Equal(states, want) {
				t.Errorf("the answer's attempts = %q, want %q", states, want)
			}
			var queued []string
			for _, envelope := range publisher.Published() {
				if strings.Contains(envelope.DedupeKey, answer) {
					queued = append(queued, envelope.Topic)
				}
			}
			if want := []string{contracts.LegacyAgentSubject(session)}; !slices.Equal(queued, want) {
				t.Errorf("Dispatch queued the answer on %q, want %q", queued, want)
			}
		})
	}
}

// TestADirectPostIsRetriedByItsSessionAndItsWriter: under a credential that names no project, the
// session that a direct post is to and the session that wrote it, itself or for its person, each open
// one attempt. A third session, and one that took over from either of the two, are refused 403
// THREAD_FORBIDDEN and store none.
func TestADirectPostIsRetriedByItsSessionAndItsWriter(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	const writer, writersSuccessor = "s-writer", "s-writers-successor"
	rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{Successors: []string{apitest.SuccessorSession}})
	rig.Listener.NameSuccessors(writer, apitest.ReadAsBeforeSuccessors{Successors: []string{writersSuccessor}})
	person := apitest.MintPersonalToken(t, rig.Handler, "alice", "writes-through-an-agent", []string{model.ScopePerson}).Token
	for _, wrote := range []struct{ name, author string }{
		{"for its person", ""},
		{"under its own name", `{"kind":"session","id":"` + writer + `"}`},
	} {
		t.Run("the writer wrote "+wrote.name, func(t *testing.T) {
			text := apitest.DirectText("An agent writes " + wrote.name)
			post := testserver.CreatedID(t, apitest.AgentRequest(t, rig.Handler, http.MethodPost,
				"/api/v1/agents/"+apitest.DirectSession+"/messages?session="+writer, map[string]any{"body": text, "delivery": "btw"}, person))
			testserver.AwaitIntentsSettled(t, rig.Database, post)
			if wrote.author != "" {
				apitest.SeedExec(t, rig.Database, "name the writer as the author", `update comments set author = $2::jsonb where id = $1`, post, wrote.author)
			}
			attempts := len(testserver.SettledCommentDeliveries(t, rig.Database, post))
			for _, route := range []string{"/api/v2/comments/", "/api/v1/messages/"} {
				retry := func(session string) *httptest.ResponseRecorder {
					return apitest.BearerRequest(t, rig.Handler, http.MethodPost, route+post+"/deliveries",
						map[string]any{"delivery": "btw", "actor": apitest.SessionActorOf(session)})
				}
				for _, session := range []string{apitest.StrangerSession, apitest.SuccessorSession, writersSuccessor} {
					apitest.RequireDirectRefusal(t, session+"'s Retry at "+route, retry(session), http.StatusForbidden, "THREAD_FORBIDDEN", text)
				}
				for _, session := range []string{writer, apitest.DirectSession} {
					if response := retry(session); response.Code != http.StatusCreated {
						t.Errorf("%s's Retry at %s: status=%d body=%s, want 201", session, route, response.Code, response.Body.String())
					}
					testserver.AwaitIntentsSettled(t, rig.Database, post)
					attempts++
					if stored := len(testserver.SettledCommentDeliveries(t, rig.Database, post)); stored != attempts {
						t.Fatalf("after %s's Retry at %s the post has %d attempts, want %d: one for each Retry that was not refused", session, route, stored, attempts)
					}
				}
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
//
// TestEveryRetryOpensAnAttemptUnderAKeyOfItsOwn: a Retry, by a person or by a session, in the mode
// of the first attempt or in another, opens an attempt with the next number and is sent under that
// attempt's key, whose mode is the one the comment recorded on the mention. It does so over an
// attempt recorded failed, which may have landed, and over one that still waits, which it leaves as
// it was and which nothing sends once the Retry was delivered. Rows: an issue comment's mention, a
// direct post, a broadcast copy, which is a direct post too, and an old message, written by a base
// process. A Retry that took the waiting attempt over, or keyed its attempt by the message, by the
// mode it goes in or without its number, fails.
func TestEveryRetryOpensAnAttemptUnderAKeyOfItsOwn(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	target := "session:" + apitest.DirectSession
	for _, row := range []struct {
		name string
		post func(t *testing.T, text string) string
	}{
		{"an issue comment's mention", func(t *testing.T, text string) string {
			comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, rig.Handler, rig.Issue, map[string]any{
				"body": text, "mentions": []map[string]any{{"target": target, "delivery": "steer"}},
			}))
			testserver.AwaitIntentsSettled(t, rig.Database, comment.ID)
			return comment.ID
		}},
		{"a direct post", func(t *testing.T, text string) string { return rig.Post(t, apitest.DirectSession, text) }},
		{"a broadcast copy", func(t *testing.T, text string) string {
			created := apitest.DecodeBody[apitest.BroadcastResponse](t, apitest.PostBroadcast(t, rig.Handler, map[string]any{
				"body": text, "delivery": "steer", "session_ids": []string{apitest.DirectSession},
			}, "alice"))
			copyID := testserver.AwaitBroadcastDeliveries(t, rig.Handler, created.ID).Recipients[0].Message.ID
			testserver.AwaitIntentsSettled(t, rig.Database, copyID)
			return copyID
		}},
		{"an old message", func(t *testing.T, text string) string {
			return rig.CarriedMessage(t, model.Actor{Kind: "user", ID: "alice"}, target, apitest.DirectSession, "sent", text)
		}},
	} {
		for _, by := range []string{"a person", "a session"} {
			for _, first := range []string{"failed", "waiting"} {
				t.Run(row.name+", retried by "+by+", its first attempt "+first, func(t *testing.T) {
					text := apitest.DirectText(row.name + " retried by " + by)
					post := row.post(t, text)
					if first == "failed" {
						apitest.SeedExec(t, rig.Database, "record attempt 1 as a send whose answer was lost", `
							update comment_deliveries set state = 'failed', envelope_id = null, error = $2
							where comment_id = $1 and attempt = 1`, post, conversations.ReceiptTimeoutTextForTest)
					} else {
						apitest.SeedExec(t, rig.Database, "leave attempt 1 waiting, its claim free", `
							update comment_deliveries set state = 'pending', envelope_id = null, claimed_at = now() - interval '2 minutes'
							where comment_id = $1 and attempt = 1`, post)
						apitest.StrandIntentsForARetry(t, rig.Database, post)
					}
					mark := rig.Listened.Mark()
					var want []string
					for index, mode := range []string{"steer", "btw"} {
						input := map[string]any{"target": target, "delivery": mode}
						var response *httptest.ResponseRecorder
						if by == "a person" {
							response = apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/comments/"+post+"/deliveries", input, "alice")
						} else {
							input["actor"] = apitest.SessionActorOf(apitest.DirectSession)
							response = apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v2/comments/"+post+"/deliveries", input)
						}
						if response.Code != http.StatusCreated {
							t.Fatalf("the Retry in %s: status=%d body=%s", mode, response.Code, response.Body.String())
						}
						number := index + 2
						if opened := apitest.DecodeBody[model.CommentDelivery](t, response); opened.Attempt != number || opened.Delivery != mode {
							t.Fatalf("the Retry in %s answered attempt %d in %s, want attempt %d in %s", mode, opened.Attempt, opened.Delivery, number, mode)
						}
						if state := testserver.AwaitAttemptSettled(t, rig.Database, post, target, number); state != model.DeliveryStateSent {
							t.Fatalf("the Retry's attempt %d settled %s, want sent", number, state)
						}
						want = append(want, fmt.Sprintf("%s:%s:steer:%d", post, target, number))
					}
					if first == "waiting" {
						if err := api.ServerSettleSupersededMentionsForTest(rig.Served, t.Context()); err != nil {
							t.Fatalf("settle the attempts a later one delivered: %v", err)
						}
						comment, err := api.ServerLoadCommentForTest(rig.Served, t.Context(), rig.Database.Pool, post)
						if err != nil {
							t.Fatalf("read the post %s: %v", post, err)
						}
						if attempts := testserver.SettledCommentDeliveries(t, rig.Database, post); attempts[0].State != model.DeliveryStateFailed ||
							core.DerefForTest(attempts[0].Error) != conversations.MentionSupersededTextForTest(comment, false) {
							t.Errorf("attempt 1 = %+v, want it failed as one a later attempt delivered in its place", attempts[0])
						}
					}
					var keys []string
					for _, send := range rig.Listened.Since(mark) {
						if send.Path == "/v1/messages/send" && send.Message == text {
							keys = append(keys, send.IdempotencyKey)
						}
					}
					if !slices.Equal(keys, want) {
						t.Errorf("the listener took sends under %q, want the two Retries' alone, %q", keys, want)
					}
				})
			}
		}
	}
}

// TestAnUnmentionedCommentReachesTheClaimantOnceAndRecordsNoAttempt: a person's issue comment that
// mentions no one reaches the issue's claimant's session once, as the issue's own copy, and
// records no mention attempt and no delivery intent. A comment write that made the claimant a
// mention, or a copy that went twice, fails.
func TestAnUnmentionedCommentReachesTheClaimantOnceAndRecordsNoAttempt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	apitest.SeedExec(t, rig.Database, "claim the issue for S", `
		update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = now() where key = $1`,
		rig.Issue, apitest.DirectSession)
	text := apitest.DirectText("A comment that mentions no one")
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/comments", map[string]any{"body": text}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("the comment: status=%d body=%s", response.Code, response.Body.String())
	}
	comment := apitest.DecodeBody[model.Comment](t, response).ID
	var attempts, intents int
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select (select count(*) from comment_deliveries where comment_id = $1), (select count(*) from delivery_intents where post_id = $1)`,
		comment).Scan(&attempts, &intents); err != nil {
		t.Fatalf("count the comment's attempts: %v", err)
	}
	if attempts != 0 || intents != 0 {
		t.Errorf("the unmentioned comment recorded %d attempts and %d intents, want none", attempts, intents)
	}
	copies := awaitCopiesOf(t, rig, "comment.created", comment)
	reached := 0
	for topic := range copies {
		if strings.Contains(topic, apitest.DirectSession) {
			reached++
		}
	}
	if reached != 1 {
		t.Errorf("the comment's copies went to %v, want the claimant %s once", slices.Collect(maps.Keys(copies)), apitest.DirectSession)
	}
}

func awaitCopiesOf(t *testing.T, rig *testserver.DirectPostRig, eventType, id string) map[string]contracts.Envelope {
	t.Helper()
	apitest.AwaitPublished(t, rig.Database, id)
	return rig.Published.CopiesOf(t, eventType, id)
}

// TestASessionsOwnAnswerReachesNoSession: a post the conversation's session writes itself, an
// answer at direct-replies or a follow-up, stores no mention and no attempt, commits no delivery
// intent, and no frame of it reaches any session. An answer written as a mention of S fails.
func TestASessionsOwnAnswerReachesNoSession(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	post := rig.Post(t, apitest.DirectSession, apitest.DirectText("A direct post S answers"))
	answer := apitest.DirectText("S's answer")
	answered := rig.DirectAnswer(t, "v1", post, apitest.DirectSession, map[string]any{"attempt": 1, "body": answer})
	if answered.Code != http.StatusCreated {
		t.Fatalf("S's answer: status=%d body=%s", answered.Code, answered.Body.String())
	}
	followUp := apitest.DirectText("S's follow-up")
	followed := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v2/comments/"+post+"/direct-replies?follow_up=true",
		map[string]any{"actor": apitest.SessionActorOf(apitest.DirectSession), "attempt": 1, "body": followUp})
	if followed.Code != http.StatusCreated {
		t.Fatalf("S's follow-up: status=%d body=%s", followed.Code, followed.Body.String())
	}
	for _, response := range []*httptest.ResponseRecorder{answered, followed} {
		own := apitest.DecodeBody[model.Comment](t, response).ID
		var mentions, attempts, intents int
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select (select count(*) from comment_mentions where comment_id = $1), (select count(*) from comment_deliveries where comment_id = $1),
			       (select count(*) from delivery_intents where post_id = $1)`, own).Scan(&mentions, &attempts, &intents); err != nil {
			t.Fatalf("count the answer's deliveries: %v", err)
		}
		if mentions != 0 || attempts != 0 || intents != 0 {
			t.Errorf("S's own post %s holds %d mentions, %d attempts and %d intents, want none", own, mentions, attempts, intents)
		}
		apitest.AwaitPublished(t, rig.Database, own)
	}
	for _, text := range []string{answer, followUp} {
		if sends := rig.Listened.SendsOf(text); len(sends) != 0 {
			t.Errorf("S's own post was sent %+v, want to no session", sends)
		}
	}
}
