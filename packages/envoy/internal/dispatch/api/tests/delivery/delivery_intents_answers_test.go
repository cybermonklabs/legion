//go:build testhooks

package delivery_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAMessageAndARetryAnswerTheOutcomeTheRelaySettled(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAnswersRig(t)
	golden := readAsBeforeEntries(t)

	t.Run("a comment's create mentioning a session answers its attempt pending at once", func(t *testing.T) {
		const body, target = "a mention answered 200 connected", "session:s-connected"
		rig.RequireCommentAnswersPendingAtOnce(t, body, target, func(answer []byte) {
			const row = "the comment create's 201 answer for a session mention whose lookup pinned its session"
			requireTheSessionMentionAnswerAsRecorded(t, golden[row], apitest.EncodeReadAsBefore(t, apitest.ReadAsBeforeShape{Row: row, Body: answer}))
		})
	})
	t.Run("a comment's create mentioning a role answers its attempt pending at once", func(t *testing.T) {
		const body, target = "a role mention whose holder answered 200 connected", "role:mention-holder"
		rig.RequireCommentAnswersPendingAtOnce(t, body, target, func(answer []byte) {
			const row = "the comment create's 201 answer for a role mention whose lookup the listener did not answer"
			if read := apitest.EncodeReadAsBefore(t, apitest.ReadAsBeforeShape{Row: row, Body: answer}); !bytes.Equal(read, golden[row]) {
				t.Errorf("the comment's create answered otherwise than the base answered a role mention whose lookup had no answer:\nrecorded: %s\nread:     %s",
					golden[row], read)
			}
		})
	})
	t.Run("a broadcast's create answers each copy's attempt pending at once", rig.RequireBroadcastAnswersPendingAtOnce)
	t.Run("Send capability", func(t *testing.T) {
		rig.CheckSendCapability(t)
	})

	for _, write := range answersWrites() {
		for _, row := range answersRows() {
			t.Run(write.Name+": "+row.name, func(t *testing.T) { row.run(t, rig, write, golden) })
		}
	}
	t.Run("a message's Retry changes its mode", requireMessageRetryInAnotherMode)
}

func requireMessageRetryInAnotherMode(t *testing.T) {
	t.Helper()
	t.Parallel()
	modes := []string{"steer", "btw"}
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		"s-takes":  {Title: "takes", Capabilities: modes},
		"s-outage": {Title: "outage", Capabilities: modes, Answer: apitest.ReadAsBeforeOutage},
	}, nil)
	recovered := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		"s-takes":  {Title: "takes", Capabilities: modes},
		"s-outage": {Title: "recovered", Capabilities: modes},
	}, nil)
	rig := testserver.NewIntentRig(t, "MDE", listener, nil, testserver.TestServerOptions{})
	deps := api.ServerDepsForTest(rig.Served)
	outage := deps.Envoy
	live := dispatchenvoy.New(recovered.Url, dispatchenvoy.WithAccountTokenFile(apitest.TestEnvoyAccountTokenFile(t, recovered.Url)))
	relay := func(t *testing.T, message string, number int) model.IntentOutcome {
		t.Helper()
		for _, intent := range testserver.IntentsOf(t, rig.Database, message) {
			if intent.Attempt != number {
				continue
			}
			outcome, err := api.ServerBackgroundForTest(rig.Served).RelayIntent(t.Context(), intent, nil, model.Fence{})
			if err != nil {
				t.Fatalf("relay attempt %d of %s: %v", number, message, err)
			}
			return outcome
		}
		t.Fatalf("message %s has no intent of attempt %d", message, number)
		return model.IntentOutcome{}
	}
	const (
		notSent = "not sent: a later attempt of this mention superseded it"
		mayHave = "superseded by a later attempt of this mention; it may already have been delivered"
	)
	for _, row := range []struct {
		name, session          string
		tried, swept, noIntent bool
		reason                 string
	}{
		{name: "the relay ends one it never tried", session: "s-takes", reason: notSent},
		{name: "the sweep ends one that was never tried", session: "s-takes", swept: true, reason: notSent},
		{name: "the relay ends one it tried", session: "s-outage", tried: true, reason: mayHave},
		{name: "the sweep ends one that was tried", session: "s-outage", tried: true, swept: true, reason: mayHave},
		{name: "the sweep ends one left by an older release with no intent", session: "s-takes", swept: true, noIntent: true, reason: mayHave},
	} {
		t.Run(row.name, func(t *testing.T) {
			target := "session:" + row.session
			message := rig.IssueMessage(t, t.Name(), target)
			if row.tried {
				if outcome := relay(t, message, 1); !outcome.Retry {
					t.Fatalf("the first try answered %+v, want it to be retried", outcome)
				}
			}
			path := "/api/v1/messages/" + message
			retry := apitest.DecodeBody[model.MessageDelivery](t, apitest.WantStatus(t, "retry the message as btw",
				apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path+"/deliveries", map[string]string{"delivery": "btw"}, "alice"),
				http.StatusCreated))
			if retry.Attempt != 2 || retry.Delivery != "btw" || retry.State != model.DeliveryStatePending {
				t.Fatalf("the Retry answered %+v, want pending attempt 2 in btw mode", retry)
			}
			if first, err := conversationkit.LoadCommentDeliveryForTest(t.Context(), rig.Database.Pool, message, target, 1); err != nil ||
				first.Delivery != "steer" || first.State != model.DeliveryStatePending {
				t.Fatalf("opening the retry left the first attempt %+v (%v), want steer still pending before delivery", first, err)
			}
			if row.swept {
				apitest.SeedExec(t, rig.Database, "release the first attempt's claim", `
					update comment_deliveries set claimed_at = null where comment_id = $1 and attempt = 1`, message)
			}
			if row.noIntent {
				apitest.SeedExec(t, rig.Database, "leave the first attempt without an intent as an older release did", `
					delete from delivery_intents where post_id = $1 and attempt = 1`, message)
			}
			deps.Envoy = live
			defer func() { deps.Envoy = outage }()
			if outcome := relay(t, message, 2); outcome.State != model.IntentSent || !outcome.Settled {
				t.Fatalf("the Retry's relay answered %+v, want the btw attempt sent", outcome)
			}
			if row.swept {
				if err := api.ServerSettleSupersededMentionsForTest(rig.Served, t.Context()); err != nil {
					t.Fatalf("sweep the superseded steer attempt: %v", err)
				}
				if first, err := conversationkit.LoadCommentDeliveryForTest(t.Context(), rig.Database.Pool, message, target, 1); err != nil ||
					first.State != model.DeliveryStateFailed || core.DerefForTest(first.Error) != row.reason {
					t.Fatalf("the sweep left the first attempt %+v (%v), want it failed with %q", first, err, row.reason)
				}
			}
			if !row.noIntent {
				if outcome := relay(t, message, 1); !outcome.Settled {
					t.Fatalf("the old attempt's relay answered %+v, want it settled", outcome)
				}
			}
			read := apitest.ReadDecoded[struct {
				Message struct {
					Deliveries []model.MessageDelivery `json:"deliveries"`
				} `json:"message"`
			}](t, rig.Handler, path)
			if attempts := read.Message.Deliveries; len(attempts) != 2 {
				t.Fatalf("the message reads %+v, want both attempts", attempts)
			}
			first, second := read.Message.Deliveries[0], read.Message.Deliveries[1]
			if first.Attempt != 1 || first.Delivery != "steer" || first.State != model.DeliveryStateFailed || core.DerefForTest(first.Error) != row.reason {
				t.Errorf("the old attempt reads %+v, want steer failed with %q", first, row.reason)
			}
			if (first.FirstTriedAt != nil) != row.tried || (first.StoppedAt != nil) == row.noIntent {
				t.Errorf("the old attempt reads %+v, want a first try only where tried and a stop where an intent remained", first)
			}
			if second.Attempt != 2 || second.Delivery != "btw" || second.State != model.DeliveryStateSent {
				t.Errorf("the retry reads %+v, want attempt 2 sent as btw", second)
			}
		})
	}
}

func answersRetried(mention bool) map[string]string {
	rows := map[string]string{}
	for _, retry := range readAsBeforeRetries() {
		if retry.mention == mention {
			rows[retry.session] = retry.name
		}
	}
	return rows
}

func answersWrites() []testserver.AnswersWrite {
	messageRows := map[string]string{
		"s-connected": "a direct message answered 200 connected",
		"s-stopped":   "a direct message to a stopped session answered 200 stopped",
		"s-btw-only":  "a direct message to a session that does not advertise its delivery mode",
	}
	return []testserver.AnswersWrite{
		{Name: "a message's create", Golden: messageRows, Prepare: func(t *testing.T, rig *testserver.AnswersRig, session, body string) *apitest.AnswersRequest {
			return &apitest.AnswersRequest{
				Method: http.MethodPost, Path: "/api/v1/agents/" + session + "/messages", Input: map[string]any{"body": body, "delivery": "steer"},
				Body: body, Attempt: 1,
			}
		}},
		{Name: "a Retry of a mention", Retried: answersRetried(true), Golden: map[string]string{
			"s-connected": "a mention answered 200 connected",
			"s-stopped":   "a mention of a stopped session answered 200 stopped",
			"s-btw-only":  "a mention of a session that does not advertise its delivery mode",
		}, Prepare: func(t *testing.T, rig *testserver.AnswersRig, session, body string) *apitest.AnswersRequest {
			target := "session:" + session
			comment, _ := rig.Mention(t, body, target)
			testserver.IntentsOf(t, rig.Database, comment)
			testserver.RequireRelay(t, rig.Served)
			testserver.AwaitIntentsSettled(t, rig.Database, comment)
			return &apitest.AnswersRequest{
				Method: http.MethodPost, Path: "/api/v1/comments/" + comment + "/deliveries",
				Input: map[string]any{"delivery": "steer", "target": target},
				Body:  body, Post: comment, Target: target, Attempt: 2,
			}
		}},
		{Name: "a Retry of a message", Golden: messageRows, Retried: answersRetried(false), Prepare: func(t *testing.T, rig *testserver.AnswersRig, session, body string) *apitest.AnswersRequest {
			message := rig.DirectMessage(t, body, session, nil)
			testserver.IntentsOf(t, rig.Database, message)
			testserver.RequireRelay(t, rig.Served)
			testserver.AwaitIntentsSettled(t, rig.Database, message)
			return &apitest.AnswersRequest{
				Method: http.MethodPost, Path: "/api/v1/messages/" + message + "/deliveries", Input: map[string]any{"delivery": "steer"},
				Body: body, Post: message, Attempt: 2,
			}
		}},
	}
}

type answersRow struct {
	name string
	run  func(t *testing.T, rig *testserver.AnswersRig, write testserver.AnswersWrite, golden map[string][]byte)
}

func answersRows() []answersRow {
	settles := func(session string) func(*testing.T, *testserver.AnswersRig, testserver.AnswersWrite, map[string][]byte) {
		return func(t *testing.T, rig *testserver.AnswersRig, write testserver.AnswersWrite, golden map[string][]byte) {
			request := write.Prepare(t, rig, session, answersBody(t, write))
			release := rig.Listened.Hold(t)
			rig.AwaitWaiting(t, context.Background(), request)
			if session == "s-connected" {
				rig.Fake.Advance(200 * time.Millisecond)
			}
			release()
			answer := testwait.Receive(t, "the request to answer once the relay settled its attempt", request.Answered)
			rig.RequireAnswered(t, write, request, answer, write.Answer(t, golden, session, request.Attempt))
		}
	}
	return []answersRow{
		{name: "the relay settles it sent 200 ms after the commit", run: settles("s-connected")},
		{name: "the relay settles it queued for a stopped session", run: settles("s-stopped")},
		{name: "the relay settles it failed for a session that does not advertise the mode", run: settles("s-btw-only")},
		{name: "nothing settles it within a second on the server's clock", run: func(t *testing.T, rig *testserver.AnswersRig, write testserver.AnswersWrite, golden map[string][]byte) {
			request := write.Prepare(t, rig, "s-connected", answersBody(t, write))
			release := rig.Listened.Hold(t)
			rig.AwaitWaiting(t, context.Background(), request)
			rig.Fake.Advance(time.Second)
			answer := testwait.Receive(t, "the request to answer at its bound", request.Answered)
			pending := rig.AttemptRead(t, request)
			if !bytes.Contains(pending, []byte(`"state": "pending"`)) {
				t.Fatalf("the attempt reads %s while the relay is held, want it pending", pending)
			}
			rig.RequireAnswered(t, write, request, answer, write.PendingAnswer(t, pending))
			release()
			testserver.AwaitAttemptSettled(t, rig.Database, request.Post, request.Target, request.Attempt)
		}},
		{name: "the notice is lost while the hub redials, and the relay settled it", run: func(t *testing.T, rig *testserver.AnswersRig, write testserver.AnswersWrite, golden map[string][]byte) {
			request := write.Prepare(t, rig, "s-connected", answersBody(t, write))
			release := rig.Listened.Hold(t)
			rig.AwaitWaiting(t, context.Background(), request)
			redial := rig.Notices.Drop(t)
			release()
			testserver.AwaitAttemptSettled(t, rig.Database, request.Post, request.Target, request.Attempt)
			select {
			case answer := <-request.Answered:
				t.Fatalf("the request answered %d %s while the hub had no connection and the server's clock stood before its bound", answer.Code, answer.Body.String())
			default:
			}
			redial()
			answer := testwait.Receive(t, "the request to answer at the hub's redial", request.Answered)
			rig.RequireAnswered(t, write, request, answer, write.Answer(t, golden, "s-connected", request.Attempt))
		}},
		{name: "the relay settled it before the wait began", run: func(t *testing.T, rig *testserver.AnswersRig, write testserver.AnswersWrite, golden map[string][]byte) {
			request := write.Prepare(t, rig, "s-connected", answersBody(t, write))
			committed := make(chan core.DeliveryWriteForTest, 1)
			resume := make(chan struct{})
			defer close(resume)
			(*api.ServerAfterDeliveryCommitForTest(rig.Served)) = func(ctx context.Context, write core.DeliveryWriteForTest) {
				committed <- write
				select {
				case <-resume:
				case <-ctx.Done():
				}
			}
			defer func() { (*api.ServerAfterDeliveryCommitForTest(rig.Served)) = nil }()
			rig.Send(t, context.Background(), request)
			rig.AwaitIntentOf(t, request)
			select {
			case <-committed:
			case answer := <-request.Answered:
				t.Fatalf("the request answered %d %s without running afterDeliveryCommit between its commit and its wait (dispatch://INFRA-7343's W5)",
					answer.Code, answer.Body.String())
			case <-testwait.Context(t).Done():
				t.Fatal("the request never reached afterDeliveryCommit")
			}
			testserver.RequireRelay(t, rig.Served)
			testserver.AwaitAttemptSettled(t, rig.Database, request.Post, request.Target, request.Attempt)
			resume <- struct{}{}
			answer := testwait.Receive(t, "the request to answer the attempt the relay settled before its wait", request.Answered)
			rig.RequireAnswered(t, write, request, answer, write.Answer(t, golden, "s-connected", request.Attempt))
		}},
		{name: "the client cuts its connection while the request waits", run: func(t *testing.T, rig *testserver.AnswersRig, write testserver.AnswersWrite, golden map[string][]byte) {
			request := write.Prepare(t, rig, "s-connected", answersBody(t, write))
			release := rig.Listened.Hold(t)
			ctx, cut := context.WithCancel(context.Background())
			defer cut()
			rig.AwaitWaiting(t, ctx, request)
			cut()
			testwait.Receive(t, "the request to end once its client went away", request.Answered)
			release()
			testserver.AwaitAttemptSettled(t, rig.Database, request.Post, request.Target, request.Attempt)
			if read, want := rig.AttemptRead(t, request), apitest.AnswersGoldenAttempt(t, golden[write.Golden["s-connected"]], request.Attempt, "s-connected"); !bytes.Equal(read, want) {
				t.Errorf("the attempt the relay settled after the client went away reads\n%s\nwant the base's\n%s", read, want)
			}
		}},
	}
}

func answersBody(t *testing.T, write testserver.AnswersWrite) string {
	return write.Name + ", " + t.Name()
}

func readAsBeforeEntries(t *testing.T) map[string][]byte {
	t.Helper()
	recorded, err := os.ReadFile(readAsBeforeGolden)
	if err != nil {
		t.Fatalf("read %s: %v", readAsBeforeGolden, err)
	}
	var held []json.RawMessage
	if err := json.Unmarshal(recorded, &held); err != nil {
		t.Fatalf("decode %s: %v", readAsBeforeGolden, err)
	}
	entries := make(map[string][]byte, len(held))
	for _, raw := range held {
		var named struct {
			Row string `json:"row"`
		}
		if err := json.Unmarshal(raw, &named); err != nil {
			t.Fatalf("decode an entry of %s: %v", readAsBeforeGolden, err)
		}
		entries[named.Row] = raw
	}
	return entries
}
