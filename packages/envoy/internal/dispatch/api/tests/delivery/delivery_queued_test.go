//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A session Envoy knows nothing about is refused by the text retryableDeliveryFailure and the
// dashboard both key on, and is excluded from a broadcast with the reason they key on there. With
// no publisher - NATS disabled and no test hooks - Dispatch cannot queue a targeted message to it
// either, so the attempt keeps that text.
func TestASessionTheListenerDoesNotKnowIsStillRefusedByTheSameText(t *testing.T) {
	t.Parallel()
	listener := apitest.StoppedAndLive(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url, NoAgentPublisher: true, Relay: true})

	created := apitest.PostAgentMessage(t, handler, "ghost", map[string]any{
		"body": "Anyone there?", "delivery": "aside",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("direct message to an unknown session: status=%d body=%s", created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)
	attempts := testserver.MessageAttempts(t, database, message.ID)
	refused := contracts.NoLiveSession + " ghost"
	if len(attempts) != 1 || attempts[0].State != "failed" || attempts[0].Error == nil ||
		*attempts[0].Error != refused {
		t.Fatalf("the stored attempts = %#v, want one failed attempt reading %q", attempts, refused)
	}
	if sends := listener.SentTo("ghost"); len(sends) != 0 {
		t.Fatalf("the listener took %d sends for a session it does not know, want none", len(sends))
	}

	response := apitest.PostBroadcast(t, handler, map[string]any{
		"body": "Stand down.", "delivery": "steer", "session_ids": []string{"s1", "ghost"},
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("broadcast: status=%d body=%s", response.Code, response.Body.String())
	}
	broadcast := apitest.DecodeBody[apitest.BroadcastResponse](t, response)
	if len(broadcast.Excluded) != 1 || broadcast.Excluded[0].SessionID != "ghost" ||
		broadcast.Excluded[0].Reason != contracts.NoLiveSession {
		t.Fatalf("excluded = %#v, want ghost alone, for %s", broadcast.Excluded, contracts.NoLiveSession)
	}
	if len(broadcast.Recipients) != 1 || broadcast.Recipients[0].SessionID != "s1" {
		t.Fatalf("recipients = %#v, want the stopped but known session alone", broadcast.Recipients)
	}
}

// A queued attempt is the session's turn to take: the listener handed it the message, so the
// accept route must not answer ACCEPT_FAILED, which it answers for an attempt the person was told
// had failed.
func TestASessionAcceptsAQueuedAttemptAsItsTurn(t *testing.T) {
	t.Parallel()
	listener := apitest.StoppedAndLive(t)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.Url)

	created := apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "Take this as your turn.", "delivery": "aside",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("direct message to a stopped session: status=%d body=%s", created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)
	if attempts := testserver.MessageAttempts(t, database, message.ID); len(attempts) != 1 || attempts[0].State != "queued" {
		t.Fatalf("the stored attempts = %#v, want one queued attempt to accept", attempts)
	}

	accepted := apitest.AcceptDelivery(t, handler, message.ID, 1, "s1")
	if accepted.Code != http.StatusOK {
		t.Fatalf("accept a queued attempt: status=%d code=%s body=%s",
			accepted.Code, apitest.ResponseCode(t, accepted), accepted.Body.String())
	}
	took := apitest.DecodeBody[apitest.AcceptedAttempt](t, accepted)
	if took.State != "queued" || took.AcceptedAs == nil || *took.AcceptedAs != conversations.AcceptedAsUserTurnForTest ||
		took.Body != "Take this as your turn." {
		t.Fatalf("the accepted attempt = %#v, want the queued attempt taken as a user turn", took)
	}
}

// The delivery sweep resumes and settles the attempts a dead sender left pending. A queued
// attempt is not one of them - the listener took its message - so a pass leaves it as it is.
func TestTheSweepLeavesAQueuedAttemptAlone(t *testing.T) {
	t.Parallel()
	listener := apitest.StoppedAndLive(t)
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url})
	ctx := context.Background()
	var messageID string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (direct_session_id, author, body, moved)
		values ('s1', '{"kind":"user","id":"alice"}', 'Queued and left alone.', true)
		returning id::text
	`).Scan(&messageID); err != nil {
		t.Fatalf("seed the message: %v", err)
	}
	apitest.SeedExec(t, database, "the message's mention", `
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1, 'session:s1', 'steer', 's1')
	`, messageID)
	if _, err := database.Pool.Exec(ctx, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, envelope_id,
		                                claimed_at, created_at, requested_by, queues_unknown_session)
		values ($1::uuid, 'session:s1', 1, 'steer', 's1', 'queued', 'envelope-s1',
		        now() - interval '10 minutes', now() - interval '10 minutes', '{"kind":"user","id":"alice"}', true)
	`, messageID); err != nil {
		t.Fatalf("seed the queued attempt: %v", err)
	}

	if err := api.ServerSettleOwedDeliveriesForTest(served, ctx); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	attempts := testserver.MessageAttempts(t, database, messageID)
	if len(attempts) != 1 || attempts[0].State != "queued" || attempts[0].Error != nil {
		t.Fatalf("after the sweep the attempts = %#v, want the one queued attempt untouched", attempts)
	}
	if sends := listener.SentTo("s1"); len(sends) != 0 {
		t.Fatalf("the sweep sent %d frames for a queued attempt, want none", len(sends))
	}
}

// A refused switch keeps its refusal on every later attempt of it, whichever button the person
// presses on the agent card: Retry sends it in the mode it was written in, Use BTW instead sends
// it in another, and both ask the listener for a session that is running now, because the
// message asked for one. Each attempt is settled failed with the listener's own reason and the
// listener stores nothing, so no `/model` line waits for the session to run again. The same switch
// to a session that is running is sent.
func TestARetryOfARefusedSwitchIsRefusedAgainAndQueuesNothing(t *testing.T) {
	t.Parallel()
	listener := apitest.StoppedAndLive(t)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.Url)

	created := apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "/model claude-opus", "delivery": "steer", "connected_only": true,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("the switch: status=%d body=%s", created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)

	for _, press := range []struct {
		name     string
		delivery string
	}{
		{name: "Retry", delivery: "steer"},
		{name: "Use BTW instead", delivery: "btw"},
	} {
		again := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries",
			map[string]any{"delivery": press.delivery}, "alice")
		if again.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", press.name, again.Code, again.Body.String())
		}
		attempt := apitest.DecodeBody[model.MessageDelivery](t, again)
		if attempt.State != "failed" || attempt.Error == nil || *attempt.Error != "the session is stopped" {
			t.Fatalf("%s answered %#v, want a failed attempt reading \"the session is stopped\"", press.name, attempt)
		}
	}

	attempts := testserver.MessageAttempts(t, database, message.ID)
	flags := connectedOnlyFlags(t, database, message.ID)
	if len(attempts) != 3 || len(flags) != 3 {
		t.Fatalf("the switch's attempts = %#v carrying connected_only %v, want three", attempts, flags)
	}
	for index, attempt := range attempts {
		if attempt.State != "failed" || !flags[index] ||
			attempt.Error == nil || *attempt.Error != "the session is stopped" {
			t.Fatalf("attempt %d = %#v, want it failed, carrying connected_only, reading \"the session is stopped\"",
				attempt.Attempt, attempt)
		}
	}
	if sends := listener.SentTo("s1"); len(sends) != 0 {
		t.Fatalf("the listener stored %d sends for the refused switch and its retries, want none", len(sends))
	}

	live := apitest.PostAgentMessage(t, handler, "s2", map[string]any{
		"body": "/model claude-opus", "delivery": "steer", "connected_only": true,
	}, "alice")
	if live.Code != http.StatusCreated {
		t.Fatalf("the switch to a running session: status=%d body=%s", live.Code, live.Body.String())
	}
	running := apitest.DecodeBody[model.Message](t, live)
	if attempts := testserver.MessageAttempts(t, database, running.ID); len(attempts) != 1 || attempts[0].State != "sent" {
		t.Fatalf("the running session's attempts = %#v, want one sent attempt", attempts)
	}
	if sends := listener.SentTo("s2"); len(sends) != 1 || sends[0]["connected_only"] != true {
		t.Fatalf("the switch's sends to the running session = %#v, want one carrying connected_only", sends)
	}
}

// TestTheSwitchRuleCaseByCase is plan D9's switch rule, one subtest per row of its table ("The
// switch rule, case by case", dispatch://INFRA-626/artifact/plan-md), every row sent to s1, a
// session the listener knows and that is not running. A switch is a person's own Send or Aside
// (not one an agent wrote for them) on no issue, no broadcast's copy, whose whole body is one
// /model or /effort line: the one shape a session runs as its own turn (isUserTurnCandidate in
// packages/pi-shared/src/accept-user-turn.ts, isSessionSwitch here). Every attempt of one, and
// every send, is refused 409 "the session is stopped" with nothing stored, whatever its request
// said and whatever its row holds. The same line in any other shape reaches the session as a card
// and changes no model, so it is stored for the session and recorded queued like any other message
// (spec R6). The rule is judged at each send, so an attempt's connected_only carries only what its
// request asked, which only the agents route takes; a request that asks it holds any message to a
// running session, a switch or not. A row leaves its stranded attempts first, before the outbox
// starts at the first wait for a settled attempt: an outbox adopts such attempts when it takes its
// hold, and then once a minute.
func TestTheSwitchRuleCaseByCase(t *testing.T) {
	t.Parallel()
	const line = "/model anthropic/claude-x"
	const person, session = `{"kind":"user","id":"alice"}`, `{"kind":"session","id":"s2"}`
	for _, row := range []struct {
		name    string
		refused bool
		judge   func(t *testing.T, rig switchRuleRig) []judgedAttempt
	}{
		{
			name: "a switch, attempt 1", refused: true,
			judge: func(t *testing.T, rig switchRuleRig) []judgedAttempt {
				var judged []judgedAttempt
				for _, sent := range []struct {
					what  string
					input map[string]any
				}{
					{what: "a model switch from a tab older than connected_only", input: map[string]any{"body": line, "delivery": "steer"}},
					{what: "a thinking switch from a tab older than connected_only", input: map[string]any{"body": "/effort high", "delivery": "steer"}},
					{what: "a model switch sent as an Aside", input: map[string]any{"body": line, "delivery": "aside"}},
					{what: "the live view's switch", input: map[string]any{"body": line, "delivery": "steer", "connected_only": true}},
				} {
					message := rig.Send(t, sent.what, sent.input)
					asked, _ := sent.input["connected_only"].(bool)
					judged = append(judged, rig.attempt(t, sent.what, message.ID, 1, asked))
				}
				return judged
			},
		},
		{
			name: "a switch, any later attempt", refused: true,
			judge: func(t *testing.T, rig switchRuleRig) []judgedAttempt {
				unflagged := rig.strand(t, person, line, "steer", false)
				flagged := rig.strand(t, person, line, "steer", true)
				rig.sweep(t)
				sent := rig.Send(t, "the switch", map[string]any{"body": line, "delivery": "steer"})
				aside := rig.Send(t, "the switch sent as an Aside", map[string]any{"body": line, "delivery": "aside"})
				earlier := rig.Send(t, "an earlier release's switch",
					map[string]any{"body": line, "delivery": "steer", "connected_only": true})
				if _, err := rig.database.Pool.Exec(context.Background(),
					`update comment_deliveries set connected_only = null where comment_id = $1`, earlier.ID); err != nil {
					t.Fatalf("write the switch's attempt 1 as an earlier release wrote it: %v", err)
				}
				judged := []judgedAttempt{
					rig.press(t, "Retry", sent.ID, "steer", 2, false),
					rig.press(t, "Use Aside instead", sent.ID, "aside", 3, false),
					rig.press(t, "Use Send instead of the Aside", aside.ID, "steer", 2, false),
					rig.press(t, "Retry of an earlier release's switch", earlier.ID, "steer", 2, false),
					rig.press(t, "Use Aside instead of an earlier release's switch", earlier.ID, "aside", 3, false),
				}
				return append(judged,
					rig.attempt(t, "the sweep's resume of an earlier release's switch", unflagged, 1, false),
					rig.attempt(t, "the sweep's resume of the live view's switch", flagged, 1, true),
				)
			},
		},
		{
			name: "the line in an issue message or a mention",
			judge: func(t *testing.T, rig switchRuleRig) []judgedAttempt {
				issue := apitest.CreateInteractionIssue(t, rig.handler, "QUE", "A switch line on an issue", "before")
				message := apitest.CreateIssueMessage(t, rig.handler, issue.Key, map[string]any{
					"body": line, "target": "session:s1", "delivery": "steer",
				}, "alice")
				comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, rig.handler, issue.Key, map[string]any{
					"body": line, "mentions": []map[string]string{{"target": "session:s1"}},
				}))
				settled := testserver.SettledCommentDeliveries(t, rig.database, comment.ID)
				if len(settled) != 1 {
					t.Fatalf("the mention's attempts = %#v, want one", settled)
				}
				return []judgedAttempt{
					rig.attempt(t, "an issue message", message.ID, 1, false),
					{what: "a mention", state: settled[0].State, failure: settled[0].Error},
				}
			},
		},
		{
			name: "the line in a broadcast copy",
			judge: func(t *testing.T, rig switchRuleRig) []judgedAttempt {
				var judged []judgedAttempt
				for _, delivery := range []string{"steer", "aside"} {
					what := "a broadcast copy sent in " + delivery
					response := apitest.PostBroadcast(t, rig.handler, map[string]any{
						"body": line, "delivery": delivery, "session_ids": []string{"s1"},
					}, "alice")
					if response.Code != http.StatusCreated {
						t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
					}
					settled := testserver.AwaitBroadcastDeliveries(t, rig.handler, apitest.DecodeBody[apitest.BroadcastResponse](t, response).ID)
					if len(settled.Recipients) != 1 || settled.Recipients[0].SessionID != "s1" {
						t.Fatalf("%s: recipients = %#v, want s1 alone", what, settled.Recipients)
					}
					judged = append(judged, rig.attempt(t, what, settled.Recipients[0].Message.ID, 1, false))
				}
				return judged
			},
		},
		{
			name: "the line as BTW",
			judge: func(t *testing.T, rig switchRuleRig) []judgedAttempt {
				btw := rig.Send(t, "a BTW", map[string]any{"body": line, "delivery": "btw"})
				refused := rig.Send(t, "a switch", map[string]any{"body": line, "delivery": "steer"})
				return []judgedAttempt{
					rig.attempt(t, "a BTW", btw.ID, 1, false),
					rig.press(t, "Use BTW instead of a refused switch", refused.ID, "btw", 2, false),
				}
			},
		},
		{
			name: "the line in a message a session sent",
			judge: func(t *testing.T, rig switchRuleRig) []judgedAttempt {
				stranded := rig.strand(t, session, line, "steer", false)
				rig.sweep(t)
				retried := rig.Store(t, session, line, "steer")
				if _, err := rig.database.Pool.Exec(context.Background(), `
					insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, queues_unknown_session)
					values ($1::uuid, 'session:s1', 1, 'steer', 's1', 'failed', 'the session is stopped', true)
				`, retried); err != nil {
					t.Fatalf("write the session's message's first attempt: %v", err)
				}
				return []judgedAttempt{
					rig.press(t, "a person's Retry of a session's message", retried, "steer", 2, false),
					rig.attempt(t, "the sweep's resume of a session's message", stranded, 1, false),
				}
			},
		},
		{
			name: "a message whose request asked connected_only", refused: true,
			judge: func(t *testing.T, rig switchRuleRig) []judgedAttempt {
				stranded := rig.strand(t, person, "hello", "steer", true)
				rig.sweep(t)
				message := rig.Send(t, "a plain message asking connected_only",
					map[string]any{"body": "hello", "delivery": "steer", "connected_only": true})
				return []judgedAttempt{
					rig.attempt(t, "a plain message asking connected_only", message.ID, 1, true),
					rig.attempt(t, "the sweep's resume of a plain message that asked connected_only", stranded, 1, true),
				}
			},
		},
		{
			name: "any other message",
			judge: func(t *testing.T, rig switchRuleRig) []judgedAttempt {
				var judged []judgedAttempt
				for _, sent := range []struct{ what, body string }{
					{what: "a plain message", body: "hello"},
					{what: "a message that mentions /model", body: "Run " + line + " when you are back."},
					{what: "a /model line with more words", body: line + " and then carry on"},
				} {
					message := rig.Send(t, sent.what, map[string]any{"body": sent.body, "delivery": "steer"})
					judged = append(judged, rig.attempt(t, sent.what, message.ID, 1, false))
				}
				return judged
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			listener := apitest.StoppedAndLive(t)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url})
			judged := row.judge(t, switchRuleRig{handler: handler, database: database, served: served})
			for _, attempt := range judged {
				switch {
				case row.refused && (attempt.state != "failed" || core.DerefForTest(attempt.failure) != "the session is stopped"):
					t.Errorf("%s: the attempt is %s (%q), want it refused, failed reading \"the session is stopped\"",
						attempt.what, attempt.state, core.DerefForTest(attempt.failure))
				case !row.refused && (attempt.state != "queued" || attempt.failure != nil):
					t.Errorf("%s: the attempt is %s (%q), want it queued", attempt.what, attempt.state, core.DerefForTest(attempt.failure))
				}
				if attempt.connectedOnly != attempt.asked {
					t.Errorf("%s: the attempt carries connected_only=%v, want %v, what its request asked",
						attempt.what, attempt.connectedOnly, attempt.asked)
				}
			}
			for _, send := range listener.RefusedFor("s1") {
				if send["connected_only"] != true {
					t.Errorf("a refused send = %#v, want it carrying connected_only", send)
				}
			}
			stored := listener.SentTo("s1")
			for _, send := range stored {
				if _, asked := send["connected_only"]; asked {
					t.Errorf("a stored send asked for a running session: %#v", send)
				}
			}
			want := len(judged)
			if row.refused {
				want = 0
			}
			if len(stored) != want {
				t.Errorf("the listener stored %d sends for s1, want %d", len(stored), want)
			}
		})
	}
}

type switchRuleRig struct {
	handler  http.Handler
	database *store.Store
	served   *api.ServerForTest
}

type judgedAttempt struct {
	what          string
	state         string
	failure       *string
	connectedOnly bool
	asked         bool
}

func (rig switchRuleRig) Send(t *testing.T, what string, input map[string]any) model.Message {
	t.Helper()
	created := apitest.PostAgentMessage(t, rig.handler, "s1", input, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s", what, created.Code, created.Body.String())
	}
	return apitest.DecodeBody[model.Message](t, created)
}

func (rig switchRuleRig) press(t *testing.T, what, messageID, delivery string, n int, asked bool) judgedAttempt {
	t.Helper()
	pressed := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+messageID+"/deliveries",
		map[string]any{"delivery": delivery}, "alice")
	if pressed.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s", what, pressed.Code, pressed.Body.String())
	}
	return rig.attempt(t, what, messageID, n, asked)
}

func (rig switchRuleRig) attempt(t *testing.T, what, messageID string, n int, asked bool) judgedAttempt {
	t.Helper()
	testserver.AwaitAttemptSettled(t, rig.database, messageID, "", n)
	attempts := testserver.MessageAttempts(t, rig.database, messageID)
	flags := connectedOnlyFlags(t, rig.database, messageID)
	if len(attempts) != n || len(flags) != n {
		t.Fatalf("%s: the message has %d attempts, want %d", what, len(attempts), n)
	}
	latest := attempts[n-1]
	return judgedAttempt{
		what: what, state: latest.State, failure: latest.Error, connectedOnly: flags[n-1], asked: asked,
	}
}

func (rig switchRuleRig) Store(t *testing.T, author, body, delivery string) string {
	t.Helper()
	var messageID string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into comments (direct_session_id, author, body, moved) values ('s1', $1::text::jsonb, $2, true)
		returning id::text
	`, author, body).Scan(&messageID); err != nil {
		t.Fatalf("store the message: %v", err)
	}
	apitest.SeedExec(t, rig.database, "the message's mention", `
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1, 'session:s1', $2, 's1')
	`, messageID, delivery)
	return messageID
}

func (rig switchRuleRig) strand(t *testing.T, author, body, delivery string, connectedOnly bool) string {
	t.Helper()
	messageID := rig.Store(t, author, body, delivery)
	if _, err := rig.database.Pool.Exec(context.Background(), `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state,
		                                claimed_at, created_at, requested_by, connected_only, queues_unknown_session)
		values ($1::uuid, 'session:s1', 1, $2, 's1', 'pending', now() - interval '10 minutes', now() - interval '10 minutes',
		        $3::text::jsonb, $4, true)
	`, messageID, delivery, author, model.ConnectedOnlyColumn(connectedOnly)); err != nil {
		t.Fatalf("strand the message's attempt: %v", err)
	}
	return messageID
}

func (rig switchRuleRig) sweep(t *testing.T) {
	t.Helper()
	if err := api.ServerSettleOwedDeliveriesForTest(rig.served, context.Background()); err != nil {
		t.Fatalf("sweep: %v", err)
	}
}

// A /model line an agent sends for its person, with the person's own agent token, is recorded as
// the person with the agent's act, and the session's accept refuses it (ACCEPT_WRITTEN_BY_AGENT):
// it reaches the session as a card and is never run as a turn, so it changes no model. It is "a
// message a session sent", which plan v5's switch table queues for a stopped session (R6), and
// no switch: the switch rule holds only the shape a session runs as its turn.
func TestASwitchLineAnAgentSentForItsPersonIsQueuedForAStoppedSession(t *testing.T) {
	t.Parallel()
	listener := apitest.StoppedAndLive(t)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.Url)
	token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)

	created := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/agents/s1/messages?session="+apitest.ActingSession, map[string]any{
		"body": "/model acme/model-b", "delivery": "steer",
	}, token.Token)
	if created.Code != http.StatusCreated {
		t.Fatalf("send the line with a personal token: status=%d body=%s", created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)
	if message.Author.Kind != "user" || message.Author.Act == nil {
		t.Fatalf("the message's author = %#v, want the person with the agent's act", message.Author)
	}
	if attempts := testserver.MessageAttempts(t, database, message.ID); len(attempts) != 1 || attempts[0].State != "queued" {
		t.Fatalf("the agent's line for its person to the stopped session = %#v, want one queued attempt", attempts)
	}
	if refused := listener.RefusedFor("s1"); len(refused) != 0 {
		t.Fatalf("the listener refused %d sends of the agent's line, want none: %#v", len(refused), refused)
	}
}

// The claim holder's liveness read stays the registry's own: a stopped session holds no claim, so
// it must read as no holder at all. A delivery's read of the same session, beside it, finds it.
func TestTheClaimHoldersLivenessReadNeverAsksForStoppedSessions(t *testing.T) {
	t.Parallel()
	listener := apitest.StoppedAndLive(t)
	_, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url})
	direct := testserver.DirectServer(deps)
	ctx := context.Background()

	liveness, err := api.ServerFetchHolderLivenessForTest(direct, ctx, deps.Store.Pool, model.IssueClaim{Actor: model.Actor{Kind: "session", ID: "s1"}}, model.Viewer{})
	if err != nil {
		t.Fatalf("read the holder's liveness: %v", err)
	}
	if !issuekit.HolderLivenessFetchedForTest(&liveness) || issuekit.HolderLivenessHolderForTest(&liveness) != nil {
		t.Fatalf("liveness of a stopped holder = %#v, want fetched with no holder", liveness)
	}

	found := api.ServerResolveDeliveryTargetForTest(direct, ctx, *conversations.NewPostWriterForTest(conversations.PostWriterFieldsForTest{Author: model.Actor{Kind: "user", ID: "alice"}}), model.Route{Kind: "session", ID: "s1"}, "steer")
	if conversations.DeliveryTargetSessionIDForTest(&found) != "s1" || conversations.DeliveryTargetResolveErrorForTest(&found) != "" {
		t.Fatalf("a delivery resolved s1 as (%q, %q), want it resolved with no error", conversations.DeliveryTargetSessionIDForTest(&found), conversations.DeliveryTargetResolveErrorForTest(&found))
	}
}

func connectedOnlyFlags(t *testing.T, database *store.Store, messageID string) []bool {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select `+model.ConnectedOnlySQL+` from comment_deliveries where comment_id = $1 order by attempt
	`, messageID)
	if err != nil {
		t.Fatalf("read the connected_only flags of %s: %v", messageID, err)
	}
	flags, err := pgx.CollectRows(rows, pgx.RowTo[bool])
	if err != nil {
		t.Fatalf("read the connected_only flags of %s: %v", messageID, err)
	}
	return flags
}
