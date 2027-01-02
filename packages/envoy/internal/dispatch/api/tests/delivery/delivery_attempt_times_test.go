//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestASendThatIsNeverTriedKeepsNoFirstTry(t *testing.T) {
	t.Parallel()
	steer := []string{"steer"}
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		"s-takes":  {Title: "takes", Capabilities: steer},
		"s-outage": {Title: "outage", Capabilities: steer, Answer: apitest.ReadAsBeforeOutage},
	}, nil)
	rig := testserver.NewIntentRig(t, "NVR", listener, nil, testserver.TestServerOptions{})
	relay := api.ServerBackgroundForTest(rig.Served).RelayIntent
	ctx := t.Context()

	intentOf := func(t *testing.T, post string) model.DeliveryIntent {
		t.Helper()
		intents := testserver.IntentsOf(t, rig.Database, post)
		if len(intents) != 1 {
			t.Fatalf("post %s holds the intents %+v, want one", post, intents)
		}
		return intents[0]
	}
	exec := func(t *testing.T, statement string, args ...any) {
		t.Helper()
		if _, err := rig.Database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	age := func(t *testing.T, by time.Duration, posts ...string) {
		t.Helper()
		exec(t, `
			update delivery_intents
			set created_at = created_at - make_interval(secs => $2), next_attempt_at = null
			where post_id = any($1::uuid[])
		`, posts, by.Seconds())
	}
	settle := func(t *testing.T, intent model.DeliveryIntent, state string) model.DeliveryIntent {
		t.Helper()
		outcome, err := relay(ctx, intent, nil, model.Fence{})
		if err != nil || !outcome.Settled {
			t.Fatalf("relay the intent %+v: %+v, %v; want it settled", intent, outcome, err)
		}
		settled := intentOf(t, intent.PostID)
		if settled.State != state || settled.SettledAt == nil {
			t.Fatalf("the relayed intent reads %+v, want it %s with the time it stopped", settled, state)
		}
		return settled
	}
	requireNeverTried := func(t *testing.T, intent model.DeliveryIntent, body string) {
		t.Helper()
		if sends := rig.Listened.SendsOf(body); len(sends) != 0 {
			t.Fatalf("the listener took %v, want no send", sends)
		}
		if intent.FirstTriedAt != nil {
			t.Errorf("the intent keeps the first try %v, want none: the listener took no send of it", intent.FirstTriedAt)
		}
	}

	for _, kind := range []struct {
<<<<<<< HEAD
		name, table, attempts, postColumn string
		write                             func(t *testing.T, body, session string) string
	}{
		{"a comment", "comments", "comment_deliveries", "comment_id", func(t *testing.T, body, session string) string {
			id, _ := rig.Mention(t, body, "session:"+session)
			return id
		}},
		{"a message", "messages", "message_deliveries", "message_id", func(t *testing.T, body, session string) string {
			return rig.issueMessage(t, body, "session:"+session)
=======
		name  string
		write func(t *testing.T, body, session string) string
	}{
		{"a comment", func(t *testing.T, body, session string) string {
			id, _ := rig.Mention(t, body, "session:"+session)
			return id
		}},
		{"a message", func(t *testing.T, body, session string) string {
			return rig.IssueMessage(t, body, "session:"+session)
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
		}},
	} {
		t.Run(kind.name+" from a routine requester whose limit is over at the relay's first look", func(t *testing.T) {
			post := kind.write(t, t.Name(), "s-takes")
			exec(t, `update `+kind.attempts+` set requested_by = '{"kind":"system","id":"dispatch"}' where `+kind.postColumn+` = $1`, post)
			age(t, 25*time.Hour, post)
			intent := intentOf(t, post)
			requireNeverTried(t, settle(t, intent, model.IntentFailed), t.Name())
		})
		t.Run(kind.name+" whose first deliberate send comes after its commit-age bound", func(t *testing.T) {
			post := kind.write(t, t.Name(), "s-takes")
			age(t, 25*time.Hour, post)
			intent := intentOf(t, post)
			requireNeverTried(t, intent, t.Name())
			settled := settle(t, intent, model.IntentSent)
			if sends := rig.listened.sendsOf(t.Name()); len(sends) != 1 || settled.FirstTriedAt == nil {
				t.Fatalf("the aged deliberate first send has sends %v and first try %v, want one send and its stamp",
					sends, settled.FirstTriedAt)
			}
		})
		t.Run(kind.name+" whose first deliberate send would come after the duplicate window", func(t *testing.T) {
			post := kind.write(t, t.Name(), "s-takes")
			age(t, 72*time.Hour, post)
			settled := settle(t, intentOf(t, post), model.IntentFailed)
			requireNeverTried(t, settled, t.Name())
			if got := core.DerefForTest(settled.LastError); !strings.Contains(got, "within 72 hours of its write") {
				t.Errorf("the expired intent reports %q, want its 72-hour bound", got)
			}
		})
		t.Run(kind.name+" whose post is deleted before its send", func(t *testing.T) {
			post := kind.write(t, t.Name(), "s-takes")
			exec(t, `update comments set deleted_at = now(), deleted_by = author where id = $1`, post)
			requireNeverTried(t, settle(t, intentOf(t, post), model.IntentRefused), t.Name())
		})
		t.Run(kind.name+" from a routine requester that waits behind a retry past its first day", func(t *testing.T) {
			first, second := t.Name()+", first", t.Name()+", second"
			retried, waiting := kind.write(t, first, "s-outage"), kind.write(t, second, "s-outage")
			exec(t, `update `+kind.attempts+` set requested_by = '{"kind":"system","id":"dispatch"}' where `+kind.postColumn+` = any($1::uuid[])`, []string{retried, waiting})
			turn := model.NewSendTurn(nil)
			outcome, err := relay(ctx, intentOf(t, retried), turn, model.Fence{})
			if err != nil || !outcome.Retry {
				t.Fatalf("relay the first post: %+v, %v; want its failed send to be tried again", outcome, err)
			}
			turn.Release(false)
			if outcome, err := relay(ctx, intentOf(t, waiting), model.NewSendTurn(turn), model.Fence{}); !errors.Is(err, model.ErrSendTurnStopped) {
				t.Fatalf("relay the second post behind the stopped turn: %+v, %v; want %v", outcome, err, model.ErrSendTurnStopped)
			}
			tried := intentOf(t, retried).FirstTriedAt
			if tried == nil {
				t.Fatal("the first post's intent has no first try, and the listener took its send")
			}
			age(t, 25*time.Hour, retried, waiting)
			prior := intentOf(t, retried)
			if settled := settle(t, prior, model.IntentFailed); settled.FirstTriedAt == nil || !settled.FirstTriedAt.Equal(*tried) {
				t.Errorf("the first post's intent stopped with the first try %v, want %v", settled.FirstTriedAt, tried)
			}
			untried := intentOf(t, waiting)
			requireNeverTried(t, untried, second)
			requireNeverTried(t, settle(t, untried, model.IntentFailed), second)
		})
		t.Run(kind.name+" that is sent", func(t *testing.T) {
			settled := settle(t, intentOf(t, kind.write(t, t.Name(), "s-takes")), model.IntentSent)
			if sends := rig.Listened.SendsOf(t.Name()); len(sends) != 1 {
				t.Fatalf("the listener took %v, want one send", sends)
			}
			if settled.FirstTriedAt == nil || settled.FirstTriedAt.After(*settled.SettledAt) {
				t.Errorf("the sent intent has the first try %v and stopped at %v, want a first try before the stop",
					settled.FirstTriedAt, settled.SettledAt)
			}
		})
	}
}

func TestAFirstTryThatCannotBeWrittenMakesNoSend(t *testing.T) {
	t.Parallel()
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		"s-takes": {Title: "takes", Capabilities: []string{"steer"}},
	}, nil)
	rig := testserver.NewIntentRig(t, "UNW", listener, nil, testserver.TestServerOptions{})
	for _, statement := range []string{
		`create function refuse_first_try() returns trigger language plpgsql as $$ begin raise exception 'no first try'; end $$`,
		`create trigger refuse_first_try before update of first_tried_at on delivery_intents
			for each row execute function refuse_first_try()`,
	} {
		if _, err := rig.Database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("have the database refuse a first try: %v", err)
		}
	}
	comment, _ := rig.Mention(t, t.Name(), "session:s-takes")
	intent := testserver.IntentsOf(t, rig.Database, comment)[0]
	if outcome, err := api.ServerBackgroundForTest(rig.Served).RelayIntent(t.Context(), intent, nil, model.Fence{}); err == nil {
		t.Fatalf("the relay answered %+v with its first try refused, want the database's error", outcome)
	}
	if sends := rig.Listened.SendsOf(t.Name()); len(sends) != 0 {
		t.Errorf("the listener took %v, want no send without a first try", sends)
	}
	attempts := testserver.WaitForCommentDeliveries(t, rig.Database, comment, "the attempt", func([]model.CommentDelivery) bool { return true })
	if held := testserver.IntentsOf(t, rig.Database, comment)[0]; held.State != model.IntentPending || attempts[0].SessionID != nil {
		t.Errorf("the intent reads %+v and its attempt %+v, want it pending and pinned to no session", held, attempts[0])
	}
}

func TestALookUpThatFailsIsAFirstTry(t *testing.T) {
	t.Parallel()
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{"s-unread": {Registry: apitest.ReadAsBeforeUnreadable}}, nil)
	rig := testserver.NewIntentRig(t, "LKP", listener, nil, testserver.TestServerOptions{})
	relay := func(t *testing.T, post string) (model.IntentOutcome, model.DeliveryIntent) {
		t.Helper()
		outcome, err := api.ServerBackgroundForTest(rig.Served).RelayIntent(t.Context(), testserver.IntentsOf(t, rig.Database, post)[0], nil, model.Fence{})
		if err != nil {
			t.Fatalf("relay the intent: %v", err)
		}
		return outcome, testserver.IntentsOf(t, rig.Database, post)[0]
	}
	mention, _ := rig.Mention(t, "a mention of s-unread", "session:s-unread")
	for name, post := range map[string]string{
		"a comment": mention, "a message": rig.IssueMessage(t, "a message to s-unread", "session:s-unread"),
	} {
		t.Run(name, func(t *testing.T) {
			outcome, tried := relay(t, post)
			if !outcome.Retry || !outcome.Unsent || tried.FirstTriedAt == nil || tried.AttemptCount != 1 {
				t.Fatalf("the first try answered %+v and left %+v, want it tried again, with its first try, one retry and no send made", outcome, tried)
			}
			if _, err := rig.Database.Pool.Exec(t.Context(), `
				update delivery_intents set next_attempt_at = null, created_at = created_at - make_interval(secs => $2),
				    first_tried_at = first_tried_at - make_interval(secs => $2)
				where post_id = $1
			`, post, (model.IntentMaxRetryAge + time.Minute).Seconds()); err != nil {
				t.Fatalf("let the first day pass: %v", err)
			}
			if outcome, ended := relay(t, post); !outcome.Settled || !outcome.Unsent || ended.State != model.IntentFailed || ended.AttemptCount != tried.AttemptCount {
				t.Errorf("after its first day the relay answered %+v and left %+v, want it failed with no further try and no send made", outcome, ended)
			}
		})
	}
	for _, request := range rig.Listened.SendsOf("a mention of s-unread") {
		t.Errorf("the listener took %v, want no send", request)
	}
}

func TestAFirstTryThatOutlastsTheFirstDayIsTheLast(t *testing.T) {
	t.Parallel()
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		"s-outage": {Title: "outage", Capabilities: []string{"steer"}, Answer: apitest.ReadAsBeforeOutage},
	}, nil)
	fake := apitest.NewFixedStartFake()
	rig := testserver.NewIntentRig(t, "DAY", listener, nil, testserver.TestServerOptions{Clock: fake})
	mention, _ := rig.Mention(t, "a mention of s-outage", "session:s-outage")
	for _, post := range []string{mention, rig.IssueMessage(t, "a message to s-outage", "session:s-outage")} {
		intent := testserver.IntentsOf(t, rig.Database, post)[0]
		body := "a mention of s-outage"
		if intent.PostKind == model.IntentPostMessage {
			body = "a message to s-outage"
		}
		fake.Set(intent.DayEnd().Add(-time.Minute))
		release := listener.Stall(t, body, 1)
		type result struct {
			outcome model.IntentOutcome
			err     error
		}
		answered := make(chan result, 1)
		go func() {
			outcome, err := api.ServerBackgroundForTest(rig.Served).RelayIntent(t.Context(), intent, nil, model.Fence{})
			answered <- result{outcome, err}
		}()
		rig.Listened.AwaitSendOf(t, body)
		fake.Set(intent.DayEnd().Add(time.Minute))
		release()
		got := testwait.Receive(t, "the send that crossed the first day's end to answer", answered)
		if got.err != nil || !got.outcome.Settled || got.outcome.State != model.IntentFailed {
			t.Errorf("the relay of the %s that failed past its first day answered %+v, %v; want it failed for good", intent.PostKind, got.outcome, got.err)
		}
		stored := testserver.IntentsOf(t, rig.Database, post)[0]
		if stored.FirstTriedAt == nil || stored.State != model.IntentFailed {
			t.Errorf("the attempted post left %+v, want its failed send and first try kept", stored)
		}
		if sends := rig.Listened.SendsOf(body); len(sends) != 1 {
			t.Errorf("the listener took %v, want the one send that crossed the first day's end", sends)
		}
	}
}

func TestAFirstTryThatWaitsPastItsWindowMakesNoSend(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{model.IntentPostComment, model.IntentPostMessage} {
		for _, row := range []struct {
			name, session string
			start, end    time.Duration
			connectedOnly bool
			hours         int
		}{
			{"a live session at the first day's end", "s-takes", 23 * time.Hour, 25 * time.Hour, false, 0},
			{"an unknown session at the first day's end", "s-gone", 23 * time.Hour, 25 * time.Hour, false, 0},
			{"a live session at the third day's end", "s-takes", 71 * time.Hour, 73 * time.Hour, false, 72},
			{"only a running session at the first day's end", "s-takes", 23 * time.Hour, 25 * time.Hour, true, 24},
		} {
			if row.connectedOnly && kind != model.IntentPostMessage {
				continue
			}
			t.Run(kind+", "+row.name, func(t *testing.T) {
				t.Parallel()
				listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
					"s-takes": {Title: "takes", Capabilities: []string{"steer"}},
				}, nil)
				fake, stamp, queued := apitest.NewFixedStartFake(), storetest.NewStatementGate(), conversations.NewAgentPublishRecorder()
				options := testserver.TestServerOptions{Clock: fake, Tracer: stamp}
				options.AgentPublisher = queued
				rig := testserver.NewIntentRig(t, "WAIT", listener, nil, options)
				var post string
				if kind == model.IntentPostComment {
					post, _ = rig.Mention(t, t.Name(), "session:"+row.session)
				} else {
					post = rig.IssueMessage(t, t.Name(), "session:"+row.session)
					if row.connectedOnly {
						if _, err := rig.Database.Pool.Exec(t.Context(),
							`update comment_deliveries set connected_only = $2 where comment_id = $1`,
							post, model.ConnectedOnlyColumn(true)); err != nil {
							t.Fatalf("make the message only for a running session: %v", err)
						}
					}
				}
				intent := testserver.IntentOfPost(t, rig.Database, post)
				before := attemptOfPost(t, rig.Database, listenerwire.DispatchPost{Kind: kind, ID: post}, 1)
				if intent.EventID == nil {
					t.Fatal("the post has no event to publish before its relay")
				}
				if _, err := rig.Database.Pool.Exec(t.Context(),
					`update event_delivery_state set published_at = now() where id = $1`, *intent.EventID); err != nil {
					t.Fatalf("publish the event before relaying its intent: %v", err)
				}
				fake.Set(intent.CreatedAt.Add(row.start))
				var stamped bool
				stamp.Arm(stampsAFirstTry, func(context.Context, *pgx.Conn) {
					stamped = true
					fake.Set(intent.CreatedAt.Add(row.end))
				})
				var answered int
				outcome, err := api.ServerBackgroundForTest(rig.Served).RelayIntent(t.Context(), intent, nil, model.Fence{
					FenceHooks: model.FenceHooks{OnAnswered: func() { answered++ }},
				})
				if !stamped {
					t.Fatal("the relay did not reach the first-try write")
				}
				if sends := rig.Listened.SendsOf(t.Name()); len(sends) != 0 {
					t.Errorf("the listener took %v after the original send limit, want no send", sends)
				}
				if envelopes := queued.Published(); len(envelopes) != 0 {
					t.Errorf("the queue took %+v after the original send limit, want nothing", envelopes)
				}
				if !outcome.Unsent {
					t.Errorf("the relay answered %+v (%v), want it to say that it made no send", outcome, err)
				}
				stored := testserver.IntentOfPost(t, rig.Database, post)
				if stored.FirstTriedAt != nil || stored.AttemptCount != 0 || stored.NextAttemptAt != nil || answered != 0 {
					t.Errorf("the unsent post left %+v with %d answered tries, want no first try or retry counted", stored, answered)
				}
				if row.hours == 0 {
					if err != nil || !outcome.Retry || !outcome.SendWindowPassed || outcome.AwaitsRoleService || outcome.Settled || outcome.Error == "" ||
						stored.State != model.IntentPending || stored.LastError != nil {
						t.Errorf("the never-tried post answered %+v (%v), storing %+v, want it pending in its 72-hour window", outcome, err, stored)
					}
				} else {
					want := fmt.Sprintf("not sent: the relay could not send it within %d hours of its write", row.hours)
					if err != nil || !outcome.Settled || outcome.State != model.IntentFailed ||
						stored.State != model.IntentFailed || core.DerefForTest(stored.LastError) != want {
						t.Errorf("the unsent post answered %+v (%v), storing %+v, want it failed with %q", outcome, err, stored, want)
					}
				}
				attempt := attemptOfPost(t, rig.Database, listenerwire.DispatchPost{Kind: kind, ID: post}, 1)
				if row.hours == 0 && attempt != before {
					t.Errorf("the unsent attempt is %+v, want its earlier resolution %+v", attempt, before)
				}
			})
		}
	}
}

func TestAListenerIdentityThatOutlastsTheRelayLimitLeavesNoTry(t *testing.T) {
	// Not parallel: t.Setenv selects the metadata server for Dispatch's identity.
	for _, kind := range []string{model.IntentPostComment, model.IntentPostMessage} {
		t.Run(kind, func(t *testing.T) {
			listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
				"s-takes": {Title: "takes", Capabilities: []string{"steer"}},
			}, nil)
			fake, stamp := apitest.NewFixedStartFake(), storetest.NewStatementGate()
			rig := testserver.NewIntentRig(t, "LTK", listener, nil, testserver.TestServerOptions{Clock: fake, Tracer: stamp})
			if api.ServerDepsForTest(rig.Served).RoleSender != nil {
				t.Fatal("the listener regression requires no role sender")
			}
			var post string
			if kind == model.IntentPostComment {
				post, _ = rig.Mention(t, t.Name(), "session:s-takes")
			} else {
				post = rig.IssueMessage(t, t.Name(), "session:s-takes")
			}
			intent := testserver.IntentOfPost(t, rig.Database, post)
			before := attemptOfPost(t, rig.Database, listenerwire.DispatchPost{Kind: kind, ID: post}, 1)
			if intent.EventID == nil {
				t.Fatal("the post has no event to publish before its relay")
			}
			if _, err := rig.Database.Pool.Exec(t.Context(),
				`update event_delivery_state set published_at = now() where id = $1`, *intent.EventID); err != nil {
				t.Fatalf("publish the post's event: %v", err)
			}
			fake.Set(intent.DayEnd().Add(-time.Millisecond))
			started, release := make(chan struct{}, 1), make(chan struct{})
			open := sync.OnceFunc(func() { close(release) })
			token := "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(
				[]byte(fmt.Sprintf(`{"exp":%d}`, time.Now().Add(time.Hour).Unix()))) + ".signature"
			metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				started <- struct{}{}
				<-release
				w.Header().Set("Metadata-Flavor", "Google")
				_, _ = w.Write([]byte(token))
			}))
			defer metadata.Close()
			defer open()
			t.Setenv(googleidentity.MetadataHostVar, strings.TrimPrefix(metadata.URL, "http://"))
			mark, stamped := 0, false
			stamp.Arm(stampsAFirstTry, func(context.Context, *pgx.Conn) {
				stamped = true
				mark = rig.Listened.Mark()
				dispatchenvoy.WithGoogleIdentity("envoy-listener")(api.ServerDepsForTest(rig.Served).Envoy.(*dispatchenvoy.Client))
			})
			type result struct {
				outcome model.IntentOutcome
				err     error
			}
			answered := make(chan result, 1)
			answers := 0
			go func() {
				outcome, err := api.ServerBackgroundForTest(rig.Served).RelayIntent(t.Context(), intent, nil, model.Fence{
					FenceHooks: model.FenceHooks{OnAnswered: func() { answers++ }},
				})
				answered <- result{outcome, err}
			}()
			testwait.Receive(t, "the listener identity token to be requested after the first-try write", started)
			if !stamped {
				t.Fatal("the relay requested identity before its first-try write")
			}
			fake.Set(intent.CreatedAt.Add(25 * time.Hour))
			passed := time.Now().Add(time.Millisecond)
			testwait.Eventually(t, "the process clock to pass the relay's send limit", func() bool {
				return !time.Now().Before(passed)
			})
			open()
			got := testwait.Receive(t, "the relay to leave the late-identity request unsent", answered)
			if requests := rig.Listened.Since(mark); len(requests) != 0 {
				t.Errorf("the listener received %v after identity passed the relay limit, want no requests", requests)
			}
			if !got.outcome.Unsent {
				t.Errorf("the relay answered %+v (%v), want it to say that it made no send", got.outcome, got.err)
			}
			stored := testserver.IntentOfPost(t, rig.Database, post)
			if got.err != nil || !got.outcome.Retry || !got.outcome.SendWindowPassed || got.outcome.AwaitsRoleService || got.outcome.Settled ||
				stored.State != model.IntentPending || stored.LastError != nil {
				t.Errorf("the unsent post answered %+v (%v), storing %+v; want it pending in its 72-hour window",
					got.outcome, got.err, stored)
			}
			if stored.FirstTriedAt != nil || stored.AttemptCount != 0 || stored.NextAttemptAt != nil || answers != 0 {
				t.Errorf("the unsent post left %+v and %d answered tries; want no first try or retry accounting", stored, answers)
			}
			if attempt := attemptOfPost(t, rig.Database, listenerwire.DispatchPost{Kind: kind, ID: post}, 1); attempt != before {
				t.Errorf("the unsent attempt is %+v, want its earlier resolution %+v", attempt, before)
			}
		})
	}
}

// Before each send, the first and every later one, the relay asks whether the attempt is still its own.
// What proves it is the publisher's hold: that publisher renews the claims of a try that waits, and the
// try goes out once all the same. A try whose attempt the release before this one has tried since, or
// whose publisher lost the hold, sends nothing and counts nothing. It puts back the session it recorded
// while the hold stands, and leaves everything to the next publisher where it does not.
func TestARelayAsksBeforeEachSendWhetherTheAttemptIsStillItsOwn(t *testing.T) {
	t.Parallel()
	const holder, next = "00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002"
	const tries = `update delivery_intents set first_tried_at = now() where post_id = $1`
	const renews = `
		with renewed as (update comment_deliveries set claimed_at = clock_timestamp() where comment_id = $1 returning claimed_at)
		update delivery_intents set claimed_at = (select claimed_at from renewed) where post_id = $1`
	const takesTheHold = `
		update duty_holds set holder = '` + next + `' where name = 'dispatch-outbox' and exists (select 1 from comments where id = $1)`
	errLost := errors.New("another process took the publisher's hold")
	for _, row := range []struct {
		name      string
		meanwhile []string
		tried     bool
		sent      bool
		undone    bool
		err       error
	}{
		{name: "its own publisher renews the claims before the first send", meanwhile: []string{renews}, sent: true},
		{name: "its own publisher renews the claims before a later send", meanwhile: []string{renews}, tried: true, sent: true},
		{name: "the release before this one tries it first", meanwhile: []string{tries}, undone: true},
		{name: "the release before this one tries it first, after a renewal", meanwhile: []string{renews, tries}, undone: true},
		{name: "another publisher takes over before the first send", meanwhile: []string{takesTheHold, renews}, err: errLost},
		{name: "another publisher takes over before a later send", meanwhile: []string{takesTheHold, renews}, tried: true, err: errLost},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
				"s-takes": {Title: "takes", Capabilities: []string{"steer"}},
			}, nil)
			clockRead := storetest.NewStatementGate()
			rig := testserver.NewIntentRig(t, "TKN", listener, nil, testserver.TestServerOptions{Tracer: clockRead})
			message := rig.IssueMessage(t, "a message to s-takes", "session:s-takes")
			if row.tried {
				apitest.SeedExec(t, rig.Database, "record this release's earlier try", `
					update delivery_intents set first_tried_at = created_at, comment_relay_first_tried_at = created_at where post_id = $1`, message)
			}
			apitest.SeedExec(t, rig.Database, "take the publisher's hold", `
				insert into duty_holds (name, holder, expires_at) values ('dispatch-outbox', $1, now() + interval '1 hour')`, holder)
			fence := model.Fence{Hold: func(ctx context.Context, tx pgx.Tx) error {
				var mine bool
				if err := tx.QueryRow(ctx, `
					select holder = $1::uuid and expires_at > now() from duty_holds where name = 'dispatch-outbox' for share
				`, holder).Scan(&mine); err != nil {
					return err
				}
				if !mine {
					return errLost
				}
				return nil
			}}
			type stored struct {
				Claimed, Tried, TriedHere *time.Time
				Session                   *string
				Count                     int
				State                     string
			}
			read := func() stored {
				t.Helper()
				var held stored
				if err := rig.Database.Pool.QueryRow(t.Context(), `
					select a.claimed_at, d.first_tried_at, d.comment_relay_first_tried_at, a.session_id, d.attempt_count, d.state
					from delivery_intents d join comment_deliveries a on a.comment_id = d.post_id
					where d.post_id = $1`, message).Scan(&held.Claimed, &held.Tried, &held.TriedHere, &held.Session, &held.Count, &held.State); err != nil {
					t.Fatalf("read the attempt: %v", err)
				}
				return held
			}
			var before *stored
			clockRead.Arm(readsTheSendClock, func(context.Context, *pgx.Conn) {
				for _, statement := range row.meanwhile {
					apitest.SeedExec(t, rig.Database, "change the attempt while the relay waits", statement, message)
				}
				before = new(read())
			})
			outcome, err := api.ServerBackgroundForTest(rig.Served).RelayIntent(t.Context(), testserver.IntentsOf(t, rig.Database, message)[0], nil, fence)
			if before == nil {
				t.Fatal("the relay did not ask before its send whether the attempt is still its own")
			}
			sends := rig.Listened.SendsOf("a message to s-takes")
			if row.sent {
				if err != nil || outcome.State != model.IntentSent || len(sends) != 1 {
					t.Errorf("the relay answered %+v, %v after the sends %v; want the message sent once", outcome, err, sends)
				}
				return
			}
			if !errors.Is(err, row.err) || row.err == nil && err != nil || outcome != (model.IntentOutcome{Unsent: err == nil}) || len(sends) != 0 {
				t.Errorf("the relay answered %+v, %v after the sends %v; want no send, nothing counted and the error %v", outcome, err, sends, row.err)
			}
			want := *before
			if row.undone {
				want.Session = nil
			}
			if left := read(); !reflect.DeepEqual(left, want) {
				t.Errorf("the relay left %+v, want %+v", left, want)
			}
		})
	}
}

func stampsAFirstTry(data pgx.TraceQueryStartData) bool {
	return strings.Contains(data.SQL, "comment_relay_first_tried_at = coalesce(")
}

func readsTheSendClock(data pgx.TraceQueryStartData) bool { return data.SQL == "select now()" }

const attemptTimesLeftOut = "first try left out, stop left out"

func attemptTimes(t *testing.T, delivery map[string]any) string {
	t.Helper()
	written := func(member string) string {
		value, held := delivery[member]
		if !held {
			return "left out"
		}
		at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(value))
		if err != nil {
			t.Fatalf("the attempt %v holds no time in %s: %v", delivery, member, err)
		}
		return at.UTC().Format(time.RFC3339Nano)
	}
	return "first try " + written("first_tried_at") + ", stop " + written("stopped_at")
}

func intentTimes(t *testing.T, database *store.Store, post, target string, attempt int) string {
	t.Helper()
	for _, intent := range testserver.IntentsOf(t, database, post) {
		if intent.Target != target || intent.Attempt != attempt {
			continue
		}
		if intent.FirstTriedAt == nil || intent.SettledAt == nil {
			t.Fatalf("the intent %+v has no first try or no stop", intent)
		}
		return "first try " + intent.FirstTriedAt.UTC().Format(time.RFC3339Nano) +
			", stop " + intent.SettledAt.UTC().Format(time.RFC3339Nano)
	}
	t.Fatalf("post %s has no intent of attempt %d to %s", post, attempt, target)
	return ""
}

func TestAFailedAttemptServesItsTwoTimes(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAnswersRig(t)
	world := &testserver.AsOfThreadWorld{Handler: rig.Handler, Served: rig.Served, Issue: rig.Issue}
	const refuses, takes = "session:s-refuses", "session:s-connected"
	exec := func(t *testing.T, statement string, args ...any) {
		t.Helper()
		if _, err := rig.Database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	requireTimes := func(t *testing.T, what string, doc any, post, target string, attempt int, want string) {
		t.Helper()
		held := apitest.PostsByID(doc)[post]
		if len(held) == 0 {
			t.Fatalf("%s holds no post %s: %v", what, post, doc)
		}
		deliveries, _ := held[0].Object["deliveries"].([]any)
		for _, value := range deliveries {
			delivery, _ := value.(map[string]any)
			if fmt.Sprint(delivery["attempt"]) != strconv.Itoa(attempt) || delivery["target"] != nil && delivery["target"] != target {
				continue
			}
			if got := attemptTimes(t, delivery); got != want {
				t.Errorf("%s: attempt %d to %s reads %q, want %q", what, attempt, target, got, want)
			}
			return
		}
		t.Fatalf("%s holds no attempt %d to %s of post %s: %v", what, attempt, target, post, deliveries)
	}

	asked := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/asks", map[string]any{
		"question": "Which session takes this?", "asked_of": "alice", "actor": apitest.SessionActor(),
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, asked).ID
	comment := apitest.CreateThreadComment(t, rig.Handler, rig.Issue, map[string]any{
		"body": "A reply that mentions two sessions.", "ask_id": ask,
		"mentions": []map[string]any{{"target": refuses}, {"target": takes}},
	}, "alice").ID
	broadcast := apitest.PostBroadcast(t, rig.Handler, map[string]any{
		"body": "A broadcast that one session refuses.", "delivery": "steer", "session_ids": []string{"s-refuses", "s-connected"},
	}, "alice")
	if broadcast.Code != http.StatusCreated {
		t.Fatalf("broadcast: status=%d body=%s", broadcast.Code, broadcast.Body.String())
	}
	sent := apitest.DecodeBody[apitest.BroadcastResponse](t, broadcast)
	refusedCopy, takenCopy := sent.Recipients[0].Message.ID, sent.Recipients[1].Message.ID
	testserver.AwaitIntentsSettled(t, rig.Database, comment, refusedCopy, takenCopy)
	created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/messages",
		map[string]any{"body": "A message that its session refuses.", "target": refuses, "delivery": "steer"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("message: status=%d body=%s", created.Code, created.Body.String())
	}
	refusedMessage := apitest.DecodeBody[model.Message](t, created).ID
	takenMessage := rig.IssueMessage(t, "A message that its session takes.", takes)

	posts := []struct {
		name, refused, taken, retry string
		retried                     map[string]any
		reads                       []string
	}{
		{
			name: "a mention", refused: comment, taken: comment, retry: "/api/v1/comments/" + comment + "/deliveries",
			retried: map[string]any{"delivery": "steer", "target": refuses},
			reads: []string{
				"/api/v1/comments/" + comment, "/api/v2/comments/" + comment,
				"/api/v1/issues/" + rig.Issue + "/comments", "/api/v2/issues/" + rig.Issue + "/comments?limit=200",
				"/api/v1/asks/" + ask, "/api/v2/asks/" + ask + "?include=thread",
				"/api/v1/issues/" + rig.Issue + "/asks?thread=1", "/api/v2/issues/" + rig.Issue + "/asks?include=thread",
				"/api/v2/asks?state=open&include=thread", "/api/v1/inbox?assignee=me", "/api/v2/me/inbox",
			},
		},
		{
			name: "a message", refused: refusedMessage, taken: takenMessage, retry: "/api/v1/messages/" + refusedMessage + "/deliveries",
			retried: map[string]any{"delivery": "steer"},
			reads:   []string{"/api/v1/issues/" + rig.Issue + "/messages", "/api/v2/issues/" + rig.Issue + "/messages?limit=200"},
		},
		{
			name: "a broadcast's copy", refused: refusedCopy, taken: takenCopy, retry: "/api/v1/messages/" + refusedCopy + "/deliveries",
			retried: map[string]any{"delivery": "steer"},
			reads:   []string{"/api/v2/broadcasts/" + sent.ID},
		},
	}

	doc, err := apitest.DecodeAsOfBody(created.Body.Bytes())
	if err != nil {
		t.Fatalf("decode the new message's answer: %v", err)
	}
	requireTimes(t, "the new message's answer", doc, refusedMessage, refuses, 1, intentTimes(t, rig.Database, refusedMessage, refuses, 1))

	for _, post := range posts {
		t.Run(post.name, func(t *testing.T) {
			for _, read := range post.reads {
				doc := world.ReadNow(t, read)
				requireTimes(t, "GET "+read, doc, post.refused, refuses, 1, intentTimes(t, rig.Database, post.refused, refuses, 1))
				requireTimes(t, "GET "+read, doc, post.taken, takes, 1, attemptTimesLeftOut)
			}
			if post.name != "a mention" {
				for _, version := range []string{"v1", "v2"} {
					read := "/api/" + version + "/messages/" + post.refused
					requireTimes(t, "GET "+read, world.ReadNow(t, read), post.refused, refuses, 1, intentTimes(t, rig.Database, post.refused, refuses, 1))
				}
			}
			answer := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, post.retry, post.retried, "alice")
			if answer.Code != http.StatusCreated {
				t.Fatalf("POST %s: status=%d body=%s", post.retry, answer.Code, answer.Body.String())
			}
			if got, want := attemptTimes(t, apitest.DecodeBody[map[string]any](t, answer)), intentTimes(t, rig.Database, post.refused, refuses, 2); got != want {
				t.Errorf("the Retry answers %q, want %q", got, want)
			}
		})
	}

	const commentAt, messageAt = "/api/v1/comments/", "/api/v1/messages/"
	t.Run("a direct message", func(t *testing.T) {
		const session, target = "s-of-the-message", "session:s-of-the-message"
		var message string
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			insert into messages (author, body, target) values ('{"kind": "user", "id": "alice"}', 'Can this ship?', $1) returning id::text
		`, target).Scan(&message); err != nil {
			t.Fatalf("write the message: %v", err)
		}
		exec(t, `
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, error)
			values ($1, 1, 'steer', $2, 'failed', 'the listener did not answer'), ($1, 2, 'steer', $2, 'failed', 'the listener did not answer')
		`, message, session)
		exec(t, `
			insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, state,
				created_at, first_tried_at, settled_at)
			select $2, $1, $3::text, attempt, $3::text, 'direct', 'steer', gen_random_uuid()::text, 'failed',
				now() - interval '9 days', now() - interval '8 days', now() - attempt * interval '1 day'
			from generate_series(1, 2) attempt
		`, message, model.IntentPostMessage, target)
		for _, read := range []string{messageAt + message, "/api/v2/messages/" + message, "/api/v1/agents/" + session + "/messages"} {
			doc := world.ReadNow(t, read)
			for attempt := 1; attempt <= 2; attempt++ {
				requireTimes(t, "GET "+read, doc, message, target, attempt, intentTimes(t, rig.Database, message, target, attempt))
			}
		}
	})
	refused := []string{comment, refusedMessage, refusedCopy}
	readsAtACut := map[string][]string{
		comment:        {commentAt + comment, "/api/v2/me/inbox"},
		refusedMessage: {messageAt + refusedMessage},
		refusedCopy:    {messageAt + refusedCopy},
	}
	t.Run("a read of a moment before the stop", func(t *testing.T) {
		world.Settle(t)
		before := apitest.DatabaseCut(t, rig.Database)
		apitest.AwaitDatabasePast(t, rig.Database, before.Time())
		exec(t, `
			update delivery_intents set settled_at = clock_timestamp()
			where post_id = any($1::uuid[]) and state = 'failed'
		`, refused)
		world.Settle(t)
		after := apitest.DatabaseCut(t, rig.Database)
		apitest.AwaitDatabasePast(t, rig.Database, after.Time())
		for post, reads := range readsAtACut {
			for _, read := range reads {
				doc, _ := world.ReadAt(t, read, before)
				requireTimes(t, "GET "+read+" before the stop", doc, post, refuses, 1, attemptTimesLeftOut)
				doc, _ = world.ReadAt(t, read, after)
				requireTimes(t, "GET "+read+" after the stop", doc, post, refuses, 1, intentTimes(t, rig.Database, post, refuses, 1))
			}
		}
	})
	t.Run("a first try that no send made", func(t *testing.T) {
		const stamped = `
			update delivery_intents set last_error = $2, attempt_count = $3 where post_id = $1 and attempt = 1 and state = 'failed'`
		exec(t, stamped, refusedMessage, fmt.Sprintf(conversations.IntentPastBoundFormatForTest, 72), 0)
		_, stop, _ := strings.Cut(intentTimes(t, rig.Database, refusedMessage, refuses, 1), ", stop ")
		requireTimes(t, "the message", world.ReadNow(t, messageAt+refusedMessage), refusedMessage, refuses, 1, "first try left out, stop "+stop)
		exec(t, stamped, comment, conversations.MentionSupersededTextForTest(model.Comment{IssueKey: &rig.Issue}, true), 1)
		requireTimes(t, "the comment, which an older build tried once before its Retry was taken", world.ReadNow(t, commentAt+comment), comment, refuses, 1,
			intentTimes(t, rig.Database, comment, refuses, 1))
	})
	t.Run("an attempt that failed after its send ended", func(t *testing.T) {
		exec(t, `update comment_deliveries set state = 'failed', error = 'side turn failed' where comment_id = $1 and target = $2`, comment, takes)
		exec(t, `update comment_deliveries set state = 'failed', error = 'side turn failed' where comment_id = $1`, takenMessage)
		requireTimes(t, "the comment", world.ReadNow(t, commentAt+comment), comment, takes, 1, attemptTimesLeftOut)
		requireTimes(t, "the message", world.ReadNow(t, messageAt+takenMessage), takenMessage, takes, 1, attemptTimesLeftOut)
	})
	t.Run("an attempt with no intent", func(t *testing.T) {
		exec(t, `delete from delivery_intents where post_id = any($1::uuid[])`, refused)
		requireTimes(t, "the comment", world.ReadNow(t, commentAt+comment), comment, refuses, 1, attemptTimesLeftOut)
		for _, message := range []string{refusedMessage, refusedCopy} {
			requireTimes(t, "the message", world.ReadNow(t, messageAt+message), message, refuses, 1, attemptTimesLeftOut)
		}
	})
}

func TestAnOvertakenMentionSaysWhetherItMayHaveBeenDelivered(t *testing.T) {
	t.Parallel()
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		"s-takes":  {Title: "takes", Capabilities: []string{"steer"}},
		"s-outage": {Title: "outage", Capabilities: []string{"steer"}, Answer: apitest.ReadAsBeforeOutage},
	}, nil)
	rig := testserver.NewIntentRig(t, "OVT", listener, nil, testserver.TestServerOptions{})
	exec := func(t *testing.T, statement string, args ...any) {
		t.Helper()
		if _, err := rig.Database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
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
		{name: "the relay ends one it tried", session: "s-outage", tried: true, reason: mayHave},
		{name: "the sweep ends one that was never tried", session: "s-takes", swept: true, reason: notSent},
		{name: "the sweep ends one that was tried", session: "s-outage", tried: true, swept: true, reason: mayHave},
		{name: "the sweep ends one that an older build left with no intent", session: "s-takes", swept: true, noIntent: true, reason: mayHave},
	} {
		t.Run(row.name, func(t *testing.T) {
			target := "session:" + row.session
			comment, _ := rig.Mention(t, t.Name(), target)
			relayFirst := func() model.IntentOutcome {
				t.Helper()
				outcome, err := api.ServerBackgroundForTest(rig.Served).RelayIntent(t.Context(), testserver.IntentsOf(t, rig.Database, comment)[0], nil, model.Fence{})
				if err != nil {
					t.Fatalf("relay attempt 1: %v", err)
				}
				return outcome
			}
			if row.tried {
				if outcome := relayFirst(); !outcome.Retry {
					t.Fatalf("the first try answered %+v, want it to be tried again", outcome)
				}
			}
			retried := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
				map[string]any{"delivery": "steer", "target": target}, "alice")
			if retried.Code != http.StatusCreated {
				t.Fatalf("retry the mention: status=%d body=%s", retried.Code, retried.Body.String())
			}
			exec(t, `update comment_deliveries set state = 'sent', envelope_id = 'envelope-later' where comment_id = $1 and attempt = 2`, comment)
			exec(t, `delete from delivery_intents where post_id = $1 and attempt = 2`, comment)
			if row.noIntent {
				exec(t, `delete from delivery_intents where post_id = $1`, comment)
			}
			if row.swept {
				exec(t, `update comment_deliveries set claimed_at = null where comment_id = $1 and attempt = 1`, comment)
				if err := api.ServerSettleSupersededMentionsForTest(rig.Served, t.Context()); err != nil {
					t.Fatalf("the sweep's superseded pass: %v", err)
				}
			} else if outcome := relayFirst(); !outcome.Settled {
				t.Fatalf("the overtaken attempt's relay answered %+v, want it settled", outcome)
			}

			read := apitest.DecodeBody[any](t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/comments/"+comment, nil, "alice"))
			deliveries, _ := apitest.PostsByID(read)[comment][0].Object["deliveries"].([]any)
			if len(deliveries) != 2 {
				t.Fatalf("the comment reads the attempts %v, want two", deliveries)
			}
			overtaken, _ := deliveries[0].(map[string]any)
			if overtaken["state"] != model.DeliveryStateFailed || overtaken["error"] != row.reason {
				t.Errorf("the overtaken attempt reads %v with the reason %q, want failed with %q", overtaken["state"], overtaken["error"], row.reason)
			}
			if times := attemptTimes(t, overtaken); !row.swept && strings.HasPrefix(times, "first try left out") == row.tried {
				t.Errorf("the overtaken attempt reads %q, want its first try only where it was tried", times)
			}
			var receipt string
			if err := rig.Database.Pool.QueryRow(t.Context(), `
				select payload->>'error' from events
				where type = 'comment.delivery' and payload->>'comment_id' = $1 and payload->>'attempt' = '1' and payload->>'state' = 'failed'
			`, comment).Scan(&receipt); err != nil || receipt != row.reason {
				t.Errorf("the receipt of the overtaken attempt says %q (%v), want %q", receipt, err, row.reason)
			}
		})
	}
}

func TestAStoredAnchorRefreshHoldsNoAttemptTimes(t *testing.T) {
	t.Parallel()
	documentService, handler, database, _ := testserver.BrowserDocumentServer(t)
	const words = "zarquonrefresh"
	issue := apitest.CreateInteractionIssue(t, handler, "RFR", "A refreshed anchor", "The "+words+" brown fox")
	apitest.WriteCraftedMark(t, database, documentService, issue.PrimaryArtifactID, apitest.BrowserSuggestion("m-refresh", "user:alice", "insert"), words+" ")
	suggestion := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body":       "Add this word.",
		"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-refresh"},
		"suggestion": map[string]string{"replace_with": words + " "},
		"mentions":   []map[string]any{{"target": "session:s-nowhere"}},
	}, "alice")
	for _, statement := range []string{
		`update comment_deliveries set state = 'failed', error = 'not sent' where comment_id = $1`,
		`update delivery_intents set state = 'failed', first_tried_at = created_at, settled_at = now() where post_id = $1`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement, suggestion.ID); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	read := apitest.DecodeBody[any](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+suggestion.ID, nil, "alice"))
	deliveries, _ := apitest.PostsByID(read)[suggestion.ID][0].Object["deliveries"].([]any)
	if len(deliveries) != 1 {
		t.Fatalf("the comment reads the deliveries %v, want one", deliveries)
	}
	served, _ := deliveries[0].(map[string]any)
	if got, want := attemptTimes(t, served), intentTimes(t, database, suggestion.ID, "session:s-nowhere", 1); got != want {
		t.Fatalf("the comment's read serves %q, want %q", got, want)
	}
	apitest.WriteBrowserDocument(t, documentService, issue.PrimaryArtifactID, "The brown fox\n")
	before := apitest.LastEventID(t, database)
	if accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+suggestion.ID+"/accept", map[string]any{}, "alice"); accepted.Code != http.StatusConflict {
		t.Fatalf("accept a suggestion whose mark is gone: status=%d body=%s, want 409", accepted.Code, accepted.Body.String())
	}
	refreshed := 0
	for _, event := range apitest.StoredCommentEvents(t, database, suggestion.ID, before) {
		if event.EventType != "comment.anchor_refreshed" {
			continue
		}
		refreshed++
		var payload struct {
			Deliveries []map[string]any `json:"deliveries"`
		}
		if err := json.Unmarshal([]byte(event.Raw), &payload); err != nil || len(payload.Deliveries) != 1 {
			t.Fatalf("the stored refresh %s holds no one attempt (%v)", event.Raw, err)
		}
		if got := attemptTimes(t, payload.Deliveries[0]); got != attemptTimesLeftOut {
			t.Errorf("the stored refresh holds %q, want %q", got, attemptTimesLeftOut)
		}
	}
	if refreshed != 1 {
		t.Fatalf("the accept stored %d comment.anchor_refreshed events, want one", refreshed)
	}
}

func TestAnIntentThatEndsAfterItsAttemptMovesTheCommentListsValidator(t *testing.T) {
	t.Parallel()
	for name, unreadable := range map[string]bool{
		"the relay reads its attempt":                       false,
		"the relay cannot read its attempt, past its bound": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
				"s-takes": {Title: "takes", Capabilities: []string{"steer"}},
			}, nil)
			rig := testserver.NewIntentRig(t, "LATE", listener, nil, testserver.TestServerOptions{})
			comment, _ := rig.Mention(t, t.Name(), "session:s-takes")
			if _, err := rig.Database.Pool.Exec(t.Context(), `
				update comment_deliveries
				set state = 'failed', error = $2, claimed_at = null
				where comment_id = $1
			`, comment, conversations.UndeliverableMentionGoneForTest); err != nil {
				t.Fatalf("fail the attempt as the delivery sweep does: %v", err)
			}
			target := apitest.CommentListOf(rig.Issue)
			before := testserver.CommentListValidator(t, rig.Handler, target, "GET "+target+" with the attempt failed")
			setRequester := func(requester string) {
				t.Helper()
				for _, statement := range []string{
					`alter table comment_deliveries disable trigger user`,
					`update comment_deliveries set requested_by = '` + requester + `'`,
				} {
					if _, err := rig.Database.Pool.Exec(t.Context(), statement); err != nil {
						t.Fatalf("%s: %v", statement, err)
					}
				}
			}
			if unreadable {
				setRequester(`5`)
			}
			intent := testserver.IntentsOf(t, rig.Database, comment)[0]
			intent.PastBound = unreadable
			if _, err := api.ServerBackgroundForTest(rig.Served).RelayIntent(t.Context(), intent, nil, model.Fence{}); err != nil {
				t.Fatalf("end the intent of the failed attempt: %v", err)
			}
			if unreadable {
				setRequester(`{"kind": "user", "id": "alice"}`)
			}
			testserver.RequireMovedValidator(t, rig.Handler, target, before, "the intent of the failed attempt ended")

			doc, err := apitest.DecodeAsOfBody(testserver.CommentListBody(t, testserver.ListRead(t, rig.Handler, target, apitest.BrowserListRead), "GET "+target))
			if err != nil {
				t.Fatalf("decode the comment list: %v", err)
			}
			deliveries, _ := apitest.PostsByID(doc)[comment][0].Object["deliveries"].([]any)
			listed, _ := deliveries[0].(map[string]any)
			want := "first try left out, stop " + testserver.IntentsOf(t, rig.Database, comment)[0].SettledAt.UTC().Format(time.RFC3339Nano)
			if got := attemptTimes(t, listed); got != want {
				t.Errorf("the kept list reads %q, want %q", got, want)
			}
		})
	}
}
<<<<<<< HEAD

func TestALookUpThatFailsIsAFirstTry(t *testing.T) {
	t.Parallel()
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{"s-unread": {registry: readAsBeforeUnreadable}}, nil)
	rig := newIntentRig(t, "LKP", listener, nil, testserver.TestServerOptions{})
	relay := func(t *testing.T, post string) (model.IntentOutcome, model.DeliveryIntent) {
		t.Helper()
		outcome, err := api.ServerBackgroundForTest(rig.served).RelayIntent(t.Context(), testserver.IntentsOf(t, rig.database, post)[0], nil, model.Fence{})
		if err != nil {
			t.Fatalf("relay the intent: %v", err)
		}
		return outcome, testserver.IntentsOf(t, rig.database, post)[0]
	}
	mention, _ := rig.Mention(t, "a mention of s-unread", "session:s-unread")
	for name, post := range map[string]string{
		"a comment": mention, "a message": rig.issueMessage(t, "a message to s-unread", "session:s-unread"),
	} {
		t.Run(name, func(t *testing.T) {
			outcome, tried := relay(t, post)
			if !outcome.Retry || !outcome.Unsent || tried.FirstTriedAt == nil || tried.AttemptCount != 1 {
				t.Fatalf("the first try answered %+v and left %+v, want it tried again, with its first try, one retry and no send made", outcome, tried)
			}
			if _, err := rig.database.Pool.Exec(t.Context(), `
				update delivery_intents set next_attempt_at = null, created_at = created_at - make_interval(secs => $2),
				    first_tried_at = first_tried_at - make_interval(secs => $2)
				where post_id = $1
			`, post, (model.IntentMaxRetryAge + time.Minute).Seconds()); err != nil {
				t.Fatalf("let the first day pass: %v", err)
			}
			if outcome, ended := relay(t, post); !outcome.Settled || !outcome.Unsent || ended.State != model.IntentFailed || ended.AttemptCount != tried.AttemptCount {
				t.Errorf("after its first day the relay answered %+v and left %+v, want it failed with no further try and no send made", outcome, ended)
			}
		})
	}
	for _, request := range rig.listened.sendsOf("a mention of s-unread") {
		t.Errorf("the listener took %v, want no send", request)
	}
}

func TestAFirstTryThatOutlastsTheFirstDayIsTheLast(t *testing.T) {
	t.Parallel()
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-outage": {title: "outage", capabilities: []string{"steer"}, answer: readAsBeforeOutage},
	}, nil)
	fake := apitest.NewFixedStartFake()
	rig := newIntentRig(t, "DAY", listener, nil, testserver.TestServerOptions{Clock: fake})
	mention, _ := rig.Mention(t, "a mention of s-outage", "session:s-outage")
	for _, post := range []string{mention, rig.issueMessage(t, "a message to s-outage", "session:s-outage")} {
		intent := testserver.IntentsOf(t, rig.database, post)[0]
		body := "a mention of s-outage"
		if intent.PostKind == model.IntentPostMessage {
			body = "a message to s-outage"
		}
		fake.Set(intent.DayEnd().Add(-time.Minute))
		release := listener.Stall(t, body, 1)
		type result struct {
			outcome model.IntentOutcome
			err     error
		}
		answered := make(chan result, 1)
		go func() {
			outcome, err := api.ServerBackgroundForTest(rig.served).RelayIntent(t.Context(), intent, nil, model.Fence{})
			answered <- result{outcome, err}
		}()
		rig.listened.awaitSendOf(t, body)
		fake.Set(intent.DayEnd().Add(time.Minute))
		release()
		got := testwait.Receive(t, "the send that crossed the first day's end to answer", answered)
		if got.err != nil || !got.outcome.Settled || got.outcome.State != model.IntentFailed {
			t.Errorf("the relay of the %s that failed past its first day answered %+v, %v; want it failed for good", intent.PostKind, got.outcome, got.err)
		}
		stored := testserver.IntentsOf(t, rig.database, post)[0]
		if stored.FirstTriedAt == nil || stored.State != model.IntentFailed {
			t.Errorf("the attempted post left %+v, want its failed send and first try kept", stored)
		}
		if sends := rig.listened.sendsOf(body); len(sends) != 1 {
			t.Errorf("the listener took %v, want the one send that crossed the first day's end", sends)
		}
	}
}

func TestAFirstTryThatWaitsPastItsWindowMakesNoSend(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{model.IntentPostComment, model.IntentPostMessage} {
		for _, row := range []struct {
			name, session string
			start, end    time.Duration
			connectedOnly bool
			hours         int
		}{
			{"a live session at the first day's end", "s-takes", 23 * time.Hour, 25 * time.Hour, false, 0},
			{"an unknown session at the first day's end", "s-gone", 23 * time.Hour, 25 * time.Hour, false, 0},
			{"a live session at the third day's end", "s-takes", 71 * time.Hour, 73 * time.Hour, false, 72},
			{"only a running session at the first day's end", "s-takes", 23 * time.Hour, 25 * time.Hour, true, 24},
		} {
			if row.connectedOnly && kind != model.IntentPostMessage {
				continue
			}
			t.Run(kind+", "+row.name, func(t *testing.T) {
				t.Parallel()
				listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
					"s-takes": {title: "takes", capabilities: []string{"steer"}},
				}, nil)
				fake, stamp, queued := apitest.NewFixedStartFake(), storetest.NewStatementGate(), conversations.NewAgentPublishRecorder()
				options := testserver.TestServerOptions{Clock: fake, Tracer: stamp}
				options.AgentPublisher = queued
				rig := newIntentRig(t, "WAIT", listener, nil, options)
				var post string
				if kind == model.IntentPostComment {
					post, _ = rig.Mention(t, t.Name(), "session:"+row.session)
				} else {
					post = rig.issueMessage(t, t.Name(), "session:"+row.session)
					if row.connectedOnly {
						if _, err := rig.database.Pool.Exec(t.Context(),
							`update message_deliveries set connected_only = $2 where message_id = $1`,
							post, model.ConnectedOnlyColumn(true)); err != nil {
							t.Fatalf("make the message only for a running session: %v", err)
						}
					}
				}
				intent := testserver.IntentOfPost(t, rig.database, post)
				before := attemptOfPost(t, rig.database, listenerwire.DispatchPost{Kind: kind, ID: post}, 1)
				if intent.EventID == nil {
					t.Fatal("the post has no event to publish before its relay")
				}
				if _, err := rig.database.Pool.Exec(t.Context(),
					`update event_delivery_state set published_at = now() where id = $1`, *intent.EventID); err != nil {
					t.Fatalf("publish the event before relaying its intent: %v", err)
				}
				fake.Set(intent.CreatedAt.Add(row.start))
				var stamped bool
				stamp.Arm(stampsAFirstTry, func(context.Context, *pgx.Conn) {
					stamped = true
					fake.Set(intent.CreatedAt.Add(row.end))
				})
				var answered int
				outcome, err := api.ServerBackgroundForTest(rig.served).RelayIntent(t.Context(), intent, nil, model.Fence{
					FenceHooks: model.FenceHooks{OnAnswered: func() { answered++ }},
				})
				if !stamped {
					t.Fatal("the relay did not reach the first-try write")
				}
				if sends := rig.listened.sendsOf(t.Name()); len(sends) != 0 {
					t.Errorf("the listener took %v after the original send limit, want no send", sends)
				}
				if envelopes := queued.Published(); len(envelopes) != 0 {
					t.Errorf("the queue took %+v after the original send limit, want nothing", envelopes)
				}
				if !outcome.Unsent {
					t.Errorf("the relay answered %+v (%v), want it to say that it made no send", outcome, err)
				}
				stored := testserver.IntentOfPost(t, rig.database, post)
				if stored.FirstTriedAt != nil || stored.AttemptCount != 0 || stored.NextAttemptAt != nil || answered != 0 {
					t.Errorf("the unsent post left %+v with %d answered tries, want no first try or retry counted", stored, answered)
				}
				if row.hours == 0 {
					if err != nil || !outcome.Retry || !outcome.SendWindowPassed || outcome.AwaitsRoleService || outcome.Settled || outcome.Error == "" ||
						stored.State != model.IntentPending || stored.LastError != nil {
						t.Errorf("the never-tried post answered %+v (%v), storing %+v, want it pending in its 72-hour window", outcome, err, stored)
					}
				} else {
					want := fmt.Sprintf("not sent: the relay could not send it within %d hours of its write", row.hours)
					if err != nil || !outcome.Settled || outcome.State != model.IntentFailed ||
						stored.State != model.IntentFailed || core.DerefForTest(stored.LastError) != want {
						t.Errorf("the unsent post answered %+v (%v), storing %+v, want it failed with %q", outcome, err, stored, want)
					}
				}
				attempt := attemptOfPost(t, rig.database, listenerwire.DispatchPost{Kind: kind, ID: post}, 1)
				if row.hours == 0 && attempt != before {
					t.Errorf("the unsent attempt is %+v, want its earlier resolution %+v", attempt, before)
				}
			})
		}
	}
}

func TestAListenerIdentityThatOutlastsTheRelayLimitLeavesNoTry(t *testing.T) {
	// Not parallel: t.Setenv selects the metadata server for Dispatch's identity.
	for _, kind := range []string{model.IntentPostComment, model.IntentPostMessage} {
		t.Run(kind, func(t *testing.T) {
			listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
				"s-takes": {title: "takes", capabilities: []string{"steer"}},
			}, nil)
			fake, stamp := apitest.NewFixedStartFake(), storetest.NewStatementGate()
			rig := newIntentRig(t, "LTK", listener, nil, testserver.TestServerOptions{Clock: fake, Tracer: stamp})
			if (*api.ServerDepsForTest(rig.served)).RoleSender != nil {
				t.Fatal("the listener regression requires no role sender")
			}
			var post string
			if kind == model.IntentPostComment {
				post, _ = rig.Mention(t, t.Name(), "session:s-takes")
			} else {
				post = rig.issueMessage(t, t.Name(), "session:s-takes")
			}
			intent := testserver.IntentOfPost(t, rig.database, post)
			before := attemptOfPost(t, rig.database, listenerwire.DispatchPost{Kind: kind, ID: post}, 1)
			if intent.EventID == nil {
				t.Fatal("the post has no event to publish before its relay")
			}
			if _, err := rig.database.Pool.Exec(t.Context(),
				`update event_delivery_state set published_at = now() where id = $1`, *intent.EventID); err != nil {
				t.Fatalf("publish the post's event: %v", err)
			}
			fake.Set(intent.DayEnd().Add(-time.Millisecond))
			started, release := make(chan struct{}, 1), make(chan struct{})
			open := sync.OnceFunc(func() { close(release) })
			token := "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(
				[]byte(fmt.Sprintf(`{"exp":%d}`, time.Now().Add(time.Hour).Unix()))) + ".signature"
			metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				started <- struct{}{}
				<-release
				w.Header().Set("Metadata-Flavor", "Google")
				_, _ = w.Write([]byte(token))
			}))
			defer metadata.Close()
			defer open()
			t.Setenv(googleidentity.MetadataHostVar, strings.TrimPrefix(metadata.URL, "http://"))
			mark, stamped := 0, false
			stamp.Arm(stampsAFirstTry, func(context.Context, *pgx.Conn) {
				stamped = true
				mark = rig.listened.Mark()
				dispatchenvoy.WithGoogleIdentity("envoy-listener")(api.ServerDepsForTest(rig.served).Envoy.(*dispatchenvoy.Client))
			})
			type result struct {
				outcome model.IntentOutcome
				err     error
			}
			answered := make(chan result, 1)
			answers := 0
			go func() {
				outcome, err := api.ServerBackgroundForTest(rig.served).RelayIntent(t.Context(), intent, nil, model.Fence{
					FenceHooks: model.FenceHooks{OnAnswered: func() { answers++ }},
				})
				answered <- result{outcome, err}
			}()
			testwait.Receive(t, "the listener identity token to be requested after the first-try write", started)
			if !stamped {
				t.Fatal("the relay requested identity before its first-try write")
			}
			fake.Set(intent.CreatedAt.Add(25 * time.Hour))
			passed := time.Now().Add(time.Millisecond)
			testwait.Eventually(t, "the process clock to pass the relay's send limit", func() bool {
				return !time.Now().Before(passed)
			})
			open()
			got := testwait.Receive(t, "the relay to leave the late-identity request unsent", answered)
			if requests := rig.listened.Since(mark); len(requests) != 0 {
				t.Errorf("the listener received %v after identity passed the relay limit, want no requests", requests)
			}
			if !got.outcome.Unsent {
				t.Errorf("the relay answered %+v (%v), want it to say that it made no send", got.outcome, got.err)
			}
			stored := testserver.IntentOfPost(t, rig.database, post)
			if got.err != nil || !got.outcome.Retry || !got.outcome.SendWindowPassed || got.outcome.AwaitsRoleService || got.outcome.Settled ||
				stored.State != model.IntentPending || stored.LastError != nil {
				t.Errorf("the unsent post answered %+v (%v), storing %+v; want it pending in its 72-hour window",
					got.outcome, got.err, stored)
			}
			if stored.FirstTriedAt != nil || stored.AttemptCount != 0 || stored.NextAttemptAt != nil || answers != 0 {
				t.Errorf("the unsent post left %+v and %d answered tries; want no first try or retry accounting", stored, answers)
			}
			if attempt := attemptOfPost(t, rig.database, listenerwire.DispatchPost{Kind: kind, ID: post}, 1); attempt != before {
				t.Errorf("the unsent attempt is %+v, want its earlier resolution %+v", attempt, before)
			}
		})
	}
}

func TestAnAttemptALaterReleaseTakesBeforeItsSendIsLeftToIt(t *testing.T) {
	t.Parallel()
	for _, tried := range []bool{false, true} {
		t.Run(fmt.Sprintf("with an earlier try %t", tried), func(t *testing.T) {
			t.Parallel()
			listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
				"s-outage": {title: "outage", capabilities: []string{"steer"}, answer: readAsBeforeOutage},
			}, nil)
			stamp := storetest.NewStatementGate()
			rig := newIntentRig(t, "TKN", listener, nil, testserver.TestServerOptions{Tracer: stamp})
			message := rig.issueMessage(t, t.Name(), "session:s-outage")
			if tried {
				if _, err := rig.database.Pool.Exec(t.Context(),
					`update delivery_intents set first_tried_at = created_at where post_id = $1`, message); err != nil {
					t.Fatalf("record the earlier try: %v", err)
				}
			}
			intent := testserver.IntentOfPost(t, rig.database, message)
			var taken bool
			stamp.Arm(stampsAFirstTry, func(context.Context, *pgx.Conn) {
				taken = true
				laterReleaseTakesTheAttempt(t, rig.database, message)
			})
			if outcome, err := api.ServerBackgroundForTest(rig.served).RelayIntent(t.Context(), intent, nil, model.Fence{}); err != nil || outcome != (model.IntentOutcome{LeftToLaterRelease: true, Unsent: true}) {
				t.Errorf("the relay answered %+v, %v; want the attempt left to the later release with no send made", outcome, err)
			}
			if !taken {
				t.Error("the relay did not recheck ownership before the send")
			}
			if sends := rig.listened.sendsOf(t.Name()); len(sends) != 0 {
				t.Errorf("the listener took %v, want no send", sends)
			}
			pair := testserver.IntentsOf(t, rig.database, message)
			if len(pair) != 2 {
				t.Fatalf("the message holds the intents %+v, want its own and the later release's", pair)
			}
			for _, held := range pair {
				if held.PostKind == model.IntentPostMessage && tried {
					if held.FirstTriedAt == nil || !held.FirstTriedAt.Equal(*intent.FirstTriedAt) {
						t.Errorf("the taken intent's first try is %v, want the earlier %v", held.FirstTriedAt, intent.FirstTriedAt)
					}
				} else if held.FirstTriedAt != nil {
					t.Errorf("the %s intent of the taken attempt keeps the first try %v, want none", held.PostKind, held.FirstTriedAt)
				}
			}
		})
	}
}

func TestAStaleFindingEndsOnlyAnAttemptThisBuildHolds(t *testing.T) {
	t.Parallel()
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-takes": {title: "takes", capabilities: []string{"steer"}},
	}, nil)
	check := storetest.NewStatementGate()
	rig := newIntentRig(t, "FND", listener, nil, testserver.TestServerOptions{Tracer: check})
	rowsOf := func(t *testing.T, message string) string {
		t.Helper()
		var rows string
		if err := rig.database.Pool.QueryRow(context.WithoutCancel(t.Context()), `
			select (select jsonb_agg(d order by d.attempt) from message_deliveries d where d.message_id = $1)::text
			       || (select jsonb_agg(i order by i.post_kind) from delivery_intents i where i.post_id = $1)::text
		`, message).Scan(&rows); err != nil {
			t.Fatalf("read the attempt and the intents of %s: %v", message, err)
		}
		return rows
	}
	for _, taken := range []bool{false, true} {
		t.Run(fmt.Sprintf("taken by a later release %t", taken), func(t *testing.T) {
			message := rig.issueMessage(t, t.Name(), "session:s-takes")
			if _, err := rig.database.Pool.Exec(t.Context(), `update delivery_intents set dedupe_id = $2 where post_id = $1`,
				message, legionkit.TaskFixFindingIntentPrefix+"run:receipt:fix:1"); err != nil {
				t.Fatalf("make the message a finding of a fix that nobody holds: %v", err)
			}
			intent := testserver.IntentsOf(t, rig.database, message)[0]
			var checked bool
			var held string
			check.Arm(readsTheWorkflowOfAnIssue, func(context.Context, *pgx.Conn) {
				checked = true
				if !taken {
					return
				}
				laterReleaseTakesTheAttempt(t, rig.database, message)
				if _, err := rig.database.Pool.Exec(t.Context(), `
					with claim as (update message_deliveries set claimed_at = now() where message_id = $1)
					update delivery_intents set claimed_at = now() where post_id = $1 and post_kind = 'comment'
				`, message); err != nil {
					t.Errorf("claim the attempt for the later release: %v", err)
				}
				held = rowsOf(t, message)
			})
			outcome, err := api.ServerBackgroundForTest(rig.served).RelayIntent(t.Context(), intent, nil, model.Fence{})
			if err != nil || !checked || outcome.Settled == taken {
				t.Fatalf("the relay answered %+v, %v, with the finding checked %t; want it settled only where this build holds the attempt", outcome, err, checked)
			}
			if sends := rig.listened.sendsOf(t.Name()); len(sends) != 0 {
				t.Errorf("the listener took %v, want no send of a stale finding", sends)
			}
			if taken {
				if now := rowsOf(t, message); now != held {
					t.Errorf("the later release's attempt and the intents read\n%s\nwant them as it left them\n%s", now, held)
				}
				return
			}
			attempt, err := conversationkit.LoadMessageDeliveryAttemptForTest(t.Context(), rig.database.Pool, message, 1)
			if err != nil || attempt.State != model.DeliveryStateFailed || core.DerefForTest(attempt.Error) != conversations.ErrStaleFixFindingForTest.Error() {
				t.Errorf("the stale finding's attempt reads %+v, %v; want it failed as stale", attempt, err)
			}
			if ended := testserver.IntentsOf(t, rig.database, message)[0]; ended.State != model.IntentRefused || ended.FirstTriedAt != nil {
				t.Errorf("the stale finding's intent reads %+v, want it refused with no first try", ended)
			}
		})
	}
}

func readsTheWorkflowOfAnIssue(data pgx.TraceQueryStartData) bool {
	return strings.Contains(data.SQL, "e.payload->'close'->>'disposition' = $2")
}

func stampsAFirstTry(data pgx.TraceQueryStartData) bool {
	return strings.Contains(data.SQL, "/* stamp dispatch intent first try */") && strings.Contains(data.SQL, "returning first_tried_at")
}

func laterReleaseTakesTheAttempt(t *testing.T, database *store.Store, message string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id)
		select 'comment', post_id, target, attempt, addressee, reason, delivery, dedupe_id from delivery_intents where post_id = $1
	`, message); err != nil {
		t.Errorf("commit the later release's intent over the attempt of message %s: %v", message, err)
	}
}

func TestAnOvertakenMentionSaysWhetherItMayHaveBeenDelivered(t *testing.T) {
	t.Parallel()
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-takes":  {title: "takes", capabilities: []string{"steer"}},
		"s-outage": {title: "outage", capabilities: []string{"steer"}, answer: readAsBeforeOutage},
	}, nil)
	rig := newIntentRig(t, "OVT", listener, nil, testserver.TestServerOptions{})
	exec := func(t *testing.T, statement string, args ...any) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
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
		{name: "the relay ends one it tried", session: "s-outage", tried: true, reason: mayHave},
		{name: "the sweep ends one that was never tried", session: "s-takes", swept: true, reason: notSent},
		{name: "the sweep ends one that was tried", session: "s-outage", tried: true, swept: true, reason: mayHave},
		{name: "the sweep ends one that an older build left with no intent", session: "s-takes", swept: true, noIntent: true, reason: mayHave},
	} {
		t.Run(row.name, func(t *testing.T) {
			target := "session:" + row.session
			comment, _ := rig.Mention(t, t.Name(), target)
			relayFirst := func() model.IntentOutcome {
				t.Helper()
				outcome, err := api.ServerBackgroundForTest(rig.served).RelayIntent(t.Context(), testserver.IntentsOf(t, rig.database, comment)[0], nil, model.Fence{})
				if err != nil {
					t.Fatalf("relay attempt 1: %v", err)
				}
				return outcome
			}
			if row.tried {
				if outcome := relayFirst(); !outcome.Retry {
					t.Fatalf("the first try answered %+v, want it to be tried again", outcome)
				}
			}
			retried := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
				map[string]any{"delivery": "steer", "target": target}, "alice")
			if retried.Code != http.StatusCreated {
				t.Fatalf("retry the mention: status=%d body=%s", retried.Code, retried.Body.String())
			}
			exec(t, `update comment_deliveries set state = 'sent', envelope_id = 'envelope-later' where comment_id = $1 and attempt = 2`, comment)
			exec(t, `delete from delivery_intents where post_id = $1 and attempt = 2`, comment)
			if row.noIntent {
				exec(t, `delete from delivery_intents where post_id = $1`, comment)
			}
			if row.swept {
				exec(t, `update comment_deliveries set claimed_at = null where comment_id = $1 and attempt = 1`, comment)
				if err := api.ServerSettleSupersededMentionsForTest(rig.served, t.Context()); err != nil {
					t.Fatalf("the sweep's superseded pass: %v", err)
				}
			} else if outcome := relayFirst(); !outcome.Settled {
				t.Fatalf("the overtaken attempt's relay answered %+v, want it settled", outcome)
			}

			read := apitest.DecodeBody[any](t, apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/comments/"+comment, nil, "alice"))
			deliveries, _ := apitest.PostsByID(read)[comment][0].Object["deliveries"].([]any)
			if len(deliveries) != 2 {
				t.Fatalf("the comment reads the attempts %v, want two", deliveries)
			}
			overtaken, _ := deliveries[0].(map[string]any)
			if overtaken["state"] != model.DeliveryStateFailed || overtaken["error"] != row.reason {
				t.Errorf("the overtaken attempt reads %v with the reason %q, want failed with %q", overtaken["state"], overtaken["error"], row.reason)
			}
			if times := attemptTimes(t, overtaken); !row.swept && strings.HasPrefix(times, "first try left out") == row.tried {
				t.Errorf("the overtaken attempt reads %q, want its first try only where it was tried", times)
			}
			var receipt string
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select payload->>'error' from events
				where type = 'comment.delivery' and payload->>'comment_id' = $1 and payload->>'attempt' = '1' and payload->>'state' = 'failed'
			`, comment).Scan(&receipt); err != nil || receipt != row.reason {
				t.Errorf("the receipt of the overtaken attempt says %q (%v), want %q", receipt, err, row.reason)
			}
		})
	}
}
=======
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
